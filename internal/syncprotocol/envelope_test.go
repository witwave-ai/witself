package syncprotocol

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const wireTimestamp = "2026-01-02T03:04:05.000006000Z"
const wireDocumentE0 = `{"schema":"witself.dashboard-prefs.v1","theme":"auto"}`
const wireBasisTemplate = `{"dependencies":[],"object_generation":"G","prior":{"kind":"absent"}}`

var (
	wireContext = strings.NewReplacer(`"O"`, `"`+wireHex(1)+`"`, `"M"`, `"`+wireHex(2)+`"`).Replace(
		`{"account_id":"acct-a","actions":[{"action_id":"O","kind":"preferences.put","occurred_at":"2026-01-02T03:04:05.000006000Z"}],"actor":{"access_profile":"full","agent_id":"agent-a","enrollment_generation_id":"enroll-a","grant_id":"grant-a","policy_revision_id":"policy-a","principal_id":"agent-a","principal_kind":"agent"},"agent_id":"agent-a","capture_epoch":"1","incarnation":{"lifecycle_epoch":"0","restore_marker":"M"},"operation_id":"O","origin":{"installation_id":"install-a","origin_sequence":"0","replica_id":"replica-a","write_lineage_id":"lineage-a"},"realm_id":"realm-a"}`)
	wireBasisE0 = strings.Replace(wireBasisTemplate, `"G"`, `"`+wireHex(3)+`"`, 1)
	wireE0      = `{"basis":` + wireBasisE0 + `,"context":` + wireContext +
		`,"envelope_version":1,"family":"preferences","kind":"preferences.put","payload":{"adapter_version":1,"document":` +
		wireDocumentE0 + `},"protocol_version":1,"schema_version":1}`
	wireDependenciesE1 = `[{"id":"` + wireHex(4) + `","kind":"operation"},{"id":"` + wireHex(6) + `","kind":"baseline_revision"}]`
	wireE1             = strings.Replace(wireE0, wireBasisE0, `{"dependencies":`+wireDependenciesE1+
		`,"object_generation":"`+wireHex(3)+`","prior":{"capture_epoch":"1","kind":"baseline","legacy_alias":null,"revision_id":"`+
		wireHex(6)+`","snapshot_id":"`+wireHex(5)+`"}}`, 1)
	hmacKey0 = []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
		16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31}
	hmacKey1 = []byte{32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47,
		48, 49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 62, 63}
)

func wireID(n byte) [16]byte { return [16]byte{15: n} }

func wireHex(n byte) string {
	id := wireID(n)
	return hex.EncodeToString(id[:])
}

func wireOperationBasis(ids ...byte) string {
	dependencies := make([]string, len(ids))
	for i, id := range ids {
		dependencies[i] = `{"id":"` + wireHex(id) + `","kind":"operation"}`
	}
	return `{"dependencies":[` + strings.Join(dependencies, ",") + `],"object_generation":"` +
		wireHex(3) + `","prior":{"kind":"operation","operation_id":"` + wireHex(4) + `"}}`
}

func envelopeFields0() EnvelopeFields {
	agent := AgentID("agent-a")
	stamp, err := NewTimestamp(time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC))
	if err != nil {
		panic("fixed test timestamp failed")
	}
	return EnvelopeFields{
		EnvelopeVersion: 1, SchemaVersion: 1, ProtocolVersion: 1, Family: "preferences", Kind: "preferences.put",
		Context: Context{
			AccountID: "acct-a", RealmID: "realm-a", AgentID: agent, OperationID: wireID(1), CaptureEpoch: 1,
			Incarnation: Incarnation{RestoreMarker: wireID(2)},
			Origin:      Origin{InstallationID: "install-a", ReplicaID: "replica-a", WriteLineageID: "lineage-a"},
			Actor: Actor{PrincipalKind: "agent", PrincipalID: "agent-a", AgentID: &agent,
				AccessProfile: "full", PolicyRevisionID: "policy-a", EnrollmentGenerationID: "enroll-a", GrantID: "grant-a"},
			Actions: []Action{{ActionID: wireID(1), Kind: "preferences.put", OccurredAt: stamp}},
		},
		Basis:   PreferenceBasis{ObjectGeneration: wireID(3), Prior: AbsentPrior()},
		Payload: PreferencePayload{AdapterVersion: 1, Document: PreferenceDocument{Schema: "witself.dashboard-prefs.v1", Theme: "auto"}},
	}
}

func binding0() ComparisonBinding {
	return ComparisonBinding{AccountID: "acct-a", OperationID: wireID(1), KeyID: "compare-a"}
}

func swapWire(t testing.TB, raw, old, replacement string) string {
	t.Helper()
	if strings.Count(raw, old) != 1 {
		t.Fatal("wire fixture substitution must select exactly one occurrence")
	}
	return strings.Replace(raw, old, replacement, 1)
}

func requireWire(t *testing.T, raw, expected string) Envelope {
	t.Helper()
	e, err := ParseEnvelope([]byte(raw), codecVectorLimits())
	requireCanonicalBytes(t, e.CanonicalBytes(), err, expected)
	return e
}

func rejectWire[T ~string](t *testing.T, raw string, code T) {
	t.Helper()
	e, err := ParseEnvelope([]byte(raw), codecVectorLimits())
	requireCodecFailure(t, e, err, ErrorCode(code))
}

func oracleFrame(domain string, b ComparisonBinding, preimage string) []byte {
	frame := append([]byte(domain), 0)
	for _, value := range [...][]byte{[]byte(b.AccountID), b.OperationID[:], []byte(b.KeyID), []byte(preimage)} {
		var width [8]byte
		binary.BigEndian.PutUint64(width[:], uint64(len(value)))
		frame = append(frame, width[:]...)
		frame = append(frame, value...)
	}
	return frame
}

func oracleMAC(key, frame []byte) [32]byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(frame)
	return [32]byte(mac.Sum(nil))
}

func requireInputOracle(t *testing.T, e Envelope, b ComparisonBinding, key []byte, raw string) ComputedInput {
	t.Helper()
	frame := oracleFrame("witself.sync.input.v1", b, raw)
	want := oracleMAC(key, frame)
	probe := newComparisonFrameCheck(t, frame, want)
	mock, err := ComputeInput(e, b, probe, codecVectorLimits())
	if err != nil {
		t.Fatal("input comparison failed with independent frame probe")
	}
	probe.requireCalls(t, 1)
	p, err := NewHMACSHA256(key)
	if err != nil {
		t.Fatal("fixed HMAC fixture key was refused")
	}
	got, err := ComputeInput(e, b, p, codecVectorLimits())
	if err != nil {
		t.Fatal("input comparison failed with built-in provider")
	}
	requireAssertion(t, got.Commitment(), nil, want)
	requireInputEquality(t, got, mock, true)
	return got
}

func wireReversedE0() string {
	return "\t" + `{"schema_version": 1, "protocol_version": 1, "payload": {"document": {"theme": "a\u0075to", "schema": "witself.dashboard-prefs.v1"}, "adapter_version": 1}, ` +
		`"kind": "preferences.put", "family": "preferences", "envelope_version": 1, "context": {"realm_id": "realm-a", ` +
		`"origin": {"write_lineage_id": "lineage-a", "replica_id": "replica-a", "origin_sequence": "0", "installation_id": "install-a"}, ` +
		`"operation_id": "` + wireHex(1) + `", "incarnation": {"restore_marker": "` + wireHex(2) + `", "lifecycle_epoch": "0"}, "capture_epoch": "1", "agent_id": "agent-a", ` +
		`"actor": {"principal_kind": "agent", "principal_id": "agent-a", "policy_revision_id": "policy-a", "grant_id": "grant-a", "enrollment_generation_id": "enroll-a", "agent_id": "agent-a", "access_profile": "full"}, ` +
		`"actions": [{"occurred_at": "` + wireTimestamp + `", "kind": "preferences.put", "action_id": "` + wireHex(1) + `"}], "account_id": "acct-a"}, ` +
		`"basis": {"prior": {"kind": "absent"}, "object_generation": "` + wireHex(3) + `", "dependencies": []}}` + "\n"
}

