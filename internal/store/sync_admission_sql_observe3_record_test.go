package store

import (
	"context"
	"fmt"
	"strings"
)

// The record of a `target_only` observation (A82, A85 (3), A90, A96): answered
// again from the record with no lock and no write; read back only in the shape
// this routine writes it, else D0003 whatever the call asks; one purpose per
// binding; and the entries after the observation (A70). A leaf that reaches a
// record its writer cannot have written changes the binding by a direct write
// and says so.

const syncDObserve3RepeatNames = `Absent Collision Terminal`

// syncDObserve3RepeatLeaves: the same call again is answered from the record;
// the binding's row keeps its physical place and its text (a write of it, even
// of the same value, moves it), and the reads' records stay as they were. The
// two-session leaves Refused/Repeat* show that no lock is taken.
func syncDObserve3RepeatLeaves(f syncDBindingFixture, name string) {
	row := map[string]string{"Absent": "Absent", "Collision": "Collision", "Terminal": "TerminalMiss"}[name]
	syncDAssert(f.t, row != "", "unknown observe3 repeat leaf: "+name)
	f.observe3Open(row, name)
	want := map[bool]string{true: "collision", false: "target_only"}[name == "Collision"]
	f.observeAnswer(f.observeArgs("target_only"), want, name+": the first target_only observation was not answered "+want)
	f.expectRecord("target_only", want, name+" first")
	before := f.bindingRow(name + " before")
	f.observeAnswer(f.observeArgs("target_only"), want, name+": the same target_only observation again was not answered from the record")
	syncDAssert(f.t, f.bindingRow(name+" after") == before, name+": the repeated target_only observation wrote the binding")
	f.expectRecord("target_only", want, name+" again")
	if name == "Terminal" {
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" reads after the repeat")
	}
}

const syncDObserve3RecordNames = `SourceStatusTargetOnly SourcePurposeTargetOnly LegacyRecordTargetOnly SourceOnlyRecordTargetOnly TerminalUnreadRecordTargetOnly TerminalHitRecordTargetOnly TerminalMissRemoved TerminalRecordOrdinary TargetOnlyStatusAbsent TargetOnlyStatusUnavailable TargetOnlyStatusOperation OrdinaryStatusTargetOnly TerminalStatusOperation TerminalStatusCollision TargetOnlyCollisionTrue CollisionRecordCollisionFalse TerminalCollisionTrue TerminalCollisionString TerminalCollisionTrueRepeat TargetOnlyRecordOtherRealm TargetOnlyDispositionCorrupt TargetOnlyDispositionMissing LegacyMissRecordTargetOnly`

// syncDObserve3RecordOf is a record of the leaf's opened target with the phase
// observed, as a direct write puts it.
func syncDObserve3RecordOf(f syncDBindingFixture, purpose, status string) string {
	return fmt.Sprintf(`{"phase":"observed","observed":{"realm":%q,"agent":%q,"purpose":%q,"status":%q}}`,
		f.realm, f.agent, purpose, status)
}

