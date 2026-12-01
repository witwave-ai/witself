package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// syncDReadOrdinaryLockPaths lists the two-session lock leaves introduced by
// piece 3 (READ3). Each leaf names one FOR SHARE clause of sync_d_read and
// proves the lock is held for the reader's transaction's lifetime (a second
// session's FOR UPDATE NOWAIT on the same row is refused with 55P03 while the
// reader is open; after the reader's transaction ends, the same statement
// succeeds). This is how A54 is met for locks whose rows have no ordinary
// writer (A65).
const syncDReadOrdinaryLockPaths = `
TestSyncDAdmissionSQL/Read/OrdinaryLocks/Operation
TestSyncDAdmissionSQL/Read/OrdinaryLocks/Receipts
TestSyncDAdmissionSQL/Read/OrdinaryLocks/VerifierHistory
TestSyncDAdmissionSQL/Read/OrdinaryLocks/L3hBeforeOutbox`

// syncDReadOrdinaryLockLeaves registers the two-session lock-clause tests.
// The group is a sibling of Ordinary under the Read parent; the parent's leaf
// counter sees one entry per name.
func syncDReadOrdinaryLockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("OrdinaryLocks", func(t *testing.T) {
		for _, lock := range []struct {
			name, relation, where string
		}{
			{"Operation", "sync_operations",
				`account_id=$1 AND operation_id=decode('` + syncDOp + `','hex')`},
			{"Receipts", "sync_receipts",
				`account_id=$1 AND operation_id=decode('` + syncDOp + `','hex')`},
			{"VerifierHistory", "sync_verifier_history",
				`account_id=$1 AND issuer_id='fixture-issuer' AND authority_stream='` +
					syncDReadFixtureStream + `' AND signing_key_id='fixture-key'`},
		} {
			leaf(t, lock.name, func(t *testing.T) { syncDReadOrdinaryLockLeaf(t, db, lock.name, lock.relation, lock.where) })
		}
		// L3hBeforeOutbox: the order the sheet requires (historical
		// verifier pin before the outbox read) is observed by this
		// leaf's chosen method. See syncDReadOrdinaryLockOrderLeaf for
		// its argument.
		leaf(t, "L3hBeforeOutbox", func(t *testing.T) { syncDReadOrdinaryLockOrderLeaf(t, db) })
	})
}

// syncDReadOrdinaryLockLeaf proves that the named FOR SHARE clause taken by
// sync_d_read's ordinary branch holds the row for the reader transaction's
// lifetime. The second session's FOR UPDATE NOWAIT refuses with 55P03 while
// the reader's transaction is still open and succeeds after it ends. Every
// wait is bounded by a context timeout; the leaf never calls time.Sleep as a
// proof.
func syncDReadOrdinaryLockLeaf(t *testing.T, db *sql.DB, name, relation, where string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	account := "fixture.Read.OrdinaryLocks." + name
	// Seed the fixture (own transaction, committed) so the second session can
	// see the rows and attempt its FOR UPDATE NOWAIT on them. The committed
	// state is cleaned up at the end of the leaf; the table counts recorded
	// here are only the ones seedTerminalOrdinary creates.
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	txSeed, err := reader.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": seed transaction did not begin")
	syncDSeed(t, txSeed, "read ordinary lock "+name+" seed", account, account+".realm", account+".agent", "")
	f := syncDBindingFixture{t: t, tx: txSeed, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.seedTerminalOrdinary("read ordinary lock "+name, 1, syncDReadOrdinal1Previous)
	syncDAssert(t, txSeed.Commit() == nil, "read ordinary lock "+name+": seed commit failed")
	// Each lock leaf uses a unique account prefix (see `account` above) so
	// any debris it commits cannot collide with another leaf or test. The
	// fixture's schema is torn down by newSyncDAdmissionFixture's own
	// cleanup at the end of the Read parent; no per-leaf DELETE pass is
	// needed. sync_evidence_immutable would refuse those deletes anyway.
	readerTx, err := reader.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": reader transaction did not begin")
	// Bind inside the reader transaction so sync_d_require accepts and the
	// ordinary branch runs end-to-end, taking the three FOR SHARE locks.
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	_, err = readerTx.ExecContext(ctx, `SELECT * FROM sync_d_read($1,decode($2,'hex'),$3,$4,$5)`,
		rf.account, syncDOp, rf.xid, rf.pid, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": sync_d_read returned an error")
	// Second session asks for the same row FOR UPDATE NOWAIT: it must refuse
	// 55P03 while the reader's transaction is open.
	other, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": second-session connection unavailable")
	defer func() { _ = other.Close() }()
	// A72: pin the lock's mode and not only its presence. A FOR SHARE lock
	// refuses both FOR UPDATE NOWAIT and FOR NO KEY UPDATE NOWAIT; a mere
	// FOR KEY SHARE lock (a different mode) would refuse FOR UPDATE NOWAIT
	// but accept FOR NO KEY UPDATE NOWAIT. Asking both pins the mode.
	otherTx, err := other.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": second-session transaction did not begin")
	_, blockedErr := otherTx.ExecContext(ctx,
		"SELECT 1 FROM "+relation+" WHERE "+where+" FOR UPDATE NOWAIT", account)
	syncDAssert(t, syncTestSQLState(blockedErr) == "55P03",
		"read ordinary lock "+name+": FOR UPDATE NOWAIT did not refuse 55P03 while reader was open")
	_ = otherTx.Rollback()
	otherNoKeyTx, err := other.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": second-session no-key transaction did not begin")
	_, blockedNoKeyErr := otherNoKeyTx.ExecContext(ctx,
		"SELECT 1 FROM "+relation+" WHERE "+where+" FOR NO KEY UPDATE NOWAIT", account)
	syncDAssert(t, syncTestSQLState(blockedNoKeyErr) == "55P03",
		"read ordinary lock "+name+": FOR NO KEY UPDATE NOWAIT did not refuse 55P03 while reader was open")
	_ = otherNoKeyTx.Rollback()
	// Reader's transaction ends: the second-session statements now succeed
	// (no wait; NOWAIT succeeds immediately when no conflicting lock is held).
	syncDAssert(t, readerTx.Rollback() == nil, "read ordinary lock "+name+": reader rollback failed")
	afterTx, err := other.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": second-session reattach transaction did not begin")
	_, afterErr := afterTx.ExecContext(ctx,
		"SELECT 1 FROM "+relation+" WHERE "+where+" FOR UPDATE NOWAIT", account)
	syncDAssert(t, afterErr == nil,
		"read ordinary lock "+name+": FOR UPDATE NOWAIT did not succeed after reader closed")
	_ = afterTx.Rollback()
	afterNoKeyTx, err := other.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary lock "+name+": second-session no-key reattach transaction did not begin")
	_, afterNoKeyErr := afterNoKeyTx.ExecContext(ctx,
		"SELECT 1 FROM "+relation+" WHERE "+where+" FOR NO KEY UPDATE NOWAIT", account)
	syncDAssert(t, afterNoKeyErr == nil,
		"read ordinary lock "+name+": FOR NO KEY UPDATE NOWAIT did not succeed after reader closed")
	_ = afterNoKeyTx.Rollback()
}

