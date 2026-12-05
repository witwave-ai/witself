package store

import (
	"strings"
)

// The record of an `absent` or `unavailable` observation, and the frozen basis
// the first observation guards (A82, A83, A85 (3), A90, A93, A94, A103). A
// record is read back only in the shape this routine writes it, else D0003
// whatever the call asks; the same call again is answered from it and changes
// nothing. The repeat reads no basis: `absent`, as `unavailable`, is answered
// from the record over every basis (A103 withdrew A94's rule of `absent` only
// over the absent prior). A test reaches a corrupt capsule by the owner's
// change of it, and says so.

const syncDObserve2RecordNames = `AbsentRepeat UnavailableRepeat AbsentStatusOperation UnavailableStatusOperation AbsentStatusTargetOnly AbsentStatusCollision AbsentCollisionTrue UnavailableCollisionTrue AbsentCollisionString AbsentCollisionMissing UnavailableCollisionNull AbsentOverOperationBasis AbsentOverBaselineBasis AbsentOverNullBasis AbsentOverAbsentExtraKey AbsentOverMissingBasis AbsentOverAbsentExtraKeyCommit AbsentOverMissingBasisCommit UnavailableOverAbsentBasis UnavailableOverNullBasis SourceRecordUnavailable SourceRecordAbsent AbsentOtherAgentCalled AbsentPhaseNumber`

