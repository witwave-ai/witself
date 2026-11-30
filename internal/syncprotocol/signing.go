package syncprotocol

import (
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"fmt"
	"io"
	"slices"
)

// ReceiptSigner signs one bounded message with an injected Ed25519 key.
// A panic from the provider propagates to the caller.
type ReceiptSigner interface {
	// Sign signs the exact supplied message with Ed25519.
	Sign(message []byte) ([]byte, error)
}

// HistoricalKeyBinding associates an issuer and account with a historical public key.
type HistoricalKeyBinding struct {
	AccountID AccountID // identifies the historical account scope.
	Issuer    Issuer    // identifies the historical issuer scope.
	PublicKey [32]byte  // holds the injected Ed25519 public key.
}

// ExpectedIssuer supplies independently selected account and issuer coordinates.
type ExpectedIssuer struct {
	AccountID AccountID // identifies the independently expected account.
	Issuer    Issuer    // identifies the independently expected issuer.
}

// ReceiptTrustVerifier resolves a historical key for independently selected coordinates.
// A panic from the provider propagates to the caller.
type ReceiptTrustVerifier interface {
	// HistoricalKey resolves the key for independently selected historical coordinates.
	HistoricalKey(context.Context, ExpectedIssuer) (HistoricalKeyBinding, error)
}

// HistoricalSignature records a verified historical signature.
type HistoricalSignature struct {
	sealed[historicalSignatureData]
}

type historicalSignatureData struct {
	ordinary SignedReceipt
	reuse    SignedReuseRefusal
	binding  HistoricalKeyBinding
}

// ExpectedOperation holds the independently retained operation and its computed input.
type ExpectedOperation struct{ sealed[expectedOperationData] }

type expectedOperationData struct {
	envelope Envelope
	input    ComputedInput
}

// ExpectedReceiptSubject supplies independently retained subject and comparison assertions.
type ExpectedReceiptSubject struct {
	Subject Subject         // records the independently expected subject.
	KeyID   ComparisonKeyID // records the independently expected comparison key.
	Input   Commitment      // records the independently expected input.
}

// ExpectedCoordinate supplies an independently known issuer and acceptance ordinal.
type ExpectedCoordinate struct {
	Issuer            ExpectedIssuer // supplies the expected issuer and account.
	AcceptanceOrdinal Counter        // supplies the independently known ordinal.
}

type ed25519Signer func([]byte) ([]byte, error)

// NewEd25519Signer copies a checked expanded Ed25519 private key into a signer.
func NewEd25519Signer(key ed25519.PrivateKey) (ReceiptSigner, error) {
	if len(key) != ed25519.PrivateKeySize {
		return nil, CodecError{invalidValue}
	}
	expanded := ed25519.NewKeyFromSeed(key[:ed25519.SeedSize])
	if subtle.ConstantTimeCompare(key, expanded) != 1 {
		return nil, CodecError{invalidValue}
	}
	return ed25519Signer(func(message []byte) ([]byte, error) {
		return ed25519.Sign(expanded, message), nil
	}), nil
}

// Sign signs the exact supplied message with Ed25519.
func (s ed25519Signer) Sign(message []byte) ([]byte, error) { return s(message) }

const (
	receiptSignatureDomain  = "witself.sync.receipt.v1"
	reuseSignatureDomain    = "witself.sync.reuse-refusal.v1"
	signedTransportOverhead = len(signedBodyPrefix) + len(signedSignaturePrefix) + signatureTextSize + len(signedRecordSuffix)
)

func signatureMessage(domain string, body []byte) []byte {
	message := make([]byte, 0, len(domain)+1+len(body))
	message = append(message, domain...)
	message = append(message, 0)
	return append(message, body...)
}

// SignReceipt signs an ordinary receipt under the supplied issuer binding.
func SignReceipt(r Receipt, binding HistoricalKeyBinding, signer ReceiptSigner, limits Limits) (SignedReceipt, error) {
	data, err := signRecord(r.sealed, binding, signer, limits, receiptSignatureDomain, receiptIssuer)
	return SignedReceipt{data}, err
}

