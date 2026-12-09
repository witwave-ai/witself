package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// The refusal tables of TestSyncDAdmissionSQL/Finish. Each case starts from
// a binding the real routines moved to reserved (finishReady) and the
// default arguments over it (finishArgs), changes one thing, and states the
// exact refusal (or "" for an accepted call). A refused call leaves the
// phase reserved. The clause each case reaches is named in its comment by
// the sheet's numbers (N1 to N22).

// syncDFinishCapsule sets one member of the stored capsule at a dotted path
// (valueJSON; "" removes it).
func syncDFinishCapsule(name, path, valueJSON, state, message string) syncDFinishCase {
	return syncDFinishCase{name: name, state: state, message: message,
		change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
			f.finishCapsuleSet(name+": capsule patch failed", strings.Split(path, "."), valueJSON)
		}}
}

// syncDFinishArg changes the arguments.
func syncDFinishArg(name string, set func(a *syncDFinishArgs), state, message string) syncDFinishCase {
	return syncDFinishCase{name: name, state: state, message: message,
		change: func(_ syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, _ map[string]any) { set(a) }}
}

// syncDFinishBody sets one member of the body at a dotted path (value, or
// syncDFinishDrop to remove it).
func syncDFinishBody(name, path string, value any, state, message string) syncDFinishCase {
	return syncDFinishCase{name: name, state: state, message: message,
		change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, body map[string]any) {
			syncDAssert(f.t, syncDFinishSet(body, path, value), name+": the body has no member "+path)
		}}
}

// syncDFinishObject sets one member of the outcome Y or the original O
// (value, or syncDFinishDrop to remove it).
func syncDFinishObject(name string, outcome bool, key string, value any, state, message string) syncDFinishCase {
	return syncDFinishCase{name: name, state: state, message: message,
		change: func(f syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, _ map[string]any) {
			m := a.original.(syncDOpenObject)
			if outcome {
				m = a.outcome.(syncDOpenObject)
			}
			if _, drop := value.(syncDFinishDrop); drop {
				_, had := m[key]
				syncDAssert(f.t, had, name+": the object has no member "+key)
				delete(m, key)
				return
			}
			m[key] = value
		}}
}

const (
	syncDFinishDigits64 = "1111111111111111111111111111111111111111111111111111111111111111"
	syncDFinishUpper64  = "ABABABABABABABABABABABABABABABABABABABABABABABABABABABABABABABAB"
	syncDFinishOther64  = "1212121212121212121212121212121212121212121212121212121212121212"
)

func syncDFinishRightsCases() []syncDFinishCase {
	return []syncDFinishCase{
		// N1: the right inspect, read by sync_d_require.
		{name: "InspectOff", state: "D0001", message: syncDFinDenied,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.capability("preferences.d.inspect")
			}},
		// N5: the right new of the ordinary class, read again here.
		{name: "NewOff", state: "D0001", message: syncDFinDenied,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.capability("preferences.d.new")
			}},
	}
}

func syncDFinishDispositionCases() []syncDFinishCase {
	return append([]syncDFinishCase{
		// N3: the disposition outside its writer's vocabulary (D0003).
		syncDFinishCapsule("Absent", "disposition", "", "D0003", syncDFinDisposition),
		syncDFinishCapsule("Null", "disposition", "null", "D0003", syncDFinDisposition),
		syncDFinishCapsule("Number", "disposition", "1", "D0003", syncDFinDisposition),
		syncDFinishCapsule("Unknown", "disposition", `"present"`, "D0003", syncDFinDisposition),
		// N4: a disposition the open writes but no class of the finish has.
		syncDFinishCapsule("Legacy", "disposition", `"legacy"`, "D0001", syncDFinNoBranch),
		syncDFinishCapsule("SourceOnly", "disposition", `"source_only"`, "D0001", syncDFinNoBranch),
	}, syncDFinishCapsule("Empty", "disposition", `""`, "D0003", syncDFinDisposition))
}

func syncDFinishTargetCases() []syncDFinishCase {
	return append([]syncDFinishCase{
		// N6 (M64 at /Finish): the target is the opened one.
		syncDFinishArg("RealmOther", func(a *syncDFinishArgs) { a.realm = a.realm.(string) + ".other" }, "D0001", syncDFinNotOpened),
		syncDFinishArg("AgentOther", func(a *syncDFinishArgs) { a.agent = a.agent.(string) + ".other" }, "D0001", syncDFinNotOpened),
		syncDFinishArg("RealmNull", func(a *syncDFinishArgs) { a.realm = nil }, "D0001", syncDFinNotOpened),
		syncDFinishArg("AgentNull", func(a *syncDFinishArgs) { a.agent = nil }, "D0001", syncDFinNotOpened),
		// M63 at /Finish: the operation is the bound one (sync_d_require
		// compares it with the binding's); another operation of the same
		// account is refused before anything reads it.
		syncDFinishArg("OperationOther", func(a *syncDFinishArgs) { a.op = syncDPeerOp }, "D0001", syncDFinDenied),
	}, syncDFinishTargetMemberCases()...)
}

func syncDFinishClassCases() []syncDFinishCase {
	return []syncDFinishCase{
		// N9: a reservation without a staged effect is the class F.
		syncDFinishCapsule("FStagedFalse", "reservation.staged", "false", "D0001", syncDFinNoRefusal),
		// N5: a terminal disposition is the class U, refused after its right.
		syncDFinishCapsule("UTerminal", "disposition", `"terminal"`, "D0001", syncDFinNoReuse),
		{name: "UTerminalWithoutReuse", state: "D0001", message: syncDFinDenied,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.finishCapsuleSet("UTerminalWithoutReuse: capsule patch failed", []string{"disposition"}, `"terminal"`)
				f.capability("preferences.d.reuse")
			}},
		// The class U reads the right reuse, not new: the first right the
		// finish reads is inspect, and new is the ordinary class's alone.
		{name: "UTerminalWithoutNew", state: "D0001", message: syncDFinNoReuse,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.finishCapsuleSet("UTerminalWithoutNew: capsule patch failed", []string{"disposition"}, `"terminal"`)
				f.capability("preferences.d.new")
			}},
	}
}