func testEnvelopeSemanticNormalization(t *testing.T) {
	t.Run("Literal", func(t *testing.T) {
		requireWire(t, wireE0, wireE0)
	})
	t.Run("OrderSpaceEscape", func(t *testing.T) {
		requireWire(t, wireReversedE0(), wireE0)
	})
	t.Run("PreferenceDocument", func(t *testing.T) {
		const raw = ` {"theme":"auto","schema":"witself.dashboard-prefs.v1"} `
		limits := codecVectorLimits()
		source := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
		payload, instant, err := PreferenceFromValidated([]byte(raw), source, limits)
		if err != nil || payload != (PreferencePayload{
			AdapterVersion: 1,
			Document:       PreferenceDocument{Schema: "witself.dashboard-prefs.v1", Theme: "auto"},
		}) {
			t.Fatal("preference seam did not return the expected typed payload")
		}
		fields := envelopeFields0()
		fields.Payload = payload
		fields.Context.Actions[0].OccurredAt = instant
		envelope, err := NewEnvelope(fields, limits)
		if err != nil || string(envelope.CanonicalBytes()) != wireE0 {
			t.Fatal("preference seam did not preserve the literal payload and source time")
		}
		checkTypedVector(t, raw, wireDocumentE0, limits)
	})
	for _, tc := range []struct {
		name, oldValue, newValue string
	}{
		{"Theme", `"theme":"auto"`, `"theme":"dark"`},
		{"SourceTime", wireTimestamp, "2026-01-02T03:04:05.000006001Z"},
		{"Policy", `"policy_revision_id":"policy-a"`, `"policy_revision_id":"policy-b"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := requireWire(t, wireE0, wireE0)
			before := requireInputOracle(t, base, binding0(), hmacKey0, wireE0)
			want := swapWire(t, wireE0, tc.oldValue, tc.newValue)
			changed := requireWire(t, want, want)
			after := requireInputOracle(t, changed, binding0(), hmacKey0, want)
			equal, err := EqualInput(before, after)
			if err != nil || equal || want == wireE0 {
				t.Fatal("one changed semantic field did not distinguish the envelopes")
			}
		})
	}
	t.Run("TransportOutside", func(t *testing.T) {
		for _, attempt := range []string{"attempt-a", "attempt-b"} {
			t.Run(attempt, func(t *testing.T) {
				e := requireWire(t, wireE0, wireE0)
				requireInputOracle(t, e, binding0(), hmacKey0, wireE0)
			})
		}
	})
	t.Run("AttemptField", func(t *testing.T) {
		rejectWire(t, wireE0[:len(wireE0)-1]+`,"attempt_id":"attempt-a"}`, "unknown_field")
	})
}

func testEnvelopeStrictShape(t *testing.T) {
	for _, tc := range []struct {
		name, oldValue, newValue, code string
	}{
		{"UnknownKey", `"family":"preferences"`, `"family":"preferences","extra":0`, "unknown_field"},
		{"CaseVariantKey", `"kind":"preferences.put","payload":`, `"Kind":"preferences.put","payload":`, "unknown_field"},
		{"MissingContext", `"context":` + wireContext + ",", "", "missing_field"},
		{"NullContext", `"context":` + wireContext, `"context":null`, "invalid_type"},
		{"StringVersion", `"envelope_version":1`, `"envelope_version":"1"`, "invalid_type"},
		{"DecimalVersion", `"envelope_version":1`, `"envelope_version":1.0`, "unsupported_version"},
		{"ExponentVersion", `"envelope_version":1`, `"envelope_version":1e0`, "unsupported_version"},
		{"VersionTwo", `"envelope_version":1`, `"envelope_version":2`, "unsupported_version"},
		{"WrongFamily", `"family":"preferences"`, `"family":"facts"`, "unsupported_capability"},
		{"WrongKind", `"kind":"preferences.put","payload":`, `"kind":"preferences.delete","payload":`, "unsupported_capability"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejectWire(t, swapWire(t, wireE0, tc.oldValue, tc.newValue), tc.code)
		})
	}
	t.Run("AgentIDNull", func(t *testing.T) {
		raw := editWireRequiredMember(t, wireE0, []string{"context", "actor", "agent_id"}, true)
		rejectWire(t, raw, "invalid_scope")
	})
	testEnvelopeRequiredFields(t)
}

func testEnvelopeRequiredFields(t *testing.T) {
	t.Helper()
	operation := swapWire(t, wireE0, wireBasisE0, wireOperationBasis(4, 8))
	deleted := swapWire(t, wireE0, `{"kind":"absent"}`,
		`{"deletion_generation":"`+wireHex(3)+`","deletion_operation_id":"`+wireHex(4)+`","kind":"deleted"}`)
	rows := []struct {
		name, fixture string
		path, keys    []string
		nullable      string
	}{
		{"Envelope", wireE0, nil,
			[]string{"basis", "context", "envelope_version", "family", "kind", "payload", "protocol_version", "schema_version"}, ""},
		{"Context", wireE0, []string{"context"},
			[]string{"account_id", "actions", "actor", "agent_id", "capture_epoch", "incarnation", "operation_id", "origin", "realm_id"}, ""},
		{"Incarnation", wireE0, []string{"context", "incarnation"},
			[]string{"lifecycle_epoch", "restore_marker"}, ""},
		{"Origin", wireE0, []string{"context", "origin"},
			[]string{"installation_id", "origin_sequence", "replica_id", "write_lineage_id"}, ""},
		{"Actor", wireE0, []string{"context", "actor"},
			[]string{"access_profile", "agent_id", "enrollment_generation_id", "grant_id", "policy_revision_id", "principal_id", "principal_kind"}, "agent_id"},
		{"Action", wireE0, []string{"context", "actions", "0"},
			[]string{"action_id", "kind", "occurred_at"}, ""},
		{"PreferencePayload", wireE0, []string{"payload"},
			[]string{"adapter_version", "document"}, ""},
		{"PreferenceDocument", wireE0, []string{"payload", "document"},
			[]string{"schema", "theme"}, ""},
		{"PreferenceBasis", wireE0, []string{"basis"},
			[]string{"dependencies", "object_generation", "prior"}, ""},
		{"Dependency/0", wireE1, []string{"basis", "dependencies", "0"},
			[]string{"id", "kind"}, ""},
		{"Dependency/1", wireE1, []string{"basis", "dependencies", "1"},
			[]string{"id", "kind"}, ""},
		{"Prior/Absent", wireE0, []string{"basis", "prior"},
			[]string{"kind"}, ""},
		{"Prior/Baseline", wireE1, []string{"basis", "prior"},
			[]string{"capture_epoch", "kind", "legacy_alias", "revision_id", "snapshot_id"}, "legacy_alias"},
		{"Prior/Operation", operation, []string{"basis", "prior"},
			[]string{"kind", "operation_id"}, ""},
		{"Prior/Deleted", deleted, []string{"basis", "prior"},
			[]string{"deletion_generation", "deletion_operation_id", "kind"}, ""},
	}
	for _, group := range []struct {
		name, code string
		null       bool
	}{{"MissingRequired", "missing_field", false}, {"NullRequired", "invalid_type", true}} {
		t.Run(group.name, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					for _, key := range row.keys {
						if group.null && key == row.nullable {
							continue
						}
						t.Run(key, func(t *testing.T) {
							path := append(append([]string(nil), row.path...), key)
							raw := editWireRequiredMember(t, row.fixture, path, group.null)
							rejectWire(t, raw, group.code)
						})
					}
				})
			}
		})
	}
}

// editWireRequiredMember alters one input fixture field by its explicit path. RawMessage
// retains every unedited value and the decoder walks members in their literal order.
func editWireRequiredMember(t *testing.T, raw string, path []string, null bool) string {
	t.Helper()
	switch raw[0] {
	case '[':
		var items []json.RawMessage
		index, indexErr := strconv.Atoi(path[0])
		if err := json.Unmarshal([]byte(raw), &items); err != nil || indexErr != nil || index < 0 || index >= len(items) {
			t.Fatal("array fixture path did not match")
		}
		parts := make([]string, len(items))
		for i, item := range items {
			parts[i] = string(item)
		}
		parts[index] = editWireRequiredMember(t, parts[index], path[1:], null)
		return "[" + strings.Join(parts, ",") + "]"
	case '{':
		reader := json.NewDecoder(strings.NewReader(raw))
		opening, err := reader.Token()
		if err != nil || opening != json.Delim('{') {
			t.Fatal("object fixture did not begin with an opening brace")
		}
		var members []string
		found := false
		for reader.More() {
			token, err := reader.Token()
			if err != nil {
				t.Fatal("could not read fixture member name")
			}
			name, ok := token.(string)
			var value json.RawMessage
			if !ok || reader.Decode(&value) != nil {
				t.Fatal("could not read fixture member")
			}
			if name == path[0] {
				found = true
				if len(path) > 1 {
					value = json.RawMessage(editWireRequiredMember(t, string(value), path[1:], null))
				} else if null {
					value = json.RawMessage("null")
				} else {
					continue
				}
			}
			members = append(members, strconv.Quote(name)+":"+string(value))
		}
		if !found {
			t.Fatal("object fixture path did not match")
		}
		return "{" + strings.Join(members, ",") + "}"
	default:
		t.Fatal("expected a fixture object or array at the edited path")
		return ""
	}
}

func testEnvelopeIdentifierSpelling(t *testing.T) {
	o := wireHex(1)
	for _, tc := range []struct{ name, spelling string }{
		{"UppercaseID", strings.ToUpper(wireHex(171))},
		{"HyphenID", o[:8] + "-" + o[8:]},
		{"ShortID", o[:len(o)-1]},
		{"SpaceID", " " + o},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := swapWire(t, wireE0, `"operation_id":"`+o+`"`, `"operation_id":"`+tc.spelling+`"`)
			raw = swapWire(t, raw, `"action_id":"`+o+`"`, `"action_id":"`+tc.spelling+`"`)
			rejectWire(t, raw, "invalid_identifier")
		})
	}
	for _, tc := range []struct{ name, spelling string }{
		{"NonASCIIID", `"acct-é"`},
		{"NulID", `"acct-a\u0000"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := swapWire(t, wireE0, `"acct-a"`, tc.spelling)
			rejectWire(t, raw, "invalid_identifier")
		})
	}
	t.Run("EscapedASCIIID", func(t *testing.T) {
		raw := swapWire(t, wireE0, `"acct-a"`, `"acct-\u0061"`)
		requireWire(t, raw, wireE0)
	})
}

func testEnvelopeCounterSpelling(t *testing.T) {
	t.Run("counter-lexical", func(t *testing.T) {
		for _, value := range []string{"01", "1e0", "-0"} {
			raw := swapWire(t, wireE0, `"origin_sequence":"0"`, `"origin_sequence":"`+value+`"`)
			rejectWire(t, raw, "invalid_value")
		}
	})
	for _, tc := range []struct{ name, member, max, over string }{
		{"counter-max", "origin_sequence", "9223372036854775807", "9223372036854775808"},
		{"lifecycle-max", "lifecycle_epoch", "9007199254740991", "9007199254740992"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := `"` + tc.member + `":"`
			exact := swapWire(t, wireE0, prefix+`0"`, prefix+tc.max+`"`)
			requireWire(t, exact, exact)
			over := swapWire(t, wireE0, prefix+`0"`, prefix+tc.over+`"`)
			rejectWire(t, over, "invalid_value")
		})
	}
}

func testEnvelopeDependencyPermutation(t *testing.T) {
	t.Helper()
	want := swapWire(t, wireE0, wireBasisE0, wireOperationBasis(4, 8))
	for _, order := range [][]byte{{4, 8}, {8, 4}} {
		raw := swapWire(t, wireE0, wireBasisE0, wireOperationBasis(order...))
		requireWire(t, raw, want)
	}
	fields := envelopeFields0()
	fields.Basis.Prior = OperationPrior(wireID(4))
	fields.Basis.Dependencies = []Dependency{{Kind: "operation", ID: wireID(8)}, {Kind: "operation", ID: wireID(4)}}
	envelope, err := NewEnvelope(fields, codecVectorLimits())
	if err != nil || string(envelope.CanonicalBytes()) != want {
		t.Fatal("typed envelope did not sort dependencies by complete member bytes")
	}
}

func testEnvelopeDuplicateDependency(t *testing.T) {
	t.Helper()
	raw := swapWire(t, wireE0, wireBasisE0, wireOperationBasis(4, 8, 4))
	rejectWire(t, raw, "duplicate_field")
	fields := envelopeFields0()
	fields.Basis.Prior = OperationPrior(wireID(4))
	fields.Basis.Dependencies = []Dependency{{Kind: "operation", ID: wireID(4)}, {Kind: "operation", ID: wireID(4)}}
	got, err := NewEnvelope(fields, codecVectorLimits())
	requireCodecFailure(t, got, err, "duplicate_field")
}

func testEnvelopeTypedDependencyDistinction(t *testing.T) {
	t.Helper()
	id := wireHex(6)
	revision := `{"id":"` + id + `","kind":"baseline_revision"}`
	operation := `{"id":"` + id + `","kind":"operation"}`
	raw := swapWire(t, wireE1, wireDependenciesE1, "["+operation+","+revision+"]")
	want := swapWire(t, wireE1, wireDependenciesE1, "["+revision+","+operation+"]")
	requireWire(t, raw, want)
}

func testEnvelopeBounds(t *testing.T, l0 Limits) {
	t.Helper()
	if len(wireE1) != 1270 {
		t.Fatal("contract E1 literal is not 1270 bytes")
	}
	t.Run("EnvelopeInput", func(t *testing.T) {
		limits := l0
		limits.MaxInputBytes = 1270
		e, err := ParseEnvelope([]byte(wireE1), limits)
		requireCanonicalBytes(t, e.CanonicalBytes(), err, wireE1)
		e, err = ParseEnvelope([]byte(wireE1+"\n"), limits)
		requireCodecFailure(t, e, err, "input_limit")
	})
	t.Run("EnvelopeCanonical", func(t *testing.T) {
		limits := l0
		limits.MaxCanonicalBytes = 1270
		e, err := ParseEnvelope([]byte(wireE1), limits)
		requireCanonicalBytes(t, e.CanonicalBytes(), err, wireE1)
		raw := swapWire(t, wireE1, `"theme":"auto"`, `"theme":"autoo"`)
		e, err = ParseEnvelope([]byte(raw), limits)
		requireCodecFailure(t, e, err, "canonical_limit")
	})
	for _, tc := range []struct {
		name     string
		capacity int
		set      func(*Limits, int)
		code     ErrorCode
	}{
		{"EnvelopeNodes", 102, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
		{"EnvelopeDepth", 5, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := l0
			tc.set(&limits, tc.capacity)
			e, err := ParseEnvelope([]byte(wireE1), limits)
			requireCanonicalBytes(t, e.CanonicalBytes(), err, wireE1)
			fields := envelopeFields0()
			fields.Basis.Prior = BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1})
			fields.Basis.Dependencies = []Dependency{{Kind: "baseline_revision", ID: wireID(6)}, {Kind: "operation", ID: wireID(4)}}
			e, err = NewEnvelope(fields, limits)
			requireCanonicalBytes(t, e.CanonicalBytes(), err, wireE1)
			tc.set(&limits, tc.capacity-1)
			e, err = ParseEnvelope([]byte(wireE1), limits)
			requireCodecFailure(t, e, err, tc.code)
			e, err = NewEnvelope(fields, limits)
			requireCodecFailure(t, e, err, tc.code)
		})
	}
}

func testEnvelopeInvalidLimits(t *testing.T, limits Limits) {
	t.Helper()
	envelope, err := ParseEnvelope([]byte{0xff}, limits)
	requireCodecFailure(t, envelope, err, "invalid_limits")
	envelope, err = NewEnvelope(EnvelopeFields{}, limits)
	requireCodecFailure(t, envelope, err, "invalid_limits")
}

