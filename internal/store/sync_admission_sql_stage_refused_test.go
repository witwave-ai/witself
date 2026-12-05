package store

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// The refusals of sync_d_stage before its first lock, in A105's order (S1 to
// S11): the rights and their order, the mode, the disposition, the target,
// the phase, the record read back as sync_d_observe writes it, the frozen
// basis, the expected prior, the shapes and the projections against the
// binding. After each one nothing of the seven relations is written, the
// counter is the seeded one and the binding's row is as it was.

const (
	syncDStgOpened    = "observed"
	syncDStgCorrupt   = "sync admission capsule disposition corrupt"
	syncDStgRecord    = "sync admission capsule observed corrupt"
	syncDStgOutside   = "sync admission capsule observed outside opening"
	syncDStgCollision = "sync admission capsule observed without collision"
	syncDStgBasisBad  = "sync admission capsule basis corrupt"
)

// stageRefusedObserved is stageRefusedClean on an observed binding: the
// phase is observed after the refusal too.
func (f syncDBindingFixture) stageRefusedObserved(a syncDStageArgs, state, message, fatal string) {
	f.t.Helper()
	f.stageRefusedClean(a, true, state, message, fatal)
	c := f.capsule(fatal + " phase")
	syncDAssert(f.t, string(c["phase"]) == `"`+syncDStgOpened+`"`, f.text(fatal+": the binding is no longer observed after the refusal"))
}

const syncDStageRightsNames = `InspectOff NewOff InspectBeforeDisposition DispositionBeforeNew NewBeforeTarget NewBeforePhase
	TargetBeforePhase ReuseAndSourceOff SourceBinding Unbound OtherPhysicalTx OtherBackend`

