package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Two sessions around sync_d_reserve. The caller's binding is opened,
// observed and staged through the real routines on its own connection over a
// committed seed; a second session holds the stream's advisory lock or its
// acceptance counter, or takes a right away between two entries. Every wait
// is shown by a bounded poll of pg_locks, never by a sleep; a refusal placed
// before the lock is shown under a bounded lock_timeout, where a check after
// the lock would end in 55P03 (A86).

// syncDReserveStreamKey is the stream lock's second key as the routine
// frames it (R18), computed by the database for the holder.
const syncDReserveStreamKey = `SELECT hashtext((octet_length(convert_to($1::text,'UTF8'))::text || ':' || $1::text ||
	octet_length(convert_to($2::text,'UTF8'))::text || ':' || $2::text) COLLATE "C")`

// syncDReserveLock is one lock object as pg_locks shows it (absent fields
// -1 or empty).
type syncDReserveLock struct {
	locktype                 string
	classid, objid, objsubid int64
	transactionid            string
}

const syncDReserveLockColumns = `locktype, coalesce(classid::bigint,-1), coalesce(objid::bigint,-1),
	coalesce(objsubid::bigint,-1), coalesce(transactionid::text,'')`

// syncDReserveWaiting polls until the caller's backend waits for a lock the
// holder's backend holds (the same lock object) and returns that lock as the
// server shows it; the call must not have returned. The leaf compares it
// with the lock its holder took and then sees the wait itself (A115 B7): a
// helper that returns without seeing the wait fails the leaf.
func syncDReserveWaiting(ctx context.Context, t *testing.T, db *sql.DB, pid, holderPid int, out chan syncDReserveOut, kind, fatal string) syncDReserveLock {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case r := <-out:
			code, _ := syncDObserveError(r.err)
			t.Fatalf("%s: the call returned before it waited (%s)", fatal, code)
		case <-ctx.Done():
			t.Fatal(fatal + ": the call did not wait before the deadline")
		case <-tick.C:
			var l syncDReserveLock
			err := db.QueryRowContext(ctx, `SELECT w.locktype, coalesce(w.classid::bigint,-1), coalesce(w.objid::bigint,-1),
				coalesce(w.objsubid::bigint,-1), coalesce(w.transactionid::text,'') FROM pg_locks AS w JOIN pg_locks AS h
				ON h.locktype = w.locktype AND h.database IS NOT DISTINCT FROM w.database
				AND h.transactionid IS NOT DISTINCT FROM w.transactionid AND h.classid IS NOT DISTINCT FROM w.classid
				AND h.objid IS NOT DISTINCT FROM w.objid AND h.objsubid IS NOT DISTINCT FROM w.objsubid
				AND h.granted AND h.pid = $2
				WHERE w.pid = $1 AND NOT w.granted AND w.locktype = $3 LIMIT 1`, pid, holderPid, kind).Scan(
				&l.locktype, &l.classid, &l.objid, &l.objsubid, &l.transactionid)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			syncDAssert(t, err == nil, fatal+": lock lookup failed")
			return l
		}
	}
}

const syncDReserveLockNames = `StreamLockHeldCommitted StreamLockHeldRolledBack CounterHeldCommitted CounterHeldRolledBack
	RefusedIssuerWhileHeld RefusedBranchWhileHeld RefusedNotExactWhileHeld NewRightTakenBetweenEntries
	StreamLockEndsWithTransaction`

func syncDReserveSessionLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Locks", func(t *testing.T) {
		for _, name := range strings.Fields(syncDReserveLockNames) {
			leaf(t, name, func(t *testing.T) { syncDReserveLockLeaf(t, db, name) })
		}
	})
}

