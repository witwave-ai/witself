package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/testenv"
)

func newSyncDAdmissionFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	st, dsn := newMigrationTestStore(t, testenv.RequirePostgres(t))
	ctx := context.Background()
	if st.Migrate() != nil {
		t.Fatal("sync admission fixture core migration failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("sync admission fixture sync migration failed")
	}
	db := migrationTestSQLDB(t, dsn)
	t.Cleanup(func() { _ = db.Close() })
	var schema string
	if db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema) != nil {
		t.Fatal("sync admission fixture schema lookup failed")
	}
	return db, schema
}

// syncDAdmissionUp takes a byte slice of the exact line-delimited Up section:
// from the line after its StatementBegin to the line before Down, so that it
// holds the installation block and the plain statements after it (A79: the
// refusal row's own locator). The StatementEnd line inside it is an SQL
// comment.
func syncDAdmissionUp(source []byte) []byte {
	directives := []string{"-- +goose Up", "-- +goose StatementBegin", "-- +goose StatementEnd",
		"-- +goose Down", "-- +goose StatementBegin", "-- +goose StatementEnd"}
	pos, state, start, end := 0, 0, 0, 0
	for _, line := range bytes.SplitAfter(source, []byte("\n")) {
		directive := string(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r")))
		if strings.HasPrefix(strings.TrimSpace(directive), "-- +goose") {
			if state == len(directives) || directive != directives[state] {
				return nil
			}
			switch state {
			case 1:
				start = pos + len(line)
			case 3:
				end = pos
			}
			state++
		}
		pos += len(line)
	}
	if state != len(directives) || start >= end {
		return nil
	}
	return source[start:end]
}

func syncDAdmissionDraft(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("sync_admission_sql/0004_sync_application_admission.sql")
	syncDAssert(t, err == nil, "binding installation draft could not be read")
	up := syncDAdmissionUp(source)
	syncDAssert(t, len(up) > 0, "binding installation draft has invalid goose framing")
	return string(up)
}

type syncDAdmissionQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var syncDDisposableFixtures sync.Map // *sql.DB → allocator-owned database name

func registerSyncDDisposableFixture(t *testing.T, db *sql.DB, fixture *testenv.DisposablePostgresCluster) {
	t.Helper()
	syncDDisposableFixtures.Store(db, fixture.Database())
	t.Cleanup(func() { syncDDisposableFixtures.Delete(db) })
}

func syncDAdmissionHistory(ctx context.Context, conn syncDAdmissionQueryer, schema string) bool {
	names := []string{"0001_sync_schema.sql", "0002_sync_capture_guards.sql", "0003_sync_principals.sql"}
	for _, stream := range []fs.FS{SyncMigrationFiles(), os.DirFS(".")} {
		entries, err := fs.ReadDir(stream, "sync_migrations")
		if err != nil || !slices.EqualFunc(entries, names, func(e fs.DirEntry, name string) bool {
			return e.Type().IsRegular() && e.Name() == name
		}) {
			return false
		}
	}
	var ok bool
	return conn.QueryRowContext(ctx, fmt.Sprintf(`
SELECT array_agg(version_id ORDER BY version_id) = ARRAY[0,1,2,3]::bigint[]
       AND bool_and(is_applied) FROM %s.witself_sync_schema_version`, pgx.Identifier{schema}.Sanitize())).Scan(&ok) == nil && ok
}

func loadSyncDAdmissionDraft(t *testing.T, db *sql.DB, schema string, disposable bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	private := strings.HasPrefix(schema, "witself_migration_")
	database := ""
	if disposable {
		registered, _ := syncDDisposableFixtures.Load(db)
		database, _ = registered.(string)
		private = os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") == "1" &&
			strings.HasPrefix(database, "witself_principals_") && (private || strings.HasPrefix(schema, "witself_admission_"))
	}
	syncDAssert(t, private, "binding installation fixture is outside the allowed namespace")
	up := syncDAdmissionDraft(t)
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "binding installation fixture connection failed")
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "binding installation fixture transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	var proven bool
	err = tx.QueryRowContext(ctx, `
SELECT n.nspname = $1 AND c.relkind = 'r' AND c.relpersistence = 'p'
  AND c.relowner = n.nspowner
  AND (CASE WHEN $2 <> '' THEN current_database() = $2 AND
        (pg_get_userbyid(c.relowner) = 'witself_sync_owner' OR pg_get_userbyid(c.relowner) = current_user)
       ELSE pg_get_userbyid(c.relowner) = current_user END)
  AND NOT EXISTS (
      SELECT FROM (VALUES
          ('sync_writer_capabilities', 'account_id, principal, capability'),
          ('sync_capture', 'account_id'),
          ('sync_operations', 'account_id, operation_id'),
          ('sync_receipts', 'account_id, operation_id'),
          ('sync_reuse_refusals', 'account_id, operation_id, comparison_key_id, conflicting_commitment'),
          ('sync_tx_admissions', 'account_id, tx_id'),
          ('sync_bundles', 'account_id, bundle_id'),
          ('sync_bundle_operations', 'account_id, bundle_id, member_order'),
          ('sync_finalized_counter', 'account_id, capture_epoch'),
          ('sync_publication_outbox', 'account_id, issuer_stream, through_ordinal')
      ) AS required(relname, columns) WHERE NOT EXISTS (
          SELECT FROM pg_constraint k JOIN pg_class r ON r.oid = k.conrelid
          WHERE r.relnamespace = n.oid AND r.relname = required.relname AND k.contype = 'p'
            AND pg_get_constraintdef(k.oid) = 'PRIMARY KEY (' || required.columns || ')'))
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = to_regclass('witself_sync_schema_version')`, schema, database).Scan(&proven)
	syncDAssert(t, err == nil && proven, "binding installation fixture identity or indexes differ")
	syncDAssert(t, syncDAdmissionHistory(ctx, tx, schema), "binding installation predecessor history differs")
	app := pgx.Identifier{schema}.Sanitize()
	invoker := app + ".witself_test_sync_d_install"
	_, err = tx.ExecContext(ctx, "CREATE FUNCTION "+invoker+`(ddl text) RETURNS void
LANGUAGE plpgsql SET search_path TO pg_catalog, `+app+`, pg_temp
AS $fixture$ BEGIN EXECUTE ddl; END $fixture$`)
	syncDAssert(t, err == nil, "binding installation fixture invoker creation failed")
	_, err = tx.ExecContext(ctx, "SELECT "+invoker+"($1)", up)
	if err != nil && disposable {
		t.Fatal("bind sql draft execution failed")
	}
	syncDAssert(t, err == nil, "binding installation rejected the role-free fixture")
	_, err = tx.ExecContext(ctx, "DROP FUNCTION "+invoker+"(text)")
	syncDAssert(t, err == nil, "binding installation fixture invoker removal failed")
	syncDAssert(t, syncDAdmissionHistory(ctx, tx, schema), "binding installation changed predecessor history")
	syncDAssert(t, tx.Commit() == nil, "binding installation fixture transaction did not commit")
}