func TestSyncDEnvelopeScopeIdentity(t *testing.T) {
	base := requireWire(t, wireE0, wireE0)
	binding := binding0()
	baseInput := requireInputOracle(t, base, binding, hmacKey0, wireE0)
	longAccount := strings.Repeat("a", 128)
	next, err := NewTimestamp(time.Date(2026, 1, 2, 3, 4, 5, 6001, time.UTC))
	if err != nil {
		t.Fatal("valid fixture time refused")
	}
	for _, tc := range []struct {
		name, old, replacement string
		change                 func(*EnvelopeFields, *ComparisonBinding)
	}{
		{"account", `"account_id":"acct-a"`, `"account_id":"acct-a-b"`, func(f *EnvelopeFields, b *ComparisonBinding) {
			f.Context.AccountID = "acct-a-b"
			b.AccountID = "acct-a-b"
		}},
		{"account-max", `"account_id":"acct-a"`, `"account_id":"` + longAccount + `"`, func(f *EnvelopeFields, b *ComparisonBinding) {
			f.Context.AccountID = AccountID(longAccount)
			b.AccountID = AccountID(longAccount)
		}},
		{"realm", `"realm_id":"realm-a"`, `"realm_id":"realm-a-b"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.RealmID = "realm-a-b"
		}},
		{"realm-colon", `"realm_id":"realm-a"`, `"realm_id":"realm:a"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.RealmID = "realm:a"
		}},
		{"realm-dot", `"realm_id":"realm-a"`, `"realm_id":"realm.a"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.RealmID = "realm.a"
		}},
		{"realm-underscore", `"realm_id":"realm-a"`, `"realm_id":"realm_a"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.RealmID = "realm_a"
		}},
		{"realm-single-digit", `"realm_id":"realm-a"`, `"realm_id":"7"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.RealmID = "7"
		}},
		{"agent", `"agent-a"`, `"agent-a-b"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			actorAgent := AgentID("agent-a-b")
			f.Context.AgentID = "agent-a-b"
			f.Context.Actor.AgentID = &actorAgent
			f.Context.Actor.PrincipalID = "agent-a-b"
		}},
		{"operation", wireHex(1), wireHex(33), func(f *EnvelopeFields, b *ComparisonBinding) {
			f.Context.OperationID = wireID(33)
			f.Context.Actions[0].ActionID = wireID(33)
			b.OperationID = wireID(33)
		}},
		{"original-lifecycle-epoch", `"lifecycle_epoch":"0"`, `"lifecycle_epoch":"1"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Incarnation.LifecycleEpoch = 1
		}},
		{"original-restore-marker", wireHex(2), wireHex(34), func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Incarnation.RestoreMarker = wireID(34)
		}},
		{"capture-epoch", `"capture_epoch":"1"`, `"capture_epoch":"2"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.CaptureEpoch = 2
		}},
		{"capture-epoch-max", `"capture_epoch":"1"`, `"capture_epoch":"9223372036854775807"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.CaptureEpoch = math.MaxInt64
		}},
		{"installation", `"installation_id":"install-a"`, `"installation_id":"install-a-b"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Origin.InstallationID = "install-a-b"
		}},
		{"replica", `"replica_id":"replica-a"`, `"replica_id":"replica-a-b"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Origin.ReplicaID = "replica-a-b"
		}},
		{"lineage", `"write_lineage_id":"lineage-a"`, `"write_lineage_id":"lineage-a-b"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Origin.WriteLineageID = "lineage-a-b"
		}},
		{"sequence", `"origin_sequence":"0"`, `"origin_sequence":"1"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Origin.OriginSequence = 1
		}},
		{"policy", "policy-a", "policy-b", func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Actor.PolicyRevisionID = "policy-b"
		}},
		{"enrollment", "enroll-a", "enroll-a-b", func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Actor.EnrollmentGenerationID = "enroll-a-b"
		}},
		{"grant", "grant-a", "grant-a-b", func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Actor.GrantID = "grant-a-b"
		}},
		{"source-time", wireTimestamp, wireTimestampPlusNS, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Context.Actions[0].OccurredAt = next
		}},
		{"generation", wireHex(3), wireHex(35), func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Basis.ObjectGeneration = wireID(35)
		}},
		{"resolution-dependency", `"dependencies":[]`, `"dependencies":[` + scopeDependencyWire("operation", 4) + `]`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Basis.Dependencies = []Dependency{{Kind: "operation", ID: wireID(4)}}
		}},
		{"theme", `"theme":"auto"`, `"theme":"dark"`, func(f *EnvelopeFields, _ *ComparisonBinding) {
			f.Payload.Document.Theme = "dark"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields, bound := envelopeFields0(), binding
			tc.change(&fields, &bound)
			want := replaceWireCount(t, wireE0, tc.old, tc.replacement, map[string]int{"agent": 3, "operation": 2}[tc.name])
			checkChangedScope(t, fields, bound, want, baseInput, binding, wireE0)
		})
	}

	t.Run("prior-operation", func(t *testing.T) {
		var priorInput ComputedInput
		var priorWire string
		for i, id := range []byte{4, 36} {
			fields := scopeOperationFields(id)
			basis := `{"dependencies":[` + scopeDependencyWire("operation", id) + `],"object_generation":"` + wireHex(3) +
				`","prior":{"kind":"operation","operation_id":"` + wireHex(id) + `"}}`
			want := swapWire(t, wireE0, wireBasisE0, basis)
			got := checkChangedScope(t, fields, binding, want, baseInput, binding, wireE0)
			if i == 0 {
				priorInput, priorWire = got, want
			} else {
				checkChangedScope(t, fields, binding, want, priorInput, binding, priorWire)
			}
		}
	})

	t.Run("baseline-evidence", func(t *testing.T) {
		evidence := BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1}
		baseline := checkChangedScope(t, scopeBaselineFields(evidence, true), binding, wireE1, baseInput, binding, wireE0)
		for _, tc := range []struct {
			name, old, replacement string
			count                  int
			evidence               BaselineEvidence
		}{
			{"snapshot", wireHex(5), wireHex(37), 1, BaselineEvidence{SnapshotID: wireID(37), RevisionID: wireID(6), CaptureEpoch: 1}},
			{"revision", wireHex(6), wireHex(38), 2, BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(38), CaptureEpoch: 1}},
			{"capture-epoch", `"capture_epoch":"1"`, `"capture_epoch":"2"`, 2, BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 2}},
			{"alias", `"legacy_alias":null`, `"legacy_alias":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 32)) + `"`, 1,
				BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1, LegacyAlias: scopeZeroAlias(t)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				want := replaceWireCount(t, wireE1, tc.old, tc.replacement, tc.count)
				checkChangedScope(t, scopeBaselineFields(tc.evidence, true), binding, want, baseline, binding, wireE1)
			})
		}
	})

	t.Run("wrong-account-binding", func(t *testing.T) {
		raw := swapWire(t, wireE0, `"account_id":"acct-a"`, `"account_id":"acct-a-b"`)
		checkInputRefusal(t, requireWire(t, raw, raw), binding, "invalid_scope")
	})
	t.Run("wrong-operation-binding", func(t *testing.T) {
		bound := binding
		bound.OperationID = wireID(33)
		checkInputRefusal(t, base, bound, "invalid_scope")
	})

	t.Run("actor-context-disagree", func(t *testing.T) {
		raw := swapWire(t, wireE0, `"access_profile":"full","agent_id":"agent-a"`, `"access_profile":"full","agent_id":"agent-a-b"`)
		raw = swapWire(t, raw, `"principal_id":"agent-a"`, `"principal_id":"agent-a-b"`)
		f := envelopeFields0()
		agent := AgentID("agent-a-b")
		f.Context.Actor.AgentID = &agent
		f.Context.Actor.PrincipalID = "agent-a-b"
		checkEnvelopeRefusal(t, f, raw, "invalid_scope")
	})
	t.Run("agent-principal-disagree", func(t *testing.T) {
		raw := swapWire(t, wireE0, `"principal_id":"agent-a"`, `"principal_id":"agent-a-b"`)
		f := envelopeFields0()
		f.Context.Actor.PrincipalID = "agent-a-b"
		checkEnvelopeRefusal(t, f, raw, "invalid_scope")
	})
	t.Run("agent-null", func(t *testing.T) {
		f := envelopeFields0()
		f.Context.Actor.AgentID = nil
		checkEnvelopeRefusal(t, f, scopeNullActorAgent(t), "invalid_scope")
	})
	t.Run("nonagent-unsupported", func(t *testing.T) {
		for _, kind := range []PrincipalKind{"operator", "service"} {
			f := envelopeFields0()
			f.Context.Actor.PrincipalKind = kind
			f.Context.Actor.AgentID = nil
			raw := swapWire(t, scopeNullActorAgent(t), `"principal_kind":"agent"`, `"principal_kind":"`+string(kind)+`"`)
			checkEnvelopeRefusal(t, f, raw, "unsupported_capability")
		}
	})
	t.Run("nonagent-bad-scope", func(t *testing.T) {
		f := envelopeFields0()
		f.Context.Actor.PrincipalKind = "operator"
		raw := swapWire(t, wireE0, `"principal_kind":"agent"`, `"principal_kind":"operator"`)
		checkEnvelopeRefusal(t, f, raw, "invalid_scope")
	})
	t.Run("profile-unsupported", func(t *testing.T) {
		f := envelopeFields0()
		f.Context.Actor.AccessProfile = "read"
		raw := swapWire(t, wireE0, `"access_profile":"full"`, `"access_profile":"read"`)
		checkEnvelopeRefusal(t, f, raw, "unsupported_capability")
	})
	t.Run("wrong-action", func(t *testing.T) {
		f := envelopeFields0()
		f.Context.Actions[0].ActionID = wireID(33)
		raw := swapWire(t, wireE0, `"action_id":"`+wireHex(1)+`"`, `"action_id":"`+wireHex(33)+`"`)
		checkEnvelopeRefusal(t, f, raw, "invalid_scope")
	})
	t.Run("owned-envelope", testOwnedScopeEnvelope)
}

const wireTimestampPlusNS = "2026-01-02T03:04:05.000006001Z"

func replaceWireCount(t testing.TB, raw, old, replacement string, n int) string {
	t.Helper()
	if n == 0 {
		n = 1
	}
	if strings.Count(raw, old) != n {
		t.Fatal("wire oracle has unexpected number of replacement sites")
	}
	return strings.ReplaceAll(raw, old, replacement)
}

func scopeDependencyWire(kind string, id byte) string {
	return `{"id":"` + wireHex(id) + `","kind":"` + kind + `"}`
}

func scopeOperationFields(id byte) EnvelopeFields {
	f := envelopeFields0()
	f.Basis.Prior = OperationPrior(wireID(id))
	f.Basis.Dependencies = []Dependency{{Kind: "operation", ID: wireID(id)}}
	return f
}

func scopeBaselineFields(e BaselineEvidence, operationDependency bool) EnvelopeFields {
	f := envelopeFields0()
	f.Context.CaptureEpoch = e.CaptureEpoch
	f.Basis.Prior = BaselinePrior(e)
	f.Basis.Dependencies = []Dependency{{Kind: "baseline_revision", ID: [16]byte(e.RevisionID)}}
	if operationDependency {
		f.Basis.Dependencies = append(f.Basis.Dependencies, Dependency{Kind: "operation", ID: wireID(4)})
	}
	return f
}

func scopeZeroAlias(t testing.TB) *LegacyBaselineAlias {
	t.Helper()
	alias, err := LegacyBaselineAliasFromBytes(make([]byte, 32))
	if err != nil {
		t.Fatal("valid baseline alias refused")
	}
	return &alias
}

func checkChangedScope(t *testing.T, fields EnvelopeFields, binding ComparisonBinding, want string,
	base ComputedInput, baseBinding ComparisonBinding, baseWire string,
) ComputedInput {
	t.Helper()
	if want == baseWire {
		t.Fatal("scope variant must change the literal envelope")
	}
	typed, err := NewEnvelope(fields, codecVectorLimits())
	requireCanonicalBytes(t, typed.CanonicalBytes(), err, want)
	parsed := requireWire(t, want, want)
	got := requireInputOracle(t, typed, binding, hmacKey0, want)
	parsedInput := requireInputOracle(t, parsed, binding, hmacKey0, want)
	requireInputEquality(t, got, parsedInput, true)
	if oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, want)) ==
		oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", baseBinding, baseWire)) {
		t.Fatal("scope variant must change the independently computed MAC")
	}
	if binding == baseBinding {
		requireInputEquality(t, got, base, false)
	} else {
		equal, err := EqualInput(got, base)
		requireCodecFailure(t, equal, err, "invalid_scope")
	}
	return got
}

func checkEnvelopeRefusal(t *testing.T, f EnvelopeFields, raw string, code ErrorCode) {
	t.Helper()
	got, err := NewEnvelope(f, codecVectorLimits())
	requireCodecFailure(t, got, err, code)
	rejectWire(t, raw, string(code))
}

func scopeNullActorAgent(t testing.TB) string {
	t.Helper()
	return swapWire(t, wireE0, `"access_profile":"full","agent_id":"agent-a"`, `"access_profile":"full","agent_id":null`)
}