func syncDFinishReservationCases() []syncDFinishCase {
	r := func(name, path, value string) syncDFinishCase {
		return syncDFinishCapsule(name, path, value, "D0003", syncDFinReservation)
	}
	// both sets a member of the reservation and the member of another part
	// of the capsule that the routine compares it with to one value, so that
	// only the reservation's own grammar can refuse (an equality with that
	// part then holds). The two names differ where the parts name the member
	// differently: the reservation's stream is the issuer's authority_stream
	// (0004:2787, :2867; FIN2-F3). The capsule is read back at both paths
	// (FIN2-F1): a patch that missed its member would leave the equality, or
	// the extra-member check, to refuse with the same text.
	both := func(name, other, member, reserved, value string) syncDFinishCase {
		return syncDFinishCase{name: name, state: "D0003", message: syncDFinReservation,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.finishCapsuleSet(name+": capsule patch failed", []string{other, member}, value)
				f.finishCapsuleSet(name+": reservation patch failed", []string{"reservation", reserved}, value)
				var holds bool
				syncDAssert(f.t, f.tx.QueryRowContext(context.Background(), `SELECT manifest_version::jsonb #> $2::text[] = $4::jsonb
					AND manifest_version::jsonb #> $3::text[] = $4::jsonb FROM sync_writer_capabilities
					WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`,
					f.account, "{"+other+","+member+"}", "{reservation,"+reserved+"}", value).Scan(&holds) == nil && holds,
					name+": the two patches do not both hold the row's value")
			}}
	}
	cases := []syncDFinishCase{
		// N8: the reservation as an object of its ten members.
		r("Absent", "reservation", ""), r("Null", "reservation", "null"), r("String", "reservation", `"reserved"`),
		r("Array", "reservation", "[]"),
		r("BranchAbsent", "reservation.branch", ""), r("StreamAbsent", "reservation.stream", ""),
		r("OrdinalAbsent", "reservation.ordinal", ""), r("SettledAbsent", "reservation.settled_at", ""),
		r("PreviousAbsent", "reservation.previous_prefix", ""), r("KeyAbsent", "reservation.comparison_key_id", ""),
		r("InputAbsent", "reservation.input", ""), r("ConflictingAbsent", "reservation.conflicting_commitment", ""),
		r("StagedAbsent", "reservation.staged", ""), r("DecisionAbsent", "reservation.decision", ""),
		r("ExtraMember", "reservation.witness", "null"),
		r("BranchReuse", "reservation.branch", `"reuse"`), r("BranchNumber", "reservation.branch", "0"),
		r("StreamOther", "reservation.stream", `"other-stream"`),
		// The reserved stream of another type, the bound issuer's stream the
		// same value (B1, A124): only N8's type check refuses.
		both("StreamNumberAsIssuer", "issuer", "authority_stream", "stream", "5"),
		both("StreamObjectAsIssuer", "issuer", "authority_stream", "stream", `{"stream":"`+syncDRsvStream+`"}`),
		r("OrdinalNumber", "reservation.ordinal", "1"), r("OrdinalZero", "reservation.ordinal", `"0"`),
		r("OrdinalLeadingZero", "reservation.ordinal", `"01"`),
		r("OrdinalTwentyDigits", "reservation.ordinal", `"10000000000000000000"`),
		r("OrdinalAboveBigint", "reservation.ordinal", `"9223372036854775808"`),
		r("SettledNumber", "reservation.settled_at", "5"), r("SettledNull", "reservation.settled_at", "null"),
		r("SettledHour24", "reservation.settled_at", `"2026-01-01T24:00:00.000000Z"`),
		r("SettledMilliseconds", "reservation.settled_at", `"2026-01-01T00:00:00.000Z"`),
		r("PreviousDigitsNumber", "reservation.previous_prefix", syncDFinishDigits64),
		r("PreviousUpper", "reservation.previous_prefix", `"`+syncDFinishUpper64+`"`),
		r("PreviousShort", "reservation.previous_prefix", `"`+strings.Repeat("00", 31)+`"`),
		both("KeyEmptyAsStaged", "staged", "comparison_key_id", "comparison_key_id", `""`),
		both("KeyNumberAsStaged", "staged", "comparison_key_id", "comparison_key_id", "5"),
		r("KeyNotStaged", "reservation.comparison_key_id", `"other-key"`),
		both("InputUpperAsStaged", "staged", "input", "input", `"`+syncDFinishUpper64+`"`),
		both("InputDigitsNumberAsStaged", "staged", "input", "input", syncDFinishDigits64),
		r("InputNotStaged", "reservation.input", `"`+syncDFinishOther64+`"`),
		r("ConflictingString", "reservation.conflicting_commitment", `"`+syncDFinishOther64+`"`),
		r("StagedString", "reservation.staged", `"true"`), r("StagedNull", "reservation.staged", "null"),
		// N10: the decision as sync_d_reserve wrote it.
		r("DecisionNull", "reservation.decision", "null"), r("DecisionString", "reservation.decision", `"applied"`),
		r("DecisionArray", "reservation.decision", "[]"),
		r("DecisionStatusAbsent", "reservation.decision.status", ""),
		r("DecisionReasonAbsent", "reservation.decision.reason", ""),
		r("DecisionCausalAbsent", "reservation.decision.causal", ""),
		r("DecisionResultAbsent", "reservation.decision.result", ""),
		r("DecisionExtra", "reservation.decision.extra", "null"),
		r("DecisionStatusRejected", "reservation.decision.status", `"rejected"`),
		r("DecisionReasonOther", "reservation.decision.reason", `"duplicate"`),
		r("DecisionResultNull", "reservation.decision.result", "null"),
		r("DecisionResultDigitsNumber", "reservation.decision.result", syncDFinishDigits64),
		r("DecisionResultUpper", "reservation.decision.result", `"`+strings.ToUpper(hex.EncodeToString(syncDFinishResult))+`"`),
		r("DecisionResultShort", "reservation.decision.result", `"`+strings.Repeat("cd", 31)+`"`),
		r("DecisionCausalNull", "reservation.decision.causal", "null"),
		r("DecisionCausalOtherGeneration", "reservation.decision.causal.object_generation", `"`+strings.Repeat("a2", 16)+`"`),
		r("DecisionCausalOtherOperation", "reservation.decision.causal.operation_id", `"`+syncDPeerOp+`"`),
		r("DecisionCausalOtherKind", "reservation.decision.causal.kind", `"preference_refusal"`),
		r("DecisionCausalExtra", "reservation.decision.causal.extra", "null"),
	}
	// A71: the ordinal at its writer's bound passes N8; the counter is then
	// not the reserved one (N22).
	cases = append(cases, syncDFinishCase{name: "OrdinalAtBigint", state: "D0002", message: syncDFinContradiction,
		change: func(f syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, body map[string]any) {
			const top = "9223372036854775807"
			f.finishCapsuleSet("OrdinalAtBigint: capsule patch failed", []string{"reservation", "ordinal"}, `"`+top+`"`)
			a.outcome.(syncDOpenObject)["ordinal"] = top
			body["acceptance_ordinal"] = top
		}})
	// A83: a settlement of the grammar that is no date: the cast fails and
	// the routine's last handler says the stored binding is broken.
	cases = append(cases, syncDFinishCapsule("SettledNotADate", "reservation.settled_at", `"2026-02-30T00:00:00.000000Z"`, "D0003", syncDFinCast))
	// The reserved settlement in another form of the same instant: SQL
	// compares instants elsewhere, the reservation's grammar refuses it.
	cases = append(cases, syncDFinishCase{name: "SettledOffsetForm", state: "D0003", message: syncDFinReservation,
		change: func(f syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, _ map[string]any) {
			form := strings.TrimSuffix(a.settled.(string), "Z") + "+00:00"
			f.finishCapsuleSet("SettledOffsetForm: capsule patch failed", []string{"reservation", "settled_at"}, `"`+form+`"`)
		}})
	return append(cases, syncDFinishReservationMemberCases()...)
}

