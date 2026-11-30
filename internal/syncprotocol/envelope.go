package syncprotocol

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"
)

type (
	// AccountID names the account scope.
	AccountID string
	// RealmID names a realm within the account.
	RealmID string
	// AgentID names an agent within the realm.
	AgentID string
	// PrincipalID names the original actor.
	PrincipalID string
	// InstallationID names the original installation.
	InstallationID string
	// ReplicaID names the original replica.
	ReplicaID string
	// LineageID names the original write lineage.
	LineageID string
	// PolicyRevisionID names the recorded policy revision.
	PolicyRevisionID string
	// EnrollmentID names the recorded enrollment generation.
	EnrollmentID string
	// GrantID names the recorded grant.
	GrantID string
	// ComparisonKeyID names the original comparison key.
	ComparisonKeyID string
	// OperationID names an original operation.
	OperationID [16]byte
	// RestoreMarker names the restore marker within an incarnation.
	RestoreMarker [16]byte
	// GenerationID names an object generation.
	GenerationID [16]byte
	// SnapshotID names a pinned baseline snapshot.
	SnapshotID [16]byte
	// RevisionID names a pinned baseline revision.
	RevisionID [16]byte
	// Counter represents an exact nonnegative wire counter.
	Counter uint64
	// PrincipalKind identifies a closed original actor kind.
	PrincipalKind string
	// DependencyKind identifies a closed dependency kind.
	DependencyKind string
)

// Envelope holds immutable validated operation claims.
type Envelope struct{ sealed[envelopeData] }
type envelopeData struct {
	fields    EnvelopeFields
	canonical []byte
}

// Prior holds one original causal predecessor claim.
type Prior struct{ sealed[priorData] }
type priorData struct {
	kind       string
	baseline   BaselineEvidence
	operation  OperationID
	generation GenerationID
}

type (
	// EnvelopeFields supplies the preference envelope's fields.
	EnvelopeFields struct {
		EnvelopeVersion, SchemaVersion, ProtocolVersion uint32            // identify the envelope, schema and protocol profiles respectively.
		Family                                          string            // identifies the preference family.
		Kind                                            string            // identifies the preference put.
		Context                                         Context           // records the original operation.
		Basis                                           PreferenceBasis   // records causal input.
		Payload                                         PreferencePayload // records the semantic preference document.
	}
	// Context records the immutable original operation context.
	Context struct {
		AccountID    AccountID   // identifies the original account scope.
		RealmID      RealmID     // identifies the original realm scope.
		AgentID      AgentID     // identifies the original agent scope.
		OperationID  OperationID // identifies the original operation.
		Incarnation  Incarnation // records the original account incarnation.
		CaptureEpoch Counter     // records the original capture fence.
		Origin       Origin      // records the original writer.
		Actor        Actor       // records the original actor.
		Actions      []Action    // records the original actions in order.
	}
	// Incarnation identifies a lifecycle and its explicit restore marker.
	Incarnation struct {
		LifecycleEpoch Counter       // records the account lifecycle epoch.
		RestoreMarker  RestoreMarker // records the explicit marker in that epoch.
	}
	// Origin identifies an original write and its position in the write lineage.
	Origin struct {
		InstallationID InstallationID // identifies the installation.
		ReplicaID      ReplicaID      // identifies the replica.
		WriteLineageID LineageID      // identifies the write lineage.
		OriginSequence Counter        // records the original sequence.
	}
	// Actor records the original actor and its recorded access evidence.
	Actor struct {
		PrincipalKind          PrincipalKind    // identifies the kind of the original principal.
		PrincipalID            PrincipalID      // identifies the ID of the original principal.
		AgentID                *AgentID         // supplies the agent identity for an agent principal.
		AccessProfile          string           // records the original access profile.
		PolicyRevisionID       PolicyRevisionID // records the original policy revision.
		EnrollmentGenerationID EnrollmentID     // records the original enrollment generation.
		GrantID                GrantID          // records the original grant.
	}
	// Action records the original semantic action.
	Action struct {
		ActionID   OperationID // identifies the action.
		Kind       string      // identifies the action kind.
		OccurredAt Timestamp   // records the original SQL-returned source instant.
	}
	// PreferencePayload holds the versioned preference document.
	PreferencePayload struct {
		AdapterVersion uint32             // identifies the preference document adapter.
		Document       PreferenceDocument // carries the normalized preferences.
	}
	// PreferenceDocument holds the closed preference schema and theme.
	PreferenceDocument struct {
		Schema string // identifies the preference schema.
		Theme  string // records the case-preserved theme.
	}
	// PreferenceBasis records the target generation, prior and dependencies.
	PreferenceBasis struct {
		ObjectGeneration GenerationID // identifies the target generation.
		Prior            Prior        // records the original predecessor.
		Dependencies     []Dependency // records the declared dependency set.
	}
	// Dependency names one typed causal prerequisite.
	Dependency struct {
		Kind DependencyKind // identifies the member's ID type.
		ID   [16]byte       // carries that typed ID's bytes.
	}
	// BaselineEvidence records the pinned snapshot and revision evidence.
	BaselineEvidence struct {
		SnapshotID   SnapshotID           // identifies the pinned snapshot.
		RevisionID   RevisionID           // identifies the pinned revision evidence.
		CaptureEpoch Counter              // identifies the matching boundary.
		LegacyAlias  *LegacyBaselineAlias // optionally carries the local alias.
	}
	// ComparisonBinding fixes the account, operation and original comparison key ID.
	ComparisonBinding struct {
		AccountID   AccountID       // identifies the bound account.
		OperationID OperationID     // identifies the bound operation.
		KeyID       ComparisonKeyID // identifies the original comparison key.
	}
	// PreferenceResult supplies the actual preference result preimage.
	PreferenceResult struct {
		Context          Context           // records the original operation.
		ObjectGeneration GenerationID      // identifies the applied object generation.
		Payload          PreferencePayload // records the actual applied document.
	}
)