// SignReuseRefusal signs a reuse refusal under the supplied issuer binding.
func SignReuseRefusal(r ReuseRefusal, binding HistoricalKeyBinding, signer ReceiptSigner, limits Limits) (SignedReuseRefusal, error) {
	data, err := signRecord(r.sealed, binding, signer, limits, reuseSignatureDomain, reuseIssuer)
	return SignedReuseRefusal{data}, err
}

func receiptIssuer(f ReceiptFields) ExpectedIssuer {
	return ExpectedIssuer{AccountID: f.Subject.Context.AccountID, Issuer: f.Issuer}
}

func reuseIssuer(f ReuseFields) ExpectedIssuer {
	return ExpectedIssuer{AccountID: f.Subject.Context.AccountID, Issuer: f.Issuer}
}

func signRecord[T any](r sealed[recordData[T]], binding HistoricalKeyBinding, signer ReceiptSigner, limits Limits, domain string, issuer func(T) ExpectedIssuer) (sealed[signedRecordData[T]], error) {
	if err := limits.validate(); err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if r.open == nil {
		return sealed[signedRecordData[T]]{}, CodecError{invalidValue}
	}
	body := r.open()
	// Constructors have already validated the record. Recount its exact bytes
	// with the transport's tree and string limits before calling the signer.
	if _, err := scanSplitBody(body.canonical, limits); err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if len(body.canonical) > limits.MaxCanonicalBytes-signedTransportOverhead {
		return sealed[signedRecordData[T]]{}, CodecError{canonicalLimit}
	}
	if err := checkExpectedIssuer(ExpectedIssuer{AccountID: binding.AccountID, Issuer: binding.Issuer}); err != nil {
		return sealed[signedRecordData[T]]{}, err
	}
	if actual := issuer(body.fields); binding.AccountID != actual.AccountID || binding.Issuer != actual.Issuer {
		return sealed[signedRecordData[T]]{}, CodecError{invalidScope}
	}
	if smallOrderKey(binding.PublicKey) {
		return sealed[signedRecordData[T]]{}, CodecError{trustUnavailable}
	}
	if nilProvider(signer) {
		return sealed[signedRecordData[T]]{}, CodecError{signingUnavailable}
	}

	message := signatureMessage(domain, body.canonical)
	signature, err := signer.Sign(slices.Clone(message))
	if err != nil {
		return sealed[signedRecordData[T]]{}, CodecError{signingUnavailable}
	}
	if len(signature) != rawSignatureSize {
		return sealed[signedRecordData[T]]{}, CodecError{signatureInvalid}
	}
	owned := [rawSignatureSize]byte(signature)
	if !ed25519.Verify(binding.PublicKey[:], message, owned[:]) {
		return sealed[signedRecordData[T]]{}, CodecError{signatureInvalid}
	}

	wire := make([]byte, 0, len(body.canonical)+signedTransportOverhead)
	wire = append(wire, signedBodyPrefix...)
	wire = append(wire, body.canonical...)
	wire = append(wire, signedSignaturePrefix...)
	wire = rawURL.AppendEncode(wire, owned[:])
	wire = append(wire, signedRecordSuffix...)
	return seal(signedRecordData[T]{body: body, signature: Signature{seal(owned)}, wire: wire}), nil
}

func checkExpectedIssuer(issuer ExpectedIssuer) error {
	if !validLabel(string(issuer.AccountID), 128, "_.:-") {
		return CodecError{invalidIdentifier}
	}
	_, err := issuerFromWire(issuerValue(issuer.Issuer))
	return err
}