func syncDFinishShapeCases() []syncDFinishCase {
	shape := func(name string, set func(a *syncDFinishArgs)) syncDFinishCase {
		return syncDFinishArg(name, set, "D0003", syncDFinShape)
	}
	o := func(name, key string, value any) syncDFinishCase {
		return syncDFinishObject(name, false, key, value, "D0003", syncDFinShape)
	}
	y := func(name, key string, value any) syncDFinishCase {
		return syncDFinishObject(name, true, key, value, "D0003", syncDFinShape)
	}
	epoch := func(name, lifecycle, state, message string) syncDFinishCase {
		return syncDFinishArg(name, func(a *syncDFinishArgs) {
			a.outcome.(syncDOpenObject)["issuer_lifecycle_epoch"] = lifecycle
			a.outcome.(syncDOpenObject)["issuer_authority_epoch"] = `{"epoch":"` + lifecycle + `","scope":"account"}`
		}, state, message)
	}
	pad := func(raw any, n int) []byte {
		b := raw.([]byte)
		return append(append([]byte{}, b...), bytes.Repeat([]byte(" "), n-len(b))...)
	}
	return append([]syncDFinishCase{
		// N11, O: as sync_d_reserve validates it.
		shape("OriginalNull", func(a *syncDFinishArgs) { a.original = nil }),
		shape("OriginalArray", func(a *syncDFinishArgs) { a.original = "[]" }),
		shape("OriginalString", func(a *syncDFinishArgs) { a.original = `"original"` }),
		o("OriginalKeyAbsent", "comparison_key_id", syncDFinishDrop{}),
		o("OriginalExtra", "extra", "x"),
		o("OriginalSequenceNumber", "original_sequence", 8),
		o("OriginalMarkerUpper", "original_restore_marker", syncDFinishUpper64[:32]),
		o("OriginalMarkerShort", "original_restore_marker", strings.Repeat("22", 15)),
		o("OriginalLifecycleLeadingZero", "original_lifecycle_epoch", "00"),
		o("OriginalLifecycleAboveSafe", "original_lifecycle_epoch", "9007199254740992"),
		o("OriginalCaptureZero", "original_capture_epoch", "0"),
		o("OriginalCaptureLeadingZero", "original_capture_epoch", "01"),
		o("OriginalCaptureAboveBigint", "original_capture_epoch", "9223372036854775808"),
		o("OriginalSequenceLeadingZero", "original_sequence", "08"),
		o("OriginalSequenceAboveBigint", "original_sequence", "9223372036854775808"),
		o("OriginalInstallationEmpty", "original_installation", ""),
		o("OriginalReplicaBad", "original_replica", "-replica"),
		o("OriginalLineageBad", "original_write_lineage", "a lineage"),
		o("OriginalKeyEmpty", "comparison_key_id", ""),
		// The bounds of O are admitted: N17 then refuses the other value.
		syncDFinishObject("OriginalLifecycleAtSafe", false, "original_lifecycle_epoch", "9007199254740991", "D0001", syncDFinOriginal),
		syncDFinishObject("OriginalCaptureAtBigint", false, "original_capture_epoch", "9223372036854775807", "D0001", syncDFinOriginal),
		syncDFinishObject("OriginalSequenceAtBigint", false, "original_sequence", "9223372036854775807", "D0001", syncDFinOriginal),
		// N11, Y: H plus the ordinal, the status and the reason.
		shape("OutcomeNull", func(a *syncDFinishArgs) { a.outcome = nil }),
		shape("OutcomeArray", func(a *syncDFinishArgs) { a.outcome = "[]" }),
		y("OutcomeStatusAbsent", "status", syncDFinishDrop{}),
		y("OutcomeOrdinalAbsent", "ordinal", syncDFinishDrop{}),
		y("OutcomeExtra", "extra", "x"),
		y("OutcomeIssuerIdNumber", "issuer_id", 7),
		y("OutcomeIssuerIdBad", "issuer_id", "-issuer"),
		y("OutcomeStreamBad", "authority_stream", "-stream"),
		y("OutcomeSigningKeyBad", "signing_key_id", "-key"),
		y("OutcomeLifecycleLeadingZero", "issuer_lifecycle_epoch", "00"),
		y("OutcomeMarkerUpper", "issuer_restore_marker", syncDFinishUpper64[:32]),
		y("OutcomeOrdinalZero", "ordinal", "0"),
		y("OutcomeOrdinalLeadingZero", "ordinal", "01"),
		y("OutcomeStatusBad", "status", "Accepted"),
		y("OutcomeReasonBad", "reason", "applied!"),
		epoch("OutcomeLifecycleAboveSafe", "9007199254740992", "D0003", syncDFinShape),
		// A leading zero with its own authority epoch: only Y's grammar can
		// refuse it (N15 would answer D0001).
		epoch("OutcomeLifecycleLeadingZeroAsEpoch", "00", "D0003", syncDFinShape),
		y("OutcomeOrdinalAboveBigint", "ordinal", "9223372036854775808"),
		y("OutcomeAuthorityEpochOther", "issuer_authority_epoch", `{"epoch":"1","scope":"account"}`),
		y("OutcomeAuthorityEpochSpaced", "issuer_authority_epoch", `{"epoch": "0", "scope": "account"}`),
		y("OutcomeAuthorityEpochObject", "issuer_authority_epoch", map[string]any{"epoch": "0", "scope": "account"}),
		// The bounds of Y are admitted: N15 and N14 then refuse the value.
		epoch("OutcomeLifecycleAtSafe", "9007199254740991", "D0001", syncDFinIssuer),
		syncDFinishObject("OutcomeOrdinalAtBigint", true, "ordinal", "9223372036854775807", "D0001", syncDFinOrdinal),
		// N11, the byte arguments on both sides of each length.
		shape("InputNull", func(a *syncDFinishArgs) { a.input = nil }),
		shape("Input31", func(a *syncDFinishArgs) { a.input = syncDStgInput[:31] }),
		shape("Input33", func(a *syncDFinishArgs) { a.input = append(append([]byte{}, syncDStgInput...), 0xab) }),
		shape("Result31", func(a *syncDFinishArgs) { a.result = syncDFinishResult[:31] }),
		shape("Result33", func(a *syncDFinishArgs) { a.result = append(append([]byte{}, syncDFinishResult...), 0xcd) }),
		shape("Conflicting31", func(a *syncDFinishArgs) { a.conflicting = bytes.Repeat([]byte{0x12}, 31) }),
		shape("Conflicting33", func(a *syncDFinishArgs) { a.conflicting = bytes.Repeat([]byte{0x12}, 33) }),
		shape("SignatureNull", func(a *syncDFinishArgs) { a.signature = nil }),
		shape("Signature63", func(a *syncDFinishArgs) { a.signature = syncDFinishSignature[:63] }),
		shape("Signature65", func(a *syncDFinishArgs) { a.signature = append(append([]byte{}, syncDFinishSignature...), 0) }),
		shape("SettledNull", func(a *syncDFinishArgs) { a.settled = nil }),
		shape("BodyNull", func(a *syncDFinishArgs) { a.body = nil }),
		shape("BodyEmpty", func(a *syncDFinishArgs) { a.body = []byte{} }),
		shape("BodyAboveBound", func(a *syncDFinishArgs) { a.body = pad(a.body, 65427) }),
		shape("CausalNull", func(a *syncDFinishArgs) { a.causal = nil }),
		shape("CausalEmpty", func(a *syncDFinishArgs) { a.causal = []byte{} }),
		shape("CausalAboveBound", func(a *syncDFinishArgs) { a.causal = pad(a.causal, 65537) }),
	}, syncDFinishShapeEmptyCases()...)
}