func assertSyncDAdmissionCatalog(ctx context.Context, conn syncDAdmissionQueryer, schema string, installed bool) bool {
	var ok bool
	err := conn.QueryRowContext(ctx, `
WITH routines AS (
    SELECT p.*, n.nspname, v.relowner AS expected_owner FROM pg_proc p
    JOIN pg_namespace n ON n.oid = p.pronamespace
    JOIN pg_class v ON v.relnamespace = n.oid AND v.relname = 'witself_sync_schema_version'
    WHERE n.nspname = $1 AND left(p.proname, 7) = 'sync_d_'
), checked AS (
    SELECT DISTINCT proname FROM routines p WHERE p.proowner = p.expected_owner
      AND p.prosecdef AND NOT p.proisstrict AND p.provolatile = 'v' AND p.proparallel = 'u'
      AND p.proretset = (p.proname IN ('sync_d_open', 'sync_d_context', 'sync_d_read', 'sync_d_verifier', 'sync_d_observe',
                                       'sync_d_stage', 'sync_d_reserve'))
      AND (p.proname <> 'sync_d_open' OR pg_get_function_result(p.oid) =
           'TABLE(physical_tx bigint, backend_pid integer, disposition text, original jsonb, candidate_sequence bigint)')
      AND (p.proname <> 'sync_d_context' OR pg_get_function_result(p.oid) =
           'TABLE(original_present boolean, issuer_present boolean)')
      AND (p.proname <> 'sync_d_check_prefix' OR pg_get_function_result(p.oid) = 'bytea')
      AND (p.proname <> 'sync_d_read' OR pg_get_function_result(p.oid) =
           'TABLE(found boolean, op_key text, op_input bytea, body bytea, signature bytea, history jsonb, ordinal bigint, settled_at timestamp with time zone, retain_until timestamp with time zone, prefix_members bytea, prefix_commitment bytea, receipt_status text, receipt_reason text, result_commitment bytea, causal_result bytea)')
      AND (p.proname <> 'sync_d_verifier' OR pg_get_function_result(p.oid) =
           'TABLE(found boolean, public_key bytea, valid_from timestamp with time zone, retired_at timestamp with time zone)')
      AND (p.proname <> 'sync_d_observe' OR pg_get_function_result(p.oid) =
           'TABLE(observed text, prior_id bytea, prior_envelope bytea)')
      AND (p.proname <> 'sync_d_stage' OR pg_get_function_result(p.oid) =
           'TABLE(document jsonb, updated_at timestamp with time zone)')
      AND (p.proname <> 'sync_d_reserve' OR pg_get_function_result(p.oid) =
           'TABLE(ordinal bigint, settled_at timestamp with time zone, previous_prefix bytea)')
      AND p.proconfig = ARRAY['search_path=pg_catalog, ' || quote_ident(p.nspname) || ', pg_temp']
      AND p.proacl IS NOT NULL AND has_function_privilege(p.proowner, p.oid, 'EXECUTE')
      AND NOT EXISTS (SELECT FROM aclexplode(p.proacl) x WHERE x.grantee <> p.proowner)
      AND (p.proname::text, oidvectortypes(p.proargtypes), p.prorettype::regtype::text) IN (
          ('sync_d_preflight', 'text, bytea, text, text, text', 'void'),
          ('sync_d_require', 'text, bytea, bigint, integer, text', 'jsonb'),
          ('sync_d_open', 'text, bytea, text, text, text, jsonb, jsonb, jsonb', 'record'),
          ('sync_d_context', 'text, bytea, bigint, integer, text, text', 'record'),
          ('sync_d_check_prefix', 'text, bytea, bigint, integer, text, bigint', 'bytea'),
          ('sync_d_read', 'text, bytea, bigint, integer, bytea', 'record'),
          ('sync_d_verifier', 'text, bytea, bigint, integer, text, jsonb', 'record'),
          ('sync_d_observe', 'text, bytea, bigint, integer, text, text, text', 'record'),
          ('sync_d_stage', 'text, bytea, bigint, integer, text, text, jsonb, bytea, bytea, bytea, bytea, jsonb, timestamp with time zone, jsonb', 'record'),
          ('sync_d_reserve', 'text, bytea, bigint, integer, text, text, text, jsonb, jsonb, bytea, bytea, jsonb', 'record'),
          ('sync_d_finish', 'text, bytea, bigint, integer, text, text, jsonb, jsonb, bytea, bytea, bytea, bytea, timestamp with time zone, bytea, bytea', 'void'),
          ('sync_d_binding_end_fn', '', 'trigger'))
), trig AS (
    SELECT t.* FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = $1 AND t.tgname = 'sync_d_binding_end'
      AND c.relname = 'sync_writer_capabilities'
)
SELECT CASE WHEN $2 THEN
    (SELECT count(*) FROM routines) = 12 AND (SELECT count(*) FROM checked) = 12
    AND (SELECT count(*) FROM trig) = 1 AND EXISTS (
        SELECT FROM trig t JOIN routines p ON p.oid = t.tgfoid
        WHERE p.proname = 'sync_d_binding_end_fn' AND t.tgtype = 5 AND t.tgconstraint <> 0
          AND t.tgdeferrable AND t.tginitdeferred AND t.tgenabled = 'O')
ELSE NOT EXISTS (SELECT FROM routines) AND NOT EXISTS (SELECT FROM trig) END`, schema, installed).Scan(&ok)
	return err == nil && ok && syncDAdmissionHistory(ctx, conn, schema) && assertSyncDRefusalShape(ctx, conn, schema, installed)
}