// VerifyReceiptSignature checks an ordinary signature against an independently expected historical issuer.
func VerifyReceiptSignature(ctx context.Context, r SignedReceipt, issuer ExpectedIssuer, verifier ReceiptTrustVerifier) (HistoricalSignature, error) {
	if r.open == nil {
		return HistoricalSignature{}, CodecError{invalidValue}
	}
	data := r.open()
	binding, err := verifyRecord(ctx, data.body.canonical, data.signature, receiptIssuer(data.body.fields), issuer, verifier, receiptSignatureDomain)
	if err != nil {
		return HistoricalSignature{}, err
	}
	return HistoricalSignature{seal(historicalSignatureData{ordinary: r, binding: binding})}, nil
}

// VerifyReuseSignature checks a reuse signature against an independently expected historical issuer.
func VerifyReuseSignature(ctx context.Context, r SignedReuseRefusal, issuer ExpectedIssuer, verifier ReceiptTrustVerifier) (HistoricalSignature, error) {
	if r.open == nil {
		return HistoricalSignature{}, CodecError{invalidValue}
	}
	data := r.open()
	binding, err := verifyRecord(ctx, data.body.canonical, data.signature, reuseIssuer(data.body.fields), issuer, verifier, reuseSignatureDomain)
	if err != nil {
		return HistoricalSignature{}, err
	}
	return HistoricalSignature{seal(historicalSignatureData{reuse: r, binding: binding})}, nil
}

func verifyRecord(ctx context.Context, body []byte, signature Signature, actual, expected ExpectedIssuer, verifier ReceiptTrustVerifier, domain string) (HistoricalKeyBinding, error) {
	if nilProvider(ctx) {
		return HistoricalKeyBinding{}, CodecError{invalidValue}
	}
	if err := checkExpectedIssuer(expected); err != nil {
		return HistoricalKeyBinding{}, err
	}
	if actual != expected {
		return HistoricalKeyBinding{}, CodecError{expectationMismatch}
	}
	if nilProvider(verifier) {
		return HistoricalKeyBinding{}, CodecError{trustUnavailable}
	}
	binding, err := verifier.HistoricalKey(ctx, expected)
	if err != nil || binding.AccountID != expected.AccountID || binding.Issuer != expected.Issuer {
		return HistoricalKeyBinding{}, CodecError{trustUnavailable}
	}
	if smallOrderKey(binding.PublicKey) {
		return HistoricalKeyBinding{}, CodecError{trustUnavailable}
	}
	raw := signature.open()
	if !ed25519.Verify(binding.PublicKey[:], signatureMessage(domain, body), raw[:]) {
		return HistoricalKeyBinding{}, CodecError{signatureInvalid}
	}
	return binding, nil
}

// smallOrderKey reports whether a public key encodes a point of small order.
// The decoder accepts fourteen such encodings: the seven below, each with the
// top bit of its last byte clear or set. Under any of them a trivial signature
// verifies for a fixed share of all messages, and the all-zero array is what a
// provider without a key returns.
func smallOrderKey(key [ed25519.PublicKeySize]byte) bool {
	key[len(key)-1] &^= 0x80
	for _, weak := range [...][ed25519.PublicKeySize]byte{
		{},     // y = 0: order four
		{0x01}, // y = 1: the identity
		{0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0, 0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0,
			0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39, 0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x05}, // order eight
		{0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f, 0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f,
			0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6, 0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0x7a}, // order eight
		{0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}, // y = p-1: order two
		{0xed, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}, // y = p: order four
		{0xee, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}, // y = p+1: the identity
	} {
		if key == weak {
			return true
		}
	}
	return false
}

// ExpectOperation binds an independently retained operation to its computed input.
func ExpectOperation(e Envelope, c ComputedInput) (ExpectedOperation, error) {
	if e.open == nil || c.open == nil {
		return ExpectedOperation{}, CodecError{invalidValue}
	}
	d, data := e.open(), c.open()
	if d.fields.Context.AccountID != data.binding.AccountID || d.fields.Context.OperationID != data.binding.OperationID ||
		subtle.ConstantTimeCompare(d.canonical, data.canonical) != 1 {
		return ExpectedOperation{}, CodecError{invalidScope}
	}
	return ExpectedOperation{seal(expectedOperationData{envelope: e, input: c})}, nil
}

