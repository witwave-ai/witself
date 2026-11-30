package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

func (f *syncDBindingFixture) bindThroughOpen(mode, op string, issuer any) {
	f.t.Helper()
	in := newSyncDOpenInput(f.account, f.realm, f.agent, op, mode)
	if issuer != nil {
		syncDAssert(f.t, json.Unmarshal([]byte(issuer.(string)), &in.issuer) == nil, "opening replay issuer fixture could not be decoded")
	}
	got := f.openAccepted(in, "registration for existing closure or guard")
	f.xid, f.pid = got.xid, got.pid
}

func syncDOpenRepeatLeaves(f syncDBindingFixture, name string) string {
	mode := "inbound"
	if name == "RepeatSource" {
		mode = "source"
	}
	in := f.openInput(mode)
	first := f.openAccepted(in, "initial opening before identical repeat")
	before := f.openHeldAdvisories("initial opening lock set could not be read")
	second := f.openAccepted(in, "identical repeat of opened input")
	syncDAssert(f.t, first == second, "identical open changed the initial projection")
	after := f.openHeldAdvisories("repeated opening lock set could not be read")
	syncDAssert(f.t, before == after, "identical open acquired another advisory lock")
	f.assertOpenCapsule(in, second, false, "replayed opening capsule")
	return ""
}

