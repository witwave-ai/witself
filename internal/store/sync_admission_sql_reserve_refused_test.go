package store

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// The refusals of sync_d_reserve, clause by clause in the routine's order
// (the sheet's R1 to R21): each leaf names what it asserts, and after each
// refusal the account's rows, the binding's row and its phase are as before
// (reserveRefused).

const syncDReserveRightsNames = `InspectOff NewOff NewOffBeforeTarget NewOffBeforePhase InspectOffBeforeDisposition
	OtherOperation StaleTransaction StaleBackend`

func syncDReserveRightsLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	switch name {
	case "InspectOff":
		f.capability("preferences.d.inspect")
	case "NewOff":
		// R5: the derived ordinary class needs the right new.
		f.capability("preferences.d.new")
	case "NewOffBeforeTarget":
		f.capability("preferences.d.new")
		a.agent = f.agent + ".other"
	case "NewOffBeforePhase":
		// A wrong grant is D0001 before a phase is judged (SPEC3:688, A105).
		f.reserveAccepted(f.reserveArgs(in), name+": the first reserve")
		f.capability("preferences.d.new")
	case "InspectOffBeforeDisposition":
		f.capability("preferences.d.inspect")
		f.patch(name+": disposition patch failed", `{"disposition":"surprise"}`)
	case "OtherOperation":
		// M63 at reserve: the same login names another operation of the
		// same account; sync_d_require compares the bound one.
		a.op = syncDPeerOp
	case "StaleTransaction":
		a.xid = f.xid + 1
	case "StaleBackend":
		a.pid = f.pid + 1
	default:
		f.t.Fatal("unknown reserve rights leaf: " + name)
	}
	f.reserveRefused(a, "D0001", syncDRsvDenied, name+": the reserve was not refused by sync_d_require")
}

const syncDReserveDispositionNames = `Corrupt NotString Missing Legacy SourceOnly TerminalReuseNotInstalled TerminalWithoutReuse
	LegacyBeforeNew`

// syncDReserveDispositionLeaves (R3 to R5): the disposition is immutable
// after the opening; the owner changes it to show each derivation.
func syncDReserveDispositionLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	state, message := "D0001", syncDRsvNoBranch
	switch name {
	case "Corrupt":
		f.patch(name+": disposition patch failed", `{"disposition":"surprise"}`)
		state, message = "D0003", syncDRsvDisposition
	case "NotString":
		f.patch(name+": disposition patch failed", `{"disposition":1}`)
		state, message = "D0003", syncDRsvDisposition
	case "Missing":
		f.patchRemove(name+": disposition removal failed", "{disposition}")
		state, message = "D0003", syncDRsvDisposition
	case "Legacy":
		f.patch(name+": disposition patch failed", `{"disposition":"legacy"}`)
	case "SourceOnly":
		f.patch(name+": disposition patch failed", `{"disposition":"source_only"}`)
	case "LegacyBeforeNew":
		f.patch(name+": disposition patch failed", `{"disposition":"legacy"}`)
		f.capability("preferences.d.new")
	case "TerminalReuseNotInstalled":
		// The reuse class is derived and authorized, then refused in one
		// statement: the U piece's.
		f.patch(name+": disposition patch failed", `{"disposition":"terminal"}`)
		message = syncDRsvNoReuse
	case "TerminalWithoutReuse":
		// The derived class's right, reuse, is asked before the refusal.
		f.patch(name+": disposition patch failed", `{"disposition":"terminal"}`)
		f.capability("preferences.d.reuse")
		message = syncDRsvDenied
	default:
		f.t.Fatal("unknown reserve disposition leaf: " + name)
	}
	f.reserveRefused(a, state, message, name+": the disposition was not refused as expected")
}

const syncDReserveTargetNames = `OtherAgent OtherRealm NullAgent NullRealm TargetBeforePhase`

func syncDReserveTargetLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	switch name {
	case "OtherAgent":
		a.agent = f.agent + ".other"
	case "OtherRealm":
		a.realm = f.realm + ".other"
	case "NullAgent":
		a.agent = nil
	case "NullRealm":
		// A115 B3: the realm compared IS DISTINCT FROM, not by equality.
		a.realm = nil
	case "TargetBeforePhase":
		a.realm = f.realm + ".other"
		f.patch(name+": phase patch failed", `{"phase":"initial"}`)
	default:
		f.t.Fatal("unknown reserve target leaf: " + name)
	}
	f.reserveRefused(a, "D0001", syncDRsvNotOpened, name+": the reserve of another target was not refused")
}

const syncDReservePhaseNames = `Initial Observed Reserved ReservedOtherArguments Done PhaseUnknown`

func syncDReservePhaseLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "Initial":
		// Opened only: the entry outside its phase (A89).
		in := f.observe2Open(syncDStageOpening(nil), name)
		f.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvNotStaged, name+": the reserve of an initial binding was not refused")
	case "Observed":
		// Observed `absent`, not staged: the class F, refused in one
		// statement until its piece.
		in := f.observe2Open(syncDStageOpening(nil), name)
		f.observeAnswer(f.observeArgs("ordinary"), "absent", name+": the observation was not answered absent")
		f.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvNoRefusal, name+": the reserve of an observed binding was not refused")
	case "Reserved", "ReservedOtherArguments":
		// "Allow only one reservation": a second reserve is a second
		// mutation, with the same arguments or with others.
		in := f.reserveReady(nil, name)
		f.reserveAccepted(f.reserveArgs(in), name+": the first reserve")
		a := f.reserveArgs(in)
		if name == "ReservedOtherArguments" {
			a.input = make([]byte, 32)
		}
		f.reserveRefused(a, "D0003", syncDRsvRepeated, name+": the second reserve was not refused D0003")
	case "Done":
		in := f.reserveReady(nil, name)
		f.patch(name+": phase patch failed", `{"phase":"done"}`)
		f.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvNotStaged, name+": the reserve of a done binding was not refused")
	case "PhaseUnknown":
		// A phase outside the five names: sync_d_require (0004:201).
		in := f.reserveReady(nil, name)
		f.patch(name+": phase patch failed", `{"phase":"settled"}`)
		f.reserveRefused(f.reserveArgs(in), "D0003", "sync admission binding integrity", name+": an unknown phase was not refused by sync_d_require")
	default:
		f.t.Fatal("unknown reserve phase leaf: " + name)
	}
}

const syncDReserveStagedNames = `RecordUnavailable RecordTargetOnly RecordOtherAgent CollisionTrue CollisionMissing
	StagedMissing StagedNotObject StagedKeyMissing StagedKeyMissingInput StagedKeyExtra StagedNumber StagedRealmOther StagedAgentOther
	StagedKeyGrammar StagedInputShort StagedInputUpper StagedGenerationShort StagedBundleOther StagedFinalizedZero
	StagedFinalizedLeadingZero StagedFinalizedOverBigint StagedTimeNanoseconds StagedTimeNoZone StagedTimeCalendar`

// syncDReserveStagedLeaves (R8, A83): the observation and the staged record
// that a capsule in the phase staged must hold, read back as their writers
// write them; the owner changes one member. A cast that fails after the
// guards (an impossible calendar date) is the catch-all's D0003.
func syncDReserveStagedLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	message := syncDRsvStagedBad
	set := func(key, value string) {
		f.exec(name+": staged patch failed", `UPDATE sync_writer_capabilities
			SET manifest_version=jsonb_set(manifest_version::jsonb, ARRAY['staged',$2], $3::jsonb)::text
			WHERE account_id=$1 AND NOT enabled AND capability LIKE '$d/open/%'`, f.account, key, value)
	}
	switch name {
	case "RecordUnavailable":
		f.patch(name+": record patch failed", `{"observed":{"realm":"`+f.realm+`","agent":"`+f.agent+`","purpose":"ordinary","status":"unavailable"}}`)
	case "RecordTargetOnly":
		f.patch(name+": record patch failed", `{"observed":{"realm":"`+f.realm+`","agent":"`+f.agent+`","purpose":"target_only","status":"target_only"}}`)
	case "RecordOtherAgent":
		f.patch(name+": record patch failed", `{"observed":{"realm":"`+f.realm+`","agent":"`+f.agent+`.other","purpose":"ordinary","status":"absent"}}`)
	case "CollisionTrue":
		f.patch(name+": collision patch failed", `{"collision":true}`)
	case "CollisionMissing":
		f.patchRemove(name+": collision removal failed", "{collision}")
	case "StagedMissing":
		f.patchRemove(name+": staged removal failed", "{staged}")
	case "StagedNotObject":
		f.patch(name+": staged patch failed", `{"staged":"staged"}`)
	case "StagedKeyMissing":
		f.patchRemove(name+": staged key removal failed", "{staged,bundle_id}")
	case "StagedKeyMissingInput":
		// A key whose other check is a grammar, which a missing member
		// passes: only the eight keys' presence refuses it.
		f.patchRemove(name+": staged key removal failed", "{staged,input}")
	case "StagedKeyExtra":
		set("document", `"stage-document-only"`)
	case "StagedNumber":
		set("finalized", `6`)
	case "StagedRealmOther":
		set("realm", `"`+f.realm+`.other"`)
	case "StagedAgentOther":
		set("agent", `"`+f.agent+`.other"`)
	case "StagedKeyGrammar":
		set("comparison_key_id", `"fixture stage key"`)
	case "StagedInputShort":
		set("input", `"`+strings.Repeat("ab", 31)+`"`)
	case "StagedInputUpper":
		set("input", `"`+strings.Repeat("AB", 32)+`"`)
	case "StagedGenerationShort":
		set("generation", `"`+strings.Repeat("a1", 15)+`"`)
	case "StagedBundleOther":
		set("bundle_id", `"`+syncDPeerOp+`"`)
	case "StagedFinalizedZero":
		set("finalized", `"0"`)
	case "StagedFinalizedLeadingZero":
		set("finalized", `"06"`)
	case "StagedFinalizedOverBigint":
		set("finalized", `"9223372036854775808"`)
	case "StagedTimeNanoseconds":
		set("updated_at", `"2026-03-04T05:06:07.123456000Z"`)
	case "StagedTimeNoZone":
		set("updated_at", `"2026-03-04T05:06:07.123456"`)
	case "StagedTimeCalendar":
		// In the grammar, not on the calendar: the cast fails after the
		// guards (A83's catch-all).
		set("updated_at", `"2026-02-30T05:06:07.123456Z"`)
		message = syncDRsvCast
	default:
		f.t.Fatal("unknown reserve staged leaf: " + name)
	}
	f.reserveRefused(a, "D0003", message, name+": the capsule's staged state was not refused D0003")
}

