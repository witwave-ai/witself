package store

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"
)

// syncDReadReuseLockPaths are the two-session leaves of the reuse branch
// (A54, A65, A72): every row a reuse hit locks is refused to a second
// session's FOR UPDATE NOWAIT and FOR NO KEY UPDATE NOWAIT while the reader's
// transaction is open and granted after it ends; after a miss the operation
// and the receipt are held and the stored refusal of another digest is free;
// and the miss record's own guards are decided by a second session that
// changes the binding row while the record waits for it. Every reuse read
// follows the binding's ordinary read (A76), which locks the operation, the
// receipt and the receipt issuer's verifier row for share until the
// transaction ends: a reuse read cannot release them. The order leaves are
// the exception: OrderRefusedBeforeLocks makes no read before its refused
// one, and the four Rule… leaves (A80, the look's N-order) carry records the
// test writes as owner, so that a second session can hold the operation row.
const syncDReadReuseLockPaths = `
TestSyncDAdmissionSQL/Read/ReuseLocks/Operation
TestSyncDAdmissionSQL/Read/ReuseLocks/Receipts
TestSyncDAdmissionSQL/Read/ReuseLocks/Refusal
TestSyncDAdmissionSQL/Read/ReuseLocks/VerifierHistory
TestSyncDAdmissionSQL/Read/ReuseLocks/MissLocks
TestSyncDAdmissionSQL/Read/ReuseLocks/OrderRefusedBeforeLocks
TestSyncDAdmissionSQL/Read/ReuseLocks/Rule2MissRefusedBeforeLocks
TestSyncDAdmissionSQL/Read/ReuseLocks/Rule2HitRefusedBeforeLocks
TestSyncDAdmissionSQL/Read/ReuseLocks/Rule3AfterMissRefusedBeforeLocks
TestSyncDAdmissionSQL/Read/ReuseLocks/Rule3AfterHitRefusedBeforeLocks
TestSyncDAdmissionSQL/Read/ReuseMissRace/Delete
TestSyncDAdmissionSQL/Read/ReuseMissRace/Revoke
TestSyncDAdmissionSQL/Read/ReuseMissRace/Enable
TestSyncDAdmissionSQL/Read/ReuseMissRace/Principal
TestSyncDAdmissionSQL/Read/ReuseMissRace/Capability
TestSyncDAdmissionSQL/Read/ReuseMissRace/Account
TestSyncDAdmissionSQL/Read/ReuseMissRace/CapsuleNotJSON`

// syncDReuseLockRows names the row a second session asks for, per leaf.
var syncDReuseLockRows = map[string]struct{ relation, where string }{
	"Operation": {"sync_operations", `account_id=$1 AND operation_id=decode('` + syncDOp + `','hex')`},
	"Receipts":  {"sync_receipts", `account_id=$1 AND operation_id=decode('` + syncDOp + `','hex')`},
	"Refusal": {"sync_reuse_refusals", `account_id=$1 AND operation_id=decode('` + syncDOp + `','hex')
		AND comparison_key_id='fixture-comparison' AND conflicting_commitment=decode('` + syncDReuseConflict + `','hex')`},
	"VerifierHistory": {"sync_verifier_history", `account_id=$1 AND issuer_id='fixture-issuer' AND authority_stream='` +
		syncDReadFixtureStream + `' AND signing_key_id='fixture-key'`},
}

// syncDReadReuseLockLeaves registers the leaves of syncDReadReuseLockPaths.
func syncDReadReuseLockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("ReuseLocks", func(t *testing.T) {
		for _, name := range []string{"Operation", "Receipts", "Refusal", "VerifierHistory", "MissLocks"} {
			leaf(t, name, func(t *testing.T) { syncDReadReuseLockLeaf(t, db, name) })
		}
		leaf(t, "OrderRefusedBeforeLocks", func(t *testing.T) { syncDReadReuseOrderLockLeaf(t, db) })
		for _, name := range []string{"Rule2MissRefusedBeforeLocks", "Rule2HitRefusedBeforeLocks",
			"Rule3AfterMissRefusedBeforeLocks", "Rule3AfterHitRefusedBeforeLocks"} {
			leaf(t, name, func(t *testing.T) { syncDReadReuseOrderRuleLockLeaf(t, db, name) })
		}
		leaf(t, "RefusalVerifierHistory", func(t *testing.T) { syncDReadReuseRefusalLockLeaf(t, db) })
	})
	t.Run("ReuseMissRace", func(t *testing.T) {
		for _, name := range []string{"Delete", "Revoke", "Enable", "Principal", "Capability", "Account", "CapsuleNotJSON"} {
			leaf(t, name, func(t *testing.T) { syncDReadReuseRaceLeaf(t, db, name) })
		}
	})
}

// syncDReuseCommitted seeds the reuse fixture on its own account in a
// committed transaction, so a second session sees its rows.
func syncDReuseCommitted(ctx context.Context, t *testing.T, db *sql.DB, account, site string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": seed transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	syncDSeed(t, tx, site+" seed", account, account+".realm", account+".agent", "")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.seedReuse(site, syncDReuseSeed{})
	syncDAssert(t, tx.Commit() == nil, site+": seed commit failed")
}

