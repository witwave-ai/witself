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

// syncDReadSQLContextRoleLeafPaths is the exact expected visited-leaf set for
// TestSyncPrincipalDProcedureContract/ReadSQL in piece 1. Piece 2 will add
// `AuthorizedRead/*`, `SourceCannotRead`, `DirectEvidenceInsert/Read/*`,
// `PublicExecute/NoRead/*`, `Verifier/*`, `Prefix/*`, `StaleTransaction/Read`,
// `WrongBackend/Read`, `RevokedCapability/InspectAfterOpen`, `TempShadow/Proconfig/ReadSQL`
// and the remaining per-routine ACL entries.
const syncDReadSQLContextRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReadSQL/Namespace/Context
TestSyncPrincipalDProcedureContract/ReadSQL/PublicExecute/NoContext
TestSyncPrincipalDProcedureContract/ReadSQL/PrivateCallable/Context
TestSyncPrincipalDProcedureContract/ReadSQL/ACL/Context
TestSyncPrincipalDProcedureContract/ReadSQL/AuthorizedContext/Inbound
TestSyncPrincipalDProcedureContract/ReadSQL/ForeignAccount/Context
TestSyncPrincipalDProcedureContract/ReadSQL/PeerSession/Context
TestSyncPrincipalDProcedureContract/ReadSQL/Teardown`

// syncDReadSQLContextRoleParent drives TestSyncPrincipalDProcedureContract/ReadSQL
// for piece 1. A Claude unit cannot reach PostgreSQL from its sandboxed cell;
// the laptop lane's shared and disposable servers are used here and the role
// parent reports NOT RUN with no fatal when the disposable selector is unset
// (A32's rule, replayed per cut).
func syncDReadSQLContextRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReadSQL/"
	expected := strings.Fields(syncDReadSQLContextRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "read sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_read"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("read sql fixture catalog open failed")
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
				t.Error("read sql cleanup refused shared role")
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
			t.Error("read sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("read sql canonical role lookup failed")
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
			t.Fatal("read sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("read sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("read sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("read sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("read sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("read sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("read sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("read sql draft schema usage grant failed")
	}
	registerSyncDDisposableFixture(t, admin, draft)
	loadSyncDAdmissionDraft(t, admin, schema, true)

	// Open connections as each role for the privilege matrix and bound calls.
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
			t.Fatal("read sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	run("Namespace/Context", func(t *testing.T) {
		// The catalog inspection pins sync_d_context into the owner-only ACL
		// matrix: SECURITY DEFINER, VOLATILE, PARALLEL UNSAFE, CALLED ON NULL
		// INPUT, proretset=t, the two-boolean TABLE result, and the exact
		// search_path. assertSyncDAdmissionCatalog refuses on any mismatch.
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, ownerConn, schema, true),
			"read sql canonical namespace catalog differs for sync_d_context")
	})
	const contextSig = "sync_d_context(text,bytea,bigint,integer,text,text)"

	run("PublicExecute/NoContext", func(t *testing.T) {
		// outsider has no EXECUTE and no public execute remains after the
		// installer's REVOKE ALL ON FUNCTION FROM PUBLIC. The direct call
		// refuses 42501 before any SECURITY DEFINER body runs.
		_, err := conns[outsider].ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_context($1,decode($2,'hex'),0,0,$3,$4)",
			"acct", syncDOp, "realm", "agent")
		syncDAssert(t, syncTestSQLState(err) == "42501",
			"read sql outsider sync_d_context was not denied execute")
		var execute, grant bool
		err = ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
			has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
			outsider, schema+"."+contextSig).Scan(&execute, &grant)
		syncDAssert(t, err == nil && !execute && !grant,
			"read sql outsider effective privilege matrix differs")
	})

	run("PrivateCallable/Context", func(t *testing.T) {
		// The private-callable matrix: before any ACL grant, only the owner
		// may execute sync_d_context; server, worker, inbound, source and
		// peer all have no public EXECUTE. Ordinary runtime roles cannot
		// execute even after admission has been exercised, until the owner
		// grants EXECUTE explicitly.
		for _, role := range []string{server, worker, inbound, source, peer, outsider} {
			var execute bool
			err := ownerConn.QueryRowContext(ctx,
				"SELECT has_function_privilege($1::name,$2::text,'EXECUTE')",
				role, schema+"."+contextSig).Scan(&execute)
			syncDAssert(t, err == nil && !execute,
				"read sql pre-ACL role "+role+" unexpectedly has EXECUTE on sync_d_context")
		}
	})

	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+contextSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_context execute grant to inbound/source/peer failed")
	}

	run("ACL/Context", func(t *testing.T) {
		// After the owner's single GRANT EXECUTE, inbound/source/peer have
		// EXECUTE and nothing else on sync_d_context; outsider still does
		// not; server and worker still do not; only the owner holds the
		// grant option. The matrix is read from has_function_privilege.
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
				role, schema+"."+contextSig).Scan(&execute, &grant)
			syncDAssert(t, err == nil, "read sql sync_d_context privilege lookup failed for "+role)
			syncDAssert(t, execute == w.exec, "read sql sync_d_context EXECUTE differs for "+role)
			syncDAssert(t, grant == w.grant, "read sql sync_d_context WITH GRANT OPTION differs for "+role)
		}
	})

	const (
		account      = "draft-read-account"
		realm        = "draft-read-realm"
		agent        = "draft-read-agent"
		otherAccount = "other-read-account"
		otherRealm   = "other-read-realm"
		otherAgent   = "other-read-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("read sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "read sql inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "read sql source principal fixture", otherAccount, otherRealm, otherAgent, source)
	syncDAssert(t, seedTx.Commit() == nil, "read sql owner seed transaction did not commit")

	// AuthorizedContext/* exercises the full inbound bind-then-context flow,
	// so inbound needs EXECUTE on sync_d_open too. The grant is made after
	// the ACL/Context matrix so the matrix measures sync_d_context in
	// isolation under the per-routine grant rule.
	const openSig = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+openSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_open execute grant to inbound/source/peer failed")
	}

	openInbound := func(ctxTx context.Context, tx *sql.Tx, acct, rlm, agt string) (int64, int, error) {
		input := newSyncDOpenInput(acct, rlm, agt, syncDOp, "inbound")
		incoming, _ := json.Marshal(input.incoming)
		expected, _ := json.Marshal(input.expected)
		issuer, _ := json.Marshal(input.issuer)
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctxTx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),'inbound',$3,$4,$5::jsonb,$6::jsonb,$7::jsonb)",
			acct, syncDOp, rlm, agt, string(incoming), string(expected), string(issuer)).Scan(&xid, &pid)
		return xid, pid, err
	}

	run("AuthorizedContext/Inbound", func(t *testing.T) {
		// inbound login binds via sync_d_open, then calls sync_d_context in
		// the same transaction. The healthy call returns two booleans whose
		// values follow the incarnation lookup on a seeded account. This
		// leaf exercises every sync_d_context branch under the restricted
		// role: the mode peek, the first sync_d_require('preferences.d.inspect'),
		// the branch dispatch (absent+initial new arm), the realm/agent
		// reentry equality, the second sync_d_require('preferences.d.new'),
		// and both incarnation lookups.
		tx, err := conns[inbound].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql inbound authorized transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openInbound(ctx, tx, account, realm, agent)
		syncDAssert(t, err == nil, "read sql inbound sync_d_open failed")
		var op, ip bool
		err = tx.QueryRowContext(ctx,
			"SELECT original_present, issuer_present FROM "+schema+".sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
			account, syncDOp, xid, pid, realm, agent).Scan(&op, &ip)
		syncDAssert(t, err == nil, "read sql inbound sync_d_context returned an error")
		syncDAssert(t, op == true && ip == true,
			"read sql inbound sync_d_context present flags differ from (true,true)")
	})

	run("ForeignAccount/Context", func(t *testing.T) {
		// After a healthy inbound binding, the same restricted connection
		// calls sync_d_context on a different account. The ambient
		// sync_d_require guards refuse D0001 (no capability row for the
		// foreign account in session_user's scope) before any incarnation
		// lookup fires.
		tx, err := conns[inbound].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql foreign-account transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openInbound(ctx, tx, account, realm, agent)
		syncDAssert(t, err == nil, "read sql foreign-account bind failed")
		_, err = tx.ExecContext(ctx,
			"SELECT original_present, issuer_present FROM "+schema+".sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
			otherAccount, syncDOp, xid, pid, otherRealm, otherAgent)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql foreign-account sync_d_context did not refuse D0001")
	})

	run("PeerSession/Context", func(t *testing.T) {
		// A peer session (own login, not the bound login) in another
		// transaction cannot see the inbound role's sentinel/capsule. Its
		// sync_d_context call refuses D0001 at the mode peek.
		tx, err := conns[peer].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "read sql peer-session header lookup failed")
		_, err = tx.ExecContext(ctx,
			"SELECT original_present, issuer_present FROM "+schema+".sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
			account, syncDOp, xid, pid, realm, agent)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql peer-session sync_d_context did not refuse D0001")
	})

	run("Teardown", func(t *testing.T) {
		// The restricted connections are closed and the drop sweep in the
		// top-level cleanup owns the roles and database. This leaf verifies
		// that nothing holds a handle that would prevent Close from running.
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "read sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "read sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "read sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("read sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("read sql completed leaf count mismatch")
	}
	completed = true

	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("read sql procedure contract did not complete")
	}
}