// syncDObserve3RecordLeaves: every leaf opens a real binding and, where its
// name says the record was observed, observes for real; then a direct write
// changes the binding, and the call is refused D0003 with the check's own
// message: the record or the capsule is not of its writer's shape.
func syncDObserve3RecordLeaves(f syncDBindingFixture, name string) {
	observed := func(row, purpose, status string) {
		f.observe3Open(row, name)
		f.observeAnswer(f.observeArgs(purpose), status, name+": the real observation before the write was not answered "+status)
		f.expectRecord(purpose, status, name+" observed")
	}
	call, message := "target_only", ""
	switch name {
	case "SourceStatusTargetOnly", "SourcePurposeTargetOnly":
		// A source binding records the purpose source and the status
		// collision only: a target_only status is not one its record pairs
		// with that purpose; a target_only purpose is not its mode's.
		observed("SourceCollision", "source", "collision")
		call = "source"
		if name == "SourceStatusTargetOnly" {
			f.patchPath(name+": record status patch failed", "{observed,status}", `"target_only"`)
			message = syncDObsRecord
		} else {
			f.patchPath(name+": record purpose patch failed", "{observed,purpose}", `"target_only"`)
			message = syncDObsOutside
		}
	case "LegacyRecordTargetOnly", "SourceOnlyRecordTargetOnly", "TerminalUnreadRecordTargetOnly", "TerminalHitRecordTargetOnly":
		// A target_only record over a binding that cannot have produced it
		// (A96): a disposition other than absent or terminal, or a terminal
		// binding without a recorded miss. The record is read against its
		// writer before the call's refusal by disposition.
		row := strings.TrimSuffix(name, "RecordTargetOnly")
		f.observe3Open(row, name)
		f.patch(name+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		message = syncDObsOutsideDisp
	case "TerminalMissRemoved":
		// The terminal arm observed; the direct write removes the recorded
		// miss the record was made over.
		observed("TerminalMiss", "target_only", "target_only")
		f.patchRemove(name+": recorded miss removal failed", "{read_miss}")
		message = syncDObsOutsideDisp
	case "TerminalRecordOrdinary":
		// An ordinary record is made over the disposition absent only (A87).
		f.observe3Open("TerminalMiss", name)
		f.patch(name+": record patch failed", syncDObserve3RecordOf(f, "ordinary", "unavailable"))
		message = syncDObsOutsideDisp
	case "TargetOnlyStatusAbsent", "TargetOnlyStatusUnavailable", "TargetOnlyStatusOperation":
		// The purpose target_only records target_only or collision; the
		// status operation stays D0003 until its piece (A93).
		observed("Absent", "target_only", "target_only")
		status := strings.ToLower(strings.TrimPrefix(name, "TargetOnlyStatus"))
		f.patchPath(name+": record status patch failed", "{observed,status}", fmt.Sprintf("%q", status))
		message = syncDObsRecord
	case "OrdinaryStatusTargetOnly":
		observed("Absent", "ordinary", "absent")
		f.patchPath(name+": record status patch failed", "{observed,status}", `"target_only"`)
		call, message = "ordinary", syncDObsRecord
	case "TerminalStatusOperation":
		observed("TerminalMiss", "target_only", "target_only")
		f.patchPath(name+": record status patch failed", "{observed,status}", `"operation"`)
		message = syncDObsRecord
	case "TerminalStatusCollision", "TargetOnlyCollisionTrue", "CollisionRecordCollisionFalse":
		// A90, A93: collision is recorded exactly over a frozen collision.
		switch name {
		case "TerminalStatusCollision":
			observed("TerminalMiss", "target_only", "target_only")
			f.patchPath(name+": record status patch failed", "{observed,status}", `"collision"`)
		case "TargetOnlyCollisionTrue":
			observed("Absent", "target_only", "target_only")
			f.patchPath(name+": collision patch failed", "{collision}", "true")
		default:
			observed("Collision", "target_only", "collision")
			f.patchPath(name+": collision patch failed", "{collision}", "false")
		}
		message = syncDObsNoCollision
	case "TerminalCollisionTrue", "TerminalCollisionString", "TerminalCollisionTrueRepeat":
		// A83: a terminal binding's frozen bit is false (0004:549-565); the
		// terminal arm reads it before the record and before any lock.
		if name == "TerminalCollisionTrueRepeat" {
			observed("TerminalMiss", "target_only", "target_only")
		} else {
			f.observe3Open("TerminalMiss", name)
		}
		f.patchPath(name+": collision patch failed", "{collision}", map[bool]string{true: `"false"`, false: "true"}[name == "TerminalCollisionString"])
		message = syncDObsCollision
	case "TargetOnlyRecordOtherRealm":
		observed("Absent", "target_only", "target_only")
		f.patchPath(name+": record realm patch failed", "{observed,realm}", `"other-target"`)
		message = syncDObsOutside
	case "TargetOnlyDispositionCorrupt", "TargetOnlyDispositionMissing":
		// A87 for the purpose target_only: the disposition is read back only
		// as sync_d_open writes it for an inbound binding.
		f.observe3Open("Absent", name)
		if name == "TargetOnlyDispositionMissing" {
			f.patchRemove(name+": disposition removal failed", "{disposition}")
		} else {
			f.patchPath(name+": disposition patch failed", "{disposition}", `"foreign"`)
		}
		message = syncDObsDisposition
	case "LegacyMissRecordTargetOnly":
		// A legacy binding with a miss of the reuse read's shape and a
		// target_only record, both by a direct write: only a terminal
		// binding's miss admits that record.
		f.observe3Open("Legacy", name)
		f.patch(name+": recorded miss patch failed", `{"read_miss":`+syncDReuseReadMiss+`}`)
		f.patch(name+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		message = syncDObsOutsideDisp
	default:
		f.t.Fatal("unknown observe3 record leaf: " + name)
	}
	f.observeRefused(f.observeArgs(call), "D0003", message, name+": a binding its writers cannot have written was not refused D0003 with the check's message")
}

const syncDObserve3PurposeNames = `AfterOrdinaryTargetOnly AfterOrdinaryCollisionTargetOnly AfterTargetOnlyOrdinary AfterTargetOnlyCollisionOrdinary AfterTerminalTargetOnlyOrdinary AfterTargetOnlySource`

// syncDObserve3PurposeLeaves (A82, A96): one purpose per binding. After a real
// observation with one purpose, the other is refused D0001 and the record stays
// the first one's; the two-session leaves Refused/After* show the order.
func syncDObserve3PurposeLeaves(f syncDBindingFixture, name string) {
	type step struct{ row, first, status, second, message string }
	s := map[string]step{
		"AfterOrdinaryTargetOnly":          {"Absent", "ordinary", "absent", "target_only", syncDObsPurposeTaken},
		"AfterOrdinaryCollisionTargetOnly": {"Collision", "ordinary", "collision", "target_only", syncDObsPurposeTaken},
		"AfterTargetOnlyOrdinary":          {"Absent", "target_only", "target_only", "ordinary", syncDObsPurposeTaken},
		"AfterTargetOnlyCollisionOrdinary": {"Collision", "target_only", "collision", "ordinary", syncDObsPurposeTaken},
		"AfterTerminalTargetOnlyOrdinary":  {"TerminalMiss", "target_only", "target_only", "ordinary", syncDObsNotNew},
		"AfterTargetOnlySource":            {"Absent", "target_only", "target_only", "source", syncDObsMismatchIn},
	}[name]
	syncDAssert(f.t, s.row != "", "unknown observe3 purpose leaf: "+name)
	f.observe3Open(s.row, name)
	f.observeAnswer(f.observeArgs(s.first), s.status, name+": the first observation was not answered "+s.status)
	f.observeRefused(f.observeArgs(s.second), "D0001", s.message, name+": the binding's other purpose after an observation was not refused D0001")
	f.expectRecord(s.first, s.status, name+" after the refusal")
}

const syncDObserve3EntryNames = `ContextAfterAbsent ContextAfterTerminal ReadAfterAbsent ReadAfterTerminal ReuseReadAfterAbsent ReuseReadAfterTerminal HistoryAfterAbsent HistoryAfterTerminal IssueAfterAbsent IssueAfterTerminal IssueAfterTerminalWithoutReuse EndAfterAbsent EndAfterCollision EndAfterTerminal`

// syncDObserve3EntryLeaves (A70): after a target_only observation the binding
// is in phase observed; the context, both reads and the historical verifier
// lookup are entries of the first phase and refuse it D0001; the issuance
// lookup answers, with the right of the binding's arm. The completion trigger,
// made immediate, accepts the binding and removes its control row.
func syncDObserve3EntryLeaves(f syncDBindingFixture, name string) {
	terminal := strings.Contains(name, "Terminal")
	row := map[bool]string{true: "TerminalMiss", false: "Absent"}[terminal]
	if strings.HasSuffix(name, "Collision") {
		row = "Collision"
	}
	f.observe3Open(row, name)
	if !terminal {
		// The terminal arm's verifier row is the reuse fixture's.
		f.verifierSeed(name+": verifier row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierKey, false)
	}
	want := map[bool]string{true: "collision", false: "target_only"}[row == "Collision"]
	f.observeAnswer(f.observeArgs("target_only"), want, name+": the observation before the entry was not answered "+want)
	var issuer string
	err := f.tx.QueryRowContext(context.Background(), `SELECT (manifest_version::jsonb->'issuer')::text FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&issuer)
	syncDAssert(f.t, err == nil && issuer != "", name+": the bound issuer could not be read")
	fatal := name + ": the entry after a target_only observation was not answered as its phase says"
	switch {
	case strings.HasPrefix(name, "ContextAfter"):
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
			f.account, syncDOp, f.xid, f.pid, f.realm, f.agent)
	case strings.HasPrefix(name, "ReadAfter"):
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
	case strings.HasPrefix(name, "ReuseReadAfter"):
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))",
			f.account, syncDOp, f.xid, f.pid, syncDReuseMissing)
	case strings.HasPrefix(name, "HistoryAfter"):
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_verifier($1,decode($2,'hex'),$3,$4,'history',$5::jsonb)",
			f.account, syncDOp, f.xid, f.pid, issuer)
	case name == "IssueAfterTerminalWithoutReuse":
		// The issuance lookup of a terminal binding with a recorded miss
		// needs the right reuse (sync_d_verifier's dispatch, unchanged).
		f.capability("preferences.d.reuse")
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_verifier($1,decode($2,'hex'),$3,$4,'issue',$5::jsonb)",
			f.account, syncDOp, f.xid, f.pid, issuer)
	case strings.HasPrefix(name, "IssueAfter"):
		f.verifierExpect("issue", issuer, "1:true/"+syncDVerifierKey+"/2026-01-01 00:00:00/-", fatal)
	default: // EndAfter*
		_, err := f.tx.ExecContext(context.Background(), "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		syncDAssert(f.t, err == nil, name+": the completion trigger refused a binding that observed "+want)
		f.controlCount(0, name+": the completion trigger did not remove the binding that observed "+want)
		return
	}
	f.expectRecord("target_only", want, name+" after the entry")
}
