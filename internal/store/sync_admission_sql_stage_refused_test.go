package store

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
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
	syncDAssert(f.t, syncDStageNameHolds(name, f.stageCapsuleMember("disposition", name), syncDStageDispositions),
		name+": the capsule's disposition is not the one the leaf's name declares")
	f.stageRefusedObserved(f.stageArgs(in), state, message, name+": the disposition refusal is not the expected one")
}

// syncDStageDispositions and syncDStagePhases are the values sync_d_open and
// sync_d_require know (0004:201); a leaf named Unknown declares a string
// outside them.
var (
	syncDStageDispositions = []string{"absent", "terminal", "legacy", "source_only"}
	syncDStagePhases       = []string{"initial", "observed", "staged", "reserved", "done"}
)

// syncDStageSnake is a leaf name's words in lower case joined by "_"
// (SourceOnly: source_only). It is written apart from the leaves' patches,
// so a patch derived from the name another way is compared with this one
// (A111, A106's class; RA FH3).
func syncDStageSnake(name string) string {
	var b strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// syncDStageNameHolds reports whether raw, a capsule member's JSON ("" when
// the member is absent), is what a Disposition or Phase leaf's NAME declares:
// Missing no member, NullValue the JSON null, NotString another JSON type,
// Unknown a string outside known, and any other name its own value.
func syncDStageNameHolds(name, raw string, known []string) bool {
	var v any
	if raw != "" && json.Unmarshal([]byte(raw), &v) != nil {
		return false
	}
	text, isString := v.(string)
	switch name {
	case "Missing":
		return raw == ""
	case "NullValue":
		return raw == "null"
	case "NotString":
		return raw != "" && v != nil && !isString
	case "Unknown":
		return isString && !slices.Contains(known, text)
	default:
		return isString && text == syncDStageSnake(name)
	}
}

// stageCapsuleMember is the JSON of a top-level capsule member, "" when absent.
func (f syncDBindingFixture) stageCapsuleMember(key, fatal string) string {
	f.t.Helper()
	return string(f.capsule(fatal + " " + key)[key])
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
		in := f.observe2Open(syncDStageOpening(nil), name)
		syncDAssert(f.t, syncDStageNameHolds(name, f.stageCapsuleMember("phase", name), syncDStagePhases),
			name+": the capsule's phase is not the one the leaf's name declares")
		f.stageCounter(syncDStgPriorCount, name)
		f.stageRefusedClean(f.stageArgs(in), true, "D0001", syncDStgNotObserved, name+": an initial binding was not refused")
		return
	}
	in := f.stageReady(nil, name)
	a := f.stageArgs(in)
	declared := func() {
		f.t.Helper()
		syncDAssert(f.t, syncDStageNameHolds(name, f.stageCapsuleMember("phase", name), syncDStagePhases),
			name+": the capsule's phase is not the one the leaf's name declares")
	}
	switch name {
	case "Reserved", "Done":
		f.patch(name+": phase patch failed", `{"phase":"`+strings.ToLower(name)+`"}`)
		declared()
		f.stageRefusedClean(a, true, "D0001", syncDStgNotObserved, name+": a binding past the stage was not refused")
	case "Staged":
		f.patch(name+": phase patch failed", `{"phase":"staged"}`)
		declared()
		f.stageRefusedClean(a, true, "D0003", syncDStgRepeated, name+": a staged binding was not refused as a repeated stage")
	case "Unknown":
		f.patch(name+": phase patch failed", `{"phase":"closed"}`)
		declared()
		f.stageRefusedClean(a, true, "D0003", syncDStgIntegrity, name+": an unknown phase was not refused by sync_d_require")
	case "NotString":
		f.patch(name+": phase patch failed", `{"phase":["observed"]}`)
		declared()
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
		in := f.observe2Open(syncDStageOpening(nil), name)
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

// syncDStageBasisNames is the Basis census, written out apart from the basis
// table its first six leaves read (syncDObserve2Shapes; A111, RA note 7):
// every frozen basis sync_d_open writes for an inbound binding other than the
// absent prior with no dependency, each observed `absent` by the real routine
// (A103); then the bases no writer writes, the effective I, the expected
// prior, and the two generations of the absent arm (A111 (2)).
const syncDStageBasisNames = `AbsentNullBasis AbsentNullBasisNullSubmitted AbsentAbsentWithDependency AbsentBaseline
	AbsentBaselineAlias AbsentOperation BasisMissing PriorKindNotString PriorKindUnknown AbsentPriorExtraKey
	DependenciesNotArray EffectiveNotObject EffectiveNotIncoming ExpectedPrior ExpectedPriorEmpty GenerationsDiffer
	TargetGenerationNumber`

// syncDStageBasisFrozen is what an opening froze of the expected input: the
// basis's prior kind ("null" for the JSON null basis), its number of
// dependencies (-1 without a basis), the JSON type of submitted_generation and
// of the prior's legacy_alias ("none" when it has none).
type syncDStageBasisFrozen struct {
	kind         string
	dependencies int
	submitted    string
	alias        string
}

// syncDStageBasisDeclared reads from a Basis leaf's NAME what its opening must
// have frozen: "Absent" (the record) and then the declared basis. It is
// written here by name and not taken from the table (A111, A106's class; RA
// FH2), so a table entry or a lookup that opens with another basis fails the
// leaf after its opening.
func syncDStageBasisDeclared(name string) (syncDStageBasisFrozen, bool) {
	rest, ok := strings.CutPrefix(name, "Absent")
	if !ok {
		return syncDStageBasisFrozen{}, false
	}
	switch rest {
	case "NullBasis":
		return syncDStageBasisFrozen{"null", -1, "string", "none"}, true
	case "NullBasisNullSubmitted":
		return syncDStageBasisFrozen{"null", -1, "null", "none"}, true
	case "AbsentWithDependency":
		return syncDStageBasisFrozen{"absent", 1, "string", "none"}, true
	case "Baseline":
		return syncDStageBasisFrozen{"baseline", 1, "string", "null"}, true
	case "BaselineAlias":
		return syncDStageBasisFrozen{"baseline", 1, "string", "string"}, true
	case "Operation":
		return syncDStageBasisFrozen{"operation", 1, "string", "none"}, true
	}
	return syncDStageBasisFrozen{}, false
}

// stageBasisFrozen reads the frozen expected input of the leaf's binding.
func (f syncDBindingFixture) stageBasisFrozen(fatal string) syncDStageBasisFrozen {
	f.t.Helper()
	var got syncDStageBasisFrozen
	err := f.tx.QueryRowContext(context.Background(), `SELECT
		CASE WHEN e->'basis' = 'null'::jsonb THEN 'null' ELSE coalesce(e #>> '{basis,prior,kind}', 'none') END,
		coalesce(jsonb_array_length(CASE WHEN jsonb_typeof(e #> '{basis,dependencies}') = 'array' THEN e #> '{basis,dependencies}' END), -1),
		coalesce(jsonb_typeof(e->'submitted_generation'), 'none'),
		coalesce(jsonb_typeof(e #> '{basis,prior,legacy_alias}'), 'none')
		FROM (SELECT manifest_version::jsonb->'expected' AS e FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%') AS b`, f.account).
		Scan(&got.kind, &got.dependencies, &got.submitted, &got.alias)
	syncDAssert(f.t, err == nil, f.text(fatal+": frozen basis unavailable"))
	return got
}

func syncDStageBasisLeaves(f syncDBindingFixture, name string) {
	if declared, ok := syncDStageBasisDeclared(name); ok {
		var set func(*syncDOpenInput)
		found := false
		for _, s := range syncDObserve2Shapes {
			if name == "Absent"+s.name {
				set, found = s.set, true
				break
			}
		}
		syncDAssert(f.t, found, name+": the basis table has no entry for the leaf's declared basis")
		in := f.stageReady(set, name)
		syncDAssert(f.t, f.stageBasisFrozen(name) == declared, name+": the opening did not freeze the basis the leaf's name declares")
		f.stageRefusedObserved(f.stageArgs(in), "D0001", syncDStgBasis, name+": an absent record over another basis was not refused")
		return
	}
	if name == "GenerationsDiffer" {
		// A111 (2), SPEC3:625 and row 62: the opening froze an incoming
		// generation (the absent basis's) other than the target generation;
		// the stage that writes the target generation is refused D0004.
		in := f.stageReady(func(in *syncDOpenInput) { in.expected["target_generation"] = syncDOpenTarget }, name)
		submitted, target := f.stageGenerations(name)
		syncDAssert(f.t, submitted == `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"` && target == `"b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"`,
			name+": the opening did not freeze the two generations the leaf declares")
		a := f.stageArgs(in)
		a.generation = bytes.Repeat([]byte{0xb2}, 16)
		touch := f.stageTouch()
		touch["object_generation"] = syncDOpenTarget
		a.touch = touch
		f.stageRefusedObserved(a, "D0004", syncDStgDiffer, name+": two absent references of different generations were not refused")
		return
	}
	if name == "TargetGenerationNumber" {
		// A111 (1): the generation is compared with the frozen target as the
		// JSON string the opening stores, not as text: a capsule whose two
		// generations the owner rewrote as the JSON number of the same digits
		// is not the opened one, D0001 (no writer stores a number there).
		in := f.stageReady(nil, name)
		const digits = "11111111111111111111111111111111"
		f.patchPath(name+": target patch failed", "{expected,target_generation}", digits)
		f.patchPath(name+": submitted patch failed", "{expected,submitted_generation}", digits)
		submitted, target := f.stageGenerations(name)
		syncDAssert(f.t, submitted == digits && target == digits, name+": the frozen generations are not the JSON number the leaf declares")
		a := f.stageArgs(in)
		a.generation = bytes.Repeat([]byte{0x11}, 16)
		touch := f.stageTouch()
		touch["object_generation"] = digits
		a.touch = touch
		f.stageRefusedObserved(a, "D0001", syncDStgNotTarget, name+": a frozen target that is not a JSON string was not refused")
		return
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
	// A111 (RA B1, note 6): a time before 0001 AD, the other infinity, a
	// time of year 10000 and the zero time are invalid timestamps.
	{"TimeNegativeInfinite", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = "-infinity" }},
	{"TimeBC", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = "0044-03-15 00:00:00+00 BC" }},
	{"TimeYear10000", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = "10000-01-01T00:00:00Z" }},
	{"TimeZero", func(_ syncDBindingFixture, a *syncDStageArgs) { a.sourceTime = "0001-01-01T00:00:00Z" }},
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
	// A111 (RA B3): the touch's grammar at the edges its mutants moved.
	{"TouchTimeSecond60", syncDStageTouch("updated_at", "2026-03-04T05:06:60.123456000Z")},
	{"TouchTimeMinute60", syncDStageTouch("updated_at", "2026-03-04T05:60:07.123456000Z")},
	{"TouchTimeLowerZ", syncDStageTouch("updated_at", "2026-03-04T05:06:07.123456000z")},
	{"TouchGenerationNotString", syncDStageTouch("object_generation", 16)},
	{"TouchGenerationUpper", syncDStageTouch("object_generation", strings.ToUpper(hex.EncodeToString(syncDStgGeneration)))},
	{"TouchGenerationShort", syncDStageTouch("object_generation", hex.EncodeToString(syncDStgGeneration[:15]))},
	{"TouchPriorNotString", syncDStageTouch("prior_operation_id", 1)},
	{"TouchPriorNotHex", syncDStageTouch("prior_operation_id", strings.Repeat("z", 32))},
	// A111 (RA B3): JSON numbers whose text passes the grammar, and a hex
	// generation two characters longer than 16 bytes.
	{"TouchGenerationNumber", syncDStageTouch("object_generation", json.Number("11111111111111111111111111111111"))},
	{"TouchGenerationLong", syncDStageTouch("object_generation", hex.EncodeToString(syncDStgGeneration)+"a1")},
	{"TouchPriorNumber", syncDStageTouch("prior_operation_id", json.Number("11111111111111111111111111111111"))},
	{"TouchRealmNumber", syncDStageTouch("realm_id", json.Number("7"))},
}