// syncDReserveLockLeaf: the caller stages its binding; the holder takes its
// lock in its own transaction; the caller's reserve waits for it (or is
// refused before it); the holder commits or rolls back; the reserve answers
// the world it then reads.
func syncDReserveLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "reserve lock " + name
	account := "fixture.Reserve.Locks." + name
	syncDStageCommitted(ctx, t, db, account, site)
	if strings.HasPrefix(name, "Counter") || strings.HasPrefix(name, "Refused") {
		_, err := db.ExecContext(ctx, "INSERT INTO sync_acceptance_counter (account_id,issuer_stream,last_accepted) VALUES ($1,$2,0)",
			account, syncDRsvStream)
		syncDAssert(t, err == nil, site+": committed acceptance counter seed failed")
	}
	f, in, conn := syncDStageCaller(ctx, t, db, account, site, false, nil, "absent")
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	f.stageAccepted(f.stageArgs(in), site+": the caller's stage")
	a := f.reserveArgs(in)
	if name == "StreamLockEndsWithTransaction" {
		// L6 is a transaction lock (pg_advisory_xact_lock): after the reserve
		// the caller's backend holds the stream lock, granted, and on the same
		// connection it is gone once the transaction has ended.
		const streamLocks = `SELECT count(*) FROM pg_locks WHERE pid = pg_backend_pid() AND locktype = 'advisory'
			AND granted AND classid = 130983 AND objsubid = 2`
		f.reserveAccepted(a, site+": the reserve")
		var during, after int
		syncDAssert(t, f.tx.QueryRowContext(ctx, streamLocks).Scan(&during) == nil && during == 1, site+": the caller does not hold the stream lock after the reserve")
		syncDAssert(t, f.tx.Rollback() == nil, site+": the caller's transaction did not roll back")
		syncDAssert(t, conn.QueryRowContext(ctx, streamLocks).Scan(&after) == nil && after == 0, site+": the stream lock outlived the caller's transaction")
		return
	}
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	if name == "NewRightTakenBetweenEntries" {
		// RB N1 (A111): the stage read the right new and holds no lock on
		// its row, so a second session takes it away and commits without
		// waiting; the reserve reads the right again (R5) and is refused.
		_, err := probe.ExecContext(ctx, "UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability='preferences.d.new'", account)
		syncDAssert(t, err == nil, site+": the second session could not take the right new away")
		f.reserveRefused(a, "D0001", syncDRsvDenied, site+": the reserve after the right was taken away was not refused")
		syncDAssert(t, f.reservePhase(site) == "staged", site+": the refused reserve moved the phase")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, site+": the staged binding committed after the refused reserve")
		return
	}
	holder, err := probe.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var holderPid int
	syncDAssert(t, holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holderPid) == nil, site+": holder backend unavailable")
	g := syncDBindingFixture{t: t, tx: holder, account: account, site: "holder"}
	kind := "advisory"
	var member []byte
	// wantLock is the lock object the holder takes, written apart from the
	// waiting helper: the stream's advisory lock under the routine's framing
	// (class 130983, the key as an unsigned object id, two keys), or the
	// holder's own transaction id as the server shows it.
	var wantLock syncDReserveLock
	switch {
	case strings.HasPrefix(name, "Counter"):
		// The holder moves the counter to 1 and appends the linked member 1.
		g.exec(site+": counter hold failed", "UPDATE sync_acceptance_counter SET last_accepted=1 WHERE account_id=$1 AND issuer_stream=$2", account, syncDRsvStream)
		member = g.reserveMember(syncDRsvStream, 1, make([]byte, 32), site)
		kind = "transactionid"
		wantLock = syncDReserveLock{locktype: "transactionid", classid: -1, objid: -1, objsubid: -1}
		err := db.QueryRowContext(ctx, `SELECT transactionid::text FROM pg_locks WHERE pid=$1 AND locktype='transactionid' AND granted`,
			holderPid).Scan(&wantLock.transactionid)
		syncDAssert(t, err == nil && wantLock.transactionid != "", site+": the holder's transaction id unavailable")
	default:
		// The holder takes the stream's advisory lock under the routine's
		// framing, then creates the counter at 1 and appends the linked
		// member 1, as a finish would.
		var key int32
		syncDAssert(t, holder.QueryRowContext(ctx, syncDReserveStreamKey, account, syncDRsvStream).Scan(&key) == nil, site+": stream key unavailable")
		wantLock = syncDReserveLock{locktype: "advisory", classid: 130983, objid: int64(uint32(key)), objsubid: 2}
		g.exec(site+": holder stream lock failed", "SELECT pg_advisory_xact_lock(130983, $1)", key)
		if strings.HasPrefix(name, "Refused") {
			// The holder also holds the committed counter's row.
			var held int
			err := holder.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM sync_acceptance_counter
				WHERE account_id=$1 AND issuer_stream=$2 FOR UPDATE) AS h`, account, syncDRsvStream).Scan(&held)
			syncDAssert(t, err == nil && held == 1, site+": holder did not lock the counter's row")
		} else {
			g.exec(site+": holder counter insert failed", "INSERT INTO sync_acceptance_counter (account_id,issuer_stream,last_accepted) VALUES ($1,$2,1)", account, syncDRsvStream)
			member = g.reserveMember(syncDRsvStream, 1, make([]byte, 32), site)
		}
	}
	if strings.HasPrefix(name, "Refused") {
		// A86: every check of the routine before the stream lock refuses
		// without waiting for the holder.
		switch name {
		case "RefusedIssuerWhileHeld":
			a.issuer.(syncDOpenObject)["signing_key_id"] = "other-key"
		case "RefusedBranchWhileHeld":
			a.branch = "reuse"
		case "RefusedNotExactWhileHeld":
			f.exec(site+": counter patch failed", "UPDATE sync_finalized_counter SET last_finalized=last_finalized+1 WHERE account_id=$1", account)
		}
		f.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '2s'")
		refusal := map[string][2]string{
			"RefusedIssuerWhileHeld":   {"D0001", syncDRsvIssuer},
			"RefusedBranchWhileHeld":   {"D0003", syncDRsvBranch},
			"RefusedNotExactWhileHeld": {"D0003", syncDRsvNotExact},
		}[name]
		f.reserveRefused(a, refusal[0], refusal[1], site+": the refusal before the stream lock did not come without waiting")
		return
	}
	f.exec(site+": caller savepoint failed", "SAVEPOINT sync_d_reserve_wait")
	out := make(chan syncDReserveOut, 1)
	go func() {
		out <- syncDReserveQuery(ctx, f.tx, a, account)
	}()
	got := syncDReserveWaiting(ctx, t, db, f.pid, holderPid, out, kind, site)
	syncDAssert(t, got == wantLock, site+": the call did not wait for the lock its holder took")
	// The wait seen by the leaf itself: the holder has not ended, so the
	// caller still waits for that lock and its call has not returned.
	var waiting int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE pid=$1 AND NOT granted AND (`+syncDReserveLockColumns+`)=($2,$3,$4,$5,$6)`,
		f.pid, wantLock.locktype, wantLock.classid, wantLock.objid, wantLock.objsubid, wantLock.transactionid).Scan(&waiting)
	syncDAssert(t, err == nil && waiting == 1, site+": the caller does not wait for the holder's lock")
	select {
	case <-out:
		t.Fatal(site + ": the call returned while the holder held its lock")
	default:
	}
	if strings.HasSuffix(name, "RolledBack") {
		syncDAssert(t, holder.Rollback() == nil, site+": the holder did not roll back")
	} else {
		syncDAssert(t, holder.Commit() == nil, site+": the holder did not commit")
	}
	var r syncDReserveOut
	select {
	case r = <-out:
	case <-ctx.Done():
		t.Fatal(site + ": the call did not return after the holder ended")
	}
	syncDAssert(t, r.err == nil, site+": the reserve was refused after the holder ended")
	want, previous := int64(1), syncDRsvZeroHex
	if strings.HasSuffix(name, "Committed") {
		// R19 and R20 read the counter and the members in statements after
		// the lock: the committed counter 1 and its member.
		want, previous = 2, hex.EncodeToString(member)
	}
	syncDAssert(t, r.ordinal == want && r.previous == previous,
		site+": the reserve did not answer ordinal "+strconv.FormatInt(want, 10)+" over what the holder left")
	syncDAssert(t, f.reservePhase(site) == "reserved", site+": the reserve did not move the phase to reserved")
}