// syncDObserve2RecordLeaves: every leaf first observes for real (`absent`
// without a preference row, `unavailable` with one, or a source collision),
// then the owner changes the binding, then the same call is made again.
func syncDObserve2RecordLeaves(f syncDBindingFixture, name string) {
	purpose, status := "ordinary", "absent"
	switch {
	case strings.HasPrefix(name, "Source"):
		purpose, status = "source", "collision"
		f.observeOpen("source", true, name)
	case strings.HasPrefix(name, "Unavailable"):
		status = "unavailable"
		f.observe2Open(nil, name)
		f.preferenceRow(f.agent, name)
	default:
		f.observe2Open(nil, name)
	}
	f.observeAnswer(f.observeArgs(purpose), status, name+": the first observation was not answered "+status)
	f.expectRecord(purpose, status, name+" first")
	again := f.observeArgs(purpose)
	switch name {
	case "AbsentRepeat", "UnavailableRepeat":
		// A82: no lock (shown by Refused/RepeatAbsent and RepeatUnavailable)
		// and no write: the row keeps its place and its text.
		before := f.bindingRow(name + " before")
		f.observeAnswer(again, status, name+": the same observation again was not answered from the record")
		syncDAssert(f.t, f.bindingRow(name+" after") == before, name+": the repeated observation wrote the binding")
		f.expectRecord(purpose, status, name+" again")
		return
	case "AbsentStatusOperation", "UnavailableStatusOperation", "AbsentStatusTargetOnly":
		// A93: the status `operation` in a record is D0003 until its piece.
		value := map[bool]string{true: `"operation"`, false: `"target_only"`}[strings.HasSuffix(name, "Operation")]
		f.patchPath(name+": record status patch failed", "{observed,status}", value)
		f.observeRefused(again, "D0003", syncDObsRecord, name+": a record status this piece does not write was not refused D0003")
		return
	case "AbsentStatusCollision":
		f.patchPath(name+": record status patch failed", "{observed,status}", `"collision"`)
	case "AbsentCollisionTrue", "UnavailableCollisionTrue":
		f.patchPath(name+": collision patch failed", "{collision}", "true")
	case "AbsentCollisionString":
		f.patchPath(name+": collision patch failed", "{collision}", `"false"`)
	case "AbsentCollisionMissing":
		f.patchRemove(name+": collision removal failed", "{collision}")
	case "UnavailableCollisionNull":
		f.patchPath(name+": collision patch failed", "{collision}", "null")
	case "AbsentOverOperationBasis", "AbsentOverBaselineBasis", "AbsentOverNullBasis":
		// A103: a record `absent` is answered from the record over every
		// basis the first observation's guard admits, as an exact repeat is
		// (a real call writes it over these priors too: Basis/*NoRow,
		// Locks/OperationAbsent, BaselineAbsent, NullBasisAbsent).
		prior := map[string]string{
			"AbsentOverOperationBasis": `{"kind":"operation","operation_id":"` + syncDOpenShapePriorID + `"}`,
			"AbsentOverBaselineBasis":  `{"kind":"baseline"}`,
		}[name]
		if name == "AbsentOverNullBasis" {
			f.patchPath(name+": basis patch failed", "{expected,basis}", "null")
		} else {
			f.patchPath(name+": prior patch failed", "{expected,basis,prior}", prior)
		}
		f.observe2Repeat(again, "absent", name+": an absent record over a basis its writer admits was not answered from the record")
		return
	case "AbsentOverAbsentExtraKey", "AbsentOverAbsentExtraKeyCommit":
		// A103: the repeat reads no basis, so a record `absent` is answered
		// from the record over this prior, which sync_d_open never freezes
		// (an absent prior is exactly {"kind":"absent"}, 0004:437-440); the
		// capsule was changed after the open. Two gatekeepers still refuse
		// it: the first observation's basis-shape guard, before any lock
		// (sync_d_observe's A83/A94 guard; BasisShape/AbsentExtraKey), and at
		// the end the completion trigger's comparison of the capsule with its
		// initial form (0004:625), shown by the Commit leaf: D0003.
		f.patchPath(name+": prior patch failed", "{expected,basis,prior}", `{"kind":"absent","operation_id":"`+syncDOpenShapePriorID+`"}`)
		f.observe2Repeat(again, "absent", name+": an absent record over a prior its writer does not freeze was not answered from the record")
		if name == "AbsentOverAbsentExtraKeyCommit" {
			f.observe2CommitRefused(name + ": a capsule whose prior was changed after the open was not refused D0003 at the end")
		}
		return
	case "AbsentOverMissingBasis", "AbsentOverMissingBasisCommit":
		// A103: as above for a capsule whose basis was removed after the
		// open (sync_d_open freezes a basis for every inbound binding,
		// 0004:421-482). The first observation's basis-shape guard refuses
		// it before any lock (BasisShape/BasisMissing); the completion
		// trigger's comparison with the initial form (0004:625) refuses it at
		// the end, shown by the Commit leaf: D0003.
		f.patchRemove(name+": basis removal failed", "{expected,basis}")
		f.observe2Repeat(again, "absent", name+": an absent record over a capsule without a basis was not answered from the record")
		if name == "AbsentOverMissingBasisCommit" {
			f.observe2CommitRefused(name + ": a capsule whose basis was removed after the open was not refused D0003 at the end")
		}
		return
	case "UnavailableOverAbsentBasis", "UnavailableOverNullBasis":
		// `unavailable` is written over every basis (a present target).
		if name == "UnavailableOverNullBasis" {
			f.patchPath(name+": basis patch failed", "{expected,basis}", "null")
		}
		f.observeAnswer(again, "unavailable", name+": an unavailable record over a basis its writer admits was not answered from the record")
		return
	case "SourceRecordUnavailable", "SourceRecordAbsent":
		// A93: a source binding records no status but collision; with the
		// frozen bit false the collision check alone would pass.
		f.patchPath(name+": record status patch failed", "{observed,status}", map[string]string{
			"SourceRecordUnavailable": `"unavailable"`, "SourceRecordAbsent": `"absent"`}[name])
		f.patchPath(name+": collision patch failed", "{collision}", "false")
		f.observeRefused(again, "D0003", syncDObsOutside, name+": a source binding's record of another status than collision was not refused D0003")
		return
	case "AbsentOtherAgentCalled":
		// A82: another target after an observe is the caller's, decided
		// before the record is read.
		again.agent = f.agent + ".other"
		f.observeRefused(again, "D0001", syncDObsNotOpened, name+": another target after an absent observation was not refused D0001")
		return
	case "AbsentPhaseNumber":
		// The sheet's leaf: a phase that is not a string is refused D0003 by
		// sync_d_require (0004:201-202), before this routine reads it.
		f.patchPath(name+": phase patch failed", "{phase}", "5")
		f.observeRefused(again, "D0003", "sync admission binding integrity", name+": a phase that is not a string was not refused D0003 upstream")
		return
	default:
		f.t.Fatal("unknown observe2 record leaf: " + name)
	}
	f.observeRefused(again, "D0003", syncDObsNoCollision, name+": a record over a capsule whose frozen collision bit says otherwise was not refused D0003")
}

