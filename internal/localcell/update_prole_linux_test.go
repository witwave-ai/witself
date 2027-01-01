package localcell

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
	"golang.org/x/sys/unix"
)

func TestUpdateProofRoleSQLText(t *testing.T) {
	deadline := time.Date(2035, time.June, 1, 2, 3, 4, 0, time.UTC)
	create := updateProofCreate("fixture-password", deadline)
	for _, row := range []struct{ name, fragment string }{
		{"name", "CREATE ROLE witself_update_proof"},
		{"login", " LOGIN "},
		{"no_inherit", " NOINHERIT"},
		{"no_superuser", " NOSUPERUSER"},
		{"no_create_role", " NOCREATEROLE"},
		{"no_create_database", " NOCREATEDB"},
		{"no_replication", " NOREPLICATION"},
		{"no_bypass_rls", " NOBYPASSRLS"},
		{"connection_limit", " CONNECTION LIMIT 2"},
		{"deadline", " VALID UNTIL '2035-06-01T02:03:04Z'"},
		{"password", " PASSWORD 'fixture-password'"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !strings.Contains(create, row.fragment) {
				t.Fatal("role definition omitted the required clause")
			}
		})
	}
	for _, row := range []struct{ name, actual, want string }{
		{"connect", updateProofGrants[0], "GRANT CONNECT ON DATABASE witself TO witself_update_proof"},
		{"schema_usage", updateProofGrants[1], "GRANT USAGE ON SCHEMA public TO witself_update_proof"},
		{"versions", updateProofGrants[2], "GRANT SELECT (id, version_id, is_applied) ON public.goose_db_version, public.witself_sync_schema_version TO witself_update_proof"},
		{"account", updateProofGrants[3], "GRANT SELECT (id, status, is_default) ON public.accounts TO witself_update_proof"},
		{"drop_owned_restrict", updateProofDropOwned, "DROP OWNED BY witself_update_proof"},
		{"drop_role", updateProofDropRole, "DROP ROLE witself_update_proof"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.actual != row.want {
				t.Fatal("role SQL changed its exact scope")
			}
		})
	}
	if len(updateProofGrants) != 4 {
		t.Fatal("proof role has an unexpected grant statement")
	}
}

