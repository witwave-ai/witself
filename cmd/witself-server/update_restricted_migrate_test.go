//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"golang.org/x/sys/unix"

	avatardomain "github.com/witwave-ai/witself/internal/avatar"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

const (
	migrationFixtureDB       = "restricted_migration_fixture"
	migrationFixturePassword = "restricted-migration-test-password"
	migrationFixtureSelector = "WITSELF_TEST_RESTRICTED_MIGRATION_CHILD"
	migrationFixtureSync     = "witself_sync_schema_version"
)

func TestUpdateRestrictedMigrationPostgres(t *testing.T) {
	pg := startProbePostgres(t, requireProbePostgres(t), "m")
	prepareMigrationFixtureLogin(t, pg)
	target := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	older := update.Schemas{Core: 50}
	syncOnly := update.Schemas{Core: target.Core, Sync: 1}
	for _, row := range []struct {
		name   string
		before update.Schemas
		avatar bool
		repair int64
	}{
		{"none", target, true, 0},
		{"assigned_xid", target, false, 0},
		{"older_core", older, false, 0},
		{"sync_only_repair", syncOnly, true, 1},
		{"repair_missing_from_digest", syncOnly, true, 0},
		{"wrong_digest", older, false, 0},
		{"wrong_target", older, false, 0},
		{"wrong_source", older, false, 0},
		{"foreign_account", older, false, 0},
		{"foreign_marker", older, false, 0},
		{"foreign_listener", older, false, 0},
		{"killed_in_core_file", older, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			admin := newMigrationFixtureDatabase(ctx, t, pg, row.before, row.avatar)
			before := readMigrationFixtureState(ctx, t, admin)
			if before.versions != row.before || before.pending != row.avatar {
				t.Fatal("fixture starting coordinates or deferred repair differ")
			}
			interval := update.MigrationRange{From: row.before, To: target}
			binding := fixtureProbeBinding(probe.MigratorRole)
			binding.Candidate.Database = migrationFixtureDB
			binding.Candidate.Role = string(store.SyncPrincipalMigrator)
			binding.Candidate.DefaultAccount = probePostgresAccount
			binding.Candidate.Marker = pg.marker
			directory := pg.socket
			switch row.name {
			case "wrong_target":
				interval.To = older
			case "wrong_source":
				interval.From.Core = 41 // The embedded predecessor of core 50.
			case "foreign_account":
				binding.Candidate.DefaultAccount = "foreign-fixture-account"
			case "foreign_marker":
				binding.Candidate.Marker = "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
				if binding.Candidate.Marker == pg.marker {
					binding.Candidate.Marker = "update-ZBCDEFGHIJKLMNOPQRSTUVWXYZ"
				}
			case "assigned_xid":
				forceMigrationFixtureXID(ctx, t, admin)
			}
			interval.Approval = migrationFixtureDigest(t, interval)
			switch row.name {
			case "none", "assigned_xid":
				interval.Approval = update.MigrationNone
			case "wrong_digest":
				interval.Approval = strings.Repeat("f", 64)
			case "repair_missing_from_digest":
				interval.Approval = migrationDigestWithoutRepair(t, interval)
			}
			var foreign *net.UnixListener
			if row.name == "foreign_listener" {
				foreign = newForeignMigrationListener(t, pg)
				directory = filepath.Dir(foreign.Addr().String())
			}
			stats := readMigrationFixtureStats(ctx, t, pg, admin)
			var blocker pgx.Tx
			if row.name == "killed_in_core_file" {
				blocker = lockMigrationFixtureFile(ctx, t, admin)
				defer func() { _ = blocker.Rollback(context.Background()) }()
			}
			run := startRestrictedMigrationFixture(ctx, t, binding, interval, migrationFixtureConnection(t, pg, directory))
			if blocker != nil {
				assertKilledMigrationFixture(ctx, t, blocker, run)
				return
			}
			if foreign != nil {
				assertForeignMigrationListener(ctx, t, foreign)
			}
			answer, wireErr := run.link.ReceiveMigrationAnswer(ctx)
			status := run.wait(t)
			after := readMigrationFixtureState(ctx, t, admin)
			switch row.name {
			case "none", "older_core", "sync_only_repair":
				if status != 0 || wireErr != nil {
					t.Fatal("approved migration did not answer once and exit successfully")
				}
				want := update.MigrationAnswer{MigrationRange: interval, Account: update.MigrationAccountFingerprint(probePostgresAccount),
					Repaired: row.repair, BackendPID: answer.BackendPID, PostmasterStart: pg.start, Binding: run.order.Binding}
				if answer != want || !update.ValidProcessNumber(answer.BackendPID) || answer.BackendPID == int64(run.postmaster) {
					t.Fatal("migration answer does not measure the approved range and backend")
				}
				if after.versions != target {
					t.Fatal("private database did not reach the target schema")
				}
				if row.name == "sync_only_repair" && after.pending {
					t.Fatal("approved sync-only step did not finish its core data repair")
				}
				if row.name == "none" {
					afterStats := readMigrationFixtureStats(ctx, t, pg, admin)
					if after != before || afterStats.sessions != stats.sessions+1 {
						t.Fatal("no-migration proof changed SQL state or opened other connections")
					}
					if afterStats.rollbacks != stats.rollbacks {
						t.Fatal("no-migration proof rolled back a database transaction")
					}
				}
			case "assigned_xid":
				if status != 1 || wireErr == nil || after != before || readMigrationFixtureStats(ctx, t, pg, admin).sessions != stats.sessions+1 {
					t.Fatal("assigned-XID snapshot did not refuse after exactly one database connection")
				}
			default:
				if status != 1 || wireErr == nil || after != before {
					t.Fatal("unapproved migration answered, changed the copy, or returned a different status")
				}
				if row.name == "wrong_target" || row.name == "wrong_digest" || row.name == "repair_missing_from_digest" {
					if readMigrationFixtureStats(ctx, t, pg, admin).sessions != stats.sessions {
						t.Fatal("invalid compiled range or digest reached a PostgreSQL session")
					}
				}
			}
		})
	}
}