func testOwnedScopeEnvelope(t *testing.T) {
	f := scopeOperationFields(4)
	want := swapWire(t, wireE0, wireBasisE0, wireOperationBasis(4))
	got, err := NewEnvelope(f, codecVectorLimits())
	requireCanonicalBytes(t, got.CanonicalBytes(), err, want)

	f.Context.Actions[0].Kind = "caller-mutated"
	*f.Context.Actor.AgentID = "caller-mutated"
	f.Basis.Dependencies[0].ID = wireID(8)

	copyFields := got.Fields()
	copyFields.Context.Actions[0].Kind = "accessor-mutated"
	*copyFields.Context.Actor.AgentID = "accessor-mutated"
	copyFields.Basis.Dependencies[0].ID = wireID(9)
	got.CanonicalBytes()[0] = '['

	checkFields := func(value Envelope) {
		t.Helper()
		requireCanonicalBytes(t, value.CanonicalBytes(), nil, want)
		again := value.Fields()
		if len(again.Context.Actions) != 1 || again.Context.Actions[0].Kind != "preferences.put" ||
			again.Context.Actor.AgentID == nil || *again.Context.Actor.AgentID != "agent-a" ||
			len(again.Basis.Dependencies) != 1 || again.Basis.Dependencies[0] != (Dependency{Kind: "operation", ID: wireID(4)}) {
			t.Fatal("envelope fields retain caller or accessor storage")
		}
	}
	checkFields(got)

	raw := []byte(want)
	parsed, err := ParseEnvelope(raw, codecVectorLimits())
	requireCanonicalBytes(t, parsed.CanonicalBytes(), err, want)
	clear(raw)
	checkFields(parsed)

	t.Run("baseline-alias", func(t *testing.T) {
		alias := scopeZeroAlias(t)
		evidence := BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1, LegacyAlias: alias}
		fields := scopeBaselineFields(evidence, true)
		changed := [32]byte{1}
		*alias, err = LegacyBaselineAliasFromBytes(changed[:])
		if err != nil {
			t.Fatal("valid replacement baseline alias refused")
		}
		want := swapWire(t, wireE1, `"legacy_alias":null`,
			`"legacy_alias":"`+base64.RawURLEncoding.EncodeToString(make([]byte, 32))+`"`)
		value, err := NewEnvelope(fields, codecVectorLimits())
		requireCanonicalBytes(t, value.CanonicalBytes(), err, want)
	})
}

func TestSyncDPreferenceNormalizationBoundary(t *testing.T) {
	instant := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	doc := func(theme string) string {
		return `{"schema":"witself.dashboard-prefs.v1","theme":"` + theme + `"}`
	}
	t.Run("theme-valid", func(t *testing.T) {
		for _, theme := range []string{"auto", "Auto", strings.Repeat("A", 64)} {
			want := swapWire(t, wireE0, wireDocumentE0, doc(theme))
			requireSeam(t, doc(theme), instant, theme, want)
		}
		for _, tc := range []struct{ name, theme string }{
			{"underscore", "auto_mode"},
			{"dot", "auto.mode"},
			{"hyphen", "auto-mode"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				want := swapWire(t, wireE0, wireDocumentE0, doc(tc.theme))
				fields := envelopeFields0()
				fields.Payload.Document.Theme = tc.theme
				typed, err := NewEnvelope(fields, codecVectorLimits())
				requireCanonicalBytes(t, typed.CanonicalBytes(), err, want)
				requireWire(t, want, want)
				requireSeam(t, doc(tc.theme), instant, tc.theme, want)
			})
		}
	})
	t.Run("theme-invalid", func(t *testing.T) {
		for _, theme := range []string{strings.Repeat("A", 65), "", "a/b", " auto", "-auto"} {
			rejectSeam(t, doc(theme), instant, "invalid_value")
		}
		for _, token := range []string{"null", "1"} {
			raw := swapWire(t, wireDocumentE0, `"auto"`, token)
			rejectSeam(t, raw, instant, "invalid_type")
		}
	})
	t.Run("document-schema", func(t *testing.T) {
		rejectSeam(t, swapWire(t, wireDocumentE0, "prefs.v1", "prefs.v2"), instant, "invalid_value")
		rejectSeam(t, `{"schema":"witself.dashboard-prefs.v1","theme":"auto","extra":0}`, instant, "unknown_field")
		rejectSeam(t, `{"schema":"witself.dashboard-prefs.v1"}`, instant, "missing_field")
	})
	t.Run("public-byte-bound", func(t *testing.T) {
		raw := wireDocumentE0 + strings.Repeat(" ", 4096-len(wireDocumentE0))
		requireSeam(t, raw, instant, "auto", wireE0)
		rejectSeam(t, raw+" ", instant, "input_limit")
	})
	t.Run("normalized-public-output", func(t *testing.T) {
		requireSeam(t, doc("dark"), instant, "dark", swapWire(t, wireE0, wireDocumentE0, doc("dark")))
		duplicate := `{"schema":"witself.dashboard-prefs.v1","theme":"auto","theme":"dark"}`
		rejectSeam(t, duplicate, instant, "duplicate_field")
		rejectWire(t, swapWire(t, wireE0, wireDocumentE0, duplicate), "duplicate_field")
	})
	t.Run("source-utc-precision", func(t *testing.T) {
		local := time.Date(2026, 1, 2, 4, 4, 5, 6000, time.FixedZone("", 3600))
		requireSeam(t, wireDocumentE0, local, "auto", wireE0)
		requireSeam(t, wireDocumentE0, local.Add(time.Nanosecond), "auto", swapWire(t, wireE0, wireTimestamp, wireTimestampPlusNS))
	})
	t.Run("source-zero", func(t *testing.T) {
		rejectSeam(t, wireDocumentE0, time.Time{}, "invalid_value")
		zero, err := NewTimestamp(time.Time{})
		requireCodecFailure(t, zero, err, "invalid_value")
		rejectWire(t, swapWire(t, wireE0, wireTimestamp, "0001-01-01T00:00:00.000000000Z"), "invalid_value")
		want := swapWire(t, wireE0, wireTimestamp, "0001-01-01T00:00:00.000000001Z")
		requireWire(t, want, want)
		requireSeam(t, wireDocumentE0, time.Time{}.Add(time.Nanosecond), "auto", want)
	})
	t.Run("source-time-wire", func(t *testing.T) {
		for _, bad := range []string{
			"2026-01-02T03:04:05.000006Z", "2026-01-02T04:04:05.000006000+01:00",
			"2026-02-29T03:04:05.000006000Z", "2026-01-02T03:04:60.000006000Z",
		} {
			rejectWire(t, swapWire(t, wireE0, wireTimestamp, bad), "invalid_value")
		}
	})
	t.Run("baseline-pinned", testPinnedBaseline)
	t.Run("operation-predecessor", func(t *testing.T) {
		basis := wireOperationBasis(4)
		raw := swapWire(t, wireE0, wireBasisE0, basis)
		f := scopeOperationFields(4)
		value, err := NewEnvelope(f, codecVectorLimits())
		requireCanonicalBytes(t, value.CanonicalBytes(), err, raw)
		requireWire(t, raw, raw)

		f.Basis.Dependencies = nil
		missing := swapWire(t, raw, `"dependencies":[`+scopeDependencyWire("operation", 4)+`]`, `"dependencies":[]`)
		checkEnvelopeRefusal(t, f, missing, "invalid_scope")

		self := replaceWireCount(t, raw, `"`+wireHex(4)+`"`, `"`+wireHex(1)+`"`, 2)
		checkEnvelopeRefusal(t, scopeOperationFields(1), self, "invalid_scope")
		absent := swapWire(t, wireE0, `"dependencies":[]`, `"dependencies":[`+scopeDependencyWire("baseline_revision", 6)+`]`)
		f = envelopeFields0()
		f.Basis.Dependencies = []Dependency{{Kind: "baseline_revision", ID: wireID(6)}}
		checkEnvelopeRefusal(t, f, absent, "invalid_scope")
	})
	t.Run("deleted-predecessor", func(t *testing.T) {
		f := envelopeFields0()
		f.Basis.Prior = DeletedPrior(wireID(3), wireID(4))
		prior := `{"deletion_generation":"` + wireHex(3) + `","deletion_operation_id":"` + wireHex(4) + `","kind":"deleted"}`
		raw := swapWire(t, wireE0, `{"kind":"absent"}`, prior)
		checkEnvelopeRefusal(t, f, raw, "unsupported_capability")
	})
}

func requireSeam(t *testing.T, raw string, instant time.Time, theme, wantEnvelope string) {
	t.Helper()
	payload, occurred, err := PreferenceFromValidated([]byte(raw), instant, codecVectorLimits())
	if err != nil || payload != (PreferencePayload{
		AdapterVersion: 1, Document: PreferenceDocument{Schema: "witself.dashboard-prefs.v1", Theme: theme},
	}) {
		t.Fatal("preference seam differs from the literal payload")
	}
	f := envelopeFields0()
	f.Payload = payload
	f.Context.Actions[0].OccurredAt = occurred
	got, err := NewEnvelope(f, codecVectorLimits())
	requireCanonicalBytes(t, got.CanonicalBytes(), err, wantEnvelope)
}

func rejectSeam(t *testing.T, raw string, instant time.Time, code ErrorCode) {
	t.Helper()
	payload, occurred, err := PreferenceFromValidated([]byte(raw), instant, codecVectorLimits())
	requireCodecFailure(t, payload, err, code)
	requireCodecFailure(t, occurred, err, code)
}

func testPinnedBaseline(t *testing.T) {
	evidence := BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1}
	baseline := scopeDependencyWire("baseline_revision", 6)
	want := swapWire(t, wireE1, wireDependenciesE1, "["+baseline+"]")
	got, err := NewEnvelope(scopeBaselineFields(evidence, false), codecVectorLimits())
	requireCanonicalBytes(t, got.CanonicalBytes(), err, want)
	requireWire(t, want, want)

	for _, tc := range []struct {
		name, dependencies string
		members            []Dependency
	}{
		{"missing", "[]", nil},
		{"different", "[" + scopeDependencyWire("baseline_revision", 38) + "]", []Dependency{{Kind: "baseline_revision", ID: wireID(38)}}},
		{"unrelated-additional", "[" + baseline + "," + scopeDependencyWire("baseline_revision", 38) + "]",
			[]Dependency{{Kind: "baseline_revision", ID: wireID(6)}, {Kind: "baseline_revision", ID: wireID(38)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := scopeBaselineFields(evidence, false)
			f.Basis.Dependencies = tc.members
			raw := swapWire(t, want, "["+baseline+"]", tc.dependencies)
			checkEnvelopeRefusal(t, f, raw, "invalid_scope")
		})
	}
	t.Run("epoch", func(t *testing.T) {
		evidence.CaptureEpoch = 2
		f := scopeBaselineFields(evidence, false)
		f.Context.CaptureEpoch = 1
		raw := swapWire(t, want, `"prior":{"capture_epoch":"1"`, `"prior":{"capture_epoch":"2"`)
		checkEnvelopeRefusal(t, f, raw, "invalid_scope")
	})
}

