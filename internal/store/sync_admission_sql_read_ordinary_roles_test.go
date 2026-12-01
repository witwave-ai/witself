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

// syncDReadSQLOrdinaryRoleLeafPaths is the role-dependent leaf set for the
// ordinary read introduced by piece 3 (READ3). Each leaf exercises a
// privilege or isolation property of sync_d_read. Piece 4 (READ4) will add
// the reuse-branch leaves and piece 5 (READ5) the verifier lookup's.
const syncDReadSQLOrdinaryRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/Namespace/Read
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/PublicExecute/NoRead
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/PrivateCallable/Read
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/ACL/Read
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/SourceCannotRead
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/ForeignAccount/Read
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/PeerSession/Read
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/DirectEvidenceInsert/Read/Receipts
TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/Teardown`

// syncDReadSQLOrdinaryRoleParent drives TestSyncPrincipalDProcedureContract/ReadSQLOrdinary.
// Follows the same disposable-cluster pattern as the ReadSQLPrefix parent of
// piece 2: NOT RUN with no fatal when the disposable selector is unset (A32).
func syncDReadSQLOrdinaryRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReadSQLOrdinary/"
	expected := strings.Fields(syncDReadSQLOrdinaryRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "read sql ordinary role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_read_ordinary"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("read sql ordinary fixture catalog open failed")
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
				t.Error("read sql ordinary cleanup refused shared role")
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
			t.Error("read sql ordinary fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("read sql ordinary canonical role lookup failed")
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
			t.Fatal("read sql ordinary canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("read sql ordinary fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("read sql ordinary draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("read sql ordinary draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("read sql ordinary draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("read sql ordinary draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("read sql ordinary draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("read sql ordinary draft schema usage grant failed")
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
			t.Fatal("read sql ordinary restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	run("Namespace/Read", func(t *testing.T) {
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, ownerConn, schema, true),
			"read sql canonical namespace catalog differs for sync_d_read")
	})

	const readSig = "sync_d_read(text,bytea,bigint,integer,bytea)"

	run("PublicExecute/NoRead", func(t *testing.T) {
		_, err := conns[outsider].ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_read($1,decode($2,'hex'),0,0,NULL)",
			"acct", syncDOp)
		syncDAssert(t, syncTestSQLState(err) == "42501",
			"read sql outsider sync_d_read was not denied execute")
		var execute, grant bool
		err = ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
			has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`,
			outsider, schema+"."+readSig).Scan(&execute, &grant)
		syncDAssert(t, err == nil && !execute && !grant,
			"read sql outsider effective privilege matrix differs for sync_d_read")
	})

	run("PrivateCallable/Read", func(t *testing.T) {
		for _, role := range []string{server, worker, inbound, source, peer, outsider} {
			var execute bool
			err := ownerConn.QueryRowContext(ctx,
				"SELECT has_function_privilege($1::name,$2::text,'EXECUTE')",
				role, schema+"."+readSig).Scan(&execute)
			syncDAssert(t, err == nil && !execute,
				"read sql pre-ACL role "+role+" unexpectedly has EXECUTE on sync_d_read")
		}
	})

	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+readSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_read execute grant to inbound/source/peer failed")
	}
	const openSig = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
	if _, err := ownerConn.ExecContext(ctx,
		"GRANT EXECUTE ON FUNCTION "+schema+"."+openSig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
		t.Fatal("read sql sync_d_open execute grant to inbound/source/peer failed")
	}

	run("ACL/Read", func(t *testing.T) {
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
				role, schema+"."+readSig).Scan(&execute, &grant)
			syncDAssert(t, err == nil, "read sql sync_d_read privilege lookup failed for "+role)
			syncDAssert(t, execute == w.exec, "read sql sync_d_read EXECUTE differs for "+role)
			syncDAssert(t, grant == w.grant, "read sql sync_d_read WITH GRANT OPTION differs for "+role)
		}
	})

	const (
		account      = "draft-ordinary-account"
		realm        = "draft-ordinary-realm"
		agent        = "draft-ordinary-agent"
		otherAccount = "other-ordinary-account"
		otherRealm   = "other-ordinary-realm"
		otherAgent   = "other-ordinary-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("read sql ordinary owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "read sql ordinary inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "read sql ordinary source principal fixture", otherAccount, otherRealm, otherAgent, source)
	syncDAssert(t, seedTx.Commit() == nil, "read sql ordinary owner seed transaction did not commit")

	openSource := func(ctxTx context.Context, tx *sql.Tx, acct, rlm, agt string) (int64, int, error) {
		input := newSyncDOpenInput(acct, rlm, agt, syncDOp, "source")
		incomingBytes, _ := marshalSyncDOpen(input.incoming)
		expectedBytes, _ := marshalSyncDOpen(input.expected)
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctxTx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),'source',$3,$4,$5::jsonb,$6::jsonb,NULL::jsonb)",
			acct, syncDOp, rlm, agt, incomingBytes, expectedBytes).Scan(&xid, &pid)
		return xid, pid, err
	}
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

	run("SourceCannotRead", func(t *testing.T) {
		// Under source login, sync_d_open with mode='source' binds a source
		// capsule; sync_d_read with c.mode='source' is refused D0001 at the
		// mode check before any operation lookup.
		tx, err := conns[source].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql ordinary source-cannot-read transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openSource(ctx, tx, otherAccount, otherRealm, otherAgent)
		syncDAssert(t, err == nil, "read sql ordinary source-cannot-read source bind failed")
		_, err = tx.ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			otherAccount, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql ordinary source-bound sync_d_read did not refuse D0001")
	})

	run("ForeignAccount/Read", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql ordinary foreign-account transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := openInbound(ctx, tx, account, realm, agent)
		syncDAssert(t, err == nil, "read sql ordinary foreign-account bind failed")
		_, err = tx.ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			otherAccount, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql ordinary foreign-account sync_d_read did not refuse D0001")
	})

	run("PeerSession/Read", func(t *testing.T) {
		tx, err := conns[peer].BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "read sql ordinary peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "read sql ordinary peer-session header lookup failed")
		_, err = tx.ExecContext(ctx,
			"SELECT * FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			account, syncDOp, xid, pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"read sql ordinary peer-session sync_d_read did not refuse D0001")
	})

	run("DirectEvidenceInsert/Read/Receipts", func(t *testing.T) {
		// Under inbound login, direct INSERT into sync_receipts is refused
		// 42501. No grant on evidence relations exists for any restricted
		// role, so sync_d_read's protected envelope is the only writer.
		_, err := conns[inbound].ExecContext(ctx,
			"INSERT INTO "+schema+".sync_receipts(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,"+
				"original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,"+
				"issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,"+
				"acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,"+
				"canonical_body,signed_bytes,settled_at,retain_until) VALUES ($1,decode($2,'hex'),0,"+
				"decode($3,'hex'),1,'installation','replica','lineage',9,'fixture-issuer',0,decode($3,'hex'),"+
				"'fixture-stream','{\"epoch\":\"0\"}',1,'ck',decode(repeat('cc',32),'hex'),'accepted','applied',"+
				"decode('00','hex'),'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),now(),now()+interval '37 days')",
			account, syncDOp, syncDMarker)
		syncDAssert(t, syncTestSQLState(err) == "42501",
			"read sql ordinary inbound direct sync_receipts INSERT did not refuse 42501")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "read sql ordinary teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "read sql ordinary teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "read sql ordinary teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("read sql ordinary expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("read sql ordinary completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("read sql ordinary procedure contract did not complete")
	}
}