func TestUpdateProofRoleNative(t *testing.T) {
	schemas := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGProof}, schemas)
	ctx, start, process := f.ctx, f.start, f.process
	account := setupUpdateProofNativeSchema(t, f)
	bootstrap := updateSQLNativeBootstrap(ctx, t, start, process, f.socketDir)
	t.Cleanup(func() { _ = bootstrap.Close(ctx) })
	testUpdateProofNativeIdentity(ctx, t, f, bootstrap)
	deadline := time.Now().Add(3 * time.Minute).Truncate(time.Microsecond)
	var previousPassword string
	create := func(t *testing.T) string {
		t.Helper()
		password, err := f.store.createUpdateProofRole(ctx, start, process, f.inc, deadline)
		if err != nil || password == "" || password == previousPassword {
			t.Fatal("could not create a fresh proof login credential")
		}
		previousPassword = password
		return password
	}
	t.Run("foreign_role_left_alone", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, bootstrap, "CREATE ROLE witself_update_proof")
		before := updateProofNativeOID(ctx, t, bootstrap)
		if password, err := f.store.createUpdateProofRole(ctx, start, process, f.inc, deadline); err == nil || password != "" {
			t.Fatal("creation accepted a foreign role with the reserved name")
		}
		if updateProofNativeOID(ctx, t, bootstrap) != before {
			t.Fatal("creation modified the foreign role")
		}
		updateSQLNativeExec(ctx, t, bootstrap, updateProofDropRole)
	})
	t.Run("foreign_start_time", func(t *testing.T) {
		foreign := f.inc
		foreign.Started++
		if password, err := f.store.createUpdateProofRole(ctx, start, process, foreign, deadline); err == nil || password != "" {
			updateSQLNativeExec(ctx, t, bootstrap, updateProofDropOwned)
			updateSQLNativeExec(ctx, t, bootstrap, updateProofDropRole)
			t.Fatal("creation used an unverified start time")
		}
	})
	t.Run("expired_deadline", func(t *testing.T) {
		if password, err := f.store.createUpdateProofRole(ctx, start, process, f.inc, time.Now().Add(-time.Second)); err == nil || password != "" {
			updateSQLNativeExec(ctx, t, bootstrap, updateProofDropOwned)
			updateSQLNativeExec(ctx, t, bootstrap, updateProofDropRole)
			t.Fatal("creation accepted an expired proof deadline")
		}
	})
	testUpdateProofNativeRemovalCuts(t, f, bootstrap, create)

	updateSQLNativeExec(ctx, t, bootstrap, "ALTER ROLE localcell SET log_statement = 'all'")
	password := create(t)
	oid := updateProofNativeOID(ctx, t, bootstrap)
	verifier := updateProofNativeValue(ctx, t, bootstrap, "SELECT rolpassword FROM pg_authid WHERE rolname='witself_update_proof'")
	t.Run("deadline", func(t *testing.T) {
		actual := updateProofNativeValue(ctx, t, bootstrap, "SELECT (extract(epoch FROM rolvaliduntil)*1000000)::bigint::text FROM pg_roles WHERE rolname='witself_update_proof'")
		if actual != strconv.FormatInt(deadline.UnixMicro(), 10) {
			t.Fatal("catalogue expiry differs from the proof deadline")
		}
	})
	t.Run("role_catalogue", func(t *testing.T) {
		const role = `SELECT rolcanlogin AND rolconnlimit=2
 AND NOT (rolsuper OR rolinherit OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
 AND NOT EXISTS (SELECT FROM pg_auth_members WHERE r.oid IN (roleid,member,grantor))
 AND NOT EXISTS (SELECT FROM pg_db_role_setting WHERE setrole=r.oid)
 FROM pg_roles r WHERE rolname='witself_update_proof'`
		if updateProofNativeValue(ctx, t, bootstrap, role) != "t" {
			t.Fatal("the role catalogue contains unexpected attributes, membership, or settings")
		}
	})
	t.Run("credential_logging", func(t *testing.T) {
		logged := updateSQLNativeBootstrap(ctx, t, start, process, f.socketDir)
		updateSQLNativeExec(ctx, t, logged, "SELECT 1 /* proof fixture log control */")
		closeUpdateSQLNativeBootstrap(ctx, t, logged)
		testUpdateProofNativeLog(t, f, password, verifier)
	})
	updateSQLNativeExec(ctx, t, bootstrap, "ALTER ROLE localcell RESET log_statement")
	t.Run("four_readings", func(t *testing.T) { testUpdateProofNativeReadings(t, f, schemas, account, password) })
	reader, err := connectUpdateProofNative(ctx, f.socketDir, process, password)
	if err != nil {
		t.Fatal("the proof login was refused on the first start")
	}
	t.Cleanup(func() { _ = reader.Close(ctx) })
	t.Run("third_connection", func(t *testing.T) {
		second, err := connectUpdateProofNative(ctx, f.socketDir, process, password)
		if err != nil {
			t.Fatal("the second proof connection was refused")
		}
		defer closeUpdateSQLNativeBootstrap(ctx, t, second)
		third, err := connectUpdateProofNative(ctx, f.socketDir, process, password)
		if third != nil {
			_ = third.Close(ctx)
		}
		if updateProofSQLState(err) != "53300" {
			t.Fatal("the third proof connection was not refused at the role limit")
		}
	})
	testUpdateProofNativeDenied(ctx, t, bootstrap, reader)
	testUpdateProofNativeRights(ctx, t, bootstrap)
	for _, edit := range updateProofNativeResidues {
		t.Run("target_refuses_"+edit.name, func(t *testing.T) {
			updateSQLNativeExec(ctx, t, reader, edit.add)
			defer updateSQLNativeExec(ctx, t, reader, edit.remove)
			if _, _, err := observeUpdateSQL(ctx, bootstrap, 0); err == nil {
				t.Fatal("target evidence accepted proof role residue")
			}
		})
	}
	t.Run("target_refuses_default_grant", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, bootstrap, "ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO witself_update_proof")
		defer updateSQLNativeExec(ctx, t, bootstrap, "ALTER DEFAULT PRIVILEGES REVOKE SELECT ON TABLES FROM witself_update_proof")
		if _, _, err := observeUpdateSQL(ctx, bootstrap, 0); err == nil {
			t.Fatal("target evidence accepted a default grant to the proof role")
		}
	})
	testUpdateProofNativeStartupCatalog(t, f, bootstrap, oid)
	target, err := f.store.recordUpdateSQL(ctx, start, process, f.inc, false, nil)
	if err != nil || target.Reading.ProofOID != oid {
		t.Fatal("could not publish valid target evidence")
	}
	waitUpdateSQLNativeBackend(ctx, t, target.Reading.Backend)
	t.Run("departure_required", func(t *testing.T) {
		if f.store.removeUpdateProofRole(ctx, start, process, f.inc, func() bool { return false }) == nil {
			t.Fatal("role removal accepted unproved program departure")
		}
		if updateProofNativeOID(ctx, t, bootstrap) != oid {
			t.Fatal("role removal changed the role before program departure")
		}
	})
	for _, edit := range updateProofNativeResidues {
		updateSQLNativeExec(ctx, t, reader, edit.add)
	}
	closeUpdateSQLNativeBootstrap(ctx, t, reader)
	closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)
	testUpdateProofNativeRecovery(t, f, password, target)
}

