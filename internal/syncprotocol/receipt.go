package syncprotocol

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"
)

type (
	// IssuerID names a receipt issuer.
	IssuerID string
	// StreamID names an issuer's authority stream.
	StreamID string
	// SigningKeyID names a key in issuer history.
	SigningKeyID string
	// ReceiptStatus identifies a closed receipt status.
	ReceiptStatus string
	// ReceiptReason identifies a closed receipt reason.
	ReceiptReason string
	// Subject records an envelope's original identity and context.
	Subject struct {
		EnvelopeVersion, SchemaVersion, ProtocolVersion uint32  // identify the original profiles respectively.
		Family                                          string  // identifies the original family.
		Kind                                            string  // identifies the original operation kind.
		Context                                         Context // records the complete original context.
	}
	// Issuer identifies the destination authority that signed a record.
	Issuer struct {
		IssuerID        IssuerID       // identifies the issuer.
		SigningKeyID    SigningKeyID   // identifies the signing key.
		AuthorityStream StreamID       // identifies the authority stream.
		Incarnation     Incarnation    // records the issuer's own incarnation.
		AuthorityEpoch  AuthorityEpoch // records the issuer's own epoch.
	}
	// AuthorityEpoch records the account authority epoch.
	AuthorityEpoch struct {
		Scope string  // identifies the epoch domain.
		Epoch Counter // records the exact epoch.
	}
	// ReceiptFields supplies an ordinary terminal receipt body.
	ReceiptFields struct {
		ReceiptVersion    uint32          // identifies the receipt format.
		RecordKind        string          // identifies the ordinary record.
		Subject           Subject         // records the original operation.
		ComparisonKeyID   ComparisonKeyID // records the first-admission key.
		InputCommitment   Commitment      // binds its input.
		Issuer            Issuer          // records the destination signer.
		AcceptanceOrdinal Counter         // identifies the acceptance coordinate.
		Status            ReceiptStatus   // records the outcome status.
		Reason            ReceiptReason   // records the outcome reason.
		CausalResult      CausalResult    // records the value-free result.
		ResultCommitment  *Commitment     // optionally binds the accepted result.
	}
	// ReuseFields supplies a separately keyed reuse refusal body.
	ReuseFields struct {
		ReceiptVersion          uint32            // identifies the refusal format.
		RecordKind              string            // identifies the reuse record.
		Subject                 Subject           // records the conflicting submission.
		ComparisonKeyID         ComparisonKeyID   // records the original key.
		OriginalInputCommitment Commitment        // binds the original input.
		ConflictingCommitment   Commitment        // binds the conflicting input.
		Issuer                  Issuer            // records the refusal signer.
		AcceptanceOrdinal       Counter           // identifies the refusal coordinate.
		Status                  ReceiptStatus     // records the closed reuse status.
		Reason                  ReceiptReason     // records the closed reuse reason.
		CausalResult            ReuseCausalResult // records the singleton reuse result.
	}
)

// CausalResult holds applied-revision or ordinary refusal evidence.
type CausalResult struct{ sealed[causalResultData] }

type causalResultData struct {
	kind       string
	generation GenerationID
	operation  OperationID

	expected, observed *Reference
	dependencies       []Dependency
}

// Reference holds the value-free projection of a causal state.
type Reference struct{ sealed[referenceData] }

type referenceData struct {
	kind       string
	generation GenerationID
	revision   RevisionID
	operation  OperationID
}

// ReuseCausalResult holds the closed reuse refusal result.
type ReuseCausalResult struct{ sealed[struct{}] }

// Signature holds an opaque Ed25519 signature.
type Signature struct{ sealed[[64]byte] }

// Receipt holds an immutable unsigned ordinary receipt.
type Receipt struct {
	sealed[recordData[ReceiptFields]]
}

// ReuseRefusal holds an immutable unsigned reuse refusal.
type ReuseRefusal struct {
	sealed[recordData[ReuseFields]]
}

type recordData[T any] struct {
	fields    T
	canonical []byte
}

// SignedReceipt holds an ordinary receipt and its original signature.
type SignedReceipt struct {
	sealed[signedRecordData[ReceiptFields]]
}

// SignedReuseRefusal holds a reuse refusal and its original signature.
type SignedReuseRefusal struct {
	sealed[signedRecordData[ReuseFields]]
}

type signedRecordData[T any] struct {
	body      recordData[T]
	signature Signature
	wire      []byte
}

const (
	ordinaryRecordKind = "operation_receipt"
	reuseRecordKind    = "operation_reuse_refusal"
	reuseReason        = "operation_id_reuse"
	appliedResultKind  = "preference_revision"
	refusalResultKind  = "refusal"
	rawSignatureSize   = 64
	signedWrapperNodes = 4
	signedBodyDepth    = 2
)