func TestUpdateRestrictedMigrationPostgresChild(_ *testing.T) {
	if os.Getenv(migrationFixtureSelector) == "1" {
		os.Exit(runServerEntry(readServerProgramOrder(flag.Args()), func() int { return 99 }))
	}
}

func prepareMigrationFixtureLogin(t *testing.T, pg *probePostgres) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	role, owner := string(store.SyncPrincipalMigrator), string(store.SyncPrincipalOwner)
	probePostgresExec(ctx, t, pg.control, "SET password_encryption TO 'scram-sha-256'")
	probePostgresExec(ctx, t, pg.control, "CREATE ROLE "+role+" LOGIN NOINHERIT PASSWORD '"+migrationFixturePassword+"'")
	probePostgresExec(ctx, t, pg.control, "GRANT "+owner+" TO "+role)
	path := filepath.Join(pg.root, "data", "pg_hba.conf")
	rules, err := os.ReadFile(path)
	if err != nil || os.WriteFile(path, append([]byte("local "+migrationFixtureDB+" "+role+" scram-sha-256\n"), rules...), 0o600) != nil {
		t.Fatal("fixture could not write its database-scoped migration login rule")
	}
	pg.restart(ctx, t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		probePostgresExec(ctx, t, pg.control, "DROP ROLE "+role)
	})
}