// syncDStageShapeNames is the Shape census, written out apart from the table
// it counts (A111, RA note 7 and FH7).
const syncDStageShapeNames = `OriginalNull OriginalNotObject OriginalMissingKey OriginalExtraKey OriginalSequenceNumber
	OriginalMarkerUpper OriginalMarkerShort OriginalLifecycleAboveSafe OriginalLifecycleLeadingZero OriginalCaptureZero
	OriginalCaptureAboveBigint OriginalSequenceAboveBigint OriginalSequenceNegative OriginalInstallationEmpty
	OriginalReplicaSpace OriginalLineageLong OriginalKeyNotLabel InputNull InputShort InputLong GenerationNull
	GenerationShort GenerationLong EnvelopeNull EnvelopeEmpty EnvelopeAboveLimit DocumentNull DocumentArray
	DocumentString TimeNull TimeInfinite TimeNegativeInfinite TimeBC TimeYear10000 TimeZero TouchNull TouchNotObject
	TouchMissingKey TouchExtraKey TouchAgentNotString TouchAgentNotLabel TouchRealmNotString TouchRealmNotLabel
	TouchTimeNotString TouchTimeNull TouchTimeMicroseconds TouchTimeOffset TouchTimeHour24 TouchTimeZero TouchTimeNoDay
	TouchTimeSecond60 TouchTimeMinute60 TouchTimeLowerZ TouchGenerationNotString TouchGenerationUpper
	TouchGenerationShort TouchPriorNotString TouchPriorNotHex TouchGenerationNumber TouchGenerationLong
	TouchPriorNumber TouchRealmNumber`