var rawURL = base64.RawURLEncoding

// AppliedResult records an applied revision assertion.
func AppliedResult(g GenerationID, id OperationID) CausalResult {
	return CausalResult{seal(causalResultData{kind: appliedResultKind, generation: g, operation: id})}
}

// RefusalResult validates and copies value-free refusal evidence within the supplied limits.
func RefusalResult(expected, observed *Reference, unavailable []Dependency, limits Limits) (CausalResult, error) {
	if err := limits.validate(); err != nil {
		return CausalResult{}, err
	}
	if len(unavailable) > limits.MaxContainerMembers {
		return CausalResult{}, CodecError{memberLimit}
	}
	if (expected != nil && expected.open == nil) || (observed != nil && observed.open == nil) {
		return CausalResult{}, CodecError{invalidValue}
	}
	dependencies, err := readDependencies(dependenciesValue(unavailable))
	if err != nil {
		return CausalResult{}, err
	}
	result := CausalResult{seal(causalResultData{
		kind: refusalResultKind, expected: copyRecordPointer(expected), observed: copyRecordPointer(observed),
		dependencies: dependencies,
	})}
	if _, err := CanonicalTypedJSON(causalResultValue(result), limits); err != nil {
		return CausalResult{}, err
	}
	return result, nil
}

// CanonicalBytes returns owned canonical bytes of this causal result within limits.
func (r CausalResult) CanonicalBytes(limits Limits) ([]byte, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if r.open == nil {
		return nil, CodecError{invalidValue}
	}
	if len(r.open().dependencies) > limits.MaxContainerMembers {
		return nil, CodecError{memberLimit}
	}
	return CanonicalTypedJSON(causalResultValue(r), limits)
}

// ReferenceFromPrior projects a valid prior into a value-free reference.
func ReferenceFromPrior(g GenerationID, p Prior) (Reference, error) {
	if p.open == nil {
		return Reference{}, CodecError{invalidValue}
	}
	prior := p.open()
	data := referenceData{kind: prior.kind}
	switch prior.kind {
	case "absent":
	case "baseline":
		b := prior.baseline
		if b.CaptureEpoch == 0 || b.CaptureEpoch > 1<<63-1 || b.LegacyAlias != nil && b.LegacyAlias.open == nil {
			return Reference{}, CodecError{invalidValue}
		}
		data.generation, data.revision = g, b.RevisionID
	case "operation":
		data.generation, data.operation = g, prior.operation
	case "deleted":
		data.generation, data.operation = prior.generation, prior.operation
	default:
		return Reference{}, CodecError{invalidValue}
	}
	return Reference{seal(data)}, nil
}

// ReuseResult constructs the sole valid reuse result.
func ReuseResult() ReuseCausalResult { return ReuseCausalResult{seal(struct{}{})} }

// ValidateReceiptPair checks the closed status and reason combinations.
func ValidateReceiptPair(status ReceiptStatus, reason ReceiptReason) error {
	want := statusForReason(reason)
	if want == "" || status != want {
		return CodecError{invalidValue}
	}
	return nil
}

func statusForReason(reason ReceiptReason) ReceiptStatus {
	switch reason {
	case "applied":
		return "accepted"
	case "invalid_envelope", "unauthorized", "authorization_expired", "unsupported_operation",
		"schema_incompatible", "protocol_incompatible", "capacity_refused", "account_closed":
		return "rejected"
	case "expected_version_mismatch", "dependency_unavailable", "identity_collision",
		"deletion_conflict", "authority_epoch_stale", "incarnation_mismatch", reuseReason:
		return "conflict"
	default:
		return ""
	}
}

func checkOrdinaryRecord(f ReceiptFields) error {
	if ValidateReceiptPair(f.Status, f.Reason) != nil || f.Reason == reuseReason {
		return CodecError{invalidValue}
	}
	causal := f.CausalResult.open()
	if f.Status == "accepted" {
		if causal.kind != appliedResultKind || f.ResultCommitment == nil {
			return CodecError{invalidValue}
		}
		if causal.operation != f.Subject.Context.OperationID {
			return CodecError{invalidScope}
		}
		return nil
	}
	if causal.kind != refusalResultKind || f.ResultCommitment != nil {
		return CodecError{invalidValue}
	}
	expected, observed, dependencies := causal.expected, causal.observed, causal.dependencies
	switch f.Reason {
	case "expected_version_mismatch":
		if expected != nil && observed != nil && expected.open() != observed.open() && len(dependencies) == 0 {
			return nil
		}
	case "deletion_conflict":
		if expected != nil && observed != nil && observed.open().kind == "deleted" && len(dependencies) == 0 {
			return nil
		}
	case "dependency_unavailable":
		if expected != nil && observed == nil && len(dependencies) != 0 {
			return nil
		}
	default:
		if expected == nil && observed == nil && len(dependencies) == 0 {
			return nil
		}
	}
	return CodecError{invalidValue}
}