func envelopeSubject(f EnvelopeFields) Subject {
	return Subject{
		EnvelopeVersion: f.EnvelopeVersion, SchemaVersion: f.SchemaVersion, ProtocolVersion: f.ProtocolVersion,
		Family: f.Family, Kind: f.Kind, Context: f.Context,
	}
}

// CheckEnvelopeSubject compares the envelope's validated subject with an independently supplied subject.
func CheckEnvelopeSubject(e Envelope, expected Subject) error {
	if e.open == nil || len(expected.Context.Actions) != 1 {
		return CodecError{invalidValue}
	}
	validated, err := subjectFromWire(subjectValue(expected))
	if err != nil {
		return err
	}
	if !sameSubject(envelopeSubject(e.open().fields), validated) {
		return CodecError{expectationMismatch}
	}
	return nil
}

func sameSubject(a, b Subject) bool {
	if a.EnvelopeVersion != b.EnvelopeVersion || a.SchemaVersion != b.SchemaVersion || a.ProtocolVersion != b.ProtocolVersion ||
		a.Family != b.Family || a.Kind != b.Kind {
		return false
	}
	left, right := a.Context, b.Context
	if left.AccountID != right.AccountID || left.RealmID != right.RealmID || left.AgentID != right.AgentID ||
		left.OperationID != right.OperationID || left.Incarnation != right.Incarnation || left.CaptureEpoch != right.CaptureEpoch ||
		left.Origin != right.Origin {
		return false
	}

	// The validated actor agent IDs already equal the context agent IDs.
	left.Actor.AgentID, right.Actor.AgentID = nil, nil
	x, y := left.Actions[0], right.Actions[0]
	return left.Actor == right.Actor && x.ActionID == y.ActionID && x.Kind == y.Kind && x.OccurredAt.open() == y.OccurredAt.open()
}

func compareCommitments(a, b Commitment) int {
	left, right := a.open(), b.open()
	return subtle.ConstantTimeCompare(left[:], right[:])
}

func checkSubjectAssertions(f ReceiptFields, expected ExpectedReceiptSubject) error {
	if !sameSubject(f.Subject, expected.Subject) || f.ComparisonKeyID != expected.KeyID ||
		compareCommitments(f.InputCommitment, expected.Input) != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}

// verifiedReceipt returns the receipt a verification established, or the
// zero record for the zero value and for a verified reuse refusal.
func verifiedReceipt(h HistoricalSignature) SignedReceipt {
	if h.open == nil {
		return SignedReceipt{}
	}
	return h.open().ordinary
}

// verifiedReuse returns the reuse refusal a verification established, or the
// zero record for the zero value and for a verified receipt.
func verifiedReuse(h HistoricalSignature) SignedReuseRefusal {
	if h.open == nil {
		return SignedReuseRefusal{}
	}
	return h.open().reuse
}

// CheckReceiptOperation compares a verified receipt with the independently retained operation and causal expectations.
func CheckReceiptOperation(h HistoricalSignature, expected ExpectedOperation) error {
	r := verifiedReceipt(h)
	if r.open == nil || expected.open == nil {
		return CodecError{invalidValue}
	}
	f, want := r.open().body.fields, expected.open()
	envelope, input := want.envelope.open().fields, want.input.open()
	if err := checkSubjectAssertions(f, ExpectedReceiptSubject{
		Subject: envelopeSubject(envelope), KeyID: input.binding.KeyID, Input: input.commitment,
	}); err != nil {
		return err
	}

	causal := f.CausalResult.open()
	switch f.Reason {
	case "applied":
		if causal.generation != envelope.Basis.ObjectGeneration || causal.operation != envelope.Context.OperationID {
			return CodecError{expectationMismatch}
		}
	case "expected_version_mismatch", "deletion_conflict", "dependency_unavailable":
		prior, err := ReferenceFromPrior(envelope.Basis.ObjectGeneration, envelope.Basis.Prior)
		if err != nil {
			return err
		}
		if causal.expected.open() != prior.open() {
			return CodecError{expectationMismatch}
		}
		for _, dependency := range causal.dependencies {
			if _, found := slices.BinarySearchFunc(envelope.Basis.Dependencies, dependency, compareDependencies); !found {
				return CodecError{expectationMismatch}
			}
		}
	}
	return nil
}