const syncDReserveBranchNames = `Reuse Null Empty Upper BranchBeforeShape`

// syncDReserveBranchLeaves (R9, M97): with inspect, new and reuse held and
// every other argument the healthy A's, the caller's branch alone differs
// from the derived class: D0003 at the one comparison.
func syncDReserveBranchLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	switch name {
	case "Reuse":
		a.branch = "reuse"
	case "Null":
		a.branch = nil
	case "Empty":
		a.branch = ""
	case "Upper":
		a.branch = "ORDINARY"
	case "BranchBeforeShape":
		a.branch = "reuse"
		a.issuer = nil
	default:
		f.t.Fatal("unknown reserve branch leaf: " + name)
	}
	f.reserveRefused(a, "D0003", syncDRsvBranch, name+": the supplied branch was not refused against the derived one")
}

// syncDReserveCase changes the default arguments of one leaf.
type syncDReserveCase struct {
	name string
	set  func(syncDBindingFixture, *syncDReserveArgs)
}

func syncDReserveIssuerSet(key string, value any) func(syncDBindingFixture, *syncDReserveArgs) {
	return func(_ syncDBindingFixture, a *syncDReserveArgs) {
		issuer := a.issuer.(syncDOpenObject)
		if value == nil {
			delete(issuer, key)
			return
		}
		issuer[key] = value
	}
}

func syncDReserveOriginalSet(key string, value any) func(syncDBindingFixture, *syncDReserveArgs) {
	return func(_ syncDBindingFixture, a *syncDReserveArgs) {
		original := a.original.(syncDOpenObject)
		if value == nil {
			delete(original, key)
			return
		}
		original[key] = value
	}
}

func syncDReserveDecisionSet(key string, value any) func(syncDBindingFixture, *syncDReserveArgs) {
	return func(_ syncDBindingFixture, a *syncDReserveArgs) {
		decision := a.decision.(syncDOpenObject)
		if value == nil {
			delete(decision, key)
			return
		}
		decision[key] = value
	}
}

// syncDReserveNull is a JSON null member, apart from a removed one (nil).
var syncDReserveNull = json0{}

type json0 struct{}