func syncDOpenMutatedLeaves(f syncDBindingFixture, name string) string {
	mode := "inbound"
	if name == "SourceSequence" || name == "IssuerNullness" {
		mode = "source"
	}
	in, altered := f.openInput(mode), f.openInput(mode)
	if name == "Account" {
		peer := f.peer("reentry account projection")
		altered.account = peer.account
	}
	initial := f.openAccepted(in, "initial opening before changed inputs")
	if name == "AfterImmediate" {
		f.exec("spent sentinel fixture could not fire cleanup", "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		f.controlCount(0, "spent sentinel fixture cleanup did not remove its binding")
		f.assertOpenAdvisory(initial.pid, "sentinel", in, "9", true, "spent sentinel fixture did not keep the exact sentinel")
		f.exec("spent sentinel fixture could not defer cleanup again", "SET CONSTRAINTS sync_d_binding_end DEFERRED")
		f.openRejectedTopLevel(in.args(), "D0001", "spent sentinel reopened in the same physical transaction")
		return ""
	}
	switch name {
	case "Operation":
		altered.op = syncDPeerOp
	case "Mode":
		altered.mode = "source"
	case "ModeUnknown":
		// A44 (M1): an unknown mode maps to the inspect need, which the inbound capsule satisfies.
		altered.mode = "x"
	case "Realm":
		altered.realm = f.realm + ".changed"
	case "Agent":
		altered.agent = f.agent + ".changed"
	case "Origin":
		altered.incoming["original_sequence"] = "10"
	case "Expected":
		altered.expected["target_generation"] = syncDOpenSubmitted
	case "Issuer":
		altered.issuer["issuer_id"] = "fixture-other-issuer"
	case "SourceSequence":
		altered.incoming["original_sequence"] = fmt.Sprint(initial.candidate.Int64)
	}
	args := altered.args()
	if name == "IssuerNullness" {
		args[7] = "null"
	}
	if name == "ModeNull" {
		// A44 (M1): an SQL null mode also maps to the inspect need.
		args[2] = nil
	}
	before := f.openHeldAdvisories("changed-input opening initial lock set unavailable")
	f.openRefusedArgs(args, "D0001", "changed inputs on the open physical transaction")
	again := f.openAccepted(in, "unchanged opening after the changed input refusal")
	syncDAssert(f.t, initial == again, "changed-input refusal changed the original opening projection")
	after := f.openHeldAdvisories("changed-input opening final lock set unavailable")
	syncDAssert(f.t, before == after, "changed-input refusal changed the original opening lock set")
	return ""
}

func syncDOpenCleanupLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	switch name {
	case "PreheldSentinel":
		f.physical()
		f.exec("preheld opening fixture could not take its sentinel", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		f.assertOpenAdvisory(f.pid, "sentinel", in, "9", true, "peer could not observe the preheld sentinel")
		f.controlCount(0, "preheld sentinel fixture unexpectedly contained a binding")
		f.openRejectedTopLevel(in.args(), "D0001", "first opening with its sentinel already held")
	case "InitiallyImmediate":
		f.exec("initially immediate fixture could not set the constraint", "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		f.openRejectedTopLevel(in.args(), "D0001", "first opening with immediate cleanup")
	case "LaterSavepoint":
		initial := f.openAccepted(in, "initial opening before later savepoint")
		f.exec("later savepoint creation failed", "SAVEPOINT sync_d_later")
		f.exec("later savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_later")
		f.exec("later savepoint release failed", "RELEASE SAVEPOINT sync_d_later")
		other := newSyncDOpenInput(f.account, f.realm, f.agent, syncDPeerOp, "inbound")
		f.openRefused(other, "D0001", "alternate open after later savepoint")
		again := f.openAccepted(in, "original opening after later savepoint")
		syncDAssert(f.t, again == initial, "later savepoint changed the initial projection")
		syncDAssert(f.t, f.tx.Commit() == nil, "opened transaction could not commit after later savepoint")
	default:
		f.realOpen = true
		return syncDCleanupLeaves(f, name)
	}
	return ""
}

func syncDOpenSavepointLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	f.exec("outer registration savepoint creation failed", "SAVEPOINT sync_d_outer")
	f.openRejectedTopLevel(in.args(), "D0001", "first registration under a savepoint")
	f.exec("first subtransaction refusal could not be unwound", "ROLLBACK TO SAVEPOINT sync_d_outer")
	f.controlCount(0, "first denied subtransaction left a control row")
	if name == "FirstOpenUnderSavepoint" {
		return ""
	}
	f.openRejectedTopLevel(in.args(), "D0001", "registration while the rolled-back-to savepoint remains")
	f.exec("second subtransaction refusal could not be unwound", "ROLLBACK TO SAVEPOINT sync_d_outer")
	f.controlCount(0, "second denied subtransaction left a control row")
	if name == "RollbackToStillOpen" {
		return ""
	}
	f.exec("outer registration savepoint release failed", "RELEASE SAVEPOINT sync_d_outer")
	got := f.openAccepted(in, "first top-level opening after savepoint release")
	f.assertOpenProjection(got, "absent", nil, 0, "first top-level projection after release")
	syncDAssert(f.t, f.tx.Commit() == nil, "first top-level opening after release did not commit")
	return ""
}

func syncDOpenPhaseLeaves(f syncDBindingFixture, name string) string {
	if name == "ExactRepeat" || name == "ObservedClean" {
		in := f.openInput("inbound")
		first := f.openAccepted(in, "initial opening before phase replay")
		f.xid, f.pid = first.xid, first.pid
		phase := "initial"
		if name == "ObservedClean" {
			phase = "observed"
			f.patch("opening replay observed phase seed failed", `{"phase":"observed"}`)
		}
		before := f.phase(phase, "preferences.d.inspect", "binding capsule before repeat in phase")
		again := f.openAccepted(in, "same opening in the seeded phase")
		syncDAssert(f.t, first == again, "repeat in the seeded phase changed the opening projection")
		after := f.phase(phase, "preferences.d.inspect", "binding capsule after repeat in phase")
		syncDAssert(f.t, before == after, "repeat changed the capsule or its phase")
		syncDAssert(f.t, f.tx.Commit() == nil, "clean opening replay phase did not commit")
		return ""
	}
	f.realOpen = true
	return syncDPhaseLeaves(f, name)
}

func syncDOpenReplayClosure(f syncDBindingFixture, name string) string {
	f.realOpen = true
	if name != "ReuseHealthy" && name != "ReuseMissingRefusal" && name != "ReuseWrongPrefix" && name != "ReuseMissingOutbox" {
		return syncDClosureLeaves(f, name)
	}

	in := f.openInput("inbound")
	row := newSyncDOpenRetained(in, syncDOp)
	row.state, row.selfRef = "terminal", true
	f.seedOpenRetained(row, "reuse replay retained index")
	f.seedOpenReceipt(row, "accepted", "applied", "reuse replay existing receipt")
	got := f.openAccepted(in, "opening a retained receipt before reuse")
	f.assertOpenProjection(got, "terminal", row.origin, 0, "reuse opening retained ordinary input")
	f.xid, f.pid = got.xid, got.pid
	members := f.inboundClosure(name, syncDOp)
	err := f.tx.Commit()
	if name == "ReuseHealthy" {
		syncDAssert(f.t, err == nil, "actual opening reuse closure did not commit")
		f.assertClosurePostimage(name, members)
		return "0/1/0/0/0/0/1/2/1/0"
	}
	syncDAssert(f.t, syncTestSQLState(err) == "D0003", "incomplete actual opening reuse committed or returned another SQLSTATE")
	return ""
}

func syncDOpenLedgerLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	got := f.openAccepted(in, "binding before ledger inspection")
	f.xid, f.pid = got.xid, got.pid
	if name == "CapsulePhysicalDiscriminator" {
		f.patch("opened capsule physical discriminator patch failed", fmt.Sprintf(`{"pid":%d}`, f.pid+1))
		f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, "preferences.d.inspect") },
			"D0001", "opened capsule accepted an altered physical discriminator")
		return ""
	}
	var exact bool
	err := f.tx.QueryRowContext(context.Background(), `SELECT count(*)=1 AND coalesce(bool_and(principal=session_user
		AND capability=$2 AND capture_epoch=1 AND revoked_generation=0 AND NOT enabled),false)
		FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'`,
		f.account, fmt.Sprintf("$d/open/%d/%d", got.xid, got.pid)).Scan(&exact)
	syncDAssert(f.t, err == nil && exact, "opened ledger has a different prefix, full XID or backend PID")
	return ""
}

func syncDStaleHeaderLeaf(f syncDBindingFixture, name string) string {
	ctx := context.Background()
	f.bind("inbound")
	prior := f.phase("initial", "preferences.d.inspect", "stale header binding before the probe")
	op, xid, pid := syncDOp, f.xid, f.pid
	switch name {
	case "Xid":
		xid--
	case "PID":
		peer, err := f.db.Conn(ctx)
		syncDAssert(f.t, err == nil, "peer database connection unavailable")
		defer func() { _ = peer.Close() }()
		syncDAssert(f.t, peer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid) == nil && pid != f.pid, "peer backend is unavailable or equals the transaction backend")
	case "Operation":
		op = syncDPeerOp
	}
	f.statement(func() *sql.Row { return f.required(op, xid, pid, "preferences.d.inspect") }, "D0001", "stale transaction header did not return D0001")
	syncDAssert(f.t, f.phase("initial", "preferences.d.inspect", "stale header binding after the probe") == prior, "stale header probe changed the valid binding")
	return ""
}