// syncDStageDeclared is, for every Shape and Consistency leaf that reads a
// table entry, the one argument or member its name declares changed and the
// value it declares there, written out apart from syncDStageShapes and
// syncDStageConsistency (A111, RA FH4 and FH5): an entry that changes another
// member, or this member to another value, fails its leaf before the call.
// An argument's value is "<NULL>" for SQL NULL, `\x` and hex for bytes, and
// its text otherwise; a member's value is its JSON, "<absent>" when removed.
// {realm} and {agent} stand for the leaf's target.
var syncDStageDeclared = map[string][2]string{
	"OriginalNull":                 {"original", "<NULL>"},
	"OriginalNotObject":            {"original", `["original"]`},
	"OriginalMissingKey":           {"original.comparison_key_id", "<absent>"},
	"OriginalExtraKey":             {"original.operation_kind", `"preferences.put"`},
	"OriginalSequenceNumber":       {"original.original_sequence", `8`},
	"OriginalMarkerUpper":          {"original.original_restore_marker", `"222222222222222222222222222222` + `2A"`},
	"OriginalMarkerShort":          {"original.original_restore_marker", `"222222222222222222222222222222"`},
	"OriginalLifecycleAboveSafe":   {"original.original_lifecycle_epoch", `"9007199254740992"`},
	"OriginalLifecycleLeadingZero": {"original.original_lifecycle_epoch", `"00"`},
	"OriginalCaptureZero":          {"original.original_capture_epoch", `"0"`},
	"OriginalCaptureAboveBigint":   {"original.original_capture_epoch", `"9223372036854775808"`},
	"OriginalSequenceAboveBigint":  {"original.original_sequence", `"9223372036854775808"`},
	"OriginalSequenceNegative":     {"original.original_sequence", `"-1"`},
	"OriginalInstallationEmpty":    {"original.original_installation", `""`},
	"OriginalReplicaSpace":         {"original.original_replica", `"rep lica"`},
	"OriginalLineageLong":          {"original.original_write_lineage", `"` + strings.Repeat("l", 129) + `"`},
	"OriginalKeyNotLabel":          {"original.comparison_key_id", `"/key"`},
	"InputNull":                    {"input", "<NULL>"},
	"InputShort":                   {"input", `\x` + strings.Repeat("ab", 31)},
	"InputLong":                    {"input", `\x` + strings.Repeat("ab", 32) + "00"},
	"GenerationNull":               {"generation", "<NULL>"},
	"GenerationShort":              {"generation", `\x` + strings.Repeat("a1", 15)},
	"GenerationLong":               {"generation", `\x` + strings.Repeat("a1", 16) + "00"},
	"EnvelopeNull":                 {"envelope", "<NULL>"},
	"EnvelopeEmpty":                {"envelope", `\x`},
	"EnvelopeAboveLimit":           {"envelope", `\x` + strings.Repeat("78", 65537)},
	"DocumentNull":                 {"document", "<NULL>"},
	"DocumentArray":                {"document", `[{"schema":"stage-fixture"}]`},
	"DocumentString":               {"document", `"document"`},
	"TimeNull":                     {"source_time", "<NULL>"},
	"TimeInfinite":                 {"source_time", "infinity"},
	"TimeNegativeInfinite":         {"source_time", "-infinity"},
	"TimeBC":                       {"source_time", "0044-03-15 00:00:00+00 BC"},
	"TimeYear10000":                {"source_time", "10000-01-01T00:00:00Z"},
	"TimeZero":                     {"source_time", "0001-01-01T00:00:00Z"},
	"TouchNull":                    {"touch", "<NULL>"},
	"TouchNotObject":               {"touch", `"touch"`},
	"TouchMissingKey":              {"touch.prior_operation_id", "<absent>"},
	"TouchExtraKey":                {"touch.document", `{"schema":"stage-fixture"}`},
	"TouchAgentNotString":          {"touch.agent_id", `1`},
	"TouchAgentNotLabel":           {"touch.agent_id", `"agent id"`},
	"TouchRealmNotString":          {"touch.realm_id", `["realm"]`},
	"TouchRealmNotLabel":           {"touch.realm_id", `""`},
	"TouchTimeNotString":           {"touch.updated_at", `1`},
	"TouchTimeNull":                {"touch.updated_at", `null`},
	"TouchTimeMicroseconds":        {"touch.updated_at", `"2026-03-04T05:06:07.123456Z"`},
	"TouchTimeOffset":              {"touch.updated_at", `"2026-03-04T05:06:07.123456000+00:00"`},
	"TouchTimeHour24":              {"touch.updated_at", `"2026-03-04T24:06:07.123456000Z"`},
	"TouchTimeZero":                {"touch.updated_at", `"0001-01-01T00:00:00.000000000Z"`},
	"TouchTimeNoDay":               {"touch.updated_at", `"2026-02-30T05:06:07.123456000Z"`},
	"TouchTimeSecond60":            {"touch.updated_at", `"2026-03-04T05:06:60.123456000Z"`},
	"TouchTimeMinute60":            {"touch.updated_at", `"2026-03-04T05:60:07.123456000Z"`},
	"TouchTimeLowerZ":              {"touch.updated_at", `"2026-03-04T05:06:07.123456000z"`},
	"TouchGenerationNotString":     {"touch.object_generation", `16`},
	"TouchGenerationUpper":         {"touch.object_generation", `"A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1"`},
	"TouchGenerationShort":         {"touch.object_generation", `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"`},
	"TouchPriorNotString":          {"touch.prior_operation_id", `1`},
	"TouchPriorNotHex":             {"touch.prior_operation_id", `"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"`},
	"TouchGenerationNumber":        {"touch.object_generation", `11111111111111111111111111111111`},
	"TouchGenerationLong":          {"touch.object_generation", `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"`},
	"TouchPriorNumber":             {"touch.prior_operation_id", `11111111111111111111111111111111`},
	"TouchRealmNumber":             {"touch.realm_id", `7`},
	"OriginalLifecycleEpoch":       {"original.original_lifecycle_epoch", `"1"`},
	"OriginalRestoreMarker":        {"original.original_restore_marker", `"77777777777777777777777777777777"`},
	"OriginalCaptureEpoch":         {"original.original_capture_epoch", `"2"`},
	"OriginalInstallation":         {"original.original_installation", `"installation-other"`},
	"OriginalReplica":              {"original.original_replica", `"replica-other"`},
	"OriginalWriteLineage":         {"original.original_write_lineage", `"lineage-other"`},
	"OriginalSequence":             {"original.original_sequence", `"9"`},
	"TouchAgent":                   {"touch.agent_id", `"{agent}.other"`},
	"TouchRealm":                   {"touch.realm_id", `"{realm}.other"`},
	"TouchGeneration":              {"touch.object_generation", `"c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"`},
	"TouchPriorOperation":          {"touch.prior_operation_id", `"11111111111111111111111111111111"`},
}

