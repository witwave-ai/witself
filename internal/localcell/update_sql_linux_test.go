package localcell

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func TestUpdateSQLTargetProofResidueText(t *testing.T) {
	for _, row := range []struct{ name, condition string }{
		{"proof_oid", "refclassid='pg_authid'::regclass AND refobjid=(SELECT oid FROM proof)"},
		{"ownership", "deptype='o'"},
		{"default_acl", "classid='pg_default_acl'::regclass"},
		{"setting", "FROM pg_db_role_setting WHERE setrole=(SELECT oid FROM proof)"},
		{"membership", "(SELECT oid FROM proof) IN (roleid,member,grantor)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !strings.Contains(updateSQLRead, row.condition) {
				t.Fatal("target evidence omitted the catalogue refusal")
			}
		})
	}
}

func TestUpdateSQLSnapshotWire(t *testing.T) {
	testUpdateSQLSnapshotWire(t, 0)
	t.Run("final", func(t *testing.T) { testUpdateSQLSnapshotWire(t, 42) })
}

func testUpdateSQLSnapshotWire(t *testing.T, oldProof uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()
	commands := make(chan []string, 1)
	go func() {
		var seen []string
		defer func() { commands <- seen }()
		defer func() { _ = server.Close() }()
		wire := pgproto3.NewBackend(server, server)
		if _, err := wire.ReceiveStartupMessage(); err != nil {
			return
		}
		wire.Send(&pgproto3.AuthenticationOk{})
		wire.Send(&pgproto3.BackendKeyData{ProcessID: 420, SecretKey: []byte{1, 2, 3, 4}})
		wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if wire.Flush() != nil {
			return
		}
		var parsed string
		for {
			message, err := wire.Receive()
			if err != nil {
				return
			}
			var statement string
			switch message := message.(type) {
			case *pgproto3.Query:
				statement = strings.Join(strings.Fields(strings.ToUpper(message.String)), " ")
			case *pgproto3.Parse:
				parsed = message.Query
				continue
			case *pgproto3.Bind, *pgproto3.Describe, *pgproto3.Execute:
				continue
			case *pgproto3.Sync:
				statement = "SELECT " + parsed
			default:
				return
			}
			seen = append(seen, statement)
			switch {
			case strings.HasPrefix(statement, "BEGIN"):
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
				wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'T'})
			case strings.HasPrefix(statement, "SET LOCAL "):
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("SET")})
				wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'T'})
			case statement == "ROLLBACK":
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("ROLLBACK")})
				wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			default:
				wire.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P01", Message: "fixture SQL state is unknown"})
				wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'E'})
			}
			if wire.Flush() != nil || statement == "ROLLBACK" {
				return
			}
		}
	}()
	config, err := updatePGClientConfig("wire-fixture-password")
	updateHoldCheck(t, err)
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	session, err := pgconn.ConnectConfig(ctx, config)
	updateHoldCheck(t, err)
	_, _, readErr := observeUpdateSQL(ctx, session, oldProof)
	_ = session.Close(ctx)
	select {
	case seen := <-commands:
		if len(seen) < 2 {
			t.Fatal("SQL fixture did not receive the observation")
		}
		t.Run("repeatable_read", func(t *testing.T) {
			if !strings.Contains(seen[0], "ISOLATION LEVEL REPEATABLE READ") {
				t.Fatal("first SQL observation lacked a fixed snapshot")
			}
		})
		t.Run("read_only", func(t *testing.T) {
			if !strings.Contains(seen[0], "READ ONLY") {
				t.Fatal("first SQL observation lacked a read-only transaction")
			}
		})
		t.Run("catalog_search_path", func(t *testing.T) {
			prefix, _, _ := strings.Cut(strings.Join(seen, ";"), ";SELECT")
			if !strings.Contains(prefix, "SET LOCAL SEARCH_PATH TO PG_CATALOG") {
				t.Fatal("SQL observation could resolve names outside the PostgreSQL catalog")
			}
		})
		t.Run("logged_public_relations_target_only", func(t *testing.T) {
			const condition = "WHERE n.nspname='public' AND c.relpersistence='u'"
			if strings.Contains(strings.Join(seen, "\n"), condition) != (oldProof == 0) {
				t.Fatal("only target evidence must refuse unlogged public relations")
			}
		})
		t.Run("unknown_refused", func(t *testing.T) {
			if readErr == nil {
				t.Fatal("unknown SQL state became successful evidence")
			}
		})
		t.Run("rollback", func(t *testing.T) {
			if seen[len(seen)-1] != "ROLLBACK" {
				t.Fatal("failed SQL observation did not close the transaction")
			}
		})
	case <-ctx.Done():
		t.Fatal("SQL wire fixture did not finish")
	}
}

