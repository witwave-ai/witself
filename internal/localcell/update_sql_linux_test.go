package localcell

import (
	"context"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/store"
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
	checks := updateSQLWireCatalogChecks(t)
	testUpdateSQLSnapshotWire(t, checks, 0)
	t.Run("final", func(t *testing.T) { testUpdateSQLSnapshotWire(t, checks, 42) })
	t.Run("unknown_refused", func(t *testing.T) {
		seen, err := observeUpdateSQLWire(t, checks, 0, updateSQLRead, "error")
		checkUpdateSQLWireRefusal(t, seen, err)
	})
}

func testUpdateSQLSnapshotWire(t *testing.T, checks []updateSQLWireCheck, oldProof uint32) {
	t.Helper()
	// A catalog refusal is armed for final evidence. Asking the question at all
	// would fail that observation even though the original reading is valid.
	var fault string
	if oldProof != 0 {
		fault = installerStartupGrantsSQL
	}
	seen, err := observeUpdateSQLWire(t, checks, oldProof, fault, "false")
	t.Run("repeatable_read", func(t *testing.T) {
		if len(seen) == 0 || !strings.Contains(seen[0].query, "ISOLATION LEVEL REPEATABLE READ") {
			t.Fatal("first SQL observation lacked a fixed snapshot")
		}
	})
	t.Run("read_only", func(t *testing.T) {
		if len(seen) == 0 || !strings.Contains(seen[0].query, "READ ONLY") {
			t.Fatal("first SQL observation lacked a read-only transaction")
		}
	})
	t.Run("catalog_search_path", func(t *testing.T) {
		for _, command := range seen {
			if strings.HasPrefix(command.query, updateSQLRead) && command.path == "PG_CATALOG" {
				return
			}
		}
		t.Fatal("SQL observation could resolve names outside the PostgreSQL catalog")
	})
	t.Run("logged_public_relations_target_only", func(t *testing.T) {
		const condition = "WHERE n.nspname='public' AND c.relpersistence='u'"
		for _, command := range seen {
			if strings.HasPrefix(command.query, updateSQLRead) && strings.Contains(command.query, condition) == (oldProof == 0) {
				return
			}
		}
		t.Fatal("only target evidence must refuse unlogged public relations")
	})
	t.Run("startup_catalog_target_only", func(t *testing.T) {
		last := -1
		for _, check := range checks {
			count := 0
			for index, command := range seen {
				if command.query != check.query {
					continue
				}
				count++
				if index <= last {
					t.Errorf("%s was asked out of order", check.name)
				}
				last = index
				if command.path != "PUBLIC" || !slices.Equal(command.args, check.args) {
					t.Errorf("%s was asked with the wrong search path or arguments", check.name)
				}
			}
			if (oldProof == 0 && count != 1) || (oldProof != 0 && count != 0) {
				t.Errorf("%s was asked %d times with proof OID %d", check.name, count, oldProof)
			}
		}
		for index, command := range seen {
			if index < len(seen)-1 && (command.query == "COMMIT" || command.query == "ROLLBACK") {
				t.Fatal("catalog observation left the original snapshot")
			}
		}
		if err != nil || len(seen) == 0 || seen[len(seen)-1].query != "COMMIT" {
			t.Fatal("valid SQL observation did not commit")
		}
	})
}

func TestUpdateSQLStartupCatalogWire(t *testing.T) {
	checks := updateSQLWireCatalogChecks(t)
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			for _, answer := range []string{"false", "empty", "error", "unreadable"} {
				t.Run(answer, func(t *testing.T) {
					seen, err := observeUpdateSQLWire(t, checks, 0, check.query, answer)
					checkUpdateSQLWireRefusal(t, seen, err)
					if len(seen) < 2 || seen[len(seen)-2].query != check.query {
						t.Fatal("startup catalog refusal did not stop at the invalid answer")
					}
				})
			}
		})
	}
}

func checkUpdateSQLWireRefusal(t *testing.T, seen []updateSQLWireCommand, err error) {
	t.Helper()
	if err != errUpdateSQL {
		t.Fatal("invalid catalog answer did not refuse SQL evidence")
	}
	if len(seen) == 0 || seen[len(seen)-1].query != "ROLLBACK" {
		t.Fatal("failed SQL observation did not roll back the transaction")
	}
}

type updateSQLWireCheck struct {
	name, query string
	args        []string
}

func updateSQLWireCatalogChecks(t *testing.T) []updateSQLWireCheck {
	t.Helper()
	array := func(values []string) string {
		encoded, err := pgtype.NewMap().Encode(pgtype.TextArrayOID, pgtype.TextFormatCode, values, nil)
		updateHoldCheck(t, err)
		return string(encoded)
	}
	roles := store.SyncPrincipalRoleNames()
	inventory := array(store.SyncWriterInventory())
	checks := []updateSQLWireCheck{
		{name: "owner_identity", args: []string{inventory, roles[0]}},
		{name: "function_acl", args: []string{inventory, roles[0], array(roles)}},
		{name: "owner_role", query: installerOwnerCatalogSQL},
		{name: "migrator_role", query: installerMigratorCatalogSQL},
		{name: "startup_grants", query: installerStartupGrantsSQL, args: []string{array(roles[1:])}},
	}
	updateHoldCheck(t, store.VerifySyncPrincipalCatalog(func(query string, args ...any) bool {
		switch {
		case len(args) == 2 && strings.Contains(query, "nspowner"):
			checks[0].query = query
		case len(args) == 3 && strings.Contains(query, "expected_functions"):
			checks[1].query = query
		}
		return true
	}))
	return checks
}