func syncDFinishBodyShapeCases() []syncDFinishCase {
	b := func(name string, raw string) syncDFinishCase {
		return syncDFinishArg(name, func(a *syncDFinishArgs) { a.body = []byte(raw) }, "D0003", syncDFinBodyShape)
	}
	c := func(name string, raw string) syncDFinishCase {
		return syncDFinishArg(name, func(a *syncDFinishArgs) { a.causal = []byte(raw) }, "D0003", syncDFinBodyShape)
	}
	m := func(name, path string, value any) syncDFinishCase {
		return syncDFinishBody(name, path, value, "D0003", syncDFinBodyShape)
	}
	return append([]syncDFinishCase{
		// N12: UTF-8 JSON objects, the body of the codec's eleven members.
		b("BodyNotUTF8", "\xff\xfe"), b("BodyNotJSON", "{"), b("BodyScalar", "1"), b("BodyArray", "[]"),
		b("BodyNulCharacter", `{"x":"\u0000"}`),
		m("BodyMemberAbsent", "status", syncDFinishDrop{}), m("BodyExtraMember", "extra", 1),
		m("BodyRecordKindOther", "record_kind", "reuse_refusal"), m("BodyVersionTwo", "receipt_version", 2),
		m("BodyVersionString", "receipt_version", "1"),
		c("CausalNotUTF8", "\xff\xfe"), c("CausalNotJSON", "{"), c("CausalArray", "[]"), c("CausalScalar", "1"),
	}, syncDFinishNestingCases()...)
}

// The nestings of B3 (A124): the body or the causal bytes nested past the
// server's stack limit within their byte bounds, whose parse raises 54001
// (statement_too_complex), and a valid body with an extra member nested
// just under the limit, which parses and is refused by its shape. Each is
// D0003 body shape. Helpers/NestingsMeetTheServersLimit shows on the same
// server that a bare parse raises 54001 for each value past the limit and
// parses the one under it.
const (
	syncDFinishPastDepth  = 31000
	syncDFinishUnderDepth = 15000
)

// syncDFinishNested is a JSON array nested n deep (2n bytes).
func syncDFinishNested(n int) []byte {
	return []byte(strings.Repeat("[", n) + strings.Repeat("]", n))
}

// syncDFinishNestedMember adds the member "extra", nested n deep, to the
// bytes of a JSON object.
func syncDFinishNestedMember(object []byte, n int) []byte {
	out := append([]byte{}, object[:len(object)-1]...)
	out = append(out, `,"extra":`...)
	return append(append(out, syncDFinishNested(n)...), '}')
}

// syncDFinishNesting is one nested value: of the causal bytes or of the
// body, past the limit or under it, built from the default bytes.
type syncDFinishNesting struct {
	name         string
	causal, past bool
	build        func(raw []byte) []byte
}

func syncDFinishNestings() []syncDFinishNesting {
	whole := func([]byte) []byte { return syncDFinishNested(syncDFinishPastDepth) }
	past := func(raw []byte) []byte { return syncDFinishNestedMember(raw, syncDFinishPastDepth) }
	return []syncDFinishNesting{
		{name: "BodyNestedPastLimit", past: true, build: whole},
		{name: "CausalNestedPastLimit", causal: true, past: true, build: whole},
		{name: "BodyMemberNestedUnderLimit", build: func(raw []byte) []byte { return syncDFinishNestedMember(raw, syncDFinishUnderDepth) }},
		{name: "BodyMemberNestedPastLimit", past: true, build: past},
		{name: "CausalMemberNestedPastLimit", causal: true, past: true, build: past},
	}
}