const updateProofNativeRevokeCoreSelect = "REVOKE SELECT ON public.goose_db_version FROM witself_sync_server"

func testUpdateProofNativeStartupCatalog(t *testing.T, f updatePGNativeFixture, bootstrap *pgconn.PgConn, oid uint32) {
	t.Helper()
	dir := f.store.cell.path("journal", "updates", f.start.intent.Scope.Operation)
	targetPath := filepath.Join(dir, updateSQLTargetName)
	for _, row := range []struct{ name, edit, repair string }{
		{"missing_server_core_select", updateProofNativeRevokeCoreSelect, installerStartupAccessGrantSQL},
		{"missing_server_capacity_column_update", "REVOKE UPDATE (admission_bytes) ON public.agent_email_cell_storage_capacity FROM witself_sync_server", installerStartupAccessGrantSQL},
		{"extra_server_capacity_column_update", "GRANT UPDATE (retained_bytes) ON public.agent_email_cell_storage_capacity TO witself_sync_server", "REVOKE UPDATE (retained_bytes) ON public.agent_email_cell_storage_capacity FROM witself_sync_server"},
		{"wrong_sync_function_owner", "ALTER FUNCTION public.capture_lock_key(text) OWNER TO localcell", "ALTER FUNCTION public.capture_lock_key(text) OWNER TO witself_sync_owner"},
		{"public_sync_function_execute", "GRANT EXECUTE ON FUNCTION public.witself_sync_writer_guard() TO PUBLIC", "REVOKE EXECUTE ON FUNCTION public.witself_sync_writer_guard() FROM PUBLIC"},
		{"owner_login", "ALTER ROLE witself_sync_owner LOGIN", "ALTER ROLE witself_sync_owner NOLOGIN"},
		{"owner_membership", "GRANT witself_sync_snapshot TO witself_sync_owner", "REVOKE witself_sync_snapshot FROM witself_sync_owner"},
		{"migrator_second_membership", "GRANT witself_sync_snapshot TO witself_sync_migrator", "REVOKE witself_sync_snapshot FROM witself_sync_migrator"},
	} {
		t.Run("target_refuses_"+row.name, func(t *testing.T) {
			// Clear the fixture record so the next row must also observe the
			// database before it can obtain target evidence.
			t.Cleanup(func() {
				if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("could not clear the native fixture target record")
				}
			})
			updateSQLNativeExec(f.ctx, t, bootstrap, row.edit)
			reading, err := f.store.recordUpdateSQL(f.ctx, f.start, f.process, f.inc, false, nil)
			updateSQLNativeExec(f.ctx, t, bootstrap, row.repair)
			if err != errUpdateSQL || reading != (update.SQLEvidence{}) {
				t.Error("startup catalog defect did not refuse target evidence")
			}
			for _, path := range []string{targetPath, filepath.Join(dir, ".pending-"+updateSQLTargetName)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("startup catalog defect left a target evidence file")
				}
			}
			reading, err = f.store.recordUpdateSQL(f.ctx, f.start, f.process, f.inc, false, nil)
			if err != nil || reading.Reading.ProofOID != oid {
				t.Fatal("startup catalog repair did not publish target evidence")
			}
			waitUpdateSQLNativeBackend(f.ctx, t, reading.Reading.Backend)
		})
	}
}