func updateSQLNativeBootstrap(ctx context.Context, t *testing.T, start updatePGStart, process updateLaunchedProcess, socketDir string) *pgconn.PgConn {
	t.Helper()
	held, err := openUpdatePGDir(unix.AT_FDCWD, socketDir)
	updateHoldCheck(t, err)
	defer func() { _ = held.Close() }()
	config, err := updatePGClientConfig(start.password)
	updateHoldCheck(t, err)
	conn, _, err := dialUpdatePG(ctx, held, process)
	updateHoldCheck(t, err)
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	session, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		_ = conn.Close()
		t.Fatal("native SQL evidence fixture could not connect")
	}
	return session
}

func updateSQLNativeExec(ctx context.Context, t *testing.T, session *pgconn.PgConn, sql string) {
	t.Helper()
	if _, err := session.Exec(ctx, sql).ReadAll(); err != nil {
		t.Fatal("native SQL evidence fixture statement failed")
	}
}

func closeUpdateSQLNativeBootstrap(ctx context.Context, t *testing.T, session *pgconn.PgConn) {
	t.Helper()
	backend := int(session.PID())
	updateHoldCheck(t, session.Close(ctx))
	waitUpdateSQLNativeBackend(ctx, t, backend)
}

func waitUpdateSQLNativeBackend(ctx context.Context, t *testing.T, backend int) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		_, alive, err := processIdentity(backend)
		updateHoldCheck(t, err)
		if !alive {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("native SQL fixture context ended before backend departure")
		case <-deadline.C:
			t.Fatal("native SQL fixture backend did not depart")
		case <-tick.C:
		}
	}
}

func testUpdateSQLNativeCatalogRefusals(ctx context.Context, t *testing.T, session *pgconn.PgConn, readable, check func(*testing.T)) {
	t.Helper()
	for _, row := range []struct {
		name, edit, reset string
	}{
		{"second_default_account", "INSERT INTO public.accounts VALUES ('another', 'active', true)", "DELETE FROM public.accounts WHERE id = 'another'"},
		{"inactive_default_account", "UPDATE public.accounts SET status = 'closed'", "UPDATE public.accounts SET status = 'active'"},
		{"core_version", "INSERT INTO public.goose_db_version(version_id, is_applied) VALUES (73, true)", "DELETE FROM public.goose_db_version WHERE version_id = 73"},
		{"sync_version", "INSERT INTO public.witself_sync_schema_version(version_id, is_applied) VALUES (33, true)", "DELETE FROM public.witself_sync_schema_version WHERE version_id = 33"},
		{"managed_login", "ALTER ROLE witself_sync_worker NOLOGIN", "ALTER ROLE witself_sync_worker LOGIN"},
		{"managed_attribute", "ALTER ROLE witself_sync_worker CREATEROLE", "ALTER ROLE witself_sync_worker NOCREATEROLE"},
		{"proof_attribute", "ALTER ROLE witself_update_proof INHERIT", "ALTER ROLE witself_update_proof NOINHERIT"},
		{"proof_setting", "ALTER ROLE witself_update_proof SET statement_timeout = '1s'", "ALTER ROLE witself_update_proof RESET statement_timeout"},
		{"proof_membership", "GRANT witself_sync_owner TO witself_update_proof", "REVOKE witself_sync_owner FROM witself_update_proof"},
		{"unlogged_public_relation", "CREATE UNLOGGED TABLE public.update_unlogged (id integer)", "DROP TABLE public.update_unlogged"},
	} {
		t.Run(row.name, func(t *testing.T) {
			updateSQLNativeExec(ctx, t, session, row.edit)
			t.Cleanup(func() {
				updateSQLNativeExec(ctx, t, session, row.reset)
				readable(t)
			})
			check(t)
		})
	}
}

