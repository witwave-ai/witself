package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// MigrationVersions holds the independent core and sync coordinates.
type MigrationVersions struct{ Core, Sync int }

// MigrationDescription identifies a range and the highest embedded coordinates.
type MigrationDescription struct {
	Highest MigrationVersions
	Digest  string
}

var errCandidateMigration = errors.New("candidate migration refused")

var migrationRepairs = [...]struct {
	name string
	core int
	run  func(*Store, context.Context) (avatarLockedLayerDigestBackfillStats, error)
}{
	{"finalize avatar locked-layer digests", 51, (*Store).finalizeAvatarLockedLayerDigestMigration},
}

// DescribeMigration hashes the two half-open ranges and the target's repairs.
func DescribeMigration(before, after MigrationVersions) (MigrationDescription, error) {
	return describeMigration(migrationsFS, syncMigrationsFS, before, after)
}

func describeMigration(core, sync fs.FS, before, after MigrationVersions) (MigrationDescription, error) {
	hash := sha256.New()
	_, _ = fmt.Fprintln(hash, "witself-migration-range-v1")
	var desc MigrationDescription
	for _, ns := range [...]struct {
		files    fs.FS
		name     string
		from, to int
		highest  *int
	}{
		{core, "migrations", before.Core, after.Core, &desc.Highest.Core},
		{sync, "sync_migrations", before.Sync, after.Sync, &desc.Highest.Sync},
	} {
		entries, err := fs.ReadDir(ns.files, ns.name) // lexical filename order
		if err != nil || ns.from < 0 || ns.to < ns.from {
			return MigrationDescription{}, errCandidateMigration
		}
		seen := map[int]bool{0: true}
		for _, entry := range entries {
			name := entry.Name()
			number, err := goose.NumericComponent(name)
			version := int(number)
			if err != nil || int64(version) != number || seen[version] {
				return MigrationDescription{}, errCandidateMigration
			}
			seen[version] = true
			*ns.highest = max(*ns.highest, version)
			if version > ns.from && version <= ns.to {
				data, err := fs.ReadFile(ns.files, ns.name+"/"+name)
				if err != nil {
					return MigrationDescription{}, errCandidateMigration
				}
				_, _ = fmt.Fprintf(hash, "%s %d %q %q\n", ns.name, version, name, data)
			}
		}
		if !seen[ns.from] || !seen[ns.to] {
			return MigrationDescription{}, errCandidateMigration
		}
	}
	for _, repair := range migrationRepairs {
		if after.Core >= repair.core {
			_, _ = fmt.Fprintf(hash, "repair %d %q\n", repair.core, repair.name)
		}
	}
	desc.Digest = fmt.Sprintf("%x", hash.Sum(nil))
	return desc, nil
}

// CandidateMigration is the approved scope of one private-copy operation.
type CandidateMigration struct {
	Before, After           MigrationVersions
	Digest, Account, Marker string
	PostmasterStart         int64
}

// CandidateMigrationResult records the measurements of an approved operation.
type CandidateMigrationResult struct {
	Before, After                           MigrationVersions
	Digest, Account                         string
	RepairRows, BackendPID, PostmasterStart int64
}

// RunCandidateMigration requires a config whose physical dial checks the held
// socket and verifies the admitted listener before sending PostgreSQL bytes.
func RunCandidateMigration(ctx context.Context, config *pgx.ConnConfig, order CandidateMigration, deliver func(CandidateMigrationResult) error) error {
	desc, err := DescribeMigration(order.Before, order.After)
	none := order.Digest == "none"
	if err != nil || order.After != desc.Highest || (none && order.Before != order.After) ||
		(!none && order.Digest != desc.Digest) || deliver == nil ||
		config == nil || config.User != string(SyncPrincipalMigrator) {
		return errCandidateMigration
	}
	result := CandidateMigrationResult{Before: order.Before, After: order.After, Digest: order.Digest,
		Account: order.Account, PostmasterStart: order.PostmasterStart}
	if none {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			return errCandidateMigration
		}
		defer func() { _ = conn.Close(context.Background()) }()
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return errCandidateMigration
		}
		defer func() { _ = tx.Rollback(ctx) }()
		result.BackendPID = int64(conn.PgConn().PID())
		var unassigned bool
		if !candidateMigrationState(ctx, tx, order, order.Before, result.BackendPID) ||
			tx.QueryRow(ctx, `SELECT pg_catalog.current_setting('transaction_isolation') = 'repeatable read'
				AND pg_catalog.current_setting('transaction_read_only') = 'on'
				AND pg_catalog.pg_current_xact_id_if_assigned() IS NULL`).Scan(&unassigned) != nil ||
			!unassigned || tx.Commit(ctx) != nil || deliver(result) != nil {
			return errCandidateMigration
		}
		return nil
	}
	if err := writeCandidateMigration(ctx, config, order, result, deliver); err != nil {
		return errCandidateMigration
	}
	return nil
}

