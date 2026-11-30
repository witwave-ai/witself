package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type syncDOpenLock struct {
	class, object int64
	sub           int
}

func (f syncDBindingFixture) openLock(kind string, in syncDOpenInput, sequence string, pid int) syncDOpenLock {
	f.t.Helper()
	frame := func(parts ...string) string {
		var framed strings.Builder
		for _, part := range parts {
			_, _ = fmt.Fprintf(&framed, "%d:%s", len(part), part)
		}
		return framed.String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var key int64
	switch kind {
	case "gate":
		err := f.db.QueryRowContext(ctx, "SELECT capture_lock_key($1)", in.account).Scan(&key)
		syncDAssert(f.t, err == nil, "fixture could not derive the exact account gate")
		return syncDOpenLock{class: (key >> 32) & 4294967295, object: key & 4294967295, sub: 1}
	case "sentinel":
		return syncDOpenLock{class: 130984, object: int64(pid), sub: 2}
	case "operation":
		err := f.db.QueryRowContext(ctx, `SELECT hashtext($1 COLLATE "C")::bigint & 4294967295`, frame(in.account)+in.op).Scan(&key)
		syncDAssert(f.t, err == nil, "fixture could not derive the exact operation key")
		return syncDOpenLock{class: 130981, object: key, sub: 2}
	default:
		origin := frame(in.account, in.incoming["original_installation"].(string), in.incoming["original_replica"].(string),
			in.incoming["original_write_lineage"].(string), sequence)
		err := f.db.QueryRowContext(ctx, `SELECT hashtext($1 COLLATE "C")::bigint & 4294967295`, origin).Scan(&key)
		syncDAssert(f.t, err == nil, "fixture could not derive the exact origin key")
		return syncDOpenLock{class: 130982, object: key, sub: 2}
	}
}

func (f syncDBindingFixture) openLockState(ctx context.Context, pid int, key syncDOpenLock, granted bool) (bool, error) {
	var observed bool
	err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks
		WHERE pid=$1 AND locktype='advisory' AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
		AND classid::bigint=$2 AND objid::bigint=$3 AND objsubid=$4 AND granted=$5)`,
		pid, key.class, key.object, key.sub, granted).Scan(&observed)
	return observed, err
}

func (f syncDBindingFixture) assertOpenAdvisory(pid int, kind string, in syncDOpenInput, sequence string, want bool, site string) {
	f.t.Helper()
	key := f.openLock(kind, in, sequence, pid)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	got, err := f.openLockState(ctx, pid, key, true)
	syncDAssert(f.t, err == nil && got == want, site)
}

func (f syncDBindingFixture) openHeldAdvisories(site string) string {
	f.t.Helper()
	var keys string
	err := f.tx.QueryRowContext(context.Background(), `SELECT coalesce(string_agg((classid,objid,objsubid,mode)::text, '/'
		ORDER BY classid,objid,objsubid,mode),'') FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory' AND granted`).Scan(&keys)
	syncDAssert(f.t, err == nil, site)
	return keys
}

func (f syncDBindingFixture) pinOpenAdvisory(key syncDOpenLock, site string) {
	f.t.Helper()
	if key.sub == 1 {
		f.exec(site+": account gate holder could not take the lock", "SELECT pg_advisory_xact_lock($1::bigint)", (key.class<<32)|key.object)
		return
	}
	f.exec(site+": keyed holder could not take the lock", "SELECT pg_advisory_xact_lock($1::integer,$2::integer)", int32(key.class), int32(key.object))
}

func (f syncDBindingFixture) assertPeerBlockedByOpen(kind string, in syncDOpenInput, sequence, site string) {
	f.t.Helper()
	key := f.openLock(kind, in, sequence, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	peer, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, site+": nonblocking peer transaction could not begin")
	defer func() { _ = peer.Rollback() }()
	var acquired bool
	if key.sub == 1 {
		err = peer.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock_shared($1::bigint)", (key.class<<32)|key.object).Scan(&acquired)
	} else {
		err = peer.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock($1::integer,$2::integer)",
			int32(key.class), int32(key.object)).Scan(&acquired)
	}
	syncDAssert(f.t, err == nil && !acquired, site+": peer unexpectedly took the exact key")
}