func testUpdateSQLNative(ctx context.Context, t *testing.T, store updateStore, start updatePGStart, process updateLaunchedProcess, inc updatePGIncarnation, socketDir string) update.SQLEvidence {
	t.Helper()
	var firstFinal update.SQLEvidence
	t.Run("sql_evidence", func(t *testing.T) {
		bootstrap := updateSQLNativeBootstrap(ctx, t, start, process, socketDir)
		defer func(session *pgconn.PgConn) { _ = session.Close(ctx) }(bootstrap)
		updateSQLNativeExec(ctx, t, bootstrap, updateSQLNativeCatalog)
		readTarget := func() (update.SQLEvidence, error) {
			return store.recordUpdateSQL(ctx, start, process, inc, false, nil)
		}
		readable := func(t *testing.T) {
			t.Helper()
			if _, _, err := observeUpdateSQL(ctx, bootstrap, 0); err != nil {
				t.Fatal("the unchanged candidate catalog could not be read")
			}
		}
		readable(t)
		testUpdateSQLNativeCatalogRefusals(ctx, t, bootstrap, readable, func(t *testing.T) {
			t.Helper()
			if _, err := readTarget(); err == nil {
				t.Fatal("invalid candidate catalog supplied target evidence")
			}
		})
		t.Run("other_account", func(t *testing.T) {
			// The start looks at the default account only, and so does the update.
			updateSQLNativeExec(ctx, t, bootstrap, "INSERT INTO public.accounts VALUES ('second', 'active', false)")
			defer updateSQLNativeExec(ctx, t, bootstrap, "DELETE FROM public.accounts WHERE id = 'second'")
			reading, _, err := observeUpdateSQL(ctx, bootstrap, 0)
			if err != nil || reading.Account != "account" {
				t.Fatal("an account that is not the default one changed the reading")
			}
		})
		t.Run("unapplied_versions", func(t *testing.T) {
			reading, _, err := observeUpdateSQL(ctx, bootstrap, 0)
			if err != nil || reading.Schemas != (update.Schemas{Core: 70, Sync: 30}) {
				t.Fatal("an unapplied latest row changed an applied schema version")
			}
		})
		target, err := readTarget()
		updateHoldCheck(t, err)
		if target.Reading.ProofOID == 0 || target.Reading.Schemas != (update.Schemas{Core: 70, Sync: 30}) || target.Reading.Account != "account" {
			t.Fatal("target omitted the observed proof role, schema or account")
		}
		readFinal := func(departed bool) (update.SQLEvidence, error) {
			return store.recordUpdateSQL(ctx, start, process, inc, true, func() bool { return departed })
		}
		waitUpdateSQLNativeBackend(ctx, t, target.Reading.Backend)
		closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)
		t.Run("surviving_proof_role", func(t *testing.T) {
			if _, err := readFinal(true); err == nil {
				t.Fatal("final evidence accepted the surviving proof login")
			}
		})
		bootstrap = updateSQLNativeBootstrap(ctx, t, start, process, socketDir)
		defer func(session *pgconn.PgConn) { _ = session.Close(ctx) }(bootstrap)
		t.Run("renamed_proof_role", func(t *testing.T) {
			updateSQLNativeExec(ctx, t, bootstrap, "DROP OWNED BY witself_update_proof; ALTER ROLE witself_update_proof RENAME TO native_proof_residue")
			t.Cleanup(func() {
				updateSQLNativeExec(ctx, t, bootstrap, "ALTER ROLE native_proof_residue RENAME TO witself_update_proof")
			})
			if _, _, err := observeUpdateSQL(ctx, bootstrap, target.Reading.ProofOID); err == nil {
				t.Fatal("proof login survived under a different name with its old role identity")
			}
		})
		updateSQLNativeExec(ctx, t, bootstrap, "DROP OWNED BY witself_update_proof; DROP ROLE witself_update_proof")
		t.Run("second_session", func(t *testing.T) {
			if _, err := readFinal(true); err == nil {
				t.Fatal("final evidence accepted a second client session")
			}
		})
		// A fresh final observation must succeed even with the target-only
		// refusal present. The recovery observation also reads this database.
		updateSQLNativeExec(ctx, t, bootstrap, "CREATE UNLOGGED TABLE public.update_unlogged (id integer)")
		closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)
		t.Run("restricted_programs_departed", func(t *testing.T) {
			if _, err := readFinal(false); err == nil {
				t.Fatal("final evidence accepted unproved restricted process departure")
			}
		})
		final, err := readFinal(true)
		t.Run("final_ignores_unlogged_public_relation", func(t *testing.T) {
			if err != nil {
				t.Fatal("an unlogged public relation prevented final evidence")
			}
		})
		updateHoldCheck(t, err)
		if !final.Follows(target) || final.Start != target.Start || final.Reading.ProofOID != 0 || final.Reading.OtherSessions != 0 {
			t.Fatal("durable final evidence did not link to the same start and exact target")
		}
		updateHoldCheck(t, store.checkUpdateSQLShutdown(ctx, start.intent.Scope, process, inc))
		reused, err := readFinal(true)
		if err != nil || reused != final {
			t.Fatal("retry replaced or failed to reuse complete final evidence")
		}
		t.Run("foreign_start_time", func(t *testing.T) {
			foreign := inc
			foreign.Started++
			if store.checkUpdateSQLShutdown(ctx, start.intent.Scope, process, foreign) == nil {
				t.Fatal("shutdown evidence accepted a different clock start for the same process")
			}
		})
		firstFinal = final
	})
	return firstFinal
}