func newMigrationFixtureDatabase(ctx context.Context, t *testing.T, pg *probePostgres, versions update.Schemas, avatar bool) *pgx.Conn {
	t.Helper()
	owner, role := string(store.SyncPrincipalOwner), string(store.SyncPrincipalMigrator)
	probePostgresExec(ctx, t, pg.control, "CREATE DATABASE "+migrationFixtureDB+" OWNER "+owner+" TEMPLATE template0")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		probePostgresExec(ctx, t, pg.control, "DROP DATABASE "+migrationFixtureDB+" WITH (FORCE)")
	})
	probePostgresExec(ctx, t, pg.control, "REVOKE ALL ON DATABASE "+migrationFixtureDB+" FROM PUBLIC")
	probePostgresExec(ctx, t, pg.control, "GRANT CONNECT ON DATABASE "+migrationFixtureDB+" TO "+role)
	dsn := pg.dsn(pg.socket, probePostgresAdmin, migrationFixtureDB)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture administration connection could not open")
	}
	t.Cleanup(func() { closeProbePostgresConnection(t, admin) })
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("fixture migration config could not be built")
	}
	config.RuntimeParams["role"] = owner
	db := stdlib.OpenDB(*config)
	defer func() { _ = db.Close() }()
	fixtureApplyMigrations(ctx, t, db, store.MigrationFiles(), "migrations", "goose_db_version", min(versions.Core, 49))
	probePostgresExec(ctx, t, admin, "INSERT INTO public.accounts (id, is_default, status) VALUES ($1, true, 'active')", probePostgresAccount)
	if avatar {
		probePostgresExec(ctx, t, admin, `INSERT INTO public.realms (id, account_id, name) VALUES ('fixture-realm', $1, 'fixture')`, probePostgresAccount)
		probePostgresExec(ctx, t, admin, `INSERT INTO public.agents (id, realm_id, name) VALUES ('fixture-agent', 'fixture-realm', 'fixture')`)
	}
	fixtureApplyMigrations(ctx, t, db, store.MigrationFiles(), "migrations", "goose_db_version", versions.Core)
	if avatar {
		seedPendingMigrationRepair(ctx, t, admin)
	}
	if versions.Sync > 0 {
		fixtureApplyMigrations(ctx, t, db, store.SyncMigrationFiles(), "sync_migrations", migrationFixtureSync, versions.Sync)
	}
	return admin
}

func fixtureApplyMigrations(ctx context.Context, t *testing.T, db *sql.DB, migrationFS fs.FS, directory, table string, limit int) {
	t.Helper()
	files, err := fs.Sub(migrationFS, directory)
	if err != nil {
		t.Fatal("fixture embedded files could not be opened")
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files,
		goose.WithTableName(table), goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))
	if err != nil {
		t.Fatal("fixture migration provider could not be configured")
	}
	if _, err := provider.UpTo(ctx, int64(limit)); err != nil {
		t.Fatal("fixture embedded migrations could not build the requested source")
	}
}

func seedPendingMigrationRepair(ctx context.Context, t *testing.T, admin *pgx.Conn) {
	t.Helper()
	pack := avatardomain.BuiltInFlatVectorStylePack()
	svg := pack.References[0].SVG
	probePostgresExec(ctx, t, admin, `INSERT INTO public.agent_avatar_versions
		(account_id, realm_id, agent_id, id, version, lineage_generation, style_pack_id,
		 style_pack_version, subject_form, svg, description, visual_spec, svg_sha256, proposed_by_kind, proposed_by_id)
		VALUES ($1, 'fixture-realm', 'fixture-agent', 'avver_aaaaaaaaaaaaaaaa', 1, 1, $2, 1, 'human', $3,
		 'fixture portrait', '{}'::jsonb, $4, 'agent', 'fixture-agent')`,
		probePostgresAccount, pack.ID, svg, fmt.Sprintf("%x", sha256.Sum256([]byte(svg))))
}

func forceMigrationFixtureXID(ctx context.Context, t *testing.T, admin *pgx.Conn) {
	t.Helper()
	probePostgresExec(ctx, t, admin, "ALTER TABLE public.accounts RENAME TO migration_fixture_accounts")
	probePostgresExec(ctx, t, admin, `CREATE VIEW public.accounts AS SELECT id,is_default,status
		FROM public.migration_fixture_accounts WHERE pg_catalog.pg_current_xact_id() IS NOT NULL`)
	probePostgresExec(ctx, t, admin, "GRANT SELECT ON public.accounts TO "+string(store.SyncPrincipalOwner))
	tx, err := admin.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("fixture could not check its read-only transaction stimulus")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var account string
	if err := tx.QueryRow(ctx, "SELECT id FROM public.accounts WHERE is_default AND status='active'").Scan(&account); err != nil || account != probePostgresAccount {
		t.Fatal("fixture read-only transaction did not observe the default account")
	}
	var assigned bool
	if err := tx.QueryRow(ctx, "SELECT pg_catalog.pg_current_xact_id_if_assigned() IS NOT NULL").Scan(&assigned); err != nil || !assigned {
		t.Fatal("fixture account read did not assign an XID in a read-only transaction")
	}
}