// syncDFinishNestingCases are the nestings as rows of the BodyShape table.
func syncDFinishNestingCases() []syncDFinishCase {
	var cases []syncDFinishCase
	for _, n := range syncDFinishNestings() {
		cases = append(cases, syncDFinishArg(n.name, func(a *syncDFinishArgs) {
			if n.causal {
				a.causal = n.build(a.causal.([]byte))
				return
			}
			a.body = n.build(a.body.([]byte))
		}, "D0003", syncDFinBodyShape))
	}
	return cases
}

func syncDFinishConsistencyCases() []syncDFinishCase {
	y := func(name, key string, value any, message string) syncDFinishCase {
		return syncDFinishObject(name, true, key, value, "D0001", message)
	}
	o := func(name, key string, value any) syncDFinishCase {
		return syncDFinishObject(name, false, key, value, "D0001", syncDFinOriginal)
	}
	body := func(name, path string, value any) syncDFinishCase {
		return syncDFinishBody(name, path, value, "D0001", syncDFinBody)
	}
	at := func(name string, d time.Duration) syncDFinishCase {
		return syncDFinishArg(name, func(a *syncDFinishArgs) { a.settled = syncDFinishPlus(a.settled.(string), d) }, "D0001", syncDFinSettled)
	}
	standard := base64.StdEncoding.EncodeToString(syncDFinishResult)
	causal := func(name, key string, value any) syncDFinishCase {
		return syncDFinishCase{name: name, state: "D0001", message: syncDFinCausal,
			change: func(f syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, _ map[string]any) {
				m := f.finishCausal()
				m[key] = value
				a.causal = syncDFinishJSON(m)
			}}
	}
	return append([]syncDFinishCase{
		// N13, N14 (M97): Y's stream and ordinal against the reservation,
		// alone and together with the body's (whose N20 equality would
		// otherwise mask them).
		y("OutcomeStreamOther", "authority_stream", "other-stream", syncDFinStream),
		y("OutcomeOrdinalOther", "ordinal", "2", syncDFinOrdinal),
		{name: "OutcomeAndBodyStreamOther", state: "D0001", message: syncDFinStream,
			change: func(_ syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, b map[string]any) {
				a.outcome.(syncDOpenObject)["authority_stream"] = "other-stream"
				syncDFinishSet(b, "issuer.authority_stream", "other-stream")
			}},
		{name: "OutcomeAndBodyOrdinalOther", state: "D0001", message: syncDFinOrdinal,
			change: func(_ syncDBindingFixture, _ syncDOpenInput, a *syncDFinishArgs, b map[string]any) {
				a.outcome.(syncDOpenObject)["ordinal"] = "2"
				b["acceptance_ordinal"] = "2"
			}},
		// N15: Y's other issuer members against the bound H.
		y("OutcomeIssuerIdOther", "issuer_id", "other-issuer", syncDFinIssuer),
		y("OutcomeMarkerOther", "issuer_restore_marker", strings.Repeat("33", 16), syncDFinIssuer),
		y("OutcomeSigningKeyOther", "signing_key_id", "other-key", syncDFinIssuer),
		syncDFinishArg("OutcomeEpochOther", func(a *syncDFinishArgs) {
			a.outcome.(syncDOpenObject)["issuer_lifecycle_epoch"] = "1"
			a.outcome.(syncDOpenObject)["issuer_authority_epoch"] = `{"epoch":"1","scope":"account"}`
		}, "D0001", syncDFinIssuer),
		// N16 (M93): the reserved settlement to the microsecond.
		at("SettledMicroLater", time.Microsecond), at("SettledMicroEarlier", -time.Microsecond),
		syncDFinishArg("SettledClock", func(a *syncDFinishArgs) { a.settled = "now" }, "D0001", syncDFinSettled),
		// N17: O against the effective I and the reserved key.
		o("OriginalSequenceOther", "original_sequence", "9"),
		o("OriginalMarkerOther", "original_restore_marker", strings.Repeat("33", 16)),
		o("OriginalKeyOther", "comparison_key_id", "other-key"),
		// N18: the first digest; no conflicting digest on the ordinary branch.
		syncDFinishArg("InputOther", func(a *syncDFinishArgs) { a.input = bytes.Repeat([]byte{0x12}, 32) }, "D0001", syncDFinInput),
		syncDFinishArg("ConflictingGiven", func(a *syncDFinishArgs) { a.conflicting = bytes.Repeat([]byte{0x12}, 32) }, "D0001", syncDFinConflicting),
		// N19: Y's outcome, the result and the causal object.
		y("OutcomeStatusOther", "status", "rejected", syncDFinOutcome),
		y("OutcomeReasonOther", "reason", "duplicate", syncDFinOutcome),
		syncDFinishArg("ResultOther", func(a *syncDFinishArgs) { a.result = bytes.Repeat([]byte{0x12}, 32) }, "D0001", syncDFinResult),
		syncDFinishArg("ResultNull", func(a *syncDFinishArgs) { a.result = nil }, "D0001", syncDFinResult),
		causal("CausalOtherGeneration", "object_generation", strings.Repeat("a2", 16)),
		causal("CausalOtherOperation", "operation_id", syncDPeerOp),
		causal("CausalExtraMember", "extra", "x"),
		// N20: each member of the parsed body against the bound data.
		body("BodySubjectOther", "subject.family", "other"),
		body("BodyIssuerStreamOther", "issuer.authority_stream", "other-stream"),
		body("BodyIssuerIdOther", "issuer.issuer_id", "other-issuer"),
		body("BodyIssuerSigningKeyOther", "issuer.signing_key_id", "other-key"),
		body("BodyIssuerEpochOther", "issuer.authority_epoch.epoch", "1"),
		body("BodyIssuerScopeOther", "issuer.authority_epoch.scope", "realm"),
		body("BodyIssuerLifecycleOther", "issuer.incarnation.lifecycle_epoch", "1"),
		body("BodyIssuerMarkerOther", "issuer.incarnation.restore_marker", strings.Repeat("33", 16)),
		body("BodyIssuerExtra", "issuer.extra", "x"),
		body("BodyOrdinalOther", "acceptance_ordinal", "2"),
		body("BodyOrdinalNumber", "acceptance_ordinal", 1),
		body("BodyStatusOther", "status", "rejected"),
		body("BodyReasonOther", "reason", "duplicate"),
		body("BodyKeyOther", "comparison_key_id", "other-key"),
		body("BodyInputPadded", "input_commitment", syncDFinishB64(syncDStgInput)+"="),
		body("BodyInputHex", "input_commitment", hex.EncodeToString(syncDStgInput)),
		body("BodyResultStandard", "result_commitment", strings.TrimRight(standard, "=")),
		body("BodyResultPadded", "result_commitment", syncDFinishB64(syncDFinishResult)+"="),
		body("BodyResultNull", "result_commitment", nil),
		body("BodyCausalOther", "causal_result.operation_id", syncDPeerOp),
	}, syncDFinishConsistencyMemberCases()...)
}