// CheckReceiptResult compares a verified receipt's applied result commitment with an independent assertion.
func CheckReceiptResult(h HistoricalSignature, expectedResult Commitment) error {
	r := verifiedReceipt(h)
	if r.open == nil || expectedResult.open == nil {
		return CodecError{invalidValue}
	}
	f := r.open().body.fields
	if f.Status != "accepted" || f.Reason != "applied" || compareCommitments(*f.ResultCommitment, expectedResult) != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}

// CheckReceiptOutcome compares a verified receipt's outcome with the exact independently expected pair.
func CheckReceiptOutcome(h HistoricalSignature, status ReceiptStatus, reason ReceiptReason) error {
	r := verifiedReceipt(h)
	if r.open == nil {
		return CodecError{invalidValue}
	}
	if err := ValidateReceiptPair(status, reason); err != nil {
		return err
	}
	f := r.open().body.fields
	if f.Status != status || f.Reason != reason {
		return CodecError{expectationMismatch}
	}
	return nil
}

// CheckReuseOperation checks a verified reuse refusal against the conflicting submission and the original comparison assertions.
func CheckReuseOperation(h HistoricalSignature, expected ExpectedOperation, originalInput Commitment, originalKey ComparisonKeyID) error {
	r := verifiedReuse(h)
	if r.open == nil || expected.open == nil || originalInput.open == nil {
		return CodecError{invalidValue}
	}
	if err := checkComparisonKey(originalKey); err != nil {
		return err
	}
	f, want := r.open().body.fields, expected.open()
	envelope, input := want.envelope.open().fields, want.input.open()
	// ExpectOperation binds the computed input to this envelope's scope.
	// The validated reuse record already requires its two commitments to differ.
	if !sameSubject(f.Subject, envelopeSubject(envelope)) || f.ComparisonKeyID != originalKey || input.binding.KeyID != originalKey {
		return CodecError{expectationMismatch}
	}
	originalMatch := compareCommitments(f.OriginalInputCommitment, originalInput)
	conflictingMatch := compareCommitments(f.ConflictingCommitment, input.commitment)
	if originalMatch&conflictingMatch != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}

// CheckReuseSubject compares the verified reuse subject, original key and both input commitments with independent expectations.
func CheckReuseSubject(h HistoricalSignature, expected ExpectedReceiptSubject, originalInput Commitment) error {
	if h.open == nil {
		return CodecError{invalidValue}
	}
	r := h.open().reuse
	if r.open == nil {
		return CodecError{invalidValue}
	}
	if originalInput.open == nil || expected.Input.open == nil || len(expected.Subject.Context.Actions) != 1 {
		return CodecError{invalidValue}
	}
	validated, err := subjectFromWire(subjectValue(expected.Subject))
	if err != nil {
		return err
	}
	if err := checkComparisonKey(expected.KeyID); err != nil {
		return err
	}
	f := r.open().body.fields
	originalMatch := compareCommitments(f.OriginalInputCommitment, originalInput)
	conflictingMatch := compareCommitments(f.ConflictingCommitment, expected.Input)
	if !sameSubject(f.Subject, validated) || f.ComparisonKeyID != expected.KeyID || originalMatch&conflictingMatch != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}