// syncDStageArgText is one argument's value as syncDStageDeclared writes it.
func syncDStageArgText(v any) string {
	switch v := v.(type) {
	case nil:
		return "<NULL>"
	case []byte:
		return `\x` + hex.EncodeToString(v)
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "<unmarshalable>"
		}
		return string(raw)
	}
}

// syncDStageChanges lists every argument and object member in which changed
// differs from base, with changed's value, as path=value.
func syncDStageChanges(base, changed syncDStageArgs) []string {
	var out []string
	args := func(a syncDStageArgs) [][2]any {
		return [][2]any{{"op", a.op}, {"xid", a.xid}, {"pid", a.pid}, {"realm", a.realm}, {"agent", a.agent},
			{"original", a.original}, {"input", a.input}, {"expected_prior", a.expectedPrior}, {"generation", a.generation},
			{"envelope", a.envlpe}, {"document", a.document}, {"source_time", a.sourceTime}, {"touch", a.touch}}
	}
	before, after := args(base), args(changed)
	for i := range before {
		path := before[i][0].(string)
		left, leftObject := before[i][1].(syncDOpenObject)
		right, rightObject := after[i][1].(syncDOpenObject)
		if !leftObject || !rightObject {
			if syncDStageArgText(before[i][1]) != syncDStageArgText(after[i][1]) {
				out = append(out, path+"="+syncDStageArgText(after[i][1]))
			}
			continue
		}
		keys := map[string]bool{}
		for k := range left {
			keys[k] = true
		}
		for k := range right {
			keys[k] = true
		}
		for k := range keys {
			l, lok := left[k]
			r, rok := right[k]
			lt, rt := "<absent>", "<absent>"
			if lok {
				raw, _ := json.Marshal(l)
				lt = string(raw)
			}
			if rok {
				raw, _ := json.Marshal(r)
				rt = string(raw)
			}
			if !lok || !rok || lt != rt {
				out = append(out, path+"."+k+"="+rt)
			}
		}
	}
	slices.Sort(out)
	return out
}