// ComparisonMAC computes a commitment under an already selected comparison key.
// A panic from the provider propagates to the caller.
type ComparisonMAC interface {
	// Sum computes the comparison MAC over the supplied message.
	Sum(message []byte) ([32]byte, error)
}

// ComputedInput records the commitment computed for one bound envelope.
type ComputedInput struct{ sealed[computedInputData] }
type computedInputData struct {
	binding    ComparisonBinding
	commitment Commitment
	canonical  []byte
}

const (
	preferenceFamily  = "preferences"
	preferencePut     = "preferences.put"
	preferenceSchema  = "witself.dashboard-prefs.v1"
	maxLifecycleEpoch = 9007199254740991
)

func decodeFixedID(dst []byte, s string) (int, error) { return hex.Decode(dst, []byte(s)) }

func readFamily(v Value) (string, error) { return literal(v, preferenceFamily, unsupportedCapability) }
func readPut(v Value) (string, error)    { return literal(v, preferencePut, unsupportedCapability) }
func readFull(v Value) (string, error)   { return literal(v, "full", unsupportedCapability) }
func readSchema(v Value) (string, error) { return literal(v, preferenceSchema, invalidValue) }

func readTheme(v Value) (string, error) {
	s, err := wireString(v)
	if err == nil && !validLabel(s, 64, "_.-") {
		err = CodecError{invalidValue}
	}
	return s, err
}

func readActor(v Value) (Actor, error) {
	a, err := actorFromWire(v)
	if err != nil {
		return Actor{}, err
	}
	switch a.PrincipalKind {
	case "agent":
		if a.AgentID != nil && PrincipalID(*a.AgentID) == a.PrincipalID {
			return a, nil
		}
	case "operator", "service":
		if a.AgentID == nil {
			return Actor{}, CodecError{unsupportedCapability}
		}
	default:
		return Actor{}, CodecError{invalidValue}
	}
	return Actor{}, CodecError{invalidScope}
}

func readContext(v Value) (Context, error) {
	c, err := contextFromWire(v)
	if err == nil && (*c.Actor.AgentID != c.AgentID || c.Actions[0].ActionID != c.OperationID) {
		err = CodecError{invalidScope}
	}
	return c, err
}

// AbsentPrior records explicit absence.
func AbsentPrior() Prior { return Prior{seal(priorData{kind: "absent"})} }

// BaselinePrior records a pinned baseline assertion.
func BaselinePrior(e BaselineEvidence) Prior {
	if e.LegacyAlias != nil {
		alias := *e.LegacyAlias
		e.LegacyAlias = &alias
	}
	return Prior{seal(priorData{kind: "baseline", baseline: e})}
}

// OperationPrior records a previous operation assertion.
func OperationPrior(id OperationID) Prior {
	return Prior{seal(priorData{kind: "operation", operation: id})}
}

// DeletedPrior records explicit deletion.
func DeletedPrior(g GenerationID, id OperationID) Prior {
	return Prior{seal(priorData{kind: "deleted", generation: g, operation: id})}
}

