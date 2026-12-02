package store

import (
	"bytes"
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

// syncDReadSQLReuseRoleLeafPaths is the role-dependent leaf set of the reuse
// branch of sync_d_read (piece 4, READ4): real logins, real openings, the
// owner as the only writer of evidence. Every reuse read follows the
// binding's ordinary read (A76), and one without it is refused.
const syncDReadSQLReuseRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReadSQLReuse/Order/ReuseBeforeOrdinary
TestSyncPrincipalDProcedureContract/ReadSQLReuse/AuthorizedReuse/Hit
TestSyncPrincipalDProcedureContract/ReadSQLReuse/AuthorizedReuse/OtherIssuerStreamHit
TestSyncPrincipalDProcedureContract/ReadSQLReuse/AuthorizedReuse/MissThenContext
TestSyncPrincipalDProcedureContract/ReadSQLReuse/InspectOnly/HitAndMiss
TestSyncPrincipalDProcedureContract/ReadSQLReuse/SourceCannotReuse
TestSyncPrincipalDProcedureContract/ReadSQLReuse/ForeignAccount/Reuse
TestSyncPrincipalDProcedureContract/ReadSQLReuse/PeerSession/Reuse
TestSyncPrincipalDProcedureContract/ReadSQLReuse/DirectEvidenceInsert/ReuseRefusals
TestSyncPrincipalDProcedureContract/ReadSQLReuse/DirectCapsuleWrite/ReadMiss
TestSyncPrincipalDProcedureContract/ReadSQLReuse/Teardown`

// syncDReadSQLReuseRoleParent drives TestSyncPrincipalDProcedureContract/ReadSQLReuse.
// Follows the same disposable-cluster pattern as the ReadSQLPrefix parent of
// piece 2: NOT RUN with no fatal when the disposable selector is unset (A32).
func syncDReadSQLReuseRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReadSQLReuse/"
	expected := strings.Fields(syncDReadSQLReuseRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "read sql reuse role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_read_reuse"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("read sql reuse fixture catalog open failed")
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
				t.Error("read sql reuse cleanup refused shared role")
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
			t.Error("read sql reuse fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("read sql reuse canonical role lookup failed")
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
			t.Fatal("read sql reuse canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("read sql reuse fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("read sql reuse draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("read sql reuse draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("read sql reuse draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("read sql reuse draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("read sql reuse draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ",")); err != nil {
		t.Fatal("read sql reuse draft schema usage grant failed")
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
			t.Fatal("read sql reuse restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const (
		readSig    = "sync_d_read(text,bytea,bigint,integer,bytea)"
		openSig    = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
		contextSig = "sync_d_context(text,bytea,bigint,integer,text,text)"
	)
	for _, sig := range []string{readSig, openSig, contextSig} {
		if _, err := ownerConn.ExecContext(ctx,
			"GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+strings.Join([]string{inbound, source, peer}, ",")); err != nil {
			t.Fatal("read sql reuse execute grant to inbound/source/peer failed")
		}
	}

	const (
		account      = "draft-reuse-account"
		realm        = "draft-reuse-realm"
		agent        = "draft-reuse-agent"
		otherAccount = "other-reuse-account"
		otherRealm   = "other-reuse-realm"
		otherAgent   = "other-reuse-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("read sql reuse owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "read sql reuse inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, seedTx, "read sql reuse source principal fixture", otherAccount, otherRealm, otherAgent, source)
	owned := syncDBindingFixture{t: t, tx: seedTx, account: account, realm: realm, agent: agent, site: "read sql reuse owner"}
	owned.seedReuse("read sql reuse owner fixture", syncDReuseSeed{})
	// A79: a second refusal of the operation, issued by another issuer at
	// ordinal 1 of that issuer's stream, read under the real login below.
	otherAt := syncDOtherIssuerAt(1)
	otherDigest := strings.Repeat("d1", 32)
	owned.seedOtherIssuer("read sql reuse owner other issuer", otherAt)
	owned.seedRefusal("read sql reuse owner other refusal", "fixture-comparison", mustHex(otherDigest), []byte{0x71},
		bytes.Repeat([]byte{0xb1}, 64), otherAt)
	owned.seedReuseMember("read sql reuse owner other refusal member", otherAt.stream, 1,
		prefixMembersFor(make([]byte, 32), mustHex(syncDOp), mustHex(otherDigest), []byte{0x71}, bytes.Repeat([]byte{0xb1}, 64), true))
	syncDAssert(t, seedTx.Commit() == nil, "read sql reuse owner seed transaction did not commit")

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
	read := func(tx *sql.Tx, acct string, xid int64, pid int, conflict string) (bool, string, string, error) {
		var found bool
		var status, reason sql.NullString
		err := tx.QueryRowContext(ctx,
			"SELECT found, receipt_status, receipt_reason FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))",
			acct, syncDOp, xid, pid, conflict).Scan(&found, &status, &reason)
		return found, status.String, reason.String, err
	}
	ordinary := func(tx *sql.Tx, acct string, xid int64, pid int) (bool, error) {
		var found bool
		err := tx.QueryRowContext(ctx, "SELECT found FROM "+schema+".sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			acct, syncDOp, xid, pid).Scan(&found)
		return found, err
	}

	run("Order/ReuseBeforeOrdinary", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse order transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse order open failed")
		_, _, _, err = read(tx, account, xid, pid, syncDReuseConflict)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql reuse read before the ordinary read was not refused D0001")
	})

	run("AuthorizedReuse/Hit", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse authorized hit transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse authorized hit open failed")
		found, err := ordinary(tx, account, xid, pid)
		syncDAssert(t, err == nil && found, "read sql reuse authorized hit's ordinary read did not answer found")
		found, status, reason, err := read(tx, account, xid, pid, syncDReuseConflict)
		syncDAssert(t, err == nil && found && status == "conflict" && reason == "operation_id_reuse",
			"read sql reuse authorized login did not read the stored refusal")
	})

	run("AuthorizedReuse/OtherIssuerStreamHit", func(t *testing.T) {
		// A79: the real login reads a refusal at its own stream with its own
		// issuer; the history it returns is that row's locator, whole.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse other issuer hit transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse other issuer hit open failed")
		found, err := ordinary(tx, account, xid, pid)
		syncDAssert(t, err == nil && found, "read sql reuse other issuer hit's ordinary read did not answer found")
		want, err := json.Marshal(otherAt.history())
		syncDAssert(t, err == nil, "read sql reuse other issuer locator could not be encoded")
		var exact bool
		err = tx.QueryRowContext(ctx, "SELECT found AND history = $6::jsonb AND ordinal = 1 FROM "+schema+
			".sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))", account, syncDOp, xid, pid, otherDigest, string(want)).Scan(&exact)
		syncDAssert(t, err == nil && exact, "read sql reuse authorized login did not read the other issuer's refusal at its own locator")
	})

	run("AuthorizedReuse/MissThenContext", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse authorized miss transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse authorized miss open failed")
		found, err := ordinary(tx, account, xid, pid)
		syncDAssert(t, err == nil && found, "read sql reuse authorized miss's ordinary read did not answer found")
		found, _, _, err = read(tx, account, xid, pid, syncDReuseMissing)
		syncDAssert(t, err == nil && !found, "read sql reuse authorized login's miss did not answer found false")
		var original, issuer bool
		err = tx.QueryRowContext(ctx, "SELECT original_present, issuer_present FROM "+schema+
			".sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)", account, syncDOp, xid, pid, realm, agent).Scan(&original, &issuer)
		syncDAssert(t, err == nil && original && issuer, "read sql reuse context did not answer the reuse dispatch after a real miss")
	})

	run("InspectOnly/HitAndMiss", func(t *testing.T) {
		// The reuse read needs the inspect right only: with the login's new
		// and reuse rights disabled by the owner before the opening, a hit
		// and a miss both answer, each after the ordinary read; the miss is
		// rolled back to a savepoint before the hit (one digest per binding).
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability IN ('preferences.d.new','preferences.d.reuse')`
		_, err := ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "read sql reuse owner could not disable the new and reuse rights")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse inspect-only open failed")
		found, err := ordinary(tx, account, xid, pid)
		syncDAssert(t, err == nil && found, "read sql reuse inspect-only login's ordinary read did not answer found")
		_, err = tx.ExecContext(ctx, "SAVEPOINT reuse_inspect_only")
		syncDAssert(t, err == nil, "read sql reuse inspect-only savepoint failed")
		found, _, _, err = read(tx, account, xid, pid, syncDReuseMissing)
		syncDAssert(t, err == nil && !found, "read sql reuse inspect-only login's miss did not answer found false")
		_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT reuse_inspect_only")
		syncDAssert(t, err == nil, "read sql reuse inspect-only savepoint rollback failed")
		found, status, reason, err := read(tx, account, xid, pid, syncDReuseConflict)
		syncDAssert(t, err == nil && found && status == "conflict" && reason == "operation_id_reuse",
			"read sql reuse inspect-only login did not read the stored refusal")
	})

	run("SourceCannotReuse", func(t *testing.T) {
		tx, err := conns[source].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse source transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "source", otherAccount, otherRealm, otherAgent)
		syncDAssert(t, err == nil, "read sql reuse source open failed")
		_, _, _, err = read(tx, otherAccount, xid, pid, syncDReuseConflict)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql reuse source-bound reuse read was not refused D0001")
	})

	run("ForeignAccount/Reuse", func(t *testing.T) {
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse foreign-account transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		xid, pid, err := open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse foreign-account open failed")
		// The binding's own ordinary read first, so that A76's rule (1) cannot
		// be what refuses the read of the other account.
		found, err := ordinary(tx, account, xid, pid)
		syncDAssert(t, err == nil && found, "read sql reuse foreign-account ordinary read did not answer found")
		_, _, _, err = read(tx, otherAccount, xid, pid, syncDReuseConflict)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql reuse read of another account was not refused D0001")
	})

	run("PeerSession/Reuse", func(t *testing.T) {
		tx, err := conns[peer].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse peer-session transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		var xid int64
		var pid int
		err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
		syncDAssert(t, err == nil, "read sql reuse peer-session header lookup failed")
		_, _, _, err = read(tx, account, xid, pid, syncDReuseConflict)
		syncDAssert(t, syncTestSQLState(err) == "D0001", "read sql reuse peer session without a binding was not refused D0001")
	})

	run("DirectEvidenceInsert/ReuseRefusals", func(t *testing.T) {
		// Every column is supplied (A79), so only the privilege refuses.
		_, err := conns[inbound].ExecContext(ctx, "INSERT INTO "+schema+`.sync_reuse_refusals
			(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until,
			 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,signing_key_id,
			 acceptance_ordinal)
			VALUES ($1,decode($2,'hex'),'fixture-comparison',decode(repeat('ab',32),'hex'),decode('77','hex'),
			decode(repeat('bb',64),'hex'),now()+interval '40 days','fixture-issuer',0,decode($3,'hex'),'fixture-stream',
			'{"epoch":"0","scope":"account"}','fixture-key',7)`, account, syncDOp, syncDMarker)
		syncDAssert(t, syncTestSQLState(err) == "42501", "read sql reuse inbound direct sync_reuse_refusals INSERT was not refused 42501")
	})

	run("DirectCapsuleWrite/ReadMiss", func(t *testing.T) {
		// Only sync_d_read writes read_miss: the login cannot write its own
		// binding's capsule.
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "read sql reuse capsule-write transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		_, _, err = open(tx, "inbound", account, realm, agent)
		syncDAssert(t, err == nil, "read sql reuse capsule-write open failed")
		_, err = tx.ExecContext(ctx, "UPDATE "+schema+`.sync_writer_capabilities
			SET manifest_version=(manifest_version::jsonb || '{"read_miss":{}}'::jsonb)::text
			WHERE account_id=$1 AND capability LIKE '$d/open/%'`, account)
		syncDAssert(t, syncTestSQLState(err) == "42501", "read sql reuse inbound direct capsule write was not refused 42501")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "read sql reuse teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "read sql reuse teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "read sql reuse teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("read sql reuse expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("read sql reuse completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("read sql reuse procedure contract did not complete")
	}
}