func (json0) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// syncDReserveShapes (R10): each a structurally malformed argument, D0003.
var syncDReserveShapes = []syncDReserveCase{
	{"IssuerNull", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.issuer = nil }},
	{"IssuerJSONNull", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.issuer = "null" }},
	{"IssuerArray", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.issuer = "[]" }},
	{"IssuerKeyMissing", syncDReserveIssuerSet("signing_key_id", nil)},
	{"IssuerKeyExtra", syncDReserveIssuerSet("ordinal", "1")},
	{"IssuerEpochNumber", syncDReserveIssuerSet("issuer_lifecycle_epoch", 0)},
	{"IssuerEpochLeadingZero", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		// The pair agrees with itself, so only the epoch's grammar refuses it.
		issuer := a.issuer.(syncDOpenObject)
		issuer["issuer_lifecycle_epoch"] = "00"
		issuer["issuer_authority_epoch"] = `{"epoch":"00","scope":"account"}`
	}},
	{"IssuerEpochOverBound", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		issuer := a.issuer.(syncDOpenObject)
		issuer["issuer_lifecycle_epoch"] = "9007199254740992"
		issuer["issuer_authority_epoch"] = `{"epoch":"9007199254740992","scope":"account"}`
	}},
	{"IssuerMarkerUpper", syncDReserveIssuerSet("issuer_restore_marker", strings.Repeat("AB", 16))},
	{"IssuerAuthorityEpochOther", syncDReserveIssuerSet("issuer_authority_epoch", `{"epoch":"1","scope":"account"}`)},
	{"IssuerAuthorityEpochObject", syncDReserveIssuerSet("issuer_authority_epoch", syncDOpenObject{"epoch": "0", "scope": "account"})},
	{"IssuerStreamGrammar", syncDReserveIssuerSet("authority_stream", "fixture stream")},
	{"IssuerIDNull", syncDReserveIssuerSet("issuer_id", syncDReserveNull)},
	{"IssuerIDGrammar", syncDReserveIssuerSet("issuer_id", "fixture issuer")},
	{"IssuerKeyGrammar", syncDReserveIssuerSet("signing_key_id", "fixture key")},
	{"OriginalNull", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.original = nil }},
	{"OriginalKeyMissing", syncDReserveOriginalSet("comparison_key_id", nil)},
	{"OriginalKeyExtra", syncDReserveOriginalSet("original_operation", "x")},
	{"OriginalSequenceNumber", syncDReserveOriginalSet("original_sequence", 8)},
	{"OriginalSequenceOverBigint", syncDReserveOriginalSet("original_sequence", "9223372036854775808")},
	{"OriginalMarkerShort", syncDReserveOriginalSet("original_restore_marker", syncDMarker[2:])},
	{"OriginalCaptureZero", syncDReserveOriginalSet("original_capture_epoch", "0")},
	{"OriginalEpochOverBound", syncDReserveOriginalSet("original_lifecycle_epoch", "9007199254740992")},
	{"OriginalKeyGrammar", syncDReserveOriginalSet("comparison_key_id", "fixture stage key")},
	{"InputShort", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.input = make([]byte, 31) }},
	{"InputNull", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.input = nil }},
	{"ConflictingShort", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.conflicting = make([]byte, 33) }},
	{"DecisionNull", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.decision = nil }},
	{"DecisionArray", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.decision = "[]" }},
	{"DecisionKeyMissing", syncDReserveDecisionSet("result", nil)},
	{"DecisionKeyExtra", syncDReserveDecisionSet("variant", "applied")},
	{"DecisionStatusNumber", syncDReserveDecisionSet("status", 1)},
	{"DecisionStatusGrammar", syncDReserveDecisionSet("status", "Accepted")},
	// A JSON true reads back as the text "true", which the grammar admits:
	// only the string check refuses it.
	{"DecisionStatusBoolean", syncDReserveDecisionSet("status", true)},
	{"DecisionReasonNull", syncDReserveDecisionSet("reason", syncDReserveNull)},
	{"DecisionReasonGrammar", syncDReserveDecisionSet("reason", "Applied")},
	{"DecisionCausalString", syncDReserveDecisionSet("causal", "preference_revision")},
	{"DecisionResultShort", syncDReserveDecisionSet("result", syncDRsvResultHex[2:])},
	{"DecisionResultUpper", syncDReserveDecisionSet("result", strings.ToUpper(syncDRsvResultHex))},
	{"DecisionResultNumber", syncDReserveDecisionSet("result", 1)},
	// A number of 64 decimal digits reads back as 64 hex characters: only
	// the string check refuses it.
	{"DecisionResultDigits", syncDReserveDecisionSet("result", json.Number(strings.Repeat("1", 64)))},
}

const syncDReserveShapeNames = `IssuerNull IssuerJSONNull IssuerArray IssuerKeyMissing IssuerKeyExtra IssuerEpochNumber
	IssuerEpochLeadingZero IssuerEpochOverBound IssuerMarkerUpper IssuerAuthorityEpochOther IssuerAuthorityEpochObject
	IssuerStreamGrammar IssuerIDNull IssuerIDGrammar IssuerKeyGrammar OriginalNull OriginalKeyMissing OriginalKeyExtra OriginalSequenceNumber
	OriginalSequenceOverBigint OriginalMarkerShort OriginalCaptureZero OriginalEpochOverBound OriginalKeyGrammar
	InputShort InputNull ConflictingShort DecisionNull DecisionArray DecisionKeyMissing DecisionKeyExtra
	DecisionStatusNumber DecisionStatusGrammar DecisionStatusBoolean DecisionReasonNull DecisionReasonGrammar
	DecisionCausalString DecisionResultShort DecisionResultUpper DecisionResultNumber DecisionResultDigits`