// Operation returns the predecessor ID and true only for an operation prior.
func (p Prior) Operation() (OperationID, bool) {
	if p.open != nil {
		data := p.open()
		if data.kind == "operation" {
			return data.operation, true
		}
	}
	return OperationID{}, false
}

// IsAbsent reports whether the prior explicitly denotes absence.
func (p Prior) IsAbsent() bool { return p.open != nil && p.open().kind == "absent" }

func readAlias(v Value) (LegacyBaselineAlias, error) {
	s, err := wireString(v)
	if err != nil {
		return LegacyBaselineAlias{}, err
	}
	if len(s) == 43 {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
		if err == nil && base64.RawURLEncoding.EncodeToString(raw) == s {
			return LegacyBaselineAliasFromBytes(raw)
		}
	}
	return LegacyBaselineAlias{}, CodecError{invalidValue}
}

func checkBasisScope(b PreferenceBasis, c Context) error {
	p := b.Prior.open()
	if p.kind == "deleted" {
		return CodecError{unsupportedCapability}
	}
	matched := p.kind == "absent"
	for _, d := range b.Dependencies {
		if d.Kind == "baseline_revision" {
			if p.kind != "baseline" || d.ID != p.baseline.RevisionID {
				return CodecError{invalidScope}
			}
			matched = true
		} else {
			if d.ID == c.OperationID {
				return CodecError{invalidScope}
			}
			matched = matched || p.kind == "operation" && d.ID == p.operation
		}
	}
	if !matched || p.kind == "baseline" && p.baseline.CaptureEpoch != c.CaptureEpoch {
		return CodecError{invalidScope}
	}
	return nil
}

func fixedIDText(id [16]byte) string { return hex.EncodeToString(id[:]) }

func aliasValue(alias LegacyBaselineAlias) Value {
	if alias.open == nil {
		return stringValue("")
	}
	raw := alias.open()
	return stringValue(base64.RawURLEncoding.EncodeToString(raw[:]))
}

func isLegacyEnvelope(v Value) bool {
	d := v.open()
	o := d.object
	return d.kind == '{' && len(o) == 3 && o["operation"].hasKind('"') && o["effect"].hasKind('{') && o["dependencies"].hasKind('{')
}

// ParseEnvelope parses and canonicalizes the closed preference envelope.
func ParseEnvelope(raw []byte, limits Limits) (Envelope, error) {
	v, err := ParseTypedJSON(raw, limits)
	if err != nil {
		return Envelope{}, err
	}
	if isLegacyEnvelope(v) {
		return Envelope{}, CodecError{legacyUnsupported}
	}
	return checkedEnvelope(v, limits)
}

// NewEnvelope validates and copies typed preference claims.
func NewEnvelope(fields EnvelopeFields, limits Limits) (Envelope, error) {
	if err := limits.validate(); err != nil {
		return Envelope{}, err
	}
	if len(fields.Context.Actions) > limits.MaxContainerMembers || len(fields.Basis.Dependencies) > limits.MaxContainerMembers {
		return Envelope{}, CodecError{memberLimit}
	}
	return checkedEnvelope(envelopeValue(fields), limits)
}

func checkedEnvelope(v Value, limits Limits) (Envelope, error) {
	fields, err := envelopeFromWire(v)
	if err != nil {
		return Envelope{}, err
	}
	if err := checkBasisScope(fields.Basis, fields.Context); err != nil {
		return Envelope{}, err
	}
	canonical, err := CanonicalTypedJSON(envelopeValue(fields), limits)
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{seal(envelopeData{fields: fields, canonical: canonical})}, nil
}

// Fields returns a deep copy of the envelope claims.
func (e Envelope) Fields() EnvelopeFields {
	if e.open == nil {
		return EnvelopeFields{}
	}
	f := e.open().fields
	f.Context.Actions = slices.Clone(f.Context.Actions)
	agent := *f.Context.Actor.AgentID
	f.Context.Actor.AgentID = &agent
	f.Basis.Dependencies = slices.Clone(f.Basis.Dependencies)
	return f
}

// CanonicalBytes returns an owned copy of the canonical envelope.
func (e Envelope) CanonicalBytes() []byte {
	if e.open == nil {
		return nil
	}
	return bytes.Clone(e.open().canonical)
}