// CheckReceiptSubject checks a verified receipt against independently retained subject, key and input assertions.
func CheckReceiptSubject(h HistoricalSignature, expected ExpectedReceiptSubject) error {
	r := verifiedReceipt(h)
	if r.open == nil || expected.Input.open == nil || len(expected.Subject.Context.Actions) != 1 {
		return CodecError{invalidValue}
	}
	if _, err := subjectFromWire(subjectValue(expected.Subject)); err != nil {
		return err
	}
	if err := checkComparisonKey(expected.KeyID); err != nil {
		return err
	}
	return checkSubjectAssertions(r.open().body.fields, expected)
}

func checkCoordinate(actual ExpectedIssuer, ordinal Counter, expected ExpectedCoordinate) error {
	if err := checkExpectedIssuer(expected.Issuer); err != nil {
		return err
	}
	if expected.AcceptanceOrdinal == 0 || expected.AcceptanceOrdinal > 1<<63-1 {
		return CodecError{invalidValue}
	}
	if actual != expected.Issuer || ordinal != expected.AcceptanceOrdinal {
		return CodecError{expectationMismatch}
	}
	return nil
}

// CheckReceiptCoordinate checks a verified receipt against the independently known ordinary acceptance coordinate.
func CheckReceiptCoordinate(h HistoricalSignature, expected ExpectedCoordinate) error {
	r := verifiedReceipt(h)
	if r.open == nil {
		return CodecError{invalidValue}
	}
	f := r.open().body.fields
	return checkCoordinate(receiptIssuer(f), f.AcceptanceOrdinal, expected)
}

// CheckReuseCoordinate checks a verified reuse refusal against its independently known acceptance coordinate.
func CheckReuseCoordinate(h HistoricalSignature, expected ExpectedCoordinate) error {
	r := verifiedReuse(h)
	if r.open == nil {
		return CodecError{invalidValue}
	}
	f := r.open().body.fields
	return checkCoordinate(reuseIssuer(f), f.AcceptanceOrdinal, expected)
}

// String returns the fixed diagnostic text.
func (HistoricalKeyBinding) String() string { return "HistoricalKeyBinding" }

// GoString returns the fixed diagnostic text.
func (HistoricalKeyBinding) GoString() string { return "HistoricalKeyBinding" }

// Format writes only the fixed diagnostic text.
func (HistoricalKeyBinding) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "HistoricalKeyBinding")
}

// String returns the fixed diagnostic text.
func (ExpectedIssuer) String() string { return "ExpectedIssuer" }

// GoString returns the fixed diagnostic text.
func (ExpectedIssuer) GoString() string { return "ExpectedIssuer" }

// Format writes only the fixed diagnostic text.
func (ExpectedIssuer) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ExpectedIssuer") }

// String returns the fixed diagnostic text.
func (HistoricalSignature) String() string { return "HistoricalSignature" }

// GoString returns the fixed diagnostic text.
func (HistoricalSignature) GoString() string { return "HistoricalSignature" }

// Format writes only the fixed diagnostic text.
func (HistoricalSignature) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "HistoricalSignature")
}

// String returns the fixed diagnostic text.
func (ExpectedOperation) String() string { return "ExpectedOperation" }

// GoString returns the fixed diagnostic text.
func (ExpectedOperation) GoString() string { return "ExpectedOperation" }

// Format writes only the fixed diagnostic text.
func (ExpectedOperation) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ExpectedOperation") }

// String returns the fixed diagnostic text.
func (ExpectedReceiptSubject) String() string { return "ExpectedReceiptSubject" }

// GoString returns the fixed diagnostic text.
func (ExpectedReceiptSubject) GoString() string { return "ExpectedReceiptSubject" }

// Format writes only the fixed diagnostic text.
func (ExpectedReceiptSubject) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "ExpectedReceiptSubject")
}

// String returns the fixed diagnostic text.
func (ExpectedCoordinate) String() string { return "ExpectedCoordinate" }

// GoString returns the fixed diagnostic text.
func (ExpectedCoordinate) GoString() string { return "ExpectedCoordinate" }

// Format writes only the fixed diagnostic text.
func (ExpectedCoordinate) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "ExpectedCoordinate") }