// syncDReserveFind is the exact lookup of one table entry; a name the table
// does not hold is fatal. Each leaf compares the entry's name with its own
// (A115 B7): a lookup that answers another entry fails the leaf.
func syncDReserveFind(t *testing.T, cases []syncDReserveCase, name string) syncDReserveCase {
	t.Helper()
	for _, c := range cases {
		if c.name == name {
			return c
		}
	}
	t.Fatal("unknown reserve table leaf: " + name)
	return syncDReserveCase{}
}

func syncDReserveShapeLeaves(f syncDBindingFixture, name string) {
	c := syncDReserveFind(f.t, syncDReserveShapes, name)
	syncDAssert(f.t, c.name == name, name+": the shape leaf ran another entry")
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	c.set(f, &a)
	f.reserveRefused(a, "D0003", syncDRsvShape, name+": the malformed argument was not refused D0003")
}

// syncDReserveConsistency (R11 to R15): each a well-formed argument that is
// not the binding's, D0001, with its own message.
var syncDReserveConsistency = []syncDReserveCase{
	{"IssuerOtherStream", syncDReserveIssuerSet("authority_stream", "other-stream")},
	{"IssuerOtherKey", syncDReserveIssuerSet("signing_key_id", "other-key")},
	{"IssuerOtherEpoch", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		issuer := a.issuer.(syncDOpenObject)
		issuer["issuer_lifecycle_epoch"] = "1"
		issuer["issuer_authority_epoch"] = `{"epoch":"1","scope":"account"}`
	}},
	{"OriginalOtherSequence", syncDReserveOriginalSet("original_sequence", "9")},
	{"OriginalOtherKey", syncDReserveOriginalSet("comparison_key_id", "fixture-other-key")},
	{"OriginalOtherReplica", syncDReserveOriginalSet("original_replica", "replica-other")},
	{"InputOther", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.input = make([]byte, 32) }},
	{"ConflictingPresent", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.conflicting = make([]byte, 32) }},
	// A115 B3: the conflicting digest equal to the first digest is still a
	// conflicting digest on the ordinary branch.
	{"ConflictingIsInput", func(_ syncDBindingFixture, a *syncDReserveArgs) { a.conflicting = a.input }},
	{"DecisionRejected", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		decision := a.decision.(syncDOpenObject)
		decision["status"], decision["reason"] = "rejected", "invalid_envelope"
	}},
	{"DecisionAcceptedOtherReason", syncDReserveDecisionSet("reason", "dependency_unavailable")},
	{"DecisionConflictApplied", syncDReserveDecisionSet("status", "conflict")},
	{"DecisionResultNull", syncDReserveDecisionSet("result", syncDReserveNull)},
	{"CausalOtherGeneration", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["object_generation"] = strings.Repeat("a2", 16)
	}},
	{"CausalOtherOperation", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["operation_id"] = syncDPeerOp
	}},
	{"CausalOtherKind", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["kind"] = "refusal"
	}},
	{"CausalExtraMember", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["dependencies"] = []any{}
	}},
	{"CausalMemberMissing", func(_ syncDBindingFixture, a *syncDReserveArgs) {
		delete(a.decision.(syncDOpenObject)["causal"].(syncDOpenObject), "object_generation")
	}},
}

// syncDReserveConsistencyMessage is the message each Consistency leaf
// expects, by the name's first word, written apart from the table.
func syncDReserveConsistencyMessage(name string) string {
	for _, p := range []struct{ prefix, message string }{
		{"Issuer", syncDRsvIssuer}, {"Original", syncDRsvOriginal}, {"Input", syncDRsvInput},
		{"Conflicting", syncDRsvConflicting}, {"Decision", syncDRsvDecision}, {"Causal", syncDRsvCausal},
	} {
		if strings.HasPrefix(name, p.prefix) {
			return p.message
		}
	}
	return ""
}

const syncDReserveConsistencyNames = `IssuerOtherStream IssuerOtherKey IssuerOtherEpoch OriginalOtherSequence
	OriginalOtherKey OriginalOtherReplica InputOther ConflictingPresent ConflictingIsInput DecisionRejected DecisionAcceptedOtherReason
	DecisionConflictApplied DecisionResultNull CausalOtherGeneration CausalOtherOperation CausalOtherKind
	CausalExtraMember CausalMemberMissing`

func syncDReserveConsistencyLeaves(f syncDBindingFixture, name string) {
	c := syncDReserveFind(f.t, syncDReserveConsistency, name)
	message := syncDReserveConsistencyMessage(name)
	syncDAssert(f.t, c.name == name && message != "", name+": the consistency leaf ran another entry or has no message")
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	c.set(f, &a)
	f.reserveRefused(a, "D0001", message, name+": the argument that is not the binding's was not refused D0001")
}