func testUpdateProofNativeIdentity(ctx context.Context, t *testing.T, f updatePGNativeFixture, bootstrap *pgconn.PgConn) {
	t.Helper()
	arguments := [][]byte{[]byte("localcell"), []byte("witself"), []byte(updateSQLMarker(f.start.intent.Scope)), []byte(f.copyDir),
		strconv.AppendInt(nil, f.inc.Started, 10), []byte(filepath.Join(f.profileDir, updatePGHBA)), []byte(f.start.inventory.system)}
	t.Run("private_server_identity", func(t *testing.T) {
		if !updateProofBool(ctx, bootstrap, updateProofIdentity, arguments...) {
			t.Fatal("the native private server did not satisfy its identity check")
		}
		for i, row := range []struct{ name, change string }{
			{"bootstrap_role", "different"},
			{"database", "different"},
			{"operation_marker", "update-ZZZZZZZZZZZZZZZZZZZZZZZZZZ"},
			{"data_directory", "/different"},
			{"start_time", "1"},
			{"access_file", "/different"},
			{"control_system", "1"},
		} {
			t.Run(row.name, func(t *testing.T) {
				changed := append([][]byte(nil), arguments...)
				changed[i] = []byte(row.change)
				if updateProofBool(ctx, bootstrap, updateProofIdentity, changed...) {
					t.Fatal("a foreign identity coordinate satisfied the private server check")
				}
			})
		}
	})
}

func testUpdateProofNativeRecovery(t *testing.T, f updatePGNativeFixture, password string, target update.SQLEvidence) {
	t.Helper()
	ctx, oid := f.ctx, target.Reading.ProofOID
	updateHoldCheck(t, unix.PidfdSendSignal(int(f.process.Handle.Fd()), unix.SIGKILL, nil, 0))
	gone := f.prove(updateExitCommit)
	recovery := f.start
	recovery.intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	recovery.roles = []updatePGRole{updatePGBootstrap}
	recovered, inc, err := f.store.recoverUpdatePostgres(ctx, recovery, gone)
	f.register(recovered)
	updateHoldCheck(t, err)
	t.Run("recovery_bootstrap_only", func(t *testing.T) {
		session := updateSQLNativeBootstrap(ctx, t, recovery, recovered, f.socketDir)
		defer closeUpdateSQLNativeBootstrap(ctx, t, session)
		if updateProofNativeOID(ctx, t, session) != oid {
			t.Fatal("the cut did not retain the proof role for access-file testing")
		}
		proofSession, err := connectUpdateProofNative(ctx, f.socketDir, recovered, password)
		if proofSession != nil {
			_ = proofSession.Close(ctx)
		}
		if updateProofSQLState(err) != "28000" {
			t.Fatal("recovery did not refuse the surviving proof login at authentication")
		}
	})
	departed := func() bool { return true }
	updateHoldCheck(t, f.store.removeUpdateProofRole(ctx, recovery, recovered, inc, departed))
	updateHoldCheck(t, f.store.removeUpdateProofRole(ctx, recovery, recovered, inc, departed))
	after := updateSQLNativeBootstrap(ctx, t, recovery, recovered, f.socketDir)
	defer func() { _ = after.Close(ctx) }()
	assertUpdateProofNativeAbsent(ctx, t, after, oid)
	t.Run("replacement_role_left_alone", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, after, "CREATE ROLE witself_update_proof")
		defer updateSQLNativeExec(ctx, t, after, updateProofDropRole)
		replacement := updateProofNativeOID(ctx, t, after)
		if replacement == oid || f.store.removeUpdateProofRole(ctx, recovery, recovered, inc, departed) == nil {
			t.Fatal("cleanup accepted a replacement role")
		}
		if updateProofNativeOID(ctx, t, after) != replacement {
			t.Fatal("cleanup modified the replacement role")
		}
	})
	t.Run("final_ignores_missing_server_core_select", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, after, updateProofNativeRevokeCoreSelect)
		closeUpdateSQLNativeBootstrap(ctx, t, after)
		final, err := f.store.recordUpdateSQL(ctx, recovery, recovered, inc, true, departed)
		if err != nil || !final.Follows(target) || final.Reading.ProofOID != 0 {
			t.Fatal("startup catalog defect prevented final evidence")
		}
	})
}