// syncDObserve2BasisShapeCase is one change of the frozen basis of a binding
// that froze no collision. An empty value removes the member; an empty
// message means the call must answer `want` (a collision binding, which does
// not read the basis).
type syncDObserve2BasisShapeCase struct {
	name, path, value, message, want string
	row, collision                   bool
}

var syncDObserve2BasisShapeCases = []syncDObserve2BasisShapeCase{
	{name: "ExpectedMissing", path: "{expected}", message: syncDObsBasis},
	{name: "ExpectedString", path: "{expected}", value: `"x"`, message: syncDObsBasis},
	{name: "ExpectedArray", path: "{expected}", value: `[]`, message: syncDObsBasis},
	{name: "BasisMissing", path: "{expected,basis}", message: syncDObsBasis},
	{name: "BasisString", path: "{expected,basis}", value: `"absent"`, message: syncDObsBasis},
	{name: "BasisNumber", path: "{expected,basis}", value: `0`, message: syncDObsBasis},
	{name: "BasisArray", path: "{expected,basis}", value: `[{"kind":"absent"}]`, message: syncDObsBasis},
	{name: "BasisFalse", path: "{expected,basis}", value: `false`, message: syncDObsBasis},
	{name: "PriorMissing", path: "{expected,basis,prior}", message: syncDObsBasis},
	{name: "PriorString", path: "{expected,basis,prior}", value: `"absent"`, message: syncDObsBasis},
	{name: "PriorNull", path: "{expected,basis,prior}", value: `null`, message: syncDObsBasis},
	{name: "KindMissing", path: "{expected,basis,prior,kind}", message: syncDObsBasis},
	{name: "KindNull", path: "{expected,basis,prior,kind}", value: `null`, message: syncDObsBasis},
	{name: "KindNumber", path: "{expected,basis,prior,kind}", value: `5`, message: syncDObsBasis},
	{name: "KindDeleted", path: "{expected,basis,prior,kind}", value: `"deleted"`, message: syncDObsBasis},
	{name: "KindUpper", path: "{expected,basis,prior,kind}", value: `"Absent"`, message: syncDObsBasis},
	{name: "KindDeletedRow", path: "{expected,basis,prior,kind}", value: `"deleted"`, message: syncDObsBasis, row: true},
	{name: "AbsentExtraKey", path: "{expected,basis,prior,operation_id}", value: `"` + syncDOpenShapePriorID + `"`, message: syncDObsBasis},
	{name: "AbsentExtraKeyRow", path: "{expected,basis,prior,operation_id}", value: `"` + syncDOpenShapePriorID + `"`, message: syncDObsBasis, row: true},
	// A collision binding does not read the basis (the first piece's arm is
	// unchanged).
	{name: "CollisionIgnoresBasis", path: "{expected,basis}", value: `"absent"`, want: "collision", collision: true},
}

func syncDObserve2BasisShapeNames() string {
	names := make([]string, 0, len(syncDObserve2BasisShapeCases))
	for _, c := range syncDObserve2BasisShapeCases {
		names = append(names, c.name)
	}
	return strings.Join(names, " ")
}

// syncDObserve2BasisShapeLeaves: A83. The frozen basis an ordinary observation
// that is no collision reads is refused D0003 in any shape its writer does not
// write, before any lock and whatever the preference row (the kinds it writes
// are answered by the Basis group's real openings).
func syncDObserve2BasisShapeLeaves(f syncDBindingFixture, name string) {
	var tc syncDObserve2BasisShapeCase
	for _, c := range syncDObserve2BasisShapeCases {
		if c.name == name {
			tc = c
		}
	}
	syncDAssert(f.t, tc.name == name, "unknown observe2 basis shape leaf: "+name)
	if tc.collision {
		f.observeOpen("inbound", true, name)
	} else {
		f.observe2Open(nil, name)
	}
	if tc.row {
		f.preferenceRow(f.agent, name)
	}
	if tc.value == "" {
		f.patchRemove(name+": basis member removal failed", tc.path)
	} else {
		f.patchPath(name+": basis member patch failed", tc.path, tc.value)
	}
	if tc.message == "" {
		f.observeAnswer(f.observeArgs("ordinary"), tc.want, name+": a basis its writer writes was not answered "+tc.want)
		f.expectRecord("ordinary", tc.want, name)
		return
	}
	f.observeRefused(f.observeArgs("ordinary"), "D0003", tc.message, name+": a basis outside its writer's shape was not refused D0003")
}