func checkReuseRecord(f ReuseFields) error {
	if f.Status != "conflict" || f.Reason != reuseReason {
		return CodecError{invalidValue}
	}
	original, conflicting := f.OriginalInputCommitment.open(), f.ConflictingCommitment.open()
	if subtle.ConstantTimeCompare(original[:], conflicting[:]) == 1 {
		return CodecError{invalidValue}
	}
	return nil
}

// NewReceipt validates and copies an ordinary unsigned receipt.
func NewReceipt(fields ReceiptFields, limits Limits) (Receipt, error) {
	if err := limits.validate(); err != nil {
		return Receipt{}, err
	}
	if len(fields.Subject.Context.Actions) > limits.MaxContainerMembers ||
		fields.CausalResult.open != nil && len(fields.CausalResult.open().dependencies) > limits.MaxContainerMembers {
		return Receipt{}, CodecError{memberLimit}
	}
	stored, err := newRecord(receiptValue(fields), limits, receiptFromWire, receiptValue)
	return Receipt{stored}, err
}

// NewReuseRefusal validates and copies a separately keyed unsigned refusal.
func NewReuseRefusal(fields ReuseFields, limits Limits) (ReuseRefusal, error) {
	if err := limits.validate(); err != nil {
		return ReuseRefusal{}, err
	}
	if len(fields.Subject.Context.Actions) > limits.MaxContainerMembers {
		return ReuseRefusal{}, CodecError{memberLimit}
	}
	stored, err := newRecord(reuseValue(fields), limits, reuseFromWire, reuseValue)
	return ReuseRefusal{stored}, err
}

func newRecord[T any](v Value, limits Limits, decode func(Value) (T, error), project func(T) Value) (sealed[recordData[T]], error) {
	fields, err := decode(v)
	if err != nil {
		return sealed[recordData[T]]{}, err
	}
	canonical, err := CanonicalTypedJSON(project(fields), limits)
	if err != nil {
		return sealed[recordData[T]]{}, err
	}
	return seal(recordData[T]{fields: fields, canonical: canonical}), nil
}

func copyRecordPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	value := *p
	return &value
}

func copyReceiptSubject(s Subject) Subject {
	s.Context.Actions = slices.Clone(s.Context.Actions)
	s.Context.Actor.AgentID = copyRecordPointer(s.Context.Actor.AgentID)
	return s
}

// ParseSignedReceipt validates and copies separate canonical ordinary body and signature bytes.
// The split and contiguous parsers both reject malformed input at the body boundary.
// Their first error codes may differ when bytes after the split body form a wrapper member or when a truncated body reaches the wrapper's next byte.
func ParseSignedReceipt(body, signature []byte, limits Limits) (SignedReceipt, error) {
	stored, err := parseSplitRecord(body, signature, limits, receiptFromWire, receiptValue)
	return SignedReceipt{stored}, err
}

// ParseSignedReuseRefusal validates and copies separate canonical reuse body and signature bytes.
func ParseSignedReuseRefusal(body, signature []byte, limits Limits) (SignedReuseRefusal, error) {
	stored, err := parseSplitRecord(body, signature, limits, reuseFromWire, reuseValue)
	return SignedReuseRefusal{stored}, err
}

// ParseReceiptWire validates the canonical ordinary transport and preserves its body and signature.
func ParseReceiptWire(raw []byte, limits Limits) (SignedReceipt, error) {
	stored, err := parseWireRecord(raw, limits, receiptFromWire, receiptValue)
	return SignedReceipt{stored}, err
}

// ParseReuseWire validates the canonical reuse transport and preserves its body and signature.
func ParseReuseWire(raw []byte, limits Limits) (SignedReuseRefusal, error) {
	stored, err := parseWireRecord(raw, limits, reuseFromWire, reuseValue)
	return SignedReuseRefusal{stored}, err
}

