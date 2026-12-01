package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/testenv"
)

// syncDReadSQLPrefixRoleLeafPaths is the role-dependent leaf set for the
// Prefix helper added by piece 2 (READ2). Each leaf exercises a privilege
// or isolation property of sync_d_check_prefix under restricted roles.
// Piece 3 (READ3) and piece 4 (READ4) will add the corresponding leaves for
// sync_d_read and sync_d_verifier.
const syncDReadSQLPrefixRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/Namespace/CheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/PublicExecute/NoCheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/PrivateCallable/CheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/ACL/CheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/Prefix/BoundStreamsOnly
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/ForeignAccount/CheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/PeerSession/CheckPrefix
TestSyncPrincipalDProcedureContract/ReadSQLPrefix/Teardown`

// syncDReadSQLPrefixRoleParent drives the Prefix sub-parent of the restricted-
// role contract. It sits alongside ReadSQL (piece 1's Context parent) at the
// same depth under TestSyncPrincipalDProcedureContract; piece 3 will extend
// ReadSQL with the remaining read/verifier leaves.
func syncDReadSQLPrefixRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReadSQLPrefix/"
	expected := strings.Fields(syncDReadSQLPrefixRoleLeafPaths)
	draft := testenv.DisposableCluster(t)
	if draft == nil {
		for _, path := range expected {
			t.Run(strings.TrimPrefix(path, prefix), func(t *testing.T) { t.Skip("NOT RUN disposable_cluster_unavailable") })
		}
		unavailable = true
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	visited := make(map[string]bool)
	run := func(name string, check func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			check(t)
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "read sql prefix role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_read_prefix"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("read sql prefix fixture catalog open failed")
	}
	var created []string
	canonical := syncPrincipalRoleNames()
	inbound, source, peer, outsider := draft.Database()+"_d", draft.Database()+"_a", draft.Database()+"_peer", draft.Database()+"_outside"
	roles := append(canonical, inbound, source, peer, outsider)
	shared := make(map[string]bool)
	clean := func() bool {
		ok := draft.Close() == nil
		pending := created[:0]
		for _, role := range created {
			if shared[role] {
				t.Error("read sql prefix cleanup refused shared role")
				ok = false
				continue
			}
			if _, err := base.ExecContext(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()); err != nil {
				pending = append(pending, role)
				ok = false
			}
		}
		created = pending
		return ok
	}
	t.Cleanup(func() {
		if !clean() {
			t.Error("read sql prefix fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("read sql prefix canonical role lookup failed")
		}
		if exists {
			shared[role] = true
			continue
		}
		login := " LOGIN"
		if role == owner {
			login = " NOLOGIN"
		}
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+login+
			" NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS"); err != nil {
			t.Fatal("read sql prefix canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("read sql prefix fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("read sql prefix draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("read sql prefix draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("read sql prefix draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("read sql prefix draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("read sql prefix draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("read sql prefix draft schema usage grant failed")
	}
	registerSyncDDisposableFixture(t, admin, draft)
	loadSyncDAdmissionDraft(t, admin, schema, true)

	dbs, conns := make(map[string]*sql.DB), make(map[string]*sql.Conn)
	server, worker := string(SyncPrincipalServer), string(SyncPrincipalWorker)
	for _, role := range append([]string{owner, server, worker}, inbound, source, peer, outsider) {
		login, assumedRole := role, ""
		key, freshLogin := logins[role]
		if !freshLogin {
			login, assumedRole = "", role
		}
		db := syncDPrincipalDB(t, syncDPrincipalDSN(t, draft.AdminDSN(), schema, login, key), assumedRole)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal("read sql prefix restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	run("Namespace/CheckPrefix", func(t *testing.T) {
		// assertSyncDAdmissionCatalog validates the owner-only, SECURITY DEFINER,
		// PARALLEL UNSAFE, CALLED ON NULL INPUT, bytea-returning signature of
		// sync_d_check_prefix together with its explicit search_path and the
		// absence of any extra grantee. A mismatch on any property refuses.
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, ownerConn, schema, true),
			"read sql canonical namespace catalog differs for sync_d_check_prefix")
	})

	const checkPrefixSig = "sync_d_check_prefix(text,bytea,bigint,integer,text,bigint)"

	run("PublicExecute/NoCheckPrefix", func(t *testing.T) {
		// outsider has no EXECUTE on sync_d_check_prefix. The installer's
		// `REVOKE ALL ON FUNCTION … FROM PUBLIC` leaves outsider with no
		// EXECUTE and no WITH GRANT OPTION.
		_, err := conns[outsider].ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_check_prefix($1,decode($2,'hex'),0,0,'fixture-stream',0)",
			"acct", syncDOp)
		syncDAssert(t, syncTestSQLState(err) == "42501",
			"read sql outsider sync_d_check_prefix was not denied execute")
		var execute, grant bool
		err = ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
			has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
			outsider, schema+"."+checkPrefixSig).Scan(&execute, &grant)
		syncDAssert(t, err == nil && !execute && !grant,
			"read sql outsider effective privilege matrix differs for sync_d_check_prefix")
	})

	run("PrivateCallable/CheckPrefix", func(t *testing.T) {
		for _, role := range []string{server, worker, inbound, source, peer, outsider} {
			var execute bool
			err := ownerConn.QueryRowContext(ctx,
				"SELECT has_function_privilege($1::name,$2::text,'EXECUTE')",
				role, schema+"."+checkPrefixSig).Scan(&execute)
			syncDAssert(t, err == nil && !execute,
				"read sql pre-ACL role "+role+" unexpectedly has EXECUTE on sync_d_check_prefix")
		}
	})

	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+checkPrefixSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_check_prefix execute grant to inbound/source/peer failed")
	}
	// Prefix/BoundStreamsOnly and ForeignAccount/CheckPrefix call through the
	// full bind flow, so inbound needs EXECUTE on sync_d_open too.
	const openSig = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+openSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_open execute grant to inbound/source/peer failed")
	}

	run("ACL/CheckPrefix", func(t *testing.T) {
		type want struct{ exec, grant bool }
		wants := map[string]want{
			owner:    {true, true},
			server:   {false, false},
			worker:   {false, false},
			inbound:  {true, false},
			source:   {true, false},
			peer:     {true, false},
			outsider: {false, false},
		}
		for role, w := range wants {
			var execute, grant bool
			err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
				has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
				role, schema+"."+checkPrefixSig).Scan(&execute, &grant)
			syncDAssert(t, err == nil, "read sql sync_d_check_prefix privilege lookup failed for "+role)
			syncDAssert(t, execute == w.exec, "read sql sync_d_check_prefix EXECUTE differs for "+role)
			syncDAssert(t, grant == w.grant, "read sql sync_d_check_prefix WITH GRANT OPTION differs for "+role)
		}
	})

	const (
		account      = "draft-prefix-account"
		realm        = "draft-prefix-realm"
		agent        = "draft-prefix-agent"
		otherAccount = "other-prefix-account"
		otherRealm   = "other-prefix-realm"
		otherAgent   = "other-prefix-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("read sql prefix owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "read sql prefix inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "read sql prefix source principal fixture", otherAccount, otherRealm, otherAgent, source)
	syncDAssert(t, seedTx.Commit() == nil, "read sql prefix owner seed transaction did not commit")

	openInbound := func(ctxTx context.Context, tx *sql.Tx, acct, rlm, agt string) (int64, int, error) {
		input := newSyncDOpenInput(acct, rlm, agt, syncDOp, "inbound")
		incomingBytes, _ := marshalSyncDOpen(input.incoming)
		expectedBytes, _ := marshalSyncDOpen(input.expected)
		issuerBytes, _ := marshalSyncDOpen(input.issuer)
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctxTx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),'inbound',$3,$4,$5::jsonb,$6::jsonb,$7::jsonb)",
			acct, syncDOp, rlm, agt, incomingBytes, expectedBytes, issuerBytes).Scan(&xid, &pid)
		return xid, pid, err
	}

	run("Prefix/BoundStreamsOnly", func(t *testing.T) {
		// Under inbound login, bind via sync_d_open, then call
		// sync_d_check_prefix with (a) the open issuer's stream (accepted,
		// returns 32 zero bytes), (b) an unbound stream (refused D0001).
		tx, err := conns[inbound].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql prefix bound-streams transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openInbound(ctx, tx, account, realm, agent)
		syncDAssert(t, err == nil, "read sql prefix bound-streams bind failed")
		var got []byte
		err = tx.QueryRowContext(ctx,
			"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'fixture-stream',0)",
			account, syncDOp, xid, pid).Scan(&got)
		syncDAssert(t, err == nil && len(got) == 32,
			"read sql prefix bound-streams issuer-stream call returned wrong result")
		_, err = tx.ExecContext(ctx,
			"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'not-bound',0)",
			account, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql prefix bound-streams unbound stream did not refuse D0001")
	})

	run("ForeignAccount/CheckPrefix", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql prefix foreign-account transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openInbound(ctx, tx, account, realm, agent)
		syncDAssert(t, err == nil, "read sql prefix foreign-account bind failed")
		_, err = tx.ExecContext(ctx,
			"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'fixture-stream',0)",
			otherAccount, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql prefix foreign-account sync_d_check_prefix did not refuse D0001")
	})

	run("PeerSession/CheckPrefix", func(t *testing.T) {
		tx, err := conns[peer].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql prefix peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "read sql prefix peer-session header lookup failed")
		_, err = tx.ExecContext(ctx,
			"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'fixture-stream',0)",
			account, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql prefix peer-session sync_d_check_prefix did not refuse D0001")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "read sql prefix teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "read sql prefix teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "read sql prefix teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("read sql prefix expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("read sql prefix completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("read sql prefix procedure contract did not complete")
	}
}

// marshalSyncDOpen JSON-encodes a sync_d_open input object.
func marshalSyncDOpen(v any) ([]byte, error) { return json.Marshal(v) }
