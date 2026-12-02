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

// syncDObserve2SQLRoleLeafPaths is the role-dependent leaf set of the answers
// `absent` and `unavailable` of sync_d_observe (piece OBS2, A93): real logins,
// real openings that froze no collision, the owner as the only writer of
// evidence, of rights and of the preference row (A86: run on the disposable
// server).
const syncDObserve2SQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ObserveSQL2/Authorized/InboundAbsent
TestSyncPrincipalDProcedureContract/ObserveSQL2/Authorized/InboundUnavailable
TestSyncPrincipalDProcedureContract/ObserveSQL2/SourceLogin/SourceNonCollision
TestSyncPrincipalDProcedureContract/ObserveSQL2/InspectWithoutNew/Absent
TestSyncPrincipalDProcedureContract/ObserveSQL2/Teardown`

// syncDObserve2SQLRoleParent drives TestSyncPrincipalDProcedureContract/ObserveSQL2,
// on the pattern of the ObserveSQL parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDObserve2SQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ObserveSQL2/"
	expected := strings.Fields(syncDObserve2SQLRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "observe2 sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_observe2"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("observe2 sql fixture catalog open failed")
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
				t.Error("observe2 sql cleanup refused shared role")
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
			t.Error("observe2 sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("observe2 sql canonical role lookup failed")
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
			t.Fatal("observe2 sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("observe2 sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("observe2 sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("observe2 sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("observe2 sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("observe2 sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("observe2 sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source}, ",")); err != nil {
		t.Fatal("observe2 sql draft schema usage grant failed")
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
			t.Fatal("observe2 sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const (
		observeSig = "sync_d_observe(text,bytea,bigint,integer,text,text,text)"
		openSig    = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
	)
	for _, sig := range []string{observeSig, openSig} {
		if _, err := ownerConn.ExecContext(ctx,
			"GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+strings.Join([]string{inbound, source}, ",")); err != nil {
			t.Fatal("observe2 sql execute grant to inbound/source failed")
		}
	}

	const (
		account      = "draft-observe-account"
		realm        = "draft-observe-realm"
		agent        = "draft-observe-agent"
		otherAccount = "other-observe-account"
		otherRealm   = "other-observe-realm"
		otherAgent   = "other-observe-agent"
		presentAgent = "draft-observe-agent-present"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("observe2 sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "observe2 sql inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "observe2 sql source principal fixture", otherAccount, otherRealm, otherAgent, source)
	// No collision competitor is seeded: every opening freezes collision
	// false. The owner seeds a second agent of the inbound login's realm with
	// its preference row (a present target), the original right off around
	// the write (the writer guard admits a write of an account without it).
	owned := syncDBindingFixture{t: t, tx: seedTx, account: account, realm: realm, agent: agent, site: "observe2 sql owner"}
	owned.observeToggleOriginal(false, "observe2 sql owner original right off failed")
	owned.exec("observe2 sql owner second agent insert failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", presentAgent, realm)
	owned.exec("observe2 sql owner preference insert failed", `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs)
		VALUES ($1,$2,$3,'{}')`, presentAgent, account, realm)
	owned.observeToggleOriginal(true, "observe2 sql owner original right on failed")
	syncDAssert(t, seedTx.Commit() == nil, "observe2 sql owner seed transaction did not commit")

	open := func(tx *sql.Tx, mode, acct, rlm, agt string) (int64, int, error) {
		input := newSyncDOpenInput(acct, rlm, agt, syncDOp, mode)
		incomingBytes, _ := marshalSyncDOpen(input.incoming)
		expectedBytes, _ := marshalSyncDOpen(input.expected)
		var issuer any
		if mode == "inbound" {
			issuerBytes, _ := marshalSyncDOpen(input.issuer)
			issuer = string(issuerBytes)
		}
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)",
			acct, syncDOp, mode, rlm, agt, incomingBytes, expectedBytes, issuer).Scan(&xid, &pid)
		return xid, pid, err
	}
	observe := func(tx *sql.Tx, acct string, xid int64, pid int, rlm, agt, purpose string) (string, error) {
		var observed string
		var priorID, priorEnvelope []byte
		err := tx.QueryRowContext(ctx, "SELECT observed, prior_id, prior_envelope FROM "+schema+
			".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,$7)", acct, syncDOp, xid, pid, rlm, agt, purpose).Scan(&observed, &priorID, &priorEnvelope)
		if err == nil && (priorID != nil || priorEnvelope != nil) {
			observed = "prior columns not NULL"
		}
		return observed, err
	}
	refused := func(err error, state, message string) bool {
		code, text := syncDObserveError(err)
		return code == state && text == message
	}

	run("Authorized/InboundAbsent", func(t *testing.T) {
		// The inbound login's ordinary observation of a target without a
		// preference row over the absent prior: absent, again from the
		// record, and the binding commits through the completion trigger.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe2 sql inbound absent transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe2 sql inbound absent open failed")
		observed, err := observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, err == nil && observed == "absent", "observe2 sql inbound login's ordinary observe of an absent target did not answer absent")
		observed, err = observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, err == nil && observed == "absent", "observe2 sql inbound login's repeated observe did not answer absent")
		syncDAssert(t, tx.Commit() == nil, "observe2 sql inbound login's binding that observed absent did not commit")
	})

	run("Authorized/InboundUnavailable", func(t *testing.T) {
		// A present target is unavailable whatever the basis (A93).
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe2 sql inbound unavailable transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, presentAgent)
		syncDAssert(t, err == nil, "observe2 sql inbound unavailable open failed")
		observed, err := observe(tx, account, xid, pid, realm, presentAgent, "ordinary")
		syncDAssert(t, err == nil && observed == "unavailable", "observe2 sql inbound login's ordinary observe of a present target did not answer unavailable")
		observed, err = observe(tx, account, xid, pid, realm, presentAgent, "ordinary")
		syncDAssert(t, err == nil && observed == "unavailable", "observe2 sql inbound login's repeated observe did not answer unavailable")
		syncDAssert(t, tx.Commit() == nil, "observe2 sql inbound login's binding that observed unavailable did not commit")
	})

	run("SourceLogin/SourceNonCollision", func(t *testing.T) {
		// A93: a source observation that is no collision stays refused.
		tx, err := conns[source].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe2 sql source non-collision transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "source", otherAccount, otherRealm, otherAgent)
		syncDAssert(t, err == nil, "observe2 sql source non-collision open failed")
		_, err = observe(tx, otherAccount, xid, pid, otherRealm, otherAgent, "source")
		syncDAssert(t, refused(err, "D0001", syncDObsNoPrior), "observe2 sql source login's observe without a collision was not refused D0001")
	})

	run("InspectWithoutNew/Absent", func(t *testing.T) {
		// The owner disables the login's new right before the opening; the
		// ordinary observe needs it before any answer (A87).
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability='preferences.d.new'`
		_, err := ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "observe2 sql owner could not disable the new right")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe2 sql inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe2 sql inspect-only open failed")
		_, err = observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, refused(err, "D0001", syncDObsDenied), "observe2 sql ordinary observe without the new right was not refused D0001")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "observe2 sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "observe2 sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "observe2 sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("observe2 sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("observe2 sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("observe2 sql procedure contract did not complete")
	}
}