// finishForge has the owner write one evidence relation with its guard set
// aside for the statement, as the reserve's leaves do (rsvEvidence: the
// trigger suspended, or on sync_operations, whose staged row holds a
// pending deferred event, the session's triggers).
func (f syncDBindingFixture) finishForge(site, table, statement string, args ...any) {
	f.t.Helper()
	f.rsvEvidence(table, site+": forged write failed", statement, args...)
}

func syncDFinishExactCases() []syncDFinishCase {
	op := func(name, set string) syncDFinishCase {
		return syncDFinishCase{name: name, state: "D0003", message: syncDFinNotExact,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				f.finishForge(name, "sync_operations", "UPDATE sync_operations SET "+set+" WHERE account_id=$1 AND operation_id=decode($2,'hex')",
					f.account, syncDOp)
			}}
	}
	return []syncDFinishCase{
		// N21: the sealed operation row, terminal, under the reserved key and
		// first digest (an owner's write after the reserve).
		op("NotTerminal", "admission_state='staged', receipt_ref=NULL"),
		op("KeyOther", "comparison_key_id='other-key'"),
		op("InputOther", "input_commitment=decode(repeat('12',32),'hex')"),
	}
}

func syncDFinishStreamCases() []syncDFinishCase {
	s := func(name string, after func(f syncDBindingFixture)) syncDFinishCase {
		return syncDFinishCase{name: name, state: "D0002", message: syncDFinContradiction,
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) { after(f) }}
	}
	cases := []syncDFinishCase{
		// N22: the counter, the frontier and the previous member as reserved
		// (an owner's write after the reserve, under the caller's own locks).
		s("CounterPlanted", func(f syncDBindingFixture) { f.reserveCounter(syncDRsvStream, 1, "CounterPlanted") }),
		s("MemberAppended", func(f syncDBindingFixture) { f.reserveMember(syncDRsvStream, 1, make([]byte, 32), "MemberAppended") }),
		s("MemberBeyond", func(f syncDBindingFixture) { f.reserveMember(syncDRsvStream, 7, make([]byte, 32), "MemberBeyond") }),
		s("PreviousPrefixOther", func(f syncDBindingFixture) {
			f.finishCapsuleSet("PreviousPrefixOther: capsule patch failed", []string{"reservation", "previous_prefix"}, `"`+syncDFinishOther64+`"`)
		}),
		// W3: a counter the stream holds at 0 (seeded before the binding
		// opens) is moved to 1, not created again.
		{name: "CounterAtZeroAccepted", seed: func(f syncDBindingFixture) { f.reserveCounter(syncDRsvStream, 0, "CounterAtZeroAccepted") },
			change: func(syncDBindingFixture, syncDOpenInput, *syncDFinishArgs, map[string]any) {}},
	}
	return append(cases, syncDFinishStreamOverChain()...)
}

// syncDFinishStreamOverChain are the Stream leaves over a counter at 2 and
// the linked members 1 and 2, seeded before the binding opens.
func syncDFinishStreamOverChain() []syncDFinishCase {
	chain := func(name string) func(f syncDBindingFixture) {
		return func(f syncDBindingFixture) {
			f.reserveCounter(syncDRsvStream, 2, name)
			f.reserveChain(syncDRsvStream, 2, name)
		}
	}
	s := func(name, state, message, statement string) syncDFinishCase {
		return syncDFinishCase{name: name, state: state, message: message, seed: chain(name),
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				if statement != "" {
					f.exec(name+": counter write failed", statement, f.account, syncDRsvStream)
				}
			}}
	}
	return []syncDFinishCase{
		s("ChainCounterMovedUp", "D0002", syncDFinContradiction, "UPDATE sync_acceptance_counter SET last_accepted=3 WHERE account_id=$1 AND issuer_stream=$2"),
		s("ChainCounterMovedDown", "D0002", syncDFinContradiction, "UPDATE sync_acceptance_counter SET last_accepted=1 WHERE account_id=$1 AND issuer_stream=$2"),
		s("ChainCounterDeleted", "D0002", syncDFinContradiction, "DELETE FROM sync_acceptance_counter WHERE account_id=$1 AND issuer_stream=$2"),
		{name: "ChainPreviousIsFirstMember", state: "D0002", message: syncDFinContradiction, seed: chain("ChainPreviousIsFirstMember"),
			change: func(f syncDBindingFixture, _ syncDOpenInput, _ *syncDFinishArgs, _ map[string]any) {
				var first []byte
				err := f.tx.QueryRowContext(context.Background(), `SELECT prefix_commitment FROM sync_publication_outbox
					WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=1`, f.account, syncDRsvStream).Scan(&first)
				syncDAssert(f.t, err == nil && len(first) == 32, "ChainPreviousIsFirstMember: the first member is unavailable")
				f.finishCapsuleSet("ChainPreviousIsFirstMember: capsule patch failed", []string{"reservation", "previous_prefix"},
					`"`+hex.EncodeToString(first)+`"`)
			}},
		// The counter at 2 and its members, untouched: accepted at 3.
		s("ChainAccepted", "", "", ""),
	}
}

// syncDFinishGate is one leaf of the completion trigger as the gatekeeper:
// after an accepted finish, the owner forges one row, column or capsule
// member the done branch reads (0004:660-729), and COMMIT is refused.
type syncDFinishGate struct {
	name  string
	forge func(f syncDBindingFixture, a syncDFinishArgs)
}