// stageDeclaredChange requires that the leaf's arguments differ from the
// default ones in exactly the member its name declares, by the declared value.
func (f syncDBindingFixture) stageDeclaredChange(name string, base, changed syncDStageArgs) {
	f.t.Helper()
	declared, ok := syncDStageDeclared[name]
	syncDAssert(f.t, ok, name+": the leaf declares no change")
	value := strings.NewReplacer("{realm}", f.realm, "{agent}", f.agent).Replace(declared[1])
	got := syncDStageChanges(base, changed)
	syncDAssert(f.t, slices.Equal(got, []string{declared[0] + "=" + value}), name+": the leaf's change is not the one its name declares")
}

func syncDStageShapeLeaves(f syncDBindingFixture, name string) {
	for _, s := range syncDStageShapes {
		if s.name == name {
			in := f.stageReady(nil, name)
			a := f.stageArgs(in)
			s.set(f, &a)
			f.stageDeclaredChange(name, f.stageArgs(in), a)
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

// syncDStageConsistencyNames is the Consistency census, written out apart
// from the table it counts (A111, RA note 7); the leaves of
// syncDStageConsistencySpecial read no table entry.
const syncDStageConsistencyNames = `OriginalLifecycleEpoch OriginalRestoreMarker OriginalCaptureEpoch OriginalInstallation
	OriginalReplica OriginalWriteLineage OriginalSequence TouchAgent TouchRealm TouchGeneration TouchPriorOperation
	ComparisonKeyAnyLabel GenerationNotTarget GenerationBothWrong TouchBeforeGeneration GenerationsDifferBeforePresent
	TimeBeforeOriginal`

// syncDStageConsistencySpecial are the Consistency leaves with more than one
// change, or an opening of their own: the generation against the frozen
// target (A111 (1)) and the order of the new clauses against their
// neighbours.
var syncDStageConsistencySpecial = map[string]string{
	"ComparisonKeyAnyLabel":          "another well-formed comparison key is staged as supplied",
	"GenerationNotTarget":            "S11: the generation and its touch agree, the frozen target differs",
	"GenerationBothWrong":            "S11 before S11a: the generation is not the target and the submitted is not either",
	"TouchBeforeGeneration":          "S11's touch before S11's generation",
	"GenerationsDifferBeforePresent": "S11a before S13",
	"TimeBeforeOriginal":             "S9's source time before S10",
}

func syncDStageConsistencyLeaves(f syncDBindingFixture, name string) {
	_, special := syncDStageConsistencySpecial[name]
	var in syncDOpenInput
	switch name {
	case "GenerationBothWrong", "GenerationsDifferBeforePresent":
		// The opening names another target (b2) than the incoming generation
		// (a1) the absent basis carries.
		in = f.stageReady(func(in *syncDOpenInput) { in.expected["target_generation"] = syncDOpenTarget }, name)
	default:
		in = f.stageReady(nil, name)
	}
	a := f.stageArgs(in)
	if special {
		// The generations each special leaf's opening froze, stated apart
		// from the opening: b2 as the target where it names another.
		wantTarget := `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"`
		if name == "GenerationBothWrong" || name == "GenerationsDifferBeforePresent" {
			wantTarget = `"b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"`
		}
		submitted, target := f.stageGenerations(name)
		syncDAssert(f.t, submitted == `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"` && target == wantTarget,
			name+": the opening did not freeze the generations the leaf declares")
	}
	generation := func(b byte) {
		a.generation = bytes.Repeat([]byte{b}, 16)
		touch := f.stageTouch()
		touch["object_generation"] = hex.EncodeToString(a.generation.([]byte))
		a.touch = touch
	}
	switch name {
	case "ComparisonKeyAnyLabel":
		// The comparison key is not a member of I: O without it is compared,
		// so another well-formed key is staged as supplied.
		syncDStageOriginal("comparison_key_id", "fixture-other-key")(f, &a)
		f.stageAccepted(a, name)
		var key string
		err := f.tx.QueryRowContext(context.Background(), "SELECT comparison_key_id FROM sync_operations WHERE account_id=$1", f.account).Scan(&key)
		syncDAssert(f.t, err == nil && key == "fixture-other-key", name+": the operation's key is not the supplied one")
		return
	case "GenerationNotTarget":
		// A111 (1): the supplied generation and its touch agree (S11 holds),
		// the frozen target is a1, the call writes c3.
		generation(0xc3)
		f.stageRefusedObserved(a, "D0001", syncDStgNotTarget, name+": a generation other than the frozen target was not refused")
		return
	case "GenerationBothWrong":
		// A111: both generation rules fail (c3 is not the target b2, the
		// submitted a1 is not b2 either): D0001 of S11 first.
		generation(0xc3)
		f.stageRefusedObserved(a, "D0001", syncDStgNotTarget, name+": both generation rules wrong was not refused by the target rule first")
		return
	case "TouchBeforeGeneration":
		// The touch names c4, the supplied generation is c3, the target a1:
		// S11's touch first.
		a.generation = bytes.Repeat([]byte{0xc3}, 16)
		syncDStageTouch("object_generation", strings.Repeat("c4", 16))(f, &a)
		f.stageRefusedObserved(a, "D0001", syncDStgTouch, name+": the touch was not refused before the generation")
		return
	case "GenerationsDifferBeforePresent":
		// The stage writes the target b2 (S11 holds), the submitted a1 is not
		// it, and the preference row is present: S11a before S13.
		generation(0xb2)
		f.preferenceRow(f.agent, name)
		f.stageRefused(a, "D0004", syncDStgDiffer, name+": the generations were not refused before the present row")
		f.stageNoEvidence(name)
		return
	case "TimeBeforeOriginal":
		// A BC time and a sequence other than the frozen one: S9 first.
		a.sourceTime = "0044-03-15 00:00:00+00 BC"
		syncDStageOriginal("original_sequence", "9")(f, &a)
		f.stageRefusedObserved(a, "D0003", syncDStgShape, name+": the time was not refused before the original")
		return
	}
	syncDAssert(f.t, !special, name+": a special consistency leaf has no case")
	for _, s := range syncDStageConsistency {
		if s.name == name {
			s.set(f, &a)
			f.stageDeclaredChange(name, f.stageArgs(in), a)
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