type migrationFixtureState struct {
	versions             update.Schemas
	coreSlots, syncSlots int
	pending              bool
}

func readMigrationFixtureState(ctx context.Context, t *testing.T, admin *pgx.Conn) migrationFixtureState {
	t.Helper()
	var observed migrationFixtureState
	if err := admin.QueryRow(ctx, "SELECT max(version_id),count(*) FROM public.goose_db_version WHERE is_applied").Scan(
		&observed.versions.Core, &observed.coreSlots); err != nil {
		t.Fatal("fixture could not read the core version table")
	}
	var versionTableExists bool
	if err := admin.QueryRow(ctx, "SELECT to_regclass('public.witself_sync_schema_version') IS NOT NULL").Scan(&versionTableExists); err != nil {
		t.Fatal("fixture could not observe sync version table existence")
	}
	if versionTableExists {
		if err := admin.QueryRow(ctx, "SELECT max(version_id),count(*) FROM public.witself_sync_schema_version WHERE is_applied").Scan(
			&observed.versions.Sync, &observed.syncSlots); err != nil {
			t.Fatal("fixture could not read the sync version table")
		}
	}
	if observed.versions.Core >= 51 {
		if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT FROM public.agent_avatar_versions WHERE locked_layers_sha256 IS NULL)`).Scan(&observed.pending); err != nil {
			t.Fatal("fixture could not observe the data repair")
		}
	}
	return observed
}

type migrationFixtureStats struct {
	sessions  int64
	rollbacks int64
}

func readMigrationFixtureStats(ctx context.Context, t *testing.T, pg *probePostgres, admin *pgx.Conn) migrationFixtureStats {
	t.Helper()
	probePostgresExec(ctx, t, admin, "SELECT pg_stat_force_next_flush()")
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var alone bool
		if err := pg.control.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(pid=$1) FROM pg_stat_activity WHERE datname=$2`,
			int32(admin.PgConn().PID()), migrationFixtureDB).Scan(&alone); err != nil {
			t.Fatal("fixture could not account for the database backends")
		}
		if alone {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fixture database kept another backend at the measurement boundary")
		case <-ticker.C:
		}
	}
	probePostgresExec(ctx, t, pg.control, "SELECT pg_stat_clear_snapshot()")
	var stats migrationFixtureStats
	if err := pg.control.QueryRow(ctx, "SELECT sessions, xact_rollback FROM pg_stat_database WHERE datname=$1", migrationFixtureDB).
		Scan(&stats.sessions, &stats.rollbacks); err != nil {
		t.Fatal("fixture could not observe the database connection and rollback counts")
	}
	return stats
}

func migrationFixtureDigest(t *testing.T, interval update.MigrationRange) string {
	t.Helper()
	description, err := store.DescribeMigration(store.MigrationVersions(interval.From), store.MigrationVersions(interval.To))
	if err != nil {
		t.Fatal("fixture could not describe its schema range")
	}
	return description.Digest
}