const syncDReserveExactNames = `StagedInputNotOperation StagedKeyNotOperation StagedFinalizedNotBundle StagedTimeNotRow
	StagedGenerationNotJournal AdmissionUnsealed AdmissionPriorMoved AdmissionSecondTouch JournalDocumentNotRow
	JournalSecondRow JournalDependency JournalNotBundle BundleOriginal BundleFinalizedMoved BundleSecondMember CounterMoved
	PreferenceDocumentChanged PreferenceTimeMoved TouchTimeAhead TouchTimeBehind`

// syncDReserveExactLeaves (R16, R17; SPEC3:707 "For A verify an exact sealed
// stage"): after a real stage the owner changes one thing the reserve
// compares: a reference of the staged record (with the argument that must
// agree with it), or one of the rows the stage wrote, inside the leaf's
// transaction. The touch's time is compared by truncation (A107).
func syncDReserveExactLeaves(f syncDBindingFixture, name string) {
	message := syncDRsvNotExact
	var in syncDOpenInput
	if strings.HasPrefix(name, "TouchTime") {
		in = f.stageReady(nil, name)
		a := f.stageArgs(in)
		touch := f.stageTouch()
		touch["updated_at"] = map[string]string{"TouchTimeAhead": "2026-03-04T05:06:07.123457000Z",
			"TouchTimeBehind": "2026-03-04T05:06:07.123455999Z"}[name]
		a.touch = touch
		f.stageAccepted(a, name+": the stage with another touch time")
		message = syncDRsvTouchTime
	} else {
		in = f.reserveReady(nil, name)
	}
	a := f.reserveArgs(in)
	staged := func(key, value string) {
		f.exec(name+": staged patch failed", `UPDATE sync_writer_capabilities
			SET manifest_version=jsonb_set(manifest_version::jsonb, ARRAY['staged',$2], to_jsonb($3::text))::text
			WHERE account_id=$1 AND NOT enabled AND capability LIKE '$d/open/%'`, f.account, key, value)
	}
	switch name {
	case "StagedInputNotOperation":
		other := strings.Repeat("ac", 32)
		staged("input", other)
		a.input, _ = hex.DecodeString(other)
	case "StagedKeyNotOperation":
		staged("comparison_key_id", "fixture-other-key")
		a.original.(syncDOpenObject)["comparison_key_id"] = "fixture-other-key"
	case "StagedFinalizedNotBundle":
		staged("finalized", "7")
	case "StagedTimeNotRow":
		staged("updated_at", "2026-03-04T05:06:07.123457Z")
	case "StagedGenerationNotJournal":
		other := strings.Repeat("a2", 16)
		staged("generation", other)
		a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["object_generation"] = other
	case "AdmissionUnsealed":
		f.exec(name+": admission patch failed", "UPDATE sync_tx_admissions SET sealed=false WHERE account_id=$1", f.account)
	case "AdmissionPriorMoved":
		f.exec(name+": admission patch failed", "UPDATE sync_tx_admissions SET prior_finalized=prior_finalized-1 WHERE account_id=$1", f.account)
	case "AdmissionSecondTouch":
		f.exec(name+": admission patch failed", `UPDATE sync_tx_admissions SET actual_touches=actual_touches ||
			'[{"dml":"UPDATE","event_id":2,"table_name":"agent_dashboard_preferences"}]'::jsonb WHERE account_id=$1`, f.account)
	case "JournalDocumentNotRow":
		f.exec(name+": journal patch failed", `UPDATE sync_tx_touches SET semantic_effect=jsonb_set(semantic_effect,'{document,marker}','"other"')
			WHERE account_id=$1`, f.account)
	case "JournalSecondRow":
		f.exec(name+": journal insert failed", `INSERT INTO sync_tx_touches (account_id,tx_id,touch_id,semantic_effect,dependencies,operation_id,atomic_group,table_name)
			SELECT account_id,tx_id,2,semantic_effect,dependencies,operation_id,atomic_group,table_name FROM sync_tx_touches WHERE account_id=$1`, f.account)
	case "JournalDependency":
		f.exec(name+": journal patch failed", `UPDATE sync_tx_touches SET dependencies='[{"kind":"operation"}]' WHERE account_id=$1`, f.account)
	case "JournalNotBundle":
		// The touch's time moves by one nanosecond inside its microsecond:
		// the truncated time, the document and the touch's other members
		// still agree; only the bundle's copy of the effects differs.
		f.exec(name+": journal patch failed", `UPDATE sync_tx_touches SET semantic_effect=jsonb_set(semantic_effect,'{touch,updated_at}',
			to_jsonb(left(semantic_effect#>>'{touch,updated_at}',26)||'001Z')) WHERE account_id=$1`, f.account)
	case "BundleFinalizedMoved":
		f.exec(name+": bundle guard off failed", "ALTER TABLE sync_bundles DISABLE TRIGGER sync_evidence_immutable")
		f.exec(name+": bundle patch failed", "UPDATE sync_bundles SET finalized=finalized+1 WHERE account_id=$1", f.account)
		f.exec(name+": bundle guard on failed", "ALTER TABLE sync_bundles ENABLE TRIGGER sync_evidence_immutable")
	case "BundleSecondMember":
		// A second member of the same bundle, order 2; member 1 is intact.
		f.exec(name+": member insert failed", `INSERT INTO sync_bundle_operations (account_id,bundle_id,member_order,operation_id,atomic_group)
			SELECT account_id,bundle_id,2,operation_id,atomic_group FROM sync_bundle_operations WHERE account_id=$1`, f.account)
	case "BundleOriginal":
		// The bundle is immutable evidence (0001:318); the owner sets its
		// guard aside for the one write inside the leaf's transaction. (A
		// bundle cannot be unsealed at all: CHECK(sealed), 0001:181.)
		f.exec(name+": bundle guard off failed", "ALTER TABLE sync_bundles DISABLE TRIGGER sync_evidence_immutable")
		f.exec(name+": bundle patch failed", "UPDATE sync_bundles SET origin_class='original' WHERE account_id=$1", f.account)
		f.exec(name+": bundle guard on failed", "ALTER TABLE sync_bundles ENABLE TRIGGER sync_evidence_immutable")
	case "CounterMoved":
		f.exec(name+": counter patch failed", "UPDATE sync_finalized_counter SET last_finalized=last_finalized+1 WHERE account_id=$1", f.account)
	case "PreferenceDocumentChanged", "PreferenceTimeMoved":
		set := map[string]string{"PreferenceDocumentChanged": `prefs='{"marker":"other"}'`,
			"PreferenceTimeMoved": "updated_at=updated_at+interval '1 microsecond'"}[name]
		f.observeToggleOriginal(false, name+": original right off failed")
		f.exec(name+": preference patch failed", "UPDATE agent_dashboard_preferences SET "+set+" WHERE account_id=$1", f.account)
		f.observeToggleOriginal(true, name+": original right on failed")
	case "TouchTimeAhead", "TouchTimeBehind":
	default:
		f.t.Fatal("unknown reserve exact leaf: " + name)
	}
	f.reserveRefused(a, "D0003", message, name+": the stage that is not exact was not refused D0003")
}