// CheckEnvelopeBasis compares the complete bounded canonical preference basis with an independently supplied basis.
func CheckEnvelopeBasis(e Envelope, expected PreferenceBasis, limits Limits) error {
	if err := limits.validate(); err != nil {
		return err
	}
	if e.open == nil {
		return CodecError{invalidValue}
	}
	project := func(b PreferenceBasis) ([]byte, error) {
		if len(b.Dependencies) > limits.MaxContainerMembers {
			return nil, CodecError{memberLimit}
		}
		dependencies := dependenciesValue(b.Dependencies)
		fields := map[string]Value{
			"dependencies": dependencies, "object_generation": idValue(b.ObjectGeneration), "prior": priorValue(b.Prior),
		}
		checked, err := readBasis(objectValue(fields))
		if err != nil {
			return nil, err
		}
		if _, err := CanonicalDeclaredSet(dependencies.open().array, limits); err != nil {
			return nil, err
		}
		fields["dependencies"] = dependenciesValue(checked.Dependencies)
		fields["prior"] = priorValue(checked.Prior)
		return CanonicalTypedJSON(objectValue(fields), limits)
	}
	want, err := project(expected)
	if err != nil {
		return err
	}
	actual, err := project(e.open().fields.Basis)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, want) {
		return CodecError{expectationMismatch}
	}
	return nil
}

// PreferenceFromValidated binds a strictly shaped accepted document to the supplied source instant.
func PreferenceFromValidated(document []byte, updatedAt time.Time, limits Limits) (PreferencePayload, Timestamp, error) {
	d, err := decodePreferenceDocument(document, limits)
	if err != nil {
		return PreferencePayload{}, Timestamp{}, err
	}
	stamp, err := NewTimestamp(updatedAt)
	if err != nil {
		return PreferencePayload{}, Timestamp{}, err
	}
	return PreferencePayload{AdapterVersion: 1, Document: d}, stamp, nil
}

type hmacSHA256 func([]byte) ([32]byte, error)

// NewHMACSHA256 copies one exactly 32-byte HMAC-SHA-256 key into a provider.
func NewHMACSHA256(key []byte) (ComparisonMAC, error) {
	if len(key) != 32 {
		return nil, CodecError{invalidValue}
	}
	owned := [32]byte(key)
	return hmacSHA256(func(message []byte) ([32]byte, error) {
		mac := hmac.New(sha256.New, owned[:])
		_, _ = mac.Write(message)
		return [32]byte(mac.Sum(nil)), nil
	}), nil
}

// Sum computes the comparison MAC over the supplied message.
func (h hmacSHA256) Sum(message []byte) ([32]byte, error) { return h(message) }

func nilProvider(p any) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

const inputDomain = "witself.sync.input.v1"
const resultDomain = "witself.sync.preference-result.v1"

func appendLP(dst, src []byte) []byte {
	return append(binary.BigEndian.AppendUint64(dst, uint64(len(src))), src...)
}

func compareMAC(domain string, data []byte, c Context, b ComparisonBinding, p ComparisonMAC) (Commitment, error) {
	if !validLabel(string(b.AccountID), 128, "_.:-") {
		return Commitment{}, CodecError{invalidIdentifier}
	}
	if err := checkComparisonKey(b.KeyID); err != nil {
		return Commitment{}, err
	}
	if b.AccountID != c.AccountID || b.OperationID != c.OperationID {
		return Commitment{}, CodecError{invalidScope}
	}
	if nilProvider(p) {
		return Commitment{}, CodecError{comparisonUnavailable}
	}
	frame := make([]byte, 0, len(domain)+1+32+len(b.AccountID)+len(b.OperationID)+len(b.KeyID)+len(data))
	frame = append(frame, domain...)
	frame = append(frame, 0)
	frame = appendLP(frame, []byte(b.AccountID))
	frame = appendLP(frame, b.OperationID[:])
	frame = appendLP(frame, []byte(b.KeyID))
	frame = appendLP(frame, data)
	sum, err := p.Sum(frame)
	if err != nil {
		return Commitment{}, CodecError{comparisonUnavailable}
	}
	return Commitment{seal(sum)}, nil
}