func parseSplitRecord[T any](body, signature []byte, limits Limits, decode func(Value) (T, error), project func(T) Value) (sealed[signedRecordData[T]], error) {
	if err := limits.validate(); err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if len(body) > limits.MaxInputBytes-rawSignatureSize {
		return sealed[signedRecordData[T]]{}, CodecError{inputLimit}
	}
	if len(signature) != rawSignatureSize {
		return sealed[signedRecordData[T]]{}, CodecError{signatureInvalid}
	}
	v, err := scanSplitBody(body, limits)
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	fields, err := decode(v)
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	sig := Signature{seal([rawSignatureSize]byte(signature))}
	data, err := encodeSignedRecord(fields, project, sig, limits)
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if !bytes.Equal(body, data.body.canonical) {
		return sealed[signedRecordData[T]]{}, CodecError{noncanonicalBody}
	}
	return seal(data), nil
}

func scanSplitBody(body []byte, limits Limits) (Value, error) {
	if !utf8.Valid(body) {
		return Value{}, CodecError{invalidUnicode}
	}
	// Reserve the wrapper object, both keys and the signature value before
	// descent. A split body starts at the same depth as the wrapper's body.
	p := scanState{raw: string(body), limits: limits, nodes: signedWrapperNodes}
	if err := p.chargeValue(signedBodyDepth); err != nil {
		return Value{}, err
	}
	v, err := p.value(signedBodyDepth)
	if err != nil {
		return Value{}, err
	}
	p.space()
	if p.pos != len(p.raw) {
		return Value{}, CodecError{invalidJSON}
	}
	if limits.MaxContainerMembers < 2 {
		return Value{}, CodecError{memberLimit}
	}
	if limits.MaxStringBytes < signatureTextSize {
		return Value{}, CodecError{stringLimit}
	}
	return v, nil
}

func parseWireRecord[T any](raw []byte, limits Limits, decode func(Value) (T, error), project func(T) Value) (sealed[signedRecordData[T]], error) {
	v, err := ParseTypedJSON(raw, limits)
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	var fields T
	sig, err := signedRecordFromWire(v, func(body Value) error {
		var err error
		fields, err = decode(body)
		return err
	})
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	data, err := encodeSignedRecord(fields, project, sig, limits)
	if err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if !bytes.Equal(raw, data.wire) {
		return sealed[signedRecordData[T]]{}, CodecError{noncanonicalBody}
	}
	return seal(data), nil
}

func encodeSignedRecord[T any](fields T, project func(T) Value, signature Signature, limits Limits) (signedRecordData[T], error) {
	const wrapperBytes = len(signedBodyPrefix) + len(signedSignaturePrefix) + signatureTextSize + len(signedRecordSuffix)
	e := encodeState{limits: limits, budget: limits.MaxCanonicalBytes - wrapperBytes, nodes: signedWrapperNodes + 1, excess: canonicalLimit}
	if err := e.value(project(fields), signedBodyDepth); err != nil {
		return signedRecordData[T]{}, err
	}
	wire := make([]byte, 0, len(e.out)+wrapperBytes)
	wire = append(wire, signedBodyPrefix...)
	wire = append(wire, e.out...)
	signatureRaw := signature.open()
	wire = append(wire, signedSignaturePrefix...)
	wire = rawURL.AppendEncode(wire, signatureRaw[:])
	wire = append(wire, signedRecordSuffix...)
	body := wire[len(signedBodyPrefix) : len(signedBodyPrefix)+len(e.out)]
	return signedRecordData[T]{body: recordData[T]{fields: fields, canonical: body}, signature: signature, wire: wire}, nil
}

func signatureBytes(signature Signature) []byte {
	raw := signature.open()
	return raw[:]
}

// BodyBytes returns a copy of the original canonical body bytes.
func (r SignedReceipt) BodyBytes() []byte {
	if r.open == nil {
		return nil
	}
	return bytes.Clone(r.open().body.canonical)
}

// SignatureBytes returns a copy of the original raw signature bytes.
func (r SignedReceipt) SignatureBytes() []byte {
	if r.open == nil {
		return nil
	}
	return signatureBytes(r.open().signature)
}

// WireBytes returns an owned canonical transport record.
func (r SignedReceipt) WireBytes() []byte {
	if r.open == nil {
		return nil
	}
	return bytes.Clone(r.open().wire)
}

// Fields returns a deep copy of the ordinary receipt claims.
func (r SignedReceipt) Fields() ReceiptFields {
	if r.open == nil {
		return ReceiptFields{}
	}
	f := r.open().body.fields
	f.Subject = copyReceiptSubject(f.Subject)
	f.ResultCommitment = copyRecordPointer(f.ResultCommitment)
	return f
}

// BodyBytes returns a copy of the original canonical body bytes.
func (r SignedReuseRefusal) BodyBytes() []byte {
	if r.open == nil {
		return nil
	}
	return bytes.Clone(r.open().body.canonical)
}