const syncDReserveStreamNames = `FrontierBeyond OutboxOnAbsentCounter PrefixBroken PrefixMissing CounterAtMaximum
	PeerStreamIgnored FrontierBeyondPrefixMissing FrontierAtMaximumBeyond`

// syncDReserveStreamLeaves (R19, R20; matrix row 68): a contradictory
// frontier or prefix is D0002 history_unverified and nothing is written.
func syncDReserveStreamLeaves(f syncDBindingFixture, name string) {
	state, message := "D0002", syncDRsvFrontier
	switch name {
	case "FrontierBeyond":
		f.reserveCounter(syncDRsvStream, 1, name)
		f.reserveChain(syncDRsvStream, 2, name)
	case "OutboxOnAbsentCounter":
		f.reserveChain(syncDRsvStream, 1, name)
	case "PrefixBroken":
		f.reserveCounter(syncDRsvStream, 2, name)
		f.reserveMember(syncDRsvStream, 1, make([]byte, 32), name)
		f.reserveMember(syncDRsvStream, 2, make([]byte, 32), name)
		message = syncDRsvPrefix
	case "PrefixMissing":
		f.reserveCounter(syncDRsvStream, 2, name)
		f.reserveChain(syncDRsvStream, 1, name)
		message = syncDRsvPrefix
	case "FrontierBeyondPrefixMissing":
		// Wrong for R19 and R20 at once (A115 B6): the counter at 1 with
		// member 2 and no member 1. The frontier is checked first: R19's
		// message, never the prefix walk's.
		f.reserveCounter(syncDRsvStream, 1, name)
		f.reserveMember(syncDRsvStream, 2, make([]byte, 32), name)
	case "FrontierAtMaximumBeyond":
		// The counter one below the maximum with a member at the maximum and
		// none before it: R19's message again.
		f.reserveCounter(syncDRsvStream, 9223372036854775806, name)
		f.reserveMember(syncDRsvStream, 9223372036854775807, make([]byte, 32), name)
	case "CounterAtMaximum":
		// No chain of that length exists: the prefix helper refuses at its
		// first member before the counter's bound is reached (R21, A84).
		f.reserveCounter(syncDRsvStream, 9223372036854775807, name)
		message = syncDRsvPrefix
	case "PeerStreamIgnored":
		// A peer account's counter and members on the same stream name are
		// not this account's: an absent counter with a member is refused
		// only on the account's own stream; here the account's own stream
		// is empty and its own member beyond the frontier is refused.
		p := f.peer(name + ": peer seed")
		p.reserveCounter(syncDRsvStream, 3, name+": peer")
		p.reserveChain(syncDRsvStream, 3, name+": peer")
		in := f.reserveReady(nil, name)
		out := f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, out.ordinal == 1 && out.previous == syncDRsvZeroHex, name+": the peer account's stream changed this account's ordinal")
		return
	default:
		f.t.Fatal("unknown reserve stream leaf: " + name)
	}
	in := f.reserveReady(nil, name)
	f.reserveRefused(f.reserveArgs(in), state, message, name+": the contradictory stream was not refused D0002")
}

