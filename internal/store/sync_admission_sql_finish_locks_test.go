package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two sessions around sync_d_finish. The caller's binding is opened,
// observed, staged and reserved through the real routines on its own
// connection over a committed seed. The finish takes no lock the reserve
// does not already hold: the account gate (L1, taken at the open) and the
// stream lock with the counter's row (L6, taken by the reserve) serialize a
// second operation of the account, which waits at its open until the first
// ends. A wait is shown by a bounded poll of pg_locks, never by a sleep.

const syncDFinishLockNames = `NewRightTakenBetweenReserveAndFinish NoNewSerializationLock UncommittedInvisible SecondOperationWaitsAtGate
	CounterCommittedAfterReserve`

func syncDFinishSessionLeaves(t *testing.T, db *sql.DB, leaf syncDFinishLeaf) {
	t.Helper()
	t.Run("Locks", func(t *testing.T) {
		for _, name := range strings.Fields(syncDFinishLockNames) {
			leaf(t, name, func(t *testing.T) bool {
				syncDAssert(t, syncDFinishLockLeaf(t, db, name), "finish lock leaf "+name+" did not run its own entry")
				return true
			})
		}
	})
}

// syncDFinishLockImage is the caller's granted locks other than its own
// transaction's ids, one text per lock.
const syncDFinishLockImage = `SELECT coalesce(array_agg(locktype || '/' || coalesce(relation::regclass::text,
	classid::text || ':' || objid::text || ':' || objsubid::text) || '/' || mode ORDER BY 1), '{}')
	FROM pg_locks WHERE pid = pg_backend_pid() AND granted AND locktype NOT IN ('virtualxid', 'transactionid')`

func syncDFinishLocks(ctx context.Context, t *testing.T, tx *sql.Tx, fatal string) []string {
	t.Helper()
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT ("+syncDFinishLockImage+")::text").Scan(&raw)
	syncDAssert(t, err == nil, fatal+": lock image unavailable")
	locks := strings.Split(strings.TrimSuffix(strings.TrimPrefix(raw, "{"), "}"), ",")
	return syncDBindingFixture{t: t}.finishLocksOfTheForm(locks, fatal)
}

// finishLocksOfTheForm is the lock image's form check: each element that is
// not of syncDFinishLockForm is a failure with its own text, delivered by
// reserveFailed (to the test, or to the record of the control
// Helpers/LockCheckFailsAnotherForm, which feeds it locks of another form,
// FIN2-F1); it returns the image.
func (f syncDBindingFixture) finishLocksOfTheForm(locks []string, fatal string) []string {
	f.t.Helper()
	for _, l := range locks {
		if !syncDFinishLockForm.MatchString(l) {
			f.reserveFailed(fatal + ": the lock image holds " + l + ", not a granted lock of the caller")
		}
	}
	return locks
}