// ComputeInput computes a commitment for the exact bound envelope.
func ComputeInput(e Envelope, b ComparisonBinding, p ComparisonMAC, limits Limits) (ComputedInput, error) {
	if err := limits.validate(); err != nil {
		return ComputedInput{}, err
	}
	if e.open == nil {
		return ComputedInput{}, CodecError{invalidValue}
	}
	d := e.open()
	if len(d.fields.Basis.Dependencies) > limits.MaxContainerMembers {
		return ComputedInput{}, CodecError{memberLimit}
	}
	if _, err := CanonicalTypedJSON(envelopeValue(d.fields), limits); err != nil {
		return ComputedInput{}, err
	}
	c, err := compareMAC(inputDomain, d.canonical, d.fields.Context, b, p)
	if err != nil {
		return ComputedInput{}, err
	}
	return ComputedInput{seal(computedInputData{binding: b, commitment: c, canonical: d.canonical})}, nil
}

// ComputeInvalidInput binds identifiable malformed bytes to an independently validated subject and comparison key.
func ComputeInvalidInput(subject Subject, raw []byte, b ComparisonBinding, p ComparisonMAC, limits Limits) (Commitment, error) {
	if err := limits.validate(); err != nil {
		return Commitment{}, err
	}
	if len(raw) == 0 {
		return Commitment{}, CodecError{invalidValue}
	}
	if len(raw) > limits.MaxInputBytes {
		return Commitment{}, CodecError{inputLimit}
	}
	if len(subject.Context.Actions) > limits.MaxContainerMembers {
		return Commitment{}, CodecError{memberLimit}
	}
	value := subjectValue(subject)
	checked, err := subjectFromWire(value)
	if err != nil {
		return Commitment{}, err
	}
	canonical, err := CanonicalTypedJSON(value, limits)
	if err != nil {
		return Commitment{}, err
	}
	if !validLabel(string(b.AccountID), 128, "_.:-") {
		return Commitment{}, CodecError{invalidIdentifier}
	}
	if b.AccountID != checked.Context.AccountID || b.OperationID != checked.Context.OperationID {
		return Commitment{}, CodecError{expectationMismatch}
	}
	if err := checkComparisonKey(b.KeyID); err != nil {
		return Commitment{}, err
	}
	_, err = ParseEnvelope(raw, limits)
	if err == nil {
		return Commitment{}, CodecError{invalidValue}
	}
	var codec CodecError
	if !errors.As(err, &codec) {
		return Commitment{}, err
	}
	switch codec.code {
	case inputLimit, canonicalLimit, depthLimit, nodeLimit, memberLimit, stringLimit, numberLimit, exponentLimit:
		return Commitment{}, err
	}
	data := make([]byte, 0, 16+len(canonical)+len(raw))
	data = appendLP(data, canonical)
	data = appendLP(data, raw)
	// Construct the MAC scope from the checked independent subject.
	binding := ComparisonBinding{AccountID: checked.Context.AccountID, OperationID: checked.Context.OperationID, KeyID: b.KeyID}
	return compareMAC("witself.sync.invalid-input.v1", data, checked.Context, binding, p)
}

// Commitment returns the computed commitment assertion.
func (c ComputedInput) Commitment() Commitment {
	if c.open == nil {
		return Commitment{}
	}
	return c.open().commitment
}

// EqualInput compares commitments in one identical comparison binding.
func EqualInput(a, b ComputedInput) (bool, error) {
	if a.open == nil || b.open == nil {
		return false, CodecError{invalidValue}
	}
	first, second := a.open(), b.open()
	if first.binding != second.binding {
		return false, CodecError{invalidScope}
	}
	left, right := first.commitment.open(), second.commitment.open()
	return subtle.ConstantTimeCompare(left[:], right[:]) == 1, nil
}

// ComputePreferenceResult binds the actual applied preference result.
func ComputePreferenceResult(r PreferenceResult, b ComparisonBinding, p ComparisonMAC, limits Limits) (Commitment, error) {
	if err := limits.validate(); err != nil {
		return Commitment{}, err
	}
	if len(r.Context.Actions) > limits.MaxContainerMembers {
		return Commitment{}, CodecError{memberLimit}
	}
	v := preferenceResultValue(r)
	obj := v.open().object
	if _, err := readContext(obj["context"]); err != nil {
		return Commitment{}, err
	}
	if _, err := readPayload(obj["payload"]); err != nil {
		return Commitment{}, err
	}
	canonical, err := CanonicalTypedJSON(v, limits)
	if err != nil {
		return Commitment{}, err
	}
	return compareMAC(resultDomain, canonical, r.Context, b, p)
}

// String returns the fixed diagnostic text.
func (Envelope) String() string { return "Envelope" }

// GoString returns the fixed diagnostic text.
func (Envelope) GoString() string { return "Envelope" }

// Format writes only the fixed diagnostic text.
func (Envelope) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Envelope") }