func TestSyncDComparisonCustody(t *testing.T) {
	e0 := requireWire(t, wireE0, wireE0)
	binding := binding0()
	dark := swapWire(t, wireE0, `"theme":"auto"`, `"theme":"dark"`)
	f := envelopeFields0()
	result := PreferenceResult{Context: f.Context, ObjectGeneration: f.Basis.ObjectGeneration, Payload: f.Payload}

	t.Run("input-oracle", func(t *testing.T) {
		original := requireInputOracle(t, e0, binding, hmacKey0, wireE0)
		normalized := requireWire(t, wireReversedE0(), wireE0)
		other := requireInputOracle(t, normalized, binding, hmacKey0, wireE0)
		requireInputEquality(t, original, other, true)
	})
	t.Run("key-material", func(t *testing.T) {
		a := requireInputOracle(t, e0, binding, hmacKey0, wireE0)
		b := requireInputOracle(t, e0, binding, hmacKey1, wireE0)
		requireInputEquality(t, a, b, false)
	})
	t.Run("key-id", func(t *testing.T) {
		a := requireInputOracle(t, e0, binding, hmacKey0, wireE0)
		other := binding
		other.KeyID = "compare-a-b"
		b := requireInputOracle(t, e0, other, hmacKey0, wireE0)
		const domain = "witself.sync.input.v1"
		if oracleMAC(hmacKey0, oracleFrame(domain, binding, wireE0)) ==
			oracleMAC(hmacKey0, oracleFrame(domain, other, wireE0)) {
			t.Fatal("distinct comparison key IDs must change the oracle commitment")
		}
		equal, err := EqualInput(a, b)
		requireCodecFailure(t, equal, err, "invalid_scope")
	})
	t.Run("key-id-max", func(t *testing.T) {
		longBinding := binding
		longBinding.KeyID = ComparisonKeyID(strings.Repeat("k", 128))
		// The comparison key is external to the canonical envelope.
		typed, err := NewEnvelope(envelopeFields0(), codecVectorLimits())
		requireCanonicalBytes(t, typed.CanonicalBytes(), err, wireE0)
		for _, e := range []Envelope{typed, requireWire(t, wireE0, wireE0)} {
			requireInputOracle(t, e, longBinding, hmacKey0, wireE0)
		}
	})
	t.Run("account-and-operation", func(t *testing.T) {
		account := swapWire(t, wireE0, `"account_id":"acct-a"`, `"account_id":"acct-a-b"`)
		operation := replaceWireCount(t, wireE0, `"`+wireHex(1)+`"`, `"`+wireHex(33)+`"`, 2)
		accountBinding, operationBinding := binding, binding
		accountBinding.AccountID = "acct-a-b"
		operationBinding.OperationID = wireID(33)
		checkInputs := []struct {
			wire    string
			binding ComparisonBinding
		}{{account, accountBinding}, {operation, operationBinding}}
		const domain = "witself.sync.input.v1"
		baseFrame := oracleFrame(domain, binding, wireE0)
		baseMAC := oracleMAC(hmacKey0, baseFrame)
		for _, tc := range checkInputs {
			e := requireWire(t, tc.wire, tc.wire)
			requireInputOracle(t, e, tc.binding, hmacKey0, tc.wire)
			frame := oracleFrame(domain, tc.binding, tc.wire)
			if bytes.Equal(frame, baseFrame) || oracleMAC(hmacKey0, frame) == baseMAC {
				t.Fatal("changed account or operation did not change framing and commitment")
			}
			checkInputRefusal(t, e, binding, "invalid_scope")
		}
	})
	t.Run("changed-payload", func(t *testing.T) {
		a := requireInputOracle(t, e0, binding, hmacKey0, wireE0)
		b := requireInputOracle(t, requireWire(t, dark, dark), binding, hmacKey0, dark)
		requireInputEquality(t, a, b, false)
	})
	t.Run("result-domain", func(t *testing.T) {
		want := oracleFrame("witself.sync.preference-result.v1", binding, scopeResultWire())
		digest := oracleMAC(hmacKey0, want)
		provider := newComparisonFrameCheck(t, want, digest)
		got, err := ComputePreferenceResult(result, binding, provider, codecVectorLimits())
		requireAssertion(t, got, err, digest)
		provider.requireCalls(t, 1)

		builtIn, err := NewHMACSHA256(hmacKey0)
		if err != nil {
			t.Fatal("valid comparison key refused")
		}
		got, err = ComputePreferenceResult(result, binding, builtIn, codecVectorLimits())
		requireAssertion(t, got, err, digest)
		if digest == oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, wireE0)) {
			t.Fatal("input and result oracle commitments must differ")
		}
		r, err := ParseSignedReceipt([]byte(wireR0), oracleReceiptSignature(wireR0, false), codecVectorLimits())
		if err != nil || CheckReceiptResult(verifiedOrdinaryVector(t, r), got) != nil {
			t.Fatal("computed result must match the independently signed result assertion")
		}
		inputAsResult := swapWire(t, wireR0, `"result_commitment":"`+receiptAssertionText(resultR0)+`"`,
			`"result_commitment":"`+receiptAssertionText(inputR0)+`"`)
		r, err = ParseSignedReceipt([]byte(inputAsResult), oracleReceiptSignature(inputAsResult, false), codecVectorLimits())
		if err != nil {
			t.Fatal("receipt with independent input commitment as its result must parse")
		}
		requireCodecFailure(t, struct{}{}, CheckReceiptResult(verifiedOrdinaryVector(t, r), got), "expectation_mismatch")
	})
	t.Run("no-provider", func(t *testing.T) {
		sentinel := errors.New("synthetic-provider-error-canary")
		failing := &comparisonProbe{sum: func(_ []byte) ([32]byte, error) {
			return [32]byte{1}, sentinel
		}}
		for _, provider := range []ComparisonMAC{nil, (*comparisonProbe)(nil), failing} {
			input, err := ComputeInput(e0, binding, provider, codecVectorLimits())
			requireCodecFailure(t, input, err, "comparison_unavailable")
			assertNoProviderError(t, err, sentinel)
			assertion, err := ComputePreferenceResult(result, binding, provider, codecVectorLimits())
			requireCodecFailure(t, assertion, err, "comparison_unavailable")
			assertNoProviderError(t, err, sentinel)
		}
		failing.requireCalls(t, 2)
	})
	t.Run("scope-before-provider", func(t *testing.T) {
		for _, mutate := range []func(*ComparisonBinding){
			func(bound *ComparisonBinding) { bound.AccountID = "acct-a-b" },
			func(bound *ComparisonBinding) { bound.OperationID = wireID(33) },
		} {
			bad := binding
			mutate(&bad)
			checkInputRefusal(t, e0, bad, "invalid_scope")
			checkResultRefusal(t, result, bad, "invalid_scope")
		}
	})
	t.Run("reserved-key", func(t *testing.T) {
		bad := binding
		bad.KeyID = "local-capture-v1"
		checkInputRefusal(t, e0, bad, "legacy_unsupported")
		checkResultRefusal(t, result, bad, "legacy_unsupported")
	})
	t.Run("key-length-and-copy", func(t *testing.T) {
		for _, bad := range [][]byte{nil, make([]byte, 31), make([]byte, 33)} {
			provider, err := NewHMACSHA256(bad)
			requireCodecFailure(t, provider, err, "invalid_value")
		}
		key := bytes.Clone(hmacKey0)
		builtIn, err := NewHMACSHA256(key)
		if err != nil {
			t.Fatal("valid comparison key refused")
		}
		key[0] ^= 1
		want := oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, wireE0))
		got, err := ComputeInput(e0, binding, builtIn, codecVectorLimits())
		if err != nil {
			t.Fatal("valid input refused")
		}
		requireAssertion(t, got.Commitment(), nil, want)
	})
	t.Run("expectation-pairing", func(t *testing.T) {
		ordinary := requireInputOracle(t, e0, binding, hmacKey0, wireE0).open()
		changed := requireInputOracle(t, requireWire(t, dark, dark), binding, hmacKey0, dark).open()
		// Cut D will consume these exact bytes to reject a cross-pair, even
		// though the two submissions share the binding.
		if ordinary.binding != binding || changed.binding != binding ||
			string(ordinary.canonical) != wireE0 || string(changed.canonical) != dark {
			t.Fatal("computed inputs did not retain their exact envelope and binding")
		}
		pair, err := ExpectOperation(e0, ComputedInput{seal(ordinary)})
		if err != nil || pair.open == nil {
			t.Fatal("matching envelope and computed input must form an expectation")
		}
		other := requireWire(t, dark, dark)
		pair, err = ExpectOperation(other, ComputedInput{seal(changed)})
		if err != nil || pair.open == nil {
			t.Fatal("matching changed envelope and computed input must form an expectation")
		}
		pair, err = ExpectOperation(e0, ComputedInput{seal(changed)})
		requireCodecFailure(t, pair, err, "invalid_scope")
	})
	t.Run("zero-wrapper", func(t *testing.T) {
		checkInputRefusal(t, Envelope{}, binding, "invalid_value")
		c := requireInputOracle(t, e0, binding, hmacKey0, wireE0)
		for _, args := range [][2]ComputedInput{{{}, c}, {c, {}}, {{}, {}}} {
			equal, err := EqualInput(args[0], args[1])
			requireCodecFailure(t, equal, err, "invalid_value")
		}
		if (ComputedInput{}).Commitment().open != nil {
			t.Fatal("zero computed input accessor fabricated a commitment")
		}
		pair, err := ExpectOperation(e0, ComputedInput{})
		requireCodecFailure(t, pair, err, "invalid_value")
		pair, err = ExpectOperation(Envelope{}, c)
		requireCodecFailure(t, pair, err, "invalid_value")
	})
	t.Run("budgets-before-provider", func(t *testing.T) {
		for _, tc := range []struct {
			code   ErrorCode
			change func(*Limits)
		}{
			{"invalid_limits", func(l *Limits) { l.MaxInputBytes = 0 }},
			{"canonical_limit", func(l *Limits) { l.MaxCanonicalBytes = 1 }},
			{"depth_limit", func(l *Limits) { l.MaxDepth = 1 }},
			{"node_limit", func(l *Limits) { l.MaxNodes = 1 }},
			{"member_limit", func(l *Limits) { l.MaxContainerMembers = 1 }},
			{"string_limit", func(l *Limits) { l.MaxStringBytes = 1 }},
		} {
			t.Run(string(tc.code), func(t *testing.T) {
				limits, provider := codecVectorLimits(), &comparisonProbe{}
				tc.change(&limits)
				input, err := ComputeInput(e0, binding, provider, limits)
				requireCodecFailure(t, input, err, tc.code)
				assertion, err := ComputePreferenceResult(result, binding, provider, limits)
				requireCodecFailure(t, assertion, err, tc.code)
				provider.requireCalls(t, 0)
			})
		}
	})
	t.Run("provider-message-owned", func(t *testing.T) {
		inputFrame := oracleFrame("witself.sync.input.v1", binding, wireE0)
		inputDigest := oracleMAC(hmacKey0, inputFrame)
		inputProbe := newComparisonFrameCheck(t, inputFrame, inputDigest)
		got, err := ComputeInput(e0, binding, inputProbe, codecVectorLimits())
		if err != nil {
			t.Fatal("comparison refused a mutating provider returning a valid result")
		}
		inputProbe.requireCalls(t, 1)
		requireAssertion(t, got.Commitment(), nil, inputDigest)
		if got.open == nil || string(got.open().canonical) != wireE0 {
			t.Fatal("provider message mutation changed the retained computed envelope bytes")
		}
		requireCanonicalBytes(t, e0.CanonicalBytes(), nil, wireE0)

		resultFrame := oracleFrame("witself.sync.preference-result.v1", binding, scopeResultWire())
		resultDigest := oracleMAC(hmacKey0, resultFrame)
		resultProbe := newComparisonFrameCheck(t, resultFrame, resultDigest)
		assertion, err := ComputePreferenceResult(result, binding, resultProbe, codecVectorLimits())
		requireAssertion(t, assertion, err, resultDigest)
		resultProbe.requireCalls(t, 1)
		retried := newComparisonFrameCheck(t, resultFrame, resultDigest)
		assertion, err = ComputePreferenceResult(result, binding, retried, codecVectorLimits())
		requireAssertion(t, assertion, err, resultDigest)
		retried.requireCalls(t, 1)
	})
	t.Run("constant-time-sites", testInputConstantTime)
	t.Run("provider-panic", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			compute func(ComparisonMAC)
		}{
			{"input", func(p ComparisonMAC) { _, _ = ComputeInput(e0, binding, p, codecVectorLimits()) }},
			{"result", func(p ComparisonMAC) { _, _ = ComputePreferenceResult(result, binding, p, codecVectorLimits()) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sentinel := errors.New("synthetic provider panic")
				probe := &comparisonProbe{sum: func([]byte) ([32]byte, error) { panic(sentinel) }}
				func() {
					defer func() {
						if recover() != sentinel {
							t.Fatal("compute did not propagate the provider panic unchanged")
						}
					}()
					tc.compute(probe)
				}()
				probe.requireCalls(t, 1)
			})
		}
	})
}

func scopeResultWire() string {
	return `{"context":` + wireContext + `,"object_generation":"` + wireHex(3) +
		`","payload":{"adapter_version":1,"document":` + wireDocumentE0 + `}}`
}

type comparisonProbe struct {
	calls int
	sum   func([]byte) ([32]byte, error)
}

func (p *comparisonProbe) Sum(message []byte) ([32]byte, error) {
	if p == nil {
		return [32]byte{}, nil
	}
	p.calls++
	if p.sum != nil {
		return p.sum(message)
	}
	return [32]byte{}, nil
}