func setupUpdateProofNativeSchema(t *testing.T, f updatePGNativeFixture) string {
	t.Helper()
	ctx := f.ctx
	bootstrap := updateSQLNativeBootstrap(ctx, t, f.start, f.process, f.socketDir)
	for _, role := range installerRoleNames() {
		login := " LOGIN"
		if role == string(store.SyncPrincipalOwner) {
			login = " NOLOGIN"
		}
		updateSQLNativeExec(ctx, t, bootstrap, "CREATE ROLE "+role+login+" NOINHERIT")
	}
	updateSQLNativeExec(ctx, t, bootstrap, `GRANT witself_sync_owner TO witself_sync_migrator;
ALTER DATABASE witself OWNER TO witself_sync_owner;
ALTER SCHEMA public OWNER TO witself_sync_owner;
REVOKE CREATE ON SCHEMA public FROM PUBLIC`)
	closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)

	dir, err := openUpdatePGDir(unix.AT_FDCWD, f.socketDir)
	updateHoldCheck(t, err)
	defer func() { _ = dir.Close() }()
	address := url.URL{Scheme: "postgres", User: url.UserPassword("localcell", f.start.password), Path: "/" + localDatabaseName}
	address.RawQuery = url.Values{"host": {filepath.Dir(updatePGSocketPath(dir))}, "sslmode": {"disable"}, "role": {"witself_sync_owner"}}.Encode()
	database, err := store.Open(ctx, address.String())
	if err != nil {
		t.Fatal("could not open the private migration fixture")
	}
	defer database.Close()
	if database.MigrateContext(ctx) != nil {
		t.Fatal("could not apply the current core schema")
	}
	if database.MigrateSync(ctx) != nil {
		t.Fatal("could not apply the current sync schema")
	}
	const account = "account" // The native preparation plan is bound to this account.
	bootstrap = updateSQLNativeBootstrap(ctx, t, f.start, f.process, f.socketDir)
	updateSQLNativeExec(ctx, t, bootstrap, installerStartupAccessGrantSQL)
	updateSQLNativeExec(ctx, t, bootstrap, `INSERT INTO public.accounts(id,is_default,display_name) VALUES ('account',true,'proof fixture');
CREATE TYPE public.proof_fixture_type AS ENUM ('entry');
REVOKE USAGE ON TYPE public.proof_fixture_type FROM PUBLIC;
CREATE FUNCTION public.proof_fixture_function() RETURNS integer LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
REVOKE EXECUTE ON FUNCTION public.proof_fixture_function() FROM PUBLIC`)
	closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)
	return account
}

func connectUpdateProofNative(ctx context.Context, socketDir string, process updateLaunchedProcess, password string) (*pgconn.PgConn, error) {
	dir, err := openUpdatePGDir(unix.AT_FDCWD, socketDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	config, err := updatePGClientConfig(password)
	if err != nil {
		return nil, err
	}
	config.User = updateProofRole
	config.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, _, err := dialUpdatePG(ctx, dir, process)
		return conn, err
	}
	return pgconn.ConnectConfig(ctx, config)
}

func updateProofNativeValue(ctx context.Context, t *testing.T, session *pgconn.PgConn, sql string) string {
	t.Helper()
	results, err := session.Exec(ctx, sql).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 || len(results[0].Rows[0][0]) == 0 {
		t.Fatal("expected exactly one native role catalogue value")
	}
	return string(results[0].Rows[0][0])
}

func updateProofNativeOID(ctx context.Context, t *testing.T, session *pgconn.PgConn) uint32 {
	t.Helper()
	raw := updateProofNativeValue(ctx, t, session, "SELECT oid::text FROM pg_roles WHERE rolname='witself_update_proof'")
	oid, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || oid == 0 {
		t.Fatal("the native proof role lacks a valid catalogue identity")
	}
	return uint32(oid)
}