// String returns the fixed diagnostic text.
func (EnvelopeFields) String() string { return "EnvelopeFields" }

// GoString returns the fixed diagnostic text.
func (EnvelopeFields) GoString() string { return "EnvelopeFields" }

// Format writes only the fixed diagnostic text.
func (EnvelopeFields) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "EnvelopeFields") }

// String returns the fixed diagnostic text.
func (Context) String() string { return "Context" }

// GoString returns the fixed diagnostic text.
func (Context) GoString() string { return "Context" }

// Format writes only the fixed diagnostic text.
func (Context) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Context") }

// String returns the fixed diagnostic text.
func (Incarnation) String() string { return "Incarnation" }

// GoString returns the fixed diagnostic text.
func (Incarnation) GoString() string { return "Incarnation" }

// Format writes only the fixed diagnostic text.
func (Incarnation) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Incarnation") }

// String returns the fixed diagnostic text.
func (Origin) String() string { return "Origin" }

// GoString returns the fixed diagnostic text.
func (Origin) GoString() string { return "Origin" }

// Format writes only the fixed diagnostic text.
func (Origin) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Origin") }

// String returns the fixed diagnostic text.
func (Actor) String() string { return "Actor" }

// GoString returns the fixed diagnostic text.
func (Actor) GoString() string { return "Actor" }

// Format writes only the fixed diagnostic text.
func (Actor) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Actor") }

// String returns the fixed diagnostic text.
func (Action) String() string { return "Action" }

// GoString returns the fixed diagnostic text.
func (Action) GoString() string { return "Action" }

// Format writes only the fixed diagnostic text.
func (Action) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Action") }

// String returns the fixed diagnostic text.
func (PreferencePayload) String() string { return "PreferencePayload" }

// GoString returns the fixed diagnostic text.
func (PreferencePayload) GoString() string { return "PreferencePayload" }

// Format writes only the fixed diagnostic text.
func (PreferencePayload) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "PreferencePayload") }

// String returns the fixed diagnostic text.
func (PreferenceDocument) String() string { return "PreferenceDocument" }

// GoString returns the fixed diagnostic text.
func (PreferenceDocument) GoString() string { return "PreferenceDocument" }

// Format writes only the fixed diagnostic text.
func (PreferenceDocument) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "PreferenceDocument") }

// String returns the fixed diagnostic text.
func (PreferenceBasis) String() string { return "PreferenceBasis" }

// GoString returns the fixed diagnostic text.
func (PreferenceBasis) GoString() string { return "PreferenceBasis" }

// Format writes only the fixed diagnostic text.
func (PreferenceBasis) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "PreferenceBasis") }

// String returns the fixed diagnostic text.
func (Dependency) String() string { return "Dependency" }

// GoString returns the fixed diagnostic text.
func (Dependency) GoString() string { return "Dependency" }

// Format writes only the fixed diagnostic text.
func (Dependency) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Dependency") }

// String returns the fixed diagnostic text.
func (Prior) String() string { return "Prior" }

// GoString returns the fixed diagnostic text.
func (Prior) GoString() string { return "Prior" }

// Format writes only the fixed diagnostic text.
func (Prior) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Prior") }

// String returns the fixed diagnostic text.
func (BaselineEvidence) String() string { return "BaselineEvidence" }

// GoString returns the fixed diagnostic text.
func (BaselineEvidence) GoString() string { return "BaselineEvidence" }

// Format writes only the fixed diagnostic text.
func (BaselineEvidence) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "BaselineEvidence") }

// String returns the fixed diagnostic text.
func (ComparisonBinding) String() string { return "ComparisonBinding" }

// GoString returns the fixed diagnostic text.
func (ComparisonBinding) GoString() string { return "ComparisonBinding" }

// Format writes only the fixed diagnostic text.
func (ComparisonBinding) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ComparisonBinding") }

// String returns the fixed diagnostic text.
func (ComputedInput) String() string { return "ComputedInput" }

// GoString returns the fixed diagnostic text.
func (ComputedInput) GoString() string { return "ComputedInput" }

// Format writes only the fixed diagnostic text.
func (ComputedInput) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ComputedInput") }

// String returns the fixed diagnostic text.
func (PreferenceResult) String() string { return "PreferenceResult" }

// GoString returns the fixed diagnostic text.
func (PreferenceResult) GoString() string { return "PreferenceResult" }

// Format writes only the fixed diagnostic text.
func (PreferenceResult) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "PreferenceResult") }