func migrationDigestWithoutRepair(t *testing.T, interval update.MigrationRange) string {
	t.Helper()
	if interval.From.Core != interval.To.Core {
		t.Fatal("fixture digest without repair requires a sync-only range")
	}
	const directory = "sync_migrations"
	files := store.SyncMigrationFiles()
	entries, err := fs.ReadDir(files, directory)
	if err != nil {
		t.Fatal("fixture could not read the embedded sync files")
	}
	hash := sha256.New()
	_, _ = fmt.Fprintln(hash, "witself-migration-range-v1")
	for _, entry := range entries {
		name := entry.Name()
		number, err := goose.NumericComponent(name)
		if err != nil {
			t.Fatal("fixture could not parse a sync migration version")
		}
		if number > int64(interval.From.Sync) && number <= int64(interval.To.Sync) {
			data, err := fs.ReadFile(files, directory+"/"+name)
			if err != nil {
				t.Fatal("fixture could not read an approved sync file")
			}
			_, _ = fmt.Fprintf(hash, "%s %d %q %q\n", directory, number, name, data)
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func migrationFixtureConnection(t *testing.T, pg *probePostgres, directory string) probe.ProgramConnection {
	t.Helper()
	physical, err := filepath.EvalSymlinks(directory)
	var stat unix.Stat_t
	if err != nil || unix.Stat(physical, &stat) != nil {
		t.Fatal("fixture could not identify the physical socket directory")
	}
	pidFile, err := os.ReadFile(filepath.Join(pg.root, "data", "postmaster.pid"))
	pidText, _, ok := strings.Cut(string(pidFile), "\n")
	pid, parseErr := strconv.Atoi(pidText)
	if err != nil || !ok || parseErr != nil || !update.ValidProcessNumber(int64(pid)) {
		t.Fatal("fixture PostgreSQL pid record is malformed")
	}
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	process, procErr := os.ReadFile("/proc/" + pidText + "/stat")
	end := bytes.LastIndexByte(process, ')')
	if bootErr != nil || procErr != nil || end < 0 {
		t.Fatal("fixture could not observe PostgreSQL process creation")
	}
	fields := strings.Fields(string(process[end+1:]))
	if len(fields) < 20 || strings.TrimSpace(string(boot)) == "" {
		t.Fatal("fixture PostgreSQL creation record is incomplete")
	}
	return probe.ProgramConnection{Directory: physical, Device: uint64(stat.Dev), Inode: stat.Ino,
		Socket: ".s.PGSQL." + pg.port, Password: []byte(migrationFixturePassword), PostmasterPID: pid,
		PostmasterCreation: "linux:" + strings.TrimSpace(string(boot)) + ":" + fields[19], PostmasterStart: pg.start}
}

type restrictedMigrationFixture struct {
	cmd          *exec.Cmd
	exited       chan struct{}
	link         *probe.UpdateLink
	order        update.MigrationOrder
	postmaster   int
	output, logs bytes.Buffer
	exitErr      error
}

func startRestrictedMigrationFixture(ctx context.Context, t *testing.T, binding probe.Binding, interval update.MigrationRange, connection probe.ProgramConnection) *restrictedMigrationFixture {
	t.Helper()
	link, file, err := probe.NewLink()
	if err != nil {
		t.Fatal("fixture could not create the private migration line")
	}
	t.Cleanup(func() { _ = link.Close() })
	defer func() { _ = file.Close() }()
	deadline, _ := ctx.Deadline()
	grant := probe.Grant{Binding: binding, Expires: deadline}
	home := t.TempDir()
	args, inherited, order, err := probe.BuildMigrationOrder(grant, deadline.Add(time.Second), connection, interval,
		[]string{migrationFixtureSelector + "=1", "HOME=" + home, "WITSELF_HOME=" + home, "DSH_HOME=" + home})
	executable, executableErr := os.Executable()
	if err != nil || executableErr != nil {
		t.Fatal("fixture could not prepare the restricted migration child")
	}
	testArgs := []string{"-test.run=^TestUpdateRestrictedMigrationPostgresChild$", "-test.paniconexit0=false", "--"}
	cmd := exec.CommandContext(ctx, executable, append(testArgs, args...)...)
	run := &restrictedMigrationFixture{cmd: cmd, exited: make(chan struct{}), link: link, order: order, postmaster: connection.PostmasterPID}
	cmd.Env, cmd.ExtraFiles = inherited, []*os.File{file}
	cmd.Stdout, cmd.Stderr = &run.output, &run.logs
	if err := cmd.Start(); err != nil {
		t.Fatal("fixture could not launch the restricted migration child")
	}
	go func() { run.exitErr = cmd.Wait(); close(run.exited) }()
	t.Cleanup(func() {
		select {
		case <-run.exited:
		default:
			_ = cmd.Process.Kill()
			<-run.exited
		}
	})
	if err := link.SendMigrationGrant(ctx, grant, order, func(dev, ino uint64) bool {
		var stat unix.Stat_t
		return unix.Stat(fmt.Sprintf("/proc/%d/fd/3", cmd.Process.Pid), &stat) == nil && uint64(stat.Dev) == dev && stat.Ino == ino
	}); err != nil {
		t.Fatal("fixture could not grant the identified migration child")
	}
	return run
}

func (run *restrictedMigrationFixture) wait(t *testing.T) int {
	t.Helper()
	<-run.exited
	if run.output.Len() != 0 || run.logs.Len() != 0 {
		t.Fatal("restricted migration child wrote to the public streams")
	}
	if run.exitErr != nil {
		var exit *exec.ExitError
		if !errors.As(run.exitErr, &exit) {
			t.Fatal("restricted migration child did not produce an exit status")
		}
	}
	return run.cmd.ProcessState.ExitCode()
}

func newForeignMigrationListener(t *testing.T, pg *probePostgres) *net.UnixListener {
	t.Helper()
	directory := filepath.Join(pg.root, "f")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal("fixture could not create a directory for the foreign listener")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(directory, ".s.PGSQL."+pg.port), Net: "unix"})
	if err != nil {
		t.Fatal("fixture could not open the foreign listener")
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func assertForeignMigrationListener(ctx context.Context, t *testing.T, listener *net.UnixListener) {
	t.Helper()
	deadline, _ := ctx.Deadline()
	if listener.SetDeadline(deadline) != nil {
		t.Fatal("fixture could not bound the listener observation")
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal("fixture did not see the rejected connection to the foreign listener")
	}
	defer func() { _ = conn.Close() }()
	var first [1]byte
	if conn.SetReadDeadline(deadline) != nil {
		t.Fatal("fixture could not bound the rejected connection observation")
	}
	if n, err := conn.Read(first[:]); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatal("foreign listener did not receive an immediate close before the first byte")
	}
}

func lockMigrationFixtureFile(ctx context.Context, t *testing.T, admin *pgx.Conn) pgx.Tx {
	t.Helper()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal("fixture could not open the transaction that stalls the migration file")
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE public.agent_avatar_profiles IN ACCESS EXCLUSIVE MODE"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("fixture could not lock the migration file's first target")
	}
	return tx
}

func assertKilledMigrationFixture(ctx context.Context, t *testing.T, blocker pgx.Tx, run *restrictedMigrationFixture) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := blocker.Exec(wait, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal("fixture could not refresh the activity observation inside the blocking transaction")
		}
		var insideFile bool
		if err := blocker.QueryRow(wait, `SELECT EXISTS (
			SELECT FROM pg_locks AS lock JOIN pg_stat_activity AS backend USING (pid)
			WHERE lock.relation='public.agent_avatar_profiles'::regclass AND lock.mode='AccessExclusiveLock'
			  AND NOT lock.granted AND backend.usename=$1 AND pg_backend_pid()=ANY(pg_blocking_pids(backend.pid))
		)`, string(store.SyncPrincipalMigrator)).Scan(&insideFile); err != nil {
			t.Fatal("fixture could not identify a migration backend inside file 51")
		}
		if insideFile {
			break
		}
		select {
		case <-run.exited:
			t.Fatal("migration child exited before reaching file 51")
		case <-wait.Done():
			t.Fatal("migration child did not block in file 51")
		case <-ticker.C:
		}
	}
	if err := run.cmd.Process.Kill(); err != nil || run.wait(t) != -1 || run.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("migration child did not die from the requested cut")
	}
	if _, err := run.link.ReceiveMigrationAnswer(ctx); err == nil {
		t.Fatal("migration child answered after being cut inside a file")
	}
	var apparentCore int
	if err := blocker.QueryRow(ctx, "SELECT max(version_id) FROM public.goose_db_version WHERE is_applied").Scan(&apparentCore); err != nil || apparentCore != 50 {
		t.Fatal("the blocked file was recorded as applied before the cut")
	}
}