const syncDReserveTouchTextNames = `SixDigits NineDigitsNoZone NineDigitsPlusZero SpaceForT TenDigits TrailingText
	OtherZoneSameInstant`

// syncDReserveTouchTextLeaves (R17, A115 B1): the touch's time text outside
// its writer's grammar (sync_d_stage's touch, nine digits and Z), written by
// the owner into the journal and the same effect into the bundle's copy, so
// that R16 holds: D0003 with R17's message. The first six keep the row's
// microseconds in their first 26 characters; the seventh is the same instant
// in another zone, whose first 26 characters are another instant.
func syncDReserveTouchTextLeaves(f syncDBindingFixture, name string) {
	text := map[string]string{
		"SixDigits":            "2026-03-04T05:06:07.123456Z",
		"NineDigitsNoZone":     "2026-03-04T05:06:07.123456000",
		"NineDigitsPlusZero":   "2026-03-04T05:06:07.123456000+00",
		"SpaceForT":            "2026-03-04 05:06:07.123456000Z",
		"TenDigits":            "2026-03-04T05:06:07.1234560000Z",
		"TrailingText":         "2026-03-04T05:06:07.123456000Zextra",
		"OtherZoneSameInstant": "2026-03-04T06:06:07.123456000+01:00",
	}[name]
	syncDAssert(f.t, text != "", "unknown reserve touch text leaf: "+name)
	in := f.reserveReady(nil, name)
	f.exec(name+": touch text patch failed", `UPDATE sync_tx_touches SET semantic_effect=jsonb_set(semantic_effect,'{touch,updated_at}',to_jsonb($3::text))
		WHERE account_id=$1 AND tx_id=$2 AND touch_id=1`, f.account, f.xid, text)
	f.exec(name+": bundle guard off failed", "ALTER TABLE sync_bundles DISABLE TRIGGER sync_evidence_immutable")
	f.exec(name+": bundle copy failed", `UPDATE sync_bundles AS b SET semantic_effects=jsonb_build_array(t.semantic_effect)
		FROM sync_tx_touches AS t WHERE b.account_id=$1 AND b.bundle_id=decode($2,'hex') AND t.account_id=$1 AND t.tx_id=$3 AND t.touch_id=1`,
		f.account, syncDOp, f.xid)
	f.exec(name+": bundle guard on failed", "ALTER TABLE sync_bundles ENABLE TRIGGER sync_evidence_immutable")
	f.reserveRefused(f.reserveArgs(in), "D0003", syncDRsvTouchTime, name+": the touch text outside its grammar was not refused by R17")
}

const syncDReserveCapsuleNames = `ObservedMissing IssuerMissing EffectiveMissing`

// syncDReserveCapsuleLeaves (A115 B4): a capsule member the owner removes.
// The observation is one the reserve parses itself (R8, D0003); the issuer
// and the effective origin are found missing by a comparison (R11, R12),
// which answers D0001 as sync_d_require does for the capsule's other members.
func syncDReserveCapsuleLeaves(f syncDBindingFixture, name string) {
	in := f.reserveReady(nil, name)
	switch name {
	case "ObservedMissing":
		f.patchRemove(name+": observed removal failed", "{observed}")
		f.reserveRefused(f.reserveArgs(in), "D0003", syncDRsvStagedBad, name+": the capsule without its observation was not refused D0003")
	case "IssuerMissing":
		f.patchRemove(name+": issuer removal failed", "{issuer}")
		f.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvIssuer, name+": the capsule without its issuer was not refused as not bound")
	case "EffectiveMissing":
		f.patchRemove(name+": effective removal failed", "{effective}")
		f.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvOriginal, name+": the capsule without its effective origin was not refused as not staged")
	default:
		f.t.Fatal("unknown reserve capsule leaf: " + name)
	}
}