func candidateMigrationState(ctx context.Context, q syncVersionReader, order CandidateMigration, expected MigrationVersions, backend int64) bool {
	var core int
	var account string
	if !verifyCandidateMigrationBackend(ctx, q, order, backend) || verifyManagedMigrationPrincipal(ctx, q) != nil ||
		q.QueryRow(ctx, `SELECT (SELECT coalesce(max(version_id), 0) FROM (
				SELECT DISTINCT ON (version_id) version_id, is_applied
				FROM public.goose_db_version ORDER BY version_id, id DESC
			) AS latest_version WHERE is_applied),
			(SELECT CASE WHEN status = 'active' THEN id::text END FROM public.accounts WHERE is_default)`).
			Scan(&core, &account) != nil || core != expected.Core || account != order.Account {
		return false
	}
	sync, err := appliedSyncSchemaVersion(ctx, q)
	return err == nil && sync == expected.Sync
}

func verifyCandidateMigrationBackend(ctx context.Context, q syncVersionReader, order CandidateMigration, backend int64) bool {
	var marker string
	var pid, start int64
	return q.QueryRow(ctx, `SELECT pg_catalog.current_setting('cluster_name'), pg_catalog.pg_backend_pid(),
		(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint`).Scan(&marker, &pid, &start) == nil &&
		marker == order.Marker && pid == backend && start == order.PostmasterStart
}

// Goose plans against the maximum recorded version, including legacy rollback
// rows. A higher raw coordinate could cause it to skip an approved file.
func candidateMigrationLedgersMatch(ctx context.Context, q syncVersionReader, before MigrationVersions) bool {
	var core, sync int
	var hasSync bool
	if q.QueryRow(ctx, `SELECT (SELECT coalesce(max(version_id), 0) FROM public.goose_db_version),
		pg_catalog.to_regclass('public.witself_sync_schema_version') IS NOT NULL`).Scan(&core, &hasSync) != nil || core != before.Core {
		return false
	}
	return (!hasSync || q.QueryRow(ctx, `SELECT coalesce(max(version_id), 0)
		FROM public.witself_sync_schema_version`).Scan(&sync) == nil) && sync == before.Sync
}

func writeCandidateMigration(ctx context.Context, config *pgx.ConnConfig, order CandidateMigration, result CandidateMigrationResult, deliver func(CandidateMigrationResult) error) error {
	cfg, err := pgxpool.ParseConfig("host=/proc/self/fd user=unused dbname=unused password=unused sslmode=disable")
	if err != nil {
		return err
	}
	cfg.ConnConfig = config
	cfg.MinConns, cfg.MinIdleConns, cfg.MaxConns = 0, 0, 4
	cfg.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		if !verifyCandidateMigrationBackend(ctx, conn, order, int64(conn.PgConn().PID())) {
			return errCandidateMigration
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	st := &Store{pool: pool}
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	result.BackendPID = int64(conn.Conn().PgConn().PID())
	_, err = withMigrationAdvisoryLock(ctx, db, func() (int64, error) {
		if !candidateMigrationState(ctx, conn, order, order.Before, result.BackendPID) ||
			!candidateMigrationLedgersMatch(ctx, conn, order.Before) {
			return 0, errCandidateMigration
		}
		current, err := migrateCore(ctx, db, int64(order.After.Core), applyCandidateCoreMigrations)
		if err != nil {
			return 0, err
		}
		result.RepairRows, err = st.runMigrationRepairs(ctx, current)
		if err != nil || st.migrateSyncLocked(ctx, db, true) != nil ||
			!candidateMigrationState(ctx, conn, order, order.After, result.BackendPID) {
			return 0, errCandidateMigration
		}
		return current, nil
	})
	if err != nil {
		return err
	}
	return deliver(result)
}

func applyCandidateCoreMigrations(ctx context.Context, db *sql.DB) error {
	files, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files,
		goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		_, err := provider.UpByOne(context.Background())
		if errors.Is(err, goose.ErrNoNextVersion) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return migrationContextError(ctx, "verify")
}