func syncDFinishLockLeaf(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "finish lock " + name
	account := "fixture.Finish.Locks." + name
	syncDStageCommitted(ctx, t, db, account, site)
	_, err := db.ExecContext(ctx, `INSERT INTO sync_verifier_history (account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,'fixture-issuer',$2,'fixture-key',decode($3,'hex'),'2026-01-01T00:00:00Z')`, account, syncDRsvStream, syncDVerifierKey)
	syncDAssert(t, err == nil, site+": committed verifier row seed failed")
	second := syncDFinishSecondAgent(ctx, t, db, account, site)
	f, in, conn := syncDStageCaller(ctx, t, db, account, site, false, nil, "absent")
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	f.stageAccepted(f.stageArgs(in), site+": the caller's stage")
	out := f.reserveAccepted(f.finishReserveArgs(in, syncDStgInput), site+": the caller's reserve")
	a, _ := f.finishArgs(in, out)
	switch name {
	case "NewRightTakenBetweenReserveAndFinish":
		// RB N1 (A111): the reserve read the right new and holds no lock on
		// its row, so a second session takes it away and commits without
		// waiting (under a bounded lock timeout); the finish reads it again
		// (N5) and is refused.
		probe, err := db.BeginTx(ctx, nil)
		syncDAssert(t, err == nil, site+": the second session did not begin")
		defer func() { _ = probe.Rollback() }()
		_, err = probe.ExecContext(ctx, "SET LOCAL lock_timeout = '2s'")
		syncDAssert(t, err == nil, site+": the second session's lock timeout failed")
		_, err = probe.ExecContext(ctx, "UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability='preferences.d.new'", account)
		syncDAssert(t, err == nil && probe.Commit() == nil, site+": the second session could not take the right new away")
		f.reserveRefused(a, "D0001", syncDFinDenied, site+": the finish after the right was taken away was not refused")
		syncDAssert(t, f.reservePhase(site) == "reserved", site+": the refused finish moved the phase")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, site+": the reserved binding committed after the refused finish")
	case "NoNewSerializationLock":
		// The finish adds no advisory lock and no relation lock stronger
		// than its own writes' (the caller holds the account gate and the
		// stream lock before and after); the lock images are the server's.
		before := syncDFinishLocks(ctx, t, f.tx, site+" before")
		f.finishAccepted(a, site)
		after := syncDFinishLocks(ctx, t, f.tx, site+" after")
		var advisoryBefore, advisoryAfter []string
		for _, l := range before {
			if strings.HasPrefix(l, "advisory/") {
				advisoryBefore = append(advisoryBefore, l)
			}
		}
		for _, l := range after {
			if strings.HasPrefix(l, "advisory/") {
				advisoryAfter = append(advisoryAfter, l)
				continue
			}
			if slices.Contains(before, l) {
				continue
			}
			mode := l[strings.LastIndex(l, "/")+1:]
			syncDAssert(t, strings.HasPrefix(l, "relation/") && (mode == "AccessShareLock" || mode == "RowShareLock" || mode == "RowExclusiveLock"),
				site+": the finish took a lock beyond its writes'")
		}
		syncDAssert(t, len(advisoryBefore) >= 2 && slices.Equal(advisoryBefore, advisoryAfter), site+": the finish changed the caller's advisory locks")
		var stream int
		err := f.tx.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE pid = pg_backend_pid() AND locktype = 'advisory'
			AND granted AND classid = 130983 AND objsubid = 2`).Scan(&stream)
		syncDAssert(t, err == nil && stream == 1, site+": the caller does not hold the stream lock after the finish")
	case "UncommittedInvisible":
		// The finish's rows are the caller's until COMMIT; a second session
		// sees them after it.
		f.finishAccepted(a, site)
		const rows = `SELECT (SELECT count(*) FROM sync_receipts WHERE account_id=$1)::text || '/' ||
			(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1)::text || '/' ||
			(SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1)::text`
		var seen string
		syncDAssert(t, db.QueryRowContext(ctx, rows, account).Scan(&seen) == nil && seen == "0/0/0", site+": a second session saw the uncommitted finish")
		syncDAssert(t, f.tx.Commit() == nil, site+": the finished binding did not commit")
		syncDAssert(t, db.QueryRowContext(ctx, rows, account).Scan(&seen) == nil && seen == "1/1/1", site+": a second session did not see the committed finish")
	case "SecondOperationWaitsAtGate":
		// L1: a second operation of the account (another agent) opens while
		// the first is finished but not committed; its open waits for the
		// first's account gate; after the first commits it opens, and its
		// reserve and finish take ordinal 2 over member 1.
		f.finishAccepted(a, site)
		c2, err := db.Conn(ctx)
		syncDAssert(t, err == nil, site+": second connection unavailable")
		defer func() { _ = c2.Close() }()
		tx2, err := c2.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, site+": second transaction did not begin")
		defer func() { _ = tx2.Rollback() }()
		var pid2 int
		syncDAssert(t, tx2.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid2) == nil, site+": second backend unavailable")
		in2 := syncDFinishSecondInput(account, account+".realm", second)
		args := in2.args()
		opened, done, _ := syncDFinishOffTheTest(ctx, tx2, args, syncDFinishArgs{}, account)
		syncDObserveWaiting(ctx, t, db, pid2, done, site+": the second open")
		var held int
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks AS w JOIN pg_locks AS h ON h.locktype = w.locktype
			AND h.database IS NOT DISTINCT FROM w.database AND h.classid IS NOT DISTINCT FROM w.classid
			AND h.objid IS NOT DISTINCT FROM w.objid AND h.objsubid IS NOT DISTINCT FROM w.objsubid AND h.granted AND h.pid = $2
			WHERE w.pid = $1 AND NOT w.granted AND w.locktype = 'advisory'`, pid2, f.pid).Scan(&held)
		syncDAssert(t, err == nil && held == 1, site+": the second open does not wait for an advisory lock the caller holds")
		syncDAssert(t, f.tx.Commit() == nil, site+": the first operation did not commit")
		var r syncDOpenResult
		select {
		case r = <-opened:
		case <-ctx.Done():
			t.Fatal(site + ": the second open did not return after the first committed")
		}
		syncDAssert(t, <-done == nil && r.disposition == "absent", site+": the second open was not answered absent")
		g := syncDBindingFixture{t: t, tx: tx2, db: db, account: account, realm: account + ".realm", agent: second, site: "second",
			xid: r.xid, pid: r.pid}
		g.finishSecondStage(in2, site)
		r2 := g.reserveAccepted(g.reserveArgsFor(in2), site+": the second reserve")
		var first []byte
		err = db.QueryRowContext(ctx, `SELECT prefix_commitment FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream=$2
			AND through_ordinal=1`, account, syncDRsvStream).Scan(&first)
		syncDAssert(t, err == nil && r2.ordinal == 2 && r2.previous == hex.EncodeToString(first), site+": the second reserve is not ordinal 2 over member 1")
		b, _ := g.finishArgsFor(in2, r2)
		g.finishAccepted(b, site+": the second finish")
		syncDAssert(t, tx2.Commit() == nil, site+": the second operation did not commit")
		var counter int64
		err = db.QueryRowContext(ctx, "SELECT last_accepted FROM sync_acceptance_counter WHERE account_id=$1 AND issuer_stream=$2",
			account, syncDRsvStream).Scan(&counter)
		syncDAssert(t, err == nil && counter == 2, site+": the two operations did not leave the counter at 2")
	case "CounterCommittedAfterReserve":
		// N22 (B1, SPEC3:470): the reserve found no counter and chose
		// ordinal 1; a second session then commits the counter at 0 and holds
		// an update of its row. The finish locks the row (FOR UPDATE) and so
		// waits for that session's transaction; once it commits, the finish
		// reads the counter it left and refuses: the counter is not the
		// reserved one. It writes nothing; its binding stays reserved.
		probe, err := db.Conn(ctx)
		syncDAssert(t, err == nil, site+": probe connection unavailable")
		defer func() { _ = probe.Close() }()
		_, err = probe.ExecContext(ctx, "INSERT INTO sync_acceptance_counter (account_id,issuer_stream,last_accepted) VALUES ($1,$2,0)",
			account, syncDRsvStream)
		syncDAssert(t, err == nil, site+": the second session did not commit the counter at 0")
		holder, err := probe.BeginTx(ctx, nil)
		syncDAssert(t, err == nil, site+": holder transaction did not begin")
		defer func() { _ = holder.Rollback() }()
		_, err = holder.ExecContext(ctx, "UPDATE sync_acceptance_counter SET last_accepted=5 WHERE account_id=$1 AND issuer_stream=$2",
			account, syncDRsvStream)
		syncDAssert(t, err == nil, site+": the holder did not update the counter")
		call := syncDFinishWaitedCall{ctx: ctx, db: db, args: a, holder: holder, site: site,
			want: syncDReserveLock{locktype: "transactionid", classid: -1, objid: -1, objsubid: -1}}
		syncDAssert(t, holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&call.holderPid) == nil, site+": holder backend unavailable")
		err = db.QueryRowContext(ctx, `SELECT transactionid::text FROM pg_locks WHERE pid=$1 AND locktype='transactionid' AND granted`,
			call.holderPid).Scan(&call.want.transactionid)
		syncDAssert(t, err == nil && call.want.transactionid != "", site+": the holder's transaction id unavailable")
		f.reserveRefused(call, "D0002", syncDFinContradiction, site+": the finish over the counter committed after the reserve was not refused")
		syncDAssert(t, f.reservePhase(site) == "reserved", site+": the refused finish moved the phase")
		var counter, written int64
		err = f.tx.QueryRowContext(ctx, `SELECT (SELECT last_accepted FROM sync_acceptance_counter WHERE account_id=$1 AND issuer_stream=$2),
			(SELECT count(*) FROM sync_receipts WHERE account_id=$1) + (SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1)`,
			account, syncDRsvStream).Scan(&counter, &written)
		syncDAssert(t, err == nil && counter == 5 && written == 0, site+": the refused finish wrote a row or the holder's counter is not seen")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, site+": the reserved binding committed after the refused finish")
	default:
		t.Fatal("unknown finish lock leaf: " + name)
	}
	return true
}