// syncDReuseRecordedOrdinary makes the real ordinary read of the committed
// reuse fixture in a transaction of its own, which it rolls back, and returns
// the read_last that read recorded, after comparing it whole with the literal.
func syncDReuseRecordedOrdinary(ctx context.Context, t *testing.T, db *sql.DB, account, site string) string {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": ordinary-read transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.bind("inbound")
	f.ordinaryFirst(site + " recorded")
	present, exact := f.capsuleKey("read_last", syncDReuseOrdinaryReadLast, site+" recorded")
	syncDAssert(t, present && exact, site+": the ordinary read did not record exactly the ordinary locator")
	var recorded string
	err = tx.QueryRowContext(ctx, `SELECT (manifest_version::jsonb -> 'read_last')::text FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, account).Scan(&recorded)
	syncDAssert(t, err == nil && recorded != "", site+": the recorded read_last could not be read back")
	return recorded
}

// syncDReuseAsk runs one NOWAIT request of a second session in its own
// transaction and returns its SQLSTATE ("" when granted). A grant counts only
// when exactly one row was locked, so a request that matched nothing is not
// mistaken for a free row.
func syncDReuseAsk(ctx context.Context, conn *sql.Conn, relation, where, mode, account string) (string, bool) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", false
	}
	defer func() { _ = tx.Rollback() }()
	var locked int
	err = tx.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+relation+" WHERE "+where+" "+mode+") AS asked",
		account).Scan(&locked)
	if err == nil {
		return "", locked == 1
	}
	return syncTestSQLState(err), true
}

// syncDReadReuseLockLeaf reads on a reader connection and asks for the named
// row from a second session while the reader is open and after it ended.
func syncDReadReuseLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	site := "reuse lock " + name
	account := "fixture.Read.ReuseLocks." + name
	syncDReuseCommitted(ctx, t, db, account, site)
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	rf.ordinaryFirst(site)
	conflict, wantFound := syncDReuseConflict, true
	if name == "MissLocks" {
		conflict, wantFound = syncDReuseMissing, false
	}
	r, err := rf.syncDReadScan(conflict)
	syncDAssert(t, err == nil && r.found == wantFound, site+": the reuse read did not answer as the fixture requires")
	other, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": second-session connection unavailable")
	defer func() { _ = other.Close() }()
	type ask struct{ row, mode, open, after string }
	asks := []ask{
		{name, "FOR UPDATE NOWAIT", "55P03", ""},
		{name, "FOR NO KEY UPDATE NOWAIT", "55P03", ""},
	}
	if name == "MissLocks" {
		// After the miss the operation and the receipt are held; the stored
		// refusal of another digest is free. The verifier row is held too,
		// by the ordinary read before the miss (A76): within one binding a
		// miss's own verifier lock cannot be told apart from that one.
		asks = []ask{
			{"Operation", "FOR NO KEY UPDATE NOWAIT", "55P03", ""},
			{"Receipts", "FOR NO KEY UPDATE NOWAIT", "55P03", ""},
			{"VerifierHistory", "FOR UPDATE NOWAIT", "55P03", ""},
			{"Refusal", "FOR UPDATE NOWAIT", "", ""},
		}
	}
	for _, a := range asks {
		row := syncDReuseLockRows[a.row]
		got, ok := syncDReuseAsk(ctx, other, row.relation, row.where, a.mode, account)
		syncDAssert(t, ok && got == a.open, site+": "+a.row+" "+a.mode+" answered otherwise while the reader was open")
	}
	syncDAssert(t, readerTx.Rollback() == nil, site+": reader rollback failed")
	for _, a := range asks {
		row := syncDReuseLockRows[a.row]
		got, ok := syncDReuseAsk(ctx, other, row.relation, row.where, a.mode, account)
		syncDAssert(t, ok && got == a.after, site+": "+a.row+" "+a.mode+" was not granted after the reader ended")
	}
}

// syncDReadReuseOrderLockLeaf pins A76's "before any row is read or locked"
// for rule (1): a second session holds the operation row FOR UPDATE, and a
// reuse read in a binding that made no ordinary read is refused D0001 at
// once. A read that asked for the operation row first would wait for it and
// end at the reader's lock timeout with 55P03 instead; the timeout bounds the
// wait, and the SQLSTATE, not a sleep, is the proof.
func syncDReadReuseOrderLockLeaf(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	site := "reuse order lock"
	account := "fixture.Read.ReuseLocks.OrderRefusedBeforeLocks"
	syncDReuseCommitted(ctx, t, db, account, site)
	holder, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": holding connection unavailable")
	defer func() { _ = holder.Close() }()
	holdTx, err := holder.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holding transaction did not begin")
	defer func() { _ = holdTx.Rollback() }()
	row := syncDReuseLockRows["Operation"]
	var held int
	err = holdTx.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+row.relation+" WHERE "+row.where+" FOR UPDATE) AS held",
		account).Scan(&held)
	syncDAssert(t, err == nil && held == 1, site+": the second session could not hold the operation row")
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	rf.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '2s'")
	for _, conflict := range []string{syncDReuseConflict, syncDReuseMissing} {
		rf.statement(func() *sql.Row { return rf.syncDReadProbe(conflict) }, "D0001",
			site+": a reuse read before any ordinary read was not refused D0001 before the operation lock")
	}
}

// syncDReadReuseRaceLeaf decides the guards of the miss record by a second
// session. The binding row is committed by an owner session for the reader's
// own transaction and backend, so a third session can change it: it changes
// the row and holds it while the reader's miss record waits for the row, then
// commits. The record re-reads the changed row, no longer finds the binding,
// and the read is refused D0001; a record without the guard that the change
// defeats would write the miss and answer found false. The miss must follow
// an ordinary read (A76), but the reader cannot make it in its own
// transaction: that read's record would hold the binding row and the third
// session could not change it. So the committed binding row carries the
// read_last a real ordinary read of this fixture recorded, taken from that
// read in a transaction of its own and compared whole with the literal.
func syncDReadReuseRaceLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "reuse miss race " + name
	account := "fixture.Read.ReuseMissRace." + name
	syncDReuseCommitted(ctx, t, db, account, site)
	recorded := syncDReuseRecordedOrdinary(ctx, t, db, account, site)
	_, err := db.ExecContext(ctx, "INSERT INTO accounts (id) VALUES ($1)", account+".moved")
	syncDAssert(t, err == nil, site+": second account seed failed")
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.physical()
	rf.exec(site+": binding sentinel lock failed", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
	ownerTx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": owner transaction did not begin")
	defer func() { _ = ownerTx.Rollback() }()
	of := rf
	of.tx, of.site = ownerTx, "owner"
	of.exec(site+": completion trigger disable failed", "ALTER TABLE sync_writer_capabilities DISABLE TRIGGER sync_d_binding_end")
	of.insertControl("inbound", syncDOp, nil, "", `{"read_last":`+recorded+`}`)
	of.exec(site+": completion trigger enable failed", "ALTER TABLE sync_writer_capabilities ENABLE TRIGGER sync_d_binding_end")
	syncDAssert(t, ownerTx.Commit() == nil, site+": owner commit of the binding row failed")
	changer, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": changing connection unavailable")
	defer func() { _ = changer.Close() }()
	changeTx, err := changer.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": changing transaction did not begin")
	defer func() { _ = changeTx.Rollback() }()
	change := map[string]string{
		"Delete":     "DELETE FROM sync_writer_capabilities",
		"Revoke":     "UPDATE sync_writer_capabilities SET revoked_generation=1",
		"Enable":     "UPDATE sync_writer_capabilities SET enabled=true",
		"Principal":  "UPDATE sync_writer_capabilities SET principal='fixture-other-login'",
		"Capability": "UPDATE sync_writer_capabilities SET capability=capability || '/moved'",
		"Account":    "UPDATE sync_writer_capabilities SET account_id=account_id || '.moved'",
		// What sync_d_read's data_exception clause still catches after A80:
		// the record's cast of a capsule another session changed, as owner,
		// to text that is not JSON while the record waited for the row.
		"CapsuleNotJSON": "UPDATE sync_writer_capabilities SET manifest_version='not json'",
	}[name]
	var changerPID int
	err = changeTx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&changerPID)
	syncDAssert(t, err == nil, site+": changing backend unavailable")
	_, err = changeTx.ExecContext(ctx, change+" WHERE account_id=$1 AND capability=$2", account,
		"$d/open/"+strconv.FormatInt(rf.xid, 10)+"/"+strconv.Itoa(rf.pid))
	syncDAssert(t, err == nil, site+": the change of the binding row failed")
	done := make(chan error, 1)
	go func() {
		_, err := rf.syncDReadScan(syncDReuseMissing)
		done <- err
	}()
	// Bounded wait until the reader is blocked by the changing session.
	blocked := false
	for !blocked {
		select {
		case <-done:
			t.Fatal(site + ": the reader finished before the change committed")
		case <-ctx.Done():
			t.Fatal(site + ": the reader never waited for the changed binding row")
		case <-time.After(20 * time.Millisecond):
		}
		err = db.QueryRowContext(ctx, "SELECT $1::integer = ANY(pg_blocking_pids($2))", changerPID, rf.pid).Scan(&blocked)
		syncDAssert(t, err == nil, site+": blocking lookup failed")
	}
	syncDAssert(t, changeTx.Commit() == nil, site+": the change of the binding row did not commit")
	select {
	case err = <-done:
	case <-ctx.Done():
		t.Fatal(site + ": the reader did not finish after the change committed")
	}
	if name == "CapsuleNotJSON" {
		syncDAssert(t, syncTestSQLState(err) == "D0002",
			site+": the miss record's cast of a capsule changed to text that is not JSON was not answered D0002 by the exception clause")
		return
	}
	syncDAssert(t, syncTestSQLState(err) == "D0001", site+": the miss record wrote to a changed binding instead of refusing D0001")
}