type syncDOpenOutcome struct {
	got syncDOpenResult
	err error
}

func asyncSyncDOpen(ctx context.Context, tx *sql.Tx, in syncDOpenInput) <-chan syncDOpenOutcome {
	done := make(chan syncDOpenOutcome, 1)
	go func() {
		got, err := scanSyncDOpen(ctx, tx, in.args())
		done <- syncDOpenOutcome{got: got, err: err}
	}()
	return done
}

func (f syncDBindingFixture) waitOpenLock(ctx context.Context, pid int, key syncDOpenLock, done <-chan syncDOpenOutcome) {
	f.t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		waiting, err := f.openLockState(ctx, pid, key, false)
		syncDAssert(f.t, err == nil, "wait observer could not read the exact ungranted lock")
		if waiting {
			return
		}
		select {
		case <-done:
			f.t.Fatal("opening returned before waiting on the exact lock")
		case <-ctx.Done():
			f.t.Fatal("opening did not wait on the exact lock before the deadline")
		case <-tick.C:
		}
	}
}

func syncDOpenWaitLeaves(f syncDBindingFixture, mode, lockKind, outcome string) string {
	in := f.openInput(mode)
	if mode == "inbound" {
		in.sequence("2")
	}
	syncDAssert(f.t, f.tx.Commit() == nil, "wait fixture seed did not commit")
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	holderTx, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "wait fixture holder transaction did not begin")
	defer func() { _ = holderTx.Rollback() }()
	waiterTx, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "wait fixture opening transaction did not begin")
	defer func() { _ = waiterTx.Rollback() }()
	holder := f
	holder.tx, holder.site = holderTx, "holder"
	f.tx = waiterTx
	sequence := in.incoming["original_sequence"].(string)
	if mode == "source" {
		sequence = "1"
	}
	key := f.openLock(lockKind, in, sequence, 0)
	holder.pinOpenAdvisory(key, "ordered wait fixture")
	if lockKind != "operation" {
		competitor := newSyncDOpenRetained(in, syncDPeerOp)
		competitor.origin["original_sequence"] = sequence
		if lockKind == "gate" && mode == "source" {
			holder.exec("account-gate holder could not seed source frontier", "INSERT INTO sync_finalized_counter VALUES ($1,1,1)", f.account)
			competitor.origin["original_sequence"] = "2"
		}
		holder.seedOpenRetained(competitor, "held-lock competitor")
	}
	var pid int
	err = waiterTx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid)
	syncDAssert(f.t, err == nil, "wait fixture backend PID unavailable")
	done := asyncSyncDOpen(ctx, waiterTx, in)
	f.waitOpenLock(ctx, pid, key, done)
	if lockKind == "operation" || lockKind == "origin" {
		f.assertOpenAdvisory(pid, "sentinel", in, sequence, true, "blocked opening did not already hold its sentinel")
	}
	if lockKind == "operation" {
		f.assertOpenAdvisory(pid, "origin", in, sequence, false, "opening acquired the origin key while waiting on the operation")
	}
	commit := outcome == "Commit"
	candidate := int64(0)
	disposition := "absent"
	if mode == "source" {
		candidate, disposition = 1, "source"
		if commit && lockKind == "gate" {
			candidate, sequence = 2, "2"
		}
	}
	if commit {
		syncDAssert(f.t, holderTx.Commit() == nil, "wait holder commit failed")
	} else {
		syncDAssert(f.t, holderTx.Rollback() == nil, "wait holder rollback failed")
	}
	var result syncDOpenOutcome
	select {
	case result = <-done:
	case <-ctx.Done():
		f.t.Fatal("opening did not return after the exact lock was released")
	}
	syncDAssert(f.t, result.err == nil, "released opening did not return exactly one row")
	f.openHeader(result.got, "released opening")
	f.controlCount(1, "released opening did not leave its scoped control row")
	f.assertOpenProjection(result.got, disposition, nil, candidate, "released opening")
	f.assertOpenCapsule(in, result.got, commit && lockKind != "operation", "post-wait observation")
	f.assertOpenAdvisory(pid, "operation", in, sequence, true, "released opening is missing its exact operation key")
	f.assertOpenAdvisory(pid, "origin", in, sequence, true, "released opening is missing its exact origin key")
	if commit && lockKind == "gate" && mode == "source" {
		return "0/1/0/0/0/1/0/0/0/0"
	}
	if commit && lockKind != "operation" {
		return "0/1/0/0/0/0/0/0/0/0"
	}
	return ""
}

func syncDOpenLockLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	switch name {
	case "OperationThenOrigin":
		return syncDOpenWaitLeaves(f, "inbound", "operation", "Rollback")
	case "SecondAccountBeforeRelease":
		return syncDOpenDisjointAccounts(f)
	case "SecondTransactionAfterRelease":
		return syncDOpenSuccessor(f)
	case "AlternateGateNotTaken":
		peer := f.peer("alternate gate scope")
		other := newSyncDOpenInput(peer.account, peer.realm, peer.agent, syncDPeerOp, "inbound")
		f.openAccepted(in, "binding before alternate held gate")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		holderTx, err := f.db.BeginTx(ctx, nil)
		syncDAssert(f.t, err == nil, "alternate gate holder transaction did not begin")
		defer func() { _ = holderTx.Rollback() }()
		peer.tx = holderTx
		peer.pinOpenAdvisory(f.openLock("gate", other, "9", 0), "alternate gate")
		f.openRefused(other, "D0001", "alternate binding attempted under held gate")
		f.controlCount(1, "alternate gate refusal damaged the original binding")
	case "AccountGateHeld", "OperationHeld", "OriginHeld":
		key := map[string]string{"AccountGateHeld": "gate", "OperationHeld": "operation", "OriginHeld": "origin"}[name]
		got := f.openAccepted(in, "binding before lock observation")
		f.assertOpenAdvisory(got.pid, key, in, "9", true, "opening lacks the expected advisory lock")
		f.assertPeerBlockedByOpen(key, in, "9", "peer compared to a held opening lock")
	default:
		syncDOpenCollisionLeaves(f, name)
	}
	return ""
}