func assertSyncDAdmissionTriggerWhen(ctx context.Context, conn syncDAdmissionQueryer, schema string) bool {
	var matches bool
	err := conn.QueryRowContext(ctx, `SELECT
    regexp_replace(split_part(split_part(pg_get_triggerdef(t.oid), ' WHEN (', 2),
        ') EXECUTE FUNCTION ', 1), '(pg_catalog\.)?"?left"?\(', 'left(')
      = '((NOT new.enabled) AND (left(new.capability, 8) = ''$d/open/''::text))'
FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname = 'sync_writer_capabilities' AND t.tgname = 'sync_d_binding_end'`, schema).Scan(&matches)
	return err == nil && matches
}

type syncDInstallCase struct {
	name, setup, refusal string
	statements           []string
}

func syncDInstallationLeaves(t *testing.T, db *sql.DB, schema string, run func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	syncDAssert(t, strings.HasPrefix(schema, "witself_migration_") && syncDAdmissionHistory(ctx, db, schema),
		"binding installation refusal tests could not establish the role-free fixture")
	draft := syncDAdmissionDraft(t)
	app := pgx.Identifier{schema}.Sanitize()
	const ledger = "witself_sync_schema_version"
	dollarSchema := schema + "$fixture"
	dollarApp := pgx.Identifier{dollarSchema}.Sanitize()
	leadingDollarSchema := "$" + schema
	leadingDollarApp := pgx.Identifier{leadingDollarSchema}.Sanitize()
	decoyApp := pgx.Identifier{schema + "_decoy"}.Sanitize()
	movedInformation := pgx.Identifier{schema + "_information"}.Sanitize()
	const systemSchema = "pg_witself_census"
	cases := []syncDInstallCase{
		{"History", "binding installation malformed history setup failed", "binding installation accepted malformed migration history", []string{
			"DELETE FROM " + ledger + " WHERE version_id = 3",
		}},
		{"Unapplied", "binding installation unapplied migration setup failed", "binding installation accepted an unapplied migration", []string{
			"UPDATE " + ledger + " SET is_applied = false WHERE version_id = 3",
		}},
		{"TempShadow", "binding installation temporary shadow setup failed", "binding installation accepted a temporary shadow ledger", []string{
			"CREATE TEMP TABLE " + ledger + " AS SELECT * FROM " + app + "." + ledger,
			"SET LOCAL search_path TO " + app + ", pg_catalog",
		}},
		{"UnloggedVersion", "binding installation unlogged ledger setup failed", "binding installation accepted an unlogged migration ledger", []string{
			"ALTER TABLE " + ledger + " SET UNLOGGED",
		}},
		{"UnloggedRelation", "binding installation unlogged predecessor setup failed", "binding installation accepted an unlogged predecessor relation", []string{
			"ALTER TABLE sync_payload_retirements SET UNLOGGED",
		}},
		{"PredecessorDefiner", "binding installation invoker predecessor setup failed", "binding installation accepted a security-invoker predecessor", []string{
			"ALTER FUNCTION sync_admit(text,text,text) SECURITY INVOKER",
		}},
		{"SchemaWithDollar", "binding installation dollar schema setup failed", "binding installation accepted a dollar in the schema name", []string{
			"ALTER SCHEMA " + app + " RENAME TO " + dollarApp,
			"SET LOCAL search_path TO " + dollarApp + ", pg_catalog, pg_temp",
		}},
		// A40: the dollar at the first position of the name, the boundary that
		// a leading "$body$" would reach.
		{"SchemaLeadingDollar", "binding installation leading dollar schema setup failed", "binding installation accepted a leading dollar in the schema name", []string{
			"ALTER SCHEMA " + app + " RENAME TO " + leadingDollarApp,
			"SET LOCAL search_path TO " + leadingDollarApp + ", pg_catalog, pg_temp",
		}},
		// Census (A33): each case leaves exactly one installer conjunct to refuse.
		{"RelationElsewhere", "binding installation relocated predecessor setup failed", "binding installation accepted a predecessor relation found only in another schema", []string{
			"CREATE SCHEMA " + decoyApp,
			"CREATE TABLE " + decoyApp + ".sync_payload_retirements (LIKE sync_payload_retirements)",
			"ALTER TABLE sync_payload_retirements RENAME TO sync_payload_retirements_moved",
		}},
		{"RelationKind", "binding installation predecessor view setup failed", "binding installation accepted a view in place of a predecessor relation", []string{
			"ALTER TABLE sync_payload_retirements RENAME TO sync_payload_retirements_moved",
			"CREATE VIEW sync_payload_retirements AS SELECT * FROM sync_payload_retirements_moved",
		}},
		{"MissingRoutine", "binding installation renamed predecessor routine setup failed", "binding installation accepted a missing predecessor routine", []string{
			"ALTER FUNCTION sync_seal(text,bigint,bytea) RENAME TO sync_seal_moved",
		}},
		{"LedgerView", "binding installation ledger view setup failed", "binding installation accepted a view as the migration ledger", []string{
			"ALTER TABLE " + ledger + " RENAME TO witself_sync_schema_version_moved",
			"CREATE VIEW " + ledger + " AS SELECT * FROM witself_sync_schema_version_moved",
		}},
		{"InformationSchema", "binding installation information schema setup failed", "binding installation accepted the information schema", []string{
			"ALTER SCHEMA information_schema RENAME TO " + movedInformation,
			"ALTER SCHEMA " + app + " RENAME TO information_schema",
			"SET LOCAL search_path TO information_schema, pg_catalog, pg_temp",
		}},
		{"SystemPrefix", "binding installation system prefix setup failed", "binding installation accepted a schema with the system prefix", []string{
			"SET LOCAL allow_system_table_mods TO on",
			"ALTER SCHEMA " + app + " RENAME TO " + systemSchema,
			"SET LOCAL search_path TO " + systemSchema + ", pg_catalog, pg_temp",
		}},
	}
	checked := map[string]string{"SchemaWithDollar": dollarSchema, "SchemaLeadingDollar": leadingDollarSchema, "InformationSchema": "information_schema", "SystemPrefix": systemSchema}
	t.Run("Install", func(t *testing.T) {
		for _, tc := range cases {
			run(t, tc.name, func(t *testing.T) {
				tx := syncDInstallTx(t, db, schema)
				for _, statement := range tc.statements {
					_, err := tx.ExecContext(t.Context(), statement)
					syncDAssert(t, err == nil, tc.setup)
				}
				checkedSchema := schema
				if renamed, ok := checked[tc.name]; ok {
					checkedSchema = renamed
				}
				if tc.name == "TempShadow" {
					var shadows bool
					err := tx.QueryRowContext(t.Context(), `SELECT to_regclass('witself_sync_schema_version')
						= to_regclass('pg_temp.witself_sync_schema_version')`).Scan(&shadows)
					syncDAssert(t, err == nil && shadows, "binding installation fixture did not resolve the temporary ledger first")
				}
				syncDInstallRefusal(t, tx, checkedSchema, draft, "D0003", "[[], []]", tc.refusal)
			})
		}
		run(t, "Repeat", func(t *testing.T) {
			tx := syncDInstallTx(t, db, schema)
			_, err := tx.ExecContext(t.Context(), draft)
			syncDAssert(t, err == nil, "binding reinstallation fixture could not install the draft")
			syncDAssert(t, assertSyncDAdmissionCatalog(t.Context(), tx, schema, true), "binding reinstallation fixture catalog differs before repeat")
			before := syncDInstallCensus(t, tx, schema, "binding reinstallation catalog census before the repeat failed")
			syncDInstallRefusal(t, tx, schema, draft, "42723", before, "binding reinstallation did not report duplicate function")
		})
		syncDInstallElementLeaves(t, db, schema, draft, run)
		syncDInstallRefusalRowLeaf(t, db, schema, draft, run)
	})
}