func updateProofSQLState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func testUpdateProofNativeReadings(t *testing.T, f updatePGNativeFixture, schemas update.Schemas, account, password string) {
	t.Helper()
	dir, err := openUpdatePGDir(unix.AT_FDCWD, f.socketDir)
	updateHoldCheck(t, err)
	defer func() { _ = dir.Close() }()
	scope := f.start.intent.Scope
	marker := probe.Marker(updateSQLMarker(scope))
	deadline := time.Now().Add(15 * time.Second)
	for _, role := range []string{probe.ServerRole, probe.WorkerRole} {
		t.Run(role, func(t *testing.T) {
			identity := probe.Process{Role: role, Image: "native-fixture-image", Instance: "native-fixture-instance"}
			binding := probe.Binding{Installation: scope.Installation, Operation: scope.Operation,
				Attempt: f.process.Attempt, Generation: uint64(scope.Generation), Challenge: "native-fixture-challenge", Process: identity,
				Candidate: probe.Candidate{Identity: scope.Candidate, Database: localDatabaseName, Role: updateProofRole, DefaultAccount: account, Marker: marker}}
			answers, backend := 0, 0
			request := probe.Request{Binding: binding, Process: identity, Deadline: deadline, HoldDeadline: deadline.Add(time.Second),
				Core: schemas.Core, Sync: schemas.Sync,
				Acquire: probe.Dial(probe.DialInput{Directory: dir, Socket: updatePGSocketName, Candidate: scope.Candidate,
					Database: localDatabaseName, User: updateProofRole, Password: []byte(password), Marker: marker,
					PostmasterPID: f.process.PID, PostmasterCreation: f.process.Identity, PostmasterStart: f.inc.Started}),
				Channel: probe.Channel{
					TakeGrant: func(context.Context) (probe.Grant, error) {
						return probe.Grant{Binding: binding, Expires: deadline}, nil
					},
					CheckCurrent: func(_ context.Context, actual probe.Binding) bool { return actual == binding },
					SendAnswer: func(_ context.Context, answer probe.Answer) error {
						answers++
						backend = int(answer.Proof.BackendPID)
						if answer.Proof.Role != updateProofRole || answer.Proof.SessionRole != updateProofRole || !answer.Proof.ReadOnly ||
							answer.Proof.Core != schemas.Core || answer.Proof.Sync != schemas.Sync || answer.Proof.DefaultAccount != account {
							t.Fatal("the proof did not observe all four readings")
						}
						return nil
					},
					NextRequest: func(context.Context) (probe.HoldRequest, error) {
						return probe.HoldRequest{Kind: probe.RequestRelease}, nil
					},
					SendSample: func(context.Context, probe.Sample) error { return nil },
				}}
			if got := probe.Run(f.ctx, role, request); got != probe.Released || answers != 1 {
				t.Fatalf("restricted proof returned outcome %d with %d answers", got, answers)
			}
			waitUpdateSQLNativeBackend(f.ctx, t, backend)
		})
	}
}

func testUpdateProofNativeLog(t *testing.T, f updatePGNativeFixture, password, verifier string) {
	t.Helper()
	log := filepath.Join(filepath.Dir(f.profileDir), updateProcessLogName)
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		content, err := os.ReadFile(log)
		if err != nil {
			t.Fatal("the native postmaster log is unreadable")
		}
		if bytes.Contains(content, []byte(password)) || bytes.Contains(content, []byte(verifier)) {
			t.Fatal("the native postmaster log contains a proof credential")
		}
		if bytes.Contains(content, []byte("proof fixture log control")) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the native postmaster log did not capture the positive control statement")
}

var updateProofNativeResidues = [...]struct {
	name, add, remove string
}{
	{"setting", "ALTER ROLE witself_update_proof SET statement_timeout='5s'", "ALTER ROLE witself_update_proof RESET statement_timeout"},
	{"default_right", "ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC", "ALTER DEFAULT PRIVILEGES GRANT EXECUTE ON FUNCTIONS TO PUBLIC"},
	{"large_object", "SELECT pg_catalog.lo_create(41897::oid)", "SELECT pg_catalog.lo_unlink(41897::oid)"},
}