func syncDFinishGateCases() []syncDFinishGate {
	receipt := func(name, set string, args ...any) syncDFinishGate {
		return syncDFinishGate{name: name, forge: func(f syncDBindingFixture, _ syncDFinishArgs) {
			f.finishForge(name, "sync_receipts", "UPDATE sync_receipts SET "+set+" WHERE account_id=$1", append([]any{f.account}, args...)...)
		}}
	}
	// receiptVia plants the verifier row a forged locator needs (the
	// receipt's foreign key), then forges the receipt.
	receiptVia := func(name, issuer, stream, key, set string) syncDFinishGate {
		return syncDFinishGate{name: name, forge: func(f syncDBindingFixture, _ syncDFinishArgs) {
			f.verifierSeed(name+": forged locator's verifier row failed", f.account, issuer, stream, key, syncDVerifierSibling, false)
			f.finishForge(name, "sync_receipts", "UPDATE sync_receipts SET "+set+" WHERE account_id=$1", f.account)
		}}
	}
	member := func(name, set string) syncDFinishGate {
		return syncDFinishGate{name: name, forge: func(f syncDBindingFixture, _ syncDFinishArgs) {
			f.finishForge(name, "sync_publication_outbox", "UPDATE sync_publication_outbox SET "+set+" WHERE account_id=$1", f.account)
		}}
	}
	// capsule forges one member of the bound capsule and reads it back
	// (FIN2-F1): a patch at another path would be refused by the identity
	// guard (0004:625), with the done branch's text, and not by the branch.
	capsule := func(name, member, valueJSON string) syncDFinishGate {
		return syncDFinishGate{name: name, forge: func(f syncDBindingFixture, _ syncDFinishArgs) {
			f.finishCapsuleSet(name+": capsule patch failed", strings.Split(member, "."), valueJSON)
			var holds bool
			syncDAssert(f.t, f.tx.QueryRowContext(context.Background(), `SELECT CASE WHEN $3 = '' THEN manifest_version::jsonb #> $2::text[] IS NULL
				ELSE manifest_version::jsonb #> $2::text[] = nullif($3, '')::jsonb END FROM sync_writer_capabilities
				WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`,
				f.account, "{"+strings.ReplaceAll(member, ".", ",")+"}", valueJSON).Scan(&holds) == nil && holds,
				name+": the forged member does not hold the row's value")
		}}
	}
	return []syncDFinishGate{
		receipt("ReceiptSettledEarlier", "settled_at = settled_at - interval '1 microsecond'"),
		receipt("ReceiptOrdinalOther", "acceptance_ordinal = 2"),
		receipt("ReceiptAuthorityEpochOther", `issuer_authority_epoch = '{"epoch":"1","scope":"account"}'`),
		receipt("ReceiptBodyOther", "canonical_body = canonical_body || ' '::bytea"),
		receipt("ReceiptSignatureOther", "signed_bytes = decode(repeat('ab',64),'hex')"),
		receiptVia("ReceiptIssuerOther", "other-issuer", syncDRsvStream, "fixture-key", "issuer_id = 'other-issuer'"),
		receiptVia("ReceiptStreamOther", "fixture-issuer", "other-stream", "fixture-key", "authority_stream = 'other-stream'"),
		receiptVia("ReceiptSigningKeyOther", "fixture-issuer", syncDRsvStream, "other-key", "signing_key_id = 'other-key'"),
		member("MemberDescriptorOther", "prefix_members = set_byte(prefix_members, 113, (get_byte(prefix_members, 113) + 1) % 256)"),
		member("MemberCommitmentOther", "prefix_commitment = decode(repeat('12',32),'hex')"),
		member("MemberOrdinalOther", "through_ordinal = 2"),
		member("MemberStreamOther", "issuer_stream = 'other-stream'"),
		member("MemberOperationNull", "operation_id = NULL"),
		member("MemberProofKindOther", "proof_kind = 'control'"),
		member("MemberPinned", "state = 'pinned', witness_proof_ref = 'witness'"),
		{name: "MemberGone", forge: func(f syncDBindingFixture, _ syncDFinishArgs) {
			f.finishForge("MemberGone", "sync_publication_outbox", "DELETE FROM sync_publication_outbox WHERE account_id=$1", f.account)
		}},
		capsule("ReservationStreamOther", "reservation.stream", `"other-stream"`),
		capsule("ReservationOrdinalOther", "reservation.ordinal", `"2"`),
		capsule("ReservationSettledOther", "reservation.settled_at", `"2026-01-01T00:00:00.000000Z"`),
		capsule("ReservationPreviousOther", "reservation.previous_prefix", `"`+syncDFinishOther64+`"`),
		capsule("ReservationKeyOther", "reservation.comparison_key_id", `"other-key"`),
		capsule("ReservationInputOther", "reservation.input", `"`+syncDFinishOther64+`"`),
		capsule("ReservationBranchReuse", "reservation.branch", `"reuse"`),
		capsule("ReservationAbsent", "reservation", ""),
		capsule("PhaseReserved", "phase", `"reserved"`),
	}
}

// syncDFinishGateGroup runs the Gate leaves: accepted finish, forge, COMMIT
// refused with the trigger's exact refusal. Before its forgery each leaf
// shows, with a text of its own, that its finish was accepted and the
// binding stands at done (FIN2-F1, as finishTableRefused gives the table
// leaves): an unfinished binding's COMMIT is refused with the same SQLSTATE
// and message, so without it a leaf whose finish is gone would pass.
func syncDFinishGateGroup(t *testing.T, db *sql.DB, leaf syncDFinishLeaf, cases []syncDFinishGate) {
	byName := map[string]syncDFinishGate{}
	var names []string
	for _, c := range cases {
		byName[c.name] = c
		names = append(names, c.name)
	}
	syncDFinishRunGroup(t, db, leaf, "Gate", strings.Join(names, " "), func(f syncDBindingFixture, name string) bool {
		c, ok := byName[name]
		syncDAssert(f.t, ok && c.name == name, "finish gate has no entry "+name)
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAcceptedDone(a, name)
		syncDAssert(f.t, f.reservePhase(name) == "done", name+": before its forgery the gate's binding does not stand at done")
		c.forge(f, a)
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the forged finish committed or was refused otherwise")
		return true
	})
}

// The rows below complete demand 3 of the sheet (A115 B3, B4): every member
// of the capsule the finish reads, of the reservation and of its decision,
// and every argument, absent, JSON null, of another type and empty, where
// the rows above do not already hold that form. The codes follow A115: the
// members the finish parses itself (the reservation) answer D0003; a capsule
// member a comparison finds missing answers as the routine answers today,
// each row naming the clause that meets it.