func syncDOpenDisjointAccounts(f syncDBindingFixture) string {
	peer := f.peer("disjoint account opening scope")
	syncDAssert(f.t, f.tx.Commit() == nil, "disjoint account opening fixture did not commit")
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	first, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "disjoint account first transaction did not begin")
	defer func() { _ = first.Rollback() }()
	second, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "disjoint account second transaction did not begin")
	defer func() { _ = second.Rollback() }()
	f.tx, peer.tx = first, second
	in, other := f.openInput("inbound"), peer.openInput("inbound")
	initial := f.openAccepted(in, "first disjoint-account opening")
	var secondPID int
	err = second.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&secondPID)
	syncDAssert(f.t, err == nil && secondPID != initial.pid, "disjoint account opening did not use two backends")
	done := asyncSyncDOpen(ctx, second, other)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	initialKey := f.openLock("operation", in, "9", 0)
	for {
		select {
		case result := <-done:
			syncDAssert(f.t, result.err == nil, "disjoint account opening did not succeed before first release")
			peer.openHeader(result.got, "disjoint account second opening")
			peer.controlCount(1, "disjoint account second opening did not see one binding")
			f.assertOpenAdvisory(initial.pid, "operation", in, "9", true, "first disjoint account missed its independent key")
			peer.assertOpenAdvisory(secondPID, "operation", other, "9", true, "second disjoint account missed its independent key")
			return ""
		case <-tick.C:
			var waiting bool
			err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks AS waiting JOIN pg_locks AS held
				USING(database,classid,objid,objsubid,locktype)
				WHERE waiting.pid=$1 AND held.pid=$2 AND waiting.locktype='advisory'
					AND waiting.classid=$3::oid AND NOT waiting.granted AND held.granted)`,
				secondPID, initial.pid, initialKey.class).Scan(&waiting)
			syncDAssert(f.t, err == nil && !waiting, "second account waited on the first account's operation key")
		case <-ctx.Done():
			f.t.Fatal("disjoint account opening did not finish before the deadline")
		}
	}
}

func syncDOpenCollisionLeaves(f syncDBindingFixture, name string) {
	in := f.openInput("inbound")
	row := newSyncDOpenRetained(in, syncDPeerOp)
	owner, collision := f, false
	switch name {
	case "ExactOrigin", "Applied":
		f.addForeignOpenIncarnation("other restore marker origin occupant")
		row.origin["original_restore_marker"] = syncDOpenTarget
		collision = true
	case "Neighbor":
		row.origin["original_sequence"] = "10"
	case "Legacy":
		row.label = "local-capture-v1"
	case "OtherAccount":
		owner = f.peer("foreign account origin occupant")
	case "CoordinateLineage":
		row.origin["original_write_lineage"] = "other-lineage"
	case "CoordinateInstallation":
		row.origin["original_installation"] = "other-installation"
	case "CoordinateReplica":
		row.origin["original_replica"] = "other-replica"
	case "TerminalSkipsOrigin":
		row.op = syncDOp
	}
	if name == "Applied" || name == "Refusal" || name == "TerminalSkipsOrigin" {
		row.state, row.selfRef = "terminal", true
	}
	owner.seedOpenRetained(row, "origin collision competitor")
	switch name {
	case "Applied", "TerminalSkipsOrigin":
		owner.seedOpenReceipt(row, "accepted", "applied", "accepted origin competitor")
	case "Refusal":
		owner.seedOpenReceipt(row, "rejected", "invalid_envelope", "refused origin competitor")
	}
	got := f.openAccepted(in, "operation with a distinct retained row")
	if name == "TerminalSkipsOrigin" {
		f.assertOpenProjection(got, "terminal", row.origin, 0, "indexed terminal operation")
		var zeroOriginKeys bool
		err := f.tx.QueryRowContext(context.Background(), "SELECT NOT EXISTS (SELECT FROM pg_locks WHERE pid=pg_backend_pid() AND classid=130982 AND locktype='advisory')").Scan(&zeroOriginKeys)
		syncDAssert(f.t, err == nil && zeroOriginKeys, "terminal opening acquired an origin-class advisory key")
	} else {
		f.assertOpenProjection(got, "absent", nil, 0, "unindexed operation with competitor")
	}
	f.assertOpenCapsule(in, got, collision, "retained row collision observation")
}

func syncDOpenSuccessor(f syncDBindingFixture) string {
	in := f.openInput("inbound")
	syncDAssert(f.t, f.tx.Commit() == nil, "same-scope successor fixture did not commit")
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	firstTx, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "same-scope first transaction did not begin")
	defer func() { _ = firstTx.Rollback() }()
	secondTx, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "same-scope second transaction did not begin")
	defer func() { _ = secondTx.Rollback() }()
	f.tx = firstTx
	first := f.openAccepted(in, "first physical opening at the same scope")
	var secondPID int
	err = secondTx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&secondPID)
	syncDAssert(f.t, err == nil && secondPID != first.pid, "same-scope second opening did not have a distinct backend")
	gate := f.openLock("gate", in, "9", 0)
	done := asyncSyncDOpen(ctx, secondTx, in)
	f.waitOpenLock(ctx, secondPID, gate, done)
	syncDAssert(f.t, firstTx.Commit() == nil, "first same-scope opening transaction did not commit")
	var result syncDOpenOutcome
	select {
	case result = <-done:
	case <-ctx.Done():
		f.t.Fatal("same-scope second opening did not return after first release")
	}
	syncDAssert(f.t, result.err == nil, "same-scope successor did not return exactly one opening")
	f.tx = secondTx
	f.openHeader(result.got, "second physical opening at the same scope")
	f.controlCount(1, "same-scope successor did not own exactly one control row")
	syncDAssert(f.t, result.got.pid == secondPID && result.got.xid != first.xid, "same-scope successor reused the first physical header")
	f.assertOpenProjection(result.got, "absent", nil, 0, "same-scope successor initial result")
	syncDAssert(f.t, secondTx.Commit() == nil, "second same-scope opening transaction did not commit")
	return ""
}