func syncDPrincipalInstallationLeaves(t *testing.T, db *sql.DB, schema, outsider string, run func(string, func(*testing.T))) {
	t.Helper()
	var database string
	registered, _ := syncDDisposableFixtures.Load(db)
	err := db.QueryRowContext(t.Context(), "SELECT current_database()").Scan(&database)
	syncDAssert(t, err == nil && database == registered && strings.HasPrefix(database, "witself_principals_") &&
		os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") == "1" && strings.HasPrefix(schema, "witself_admission_"),
		"binding principal installation refusal tests require the disposable fixture")
	draft := syncDAdmissionDraft(t)
	app, grantee := pgx.Identifier{schema}.Sanitize(), pgx.Identifier{outsider}.Sanitize()
	cases := []syncDInstallCase{
		{"RelationOwner", "binding installation relation ownership setup failed", "binding installation accepted a relation owned by another role", []string{
			"ALTER TABLE sync_payload_retirements OWNER TO " + grantee,
		}},
		{"UnauthorizedOwner", "binding installation unauthorized ownership setup failed", "binding installation accepted an unauthorized schema owner", []string{
			syncDTransferPredecessors(grantee), "ALTER SCHEMA " + app + " OWNER TO " + grantee,
		}},
		{"NamespaceOwner", "binding installation canonical namespace setup failed", "binding installation accepted a canonical role with a different schema owner", []string{
			"ALTER SCHEMA " + app + " OWNER TO " + grantee,
		}},
		{"ExtraACL", "binding installation default function ACL setup failed", "binding installation accepted an extra default EXECUTE grantee", []string{
			"ALTER DEFAULT PRIVILEGES IN SCHEMA " + app + " GRANT EXECUTE ON FUNCTIONS TO " + grantee,
		}},
		// Census (A33, M1): a predecessor routine of another owner.
		{"RoutineOwner", "binding installation routine ownership setup failed", "binding installation accepted a predecessor routine owned by another role", []string{
			"ALTER FUNCTION sync_seal(text,bigint,bytea) OWNER TO " + grantee,
		}},
	}
	for _, tc := range cases {
		run("Install/"+tc.name, func(t *testing.T) {
			tx := syncDInstallTx(t, db, schema)
			for _, statement := range tc.statements {
				_, err := tx.ExecContext(t.Context(), statement)
				syncDAssert(t, err == nil, tc.setup)
			}
			syncDInstallRefusal(t, tx, schema, draft, "D0003", "[[], []]", tc.refusal)
		})
	}
	// Census (A33): the canonical-owner branch with an installer that is not the
	// owner. Without it nothing fails when that branch is removed.
	run("Install/OtherInstaller", func(t *testing.T) {
		tx := syncDInstallTx(t, db, schema)
		var installer string
		err := tx.QueryRowContext(t.Context(), "SELECT current_user").Scan(&installer)
		syncDAssert(t, err == nil && installer != "witself_sync_owner", "binding installation fixture installer is the canonical owner")
		_, err = tx.ExecContext(t.Context(), draft)
		syncDAssert(t, err == nil, "binding installation refused an installer other than the canonical owner")
		var owned bool
		err = tx.QueryRowContext(t.Context(), `SELECT count(*) = 12 AND bool_and(pg_get_userbyid(p.proowner) = 'witself_sync_owner')
			FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = $1 AND left(p.proname, 7) = 'sync_d_'`, schema).Scan(&owned)
		syncDAssert(t, err == nil && owned, "binding installation by another installer left a routine with another owner")
	})
}