func testUpdateSQLNativeRecovery(ctx context.Context, t *testing.T, store updateStore, start updatePGStart, process updateLaunchedProcess, inc updatePGIncarnation, firstFinal update.SQLEvidence) {
	t.Helper()
	t.Run("sql_evidence_after_recovery", func(t *testing.T) {
		scope := start.intent.Scope
		if store.checkUpdateSQLShutdown(ctx, scope, process, inc) == nil {
			t.Fatal("a recovery start inherited the previous process's shutdown evidence")
		}
		newFinal, err := store.recordUpdateSQL(ctx, start, process, inc, true, func() bool { return true })
		updateHoldCheck(t, err)
		if newFinal.Start == firstFinal.Start || newFinal.Previous != firstFinal.Previous {
			t.Fatal("recovery did not record a new final for the same target")
		}
		updateHoldCheck(t, store.checkUpdateSQLShutdown(ctx, scope, process, inc))
		key := updateTxnKey{scope.Installation, scope.Operation, scope.Generation}
		retained, err := store.readUpdateSQL(ctx, key, firstFinal.Start, true)
		if err != nil || retained != firstFinal {
			t.Fatal("recovery erased or rewrote the earlier start's final evidence")
		}
		versions, err := store.updateSQLVersions(ctx, scope, newFinal.Start)
		if err != nil || versions != newFinal.Reading.Schemas {
			t.Fatal("final versions did not come from the durable recovery evidence")
		}
	})
}

const updateSQLNativeCatalog = `
CREATE TABLE public.goose_db_version (id bigint GENERATED ALWAYS AS IDENTITY, version_id bigint, is_applied boolean);
CREATE TABLE public.witself_sync_schema_version (id bigint GENERATED ALWAYS AS IDENTITY, version_id bigint, is_applied boolean);
INSERT INTO public.goose_db_version(version_id, is_applied) VALUES (70, true), (71, true), (71, false), (72, false);
INSERT INTO public.witself_sync_schema_version(version_id, is_applied) VALUES (30, true), (31, true), (31, false), (32, false);
CREATE TABLE public.sync_fixture (id bigint);
CREATE TABLE public.accounts (id text PRIMARY KEY, status text, is_default boolean);
INSERT INTO public.accounts VALUES ('account', 'active', true);
CREATE ROLE witself_sync_owner NOLOGIN NOINHERIT;
CREATE ROLE witself_sync_server LOGIN NOINHERIT;
CREATE ROLE witself_sync_worker LOGIN NOINHERIT;
CREATE ROLE witself_sync_maintenance LOGIN NOINHERIT;
CREATE ROLE witself_sync_snapshot LOGIN NOINHERIT;
CREATE ROLE witself_sync_legacy LOGIN NOINHERIT;
CREATE ROLE witself_sync_migrator LOGIN NOINHERIT;
GRANT witself_sync_owner TO witself_sync_migrator;
ALTER DATABASE witself OWNER TO witself_sync_owner;
ALTER SCHEMA public OWNER TO witself_sync_owner;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
CREATE ROLE witself_update_proof LOGIN NOINHERIT PASSWORD 'sql-native-only-fixture-password';
GRANT CONNECT ON DATABASE witself TO witself_update_proof;
GRANT USAGE ON SCHEMA public TO witself_update_proof;
GRANT SELECT ON public.goose_db_version, public.witself_sync_schema_version, public.accounts TO witself_update_proof;
`