func (p *comparisonProbe) requireCalls(t *testing.T, want int) {
	t.Helper()
	if p.calls != want {
		t.Fatalf("comparison provider called %d times, want %d", p.calls, want)
	}
}

func newComparisonFrameCheck(t *testing.T, want []byte, digest [32]byte) *comparisonProbe {
	t.Helper()
	return &comparisonProbe{sum: func(frame []byte) ([32]byte, error) {
		t.Helper()
		if !bytes.Equal(frame, want) {
			t.Fatal("provider message differs from independent length-prefixed literal")
		}
		clear(frame)
		return digest, nil
	}}
}

func requireAssertion(t *testing.T, got Commitment, err error, want [32]byte) {
	t.Helper()
	if err != nil || got.open == nil || got.open() != want {
		t.Fatal("commitment differs from independently computed HMAC")
	}
}

func requireInputEquality(t *testing.T, a, b ComputedInput, want bool) {
	t.Helper()
	if got, err := EqualInput(a, b); err != nil || got != want {
		t.Fatalf("EqualInput differs from expected equality %t", want)
	}
}

func checkInputRefusal(t *testing.T, envelope Envelope, binding ComparisonBinding, code ErrorCode) {
	t.Helper()
	provider := &comparisonProbe{}
	got, err := ComputeInput(envelope, binding, provider, codecVectorLimits())
	requireCodecFailure(t, got, err, code)
	provider.requireCalls(t, 0)
}

func checkResultRefusal(t *testing.T, result PreferenceResult, binding ComparisonBinding, code ErrorCode) {
	t.Helper()
	provider := &comparisonProbe{}
	got, err := ComputePreferenceResult(result, binding, provider, codecVectorLimits())
	requireCodecFailure(t, got, err, code)
	provider.requireCalls(t, 0)
}

func assertNoProviderError(t *testing.T, err, sentinel error) {
	t.Helper()
	if errors.Is(err, sentinel) || strings.Contains(err.Error(), sentinel.Error()) {
		t.Fatal("codec error exposes injected provider error")
	}
}

func TestSyncDLegacyMalformedIdentity(t *testing.T) {
	const legacy = `{"operation":"preferences.put","effect":{"schema":"witself.dashboard-prefs.v1","theme":"auto"},"dependencies":{"prior_revision":"absent"}}`
	t.Run("exact-legacy", func(t *testing.T) {
		rejectWire(t, legacy, "legacy_unsupported")
		rejectWire(t, `{"dependencies":{"prior_revision":"absent"},"operation":"preferences.put","effect":{"schema":"witself.dashboard-prefs.v1","theme":"auto"}}`, "legacy_unsupported")
		limits := codecVectorLimits()
		limits.MaxInputBytes = len(legacy) - 1
		got, err := ParseEnvelope([]byte(legacy), limits)
		requireCodecFailure(t, got, err, "input_limit")
		limits = codecVectorLimits()
		limits.MaxDepth = 2
		got, err = ParseEnvelope([]byte(legacy), limits)
		requireCodecFailure(t, got, err, "depth_limit")
		rejectWire(t, legacy+" {}", "invalid_json")
	})
	t.Run("legacy-lookalikes", func(t *testing.T) {
		rejectWire(t, swapWire(t, legacy, `,"dependencies":{"prior_revision":"absent"}`, ""), "unknown_field")
		rejectWire(t, legacy[:len(legacy)-1]+`,"extra":0}`, "unknown_field")
		rejectWire(t, swapWire(t, legacy, wireDocumentE0, "null"), "unknown_field")
		rejectWire(t, swapWire(t, legacy, `"operation":"preferences.put"`, `"operation":0`), "unknown_field")
		rejectWire(t, swapWire(t, legacy, `{"prior_revision":"absent"}`, `[]`), "unknown_field")

		f := envelopeFields0()
		result := PreferenceResult{Context: f.Context, ObjectGeneration: f.Basis.ObjectGeneration, Payload: f.Payload}
		reserved := binding0()
		reserved.KeyID = "local-capture-v1"
		checkInputRefusal(t, requireWire(t, wireE0, wireE0), reserved, "legacy_unsupported")
		checkResultRefusal(t, result, reserved, "legacy_unsupported")
		const currentKey = `"comparison_key_id":"compare-a"`
		const reservedKey = `"comparison_key_id":"local-capture-v1"`
		rejectOrdinaryTransport(t, swapWire(t, wireR0, currentKey, reservedKey), "legacy_unsupported")
		rejectReuseTransport(t, swapWire(t, wireU0, currentKey, reservedKey), "legacy_unsupported")
	})
	t.Run("unidentified", func(t *testing.T) {
		rejectWire(t, "{}", "missing_field")
		rejectWire(t, `{"context":]`, "invalid_json")
	})
	t.Run("zero-or-incomplete", func(t *testing.T) {
		var zero Envelope
		checkInputRefusal(t, zero, binding0(), "invalid_value")
		if got := zero.CanonicalBytes(); got != nil {
			t.Fatal("zero envelope accessor fabricated canonical bytes")
		}
		if got := zero.Fields(); !reflect.DeepEqual(got, EnvelopeFields{}) {
			t.Fatal("zero envelope accessor fabricated original fields")
		}
		equal, err := EqualInput(ComputedInput{}, ComputedInput{})
		requireCodecFailure(t, equal, err, "invalid_value")
		pair, err := ExpectOperation(zero, ComputedInput{})
		requireCodecFailure(t, pair, err, "invalid_value")

		calls := 0
		signer := receiptVectorSigner(func([]byte) ([]byte, error) {
			calls++
			return nil, errors.New("zero record reached the signer")
		})
		ordinary := receiptFields0(t)
		ordinaryBinding := receiptVectorBinding(ordinary.Subject.Context.AccountID, ordinary.Issuer, false)
		signed, err := SignReceipt(Receipt{}, ordinaryBinding, signer, codecVectorLimits())
		requireCodecFailure(t, signed, err, "invalid_value")
		reuse := reuseFields0(t)
		reuseBinding := receiptVectorBinding(reuse.Subject.Context.AccountID, reuse.Issuer, true)
		refusal, err := SignReuseRefusal(ReuseRefusal{}, reuseBinding, signer, codecVectorLimits())
		requireCodecFailure(t, refusal, err, "invalid_value")
		if calls != 0 {
			t.Fatal("zero unsigned record must not reach the signer")
		}

		missing := swapWire(t, wireE0, `,"occurred_at":"`+wireTimestamp+`"`, "")
		rejectWire(t, missing, "missing_field")
		rejectWire(t, swapWire(t, wireE0, wireTimestamp, "0001-01-01T00:00:00.000000000Z"), "invalid_value")
	})
}

func testInputConstantTime(t *testing.T) {
	source, err := os.ReadFile("envelope.go")
	if err != nil {
		t.Fatal("cannot read envelope comparison source")
	}
	file, err := parser.ParseFile(token.NewFileSet(), "envelope.go", source, 0)
	if err != nil {
		t.Fatal("cannot parse envelope comparison source")
	}
	if !inputEqualityUsesConstantTime(file) {
		t.Fatal("EqualInput must decide equality with crypto/subtle.ConstantTimeCompare over both commitments")
	}
	decision := inputEqualityDecision(inputEqualityBody(file))
	operands := decision.Results[0].(*ast.BinaryExpr).X.(*ast.CallExpr).Args
	for _, replacement := range []ast.Expr{
		&ast.BinaryExpr{X: operands[0].(*ast.SliceExpr).X, Op: token.EQL, Y: operands[1].(*ast.SliceExpr).X},
		&ast.CallExpr{Fun: &ast.SelectorExpr{X: ast.NewIdent("bytes"), Sel: ast.NewIdent("Equal")}, Args: operands},
	} {
		decision.Results[0] = replacement
		if inputEqualityUsesConstantTime(file) {
			t.Fatal("source guard accepted a nonconstant-time equality decision")
		}
	}
}

func inputEqualityUsesConstantTime(file *ast.File) bool {
	body := inputEqualityBody(file)
	decision := inputEqualityDecision(body)
	if decision == nil || !inputEqualitySetup(body) {
		return false
	}
	equal, ok := decision.Results[0].(*ast.BinaryExpr)
	if !ok || equal.Op != token.EQL {
		return false
	}
	one, ok := equal.Y.(*ast.BasicLit)
	if !ok || one.Kind != token.INT || one.Value != "1" {
		return false
	}
	resultErr, ok := decision.Results[1].(*ast.Ident)
	if !ok || resultErr.Name != "nil" || resultErr.Obj != nil {
		return false
	}
	call, ok := equal.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || !inputComparisonOperands(call.Args) {
		return false
	}
	fn, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || fn.Sel.Name != "ConstantTimeCompare" {
		return false
	}
	receiver, ok := fn.X.(*ast.Ident)
	if !ok || receiver.Obj != nil {
		return false
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err == nil && path == "crypto/subtle" {
			if spec.Name == nil {
				return receiver.Name == "subtle"
			}
			return receiver.Name == spec.Name.Name
		}
	}
	return false
}

func inputEqualityDecision(body *ast.BlockStmt) *ast.ReturnStmt {
	if body != nil && len(body.List) > 0 {
		if returned, ok := body.List[len(body.List)-1].(*ast.ReturnStmt); ok && len(returned.Results) == 2 {
			return returned
		}
	}
	return nil
}

func inputEqualityBody(file *ast.File) *ast.BlockStmt {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "EqualInput" {
			return fn.Body
		}
	}
	return nil
}

func inputEqualitySetup(body *ast.BlockStmt) bool {
	// Allow only wrapper and binding checks and commitment extraction before the
	// final return. This also rules out comparisons hidden behind helper calls.
	const setup = `{
	if a.open == nil || b.open == nil {
		return false, CodecError{invalidValue}
	}
	first, second := a.open(), b.open()
	if first.binding != second.binding {
		return false, CodecError{invalidScope}
	}
	left, right := first.commitment.open(), second.commitment.open()
}`
	var rendered bytes.Buffer
	prefix := &ast.BlockStmt{List: body.List[:len(body.List)-1]}
	if err := format.Node(&rendered, token.NewFileSet(), prefix); err != nil || rendered.String() != setup {
		return false
	}

	// Count the three validation comparisons above and the single comparison
	// of the protected call's result, which the caller verifies separately.
	comparisons := 0
	ast.Inspect(body, func(node ast.Node) bool {
		if binary, ok := node.(*ast.BinaryExpr); ok {
			switch binary.Op {
			case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
				comparisons++
			}
		}
		return true
	})
	return comparisons == 4
}

func inputComparisonOperands(args []ast.Expr) bool {
	source := [2]string{}
	for i, arg := range args {
		slice, ok := arg.(*ast.SliceExpr)
		if !ok || slice.Low != nil || slice.High != nil || slice.Max != nil {
			return false
		}
		id, ok := slice.X.(*ast.Ident)
		if !ok {
			return false
		}
		source[i] = id.Name
	}
	return source == [2]string{"left", "right"} || source == [2]string{"right", "left"}
}

