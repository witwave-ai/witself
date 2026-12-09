package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/testenv"
)

// syncDFinishSQLRoleLeafPaths is the role-dependent leaf set of
// sync_d_finish (piece FIN2): real logins on the disposable server, the real
// chain open, observe, stage, reserve and finish as the restricted inbound
// login through its first COMMIT, the issuance lookup at reserved as that
// login (OC10), the owner as the only writer of rights and seeds (A86), and
// the stream relations the finish writes closed to every other writer.
const syncDFinishSQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/FinishSQL/Catalog/Attributes
TestSyncPrincipalDProcedureContract/FinishSQL/Catalog/Privileges
TestSyncPrincipalDProcedureContract/FinishSQL/Authorized/VerifierAtReserved
TestSyncPrincipalDProcedureContract/FinishSQL/Authorized/InboundFinishCommits
TestSyncPrincipalDProcedureContract/FinishSQL/Authorized/InboundNestedPastLimit
TestSyncPrincipalDProcedureContract/FinishSQL/ReserveOnly/CommitRefused
TestSyncPrincipalDProcedureContract/FinishSQL/WithoutExecute/Source
TestSyncPrincipalDProcedureContract/FinishSQL/WithoutExecute/Application
TestSyncPrincipalDProcedureContract/FinishSQL/InspectWithoutNew/Finish
TestSyncPrincipalDProcedureContract/FinishSQL/DirectWrite/AcceptanceCounter
TestSyncPrincipalDProcedureContract/FinishSQL/DirectWrite/Outbox
TestSyncPrincipalDProcedureContract/FinishSQL/DirectWrite/Receipt
TestSyncPrincipalDProcedureContract/FinishSQL/DirectWrite/Capsule
TestSyncPrincipalDProcedureContract/FinishSQL/Memberships/NoWriteByRoleChange
TestSyncPrincipalDProcedureContract/FinishSQL/Teardown`

// syncDFinishSchemaQueryer calls the finish in the leaf's schema.
type syncDFinishSchemaQueryer struct {
	q      syncDFinishQueryer
	schema string
}

func (s syncDFinishSchemaQueryer) QueryContext(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	return s.q.QueryContext(ctx, strings.Replace(statement, "sync_d_finish(", s.schema+".sync_d_finish(", 1), args...)
}

// syncDFinishSchemaCall is the finish in the leaf's schema as one call of
// the refusal wrappers, on the fixture's transaction: the role parent's
// refusal is decided by syncDReserveAsStated and delivered by reserveFailed,
// through reserveRefused, as every refusal leaf's is (FIN2-F1; their
// controls are Helpers/RefusalIsTheLiteral and Helpers/RefusedFailsItsLeaf).
type syncDFinishSchemaCall struct {
	args   syncDFinishArgs
	schema string
}

// answer makes the finish call in the leaf's schema.
func (c syncDFinishSchemaCall) answer(f syncDBindingFixture) error {
	return syncDFinishQuery(context.Background(), syncDFinishSchemaQueryer{q: f.tx, schema: c.schema}, c.args, f.account)
}

// syncDFinishReserveSchemaQueryer calls the reserve in the leaf's schema.
type syncDFinishReserveSchemaQueryer struct {
	q      syncDReserveQueryer
	schema string
}

func (s syncDFinishReserveSchemaQueryer) QueryContext(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	return s.q.QueryContext(ctx, strings.Replace(statement, "FROM sync_d_reserve(", "FROM "+s.schema+".sync_d_reserve(", 1), args...)
}

// syncDFinishSQLRoleParent drives TestSyncPrincipalDProcedureContract/FinishSQL
// on the pattern of the ReserveSQL parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDFinishSQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/FinishSQL/"
	expected := strings.Fields(syncDFinishSQLRoleLeafPaths)
	draft := testenv.DisposableCluster(t)
	if draft == nil {
		for _, path := range expected {
			t.Run(strings.TrimPrefix(path, prefix), func(t *testing.T) { t.Skip("NOT RUN disposable_cluster_unavailable") })
		}
		unavailable = true
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	visited := make(map[string]bool)
	run := func(name string, check func(*testing.T) bool) {
		t.Run(name, func(t *testing.T) {
			syncDAssert(t, check(t), "finish sql role leaf "+name+" did not run its own entry")
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "finish sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_finish"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("finish sql fixture catalog open failed")
	}
	var created []string
	canonical := syncPrincipalRoleNames()
	inbound, source := draft.Database()+"_d", draft.Database()+"_a"
	roles := append(canonical, inbound, source)
	shared := make(map[string]bool)
	clean := func() bool {
		ok := draft.Close() == nil
		pending := created[:0]
		for _, role := range created {
			if shared[role] {
				t.Error("finish sql cleanup refused shared role")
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
			t.Error("finish sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("finish sql canonical role lookup failed")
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
			t.Fatal("finish sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("finish sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("finish sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("finish sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("finish sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("finish sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("finish sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source}, ",")); err != nil {
		t.Fatal("finish sql draft schema usage grant failed")
	}
	registerSyncDDisposableFixture(t, admin, draft)
	loadSyncDAdmissionDraft(t, admin, schema, true)

	dbs, conns := make(map[string]*sql.DB), make(map[string]*sql.Conn)
	server, worker := string(SyncPrincipalServer), string(SyncPrincipalWorker)
	for _, role := range append([]string{owner, server, worker}, inbound, source) {
		login, assumedRole := role, ""
		key, freshLogin := logins[role]
		if !freshLogin {
			login, assumedRole = "", role
		}
		db := syncDPrincipalDB(t, syncDPrincipalDSN(t, draft.AdminDSN(), schema, login, key), assumedRole)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal("finish sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const (
		finishSig   = "sync_d_finish(text,bytea,bigint,integer,text,text,jsonb,jsonb,bytea,bytea,bytea,bytea,timestamptz,bytea,bytea)"
		reserveSig  = "sync_d_reserve(text,bytea,bigint,integer,text,text,text,jsonb,jsonb,bytea,bytea,jsonb)"
		stageSig    = "sync_d_stage(text,bytea,bigint,integer,text,text,jsonb,bytea,bytea,bytea,bytea,jsonb,timestamptz,jsonb)"
		observeSig  = "sync_d_observe(text,bytea,bigint,integer,text,text,text)"
		openSig     = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
		verifierSig = "sync_d_verifier(text,bytea,bigint,integer,text,jsonb)"
		account     = "draft-finish-account"
		committing  = "draft-finish-commit"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("finish sql owner seed transaction did not begin")
	}
	for _, acct := range []string{account, committing} {
		syncDSeed(t, seedTx, "finish sql inbound principal fixture "+acct, acct, acct+"-realm", acct+"-agent", inbound)
		syncDExec(t, seedTx, "finish sql owner counter seed failed for "+acct,
			"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,$2)", acct, syncDStgPriorCount)
		syncDExec(t, seedTx, "finish sql owner verifier seed failed for "+acct, `INSERT INTO sync_verifier_history
			(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,'fixture-issuer',$2,'fixture-key',decode($3,'hex'),'2026-01-01T00:00:00Z')`, acct, syncDRsvStream, syncDVerifierKey)
	}
	syncDAssert(t, seedTx.Commit() == nil, "finish sql owner seed transaction did not commit")

	// reserved opens, observes `absent`, stages and reserves the inbound
	// login's binding of an account through the real routines. The opening
	// carries newSyncDOpenInput's default origin sequence; no competitor is
	// seeded at it, so sync_d_open freezes collision false.
	reserved := func(t *testing.T, tx *sql.Tx, acct, site string) (syncDBindingFixture, syncDOpenInput, syncDReserveOut) {
		t.Helper()
		realm, agent := acct+"-realm", acct+"-agent"
		in := newSyncDOpenInput(acct, realm, agent, syncDOp, "inbound")
		syncDStageOpening(nil)(&in)
		incomingBytes, _ := marshalSyncDOpen(in.incoming)
		expectedBytes, _ := marshalSyncDOpen(in.expected)
		issuerBytes, _ := marshalSyncDOpen(in.issuer)
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)",
			acct, syncDOp, in.mode, realm, agent, incomingBytes, expectedBytes, string(issuerBytes)).Scan(&xid, &pid)
		syncDAssert(t, err == nil, site+": open failed")
		var observed string
		var priorID, priorEnvelope []byte
		err = tx.QueryRowContext(ctx, "SELECT observed, prior_id, prior_envelope FROM "+schema+
			".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'ordinary')", acct, syncDOp, xid, pid, realm, agent).Scan(&observed, &priorID, &priorEnvelope)
		syncDAssert(t, err == nil && observed == "absent" && priorID == nil && priorEnvelope == nil, site+": the observation was not answered absent")
		f := syncDBindingFixture{t: t, tx: tx, account: acct, realm: realm, agent: agent, xid: xid, pid: pid}
		statement := strings.Replace(syncDStageStatement, "FROM sync_d_stage(", "FROM "+schema+".sync_d_stage(", 1)
		a := f.stageArgs(in)
		var document, at string
		err = tx.QueryRowContext(ctx, statement, acct, a.op, a.xid, a.pid, a.realm, a.agent,
			syncDStageJSON(a.original), a.input, a.expectedPrior, a.generation, a.envlpe, syncDStageJSON(a.document), a.sourceTime,
			syncDStageJSON(a.touch)).Scan(&document, &at)
		syncDAssert(t, err == nil && at == syncDStgTime, site+": the stage was not accepted")
		r := f.finishReserveArgs(in, syncDStgInput)
		out := syncDReserveQuery(ctx, syncDFinishReserveSchemaQueryer{q: tx, schema: schema}, r, acct)
		syncDAssert(t, out.err == nil && out.ordinal == 1, site+": the reserve was not accepted at ordinal 1")
		return f, in, out
	}
	finish := func(f syncDBindingFixture, a syncDFinishArgs, q syncDFinishQueryer) error {
		return syncDFinishQuery(ctx, syncDFinishSchemaQueryer{q: q, schema: schema}, a, f.account)
	}

	run("Catalog/Attributes", func(t *testing.T) bool {
		// The owner, the security, the search path and the other attributes
		// of the finish are the stage's, read from the catalog.
		const attributes = `SELECT concat_ws('/', pg_get_userbyid(p.proowner), p.prosecdef, p.proconfig::text, p.provolatile,
			p.proparallel, p.proleakproof, p.proisstrict, l.lanname) FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang
			WHERE p.oid = $1::regprocedure`
		var finishAttrs, stageAttrs string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, attributes, schema+"."+finishSig).Scan(&finishAttrs) == nil &&
			ownerConn.QueryRowContext(ctx, attributes, schema+"."+stageSig).Scan(&stageAttrs) == nil,
			"finish sql routine attributes unavailable")
		syncDAssert(t, finishAttrs == stageAttrs && finishAttrs == owner+"/t/{\"search_path=pg_catalog, "+schema+", pg_temp\"}/v/u/f/f/plpgsql",
			"finish sql routine attributes are not the stage's")
		return true
	})

	run("Catalog/Privileges", func(t *testing.T) bool {
		// As installed the finish's ACL is the stage's (owner only). The
		// owner then grants the inbound entries to the inbound login only
		// (the source login has no finish), and every role holds EXECUTE on
		// the finish exactly as granted.
		const acl = "SELECT coalesce(proacl::text, '') FROM pg_proc WHERE oid = $1::regprocedure"
		var finishACL, stageACL string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, acl, schema+"."+finishSig).Scan(&finishACL) == nil &&
			ownerConn.QueryRowContext(ctx, acl, schema+"."+stageSig).Scan(&stageACL) == nil, "finish sql routine ACL unavailable")
		syncDAssert(t, finishACL == stageACL && finishACL == "{"+owner+"="+"X/"+owner+"}", "finish sql installed ACL is not the stage's")
		for _, sig := range []string{finishSig, reserveSig, stageSig, observeSig, openSig, verifierSig} {
			_, err := ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+inbound)
			syncDAssert(t, err == nil, "finish sql execute grant to inbound failed")
		}
		for _, role := range []string{owner, server, worker, inbound, source} {
			var has bool
			err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1, $2::regprocedure, 'EXECUTE')`,
				role, schema+"."+finishSig).Scan(&has)
			syncDAssert(t, err == nil && has == (role == owner || role == inbound), "finish sql EXECUTE of "+role+" is not the granted one")
		}
		return true
	})

	run("Authorized/VerifierAtReserved", func(t *testing.T) bool {
		// OC10 (A114): the inbound login's issuance lookup at reserved
		// returns the stored row of the bound issuer (a stored row, A2).
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "finish sql verifier transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, _, _ := reserved(t, tx, account, "finish sql verifier at reserved")
		var found bool
		var key []byte
		err = tx.QueryRowContext(ctx, "SELECT found, public_key FROM "+schema+".sync_d_verifier($1,decode($2,'hex'),$3,$4,'issue',$5::jsonb)",
			account, syncDOp, f.xid, f.pid, syncDVerifierJSON(syncDVerifierIssuer())).Scan(&found, &key)
		syncDAssert(t, err == nil && found && fmt.Sprintf("%x", key) == syncDVerifierKey, "finish sql the issuance lookup at reserved did not return the stored row")
		return true
	})

	run("Authorized/InboundFinishCommits", func(t *testing.T) bool {
		// The inbound login's real chain through its first COMMIT: open,
		// observe `absent`, stage, reserve, finish, COMMIT. The owner then
		// reads the receipt at ordinal 1 with the reserved settlement and
		// the login's body and signature, the pending member 1, the counter
		// at 1, the operation terminal, and no binding.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "finish sql inbound finish transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, in, out := reserved(t, tx, committing, "finish sql inbound finish")
		a, _ := f.finishArgs(in, out)
		syncDAssert(t, finish(f, a, tx) == nil, "finish sql the inbound login's finish was not accepted")
		syncDAssert(t, tx.Commit() == nil, "finish sql the inbound login's finished binding did not commit")
		var image string
		err = ownerConn.QueryRowContext(ctx, `SELECT concat_ws('/',
			(SELECT acceptance_ordinal::text || ' ' || to_char(settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') || ' ' ||
				(canonical_body = $2)::text || ' ' || (signed_bytes = $3)::text FROM sync_receipts WHERE account_id=$1),
			(SELECT string_agg(through_ordinal::text || ' ' || state || ' ' || octet_length(prefix_members)::text, ',') FROM sync_publication_outbox WHERE account_id=$1),
			(SELECT last_accepted::text FROM sync_acceptance_counter WHERE account_id=$1),
			(SELECT admission_state FROM sync_operations WHERE account_id=$1),
			(SELECT count(*)::text FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'))`,
			committing, a.body, a.signature).Scan(&image)
		syncDAssert(t, err == nil && image == "1 "+out.settled+" true true/1 pending 114/1/terminal/0",
			"finish sql the committed rows are not the inbound login's finish")
		return true
	})

	run("Authorized/InboundNestedPastLimit", func(t *testing.T) bool {
		// B3 (A124): the inbound login's finish of a reserved binding with
		// the body or the causal result nested past the server's limit, the
		// whole value or a member of it, each within its byte bound, is
		// refused D0003 at the parse block; the refusals leave the binding
		// and the stream as they were, so the finish with the binding's own
		// bytes is then accepted at ordinal 1.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "finish sql inbound nesting transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, in, out := reserved(t, tx, account, "finish sql inbound nesting")
		past := 0
		for _, n := range syncDFinishNestings() {
			if !n.past {
				continue
			}
			a, _ := f.finishArgs(in, out)
			if n.causal {
				a.causal = n.build(a.causal.([]byte))
			} else {
				a.body = n.build(a.body.([]byte))
			}
			f.reserveRefused(syncDFinishSchemaCall{args: a, schema: schema}, "D0003", syncDFinBodyShape,
				"finish sql the inbound login's finish with "+n.name+" was not refused D0003")
			past++
		}
		syncDAssert(t, past == 4, "finish sql the inbound login did not send the four values nested past the limit")
		a, _ := f.finishArgs(in, out)
		syncDAssert(t, finish(f, a, tx) == nil, "finish sql the inbound login's finish after the nesting refusals was not accepted")
		return true
	})

	run("ReserveOnly/CommitRefused", func(t *testing.T) bool {
		// M102's real reserve-only witness (SPEC3 §9): the inbound login
		// reserves and commits without a finish; the completion trigger
		// refuses the COMMIT (D0003), and the owner then finds no counter,
		// member or receipt of the account.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "finish sql reserve-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		reserved(t, tx, account, "finish sql reserve-only")
		code, text := syncDObserveError(tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, "finish sql the reserved binding committed without its finish")
		var rows int
		err = ownerConn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1)
			+ (SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1) + (SELECT count(*) FROM sync_receipts WHERE account_id=$1)`,
			account).Scan(&rows)
		syncDAssert(t, err == nil && rows == 0, "finish sql a stream row of the refused reserve-only commit remains")
		return true
	})

	for _, who := range []struct{ name, role string }{{"Source", source}, {"Application", server}} {
		run("WithoutExecute/"+who.name, func(t *testing.T) bool {
			// A login without EXECUTE on the finish is refused before the
			// routine runs: 42501.
			tx, err := conns[who.role].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			syncDAssert(t, err == nil, "finish sql "+who.name+" transaction did not begin")
			defer func() { _ = tx.Rollback() }()
			f := syncDBindingFixture{t: t, tx: tx, account: account, realm: account + "-realm", agent: account + "-agent", xid: 1, pid: 1}
			a, _ := f.finishArgs(newSyncDOpenInput(account, f.realm, f.agent, syncDOp, "inbound"), syncDReserveOut{ordinal: 1, settled: syncDStgTime})
			syncDAssert(t, syncTestSQLState(finish(f, a, tx)) == "42501", "finish sql "+who.name+" login's finish was not refused 42501")
			return true
		})
	}

	run("InspectWithoutNew/Finish", func(t *testing.T) bool {
		// The owner disables the login's new right after the reserve; the
		// finish of the ordinary class needs it (N5).
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability='preferences.d.new'`
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "finish sql inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, in, out := reserved(t, tx, account, "finish sql inspect-only")
		_, err = ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "finish sql owner could not disable the new right")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		a, _ := f.finishArgs(in, out)
		f.reserveRefused(syncDFinishSchemaCall{args: a, schema: schema}, "D0001", syncDFinDenied, "finish sql finish without the new right was not refused D0001")
		return true
	})

	// The application role and the inbound login write none of the three
	// stream relations the finish writes, nor the binding's relation, whose
	// row the finish moves to done (W4; FIN2-F3). From the catalog each role holds
	// none of INSERT, UPDATE, DELETE and TRUNCATE (for INSERT and UPDATE on
	// no column either), and each of the four statements is refused 42501;
	// the assertions are counted, roles times privileges times the two kinds.
	directWrites := []struct{ name, table, insert string }{
		{"AcceptanceCounter", "sync_acceptance_counter", "INSERT INTO %s (account_id,issuer_stream,last_accepted) VALUES ($1,'s',0)"},
		{"Outbox", "sync_publication_outbox", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Receipt", "sync_receipts", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Capsule", "sync_writer_capabilities", "INSERT INTO %s (account_id) VALUES ($1)"},
	}
	// Checked once, before any row runs (FIN2-F4): the rows name, one each and
	// in this order, the counter, the outbox, the receipts and the binding, so
	// their tables are pairwise different and are exactly the relations the
	// finish writes. A row given another row's table, or a relation the finish
	// does not write, fails here: the rows' own leaves can pass with such a
	// row (the binding's row given the receipts' table passed every leaf).
	var tables []string
	for _, rel := range directWrites {
		tables = append(tables, rel.table)
	}
	syncDAssert(t, strings.Join(tables, " ") == "sync_acceptance_counter sync_publication_outbox sync_receipts sync_writer_capabilities",
		"finish sql the direct-write rows do not name the counter, the outbox, the receipts and the binding, one each")
	for _, rel := range directWrites {
		run("DirectWrite/"+rel.name, func(t *testing.T) bool {
			table := schema + "." + rel.table
			statements := [][2]string{
				{"INSERT", fmt.Sprintf(rel.insert, table)},
				{"UPDATE", "UPDATE " + table + " SET account_id = $1 WHERE account_id = $1"},
				{"DELETE", "DELETE FROM " + table + " WHERE account_id = $1"},
				{"TRUNCATE", "TRUNCATE " + table},
			}
			asserted := 0
			for _, role := range []string{inbound, server} {
				who := map[string]string{inbound: "inbound login", server: "application role"}[role]
				for _, statement := range statements {
					var held bool
					err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					if err == nil && !held && (statement[0] == "INSERT" || statement[0] == "UPDATE") {
						err = ownerConn.QueryRowContext(ctx, "SELECT has_any_column_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					}
					syncDAssert(t, err == nil && !held, "finish sql "+who+" holds "+statement[0]+" on the "+rel.name+" relation")
					asserted++
				}
				for _, statement := range statements {
					args := []any{account}
					if statement[0] == "TRUNCATE" {
						args = nil
					}
					_, err := conns[role].ExecContext(ctx, statement[1], args...)
					syncDAssert(t, syncTestSQLState(err) == "42501", "finish sql "+who+"'s "+statement[0]+" of the "+rel.name+" relation was not refused 42501")
					asserted++
				}
			}
			syncDAssert(t, asserted == 2*4*2, "finish sql the direct-write assertions of the "+rel.name+" relation are not two roles times four privileges times two")
			return true
		})
	}

	run("Memberships/NoWriteByRoleChange", func(t *testing.T) bool {
		// A write right the login could reach only by a role change: the
		// memberships of the inbound login and of the application role are
		// walked from the catalog at any depth, and no reached role holds
		// INSERT, UPDATE, DELETE or TRUNCATE on the three stream relations or
		// the seven relations of the stage; neither can change to the owner.
		const reach = `WITH RECURSIVE r(oid) AS (SELECT oid FROM pg_roles WHERE rolname = $1
			UNION SELECT m.roleid FROM pg_auth_members m JOIN r ON m.member = r.oid)
			SELECT array_agg(pg_get_userbyid(oid) ORDER BY pg_get_userbyid(oid)) FROM r`
		relations := []string{"sync_acceptance_counter", "sync_publication_outbox", "sync_receipts", "sync_operations",
			"sync_operation_payloads", "sync_tx_admissions", "sync_tx_touches", "sync_bundles", "sync_bundle_operations",
			"sync_finalized_counter"}
		checked := 0
		for _, start := range []string{inbound, server} {
			var raw string
			err := ownerConn.QueryRowContext(ctx, "SELECT ("+reach+")::text", start).Scan(&raw)
			syncDAssert(t, err == nil, "finish sql the memberships of "+start+" could not be walked")
			reached := strings.Split(strings.Trim(raw, "{}"), ",")
			syncDAssert(t, len(reached) >= 1 && strings.Contains(raw, start), "finish sql the walk did not start at the role itself")
			for _, role := range reached {
				for _, rel := range relations {
					for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
						var held bool
						err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)",
							strings.Trim(role, `"`), schema+"."+rel, privilege).Scan(&held)
						syncDAssert(t, err == nil && !held, "finish sql a role reachable from "+start+" holds "+privilege+" on "+rel)
						checked++
					}
				}
			}
			_, err = conns[start].ExecContext(ctx, "SET ROLE "+pgx.Identifier{owner}.Sanitize())
			syncDAssert(t, syncTestSQLState(err) == "42501", "finish sql "+start+" could change to the owner role")
		}
		syncDAssert(t, checked >= 2*len(relations)*4, "finish sql the membership walk checked fewer than two roles' privileges")
		return true
	})

	run("Teardown", func(t *testing.T) bool {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "finish sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "finish sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "finish sql teardown did not close the administrative connection")
		return true
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("finish sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("finish sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("finish sql procedure contract did not complete")
	}
}