func testUpdateProofNativeDenied(ctx context.Context, t *testing.T, bootstrap, reader *pgconn.PgConn) {
	t.Helper()
	t.Run("persistent_create_and_write", func(t *testing.T) {
		for _, row := range []struct{ name, sql string }{
			{"schema", "CREATE SCHEMA proof_forbidden"},
			{"table", "CREATE TABLE public.proof_forbidden (id integer)"},
			{"sequence", "CREATE SEQUENCE public.proof_forbidden"},
			{"type", "CREATE TYPE public.proof_forbidden AS ENUM ('entry')"},
			{"function", "CREATE FUNCTION public.proof_forbidden() RETURNS integer LANGUAGE sql AS 'SELECT 1'"},
			{"role", "CREATE ROLE proof_forbidden"},
			{"update", "UPDATE public.accounts SET status='active' WHERE false"},
			{"non_proof_function", "SELECT public.proof_fixture_function()"},
		} {
			t.Run(row.name, func(t *testing.T) { assertUpdateProofPermissionDenied(ctx, t, reader, row.sql) })
		}
	})
	t.Run("other_tables_and_sequences", func(t *testing.T) {
		const inventory = `SELECT format('%I.%I',nspname,relname), relkind::text
FROM pg_class JOIN pg_namespace n ON n.oid=relnamespace
WHERE nspname !~ '^pg_' AND nspname<>'information_schema' AND relkind IN ('r','p','v','m','f','S')
 AND (nspname<>'public' OR relname NOT IN ('accounts','goose_db_version','witself_sync_schema_version'))
ORDER BY 1`
		results, err := bootstrap.Exec(ctx, inventory).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) < 2 {
			t.Fatal("could not enumerate the real relation inventory")
		}
		for i, row := range results[0].Rows {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				assertUpdateProofPermissionDenied(ctx, t, reader, "SELECT * FROM "+string(row[0])+" LIMIT 0")
				if string(row[1]) == "S" {
					assertUpdateProofPermissionDenied(ctx, t, reader, "SELECT nextval('"+strings.ReplaceAll(string(row[0]), "'", "''")+"')")
				}
			})
		}
	})
	for _, row := range []struct{ name, sql string }{
		{"ungranted_account_column", "SELECT display_name FROM public.accounts"},
		{"ungranted_core_column", "SELECT tstamp FROM public.goose_db_version"},
		{"ungranted_sync_column", "SELECT tstamp FROM public.witself_sync_schema_version"},
	} {
		t.Run(row.name, func(t *testing.T) { assertUpdateProofPermissionDenied(ctx, t, reader, row.sql) })
	}
	t.Run("temporary_table_allowed", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, reader, "CREATE TEMP TABLE proof_ephemeral (id integer); DROP TABLE proof_ephemeral")
	})
}

func assertUpdateProofPermissionDenied(ctx context.Context, t *testing.T, session *pgconn.PgConn, sql string) {
	t.Helper()
	for _, begin := range []string{"BEGIN", "BEGIN READ WRITE"} {
		updateSQLNativeExec(ctx, t, session, begin)
		_, err := session.Exec(ctx, sql).ReadAll()
		updateSQLNativeExec(ctx, t, session, "ROLLBACK")
		if updateProofSQLState(err) != "42501" {
			t.Fatal("statement did not fail with insufficient privileges")
		}
	}
}

func testUpdateProofNativeRights(ctx context.Context, t *testing.T, bootstrap *pgconn.PgConn) {
	t.Helper()
	if !validateUpdateProofRights(ctx, bootstrap) {
		t.Fatal("the expected effective role rights failed catalogue verification")
	}
	// Revoking a right on a whole table also takes the same right on its columns.
	restore := func(t *testing.T, sql string) {
		t.Helper()
		updateSQLNativeExec(ctx, t, bootstrap, sql)
		for _, grant := range updateProofGrants {
			updateSQLNativeExec(ctx, t, bootstrap, grant)
		}
		if !validateUpdateProofRights(ctx, bootstrap) {
			t.Fatal("the expected effective role rights were not restored")
		}
	}
	for _, row := range []struct{ name, action string }{
		{"database", "CREATE ON DATABASE witself"},
		{"schema", "CREATE ON SCHEMA public"},
		{"table", "SELECT ON TABLE public.accounts"},
		{"column", "UPDATE (status) ON TABLE public.accounts"},
		{"sequence", "USAGE ON SEQUENCE public.goose_db_version_id_seq"},
		{"function", "EXECUTE ON FUNCTION public.proof_fixture_function()"},
		{"type", "USAGE ON TYPE public.proof_fixture_type"},
	} {
		t.Run("extra_"+row.name, func(t *testing.T) {
			updateSQLNativeExec(ctx, t, bootstrap, "GRANT "+row.action+" TO witself_update_proof")
			defer restore(t, "REVOKE "+row.action+" FROM witself_update_proof")
			if validateUpdateProofRights(ctx, bootstrap) {
				t.Fatal("catalogue verification accepted an extra effective privilege")
			}
		})
	}
	for _, row := range []struct{ name, action string }{
		{"schema_create", "CREATE ON SCHEMA public"},
		{"security_definer", "EXECUTE ON FUNCTION public.proof_fixture_function()"},
	} {
		t.Run("public_"+row.name, func(t *testing.T) {
			updateSQLNativeExec(ctx, t, bootstrap, "GRANT "+row.action+" TO PUBLIC")
			defer restore(t, "REVOKE "+row.action+" FROM PUBLIC")
			if validateUpdateProofRights(ctx, bootstrap) {
				t.Fatal("catalogue verification accepted an unsafe PUBLIC privilege")
			}
		})
	}
	t.Run("public_right_preserved", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, bootstrap, "GRANT USAGE ON TYPE public.proof_fixture_type TO PUBLIC")
		defer restore(t, "REVOKE USAGE ON TYPE public.proof_fixture_type FROM PUBLIC")
		if !validateUpdateProofRights(ctx, bootstrap) {
			t.Fatal("catalogue verification refused a shared type right")
		}
	})
	t.Run("grant_option_refused", func(t *testing.T) {
		updateSQLNativeExec(ctx, t, bootstrap, "GRANT SELECT (id) ON TABLE public.accounts TO witself_update_proof WITH GRANT OPTION")
		defer restore(t, "REVOKE GRANT OPTION FOR SELECT (id) ON TABLE public.accounts FROM witself_update_proof")
		if validateUpdateProofRights(ctx, bootstrap) {
			t.Fatal("catalogue verification accepted an unexpected grant option")
		}
	})
}