func testEnvelopeSealedPayloads(t *testing.T) {
	// Diagnostic probes use distinguishable values even where the wire profile
	// constrains a field to one constant or makes variant fields exclusive.
	canonical := [32]byte([]byte("canonical-body-diagnostic-canary"))
	rawAlias := [32]byte([]byte("baseline-alias-diagnostic-canary"))
	alias, err := LegacyBaselineAliasFromBytes(rawAlias[:])
	if err != nil {
		t.Fatal("alias probe construction failed")
	}
	baseline := BaselineEvidence{
		SnapshotID:   [16]byte([]byte("snapshot-canary!")),
		RevisionID:   [16]byte([]byte("revision-canary!")),
		CaptureEpoch: 673192714,
		LegacyAlias:  &alias,
	}
	prior := Prior{seal(priorData{
		kind: "private-prior-variant-canary", baseline: baseline,
		operation: [16]byte([]byte("prior-op-canary!")), generation: [16]byte([]byte("prior-gen-canary")),
	})}
	priorCanaries := []diagnosticCanary{
		diagnosticText("prior tag", "private-prior-variant-canary"),
		diagnosticID("baseline snapshot", baseline.SnapshotID),
		diagnosticID("baseline revision", baseline.RevisionID),
		diagnosticText("baseline capture epoch", "673192714"),
		diagnosticBytes("baseline alias", rawAlias),
		diagnosticID("prior operation", prior.open().operation),
		diagnosticID("deleted generation", prior.open().generation),
	}
	t.Run("Prior", func(t *testing.T) {
		assertSealedDiagnostics(t, prior, priorCanaries...)
	})

	stamp, err := ParseTimestamp("2083-04-05T06:07:08.173020148Z")
	if err != nil {
		t.Fatal("timestamp probe construction failed")
	}
	agent := AgentID("actor-agent-diagnostic-canary")
	fields := EnvelopeFields{
		EnvelopeVersion: 286178941, SchemaVersion: 286178942, ProtocolVersion: 286178943,
		Family: "family-diagnostic-canary", Kind: "envelope-kind-diagnostic-canary",
		Context: Context{
			AccountID: "account-diagnostic-canary", RealmID: "realm-diagnostic-canary", AgentID: "context-agent-diagnostic-canary",
			OperationID: [16]byte([]byte("operation-canary")), CaptureEpoch: 682349175,
			Incarnation: Incarnation{LifecycleEpoch: 718934562, RestoreMarker: [16]byte([]byte("restore-canary!!"))},
			Origin: Origin{InstallationID: "installation-diagnostic-canary", ReplicaID: "replica-diagnostic-canary",
				WriteLineageID: "lineage-diagnostic-canary", OriginSequence: 891624730},
			Actor: Actor{PrincipalKind: "principal-kind-diagnostic-canary", PrincipalID: "principal-id-diagnostic-canary",
				AgentID: &agent, AccessProfile: "access-profile-diagnostic-canary", PolicyRevisionID: "policy-revision-diagnostic-canary",
				EnrollmentGenerationID: "enrollment-diagnostic-canary", GrantID: "grant-diagnostic-canary"},
			Actions: []Action{{ActionID: [16]byte([]byte("action-id-canary")), Kind: "action-kind-diagnostic-canary", OccurredAt: stamp}},
		},
		Basis: PreferenceBasis{
			ObjectGeneration: [16]byte([]byte("object-gen-probe")), Prior: prior,
			Dependencies: []Dependency{{Kind: "dependency-kind-diagnostic-canary", ID: [16]byte([]byte("dependency-probe"))}},
		},
		Payload: PreferencePayload{AdapterVersion: 286178944, Document: PreferenceDocument{
			Schema: "schema-diagnostic-canary", Theme: "theme-diagnostic-canary",
		}},
	}
	t.Run("Envelope", func(t *testing.T) {
		c := fields.Context
		canaries := append([]diagnosticCanary{}, priorCanaries...)
		canaries = append(canaries,
			diagnosticText("envelope version", "286178941"), diagnosticText("schema version", "286178942"),
			diagnosticText("protocol version", "286178943"), diagnosticText("adapter version", "286178944"),
			diagnosticText("family", fields.Family), diagnosticText("operation kind", fields.Kind),
			diagnosticText("account ID", string(c.AccountID)), diagnosticText("realm ID", string(c.RealmID)),
			diagnosticText("context agent ID", string(c.AgentID)), diagnosticID("operation ID", c.OperationID),
			diagnosticText("capture epoch", "682349175"), diagnosticText("lifecycle epoch", "718934562"),
			diagnosticID("restore marker", c.Incarnation.RestoreMarker),
			diagnosticText("installation ID", string(c.Origin.InstallationID)), diagnosticText("replica ID", string(c.Origin.ReplicaID)),
			diagnosticText("lineage ID", string(c.Origin.WriteLineageID)), diagnosticText("origin sequence", "891624730"),
			diagnosticText("actor kind", string(c.Actor.PrincipalKind)), diagnosticText("principal ID", string(c.Actor.PrincipalID)),
			diagnosticText("actor agent ID", string(*c.Actor.AgentID)), diagnosticText("access profile", c.Actor.AccessProfile),
			diagnosticText("policy revision", string(c.Actor.PolicyRevisionID)),
			diagnosticText("enrollment generation", string(c.Actor.EnrollmentGenerationID)), diagnosticText("grant ID", string(c.Actor.GrantID)),
			diagnosticID("action ID", c.Actions[0].ActionID), diagnosticText("action kind", c.Actions[0].Kind),
			diagnosticText("source time", "2083-04-05T06:07:08.173020148Z"),
			diagnosticID("object generation", fields.Basis.ObjectGeneration),
			diagnosticText("dependency kind", string(fields.Basis.Dependencies[0].Kind)),
			diagnosticID("dependency ID", fields.Basis.Dependencies[0].ID),
			diagnosticText("preference schema", fields.Payload.Document.Schema), diagnosticText("theme", fields.Payload.Document.Theme),
			diagnosticBlob("canonical bytes", canonical))
		assertSealedDiagnostics(t, Envelope{seal(envelopeData{fields: fields, canonical: canonical[:]})}, canaries...)
		t.Run("ExpectedOperation", func(t *testing.T) {
			testExpectedOperationSeal(t, Envelope{seal(envelopeData{fields: fields, canonical: canonical[:]})}, canaries)
		})
	})
	t.Run("ComputedInput", func(t *testing.T) {
		digest := [32]byte([]byte("comparison-mac-diagnostic-canary"))
		commitment, err := CommitmentFromBytes(digest[:])
		if err != nil {
			t.Fatal("commitment probe construction failed")
		}
		b := ComparisonBinding{
			AccountID: "binding-account-diagnostic-canary", OperationID: [16]byte([]byte("binding-op-probe")),
			KeyID: "binding-key-diagnostic-canary",
		}
		assertSealedDiagnostics(t, ComputedInput{seal(computedInputData{binding: b, commitment: commitment, canonical: canonical[:]})},
			diagnosticText("binding account", string(b.AccountID)), diagnosticID("binding operation", b.OperationID),
			diagnosticText("binding key label", string(b.KeyID)), diagnosticBytes("commitment", digest),
			diagnosticBlob("bound canonical bytes", canonical))
	})
	t.Run("HMACProvider", func(t *testing.T) {
		marker := [32]byte([]byte("built-in-key-diagnostic-canary!!"))
		p, err := NewHMACSHA256(marker[:])
		if err != nil {
			t.Fatal("provider probe construction failed")
		}
		assertSealedDiagnostics(t, p, diagnosticBytes("captured key", marker))
	})
	t.Run("Ed25519Signer", func(t *testing.T) {
		seed := [32]byte([]byte("built-in-ed25519-seed-canary!!!!"))
		key := ed25519.NewKeyFromSeed(seed[:])
		p, err := NewEd25519Signer(key)
		if err != nil {
			t.Fatal("signer probe construction failed")
		}
		public := [32]byte(key[32:])
		assertSealedDiagnostics(t, p, diagnosticBytes("captured seed", seed), diagnosticBytes("captured public half", public))
	})
	t.Run("format-every-aggregate", func(t *testing.T) {
		for _, value := range []any{
			fields, fields.Context, fields.Context.Incarnation, fields.Context.Origin, fields.Context.Actor, fields.Context.Actions[0],
			fields.Payload, fields.Payload.Document, fields.Basis, fields.Basis.Dependencies[0], baseline,
			ComparisonBinding{AccountID: "binding-formatter-probe"},
			PreferenceResult{Context: fields.Context, ObjectGeneration: fields.Basis.ObjectGeneration, Payload: fields.Payload},
			Envelope{}, Prior{}, ComputedInput{},
		} {
			typeOf := reflect.TypeOf(value)
			zero := reflect.Zero(typeOf).Interface()
			pointer := reflect.New(typeOf)
			pointer.Elem().Set(reflect.ValueOf(value))
			for _, operand := range []any{value, zero, pointer.Interface(), reflect.New(typeOf).Interface()} {
				for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%-40.3s"} {
					if fmt.Sprintf(format, operand) != typeOf.Name() {
						t.Fatalf("%s did not return fixed text for %q", typeOf.Name(), format)
					}
				}
			}
		}
	})
	testReceiptSealedPayloads(t, fields.Context)
}

func testExpectedOperationSeal(t *testing.T, envelope Envelope, envelopeCanaries []diagnosticCanary) {
	t.Helper()
	canonical := [32]byte([]byte("expected-op-input-bytes-canary!!"))
	rawInput := [32]byte([]byte("expected-op-commitment-canary!!!"))
	binding := ComparisonBinding{
		AccountID: "expected-op-input-account-canary", OperationID: [16]byte([]byte("expected-op-idx!")),
		KeyID: "expected-op-input-key-canary",
	}
	input := ComputedInput{seal(computedInputData{
		binding: binding, commitment: receiptAssertion(t, rawInput), canonical: canonical[:],
	})}
	canaries := append([]diagnosticCanary{}, envelopeCanaries...)
	canaries = append(canaries,
		diagnosticBlob("expected input canonical bytes", canonical), diagnosticBytes("expected input commitment", rawInput),
		diagnosticText("expected input account", string(binding.AccountID)), diagnosticID("expected input operation", binding.OperationID),
		diagnosticText("expected input key ID", string(binding.KeyID)))
	assertSealedDiagnostics(t, ExpectedOperation{seal(expectedOperationData{envelope: envelope, input: input})}, canaries...)
}

func diagnosticID(position string, id [16]byte) diagnosticCanary {
	needle := diagnosticText(position, string(id[:]))
	for _, verb := range []string{"v", "#v", "b", "c", "d", "o", "O", "U"} {
		needle.forms = append(needle.forms, fmt.Sprintf("%"+verb, id))
	}
	return needle
}

func diagnosticBlob(position string, raw [32]byte) diagnosticCanary {
	needle := diagnosticBytes(position, raw)
	needle.forms = append(needle.forms, fmt.Sprintf("%#v", raw[:]))
	return needle
}

// These inputs distinguish an explicit typed-slice preflight from a later
// refusal while checking the constructed tree.
func TestSyncDEnvelopeTypedValidation(t *testing.T) {
	t.Run("dependencies-before-traversal", func(t *testing.T) {
		fields := envelopeFields0()
		fields.Basis.Dependencies = make([]Dependency, 9)
		limits := codecVectorLimits()
		limits.MaxContainerMembers = 8
		e, err := NewEnvelope(fields, limits)
		requireCodecFailure(t, e, err, "member_limit")
	})
	t.Run("actions-before-traversal", func(t *testing.T) {
		fields := envelopeFields0()
		fields.Context.Actions = make([]Action, 9)
		limits := codecVectorLimits()
		limits.MaxContainerMembers = 8
		e, err := NewEnvelope(fields, limits)
		requireCodecFailure(t, e, err, "member_limit")

		probe := &comparisonProbe{}
		result := PreferenceResult{Context: fields.Context, ObjectGeneration: fields.Basis.ObjectGeneration, Payload: fields.Payload}
		c, err := ComputePreferenceResult(result, binding0(), probe, limits)
		requireCodecFailure(t, c, err, "member_limit")
		probe.requireCalls(t, 0)
	})
	t.Run("invalid-dependency-kind", func(t *testing.T) {
		fields := envelopeFields0()
		fields.Basis.Dependencies = []Dependency{{Kind: "unknown", ID: wireID(8)}}
		e, err := NewEnvelope(fields, codecVectorLimits())
		requireCodecFailure(t, e, err, "invalid_value")
	})
	t.Run("invalid-prior-and-alias", func(t *testing.T) {
		fields := envelopeFields0()
		fields.Basis.Prior = Prior{}
		e, err := NewEnvelope(fields, codecVectorLimits())
		requireCodecFailure(t, e, err, "invalid_value")
		fields = scopeBaselineFields(BaselineEvidence{
			SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1, LegacyAlias: &LegacyBaselineAlias{},
		}, false)
		e, err = NewEnvelope(fields, codecVectorLimits())
		requireCodecFailure(t, e, err, "invalid_value")
	})
}