// SignatureBytes returns a copy of the original raw signature bytes.
func (r SignedReuseRefusal) SignatureBytes() []byte {
	if r.open == nil {
		return nil
	}
	return signatureBytes(r.open().signature)
}

// WireBytes returns an owned canonical transport record.
func (r SignedReuseRefusal) WireBytes() []byte {
	if r.open == nil {
		return nil
	}
	return bytes.Clone(r.open().wire)
}

// Fields returns a deep copy of the reuse refusal claims.
func (r SignedReuseRefusal) Fields() ReuseFields {
	if r.open == nil {
		return ReuseFields{}
	}
	f := r.open().body.fields
	f.Subject = copyReceiptSubject(f.Subject)
	return f
}

// String returns the fixed diagnostic text.
func (Subject) String() string { return "Subject" }

// GoString returns the fixed diagnostic text.
func (Subject) GoString() string { return "Subject" }

// Format writes only the fixed diagnostic text.
func (Subject) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Subject") }

// String returns the fixed diagnostic text.
func (Issuer) String() string { return "Issuer" }

// GoString returns the fixed diagnostic text.
func (Issuer) GoString() string { return "Issuer" }

// Format writes only the fixed diagnostic text.
func (Issuer) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Issuer") }

// String returns the fixed diagnostic text.
func (AuthorityEpoch) String() string { return "AuthorityEpoch" }

// GoString returns the fixed diagnostic text.
func (AuthorityEpoch) GoString() string { return "AuthorityEpoch" }

// Format writes only the fixed diagnostic text.
func (AuthorityEpoch) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "AuthorityEpoch") }

// String returns the fixed diagnostic text.
func (ReceiptFields) String() string { return "ReceiptFields" }

// GoString returns the fixed diagnostic text.
func (ReceiptFields) GoString() string { return "ReceiptFields" }

// Format writes only the fixed diagnostic text.
func (ReceiptFields) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ReceiptFields") }

// String returns the fixed diagnostic text.
func (ReuseFields) String() string { return "ReuseFields" }

// GoString returns the fixed diagnostic text.
func (ReuseFields) GoString() string { return "ReuseFields" }

// Format writes only the fixed diagnostic text.
func (ReuseFields) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ReuseFields") }

// String returns the fixed diagnostic text.
func (CausalResult) String() string { return "CausalResult" }

// GoString returns the fixed diagnostic text.
func (CausalResult) GoString() string { return "CausalResult" }

// Format writes only the fixed diagnostic text.
func (CausalResult) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "CausalResult") }

// String returns the fixed diagnostic text.
func (Reference) String() string { return "Reference" }

// GoString returns the fixed diagnostic text.
func (Reference) GoString() string { return "Reference" }

// Format writes only the fixed diagnostic text.
func (Reference) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Reference") }

// String returns the fixed diagnostic text.
func (ReuseCausalResult) String() string { return "ReuseCausalResult" }

// GoString returns the fixed diagnostic text.
func (ReuseCausalResult) GoString() string { return "ReuseCausalResult" }

// Format writes only the fixed diagnostic text.
func (ReuseCausalResult) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ReuseCausalResult") }

// String returns the fixed diagnostic text.
func (Signature) String() string { return "Signature" }

// GoString returns the fixed diagnostic text.
func (Signature) GoString() string { return "Signature" }

// Format writes only the fixed diagnostic text.
func (Signature) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Signature") }

// String returns the fixed diagnostic text.
func (Receipt) String() string { return "Receipt" }

// GoString returns the fixed diagnostic text.
func (Receipt) GoString() string { return "Receipt" }

// Format writes only the fixed diagnostic text.
func (Receipt) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Receipt") }

// String returns the fixed diagnostic text.
func (ReuseRefusal) String() string { return "ReuseRefusal" }

// GoString returns the fixed diagnostic text.
func (ReuseRefusal) GoString() string { return "ReuseRefusal" }

// Format writes only the fixed diagnostic text.
func (ReuseRefusal) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ReuseRefusal") }

// String returns the fixed diagnostic text.
func (SignedReceipt) String() string { return "SignedReceipt" }

// GoString returns the fixed diagnostic text.
func (SignedReceipt) GoString() string { return "SignedReceipt" }

// Format writes only the fixed diagnostic text.
func (SignedReceipt) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "SignedReceipt") }

// String returns the fixed diagnostic text.
func (SignedReuseRefusal) String() string { return "SignedReuseRefusal" }

// GoString returns the fixed diagnostic text.
func (SignedReuseRefusal) GoString() string { return "SignedReuseRefusal" }

// Format writes only the fixed diagnostic text.
func (SignedReuseRefusal) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "SignedReuseRefusal") }
