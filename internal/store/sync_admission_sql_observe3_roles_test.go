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

// syncDObserve3SQLRoleLeafPaths is the role-dependent leaf set of the purpose
// `target_only` of sync_d_observe (piece OBS3, A96): a real inbound login with
// the rights the role fixture itself grants (syncDSeed: inspect, new, reuse,
// source and the original right), real openings, the reads of the terminal arm
// made by the login through sync_d_read, and the owner as the only writer of
// evidence and of rights (A86: run on the disposable server).
const syncDObserve3SQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ObserveSQL3/Authorized/AbsentTargetOnly
TestSyncPrincipalDProcedureContract/ObserveSQL3/Authorized/TerminalTargetOnly
TestSyncPrincipalDProcedureContract/ObserveSQL3/OnlyNew/AbsentTargetOnly
TestSyncPrincipalDProcedureContract/ObserveSQL3/OnlyReuse/TerminalTargetOnly
TestSyncPrincipalDProcedureContract/ObserveSQL3/WithoutNew/AbsentRefusedBeforeLock
TestSyncPrincipalDProcedureContract/ObserveSQL3/WithoutReuse/TerminalRefusedBeforeLock
TestSyncPrincipalDProcedureContract/ObserveSQL3/Teardown`

// syncDObserve3SQLRoleParent drives TestSyncPrincipalDProcedureContract/ObserveSQL3,
// on the pattern of the ObserveSQL2 parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDObserve3SQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ObserveSQL3/"
	expected := strings.Fields(syncDObserve3SQLRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "observe3 sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_observe3"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("observe3 sql fixture catalog open failed")
	}
	var created []string
	canonical := syncPrincipalRoleNames()
	inbound := draft.Database() + "_d"
	shared := make(map[string]bool)
	clean := func() bool {
		ok := draft.Close() == nil
		pending := created[:0]
		for _, role := range created {
			if shared[role] {
				t.Error("observe3 sql cleanup refused shared role")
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
			t.Error("observe3 sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("observe3 sql canonical role lookup failed")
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
			t.Fatal("observe3 sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := map[string]string{inbound: rand.Text()}
	if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{inbound}.Sanitize()+
		" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[inbound]+"'"); err != nil {
		t.Fatal("observe3 sql fixture login role creation failed")
	}
	created = append(created, inbound)

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("observe3 sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("observe3 sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("observe3 sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("observe3 sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("observe3 sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+inbound); err != nil {
		t.Fatal("observe3 sql draft schema usage grant failed")
	}
	registerSyncDDisposableFixture(t, admin, draft)
	loadSyncDAdmissionDraft(t, admin, schema, true)

	dbs, conns := make(map[string]*sql.DB), make(map[string]*sql.Conn)
	for _, role := range []string{owner, inbound} {
		login, assumedRole := role, ""
		key, freshLogin := logins[role]
		if !freshLogin {
			login, assumedRole = "", role
		}
		db := syncDPrincipalDB(t, syncDPrincipalDSN(t, draft.AdminDSN(), schema, login, key), assumedRole)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal("observe3 sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]
	for _, sig := range []string{"sync_d_observe(text,bytea,bigint,integer,text,text,text)",
		"sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)", "sync_d_read(text,bytea,bigint,integer,bytea)"} {
		if _, err := ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+inbound); err != nil {
			t.Fatal("observe3 sql execute grant to the inbound login failed")
		}
	}

	// Two accounts of the inbound login: one whose operation is new (the
	// absent arm) and one whose operation is the reuse fixture's terminal one
	// (the terminal arm). No collision competitor is seeded.
	const (
		absentAccount   = "draft-observe3-absent"
		terminalAccount = "draft-observe3-terminal"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("observe3 sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "observe3 sql absent principal fixture", absentAccount, absentAccount+".realm", absentAccount+".agent", inbound)
	syncDSeed(t, seedTx, "observe3 sql terminal principal fixture", terminalAccount, terminalAccount+".realm", terminalAccount+".agent", inbound)
	owned := syncDBindingFixture{t: t, tx: seedTx, account: terminalAccount, realm: terminalAccount + ".realm",
		agent: terminalAccount + ".agent", site: "observe3 sql owner"}
	owned.seedReuse("observe3 sql owner reuse fixture", syncDReuseSeed{})
	syncDAssert(t, seedTx.Commit() == nil, "observe3 sql owner seed transaction did not commit")

	// observe opens the login's binding of the account and, for the terminal
	// arm, makes the ordinary read and the reuse read that records a miss,
	// then calls sync_d_observe with the purpose target_only.
	observe := func(t *testing.T, tx *sql.Tx, account, site string) (string, error) {
		input := newSyncDOpenInput(account, account+".realm", account+".agent", syncDOp, "inbound")
		incomingBytes, _ := marshalSyncDOpen(input.incoming)
		expectedBytes, _ := marshalSyncDOpen(input.expected)
		issuerBytes, _ := marshalSyncDOpen(input.issuer)
		var xid int64
		var pid int
		var disposition string
		err := tx.QueryRowContext(ctx, "SELECT physical_tx, backend_pid, disposition FROM "+schema+
			".sync_d_open($1,decode($2,'hex'),'inbound',$3,$4,$5::jsonb,$6::jsonb,$7::jsonb)",
			account, syncDOp, account+".realm", account+".agent", incomingBytes, expectedBytes, string(issuerBytes)).Scan(&xid, &pid, &disposition)
		syncDAssert(t, err == nil, site+": the login's opening failed")
		if account == terminalAccount {
			syncDAssert(t, disposition == "terminal", site+": the login's opening did not record the disposition terminal")
			var found bool
			err = tx.QueryRowContext(ctx, "SELECT found FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
				account, syncDOp, xid, pid).Scan(&found)
			syncDAssert(t, err == nil && found, site+": the login's ordinary read did not answer found")
			err = tx.QueryRowContext(ctx, "SELECT found FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))",
				account, syncDOp, xid, pid, syncDReuseMissing).Scan(&found)
			syncDAssert(t, err == nil && !found, site+": the login's reuse read without a stored refusal did not answer found false")
		} else {
			syncDAssert(t, disposition == "absent", site+": the login's opening did not record the disposition absent")
		}
		var observed string
		var priorID, priorEnvelope []byte
		err = tx.QueryRowContext(ctx, "SELECT observed, prior_id, prior_envelope FROM "+schema+
			".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'target_only')", account, syncDOp, xid, pid,
			account+".realm", account+".agent").Scan(&observed, &priorID, &priorEnvelope)
		if err == nil && (priorID != nil || priorEnvelope != nil) {
			observed = "prior columns not NULL"
		}
		if err == nil && account == terminalAccount {
			// The same call again is answered from the record.
			var again string
			err = tx.QueryRowContext(ctx, "SELECT observed FROM "+schema+
				".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'target_only')", account, syncDOp, xid, pid,
				account+".realm", account+".agent").Scan(&again)
			if err == nil && again != observed {
				observed = "repeat answered " + again
			}
		}
		return observed, err
	}
	const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2 AND capability=$4`
	// without turns the login's right off on its one grant row, and fails the
	// leaf when the statement changed no row or more than one, so a leaf that
	// names a missing right does not pass for want of a grant.
	without := func(t *testing.T, account, right string) func() {
		res, err := ownerConn.ExecContext(ctx, toggle, account, inbound, false, right)
		syncDAssert(t, err == nil, "observe3 sql owner could not disable "+right)
		changed, err := res.RowsAffected()
		syncDAssert(t, err == nil && changed == 1, "observe3 sql owner's disabling of "+right+" did not change exactly one grant row")
		return func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true, right) }
	}
	answered := func(t *testing.T, account, site string) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, site+": transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		observed, err := observe(t, tx, account, site)
		syncDAssert(t, err == nil && observed == "target_only", site+": the login's target_only observation was not answered target_only")
		syncDAssert(t, tx.Commit() == nil, site+": the login's binding that observed target_only did not commit")
	}
	refusedBeforeLock := func(t *testing.T, account, site string) {
		// The administrative session holds the opened agent's row, the first
		// row the routine would lock; the login's call under a bounded
		// lock_timeout is refused at once for the missing right.
		holder, err := admin.BeginTx(ctx, nil)
		syncDAssert(t, err == nil, site+": holder transaction did not begin")
		defer func() { _ = holder.Rollback() }()
		var locked int
		err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+schema+".agents WHERE id=$1 FOR UPDATE) AS h",
			account+".agent").Scan(&locked)
		syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the agent's row")
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, site+": transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout = '1500ms'")
		syncDAssert(t, err == nil, site+": lock timeout failed")
		_, err = observe(t, tx, account, site)
		code, text := syncDObserveError(err)
		syncDAssert(t, code == "D0001" && text == syncDObsDenied, site+": target_only without its arm's right was not refused D0001 before the first lock")
	}

	run("Authorized/AbsentTargetOnly", func(t *testing.T) {
		answered(t, absentAccount, "observe3 sql authorized absent")
	})
	run("Authorized/TerminalTargetOnly", func(t *testing.T) {
		answered(t, terminalAccount, "observe3 sql authorized terminal")
	})
	run("OnlyNew/AbsentTargetOnly", func(t *testing.T) {
		defer without(t, absentAccount, "preferences.d.reuse")()
		answered(t, absentAccount, "observe3 sql absent with only new")
	})
	run("OnlyReuse/TerminalTargetOnly", func(t *testing.T) {
		defer without(t, terminalAccount, "preferences.d.new")()
		answered(t, terminalAccount, "observe3 sql terminal with only reuse")
	})
	run("WithoutNew/AbsentRefusedBeforeLock", func(t *testing.T) {
		defer without(t, absentAccount, "preferences.d.new")()
		refusedBeforeLock(t, absentAccount, "observe3 sql absent without new")
	})
	run("WithoutReuse/TerminalRefusedBeforeLock", func(t *testing.T) {
		defer without(t, terminalAccount, "preferences.d.reuse")()
		refusedBeforeLock(t, terminalAccount, "observe3 sql terminal without reuse")
	})
	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "observe3 sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "observe3 sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "observe3 sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("observe3 sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("observe3 sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("observe3 sql procedure contract did not complete")
	}
}