func testReceiptSealedStructure(t *testing.T) {
	t.Helper()
	for _, value := range []any{
		Reference{}, CausalResult{}, ReuseCausalResult{}, Signature{}, Receipt{}, ReuseRefusal{}, SignedReceipt{}, SignedReuseRefusal{},
		HistoricalSignature{}, ExpectedOperation{},
	} {
		typ := reflect.TypeOf(value)
		t.Run(typ.Name(), func(t *testing.T) {
			if typ.Kind() != reflect.Struct || typ.NumField() != 1 {
				t.Fatal("record wrapper must have exactly one field")
			}
			field := typ.Field(0)
			storage := field.Type
			if field.IsExported() || storage.Kind() != reflect.Struct || storage.PkgPath() != typ.PkgPath() ||
				!strings.HasPrefix(storage.Name(), "sealed[") || storage.NumField() != 1 {
				t.Fatal("record wrapper must hold only the private sealed helper")
			}
			open := storage.Field(0)
			if open.Name != "open" || open.IsExported() || open.Type.Kind() != reflect.Func ||
				open.Type.NumIn() != 0 || open.Type.NumOut() != 1 || open.Type.IsVariadic() {
				t.Fatal("sealed record must have only a private zero-argument opener")
			}
			if !reflect.ValueOf(value).Field(0).Field(0).IsNil() {
				t.Fatal("zero record wrapper must have no opener")
			}
		})
	}
}

func testReceiptSealedPayloads(t *testing.T, context Context) {
	t.Helper()
	expected := referenceData{
		kind: "expected-reference-tag-probe", generation: [16]byte([]byte("expected-gen-idx")),
		revision: [16]byte([]byte("expected-rev-idx")), operation: [16]byte([]byte("expected-op-idxx")),
	}
	observed := referenceData{
		kind: "observed-reference-tag-probe", generation: [16]byte([]byte("observed-gen-idx")),
		revision: [16]byte([]byte("observed-rev-idx")), operation: [16]byte([]byte("observed-op-idxx")),
	}
	referenceCanaries := []diagnosticCanary{
		diagnosticText("reference tag", expected.kind), diagnosticID("reference generation", expected.generation),
		diagnosticID("reference revision", expected.revision), diagnosticID("reference operation", expected.operation),
	}
	ref := Reference{seal(expected)}
	t.Run("Reference", func(t *testing.T) { assertSealedDiagnostics(t, ref, referenceCanaries...) })

	dep := Dependency{Kind: "causal-dependency-kind-probe", ID: [16]byte([]byte("causal-depend-id"))}
	causal := causalResultData{
		kind: "causal-variant-probe", generation: [16]byte([]byte("causal-gen-probe")),
		operation: [16]byte([]byte("causal-op-probe!")), expected: &ref, observed: &Reference{seal(observed)},
		dependencies: []Dependency{dep},
	}
	causalCanaries := append(referenceCanaries,
		diagnosticText("causal kind", causal.kind), diagnosticID("applied generation", causal.generation),
		diagnosticID("applied operation", causal.operation), diagnosticText("observed tag", observed.kind),
		diagnosticID("observed generation", observed.generation), diagnosticID("observed revision", observed.revision),
		diagnosticID("observed operation", observed.operation), diagnosticText("dependency kind", string(dep.Kind)),
		diagnosticID("dependency ID", dep.ID))
	result := CausalResult{seal(causal)}
	t.Run("CausalResult", func(t *testing.T) { assertSealedDiagnostics(t, result, causalCanaries...) })
	t.Run("ReuseCausalResult", func(t *testing.T) { assertSealedDiagnostics(t, ReuseResult()) })

	// Exercise both halves of the fixed-size signature's retained data.
	first := [32]byte([]byte("receipt-signature-leading-canary"))
	last := [32]byte([]byte("receipt-signature-trailing-probe"))
	var rawSignature [64]byte
	copy(rawSignature[:32], first[:])
	copy(rawSignature[32:], last[:])
	sig := Signature{seal(rawSignature)}
	sigCanaries := []diagnosticCanary{
		diagnosticBlob("signature leading bytes", first), diagnosticBlob("signature trailing bytes", last),
	}
	t.Run("Signature", func(t *testing.T) { assertSealedDiagnostics(t, sig, sigCanaries...) })
	testReceiptAggregateSeals(t, context, result, causalCanaries, sig, sigCanaries)
}

func testReceiptAggregateSeals(t *testing.T, context Context, causal CausalResult, causalCanaries []diagnosticCanary, sig Signature, sigCanaries []diagnosticCanary) {
	t.Helper()
	subject := Subject{
		EnvelopeVersion: 186178941, SchemaVersion: 186178942, ProtocolVersion: 186178943,
		Family: "subject-family-canary", Kind: "subject-kind-canary", Context: context,
	}
	issuer := Issuer{
		IssuerID: "issuer-id-canary", SigningKeyID: "issuer-signing-id-probe", AuthorityStream: "issuer-stream-canary",
		Incarnation:    Incarnation{LifecycleEpoch: 861832709, RestoreMarker: [16]byte([]byte("issuer-restore!!"))},
		AuthorityEpoch: AuthorityEpoch{Scope: "authority-scope-canary", Epoch: 861832710},
	}
	rawInput := [32]byte([]byte("receipt-input-commitment-canary!"))
	rawResult := [32]byte([]byte("receipt-result-commitment-probe!"))
	in := receiptAssertion(t, rawInput)
	out := receiptAssertion(t, rawResult)
	body := [32]byte([]byte("receipt-canonical-body-canary!!!"))
	wire := [32]byte([]byte("receipt-transport-bytes-canary!!"))
	fields := ReceiptFields{
		ReceiptVersion: 186178944, RecordKind: "ordinary-record-kind-canary", Subject: subject,
		ComparisonKeyID: "record-comparison-key-canary", InputCommitment: in, Issuer: issuer,
		AcceptanceOrdinal: 716182341, Status: "ordinary-status-canary", Reason: "ordinary-reason-canary",
		CausalResult: causal, ResultCommitment: &out,
	}
	common := []diagnosticCanary{
		diagnosticText("subject envelope version", "186178941"), diagnosticText("subject schema version", "186178942"),
		diagnosticText("subject protocol version", "186178943"), diagnosticText("subject family", subject.Family),
		diagnosticText("subject kind", subject.Kind), diagnosticText("subject account", string(context.AccountID)),
		diagnosticText("subject realm", string(context.RealmID)), diagnosticText("subject agent", string(context.AgentID)),
		diagnosticID("subject operation", context.OperationID), diagnosticText("source capture epoch", "682349175"),
		diagnosticText("source lifecycle epoch", "718934562"), diagnosticID("source restore marker", context.Incarnation.RestoreMarker),
		diagnosticText("source installation", string(context.Origin.InstallationID)),
		diagnosticText("source replica", string(context.Origin.ReplicaID)),
		diagnosticText("source lineage", string(context.Origin.WriteLineageID)), diagnosticText("source sequence", "891624730"),
		diagnosticText("actor kind", string(context.Actor.PrincipalKind)), diagnosticText("actor principal", string(context.Actor.PrincipalID)),
		diagnosticText("actor agent", string(*context.Actor.AgentID)), diagnosticText("actor profile", context.Actor.AccessProfile),
		diagnosticText("actor policy", string(context.Actor.PolicyRevisionID)),
		diagnosticText("actor enrollment", string(context.Actor.EnrollmentGenerationID)), diagnosticText("actor grant", string(context.Actor.GrantID)),
		diagnosticID("action ID", context.Actions[0].ActionID), diagnosticText("action kind", context.Actions[0].Kind),
		diagnosticText("source instant", context.Actions[0].OccurredAt.open()),
		diagnosticText("issuer ID", string(issuer.IssuerID)), diagnosticText("signing key label", string(issuer.SigningKeyID)),
		diagnosticText("authority stream", string(issuer.AuthorityStream)), diagnosticText("issuer lifecycle", "861832709"),
		diagnosticID("issuer restore marker", issuer.Incarnation.RestoreMarker), diagnosticText("epoch scope", issuer.AuthorityEpoch.Scope),
		diagnosticText("authority epoch", "861832710"), diagnosticText("comparison key label", string(fields.ComparisonKeyID)),
		diagnosticBlob("canonical record body", body),
	}
	ordinary := append([]diagnosticCanary{}, common...)
	ordinary = append(ordinary, causalCanaries...)
	ordinary = append(ordinary, diagnosticText("receipt version", "186178944"), diagnosticText("record kind", fields.RecordKind),
		diagnosticText("acceptance ordinal", "716182341"), diagnosticText("status", string(fields.Status)),
		diagnosticText("reason", string(fields.Reason)), diagnosticBytes("input commitment", rawInput),
		diagnosticBytes("result commitment", rawResult))
	r := recordData[ReceiptFields]{fields: fields, canonical: body[:]}
	t.Run("Receipt", func(t *testing.T) { assertSealedDiagnostics(t, Receipt{seal(r)}, ordinary...) })
	t.Run("SignedReceipt", func(t *testing.T) {
		signed := signedRecordData[ReceiptFields]{body: r, wire: wire[:], signature: sig}
		canaries := append(ordinary, diagnosticBlob("canonical transport", wire))
		assertSealedDiagnostics(t, SignedReceipt{seal(signed)}, append(canaries, sigCanaries...)...)
		t.Run("HistoricalSignature", func(t *testing.T) {
			testHistoricalSignatureSeal(t, SignedReceipt{seal(signed)}, SignedReuseRefusal{}, append(canaries, sigCanaries...))
		})
	})

	reuseFields := ReuseFields{
		ReceiptVersion: 186178945, RecordKind: "reuse-record-kind-canary", Subject: subject,
		ComparisonKeyID: fields.ComparisonKeyID, OriginalInputCommitment: in, ConflictingCommitment: out, Issuer: issuer,
		AcceptanceOrdinal: 716182342, Status: "reuse-status-canary", Reason: "reuse-reason-canary", CausalResult: ReuseResult(),
	}
	reuseCanaries := append(common, diagnosticText("reuse version", "186178945"), diagnosticText("reuse kind", reuseFields.RecordKind),
		diagnosticText("refusal ordinal", "716182342"), diagnosticText("reuse status", string(reuseFields.Status)),
		diagnosticText("reuse reason", string(reuseFields.Reason)), diagnosticBytes("original commitment", rawInput),
		diagnosticBytes("conflicting commitment", rawResult))
	u := recordData[ReuseFields]{fields: reuseFields, canonical: body[:]}
	t.Run("ReuseRefusal", func(t *testing.T) { assertSealedDiagnostics(t, ReuseRefusal{seal(u)}, reuseCanaries...) })
	t.Run("SignedReuseRefusal", func(t *testing.T) {
		signed := signedRecordData[ReuseFields]{body: u, wire: wire[:], signature: sig}
		canaries := append(reuseCanaries, diagnosticBlob("canonical transport", wire))
		assertSealedDiagnostics(t, SignedReuseRefusal{seal(signed)}, append(canaries, sigCanaries...)...)
		t.Run("HistoricalSignature", func(t *testing.T) {
			testHistoricalSignatureSeal(t, SignedReceipt{}, SignedReuseRefusal{seal(signed)}, append(canaries, sigCanaries...))
		})
	})
}

func testHistoricalSignatureSeal(t *testing.T, ordinary SignedReceipt, reuse SignedReuseRefusal, recordCanaries []diagnosticCanary) {
	t.Helper()
	binding := HistoricalKeyBinding{
		AccountID: "historical-account-canary",
		Issuer: Issuer{
			IssuerID: "historical-issuer-canary", SigningKeyID: "historical-signing-key-canary", AuthorityStream: "historical-stream-canary",
			Incarnation:    Incarnation{LifecycleEpoch: 916283741, RestoreMarker: [16]byte([]byte("history-marker!!"))},
			AuthorityEpoch: AuthorityEpoch{Scope: "historical-epoch-scope-canary", Epoch: 916283742},
		},
		PublicKey: [32]byte([]byte("historical-pubkey-canary!!!!!!!!")),
	}
	canaries := append([]diagnosticCanary{}, recordCanaries...)
	canaries = append(canaries,
		diagnosticText("historical account", string(binding.AccountID)), diagnosticText("historical issuer", string(binding.Issuer.IssuerID)),
		diagnosticText("historical signing key ID", string(binding.Issuer.SigningKeyID)), diagnosticText("historical stream", string(binding.Issuer.AuthorityStream)),
		diagnosticText("historical lifecycle", "916283741"), diagnosticID("historical restore marker", binding.Issuer.Incarnation.RestoreMarker),
		diagnosticText("historical epoch scope", binding.Issuer.AuthorityEpoch.Scope), diagnosticText("historical epoch", "916283742"),
		diagnosticBytes("historical public key", binding.PublicKey))
	assertSealedDiagnostics(t, HistoricalSignature{seal(historicalSignatureData{ordinary: ordinary, reuse: reuse, binding: binding})}, canaries...)
}