// Keep all predecessor owners equal for the unauthorized-owner case, so
// the per-object checks cannot mask a missing installer owner check.
func syncDTransferPredecessors(grantee string) string {
	return `DO $ownership$
DECLARE item record;
BEGIN
    FOR item IN
        SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = current_schema() AND c.relkind = 'r'
          AND c.relowner = 'witself_sync_owner'::regrole
    LOOP
        EXECUTE format('ALTER TABLE %I.%I OWNER TO ` + grantee + `', current_schema(), item.relname);
    END LOOP;
    FOR item IN
        SELECT p.oid::regprocedure AS routine FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = current_schema() AND p.prokind = 'f'
          AND p.proowner = 'witself_sync_owner'::regrole
    LOOP
        EXECUTE format('ALTER FUNCTION %s OWNER TO ` + grantee + `', item.routine);
    END LOOP;
END
$ownership$;`
}

func syncDInstallTx(t *testing.T, db *sql.DB, schema string) *sql.Tx {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "binding installation refusal transaction did not begin")
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.ExecContext(ctx, "SET LOCAL search_path TO "+pgx.Identifier{schema}.Sanitize()+", pg_catalog, pg_temp")
	syncDAssert(t, err == nil, "binding installation refusal search path setup failed")
	return tx
}

func syncDInstallCensus(t *testing.T, tx *sql.Tx, schema, failure string) string {
	t.Helper()
	var state string
	err := tx.QueryRowContext(t.Context(), `WITH selected AS (
        SELECT oid FROM pg_namespace WHERE nspname = $1 OR oid = pg_my_temp_schema()
    ) SELECT jsonb_build_array(
        COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY p.oid) FROM pg_proc p
            WHERE p.pronamespace IN (SELECT oid FROM selected) AND left(p.proname, 7) = 'sync_d_'), '[]'::jsonb),
        COALESCE((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.oid) FROM pg_trigger t
            JOIN pg_class c ON c.oid = t.tgrelid
            WHERE c.relnamespace IN (SELECT oid FROM selected) AND t.tgname = 'sync_d_binding_end'), '[]'::jsonb))::text`,
		schema).Scan(&state)
	syncDAssert(t, err == nil, failure)
	return state
}

func syncDInstallRefusal(t *testing.T, tx *sql.Tx, schema, draft, state, before, fatal string) {
	t.Helper()
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, "SAVEPOINT bind_install_attempt")
	syncDAssert(t, err == nil, "binding installation refusal savepoint failed")
	_, err = tx.ExecContext(ctx, draft)
	syncDAssert(t, syncTestSQLState(err) == state, fatal)
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT bind_install_attempt")
	syncDAssert(t, err == nil, "binding installation refusal savepoint rollback failed")
	syncDAssert(t, syncDInstallCensus(t, tx, schema, "binding installation refusal catalog census after the attempt failed") == before,
		"binding installation refusal changed the routine or trigger catalog")
}
