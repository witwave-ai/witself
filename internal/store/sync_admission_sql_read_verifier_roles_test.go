package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/testenv"
)

// syncDReadSQLVerifierRoleLeafPaths is the role-dependent leaf set of
// sync_d_verifier (piece 5, READ5): its privileges, and the account, mode and
// session it accepts under restricted roles on the disposable server.
const syncDReadSQLVerifierRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Namespace/Verifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/PublicExecute/NoVerifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/PrivateCallable/Verifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/ACL/Verifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Verifier/IssueAuthorized
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Verifier/SourceCannotIssue
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Verifier/SourceCannotHistory
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Verifier/HistoryWithoutRead
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/ForeignAccount/Verifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/ForeignAccount/VerifierRowNotRead
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/PeerSession/Verifier
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/PeerSession/VerifierOtherHeader
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/DirectEvidenceInsert/VerifierHistory
TestSyncPrincipalDProcedureContract/ReadSQLVerifier/Teardown`

// syncDReadSQLVerifierRoleParent drives the ReadSQLVerifier sub-parent of the
// restricted-role contract, beside ReadSQL and ReadSQLPrefix.
func syncDReadSQLVerifierRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReadSQLVerifier/"
	expected := strings.Fields(syncDReadSQLVerifierRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "read sql verifier role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_read_verifier"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("read sql verifier fixture catalog open failed")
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
				t.Error("read sql verifier cleanup refused shared role")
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
			t.Error("read sql verifier fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("read sql verifier canonical role lookup failed")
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
			t.Fatal("read sql verifier canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("read sql verifier fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("read sql verifier draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("read sql verifier draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("read sql verifier draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("read sql verifier draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("read sql verifier draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("read sql verifier draft schema usage grant failed")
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
			t.Fatal("read sql verifier restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const verifierSig = "sync_d_verifier(text,bytea,bigint,integer,text,jsonb)"
	issuer := syncDVerifierJSON(syncDVerifierIssuer())
	locator := syncDVerifierJSON(syncDVerifierLocator())
	verifierCall := `SELECT count(*)::text || ':' || coalesce(string_agg(v.found::text || '/' ||
		coalesce(encode(v.public_key,'hex'),'-'), ','),'') FROM ` + schema +
		`.sync_d_verifier($1,decode($2,'hex'),$3,$4,$5,$6::jsonb) AS v`

	run("Namespace/Verifier", func(t *testing.T) {
		// The catalog check holds sync_d_verifier to owner-only EXECUTE,
		// SECURITY DEFINER, its explicit search_path and its exact result type.
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, ownerConn, schema, true),
			"read sql verifier canonical namespace catalog differs for sync_d_verifier")
	})

	run("PublicExecute/NoVerifier", func(t *testing.T) {
		_, err := conns[outsider].ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_verifier($1,decode($2,'hex'),0,0,'issue','{}'::jsonb)", "acct", syncDOp)
		syncDAssert(t, syncTestSQLState(err) == "42501", "read sql verifier outsider sync_d_verifier was not denied execute")
		var execute, grant bool
		err = ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
			has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
			outsider, schema+"."+verifierSig).Scan(&execute, &grant)
		syncDAssert(t, err == nil && !execute && !grant, "read sql verifier outsider effective privilege matrix differs for sync_d_verifier")
	})

	run("PrivateCallable/Verifier", func(t *testing.T) {
		for _, role := range []string{server, worker, inbound, source, peer, outsider} {
			var execute bool
			err := ownerConn.QueryRowContext(ctx, "SELECT has_function_privilege($1::name,$2::text,'EXECUTE')",
				role, schema+"."+verifierSig).Scan(&execute)
			syncDAssert(t, err == nil && !execute, "read sql verifier pre-ACL role "+role+" unexpectedly has EXECUTE on sync_d_verifier")
		}
	})

	for _, sig := range []string{verifierSig, "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"} {
		if _, err := ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+
			strings.Join([]string{inbound, source, peer}, ",")); err != nil {
			t.Fatal("read sql verifier execute grant to inbound/source/peer failed")
		}
	}

	run("ACL/Verifier", func(t *testing.T) {
		wants := map[string][2]bool{owner: {true, true}, server: {false, false}, worker: {false, false},
			inbound: {true, false}, source: {true, false}, peer: {true, false}, outsider: {false, false}}
		for role, w := range wants {
			var execute, grant bool
			err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
				has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
				role, schema+"."+verifierSig).Scan(&execute, &grant)
			syncDAssert(t, err == nil, "read sql verifier sync_d_verifier privilege lookup failed for "+role)
			syncDAssert(t, execute == w[0] && grant == w[1], "read sql verifier sync_d_verifier privileges differ for "+role)
		}
	})

	const (
		account      = "draft-verifier-account"
		otherAccount = "other-verifier-account"
		thirdAccount = "third-verifier-account"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("read sql verifier owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "read sql verifier inbound principal fixture", account, account+"-realm", account+"-agent", inbound)
	syncDSeed(t, seedTx, "read sql verifier source principal fixture", otherAccount, otherAccount+"-realm", otherAccount+"-agent", source)
	syncDSeed(t, seedTx, "read sql verifier third principal fixture", thirdAccount, thirdAccount+"-realm", thirdAccount+"-agent", inbound)
	// The bound account and the source account hold a row for the same locator;
	// the third account holds none.
	for _, row := range [][2]string{{account, syncDVerifierKey}, {otherAccount, syncDVerifierSibling}} {
		syncDExec(t, seedTx, "read sql verifier owner verifier row seed failed", `INSERT INTO sync_verifier_history
			(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode($2,'hex'),'2026-01-01T00:00:00Z')`, row[0], row[1])
	}
	syncDAssert(t, seedTx.Commit() == nil, "read sql verifier owner seed transaction did not commit")

	open := func(tx *sql.Tx, acct, mode string) (int64, int, error) {
		in := newSyncDOpenInput(acct, acct+"-realm", acct+"-agent", syncDOp, mode)
		incoming, _ := marshalSyncDOpen(in.incoming)
		expected, _ := marshalSyncDOpen(in.expected)
		var issuerArg any
		if mode == "inbound" {
			issuerArg, _ = marshalSyncDOpen(in.issuer)
		}
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctx, "SELECT physical_tx, backend_pid FROM "+schema+
			".sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)",
			acct, syncDOp, mode, in.realm, in.agent, incoming, expected, issuerArg).Scan(&xid, &pid)
		return xid, pid, err
	}
	// bound opens a binding under login and returns its transaction and header.
	bound := func(t *testing.T, login, acct, mode, site string) (*sql.Tx, int64, int) {
		t.Helper()
		tx, err := conns[login].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, site+": transaction did not begin")
		t.Cleanup(func() { _ = tx.Rollback() })
		xid, pid, err := open(tx, acct, mode)
		syncDAssert(t, err == nil, site+": binding did not open")
		return tx, xid, pid
	}

	// The owner's change of the capsule (A70): no routine of this cut moves a
	// phase, and the binding row exists only in the login's own transaction, so
	// a fixture function the owner owns, in a fixture schema outside the
	// draft's namespace, sets the phase of the caller's own binding there.
	fixture := schema + "_fixture"
	for _, statement := range []string{
		"CREATE SCHEMA " + fixture + " AUTHORIZATION " + pgx.Identifier{owner}.Sanitize(),
		"GRANT USAGE ON SCHEMA " + fixture + " TO " + inbound,
	} {
		if _, err := admin.ExecContext(ctx, statement); err != nil {
			t.Fatal("read sql verifier owner phase fixture schema failed")
		}
	}
	for _, statement := range []string{
		`CREATE FUNCTION ` + fixture + `.owner_phase(acct text, phase text) RETURNS void
			LANGUAGE sql SECURITY DEFINER SET search_path TO pg_catalog, ` + schema + `, pg_temp AS $phase$
			UPDATE ` + schema + `.sync_writer_capabilities
			   SET manifest_version = (manifest_version::jsonb || jsonb_build_object('phase', phase))::text
			 WHERE account_id = acct AND principal = session_user AND NOT enabled
			   AND capability LIKE '$d/open/%' $phase$`,
		"REVOKE ALL ON FUNCTION " + fixture + ".owner_phase(text,text) FROM PUBLIC",
		"GRANT EXECUTE ON FUNCTION " + fixture + ".owner_phase(text,text) TO " + inbound,
	} {
		if _, err := ownerConn.ExecContext(ctx, statement); err != nil {
			t.Fatal("read sql verifier owner phase fixture function failed")
		}
	}
	observed := func(t *testing.T, tx *sql.Tx, acct, site string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, "SELECT "+fixture+".owner_phase($1,'observed')", acct)
		syncDAssert(t, err == nil, site+": the owner's change of the capsule to observed failed")
	}

	run("Verifier/IssueAuthorized", func(t *testing.T) {
		tx, xid, pid := bound(t, inbound, account, "inbound", "read sql verifier issue authorized")
		// The owner's change of the capsule reaches observed; no routine of this cut moves a phase (A70).
		observed(t, tx, account, "read sql verifier issue authorized")
		var got string
		err := tx.QueryRowContext(ctx, verifierCall, account, syncDOp, xid, pid, "issue", issuer).Scan(&got)
		syncDAssert(t, err == nil && got == "1:true/"+syncDVerifierKey,
			"read sql verifier inbound login did not receive its own stored verifier row")
	})

	run("Verifier/SourceCannotIssue", func(t *testing.T) {
		tx, xid, pid := bound(t, source, otherAccount, "source", "read sql verifier source issue")
		_, err := tx.ExecContext(ctx, verifierCall, otherAccount, syncDOp, xid, pid, "issue", issuer)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier source binding issuance lookup was not refused D0001")
	})

	run("Verifier/SourceCannotHistory", func(t *testing.T) {
		tx, xid, pid := bound(t, source, otherAccount, "source", "read sql verifier source history")
		_, err := tx.ExecContext(ctx, verifierCall, otherAccount, syncDOp, xid, pid, "history", locator)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier source binding history lookup was not refused D0001")
	})

	run("Verifier/HistoryWithoutRead", func(t *testing.T) {
		tx, xid, pid := bound(t, inbound, account, "inbound", "read sql verifier history without read")
		_, err := tx.ExecContext(ctx, verifierCall, account, syncDOp, xid, pid, "history", locator)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier history lookup without read_last was not refused D0001")
	})

	run("ForeignAccount/Verifier", func(t *testing.T) {
		tx, xid, pid := bound(t, inbound, account, "inbound", "read sql verifier foreign account")
		_, err := tx.ExecContext(ctx, verifierCall, otherAccount, syncDOp, xid, pid, "issue", issuer)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier lookup naming another account was not refused D0001")
	})

	run("ForeignAccount/VerifierRowNotRead", func(t *testing.T) {
		// The third account holds no row; the rows of the other two accounts for
		// the same locator must not answer for it.
		tx, xid, pid := bound(t, inbound, thirdAccount, "inbound", "read sql verifier foreign row")
		// The owner's change of the capsule reaches observed; no routine of this cut moves a phase (A70).
		observed(t, tx, thirdAccount, "read sql verifier foreign row")
		var got string
		err := tx.QueryRowContext(ctx, verifierCall, thirdAccount, syncDOp, xid, pid, "issue", issuer).Scan(&got)
		syncDAssert(t, err == nil && got == "1:false/-", "read sql verifier another account's stored row answered the lookup")
	})

	run("PeerSession/Verifier", func(t *testing.T) {
		tx, err := conns[peer].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql verifier peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "read sql verifier peer-session header lookup failed")
		_, err = tx.ExecContext(ctx, verifierCall, account, syncDOp, xid, pid, "issue", issuer)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier peer session without a binding was not refused D0001")
	})

	run("PeerSession/VerifierOtherHeader", func(t *testing.T) {
		// The peer login holds EXECUTE and names the inbound session's open
		// binding by its exact header; the binding answers only its own session.
		_, xid, pid := bound(t, inbound, account, "inbound", "read sql verifier other header")
		tx, err := conns[peer].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql verifier other-header peer transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, verifierCall, account, syncDOp, xid, pid, "issue", issuer)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql verifier another session's binding header was not refused D0001")
	})

	run("DirectEvidenceInsert/VerifierHistory", func(t *testing.T) {
		_, err := conns[inbound].ExecContext(ctx, `INSERT INTO `+schema+`.sync_verifier_history
			(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,'direct-issuer','fixture-stream','fixture-key',decode($2,'hex'),'2026-01-01T00:00:00Z')`, account, syncDVerifierKey)
		syncDAssert(t, syncTestSQLState(err) == "42501", "read sql verifier inbound login wrote a verifier row directly")
		_, err = conns[inbound].ExecContext(ctx, "SELECT FROM "+schema+".sync_verifier_history FOR SHARE")
		syncDAssert(t, syncTestSQLState(err) == "42501", "read sql verifier inbound login read verifier rows directly")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "read sql verifier teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "read sql verifier teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "read sql verifier teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("read sql verifier expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("read sql verifier completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("read sql verifier procedure contract did not complete")
	}
}