type updateSQLWireCommand struct {
	query, path string
	args        []string
}

func observeUpdateSQLWire(t *testing.T, checks []updateSQLWireCheck, oldProof uint32, fault, answer string) ([]updateSQLWireCommand, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()
	commands := make(chan []updateSQLWireCommand, 1)
	go func() {
		var seen []updateSQLWireCommand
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
		var parsed updateSQLWireCommand
		var path string
		status := byte('I')
		for {
			message, err := wire.Receive()
			if err != nil {
				return
			}
			var statement updateSQLWireCommand
			switch message := message.(type) {
			case *pgproto3.Query:
				statement.query = strings.Join(strings.Fields(strings.ToUpper(message.String)), " ")
			case *pgproto3.Parse:
				parsed = updateSQLWireCommand{query: message.Query}
				wire.Send(&pgproto3.ParseComplete{})
				continue
			case *pgproto3.Bind:
				for _, parameter := range message.Parameters {
					parsed.args = append(parsed.args, string(parameter))
				}
				wire.Send(&pgproto3.BindComplete{})
				continue
			case *pgproto3.Describe, *pgproto3.Execute:
				continue
			case *pgproto3.Sync:
				statement = parsed
			default:
				return
			}
			statement.path = path
			seen = append(seen, statement)
			switch {
			case strings.HasPrefix(statement.query, "BEGIN"):
				_, setting, _ := strings.Cut(statement.query, "; ")
				status = 'T'
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
				if value, ok := strings.CutPrefix(setting, "SET LOCAL SEARCH_PATH TO "); ok {
					path = value
					wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("SET")})
				}
			case strings.HasPrefix(statement.query, "SET LOCAL SEARCH_PATH TO "):
				path = strings.TrimPrefix(statement.query, "SET LOCAL SEARCH_PATH TO ")
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("SET")})
			case statement.query == "ROLLBACK" || statement.query == "COMMIT":
				status = 'I'
				wire.Send(&pgproto3.CommandComplete{CommandTag: []byte(statement.query)})
			default:
				status = replyUpdateSQLWire(wire, checks, statement, status, oldProof, fault, answer)
			}
			wire.Send(&pgproto3.ReadyForQuery{TxStatus: status})
			if wire.Flush() != nil {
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
		return seen, readErr
	case <-ctx.Done():
		t.Fatal("SQL wire fixture did not finish")
		return nil, ctx.Err()
	}
}

func replyUpdateSQLWire(wire *pgproto3.Backend, checks []updateSQLWireCheck, command updateSQLWireCommand, status byte, oldProof uint32, fault, answer string) byte {
	query := command.query
	core := strings.HasPrefix(query, updateSQLRead) && slices.Equal(command.args, []string{strconv.FormatUint(uint64(oldProof), 10)})
	catalog := slices.ContainsFunc(checks, func(check updateSQLWireCheck) bool { return check.query == query })
	faulted := fault == query || fault == updateSQLRead && core
	if status != 'T' || !core && !catalog || faulted && answer == "error" {
		wire.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P01", Message: "fixture SQL state is unknown"})
		if status == 'T' {
			return 'E'
		}
		return status
	}
	field := pgproto3.FieldDescription{Name: []byte("valid"), DataTypeOID: pgtype.BoolOID, DataTypeSize: 1, TypeModifier: -1}
	value := []byte("t")
	if core {
		field = pgproto3.FieldDescription{Name: []byte("reading"), DataTypeOID: pgtype.JSONOID, DataTypeSize: -1, TypeModifier: -1}
		value = []byte(`{"Backend":420,"Account":"fixture","Schemas":{"Core":70,"Sync":30},"Principals":[127,0,1,1,1,1,1,1]}`)
	}
	wire.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{field}})
	if faulted {
		switch answer {
		case "false":
			value = []byte("f")
		case "empty":
			wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
			return status
		case "unreadable":
			value = nil // A SQL NULL is not an affirmative predicate result.
		}
	}
	wire.Send(&pgproto3.DataRow{Values: [][]byte{value}})
	wire.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
	return status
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
	// An orderly stop writes a checkpoint first, which a loaded host may take
	// many seconds for. Only a process that never ends is a failure here.
	deadline := time.NewTimer(time.Minute)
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
		{"second_default_account", "INSERT INTO public.accounts(id, status, is_default) VALUES ('another', 'active', true)", "DELETE FROM public.accounts WHERE id = 'another'"},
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
			updateSQLNativeExec(ctx, t, bootstrap, "INSERT INTO public.accounts(id, status, is_default) VALUES ('second', 'active', false)")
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

// The lifecycle rows exercise histories with unapplied migrations and an
// invalid account count while retaining the installer's catalog and grants.
const updateSQLNativeCatalog = `
TRUNCATE public.goose_db_version, public.witself_sync_schema_version;
INSERT INTO public.goose_db_version(version_id, is_applied) VALUES (70, true), (71, true), (71, false), (72, false);
INSERT INTO public.witself_sync_schema_version(version_id, is_applied) VALUES (30, true), (31, true), (31, false), (32, false);
DROP INDEX public.accounts_one_default;
CREATE ROLE witself_update_proof LOGIN NOINHERIT PASSWORD 'sql-native-only-fixture-password';
GRANT CONNECT ON DATABASE witself TO witself_update_proof;
GRANT USAGE ON SCHEMA public TO witself_update_proof;
GRANT SELECT ON public.goose_db_version, public.witself_sync_schema_version, public.accounts TO witself_update_proof;
`