// syncDFinishOffTheTest starts this file's one goroutine (the census
// syncDGoroutineFiles holds one here): the second open of
// SecondOperationWaitsAtGate when open is given, the caller's finish of
// CounterCommittedAfterReserve otherwise. It touches no test and no fixture
// and sends its answer to the test's goroutine.
func syncDFinishOffTheTest(ctx context.Context, tx *sql.Tx, open []any, a syncDFinishArgs, account string) (chan syncDOpenResult, chan error, chan syncDReserveOut) {
	opened, done, finished := make(chan syncDOpenResult, 1), make(chan error, 1), make(chan syncDReserveOut, 1)
	go func() {
		if open != nil {
			r, err := scanSyncDOpen(ctx, tx, open)
			opened <- r
			done <- err
			return
		}
		finished <- syncDReserveOut{err: syncDFinishQuery(ctx, tx, a, account)}
	}()
	return opened, done, finished
}

// syncDFinishWaitedCall is the caller's finish while a second session holds
// the counter's row (syncDRefusalCall): the call is made off the test, seen
// waiting for the holder's transaction (the lock the holder took, written
// apart from the waiting helper), and still waiting; the holder then
// commits, and the answer is the finish's.
type syncDFinishWaitedCall struct {
	ctx       context.Context
	db        *sql.DB
	args      syncDFinishArgs
	holder    *sql.Tx
	holderPid int
	want      syncDReserveLock
	site      string
}