// syncDReadOrdinaryLockOrderLeaf carries the sheet-required order "L3h pin
// before the outbox read" for this piece. Reading on the real schema the
// publication_outbox row is NOT row-locked (A62 applied to the ordinary read:
// the rows are immutable evidence and the helper is a check of locally held
// links at the statement's snapshot, not a durability proof). So no FOR SHARE
// lock on the outbox is observable from a second session, and the order "L3h
// before outbox" is NOT testable from SQL under this cut's implementation:
// one lock is taken, the other is not. The leaf therefore records this as an
// untestable order (A54's argument branch) by (a) proving the SQL source holds
// the PERFORM ... FOR SHARE on sync_verifier_history before the outbox count
// statement by text order, and (b) proving an explicit lock on an outbox row
// does NOT persist after a sync_d_read call (no sibling lock to observe). Both
// are SQL-textual observations, not timing. The leaf never records the order
// as "tested" as such; it is tested-as-source-order with the argument stated
// here.
func syncDReadOrdinaryLockOrderLeaf(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	account := "fixture.Read.OrdinaryLocks.L3hBeforeOutbox"
	// (a) Textual order: read the installed routine's source and assert the
	// FOR SHARE on sync_verifier_history appears before the first SELECT on
	// sync_publication_outbox. This is a necessary structural check; without
	// an outbox lock it is also the sufficient one.
	var body string
	err := db.QueryRowContext(ctx,
		`SELECT pg_get_functiondef(oid) FROM pg_proc WHERE proname='sync_d_read'`).Scan(&body)
	syncDAssert(t, err == nil, "read ordinary order: sync_d_read source unavailable")
	// Compare the first PERFORM ... FROM ... sync_verifier_history ... FOR SHARE
	// site against the first SELECT ... FROM ... sync_publication_outbox site.
	// Both sites appear in the lower part of the body (after the variable
	// declarations); the verifier pin must appear first.
	verifierPin := strings.Index(body, "sync_verifier_history AS v")
	outboxSelect := strings.Index(body, "sync_publication_outbox AS p")
	syncDAssert(t, verifierPin > 0 && outboxSelect > 0 && outboxSelect > verifierPin,
		"read ordinary order: sync_verifier_history pin is not textually before the sync_publication_outbox select")
	// (b) Run-time absence: seed a fixture, bind, read, then observe that no
	// FOR UPDATE NOWAIT on the outbox row is refused by the reader (A62: no
	// row lock is taken on the outbox). The order "L3h before outbox" is thus
	// an SQL source property, not a lock-observable property, and this piece
	// records it as such. The leaf never asserts it as runtime-tested.
	seed, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "read ordinary order: seed connection unavailable")
	defer func() { _ = seed.Close() }()
	txSeed, err := seed.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary order: seed transaction did not begin")
	syncDSeed(t, txSeed, "read ordinary order seed", account, account+".realm", account+".agent", "")
	sf := syncDBindingFixture{t: t, tx: txSeed, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	sf.seedTerminalOrdinary("read ordinary order seed", 1, syncDReadOrdinal1Previous)
	syncDAssert(t, txSeed.Commit() == nil, "read ordinary order: seed commit failed")
	// Debris of this leaf is scoped to its own account prefix and dropped
	// when the Read parent's schema is torn down.
	readerTx, err := seed.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary order: reader transaction did not begin")
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	_, err = readerTx.ExecContext(ctx, `SELECT * FROM sync_d_read($1,decode($2,'hex'),$3,$4,$5)`,
		rf.account, syncDOp, rf.xid, rf.pid, nil)
	syncDAssert(t, err == nil, "read ordinary order: sync_d_read returned an error")
	other, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "read ordinary order: second-session connection unavailable")
	defer func() { _ = other.Close() }()
	otherTx, err := other.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, "read ordinary order: second-session transaction did not begin")
	_, err = otherTx.ExecContext(ctx,
		"SELECT 1 FROM sync_publication_outbox WHERE account_id=$1 AND operation_id=decode($2,'hex') FOR UPDATE NOWAIT",
		account, syncDOp)
	syncDAssert(t, err == nil,
		"read ordinary order: outbox FOR UPDATE NOWAIT unexpectedly refused while reader was open")
	_ = otherTx.Rollback()
	_ = readerTx.Rollback()
}