func syncDStageRightsLeaves(f syncDBindingFixture, name string) {
	if name == "SourceBinding" {
		// A source binding is refused by sync_d_require with inspect, which
		// requires the mode inbound (0004:185): S1, before the mode test S2.
		in := f.observeOpen("source", false, name)
		f.stageCounter(syncDStgPriorCount, name)
		f.stageRefusedClean(f.stageArgs(in), true, "D0001", syncDStgDenied, name+": a source binding was not refused by the right inspect")
		return
	}
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	message := syncDStgDenied
	switch name {
	case "InspectOff":
		f.capability("preferences.d.inspect")
	case "NewOff":
		f.capability("preferences.d.new")
	case "InspectBeforeDisposition":
		f.capability("preferences.d.inspect")
		f.patch(name+": disposition patch failed", `{"disposition":"terminal"}`)
	case "DispositionBeforeNew":
		f.capability("preferences.d.new")
		f.patch(name+": disposition patch failed", `{"disposition":"terminal"}`)
		message = syncDStgNotNew
	case "NewBeforeTarget":
		f.capability("preferences.d.new")
		a.agent = f.agent + ".other"
	case "NewBeforePhase":
		f.capability("preferences.d.new")
		f.patch(name+": phase patch failed", `{"phase":"staged"}`)
	case "TargetBeforePhase":
		a.realm = f.realm + ".other"
		f.patch(name+": phase patch failed", `{"phase":"initial"}`)
		message = syncDStgNotOpened
	case "ReuseAndSourceOff":
		// The rights the stage does not use do not gate it.
		f.capability("preferences.d.reuse")
		f.capability("preferences.d.source")
		f.stageAccepted(a, name+": the stage without the rights reuse and source")
		return
	case "Unbound":
		f.exec(name+": binding removal failed", `DELETE FROM sync_writer_capabilities
			WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account)
		f.stageRefusedUnbound(a, name)
		return
	case "OtherPhysicalTx":
		a.xid++
	case "OtherBackend":
		a.pid++
	default:
		f.t.Fatal("unknown stage rights leaf: " + name)
	}
	f.stageRefusedClean(a, true, "D0001", message, name+": the refusal is not the expected one")
}

// stageRefusedUnbound: without a binding row the call is refused by
// sync_d_require (0004:183-186) and nothing is written.
func (f syncDBindingFixture) stageRefusedUnbound(a syncDStageArgs, name string) {
	f.t.Helper()
	f.exec(name+": probe savepoint failed", "SAVEPOINT sync_d_stage_probe")
	_, _, err := f.stageRows(a)
	code, text := syncDObserveError(err)
	syncDAssert(f.t, code == "D0001" && text == syncDStgDenied, name+": an unbound call was not refused by sync_d_require")
	f.exec(name+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_stage_probe")
	f.stageUnwritten(true, name)
}

const syncDStageDispositionNames = `Terminal Legacy SourceOnly Missing NullValue Unknown NotString`

// syncDStageDispositionLeaves (A105): the disposition is read as
// sync_d_observe reads it, D0003 outside the four values an inbound binding
// is opened with; a stage is made for a new operation, so any other value is
// D0001. A real binding of another disposition is refused by sync_d_observe
// before it can be observed (Observe/Refused), so the owner writes it.
func syncDStageDispositionLeaves(f syncDBindingFixture, name string) {
	in := f.stageReady(nil, name)
	state, message := "D0003", syncDStgCorrupt
	switch name {
	case "Terminal", "Legacy":
		f.patch(name+": disposition patch failed", `{"disposition":"`+strings.ToLower(name)+`"}`)
		state, message = "D0001", syncDStgNotNew
	case "SourceOnly":
		f.patch(name+": disposition patch failed", `{"disposition":"source_only"}`)
		state, message = "D0001", syncDStgNotNew
	case "Missing":
		f.patchRemove(name+": disposition removal failed", "{disposition}")
	case "NullValue":
		f.patch(name+": disposition patch failed", `{"disposition":null}`)
	case "Unknown":
		f.patch(name+": disposition patch failed", `{"disposition":"new"}`)
	case "NotString":
		f.patch(name+": disposition patch failed", `{"disposition":["absent"]}`)
	default:
		f.t.Fatal("unknown stage disposition leaf: " + name)
	}
	f.stageRefusedObserved(f.stageArgs(in), state, message, name+": the disposition refusal is not the expected one")
}

const syncDStageTargetNames = `OtherAgent OtherRealm OtherRealmAndAgent NullAgent NullRealm OpenedAgentOtherRealm
	OtherLiveAgentWithItsTouch`

// syncDStageTargetLeaves (the contract's M64): T is the opened target, else
// D0001 before the phase and before any lock.
func syncDStageTargetLeaves(f syncDBindingFixture, name string) {
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	switch name {
	case "OtherAgent":
		a.agent = f.agent + ".other"
	case "OtherRealm":
		a.realm = f.realm + ".other"
	case "OtherRealmAndAgent":
		a.realm, a.agent = f.realm+".other", f.agent+".other"
	case "NullAgent":
		a.agent = nil
	case "NullRealm":
		a.realm = nil
	case "OpenedAgentOtherRealm":
		// A live realm of the same account that does not hold the agent.
		f.observeToggleOriginal(false, name+": original right off failed")
		f.exec(name+": second realm failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".second", f.account)
		f.observeToggleOriginal(true, name+": original right on failed")
		a.realm = f.realm + ".second"
	case "OtherLiveAgentWithItsTouch":
		// The contract's M64: the same opened operation and account, a live
		// agent of the opened realm, and a touch that names it; only the
		// locked target differs from the opened one.
		f.observeToggleOriginal(false, name+": original right off failed")
		f.exec(name+": second agent failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", f.agent+".second", f.realm)
		f.observeToggleOriginal(true, name+": original right on failed")
		a.agent = f.agent + ".second"
		touch := f.stageTouch()
		touch["agent_id"] = a.agent
		a.touch = touch
	default:
		f.t.Fatal("unknown stage target leaf: " + name)
	}
	f.stageRefusedObserved(a, "D0001", syncDStgNotOpened, name+": a target other than the opened one was not refused")
}

const syncDStagePhaseNames = `Initial Reserved Done Staged Unknown NotString StagedAgainSame StagedAgainOther StagedAgainWithoutNew`

// syncDStagePhaseLeaves (A102 G5, A104): only an observed binding is staged;
// staged is a second mutation (D0003) and there is no repeat path. A phase
// outside the five names is refused by sync_d_require (0004:200-202) before
// this routine reads it: the routine's own test of a phase that is not a
// string cannot be reached (A84).
func syncDStagePhaseLeaves(f syncDBindingFixture, name string) {
	if name == "Initial" {
		in := f.observe2Open(nil, name)
		f.stageCounter(syncDStgPriorCount, name)
		f.stageRefusedClean(f.stageArgs(in), true, "D0001", syncDStgNotObserved, name+": an initial binding was not refused")
		return
	}
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	switch name {
	case "Reserved", "Done":
		f.patch(name+": phase patch failed", `{"phase":"`+strings.ToLower(name)+`"}`)
		f.stageRefusedClean(a, true, "D0001", syncDStgNotObserved, name+": a binding past the stage was not refused")
	case "Staged":
		f.patch(name+": phase patch failed", `{"phase":"staged"}`)
		f.stageRefusedClean(a, true, "D0003", syncDStgRepeated, name+": a staged binding was not refused as a repeated stage")
	case "Unknown":
		f.patch(name+": phase patch failed", `{"phase":"closed"}`)
		f.stageRefusedClean(a, true, "D0003", syncDStgIntegrity, name+": an unknown phase was not refused by sync_d_require")
	case "NotString":
		f.patch(name+": phase patch failed", `{"phase":["observed"]}`)
		f.stageRefusedClean(a, true, "D0003", syncDStgIntegrity, name+": a phase that is not a string was not refused by sync_d_require")
	case "StagedAgainSame", "StagedAgainOther", "StagedAgainWithoutNew":
		f.stageAccepted(a, name+": the first stage")
		message, state := syncDStgRepeated, "D0003"
		switch name {
		case "StagedAgainOther":
			a.document = `{"schema":"other"}`
			a.input = bytes.Repeat([]byte{0x01}, 32)
		case "StagedAgainWithoutNew":
			// A105: the right new is required before the phase is read.
			f.capability("preferences.d.new")
			message, state = syncDStgDenied, "D0001"
		}
		f.stageRefused(a, state, message, name+": the second stage was not refused as expected")
		c := f.capsule(name + " after")
		syncDAssert(f.t, string(c["phase"]) == `"staged"`, name+": the refused second stage changed the phase")
	default:
		f.t.Fatal("unknown stage phase leaf: " + name)
	}
}

const syncDStageObservationNames = `Unavailable Collision TargetOnly TargetOnlyCollision RecordMissing RecordNotObject
	RecordMissingKey RecordExtraKey RecordStatusNotString RecordStatusOperation RecordStatusUnknown RecordPurposeUnknown
	RecordTargetOnlyOrdinary RecordTargetOnlyAbsent RecordPurposeSource RecordOtherRealm RecordOtherAgent
	RecordCollisionNotFrozen RecordAbsentOverCollision RecordCollisionNotBoolean`

// syncDStageObservationLeaves (A105): the record is read back as its writer
// writes it; a record that writer cannot have written is D0003, a
// well-formed record other than the ordinary `absent` is D0001.
func syncDStageObservationLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "Unavailable":
		in := f.observe2Open(nil, name)
		f.preferenceRow(f.agent, name)
		f.observeAnswer(f.observeArgs("ordinary"), "unavailable", name+": the observation was not answered unavailable")
		f.stageCounter(syncDStgPriorCount, name)
		f.stageRefused(f.stageArgs(in), "D0001", syncDStgNotAbsent, name+": an unavailable observation was not refused")
		return
	case "Collision":
		in := f.observeOpen("inbound", true, name)
		f.observeCollision(f.observeArgs("ordinary"), name+": the observation was not answered collision")
		f.stageCounter(syncDStgPriorCount, name)
		f.stageRefused(f.stageArgs(in), "D0001", syncDStgNotAbsent, name+": a collision observation was not refused")
		return
	}
	in := f.stageReady(nil, name)
	state, message := "D0003", syncDStgRecord
	record := func(purpose, status string) {
		f.patch(name+": record patch failed", syncDObserve2RecordOf(f, purpose, status))
	}
	switch name {
	case "TargetOnly":
		record("target_only", "target_only")
		state, message = "D0001", syncDStgNotAbsent
	case "TargetOnlyCollision":
		record("target_only", "collision")
		f.patchPath(name+": collision patch failed", "{collision}", "true")
		state, message = "D0001", syncDStgNotAbsent
	case "RecordMissing":
		f.patchRemove(name+": record removal failed", "{observed}")
	case "RecordNotObject":
		f.patch(name+": record patch failed", `{"observed":"absent"}`)
	case "RecordMissingKey":
		f.patchRemove(name+": record key removal failed", "{observed,purpose}")
	case "RecordExtraKey":
		f.patchPath(name+": record key patch failed", "{observed,document}", syncDStgDocument)
	case "RecordStatusNotString":
		f.patchPath(name+": record status patch failed", "{observed,status}", `["absent"]`)
	case "RecordStatusOperation":
		// A93, A105: `operation` is not of this lane's vocabulary.
		record("ordinary", "operation")
	case "RecordStatusUnknown":
		record("ordinary", "present")
	case "RecordPurposeUnknown":
		record("other", "absent")
	case "RecordTargetOnlyOrdinary":
		record("ordinary", "target_only")
	case "RecordTargetOnlyAbsent":
		record("target_only", "absent")
	case "RecordPurposeSource":
		record("source", "absent")
		message = syncDStgOutside
	case "RecordOtherRealm":
		f.patchPath(name+": record realm patch failed", "{observed,realm}", `"`+f.realm+`.other"`)
		message = syncDStgOutside
	case "RecordOtherAgent":
		f.patchPath(name+": record agent patch failed", "{observed,agent}", `"`+f.agent+`.other"`)
		message = syncDStgOutside
	case "RecordCollisionNotFrozen":
		record("ordinary", "collision")
		message = syncDStgCollision
	case "RecordAbsentOverCollision":
		f.patchPath(name+": collision patch failed", "{collision}", "true")
		message = syncDStgCollision
	case "RecordCollisionNotBoolean":
		f.patchPath(name+": collision patch failed", "{collision}", `"false"`)
		message = syncDStgCollision
	default:
		f.t.Fatal("unknown stage observation leaf: " + name)
	}
	f.stageRefusedObserved(f.stageArgs(in), state, message, name+": the record refusal is not the expected one")
}

// syncDStageBasisNames: every frozen basis sync_d_open writes for an inbound
// binding other than the absent prior with no dependency, each observed
// `absent` by the real routine (A103); then the bases no writer writes, the
// effective I, and the expected prior.
func syncDStageBasisNames() string {
	var names []string
	for _, s := range syncDObserve2Shapes {
		if s.name != "Absent" {
			names = append(names, "Absent"+s.name)
		}
	}
	names = append(names, "BasisMissing", "PriorKindNotString", "PriorKindUnknown", "AbsentPriorExtraKey",
		"DependenciesNotArray", "EffectiveNotObject", "EffectiveNotIncoming", "ExpectedPrior", "ExpectedPriorEmpty")
	return strings.Join(names, " ")
}

func syncDStageBasisLeaves(f syncDBindingFixture, name string) {
	for _, s := range syncDObserve2Shapes {
		if name == "Absent"+s.name {
			in := f.stageReady(s.set, name)
			f.stageRefusedObserved(f.stageArgs(in), "D0001", syncDStgBasis, name+": an absent record over another basis was not refused")
			return
		}
	}
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	state, message := "D0003", syncDStgBasisBad
	switch name {
	case "BasisMissing":
		f.patchRemove(name+": basis removal failed", "{expected,basis}")
	case "PriorKindNotString":
		f.patchPath(name+": basis patch failed", "{expected,basis,prior,kind}", "1")
	case "PriorKindUnknown":
		f.patchPath(name+": basis patch failed", "{expected,basis,prior,kind}", `"deleted"`)
	case "AbsentPriorExtraKey":
		f.patchPath(name+": basis patch failed", "{expected,basis,prior}", `{"kind":"absent","operation_id":null}`)
	case "DependenciesNotArray":
		f.patchPath(name+": basis patch failed", "{expected,basis,dependencies}", `{}`)
	case "EffectiveNotObject":
		f.patchPath(name+": effective patch failed", "{effective}", `"incoming"`)
		message = syncDStgEffective
	case "EffectiveNotIncoming":
		f.patchPath(name+": effective patch failed", "{effective,original_sequence}", `"7"`)
		message = syncDStgEffective
	case "ExpectedPrior":
		a.expectedPrior = bytes.Repeat([]byte{0x10}, 16)
		state, message = "D0001", syncDStgPrior
	case "ExpectedPriorEmpty":
		a.expectedPrior = []byte{}
		state, message = "D0001", syncDStgPrior
	default:
		f.t.Fatal("unknown stage basis leaf: " + name)
	}
	f.stageRefusedObserved(a, state, message, name+": the basis refusal is not the expected one")
}

// syncDStageShape is one change of the default arguments that the ABI
// dictionary's shapes refuse (D0003, SPEC3:694, :706).
type syncDStageShape struct {
	name string
	set  func(f syncDBindingFixture, a *syncDStageArgs)
}

func syncDStageOriginal(key string, value any) func(syncDBindingFixture, *syncDStageArgs) {
	return func(_ syncDBindingFixture, a *syncDStageArgs) {
		original := syncDOpenObject{}
		for k, v := range a.original.(syncDOpenObject) {
			original[k] = v
		}
		if value == nil {
			delete(original, key)
		} else {
			original[key] = value
		}
		a.original = original
	}
}

func syncDStageTouch(key string, value any) func(syncDBindingFixture, *syncDStageArgs) {
	return func(f syncDBindingFixture, a *syncDStageArgs) {
		touch := f.stageTouch()
		if value == nil {
			delete(touch, key)
		} else {
			touch[key] = value
		}
		a.touch = touch
	}
}

var syncDStageShapes = []syncDStageShape{
	{"OriginalNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.original = nil }},
	{"OriginalNotObject", func(_ syncDBindingFixture, a *syncDStageArgs) { a.original = `["original"]` }},
	{"OriginalMissingKey", syncDStageOriginal("comparison_key_id", nil)},
	{"OriginalExtraKey", syncDStageOriginal("operation_kind", "preferences.put")},
	{"OriginalSequenceNumber", syncDStageOriginal("original_sequence", 8)},
	{"OriginalMarkerUpper", syncDStageOriginal("original_restore_marker", syncDMarker[:30]+"2A")},
	{"OriginalMarkerShort", syncDStageOriginal("original_restore_marker", syncDMarker[:30])},
	{"OriginalLifecycleAboveSafe", syncDStageOriginal("original_lifecycle_epoch", "9007199254740992")},
	{"OriginalLifecycleLeadingZero", syncDStageOriginal("original_lifecycle_epoch", "00")},
	{"OriginalCaptureZero", syncDStageOriginal("original_capture_epoch", "0")},
	{"OriginalCaptureAboveBigint", syncDStageOriginal("original_capture_epoch", "9223372036854775808")},
	{"OriginalSequenceAboveBigint", syncDStageOriginal("original_sequence", "9223372036854775808")},
	{"OriginalSequenceNegative", syncDStageOriginal("original_sequence", "-1")},
	{"OriginalInstallationEmpty", syncDStageOriginal("original_installation", "")},
	{"OriginalReplicaSpace", syncDStageOriginal("original_replica", "rep lica")},
	{"OriginalLineageLong", syncDStageOriginal("original_write_lineage", strings.Repeat("l", 129))},
	{"OriginalKeyNotLabel", syncDStageOriginal("comparison_key_id", "/key")},
	{"InputNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.input = nil }},
	{"InputShort", func(_ syncDBindingFixture, a *syncDStageArgs) { a.input = syncDStgInput[:31] }},
	{"InputLong", func(_ syncDBindingFixture, a *syncDStageArgs) { a.input = append(bytes.Clone(syncDStgInput), 0) }},
	{"GenerationNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.generation = nil }},
	{"GenerationShort", func(_ syncDBindingFixture, a *syncDStageArgs) { a.generation = syncDStgGeneration[:15] }},
	{"GenerationLong", func(_ syncDBindingFixture, a *syncDStageArgs) {
		a.generation = append(bytes.Clone(syncDStgGeneration), 0)
	}},
	{"EnvelopeNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.envlpe = nil }},
	{"EnvelopeEmpty", func(_ syncDBindingFixture, a *syncDStageArgs) { a.envlpe = []byte{} }},
	{"EnvelopeAboveLimit", func(_ syncDBindingFixture, a *syncDStageArgs) { a.envlpe = bytes.Repeat([]byte{'x'}, 65537) }},
	{"DocumentNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.document = nil }},
	{"DocumentArray", func(_ syncDBindingFixture, a *syncDStageArgs) { a.document = `[{"schema":"stage-fixture"}]` }},
	{"DocumentString", func(_ syncDBindingFixture, a *syncDStageArgs) { a.document = `"document"` }},
	{"TimeNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = nil }},
	{"TimeInfinite", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = "infinity" }},
	{"TouchNull", func(_ syncDBindingFixture, a *syncDStageArgs) { a.touch = nil }},
	{"TouchNotObject", func(_ syncDBindingFixture, a *syncDStageArgs) { a.touch = `"touch"` }},
	{"TouchMissingKey", syncDStageTouch("prior_operation_id", nil)},
	{"TouchExtraKey", syncDStageTouch("document", map[string]any{"schema": "stage-fixture"})},
	{"TouchAgentNotString", syncDStageTouch("agent_id", 1)},
	{"TouchAgentNotLabel", syncDStageTouch("agent_id", "agent id")},
	{"TouchRealmNotString", syncDStageTouch("realm_id", []any{"realm"})},
	{"TouchRealmNotLabel", syncDStageTouch("realm_id", "")},
	{"TouchTimeNotString", syncDStageTouch("updated_at", 1)},
	{"TouchTimeNull", syncDStageTouch("updated_at", json.RawMessage("null"))},
	{"TouchTimeMicroseconds", syncDStageTouch("updated_at", "2026-03-04T05:06:07.123456Z")},
	{"TouchTimeOffset", syncDStageTouch("updated_at", "2026-03-04T05:06:07.123456000+00:00")},
	{"TouchTimeHour24", syncDStageTouch("updated_at", "2026-03-04T24:06:07.123456000Z")},
	{"TouchTimeZero", syncDStageTouch("updated_at", "0001-01-01T00:00:00.000000000Z")},
	{"TouchTimeNoDay", syncDStageTouch("updated_at", "2026-02-30T05:06:07.123456000Z")},
	{"TouchGenerationNotString", syncDStageTouch("object_generation", 16)},
	{"TouchGenerationUpper", syncDStageTouch("object_generation", strings.ToUpper(hex.EncodeToString(syncDStgGeneration)))},
	{"TouchGenerationShort", syncDStageTouch("object_generation", hex.EncodeToString(syncDStgGeneration[:15]))},
	{"TouchPriorNotString", syncDStageTouch("prior_operation_id", 1)},
	{"TouchPriorNotHex", syncDStageTouch("prior_operation_id", strings.Repeat("z", 32))},
}

func syncDStageShapeNames() string {
	var names []string
	for _, s := range syncDStageShapes {
		names = append(names, s.name)
	}
	return strings.Join(names, " ")
}

func syncDStageShapeLeaves(f syncDBindingFixture, name string) {
	for _, s := range syncDStageShapes {
		if s.name == name {
			in := f.stageReady(nil, name)
			a := f.stageArgs(in)
			s.set(f, &a)
			f.stageRefusedObserved(a, "D0003", syncDStgShape, name+": the shape was not refused")
			return
		}
	}
	f.t.Fatal("unknown stage shape leaf: " + name)
}

// syncDStageConsistency is one projection of the call that is well formed
// and does not match the binding (D0001, SPEC3:706).
var syncDStageConsistency = []syncDStageShape{
	{"OriginalLifecycleEpoch", syncDStageOriginal("original_lifecycle_epoch", "1")},
	{"OriginalRestoreMarker", syncDStageOriginal("original_restore_marker", strings.Repeat("77", 16))},
	{"OriginalCaptureEpoch", syncDStageOriginal("original_capture_epoch", "2")},
	{"OriginalInstallation", syncDStageOriginal("original_installation", "installation-other")},
	{"OriginalReplica", syncDStageOriginal("original_replica", "replica-other")},
	{"OriginalWriteLineage", syncDStageOriginal("original_write_lineage", "lineage-other")},
	{"OriginalSequence", syncDStageOriginal("original_sequence", "9")},
	{"TouchAgent", func(f syncDBindingFixture, a *syncDStageArgs) { syncDStageTouch("agent_id", f.agent+".other")(f, a) }},
	{"TouchRealm", func(f syncDBindingFixture, a *syncDStageArgs) { syncDStageTouch("realm_id", f.realm+".other")(f, a) }},
	{"TouchGeneration", syncDStageTouch("object_generation", strings.Repeat("c4", 16))},
	{"TouchPriorOperation", syncDStageTouch("prior_operation_id", syncDPeerOp)},
}

func syncDStageConsistencyNames() string {
	var names []string
	for _, s := range syncDStageConsistency {
		names = append(names, s.name)
	}
	return strings.Join(append(names, "ComparisonKeyAnyLabel"), " ")
}

func syncDStageConsistencyLeaves(f syncDBindingFixture, name string) {
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	if name == "ComparisonKeyAnyLabel" {
		// The comparison key is not a member of I: O without it is compared,
		// so another well-formed key is staged as supplied.
		syncDStageOriginal("comparison_key_id", "fixture-other-key")(f, &a)
		f.stageAccepted(a, name)
		var key string
		err := f.tx.QueryRowContext(context.Background(), "SELECT comparison_key_id FROM sync_operations WHERE account_id=$1", f.account).Scan(&key)
		syncDAssert(f.t, err == nil && key == "fixture-other-key", name+": the operation's key is not the supplied one")
		return
	}
	for _, s := range syncDStageConsistency {
		if s.name == name {
			s.set(f, &a)
			message := syncDStgOriginal
			if strings.HasPrefix(name, "Touch") {
				message = syncDStgTouch
			}
			f.stageRefusedObserved(a, "D0001", message, name+": the projection was not refused")
			return
		}
	}
	f.t.Fatal("unknown stage consistency leaf: " + name)
}