// syncDFinishTargetMemberCases: the capsule's mode, realm, agent and
// operation, read by sync_d_require and its preflight before any clause of
// the finish (D0001), and the arguments realm, agent and operation.
func syncDFinishTargetMemberCases() []syncDFinishCase {
	denied := func(name, path, value string) syncDFinishCase {
		return syncDFinishCapsule(name, path, value, "D0001", syncDFinDenied)
	}
	return []syncDFinishCase{
		denied("CapsuleModeAbsent", "mode", ""), denied("CapsuleModeNull", "mode", "null"),
		denied("CapsuleModeEmpty", "mode", `""`), denied("CapsuleModeSource", "mode", `"source"`),
		denied("CapsuleRealmAbsent", "realm", ""), denied("CapsuleRealmNull", "realm", "null"),
		denied("CapsuleRealmEmpty", "realm", `""`), denied("CapsuleRealmNumber", "realm", "5"),
		denied("CapsuleAgentAbsent", "agent", ""), denied("CapsuleAgentNull", "agent", "null"),
		denied("CapsuleAgentEmpty", "agent", `""`), denied("CapsuleAgentNumber", "agent", "5"),
		denied("CapsuleOpAbsent", "op", ""), denied("CapsuleOpNull", "op", "null"), denied("CapsuleOpEmpty", "op", `""`),
		syncDFinishArg("RealmEmpty", func(a *syncDFinishArgs) { a.realm = "" }, "D0001", syncDFinNotOpened),
		syncDFinishArg("AgentEmpty", func(a *syncDFinishArgs) { a.agent = "" }, "D0001", syncDFinNotOpened),
		syncDFinishArg("OperationEmpty", func(a *syncDFinishArgs) { a.op = "" }, "D0001", syncDFinDenied),
	}
}

// syncDFinishReservationMemberCases: N8 and N10 over the forms the rows of
// syncDFinishReservationCases do not hold, and the capsule's issuer and
// staged record, which only N8 and N10 read before the writes.
func syncDFinishReservationMemberCases() []syncDFinishCase {
	r := func(name, path, value string) syncDFinishCase {
		return syncDFinishCapsule(name, path, value, "D0003", syncDFinReservation)
	}
	return []syncDFinishCase{
		r("Empty", "reservation", "{}"),
		r("BranchNull", "reservation.branch", "null"), r("BranchEmpty", "reservation.branch", `""`),
		r("StreamNull", "reservation.stream", "null"), r("StreamEmpty", "reservation.stream", `""`),
		r("OrdinalNull", "reservation.ordinal", "null"), r("OrdinalEmpty", "reservation.ordinal", `""`),
		r("SettledEmpty", "reservation.settled_at", `""`),
		r("PreviousNull", "reservation.previous_prefix", "null"), r("PreviousEmpty", "reservation.previous_prefix", `""`),
		r("KeyNull", "reservation.comparison_key_id", "null"), r("KeyEmpty", "reservation.comparison_key_id", `""`),
		r("InputNull", "reservation.input", "null"), r("InputEmpty", "reservation.input", `""`),
		r("ConflictingEmpty", "reservation.conflicting_commitment", `""`),
		r("StagedEmpty", "reservation.staged", `""`),
		r("DecisionEmpty", "reservation.decision", "{}"),
		r("DecisionStatusNull", "reservation.decision.status", "null"),
		r("DecisionStatusEmpty", "reservation.decision.status", `""`),
		r("DecisionStatusNumber", "reservation.decision.status", "1"),
		r("DecisionReasonNull", "reservation.decision.reason", "null"),
		r("DecisionReasonEmpty", "reservation.decision.reason", `""`),
		r("DecisionResultEmpty", "reservation.decision.result", `""`),
		r("DecisionCausalEmpty", "reservation.decision.causal", "{}"),
		r("DecisionCausalArray", "reservation.decision.causal", "[]"),
		r("CapsuleIssuerAbsent", "issuer", ""), r("CapsuleIssuerNull", "issuer", "null"),
		r("CapsuleIssuerEmpty", "issuer", "{}"), r("CapsuleIssuerStreamAbsent", "issuer.authority_stream", ""),
		r("CapsuleStagedAbsent", "staged", ""), r("CapsuleStagedNull", "staged", "null"),
		r("CapsuleStagedEmpty", "staged", "{}"),
	}
}

// syncDFinishShapeEmptyCases: N11 over the empty and other-typed forms of the
// arguments that the rows of syncDFinishShapeCases do not hold.
func syncDFinishShapeEmptyCases() []syncDFinishCase {
	shape := func(name string, set func(a *syncDFinishArgs)) syncDFinishCase {
		return syncDFinishArg(name, set, "D0003", syncDFinShape)
	}
	return []syncDFinishCase{
		shape("OriginalEmpty", func(a *syncDFinishArgs) { a.original = "{}" }),
		shape("OriginalNumber", func(a *syncDFinishArgs) { a.original = "5" }),
		shape("OutcomeEmpty", func(a *syncDFinishArgs) { a.outcome = "{}" }),
		shape("OutcomeString", func(a *syncDFinishArgs) { a.outcome = `"outcome"` }),
		shape("InputEmpty", func(a *syncDFinishArgs) { a.input = []byte{} }),
		shape("ResultEmpty", func(a *syncDFinishArgs) { a.result = []byte{} }),
		shape("ConflictingEmpty", func(a *syncDFinishArgs) { a.conflicting = []byte{} }),
		shape("SignatureEmpty", func(a *syncDFinishArgs) { a.signature = []byte{} }),
	}
}

// syncDFinishConsistencyMemberCases: the capsule's effective I and expected
// subject, which only N17 and N20 compare (D0001, A115).
func syncDFinishConsistencyMemberCases() []syncDFinishCase {
	return []syncDFinishCase{
		syncDFinishCapsule("CapsuleEffectiveAbsent", "effective", "", "D0001", syncDFinOriginal),
		syncDFinishCapsule("CapsuleEffectiveNull", "effective", "null", "D0001", syncDFinOriginal),
		syncDFinishCapsule("CapsuleEffectiveEmpty", "effective", "{}", "D0001", syncDFinOriginal),
		syncDFinishCapsule("CapsuleExpectedAbsent", "expected", "", "D0001", syncDFinBody),
		syncDFinishCapsule("CapsuleExpectedNull", "expected", "null", "D0001", syncDFinBody),
		syncDFinishCapsule("CapsuleExpectedEmpty", "expected", "{}", "D0001", syncDFinBody),
		syncDFinishCapsule("CapsuleExpectedSubjectAbsent", "expected.subject", "", "D0001", syncDFinBody),
	}
}