func testUpdateProofNativeRemovalCuts(t *testing.T, f updatePGNativeFixture, bootstrap *pgconn.PgConn, create func(*testing.T) string) {
	t.Helper()
	ctx := f.ctx
	for _, row := range []struct {
		name  string
		steps int
	}{{"before_termination", 0}, {"after_termination", 1}, {"after_drop_owned", 2}, {"after_drop_role", 3}} {
		t.Run(row.name, func(t *testing.T) {
			password := create(t)
			oid := updateProofNativeOID(ctx, t, bootstrap)
			proof, err := connectUpdateProofNative(ctx, f.socketDir, f.process, password)
			if err != nil {
				t.Fatal("could not retain the role cleanup fixture session")
			}
			defer func() { _ = proof.Close(ctx) }()
			updates := []string{
				"SELECT pg_catalog.pg_terminate_backend(" + strconv.FormatUint(uint64(proof.PID()), 10) + ",5000)",
				updateProofDropOwned,
				updateProofDropRole,
			}
			for _, statement := range updates[:row.steps] {
				updateSQLNativeExec(ctx, t, bootstrap, statement)
			}
			live := func() bool { return true }
			updateHoldCheck(t, removeUpdateProofSQL(ctx, bootstrap, oid, live))
			updateHoldCheck(t, removeUpdateProofSQL(ctx, bootstrap, oid, live))
			waitUpdateSQLNativeBackend(ctx, t, int(proof.PID()))
			assertUpdateProofNativeAbsent(ctx, t, bootstrap, oid)
		})
	}
}

func assertUpdateProofNativeAbsent(ctx context.Context, t *testing.T, session *pgconn.PgConn, oid uint32) {
	t.Helper()
	const absence = `SELECT NOT EXISTS(SELECT FROM pg_roles WHERE oid=$1 OR rolname='witself_update_proof')
AND NOT EXISTS(SELECT FROM pg_db_role_setting WHERE setrole=$1)
AND NOT EXISTS(SELECT FROM pg_default_acl WHERE defaclrole=$1)
AND NOT EXISTS(SELECT FROM pg_largeobject_metadata WHERE lomowner=$1)
AND NOT EXISTS(SELECT FROM pg_auth_members WHERE $1 IN (roleid,member,grantor))
AND NOT EXISTS(SELECT FROM pg_shdepend WHERE refclassid='pg_authid'::regclass AND refobjid=$1)`
	argument := strconv.AppendUint(nil, uint64(oid), 10)
	result := session.ExecParams(ctx, absence, [][]byte{argument}, nil, nil, nil).Read()
	if result.Err != nil || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || string(result.Rows[0][0]) != "t" {
		t.Fatal("catalogue retained the proof role or a reference to it")
	}
}
