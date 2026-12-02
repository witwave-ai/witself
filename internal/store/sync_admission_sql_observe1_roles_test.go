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

// syncDObserveSQLRoleLeafPaths is the role-dependent leaf set of
// sync_d_observe (piece OBS1): real logins, real openings, the owner as the
// only writer of evidence and of rights (A86: run on the disposable server).
const syncDObserveSQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ObserveSQL/PublicExecute/EffectiveACL
TestSyncPrincipalDProcedureContract/ObserveSQL/Outsider/ExecuteDenied
TestSyncPrincipalDProcedureContract/ObserveSQL/Authorized/InboundCollision
TestSyncPrincipalDProcedureContract/ObserveSQL/Authorized/SourceCollision
TestSyncPrincipalDProcedureContract/ObserveSQL/InspectWithoutNew/Observe
TestSyncPrincipalDProcedureContract/ObserveSQL/SourceLogin/OrdinaryObserve
TestSyncPrincipalDProcedureContract/ObserveSQL/ForeignAccount/Observe
TestSyncPrincipalDProcedureContract/ObserveSQL/PeerSession/Observe
TestSyncPrincipalDProcedureContract/ObserveSQL/DirectCapsuleWrite/Observed
TestSyncPrincipalDProcedureContract/ObserveSQL/Teardown`

// syncDObserveSQLRoleParent drives TestSyncPrincipalDProcedureContract/ObserveSQL,
// on the pattern of the ReadSQLReuse parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDObserveSQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ObserveSQL/"
	expected := strings.Fields(syncDObserveSQLRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "observe sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_observe"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("observe sql fixture catalog open failed")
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
				t.Error("observe sql cleanup refused shared role")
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
			t.Error("observe sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("observe sql canonical role lookup failed")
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
			t.Fatal("observe sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("observe sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("observe sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("observe sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("observe sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("observe sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("observe sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("observe sql draft schema usage grant failed")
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
			t.Fatal("observe sql restricted connection open failed")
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
			"GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
			t.Fatal("observe sql execute grant to inbound/source/peer failed")
		}
	}

	const (
		account      = "draft-observe-account"
		realm        = "draft-observe-realm"
		agent        = "draft-observe-agent"
		otherAccount = "other-observe-account"
		otherRealm   = "other-observe-realm"
		otherAgent   = "other-observe-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("observe sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "observe sql inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "observe sql source principal fixture", otherAccount, otherRealm, otherAgent, source)
	// The owner seeds the collision competitors: inbound sequence 9 on the
	// inbound login's account, source candidate 1 on the source login's.
	owned := syncDBindingFixture{t: t, tx: seedTx, account: account, realm: realm, agent: agent, site: "observe sql owner"}
	owned.seedOpenRetained(newSyncDOpenRetained(owned.openInput("inbound"), syncDPeerOp), "observe sql inbound competitor")
	other := syncDBindingFixture{t: t, tx: seedTx, account: otherAccount, realm: otherRealm, agent: otherAgent, site: "observe sql owner other"}
	competitor := newSyncDOpenRetained(other.openInput("source"), syncDPeerOp)
	competitor.origin["original_sequence"] = "1"
	other.seedOpenRetained(competitor, "observe sql source competitor")
	syncDAssert(t, seedTx.Commit() == nil, "observe sql owner seed transaction did not commit")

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

	run("PublicExecute/EffectiveACL", func(t *testing.T) {
		var public bool
		err := ownerConn.QueryRowContext(ctx, "SELECT has_function_privilege('public', $1, 'EXECUTE')", schema+"."+observeSig).Scan(&public)
		syncDAssert(t, err == nil && !public, "observe sql PUBLIC holds EXECUTE on sync_d_observe")
	})

	run("Outsider/ExecuteDenied", func(t *testing.T) {
		tx, err := conns[outsider].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql outsider transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		_, err = observe(tx, account, 1, 1, realm, agent, "ordinary")
		syncDAssert(t, syncTestSQLState(err) == "42501", "observe sql outsider without EXECUTE was not refused 42501")
	})

	run("Authorized/InboundCollision", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql inbound collision transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe sql inbound collision open failed")
		observed, err := observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, err == nil && observed == "collision", "observe sql inbound login's ordinary observe did not answer collision")
		observed, err = observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, err == nil && observed == "collision", "observe sql inbound login's repeated observe did not answer collision")
		syncDAssert(t, tx.Commit() == nil, "observe sql inbound login's binding that observed did not commit")
	})

	run("Authorized/SourceCollision", func(t *testing.T) {
		tx, err := conns[source].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql source collision transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "source", otherAccount, otherRealm, otherAgent)
		syncDAssert(t, err == nil, "observe sql source collision open failed")
		observed, err := observe(tx, otherAccount, xid, pid, otherRealm, otherAgent, "source")
		syncDAssert(t, err == nil && observed == "collision", "observe sql source login's source observe did not answer collision")
	})

	run("InspectWithoutNew/Observe", func(t *testing.T) {
		// The owner disables the login's new right before the opening; the
		// ordinary observe needs it (A87: inspect and new for a new operation).
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability='preferences.d.new'`
		_, err := ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "observe sql owner could not disable the new right")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe sql inspect-only open failed")
		_, err = observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, refused(err, "D0001", syncDObsDenied), "observe sql ordinary observe without the new right was not refused D0001")
	})

	run("SourceLogin/OrdinaryObserve", func(t *testing.T) {
		tx, err := conns[source].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql source-login transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "source", otherAccount, otherRealm, otherAgent)
		syncDAssert(t, err == nil, "observe sql source-login open failed")
		_, err = observe(tx, otherAccount, xid, pid, otherRealm, otherAgent, "ordinary")
		syncDAssert(t, refused(err, "D0001", syncDObsMismatchSrc), "observe sql source login's ordinary observe was not refused D0001")
	})

	run("ForeignAccount/Observe", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql foreign-account transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe sql foreign-account open failed")
		_, err = observe(tx, otherAccount, xid, pid, otherRealm, otherAgent, "ordinary")
		syncDAssert(t, refused(err, "D0001", syncDObsUnbound), "observe sql observe of another account was not refused D0001")
	})

	run("PeerSession/Observe", func(t *testing.T) {
		tx, err := conns[peer].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "observe sql peer-session header lookup failed")
		_, err = observe(tx, account, xid, pid, realm, agent, "ordinary")
		syncDAssert(t, refused(err, "D0001", syncDObsUnbound), "observe sql peer session without a binding was not refused D0001")
	})

	run("DirectCapsuleWrite/Observed", func(t *testing.T) {
		// Only sync_d_observe writes the record: the login cannot write its
		// own binding's capsule.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "observe sql capsule-write transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		_, _, err = open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "observe sql capsule-write open failed")
		_, err = tx.ExecContext(ctx, "UPDATE "+schema+`.sync_writer_capabilities
			SET manifest_version=(manifest_version::jsonb || '{"phase":"observed","observed":{}}'::jsonb)::text
			WHERE account_id=$1 AND capability LIKE '$d/open/%'`, account)
		syncDAssert(t, syncTestSQLState(err) == "42501", "observe sql inbound direct capsule write was not refused 42501")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "observe sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "observe sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "observe sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("observe sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("observe sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("observe sql procedure contract did not complete")
	}
}