func (c syncDFinishWaitedCall) answer(f syncDBindingFixture) error {
	f.t.Helper()
	_, _, finished := syncDFinishOffTheTest(c.ctx, f.tx, nil, c.args, f.account)
	got := syncDReserveWaiting(c.ctx, f.t, c.db, f.pid, c.holderPid, finished, "transactionid", c.site+": the finish")
	syncDAssert(f.t, got == c.want, c.site+": the finish did not wait for the transaction of the session holding the counter")
	var waiting int
	err := c.db.QueryRowContext(c.ctx, `SELECT count(*) FROM pg_locks WHERE pid=$1 AND NOT granted AND (`+syncDReserveLockColumns+`)=($2,$3,$4,$5,$6)`,
		f.pid, c.want.locktype, c.want.classid, c.want.objid, c.want.objsubid, c.want.transactionid).Scan(&waiting)
	syncDAssert(f.t, err == nil && waiting == 1, c.site+": the finish does not wait for the holder's transaction")
	select {
	case <-finished:
		f.t.Fatal(c.site + ": the finish returned while the holder held the counter")
	default:
	}
	syncDAssert(f.t, c.holder.Commit() == nil, c.site+": the holder did not commit")
	select {
	case r := <-finished:
		return r.err
	case <-c.ctx.Done():
		f.t.Fatal(c.site + ": the finish did not return after the holder committed")
	}
	return nil
}
