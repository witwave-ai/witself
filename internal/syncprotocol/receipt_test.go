package syncprotocol

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	receiptEmptyRefusal = `{"dependencies":[],"expected":null,"kind":"refusal","observed":null}`
	oracleReceiptDomain = "witself.sync.receipt.v1"
	oracleReuseDomain   = "witself.sync.reuse-refusal.v1"
	r0Template          = `{"acceptance_ordinal":"1","causal_result":APPLIED0,"comparison_key_id":"compare-a","input_commitment":"INPUT0","issuer":ISSUER0,"reason":"applied","receipt_version":1,"record_kind":"operation_receipt","result_commitment":"RESULT0","status":"accepted","subject":SUBJECT0}`
	u0Template          = `{"acceptance_ordinal":"2","causal_result":{"kind":"operation_id_reuse"},"comparison_key_id":"compare-a","conflicting_commitment":"DARK0","issuer":ISSUERU,"original_input_commitment":"INPUT0","reason":"operation_id_reuse","receipt_version":1,"record_kind":"operation_reuse_refusal","status":"conflict","subject":SUBJECT0}`
)

var (
	wireSubject0 = `{"context":` + wireContext + `,"envelope_version":1,"family":"preferences","kind":"preferences.put","protocol_version":1,"schema_version":1}`
	wireIssuer0  = `{"authority_epoch":{"epoch":"0","scope":"account"},"authority_stream":"stream-a","incarnation":{"lifecycle_epoch":"0","restore_marker":"` +
		wireHex(7) + `"},"issuer_id":"issuer-a","signing_key_id":"sign-a"}`
	wireIssuerU = strings.Replace(wireIssuer0, `"sign-a"`, `"sign-reuse-a"`, 1)
	wireApplied = `{"kind":"preference_revision","object_generation":"` + wireHex(3) + `","operation_id":"` + wireHex(1) + `"}`
	wireE0Dark  = strings.Replace(wireE0, `"theme":"auto"`, `"theme":"dark"`, 1)
	inputR0     = oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding0(), wireE0))
	inputU0     = oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding0(), wireE0Dark))
	inputE1     = oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding0(), wireE1))
	resultR0    = oracleMAC(hmacKey0, oracleFrame("witself.sync.preference-result.v1", binding0(), scopeResultWire()))
	wireR0      = strings.NewReplacer("APPLIED0", wireApplied, "INPUT0", receiptAssertionText(inputR0),
		"ISSUER0", wireIssuer0, "RESULT0", receiptAssertionText(resultR0), "SUBJECT0", wireSubject0).Replace(r0Template)
	wireU0 = strings.NewReplacer("DARK0", receiptAssertionText(inputU0), "INPUT0", receiptAssertionText(inputR0),
		"ISSUERU", wireIssuerU, "SUBJECT0", wireSubject0).Replace(u0Template)
)

func receiptAssertionText(data [32]byte) string {
	return base64.RawURLEncoding.EncodeToString(data[:])
}

func receiptAssertion(t testing.TB, data [32]byte) Commitment {
	t.Helper()
	commitment, err := CommitmentFromBytes(data[:])
	if err != nil {
		t.Fatal("fixed receipt commitment refused")
	}
	return commitment
}

func receiptFields0(t testing.TB) ReceiptFields {
	t.Helper()
	context := envelopeFields0().Context
	result := receiptAssertion(t, resultR0)
	return ReceiptFields{
		ReceiptVersion:  1,
		RecordKind:      "operation_receipt",
		Subject:         Subject{EnvelopeVersion: 1, SchemaVersion: 1, ProtocolVersion: 1, Family: "preferences", Kind: "preferences.put", Context: context},
		ComparisonKeyID: "compare-a", InputCommitment: receiptAssertion(t, inputR0),
		Issuer: Issuer{IssuerID: "issuer-a", SigningKeyID: "sign-a", AuthorityStream: "stream-a",
			Incarnation: Incarnation{RestoreMarker: wireID(7)}, AuthorityEpoch: AuthorityEpoch{Scope: "account"}},
		AcceptanceOrdinal: 1, Status: "accepted", Reason: "applied",
		CausalResult: AppliedResult(wireID(3), wireID(1)), ResultCommitment: &result,
	}
}

func reuseFields0(t testing.TB) ReuseFields {
	t.Helper()
	r := receiptFields0(t)
	issuer := r.Issuer
	issuer.SigningKeyID = "sign-reuse-a"
	return ReuseFields{
		ReceiptVersion: 1, RecordKind: "operation_reuse_refusal", Subject: r.Subject, Issuer: issuer,
		ComparisonKeyID: "compare-a", OriginalInputCommitment: r.InputCommitment, ConflictingCommitment: receiptAssertion(t, inputU0),
		AcceptanceOrdinal: 2, Status: "conflict", Reason: "operation_id_reuse", CausalResult: ReuseResult(),
	}
}

func oracleReceiptSigningKey(reuse bool) ed25519.PrivateKey {
	first := byte(64)
	if reuse {
		first = 96
	}
	var seed [32]byte
	for i := range seed {
		seed[i] = first + byte(i)
	}
	return ed25519.NewKeyFromSeed(seed[:])
}

func oracleReceiptMessage(domain, body string) []byte { return []byte(domain + "\x00" + body) }

func oracleReceiptSignature(body string, reuse bool) []byte {
	domain := oracleReceiptDomain
	if reuse {
		domain = oracleReuseDomain
	}
	return ed25519.Sign(oracleReceiptSigningKey(reuse), oracleReceiptMessage(domain, body))
}

func oracleReceiptWire(body string, signature []byte) string {
	return `{"body":` + body + `,"signature":"` + base64.RawURLEncoding.EncodeToString(signature) + `"}`
}

type receiptByteAccessor interface {
	BodyBytes() []byte
	SignatureBytes() []byte
	WireBytes() []byte
}

func assertReceiptBytes(t testing.TB, got receiptByteAccessor, body string, signature []byte) {
	t.Helper()
	if string(got.BodyBytes()) != body {
		t.Fatal("receipt body differs from the literal oracle")
	}
	if !bytes.Equal(got.SignatureBytes(), signature) {
		t.Fatal("receipt signature differs from the oracle bytes")
	}
	if string(got.WireBytes()) != oracleReceiptWire(body, signature) {
		t.Fatal("receipt transport differs from the literal oracle")
	}
}

func assertReceiptSignatureOracle(t *testing.T, got receiptByteAccessor, body string, reuse bool) {
	t.Helper()
	domain := oracleReceiptDomain
	if reuse {
		domain = oracleReuseDomain
	}
	key := oracleReceiptSigningKey(reuse)
	if !ed25519.Verify(key.Public().(ed25519.PublicKey), oracleReceiptMessage(domain, body), got.SignatureBytes()) {
		t.Fatal("independent Ed25519 check rejected the retained signature")
	}
}

func requireReceiptConstructor(t *testing.T, f ReceiptFields, body string) Receipt {
	t.Helper()
	got, err := NewReceipt(f, codecVectorLimits())
	if err != nil || got.open == nil || string(got.open().canonical) != body {
		t.Fatal("ordinary constructor did not retain the literal canonical body")
	}
	return got
}

func requireReuseConstructor(t *testing.T, f ReuseFields, body string) ReuseRefusal {
	t.Helper()
	got, err := NewReuseRefusal(f, codecVectorLimits())
	if err != nil || got.open == nil || string(got.open().canonical) != body {
		t.Fatal("reuse constructor did not retain the literal canonical body")
	}
	return got
}

func requireOrdinaryTransport(t *testing.T, body string, signature []byte) SignedReceipt {
	t.Helper()
	got, err := ParseSignedReceipt([]byte(body), signature, codecVectorLimits())
	if err != nil {
		t.Fatal("split parser refused a valid ordinary body")
	}
	contiguous, err := ParseReceiptWire([]byte(oracleReceiptWire(body, signature)), codecVectorLimits())
	if err != nil {
		t.Fatal("wire parser refused a valid ordinary body")
	}
	assertReceiptBytes(t, got, body, signature)
	assertReceiptBytes(t, contiguous, body, signature)
	requireReceiptConstructor(t, got.Fields(), body)
	requireReceiptConstructor(t, contiguous.Fields(), body)
	return got
}

func requireReuseTransport(t *testing.T, body string, signature []byte) SignedReuseRefusal {
	t.Helper()
	got, err := ParseSignedReuseRefusal([]byte(body), signature, codecVectorLimits())
	if err != nil {
		t.Fatal("split parser refused a valid reuse body")
	}
	contiguous, err := ParseReuseWire([]byte(oracleReceiptWire(body, signature)), codecVectorLimits())
	if err != nil {
		t.Fatal("wire parser refused a valid reuse body")
	}
	assertReceiptBytes(t, got, body, signature)
	assertReceiptBytes(t, contiguous, body, signature)
	requireReuseConstructor(t, got.Fields(), body)
	requireReuseConstructor(t, contiguous.Fields(), body)
	return got
}

func rejectOrdinaryTransport(t *testing.T, body string, code ErrorCode) {
	t.Helper()
	sig := oracleReceiptSignature(body, false)
	split, err := ParseSignedReceipt([]byte(body), sig, codecVectorLimits())
	requireCodecFailure(t, split, err, code)
	wire, err := ParseReceiptWire([]byte(oracleReceiptWire(body, sig)), codecVectorLimits())
	requireCodecFailure(t, wire, err, code)
}

func rejectReuseTransport(t *testing.T, body string, code ErrorCode) {
	t.Helper()
	sig := oracleReceiptSignature(body, true)
	split, err := ParseSignedReuseRefusal([]byte(body), sig, codecVectorLimits())
	requireCodecFailure(t, split, err, code)
	wire, err := ParseReuseWire([]byte(oracleReceiptWire(body, sig)), codecVectorLimits())
	requireCodecFailure(t, wire, err, code)
}

func requireRefusalResult(t *testing.T, expected, observed *Reference, dependencies []Dependency) CausalResult {
	t.Helper()
	got, err := RefusalResult(expected, observed, dependencies, codecVectorLimits())
	if err != nil {
		t.Fatal("refusal constructor refused a structural result")
	}
	return got
}

func requireReceiptReference(t *testing.T, g GenerationID, p Prior) Reference {
	t.Helper()
	got, err := ReferenceFromPrior(g, p)
	if err != nil {
		t.Fatal("reference constructor refused a valid prior")
	}
	return got
}

func receiptRefusalBody(t testing.TB, status ReceiptStatus, reason ReceiptReason, causal string) string {
	t.Helper()
	body := swapWire(t, wireR0, wireApplied, causal)
	body = swapWire(t, body, `"reason":"applied"`, `"reason":"`+string(reason)+`"`)
	body = swapWire(t, body, `"status":"accepted"`, `"status":"`+string(status)+`"`)
	return swapWire(t, body, `"result_commitment":"`+receiptAssertionText(resultR0)+`"`, `"result_commitment":null`)
}

func refusalCausalWire(expected string, observed string, dependencies string) string {
	return `{"dependencies":` + dependencies + `,"expected":` + expected + `,"kind":"refusal","observed":` + observed + `}`
}

func TestSyncDReceiptSignatureScope(t *testing.T) {
	t.Run("oracle", func(t *testing.T) {
		requireReceiptConstructor(t, receiptFields0(t), wireR0)
		got := requireOrdinaryTransport(t, wireR0, oracleReceiptSignature(wireR0, false))
		assertReceiptSignatureOracle(t, got, wireR0, false)
		binding := receiptVectorOrdinaryBinding(t)
		record := requireReceiptConstructor(t, receiptFields0(t), wireR0)
		signed := requireSignedOrdinaryVector(t, wireR0, record, binding)
		historical := assertReceiptVectorVerification(t, verifyOrdinaryVector(signed), receiptVectorIssuer(binding), binding, "", 1)
		verified := historical.open()
		if verified.binding != binding || verified.reuse.open != nil {
			t.Fatal("historical ordinary verification retained a different binding or record kind")
		}
		assertReceiptBytes(t, verified.ordinary, wireR0, oracleReceiptSignature(wireR0, false))
		requireReceiptVectorCheck(t, CheckReceiptOperation(historical, requireReceiptVectorOperation(t, wireE0, binding0())), "")
		requireReceiptVectorCheck(t, CheckReceiptSubject(historical, receiptVectorSubject(t)), "")
		requireReceiptVectorCheck(t, CheckReceiptResult(historical, receiptAssertion(t, resultR0)), "")
		requireReceiptVectorCheck(t, CheckReceiptOutcome(historical, "accepted", "applied"), "")
	})
	t.Run("signature-byte", func(t *testing.T) {
		sig := oracleReceiptSignature(wireR0, false)
		sig[0] ^= 1
		requireOrdinaryTransport(t, wireR0, sig)
		got := parseOrdinaryVector(t, wireR0, sig)
		binding := receiptVectorOrdinaryBinding(t)
		assertReceiptVectorVerification(t, verifyOrdinaryVector(got), receiptVectorIssuer(binding), binding, "signature_invalid", 1)
	})
	t.Run("wrong-public-key", testReceiptWrongPublicKey)
	t.Run("signature-binds-fields", testReceiptSignatureBindsFields)
	t.Run("subject-account", testReceiptSubjectAccount)
	t.Run("subject-operation", testReceiptSubjectOperation)
	t.Run("applied-id-versus-subject", testReceiptLocalOperation)
	t.Run("subject-original-lifecycle", func(t *testing.T) {
		f := receiptFields0(t)
		f.Subject.Context.Incarnation.LifecycleEpoch = 1
		context := swapWire(t, wireContext, `"lifecycle_epoch":"0"`, `"lifecycle_epoch":"1"`)
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, wireContext, context))
		assertReceiptVectorSubjectMismatch(t, swapWire(t, wireR0, wireContext, context))
	})
	t.Run("subject-original-restore", func(t *testing.T) {
		f := receiptFields0(t)
		f.Subject.Context.Incarnation.RestoreMarker = wireID(34)
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, wireHex(2), wireHex(34)))
		assertReceiptVectorSubjectMismatch(t, swapWire(t, wireR0, wireHex(2), wireHex(34)))
	})
	t.Run("subject-other-context", testReceiptOtherContext)
	t.Run("issuer-binding", testReceiptIssuerBinding)
	t.Run("issuer-epoch-shape", testReceiptIssuerEpoch)
	t.Run("comparison-key", func(t *testing.T) {
		f := receiptFields0(t)
		f.ComparisonKeyID = "compare-a-b"
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, `"compare-a"`, `"compare-a-b"`))
		assertReceiptVectorSubjectMismatch(t, swapWire(t, wireR0, `"compare-a"`, `"compare-a-b"`))
	})
	t.Run("input-commitment", func(t *testing.T) {
		f := receiptFields0(t)
		assertion := inputR0
		assertion[0] ^= 1
		f.InputCommitment = receiptAssertion(t, assertion)
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, receiptAssertionText(inputR0), receiptAssertionText(assertion)))
		assertReceiptVectorSubjectMismatch(t, swapWire(t, wireR0, receiptAssertionText(inputR0), receiptAssertionText(assertion)))
	})
	t.Run("result-commitment", func(t *testing.T) {
		f := receiptFields0(t)
		assertion := resultR0
		assertion[0] ^= 1
		*f.ResultCommitment = receiptAssertion(t, assertion)
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, receiptAssertionText(resultR0), receiptAssertionText(assertion)))
		body := swapWire(t, wireR0, receiptAssertionText(resultR0), receiptAssertionText(assertion))
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE0, binding0())), "")
		requireReceiptVectorCheck(t, CheckReceiptResult(got, receiptAssertion(t, resultR0)), "expectation_mismatch")
	})
	t.Run("applied-generation", func(t *testing.T) {
		f := receiptFields0(t)
		f.CausalResult = AppliedResult(wireID(35), wireID(1))
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, wireHex(3), wireHex(35)))
		body := swapWire(t, wireR0, wireHex(3), wireHex(35))
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE0, binding0())), "expectation_mismatch")
	})
	t.Run("expected-outcome", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason, f.ResultCommitment = "rejected", "unauthorized", nil
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		testReceiptOrdinaryVariant(t, f, receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal))
		body := receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal)
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE0, binding0())), "")
		requireReceiptVectorCheck(t, CheckReceiptOutcome(got, "accepted", "applied"), "expectation_mismatch")
		requireReceiptVectorCheck(t, CheckReceiptResult(got, receiptAssertion(t, resultR0)), "expectation_mismatch")
		requireReceiptVectorCheck(t, CheckReceiptOutcome(got, "rejected", "unauthorized"), "")
		requireReceiptVectorCheck(t, CheckReceiptOutcome(got, "rejected", "invalid_envelope"), "expectation_mismatch")
		requireReceiptVectorCheck(t, CheckReceiptOutcome(got, "accepted", "unauthorized"), "invalid_value")
	})
	t.Run("pair-and-shape", testReceiptPairAndShape)
	t.Run("refusal-references", testReceiptRefusalReferences)
	t.Run("refusal-dependencies", testReceiptRefusalDependencies)
	t.Run("refusal-reason-only", testReceiptReasonOnly)
	t.Run("retained-invalid-envelope", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason, f.ResultCommitment = "rejected", "invalid_envelope", nil
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		testReceiptOrdinaryVariant(t, f, receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal))
		body := receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal)
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		requireReceiptVectorCheck(t, CheckReceiptSubject(got, receiptVectorSubject(t)), "")
	})
	t.Run("closed-record-shapes", testReceiptClosedShapes)
	t.Run("accepting-field-bounds", testReceiptAcceptingFields)
}

func testReceiptOrdinaryVariant(t *testing.T, fields ReceiptFields, body string) {
	t.Helper()
	requireReceiptConstructor(t, fields, body)
	got := requireOrdinaryTransport(t, body, oracleReceiptSignature(body, false))
	assertReceiptSignatureOracle(t, got, body, false)
	binding := receiptVectorBinding(fields.Subject.Context.AccountID, fields.Issuer, false)
	record := requireReceiptConstructor(t, fields, body)
	requireSignedOrdinaryVector(t, body, record, binding)
	assertReceiptVectorVerification(t, verifyOrdinaryVector(got), receiptVectorIssuer(binding), binding, "", 1)
	tampered := parseOrdinaryVector(t, body, oracleReceiptSignature(wireR0, false))
	assertReceiptVectorVerification(t, verifyOrdinaryVector(tampered), receiptVectorIssuer(binding), binding, "signature_invalid", 1)
}

func testReceiptSubjectAccount(t *testing.T) {
	f := receiptFields0(t)
	f.Subject.Context.AccountID = "acct-a-b"
	binding := binding0()
	binding.AccountID = f.Subject.Context.AccountID
	edit := func(s string) string {
		return swapWire(t, s, `"account_id":"acct-a"`, `"account_id":"acct-a-b"`)
	}
	input := oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, edit(wireE0)))
	result := oracleMAC(hmacKey0, oracleFrame("witself.sync.preference-result.v1", binding, edit(scopeResultWire())))
	f.InputCommitment = receiptAssertion(t, input)
	*f.ResultCommitment = receiptAssertion(t, result)
	body := swapWire(t, edit(wireR0), receiptAssertionText(inputR0), receiptAssertionText(input))
	body = swapWire(t, body, receiptAssertionText(resultR0), receiptAssertionText(result))
	testReceiptOrdinaryVariant(t, f, body)
	got := assertReceiptVectorSubjectMismatch(t, body)
	foreign := receiptVectorBinding("acct-a-b", f.Issuer, false)
	assertReceiptVectorVerification(t, verifyOrdinaryVector(got), receiptVectorIssuer(receiptVectorOrdinaryBinding(t)), foreign, "expectation_mismatch", 0)
}

func testReceiptSubjectOperation(t *testing.T) {
	f := receiptFields0(t)
	f.Subject.Context.OperationID = wireID(33)
	f.Subject.Context.Actions[0].ActionID = wireID(33)
	f.CausalResult = AppliedResult(wireID(3), wireID(33))
	binding := binding0()
	binding.OperationID = f.Subject.Context.OperationID
	edit := func(s string) string {
		return strings.ReplaceAll(s, strconv.Quote(wireHex(1)), strconv.Quote(wireHex(33)))
	}
	input := oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, edit(wireE0)))
	result := oracleMAC(hmacKey0, oracleFrame("witself.sync.preference-result.v1", binding, edit(scopeResultWire())))
	f.InputCommitment = receiptAssertion(t, input)
	*f.ResultCommitment = receiptAssertion(t, result)
	body := swapWire(t, edit(wireR0), receiptAssertionText(inputR0), receiptAssertionText(input))
	body = swapWire(t, body, receiptAssertionText(resultR0), receiptAssertionText(result))
	testReceiptOrdinaryVariant(t, f, body)
	assertReceiptVectorSubjectMismatch(t, body)

	f.Status, f.Reason, f.ResultCommitment = "rejected", "unauthorized", nil
	f.CausalResult = requireRefusalResult(t, nil, nil, nil)
	body = edit(receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal))
	body = swapWire(t, body, receiptAssertionText(inputR0), receiptAssertionText(input))
	testReceiptOrdinaryVariant(t, f, body)
	assertReceiptVectorSubjectMismatch(t, body)
	t.Run("subject-ids-only", func(t *testing.T) {
		// A historical signature can attest to a locally consistent subject even
		// when the signed input assertion is not the one that subject would yield.
		f.InputCommitment = receiptAssertion(t, inputR0)
		body := edit(receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal))
		testReceiptOrdinaryVariant(t, f, body)
		assertReceiptVectorSubjectMismatch(t, body)
	})
}

func testReceiptLocalOperation(t *testing.T) {
	t.Run("applied-id", func(t *testing.T) {
		f := receiptFields0(t)
		f.CausalResult = AppliedResult(wireID(3), wireID(33))
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_scope")
		applied := swapWire(t, wireApplied, wireHex(1), wireHex(33))
		rejectOrdinaryTransport(t, swapWire(t, wireR0, wireApplied, applied), "invalid_scope")
	})
	t.Run("action-id", func(t *testing.T) {
		f := receiptFields0(t)
		f.Subject.Context.Actions[0].ActionID = wireID(33)
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_scope")
		body := swapWire(t, wireR0, `"action_id":"`+wireHex(1)+`"`, `"action_id":"`+wireHex(33)+`"`)
		rejectOrdinaryTransport(t, body, "invalid_scope")
	})
}

func testReceiptOtherContext(t *testing.T) {
	tests := []struct {
		name string
		old  string
		new  string
		edit func(*Context)
	}{
		{"realm", `"realm-a"`, `"realm-a-b"`, func(c *Context) { c.RealmID = "realm-a-b" }},
		{"agent-and-actor", `"agent-a"`, `"agent-a-b"`, func(c *Context) {
			c.AgentID = "agent-a-b"
			c.Actor.PrincipalID = "agent-a-b"
			*c.Actor.AgentID = "agent-a-b"
		}},
		{"installation", `"install-a"`, `"install-a-b"`, func(c *Context) { c.Origin.InstallationID = "install-a-b" }},
		{"replica", `"replica-a"`, `"replica-a-b"`, func(c *Context) { c.Origin.ReplicaID = "replica-a-b" }},
		{"lineage", `"lineage-a"`, `"lineage-a-b"`, func(c *Context) { c.Origin.WriteLineageID = "lineage-a-b" }},
		{"sequence", `"origin_sequence":"0"`, `"origin_sequence":"1"`, func(c *Context) { c.Origin.OriginSequence = 1 }},
		{"capture", `"capture_epoch":"1"`, `"capture_epoch":"2"`, func(c *Context) { c.CaptureEpoch = 2 }},
		{"policy", `"policy-a"`, `"policy-b"`, func(c *Context) { c.Actor.PolicyRevisionID = "policy-b" }},
		{"enrollment", `"enroll-a"`, `"enroll-a-b"`, func(c *Context) { c.Actor.EnrollmentGenerationID = "enroll-a-b" }},
		{"grant", `"grant-a"`, `"grant-a-b"`, func(c *Context) { c.Actor.GrantID = "grant-a-b" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := receiptFields0(t)
			test.edit(&f.Subject.Context)
			context := strings.ReplaceAll(wireContext, test.old, test.new)
			testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, wireContext, context))
			assertReceiptVectorSubjectMismatch(t, swapWire(t, wireR0, wireContext, context))
		})
	}
	t.Run("source-time", func(t *testing.T) {
		stamp, err := NewTimestamp(time.Date(2026, 1, 2, 3, 4, 5, 6001, time.UTC))
		if err != nil {
			t.Fatal("fixed source instant refused")
		}
		f := receiptFields0(t)
		f.Subject.Context.Actions[0].OccurredAt = stamp
		body := swapWire(t, wireR0, wireTimestamp, "2026-01-02T03:04:05.000006001Z")
		testReceiptOrdinaryVariant(t, f, body)
		assertReceiptVectorSubjectMismatch(t, body)
	})
}

func testReceiptIssuerBinding(t *testing.T) {
	tests := []struct {
		name string
		old  string
		new  string
		edit func(*Issuer)
	}{
		{"issuer", `"issuer-a"`, `"issuer-a-b"`, func(i *Issuer) { i.IssuerID = "issuer-a-b" }},
		{"stream", `"stream-a"`, `"stream-a-b"`, func(i *Issuer) { i.AuthorityStream = "stream-a-b" }},
		{"key", `"sign-a"`, `"sign-a-b"`, func(i *Issuer) { i.SigningKeyID = "sign-a-b" }},
		{"marker", wireHex(7), wireHex(39), func(i *Issuer) { i.Incarnation.RestoreMarker = wireID(39) }},
		{"epochs", `"0"`, `"1"`, func(i *Issuer) { i.Incarnation.LifecycleEpoch = 1; i.AuthorityEpoch.Epoch = 1 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := receiptFields0(t)
			test.edit(&f.Issuer)
			issuer := strings.ReplaceAll(wireIssuer0, test.old, test.new)
			testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, wireIssuer0, issuer))
			body := swapWire(t, wireR0, wireIssuer0, issuer)
			got := parseOrdinaryVector(t, body, oracleReceiptSignature(body, false))
			original := receiptVectorIssuer(receiptVectorOrdinaryBinding(t))
			changed := receiptVectorBinding("acct-a", f.Issuer, false)
			assertReceiptVectorVerification(t, verifyOrdinaryVector(got), original, changed, "expectation_mismatch", 0)
			held := assertReceiptVectorVerification(t, verifyOrdinaryVector(got), receiptVectorIssuer(changed), changed, "", 1)
			requireReceiptVectorCheck(t, CheckReceiptCoordinate(held, ExpectedCoordinate{Issuer: original, AcceptanceOrdinal: 1}), "expectation_mismatch")
		})
	}
}

func testReceiptIssuerEpoch(t *testing.T) {
	t.Run("wrong-lifecycle", func(t *testing.T) {
		f := receiptFields0(t)
		f.Issuer.AuthorityEpoch.Epoch = 1
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_scope")
		body := swapWire(t, wireR0, `"epoch":"0"`, `"epoch":"1"`)
		rejectOrdinaryTransport(t, body, "invalid_scope")
	})
	t.Run("wrong-scope", func(t *testing.T) {
		f := receiptFields0(t)
		f.Issuer.AuthorityEpoch.Scope = "request_graph"
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "unsupported_capability")
		body := swapWire(t, wireR0, `"scope":"account"`, `"scope":"request_graph"`)
		rejectOrdinaryTransport(t, body, "unsupported_capability")
	})
}

func testReceiptPairAndShape(t *testing.T) {
	statuses := []ReceiptStatus{"accepted", "rejected", "conflict", "", "unknown"}
	reasons := []ReceiptReason{"applied", "invalid_envelope", "unauthorized", "authorization_expired",
		"unsupported_operation", "schema_incompatible", "protocol_incompatible", "capacity_refused", "account_closed",
		"expected_version_mismatch", "dependency_unavailable", "identity_collision", "deletion_conflict",
		"authority_epoch_stale", "incarnation_mismatch", "operation_id_reuse", "", "unknown"}
	for _, status := range statuses {
		for i, reason := range reasons {
			t.Run("pairs/"+string(status)+"/"+string(reason), func(t *testing.T) {
				valid := status == "accepted" && i == 0 ||
					status == "rejected" && i >= 1 && i <= 8 ||
					status == "conflict" && i >= 9 && i <= 15
				err := ValidateReceiptPair(status, reason)
				if valid {
					if err != nil {
						t.Fatal("closed pair table rejected a valid pair")
					}
				} else {
					requireCodecFailure(t, struct{}{}, err, "invalid_value")
				}
			})
		}
	}

	for i, reason := range reasons[1:15] {
		switch reason {
		case "expected_version_mismatch", "dependency_unavailable", "deletion_conflict":
			continue // Their required evidence is exercised by the refusal vectors.
		}
		t.Run("reason-only/"+string(reason), func(t *testing.T) {
			f := receiptFields0(t)
			f.Status, f.Reason, f.ResultCommitment = "rejected", reason, nil
			if i >= 8 {
				f.Status = "conflict"
			}
			f.CausalResult = requireRefusalResult(t, nil, nil, nil)
			testReceiptOrdinaryVariant(t, f, receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal))
		})
	}

	t.Run("accepted-null-result", func(t *testing.T) {
		f := receiptFields0(t)
		f.ResultCommitment = nil
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, editWireRequiredMember(t, wireR0, []string{"result_commitment"}, true), "invalid_value")
	})
	t.Run("refused-nonnull-result", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason = "rejected", "unauthorized"
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		body := receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal)
		body = swapWire(t, body, `"result_commitment":null`, `"result_commitment":"`+receiptAssertionText(resultR0)+`"`)
		rejectOrdinaryTransport(t, body, "invalid_value")
	})
	t.Run("ordinary-reuse-result", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason, f.ResultCommitment = "conflict", "operation_id_reuse", nil
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, receiptRefusalBody(t, f.Status, f.Reason, receiptEmptyRefusal), "invalid_value")
	})
	t.Run("accepted-refusal-result", func(t *testing.T) {
		f := receiptFields0(t)
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, swapWire(t, wireR0, wireApplied, receiptEmptyRefusal), "invalid_value")
	})
	t.Run("refused-applied-result", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason, f.ResultCommitment = "rejected", "unauthorized", nil
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, receiptRefusalBody(t, f.Status, f.Reason, wireApplied), "invalid_value")
	})
	t.Run("zero-assertions-and-result", func(t *testing.T) {
		for _, edit := range []func(*ReceiptFields){
			func(f *ReceiptFields) { f.InputCommitment = Commitment{} },
			func(f *ReceiptFields) { f.ResultCommitment = new(Commitment) },
			func(f *ReceiptFields) { f.CausalResult = CausalResult{} },
		} {
			f := receiptFields0(t)
			edit(&f)
			got, err := NewReceipt(f, codecVectorLimits())
			requireCodecFailure(t, got, err, "invalid_value")
		}
	})
}

var (
	wireAbsentReference    = `{"kind":"absent"}`
	wireBaselineReference  = `{"kind":"baseline","object_generation":"` + wireHex(3) + `","revision_id":"` + wireHex(6) + `"}`
	wireOperationReference = `{"kind":"operation","object_generation":"` + wireHex(3) + `","operation_id":"` + wireHex(4) + `"}`
	wireDeletedReference   = `{"deletion_generation":"` + wireHex(3) + `","deletion_operation_id":"` + wireHex(4) + `","kind":"deleted"}`
	wireDependencyP        = `[{"id":"` + wireHex(4) + `","kind":"operation"}]`
)

func receiptBaselinePrior() Prior {
	return BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1})
}

func checkReceiptRefusal(t *testing.T, status ReceiptStatus, reason ReceiptReason, causal CausalResult, rawCausal string, code ErrorCode) {
	t.Helper()
	checkReceiptRefusalInput(t, status, reason, causal, rawCausal, inputR0, code)
}

func checkReceiptRefusalInput(t *testing.T, status ReceiptStatus, reason ReceiptReason, causal CausalResult, rawCausal string, input [32]byte, code ErrorCode) {
	t.Helper()
	f := receiptFields0(t)
	f.Status, f.Reason, f.CausalResult, f.ResultCommitment = status, reason, causal, nil
	f.InputCommitment = receiptAssertion(t, input)
	body := receiptRefusalBody(t, status, reason, rawCausal)
	body = swapWire(t, body, receiptAssertionText(inputR0), receiptAssertionText(input))
	if code == "" {
		testReceiptOrdinaryVariant(t, f, body)
		return
	}
	got, err := NewReceipt(f, codecVectorLimits())
	requireCodecFailure(t, got, err, code)
	rejectOrdinaryTransport(t, body, code)
}

func testReceiptRefusalReferences(t *testing.T) {
	g := GenerationID(wireID(3))
	absent := requireReceiptReference(t, g, AbsentPrior())
	baseline := requireReceiptReference(t, g, receiptBaselinePrior())
	operation := requireReceiptReference(t, g, OperationPrior(wireID(4)))
	otherOperation := requireReceiptReference(t, g, OperationPrior(wireID(8)))
	wireOtherOperation := swapWire(t, wireOperationReference, wireHex(4), wireHex(8))
	deleted := requireReceiptReference(t, wireID(9), DeletedPrior(g, wireID(4)))
	p := []Dependency{{Kind: "operation", ID: wireID(4)}}
	tests := []struct {
		name, reason string
		expected     *Reference
		observed     *Reference
		dependencies []Dependency
		wire         string
		code         ErrorCode
	}{
		{"mismatch", "expected_version_mismatch", &absent, &operation, nil, refusalCausalWire(wireAbsentReference, wireOperationReference, "[]"), ""},
		{"baseline-mismatch", "expected_version_mismatch", &baseline, &operation, nil, refusalCausalWire(wireBaselineReference, wireOperationReference, "[]"), ""},
		{"same-kind-different-id", "expected_version_mismatch", &operation, &otherOperation, nil,
			refusalCausalWire(wireOperationReference, wireOtherOperation, "[]"), ""},
		{"missing-expected", "expected_version_mismatch", nil, &operation, nil, refusalCausalWire("null", wireOperationReference, "[]"), "invalid_value"},
		{"missing-observed", "expected_version_mismatch", &absent, nil, nil, refusalCausalWire(wireAbsentReference, "null", "[]"), "invalid_value"},
		{"equal", "expected_version_mismatch", &absent, &absent, nil, refusalCausalWire(wireAbsentReference, wireAbsentReference, "[]"), "invalid_value"},
		{"has-dependency", "expected_version_mismatch", &absent, &operation, p, refusalCausalWire(wireAbsentReference, wireOperationReference, wireDependencyP), "invalid_value"},
		{"deletion", "deletion_conflict", &absent, &deleted, nil, refusalCausalWire(wireAbsentReference, wireDeletedReference, "[]"), ""},
		{"same-deletion", "deletion_conflict", &deleted, &deleted, nil, refusalCausalWire(wireDeletedReference, wireDeletedReference, "[]"), ""},
		{"nondeleted-observed", "deletion_conflict", &absent, &operation, nil, refusalCausalWire(wireAbsentReference, wireOperationReference, "[]"), "invalid_value"},
		{"missing-deletion", "deletion_conflict", &absent, nil, nil, refusalCausalWire(wireAbsentReference, "null", "[]"), "invalid_value"},
		{"missing-deletion-expected", "deletion_conflict", nil, &deleted, nil, refusalCausalWire("null", wireDeletedReference, "[]"), "invalid_value"},
		{"deletion-with-dependency", "deletion_conflict", &absent, &deleted, p, refusalCausalWire(wireAbsentReference, wireDeletedReference, wireDependencyP), "invalid_value"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			causal := requireRefusalResult(t, test.expected, test.observed, test.dependencies)
			checkReceiptRefusal(t, "conflict", ReceiptReason(test.reason), causal, test.wire, test.code)
			if test.code == "" {
				var want ErrorCode
				if test.name != "mismatch" && test.name != "deletion" {
					want = "expectation_mismatch"
				}
				body := receiptRefusalBody(t, "conflict", ReceiptReason(test.reason), test.wire)
				got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
				requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE0, binding0())), want)
			}
		})
	}
	t.Run("prior-validation-and-projection", testReceiptPriorProjection)
}

func testReceiptPriorProjection(t *testing.T) {
	aliasBytes := [32]byte{7}
	alias, err := LegacyBaselineAliasFromBytes(aliasBytes[:])
	if err != nil {
		t.Fatal("fixed prior alias refused")
	}
	baselineWithAlias := BaselinePrior(BaselineEvidence{SnapshotID: wireID(9), RevisionID: wireID(6), CaptureEpoch: 2, LegacyAlias: &alias})
	expected := requireReceiptReference(t, wireID(3), baselineWithAlias)
	observed := requireReceiptReference(t, wireID(3), AbsentPrior())
	raw := refusalCausalWire(wireBaselineReference, wireAbsentReference, "[]")
	causal := requireRefusalResult(t, &expected, &observed, nil)
	checkReceiptRefusal(t, "conflict", "expected_version_mismatch", causal, raw, "")

	t.Run("max-capture-epoch", func(t *testing.T) {
		prior := BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1<<63 - 1})
		expected := requireReceiptReference(t, wireID(3), prior)
		causal := requireRefusalResult(t, &expected, &observed, nil)
		checkReceiptRefusal(t, "conflict", "expected_version_mismatch", causal, raw, "")
	})

	for _, prior := range []Prior{
		{},
		BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 0}),
		BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1 << 63}),
		BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(6), CaptureEpoch: 1, LegacyAlias: new(LegacyBaselineAlias)}),
	} {
		got, err := ReferenceFromPrior(wireID(3), prior)
		requireCodecFailure(t, got, err, "invalid_value")
	}
	for _, refs := range [][2]*Reference{{new(Reference), nil}, {nil, new(Reference)}} {
		got, err := RefusalResult(refs[0], refs[1], nil, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
	}
}

func testReceiptRefusalDependencies(t *testing.T) {
	g := GenerationID(wireID(3))
	baseline := requireReceiptReference(t, g, receiptBaselinePrior())
	operation := requireReceiptReference(t, g, OperationPrior(wireID(4)))
	p := Dependency{Kind: "operation", ID: wireID(4)}
	absent := requireReceiptReference(t, g, AbsentPrior())
	tests := []struct {
		name         string
		expected     *Reference
		observed     *Reference
		dependencies []Dependency
		wire         string
		code         ErrorCode
	}{
		{"matching", &baseline, nil, []Dependency{p}, refusalCausalWire(wireBaselineReference, "null", wireDependencyP), ""},
		{"different-member", &baseline, nil, []Dependency{{Kind: "operation", ID: wireID(8)}},
			refusalCausalWire(wireBaselineReference, "null", strings.Replace(wireDependencyP, wireHex(4), wireHex(8), 1)), ""},
		{"empty", &baseline, nil, nil, refusalCausalWire(wireBaselineReference, "null", "[]"), "invalid_value"},
		{"non-null-observed", &baseline, &operation, []Dependency{p}, refusalCausalWire(wireBaselineReference, wireOperationReference, wireDependencyP), "invalid_value"},
		{"null-expected", nil, nil, []Dependency{p}, refusalCausalWire("null", "null", wireDependencyP), "invalid_value"},
		{"different-kind-same-id", &absent, nil, []Dependency{p, {Kind: "baseline_revision", ID: wireID(4)}},
			refusalCausalWire(wireAbsentReference, "null", `[{"id":"`+wireHex(4)+`","kind":"baseline_revision"},`+wireDependencyP[1:]), ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			causal := requireRefusalResult(t, test.expected, test.observed, test.dependencies)
			checkReceiptRefusalInput(t, "conflict", "dependency_unavailable", causal, test.wire, inputE1, test.code)
			if test.code == "" {
				var want ErrorCode
				if test.name != "matching" {
					want = "expectation_mismatch"
				}
				body := receiptRefusalBody(t, "conflict", "dependency_unavailable", test.wire)
				body = swapWire(t, body, receiptAssertionText(inputR0), receiptAssertionText(inputE1))
				got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
				requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE1, binding0())), want)
			}
		})
	}
	t.Run("duplicate-members", func(t *testing.T) {
		got, err := RefusalResult(&baseline, nil, []Dependency{p, p}, codecVectorLimits())
		requireCodecFailure(t, got, err, "duplicate_field")
		dependency := wireDependencyP[1 : len(wireDependencyP)-1]
		causal := refusalCausalWire(wireBaselineReference, "null", "["+dependency+","+dependency+"]")
		rejectOrdinaryTransport(t, receiptRefusalBody(t, "conflict", "dependency_unavailable", causal), "duplicate_field")
	})
	t.Run("different-baseline-revision", func(t *testing.T) {
		other := requireReceiptReference(t, g, BaselinePrior(BaselineEvidence{SnapshotID: wireID(5), RevisionID: wireID(38), CaptureEpoch: 1}))
		causal := requireRefusalResult(t, &other, nil, []Dependency{p})
		reference := swapWire(t, wireBaselineReference, wireHex(6), wireHex(38))
		raw := refusalCausalWire(reference, "null", wireDependencyP)
		checkReceiptRefusalInput(t, "conflict", "dependency_unavailable", causal, raw, inputE1, "")
		body := receiptRefusalBody(t, "conflict", "dependency_unavailable", raw)
		body = swapWire(t, body, receiptAssertionText(inputR0), receiptAssertionText(inputE1))
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE1, binding0())), "expectation_mismatch")
	})
	t.Run("noncanonical-member-order", func(t *testing.T) {
		first := wireDependencyP[1 : len(wireDependencyP)-1]
		second := `{"id":"` + wireHex(6) + `","kind":"baseline_revision"}`
		causal := refusalCausalWire(wireBaselineReference, "null", "["+second+","+first+"]")
		rejectOrdinaryTransport(t, receiptRefusalBody(t, "conflict", "dependency_unavailable", causal), "noncanonical_body")
	})
	t.Run("unknown-dependency-kind", func(t *testing.T) {
		got, err := RefusalResult(&baseline, nil, []Dependency{{Kind: "unknown", ID: p.ID}}, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		list := swapWire(t, wireDependencyP, `"operation"`, `"unknown"`)
		causal := refusalCausalWire(wireBaselineReference, "null", list)
		rejectOrdinaryTransport(t, receiptRefusalBody(t, "conflict", "dependency_unavailable", causal), "invalid_value")
	})
}

func testReceiptReasonOnly(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		causal := requireRefusalResult(t, nil, nil, nil)
		checkReceiptRefusal(t, "rejected", "unauthorized", causal, receiptEmptyRefusal, "")
	})
	absent := requireReceiptReference(t, wireID(3), AbsentPrior())
	tests := []struct {
		name         string
		expected     *Reference
		observed     *Reference
		dependencies []Dependency
		wire         string
	}{
		{"expected", &absent, nil, nil, refusalCausalWire(wireAbsentReference, "null", "[]")},
		{"observed", nil, &absent, nil, refusalCausalWire("null", wireAbsentReference, "[]")},
		{"dependency", nil, nil, []Dependency{{Kind: "operation", ID: wireID(4)}}, refusalCausalWire("null", "null", wireDependencyP)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			causal := requireRefusalResult(t, test.expected, test.observed, test.dependencies)
			checkReceiptRefusal(t, "rejected", "unauthorized", causal, test.wire, "invalid_value")
		})
	}
}

func TestSyncDReceiptCoordinateBinding(t *testing.T) {
	t.Run("ordinary-known", func(t *testing.T) {
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false)))
		coordinate := ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorOrdinaryBinding(t)), AcceptanceOrdinal: 1}
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(got, coordinate), "")
		foreign := coordinate
		foreign.Issuer.AccountID = "acct-a-b"
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(got, foreign), "expectation_mismatch")
		coordinate.AcceptanceOrdinal = 0
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(got, coordinate), "invalid_value")
		coordinate.AcceptanceOrdinal = 1 << 63
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(got, coordinate), "invalid_value")
	})
	t.Run("ordinary-ordinal", func(t *testing.T) {
		f := receiptFields0(t)
		f.AcceptanceOrdinal = 2
		body := swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"2"`)
		testReceiptOrdinaryVariant(t, f, body)
		requireOrdinaryTransport(t, body, oracleReceiptSignature(wireR0, false))
		got := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		coordinate := ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorOrdinaryBinding(t)), AcceptanceOrdinal: 1}
		requireReceiptVectorCheck(t, CheckReceiptOperation(got, requireReceiptVectorOperation(t, wireE0, binding0())), "")
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(got, coordinate), "expectation_mismatch")
	})
	t.Run("reuse-known", func(t *testing.T) {
		requireReuseTransport(t, wireU0, oracleReceiptSignature(wireU0, true))
		f := reuseFields0(t)
		f.AcceptanceOrdinal = 1
		body := swapWire(t, wireU0, `"acceptance_ordinal":"2"`, `"acceptance_ordinal":"1"`)
		requireReuseConstructor(t, f, body)
		requireReuseTransport(t, body, oracleReceiptSignature(body, true))
		binding := receiptVectorReuseBinding(t)
		coordinate := ExpectedCoordinate{Issuer: receiptVectorIssuer(binding), AcceptanceOrdinal: 2}
		got := verifiedReuseVector(t, parseReuseVector(t, wireU0, oracleReceiptSignature(wireU0, true)))
		requireReceiptVectorCheck(t, CheckReuseCoordinate(got, coordinate), "")
		changed := parseReuseVector(t, body, oracleReceiptSignature(body, true))
		held := assertReceiptVectorVerification(t, verifyReuseVector(changed), coordinate.Issuer, binding, "", 1)
		requireReceiptVectorCheck(t, CheckReuseCoordinate(held, coordinate), "expectation_mismatch")
		coordinate.Issuer.AccountID = "acct-a-b"
		requireReceiptVectorCheck(t, CheckReuseCoordinate(got, coordinate), "expectation_mismatch")
		coordinate.Issuer = receiptVectorIssuer(binding)
		coordinate.Issuer.Issuer.AuthorityStream = "stream-a-b"
		requireReceiptVectorCheck(t, CheckReuseCoordinate(got, coordinate), "expectation_mismatch")
	})
	t.Run("reuse-max-ordinal", func(t *testing.T) {
		f := reuseFields0(t)
		f.AcceptanceOrdinal = 1<<63 - 1
		body := swapWire(t, wireU0, `"acceptance_ordinal":"2"`, `"acceptance_ordinal":"9223372036854775807"`)
		requireReuseConstructor(t, f, body)
		requireReuseTransport(t, body, oracleReceiptSignature(body, true))
		got := verifiedReuseVector(t, parseReuseVector(t, body, oracleReceiptSignature(body, true)))
		coordinate := ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorReuseBinding(t)), AcceptanceOrdinal: 1<<63 - 1}
		requireReceiptVectorCheck(t, CheckReuseCoordinate(got, coordinate), "")
		coordinate.AcceptanceOrdinal = 1 << 63
		requireReceiptVectorCheck(t, CheckReuseCoordinate(got, coordinate), "invalid_value")
	})
	t.Run("wide-account", func(t *testing.T) {
		account := AccountID(strings.Repeat("a", 128))
		edit := func(t *testing.T, raw string) string {
			return swapWire(t, raw, `"account_id":"acct-a"`, `"account_id":"`+string(account)+`"`)
		}
		t.Run("ordinary", func(t *testing.T) {
			f := receiptFields0(t)
			f.Subject.Context.AccountID = account
			binding := receiptVectorBinding(account, f.Issuer, false)
			signed := requireSignedOrdinaryVector(t, edit(t, wireR0), requireReceiptConstructor(t, f, edit(t, wireR0)), binding)
			held := assertReceiptVectorVerification(t, verifyOrdinaryVector(signed), receiptVectorIssuer(binding), binding, "", 1)
			requireReceiptVectorCheck(t, CheckReceiptCoordinate(held, ExpectedCoordinate{Issuer: receiptVectorIssuer(binding), AcceptanceOrdinal: 1}), "")
		})
		t.Run("reuse", func(t *testing.T) {
			f := reuseFields0(t)
			f.Subject.Context.AccountID = account
			binding := receiptVectorBinding(account, f.Issuer, true)
			signed := requireSignedReuseVector(t, edit(t, wireU0), requireReuseConstructor(t, f, edit(t, wireU0)), binding)
			held := assertReceiptVectorVerification(t, verifyReuseVector(signed), receiptVectorIssuer(binding), binding, "", 1)
			requireReceiptVectorCheck(t, CheckReuseCoordinate(held, ExpectedCoordinate{Issuer: receiptVectorIssuer(binding), AcceptanceOrdinal: 2}), "")
		})
	})
	t.Run("malformed-expected-issuer", func(t *testing.T) {
		ordinary := verifiedOrdinaryVector(t, parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false)))
		reuse := verifiedReuseVector(t, parseReuseVector(t, wireU0, oracleReceiptSignature(wireU0, true)))
		for _, test := range []struct {
			name   string
			change func(*ExpectedIssuer)
		}{
			{"empty-account", func(i *ExpectedIssuer) { i.AccountID = "" }},
			{"account-grammar", func(i *ExpectedIssuer) { i.AccountID = "acct a" }},
			{"signing-key-grammar", func(i *ExpectedIssuer) { i.Issuer.SigningKeyID = "?" }},
		} {
			t.Run(test.name, func(t *testing.T) {
				coordinate := ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorOrdinaryBinding(t)), AcceptanceOrdinal: 1}
				test.change(&coordinate.Issuer)
				requireReceiptVectorCheck(t, CheckReceiptCoordinate(ordinary, coordinate), "invalid_identifier")
				coordinate = ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorReuseBinding(t)), AcceptanceOrdinal: 2}
				test.change(&coordinate.Issuer)
				requireReceiptVectorCheck(t, CheckReuseCoordinate(reuse, coordinate), "invalid_identifier")
			})
		}
	})
	t.Run("malformed-ordinal", func(t *testing.T) {
		f := receiptFields0(t)
		f.AcceptanceOrdinal = 0
		gotR, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, gotR, err, "invalid_value")
		rejectOrdinaryTransport(t, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"0"`), "invalid_value")
		rejectOrdinaryTransport(t, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":1`), "invalid_type")

		u := reuseFields0(t)
		u.AcceptanceOrdinal = 0
		gotU, err := NewReuseRefusal(u, codecVectorLimits())
		requireCodecFailure(t, gotU, err, "invalid_value")
		rejectReuseTransport(t, swapWire(t, wireU0, `"acceptance_ordinal":"2"`, `"acceptance_ordinal":"0"`), "invalid_value")
		rejectReuseTransport(t, swapWire(t, wireU0, `"acceptance_ordinal":"2"`, `"acceptance_ordinal":1`), "invalid_type")
	})
}

func testReceiptClosedShapes(t *testing.T) {
	type shape struct {
		name   string
		body   string
		reuse  bool
		parent []string
		keys   []string
	}
	shapes := []shape{
		{"ordinary", wireR0, false, nil,
			[]string{"acceptance_ordinal", "causal_result", "comparison_key_id", "input_commitment", "issuer", "reason", "receipt_version", "record_kind", "result_commitment", "status", "subject"}},
		{"reuse", wireU0, true, nil,
			[]string{"acceptance_ordinal", "causal_result", "comparison_key_id", "conflicting_commitment", "issuer", "original_input_commitment", "reason", "receipt_version", "record_kind", "status", "subject"}},
		{"issuer", wireR0, false, []string{"issuer"}, []string{"issuer_id", "signing_key_id", "authority_stream", "incarnation", "authority_epoch"}},
		{"authority-epoch", wireR0, false, []string{"issuer", "authority_epoch"}, []string{"scope", "epoch"}},
		{"issuer-incarnation", wireR0, false, []string{"issuer", "incarnation"}, []string{"lifecycle_epoch", "restore_marker"}},
		{"subject", wireR0, false, []string{"subject"}, []string{"envelope_version", "schema_version", "protocol_version", "family", "kind", "context"}},
		{"applied", wireR0, false, []string{"causal_result"}, []string{"kind", "object_generation", "operation_id"}},
		{"reuse-causal", wireU0, true, []string{"causal_result"}, []string{"kind"}},
		{"refusal", receiptRefusalBody(t, "rejected", "unauthorized", receiptEmptyRefusal), false, []string{"causal_result"},
			[]string{"dependencies", "expected", "kind", "observed"}},
	}
	for _, test := range shapes {
		reject := rejectOrdinaryTransport
		if test.reuse {
			reject = rejectReuseTransport
		}
		for _, key := range test.keys {
			t.Run(test.name+"/missing/"+key, func(t *testing.T) {
				path := append(append([]string(nil), test.parent...), key)
				reject(t, editWireRequiredMember(t, test.body, path, false), "missing_field")
			})
			if test.name == "refusal" && (key == "expected" || key == "observed") {
				continue
			}
			t.Run(test.name+"/null/"+key, func(t *testing.T) {
				code := ErrorCode("invalid_type")
				if key == "result_commitment" {
					code = "invalid_value" // Null has the right representation for the field.
				}
				path := append(append([]string(nil), test.parent...), key)
				reject(t, editWireRequiredMember(t, test.body, path, true), code)
			})
		}
	}

	for _, test := range []struct {
		name, old, new string
		code           ErrorCode
	}{
		{"unknown-before-missing", `"acceptance_ordinal":"1"`, `"unexpected_key":null`, "unknown_field"},
		{"unknown-before-type", `"acceptance_ordinal":"1"`, `"unknown":null,"acceptance_ordinal":null`, "unknown_field"},
		{"required-before-type", `"acceptance_ordinal":"1","causal_result":` + wireApplied, `"causal_result":null`, "missing_field"},
		{"ordinal-before-causal", `"acceptance_ordinal":"1","causal_result":` + wireApplied, `"acceptance_ordinal":"0","causal_result":null`, "invalid_value"},
		{"receipt-version-decimal", `"receipt_version":1`, `"receipt_version":1.0`, "unsupported_version"},
		{"subject-version-exponent", `"schema_version":1`, `"schema_version":1e0`, "unsupported_version"},
		{"record-kind", `"record_kind":"operation_receipt"`, `"record_kind":"operation_reuse_refusal"`, "invalid_value"},
		{"legacy-key", `"comparison_key_id":"compare-a"`, `"comparison_key_id":"local-capture-v1"`, "legacy_unsupported"},
		{"issuer-id-grammar", `"issuer_id":"issuer-a"`, `"issuer_id":".issuer"`, "invalid_identifier"},
		{"stream-grammar", `"authority_stream":"stream-a"`, `"authority_stream":"stream/invalid"`, "invalid_identifier"},
		{"signing-id-grammar", `"signing_key_id":"sign-a"`, `"signing_key_id":"a b"`, "invalid_identifier"},
		{"applied-kind", `"kind":"preference_revision"`, `"kind":"unknown"`, "invalid_value"},
		{"applied-shape-closed", wireApplied, `{"kind":"preference_revision","object_generation":"` + wireHex(3) + `","operation_id":"` + wireHex(1) + `","revision_id":"` + wireHex(6) + `"}`, "unknown_field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rejectOrdinaryTransport(t, swapWire(t, wireR0, test.old, test.new), test.code)
		})
	}
}

func testReceiptAcceptingFields(t *testing.T) {
	t.Run("ordinal", func(t *testing.T) {
		f := receiptFields0(t)
		f.AcceptanceOrdinal = 1<<63 - 1
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"9223372036854775807"`))
		body := swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"9223372036854775807"`)
		held := verifiedOrdinaryVector(t, parseOrdinaryVector(t, body, oracleReceiptSignature(body, false)))
		coord := ExpectedCoordinate{Issuer: receiptVectorIssuer(receiptVectorOrdinaryBinding(t)), AcceptanceOrdinal: 1<<63 - 1}
		requireReceiptVectorCheck(t, CheckReceiptCoordinate(held, coord), "")
		f.AcceptanceOrdinal++
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"9223372036854775808"`), "invalid_value")
	})
	t.Run("issuer-epochs", func(t *testing.T) {
		f := receiptFields0(t)
		edit := func(epoch string) string {
			issuer := strings.ReplaceAll(wireIssuer0, `"0"`, strconv.Quote(epoch))
			return swapWire(t, wireR0, wireIssuer0, issuer)
		}
		f.Issuer.Incarnation.LifecycleEpoch, f.Issuer.AuthorityEpoch.Epoch = 1<<53-1, 1<<53-1
		testReceiptOrdinaryVariant(t, f, edit("9007199254740991"))
		f.Issuer.Incarnation.LifecycleEpoch++
		f.Issuer.AuthorityEpoch.Epoch++
		got, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, got, err, "invalid_value")
		rejectOrdinaryTransport(t, edit("9007199254740992"), "invalid_value")
	})
	t.Run("labels", func(t *testing.T) {
		for _, test := range []struct {
			name   string
			origin string
			edit   func(*ReceiptFields, string)
		}{
			{"issuer", "issuer-a", func(f *ReceiptFields, s string) { f.Issuer.IssuerID = IssuerID(s) }},
			{"stream", "stream-a", func(f *ReceiptFields, s string) { f.Issuer.AuthorityStream = StreamID(s) }},
			{"signing-key", "sign-a", func(f *ReceiptFields, s string) { f.Issuer.SigningKeyID = SigningKeyID(s) }},
			{"comparison-key", "compare-a", func(f *ReceiptFields, s string) { f.ComparisonKeyID = ComparisonKeyID(s) }},
		} {
			t.Run(test.name, func(t *testing.T) {
				for _, label := range []string{"1", "A_.:-" + strings.Repeat("x", 123)} {
					f := receiptFields0(t)
					test.edit(&f, label)
					testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, strconv.Quote(test.origin), strconv.Quote(label)))
				}
				f := receiptFields0(t)
				wide := strings.Repeat("a", 129)
				test.edit(&f, wide)
				got, err := NewReceipt(f, codecVectorLimits())
				requireCodecFailure(t, got, err, "invalid_identifier")
				rejectOrdinaryTransport(t, swapWire(t, wireR0, strconv.Quote(test.origin), strconv.Quote(wide)), "invalid_identifier")
			})
		}
	})
	t.Run("arbitrary-fixed-id-bits", func(t *testing.T) {
		f := receiptFields0(t)
		f.Subject.Context.OperationID, f.Subject.Context.Actions[0].ActionID = OperationID{}, OperationID{}
		f.CausalResult = AppliedResult(GenerationID{}, OperationID{})
		f.Issuer.Incarnation.RestoreMarker = RestoreMarker{}
		zero := wireHex(0)
		body := strings.NewReplacer(wireHex(1), zero, wireHex(3), zero, wireHex(7), zero).Replace(wireR0)
		testReceiptOrdinaryVariant(t, f, body)
	})
}

type receiptWireFixture struct {
	name  string
	body  string
	reuse bool
}

func receiptWireFixtures() []receiptWireFixture {
	return []receiptWireFixture{{"ordinary", wireR0, false}, {"reuse", wireU0, true}}
}

func (f receiptWireFixture) parseSplit(t *testing.T, body, sig []byte) receiptByteAccessor {
	t.Helper()
	l := codecVectorLimits()
	if f.reuse {
		got, err := ParseSignedReuseRefusal(body, sig, l)
		if err != nil {
			t.Fatal("split parser refused valid reuse fixture")
		}
		return got
	}
	got, err := ParseSignedReceipt(body, sig, l)
	if err != nil {
		t.Fatal("split parser refused valid ordinary fixture")
	}
	return got
}

func (f receiptWireFixture) parseWire(t *testing.T, raw []byte) receiptByteAccessor {
	t.Helper()
	l := codecVectorLimits()
	if f.reuse {
		got, err := ParseReuseWire(raw, l)
		if err != nil {
			t.Fatal("wire parser refused valid reuse fixture")
		}
		return got
	}
	got, err := ParseReceiptWire(raw, l)
	if err != nil {
		t.Fatal("wire parser refused valid ordinary fixture")
	}
	return got
}

func (f receiptWireFixture) rejectSplit(t *testing.T, body string, signature []byte, code ErrorCode) {
	t.Helper()
	l := codecVectorLimits()
	if f.reuse {
		got, err := ParseSignedReuseRefusal([]byte(body), signature, l)
		requireCodecFailure(t, got, err, code)
		return
	}
	got, err := ParseSignedReceipt([]byte(body), signature, l)
	requireCodecFailure(t, got, err, code)
}

func (f receiptWireFixture) rejectWire(t *testing.T, wire string, code ErrorCode) {
	t.Helper()
	l := codecVectorLimits()
	if f.reuse {
		got, err := ParseReuseWire([]byte(wire), l)
		requireCodecFailure(t, got, err, code)
		return
	}
	got, err := ParseReceiptWire([]byte(wire), l)
	requireCodecFailure(t, got, err, code)
}

func TestSyncDReceiptImmutableBytes(t *testing.T) {
	t.Run("separate-slices-r0-u0", testReceiptOwnedSplit)
	t.Run("wire-slice-r0-u0", testReceiptOwnedWire)
	t.Run("copy-field-graphs", testReceiptFieldGraphs)
	t.Run("body-noncanonical", testReceiptNoncanonicalBody)
	t.Run("wire-noncanonical", testReceiptNoncanonicalWire)
	t.Run("split-signature-size", testReceiptSplitSignatureSize)
	t.Run("wire-signature-encoding", testReceiptWireSignatureEncoding)
	t.Run("wire-shape", testReceiptWireShape)
	t.Run("parser-boundary-errors", testReceiptParserBoundaryErrors)
	t.Run("commitment-encoding", testReceiptCommitmentEncoding)
	t.Run("accepted-signature-copy", testReceiptAcceptedSignatureCopy)
	t.Run("zero-accessors", testReceiptZeroAccessors)
}

func mutateReturnedReceiptBytes(got receiptByteAccessor) {
	got.BodyBytes()[0] ^= 1
	got.SignatureBytes()[0] ^= 1
	got.WireBytes()[0] ^= 1
}

func testReceiptOwnedSplit(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			body, signature := []byte(test.body), oracleReceiptSignature(test.body, test.reuse)
			first := test.parseSplit(t, body, signature)
			second := test.parseSplit(t, body, signature)
			body[0] ^= 1
			signature[0] ^= 1
			oracle := oracleReceiptSignature(test.body, test.reuse)
			assertReceiptBytes(t, first, test.body, oracle)
			assertReceiptBytes(t, second, test.body, oracle)
			mutateReturnedReceiptBytes(first)
			assertReceiptBytes(t, first, test.body, oracle)
			assertReceiptBytes(t, second, test.body, oracle)
			assertReceiptSignatureOracle(t, first, test.body, test.reuse)
			assertReceiptSignatureOracle(t, second, test.body, test.reuse)
		})
	}
}

func testReceiptOwnedWire(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			signature := oracleReceiptSignature(test.body, test.reuse)
			raw := []byte(oracleReceiptWire(test.body, signature))
			got := test.parseWire(t, raw)
			for i := range raw {
				raw[i] = 'x'
			}
			mutateReturnedReceiptBytes(got)
			assertReceiptBytes(t, got, test.body, signature)
			assertReceiptSignatureOracle(t, got, test.body, test.reuse)
		})
	}
}

func changeReceiptContext(c *Context) {
	c.Actions[0].ActionID = wireID(22)
	*c.Actor.AgentID = "agent-b"
}

func checkUnchangedReceiptContext(t *testing.T, c Context) {
	t.Helper()
	if len(c.Actions) != 1 || c.Actions[0].ActionID != wireID(1) || c.Actor.AgentID == nil || *c.Actor.AgentID != "agent-a" {
		t.Fatal("receipt claims did not preserve the original action and actor pointer")
	}
}

func testReceiptFieldGraphs(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) {
		f := receiptFields0(t)
		r := requireReceiptConstructor(t, f, wireR0)
		changeReceiptContext(&f.Subject.Context)
		*f.ResultCommitment = Commitment{}
		held := r.open()
		checkUnchangedReceiptContext(t, held.fields.Subject.Context)
		if held.fields.ResultCommitment == nil || held.fields.ResultCommitment.open == nil ||
			held.fields.ResultCommitment.open() != resultR0 || string(held.canonical) != wireR0 {
			t.Fatal("ordinary constructor did not own the result commitment and body")
		}
		requireSignedOrdinaryVector(t, wireR0, r, receiptVectorOrdinaryBinding(t))
		sig := oracleReceiptSignature(wireR0, false)
		got := requireOrdinaryTransport(t, wireR0, sig)
		out := got.Fields()
		changeReceiptContext(&out.Subject.Context)
		*out.ResultCommitment = Commitment{}
		again := got.Fields()
		checkUnchangedReceiptContext(t, again.Subject.Context)
		if again.ResultCommitment == nil || again.ResultCommitment.open == nil || again.ResultCommitment.open() != resultR0 {
			t.Fatal("ordinary Fields returned the retained result commitment pointer")
		}
		assertReceiptBytes(t, got, wireR0, sig)
	})
	t.Run("reuse", func(t *testing.T) {
		f := reuseFields0(t)
		r := requireReuseConstructor(t, f, wireU0)
		changeReceiptContext(&f.Subject.Context)
		held := r.open()
		checkUnchangedReceiptContext(t, held.fields.Subject.Context)
		if string(held.canonical) != wireU0 {
			t.Fatal("reuse constructor did not retain canonical body")
		}
		requireSignedReuseVector(t, wireU0, r, receiptVectorReuseBinding(t))
		sig := oracleReceiptSignature(wireU0, true)
		got := requireReuseTransport(t, wireU0, sig)
		out := got.Fields()
		changeReceiptContext(&out.Subject.Context)
		checkUnchangedReceiptContext(t, got.Fields().Subject.Context)
		assertReceiptBytes(t, got, wireU0, sig)
	})
	t.Run("refusal-slice-and-expected", func(t *testing.T) {
		expected := requireReceiptReference(t, wireID(3), receiptBaselinePrior())
		dependencies := []Dependency{{Kind: "operation", ID: wireID(4)}}
		causal := requireRefusalResult(t, &expected, nil, dependencies)
		expected = requireReceiptReference(t, wireID(3), AbsentPrior())
		dependencies[0].ID = wireID(8)
		raw := refusalCausalWire(wireBaselineReference, "null", wireDependencyP)
		checkReceiptRefusalInput(t, "conflict", "dependency_unavailable", causal, raw, inputE1, "")
	})
	t.Run("both-reference-targets", func(t *testing.T) {
		expected := requireReceiptReference(t, wireID(3), AbsentPrior())
		observed := requireReceiptReference(t, wireID(3), OperationPrior(wireID(4)))
		causal := requireRefusalResult(t, &expected, &observed, nil)
		expected = requireReceiptReference(t, wireID(3), receiptBaselinePrior())
		observed = requireReceiptReference(t, wireID(3), DeletedPrior(wireID(3), wireID(4)))
		raw := refusalCausalWire(wireAbsentReference, wireOperationReference, "[]")
		checkReceiptRefusal(t, "conflict", "expected_version_mismatch", causal, raw, "")
	})
}

func reverseFixtureObject(t *testing.T, raw string) string {
	t.Helper()
	reader := json.NewDecoder(strings.NewReader(raw))
	if opening, err := reader.Token(); err != nil || opening != json.Delim('{') {
		t.Fatal("fixture was not an object")
	}
	var members []string
	for reader.More() {
		key, err := reader.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || reader.Decode(&value) != nil {
			t.Fatal("fixture member could not be read")
		}
		members = append(members, strconv.Quote(name)+":"+string(value))
	}
	for i, j := 0, len(members)-1; i < j; i, j = i+1, j-1 {
		members[i], members[j] = members[j], members[i]
	}
	return "{" + strings.Join(members, ",") + "}"
}

func testReceiptNoncanonicalBody(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			for _, alternate := range []struct{ name, value string }{
				{"leading-space", " " + test.body},
				{"interior-space", strings.Replace(test.body, ":", ": ", 1)},
				{"reversed-keys", reverseFixtureObject(t, test.body)},
				{"escaped-label", swapWire(t, test.body, `"acct-a"`, `"\u0061cct-a"`)},
			} {
				t.Run(alternate.name, func(t *testing.T) {
					sig := oracleReceiptSignature(alternate.value, test.reuse)
					test.rejectSplit(t, alternate.value, sig, "noncanonical_body")
					test.rejectWire(t, oracleReceiptWire(alternate.value, sig), "noncanonical_body")
				})
			}
		})
	}
}

func testReceiptNoncanonicalWire(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			sig := oracleReceiptSignature(test.body, test.reuse)
			encoded := base64.RawURLEncoding.EncodeToString(sig)
			escaped := "\\u00" + strconv.FormatInt(int64(encoded[0]), 16) + encoded[1:]
			raw := oracleReceiptWire(test.body, sig)
			for _, alternate := range []struct{ name, value string }{
				{"swapped-keys", `{"signature":"` + encoded + `","body":` + test.body + "}"},
				{"whitespace", `{"body": ` + raw[len(`{"body":`):]},
				{"signature-escape", swapWire(t, raw, encoded, escaped)},
			} {
				t.Run(alternate.name, func(t *testing.T) {
					test.rejectWire(t, alternate.value, "noncanonical_body")
				})
			}
		})
	}
}

func testReceiptSplitSignatureSize(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			for _, width := range []int{63, 65} {
				t.Run(strconv.Itoa(width), func(t *testing.T) {
					test.rejectSplit(t, test.body, make([]byte, width), "signature_invalid")
					full := oracleReceiptSignature(test.body, test.reuse)
					raw := append(full, 0)[:width]
					if test.reuse {
						parsed, err := ParseSignedReuseRefusal([]byte(test.body), raw, codecVectorLimits())
						requireCodecFailure(t, parsed, err, "signature_invalid")
						binding := receiptVectorReuseBinding(t)
						assertReceiptVectorVerification(t, verifyReuseVector(parsed), receiptVectorIssuer(binding), binding, "invalid_value", 0)
					} else {
						parsed, err := ParseSignedReceipt([]byte(test.body), raw, codecVectorLimits())
						requireCodecFailure(t, parsed, err, "signature_invalid")
						binding := receiptVectorOrdinaryBinding(t)
						assertReceiptVectorVerification(t, verifyOrdinaryVector(parsed), receiptVectorIssuer(binding), binding, "invalid_value", 0)
					}
				})
			}
			// A signature of the declared width is structurally valid even with all bytes zero.
			assertReceiptBytes(t, test.parseSplit(t, []byte(test.body), make([]byte, 64)), test.body, make([]byte, 64))
		})
	}
}

func withNonzeroPadBits(t *testing.T, encoded string) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	index := strings.IndexByte(alphabet, encoded[len(encoded)-1])
	if index < 0 || index == len(alphabet)-1 {
		t.Fatal("fixture last character cannot be widened by one")
	}
	alternate := encoded[:len(encoded)-1] + alphabet[index+1:index+2]
	originalBytes, err := base64.RawURLEncoding.DecodeString(encoded)
	alternateBytes, alternateErr := base64.RawURLEncoding.DecodeString(alternate)
	if err != nil || alternateErr != nil || !bytes.Equal(originalBytes, alternateBytes) {
		t.Fatal("pad-bit spelling did not preserve permissively decoded test bytes")
	}
	return alternate
}

func testReceiptWireSignatureEncoding(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			sig := oracleReceiptSignature(test.body, test.reuse)
			encoded := base64.RawURLEncoding.EncodeToString(sig)
			raw := oracleReceiptWire(test.body, sig)
			for _, alternate := range []struct{ name, value string }{
				{"padded", encoded + "=="},
				{"non-url", "+" + encoded[1:]},
				{"pad-bits", withNonzeroPadBits(t, encoded)},
				{"short", encoded[:85]},
				{"long", encoded + "A"},
			} {
				t.Run(alternate.name, func(t *testing.T) {
					test.rejectWire(t, swapWire(t, raw, encoded, alternate.value), "signature_invalid")
				})
			}
		})
	}
}

func testReceiptWireShape(t *testing.T) {
	for _, test := range receiptWireFixtures() {
		t.Run(test.name, func(t *testing.T) {
			sig := oracleReceiptSignature(test.body, test.reuse)
			encoded := base64.RawURLEncoding.EncodeToString(sig)
			raw := oracleReceiptWire(test.body, sig)
			for _, testCase := range []struct {
				name string
				raw  string
				code ErrorCode
			}{
				{"unknown-third-field", raw[:len(raw)-1] + `,"public_key":null}`, "unknown_field"},
				{"missing-signature", `{"body":` + test.body + `}`, "missing_field"},
				{"missing-body", `{"signature":"` + encoded + `"}`, "missing_field"},
				{"null-body", `{"body":null,"signature":"` + encoded + `"}`, "invalid_type"},
				{"numeric-signature", `{"body":` + test.body + `,"signature":1}`, "invalid_type"},
				{"duplicate-signature", raw[:len(raw)-1] + `,"signature":"` + encoded + `"}`, "duplicate_field"},
			} {
				t.Run(testCase.name, func(t *testing.T) { test.rejectWire(t, testCase.raw, testCase.code) })
			}
		})
	}
}

func testReceiptParserBoundaryErrors(t *testing.T) {
	limits := codecVectorLimits()
	for _, test := range []struct {
		name, body          string
		splitCode, wireCode ErrorCode
	}{
		{"trailing-sibling", wireR0 + `,"extra":null`, "invalid_json", "unknown_field"},
		// The wrapper's comma is one more byte in the unterminated string.
		{"truncated-body", `{"subject":"` + strings.Repeat("a", limits.MaxStringBytes), "invalid_json", "string_limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sig := oracleReceiptSignature(test.body, false)
			split, err := ParseSignedReceipt([]byte(test.body), sig, limits)
			requireCodecFailure(t, split, err, test.splitCode)
			wire, err := ParseReceiptWire([]byte(oracleReceiptWire(test.body, sig)), limits)
			requireCodecFailure(t, wire, err, test.wireCode)
		})
	}
}

func testReceiptCommitmentEncoding(t *testing.T) {
	encoded := receiptAssertionText(inputR0)
	for _, alternate := range []struct{ name, value string }{
		{"padded", encoded + "="},
		{"short", encoded[:42]},
		{"non-url", "/" + encoded[1:]},
		{"pad-bits", withNonzeroPadBits(t, encoded)},
	} {
		t.Run(alternate.name, func(t *testing.T) {
			rejectOrdinaryTransport(t, swapWire(t, wireR0, encoded, alternate.value), "invalid_value")
			rejectReuseTransport(t, swapWire(t, wireU0, encoded, alternate.value), "invalid_value")
		})
	}
	t.Run("all-zero-assertion", func(t *testing.T) {
		zero := [32]byte{}
		f := receiptFields0(t)
		f.InputCommitment = receiptAssertion(t, zero)
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, encoded, receiptAssertionText(zero)))
	})
}

func testReceiptZeroAccessors(t *testing.T) {
	r, u := SignedReceipt{}, SignedReuseRefusal{}
	for _, got := range []receiptByteAccessor{r, u} {
		if got.BodyBytes() != nil || got.SignatureBytes() != nil || got.WireBytes() != nil {
			t.Fatal("zero signed wrapper returned non-nil byte data")
		}
	}
	if !reflect.DeepEqual(r.Fields(), ReceiptFields{}) || !reflect.DeepEqual(u.Fields(), ReuseFields{}) {
		t.Fatal("zero signed wrapper returned nonzero claims")
	}
	ordinaryBinding, reuseBinding := receiptVectorOrdinaryBinding(t), receiptVectorReuseBinding(t)
	ordinaryIssuer, reuseIssuer := receiptVectorIssuer(ordinaryBinding), receiptVectorIssuer(reuseBinding)
	assertReceiptVectorVerification(t, verifyOrdinaryVector(r), ordinaryIssuer, ordinaryBinding, "invalid_value", 0)
	assertReceiptVectorVerification(t, verifyReuseVector(u), reuseIssuer, reuseBinding, "invalid_value", 0)
	ordinaryOperation := requireReceiptVectorOperation(t, wireE0, binding0())
	reuseOperation := requireReceiptVectorOperation(t, wireE0Dark, binding0())
	validR := verifiedOrdinaryVector(t, parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false)))
	validU := verifiedReuseVector(t, parseReuseVector(t, wireU0, oracleReceiptSignature(wireU0, true)))
	expectedSubject, result, original := receiptVectorSubject(t), receiptAssertion(t, resultR0), receiptAssertion(t, inputR0)
	// Every check takes only a verified value of its own kind: with all other
	// arguments matching, the zero value and a value verified as the other kind
	// are refused.
	for _, test := range []struct {
		name  string
		reuse bool
		check func(HistoricalSignature) error
	}{
		{"receipt-operation", false, func(h HistoricalSignature) error { return CheckReceiptOperation(h, ordinaryOperation) }},
		{"receipt-subject", false, func(h HistoricalSignature) error { return CheckReceiptSubject(h, expectedSubject) }},
		{"receipt-result", false, func(h HistoricalSignature) error { return CheckReceiptResult(h, result) }},
		{"receipt-outcome", false, func(h HistoricalSignature) error { return CheckReceiptOutcome(h, "accepted", "applied") }},
		{"receipt-coordinate", false, func(h HistoricalSignature) error {
			return CheckReceiptCoordinate(h, ExpectedCoordinate{Issuer: ordinaryIssuer, AcceptanceOrdinal: 1})
		}},
		{"reuse-operation", true, func(h HistoricalSignature) error {
			return CheckReuseOperation(h, reuseOperation, original, "compare-a")
		}},
		{"reuse-coordinate", true, func(h HistoricalSignature) error {
			return CheckReuseCoordinate(h, ExpectedCoordinate{Issuer: reuseIssuer, AcceptanceOrdinal: 2})
		}},
	} {
		t.Run("verified-only/"+test.name, func(t *testing.T) {
			own, other := validR, validU
			if test.reuse {
				own, other = validU, validR
			}
			requireReceiptVectorCheck(t, test.check(own), "")
			requireReceiptVectorCheck(t, test.check(HistoricalSignature{}), "invalid_value")
			requireReceiptVectorCheck(t, test.check(other), "invalid_value")
		})
	}
	requireReceiptVectorCheck(t, CheckReceiptOperation(validR, ExpectedOperation{}), "invalid_value")
	requireReceiptVectorCheck(t, CheckReceiptResult(validR, Commitment{}), "invalid_value")
	requireReceiptVectorCheck(t, CheckReuseOperation(validU, ExpectedOperation{}, receiptAssertion(t, inputR0), "compare-a"), "invalid_value")
	requireReceiptVectorCheck(t, CheckReuseOperation(validU, reuseOperation, Commitment{}, "compare-a"), "invalid_value")
	subject := receiptVectorSubject(t)
	subject.Input = Commitment{}
	requireReceiptVectorCheck(t, CheckReceiptSubject(validR, subject), "invalid_value")
}

func TestSyncDReuseRefusalVectors(t *testing.T) {
	t.Run("oracle-and-check", func(t *testing.T) {
		rSig := oracleReceiptSignature(wireR0, false)
		r := requireOrdinaryTransport(t, wireR0, rSig)
		ordinaryBinding := receiptVectorOrdinaryBinding(t)
		assertReceiptVectorVerification(t, verifyOrdinaryVector(r), receiptVectorIssuer(ordinaryBinding), ordinaryBinding, "", 1)
		requireReuseConstructor(t, reuseFields0(t), wireU0)
		u := requireReuseTransport(t, wireU0, oracleReceiptSignature(wireU0, true))
		assertReceiptSignatureOracle(t, u, wireU0, true)
		uRecord := requireReuseConstructor(t, reuseFields0(t), wireU0)
		reuseBinding := receiptVectorReuseBinding(t)
		signed := requireSignedReuseVector(t, wireU0, uRecord, reuseBinding)
		historical := assertReceiptVectorVerification(t, verifyReuseVector(signed), receiptVectorIssuer(reuseBinding), reuseBinding, "", 1)
		verified := historical.open()
		if verified.binding != reuseBinding || verified.ordinary.open != nil {
			t.Fatal("historical reuse verification retained a different binding or record kind")
		}
		assertReceiptBytes(t, verified.reuse, wireU0, oracleReceiptSignature(wireU0, true))
		requireReceiptVectorCheck(t, CheckReuseOperation(historical, requireReceiptVectorOperation(t, wireE0Dark, binding0()), receiptAssertion(t, inputR0), "compare-a"), "")
		assertReceiptBytes(t, r, wireR0, rSig)
		assertReceiptSignatureOracle(t, r, wireR0, false)
		assertReceiptVectorVerification(t, verifyOrdinaryVector(r), receiptVectorIssuer(ordinaryBinding), ordinaryBinding, "", 1)
	})
	t.Run("separate-domain", func(t *testing.T) {
		sig := ed25519.Sign(oracleReceiptSigningKey(true), oracleReceiptMessage(oracleReceiptDomain, wireU0))
		requireReuseTransport(t, wireU0, sig)
		binding := receiptVectorReuseBinding(t)
		assertReceiptVectorVerification(t, verifyReuseVector(parseReuseVector(t, wireU0, sig)), receiptVectorIssuer(binding), binding, "signature_invalid", 1)
		t.Run("wrong-role-signature", testReceiptWrongRoleSignature)
	})
	t.Run("separate-injected-signer", testReceiptSeparateSigner)
	t.Run("wrong-role-body", func(t *testing.T) {
		f := receiptFields0(t)
		f.Status, f.Reason, f.ResultCommitment = "conflict", "operation_id_reuse", nil
		f.CausalResult = requireRefusalResult(t, nil, nil, nil)
		r, err := NewReceipt(f, codecVectorLimits())
		requireCodecFailure(t, r, err, "invalid_value")
		rejectOrdinaryTransport(t, wireU0, "unknown_field")
		rejectReuseTransport(t, wireR0, "unknown_field")
	})
	t.Run("same-commitments", func(t *testing.T) {
		f := reuseFields0(t)
		f.ConflictingCommitment = receiptAssertion(t, inputR0)
		u, err := NewReuseRefusal(f, codecVectorLimits())
		requireCodecFailure(t, u, err, "invalid_value")
		rejectReuseTransport(t, swapWire(t, wireU0, receiptAssertionText(inputU0), receiptAssertionText(inputR0)), "invalid_value")
	})
	t.Run("expected-reuse-fields", testReceiptExpectedReuse)
	t.Run("causal-singleton", func(t *testing.T) {
		f := reuseFields0(t)
		f.CausalResult = ReuseCausalResult{}
		u, err := NewReuseRefusal(f, codecVectorLimits())
		requireCodecFailure(t, u, err, "invalid_value")
		rejectReuseTransport(t, swapWire(t, wireU0, `{"kind":"operation_id_reuse"}`, `{"kind":"refusal"}`), "invalid_value")
	})
	t.Run("closed-typed-and-wire-fields", testReuseClosedFields)
	t.Run("bad-sign-provider", testReceiptBadSigner)
	t.Run("bad-signature", testReceiptSigningInvalidSignature)
	t.Run("preflight-before-sign", testReceiptSigningPreflight)
	t.Run("provider-panic", testReceiptProviderPanic)
}

func testReuseClosedFields(t *testing.T) {
	for _, test := range []struct {
		name, old, new string
		edit           func(*ReuseFields)
		code           ErrorCode
	}{
		{"status", `"status":"conflict"`, `"status":"rejected"`, func(f *ReuseFields) { f.Status = "rejected" }, "invalid_value"},
		{"reason", `"reason":"operation_id_reuse"`, `"reason":"identity_collision"`, func(f *ReuseFields) { f.Reason = "identity_collision" }, "invalid_value"},
		{"record-kind", `"record_kind":"operation_reuse_refusal"`, `"record_kind":"operation_receipt"`, func(f *ReuseFields) { f.RecordKind = "operation_receipt" }, "invalid_value"},
		{"version", `"receipt_version":1`, `"receipt_version":2`, func(f *ReuseFields) { f.ReceiptVersion = 2 }, "unsupported_version"},
		{"comparison-key", `"comparison_key_id":"compare-a"`, `"comparison_key_id":"local-capture-v1"`, func(f *ReuseFields) { f.ComparisonKeyID = "local-capture-v1" }, "legacy_unsupported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := reuseFields0(t)
			test.edit(&f)
			u, err := NewReuseRefusal(f, codecVectorLimits())
			requireCodecFailure(t, u, err, test.code)
			rejectReuseTransport(t, swapWire(t, wireU0, test.old, test.new), test.code)
		})
	}
	t.Run("zero-commitments", func(t *testing.T) {
		for _, edit := range []func(*ReuseFields){
			func(f *ReuseFields) { f.OriginalInputCommitment = Commitment{} },
			func(f *ReuseFields) { f.ConflictingCommitment = Commitment{} },
		} {
			f := reuseFields0(t)
			edit(&f)
			u, err := NewReuseRefusal(f, codecVectorLimits())
			requireCodecFailure(t, u, err, "invalid_value")
		}
	})
	t.Run("different-in-last-byte", func(t *testing.T) {
		last := inputR0
		last[len(last)-1] ^= 1
		f := reuseFields0(t)
		f.ConflictingCommitment = receiptAssertion(t, last)
		body := swapWire(t, wireU0, receiptAssertionText(inputU0), receiptAssertionText(last))
		requireReuseConstructor(t, f, body)
		requireReuseTransport(t, body, oracleReceiptSignature(body, true))
	})
}

func TestSyncDReceiptValueFree(t *testing.T) {
	t.Run("body-payload-excluded", testReceiptPayloadExcluded)
	t.Run("format-every-aggregate", testReceiptFixedFormats)
	t.Run("closed-code", testReceiptClosedCodes)
}

func testReceiptPayloadExcluded(t *testing.T) {
	const (
		oldTheme = `"theme":"auto"`
		newTheme = `"theme":"payload_probe_7"`
	)
	binding := binding0()
	probeEnvelope := swapWire(t, wireE0, oldTheme, newTheme)
	probeResult := swapWire(t, scopeResultWire(), oldTheme, newTheme)
	probeInput := oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding, probeEnvelope))
	probeResultAssertion := oracleMAC(hmacKey0, oracleFrame("witself.sync.preference-result.v1", binding, probeResult))

	ordinary := receiptFields0(t)
	ordinary.InputCommitment = receiptAssertion(t, probeInput)
	result := receiptAssertion(t, probeResultAssertion)
	ordinary.ResultCommitment = &result
	body := swapWire(t, wireR0, receiptAssertionText(inputR0), receiptAssertionText(probeInput))
	body = swapWire(t, body, receiptAssertionText(resultR0), receiptAssertionText(probeResultAssertion))
	requireReceiptConstructor(t, ordinary, body)
	got := requireOrdinaryTransport(t, body, oracleReceiptSignature(body, false))
	signed := requireSignedOrdinaryVector(t, body, requireReceiptConstructor(t, ordinary, body), receiptVectorOrdinaryBinding(t))

	reuse := reuseFields0(t)
	reuse.OriginalInputCommitment = ordinary.InputCommitment
	reuseBody := swapWire(t, wireU0, receiptAssertionText(inputR0), receiptAssertionText(probeInput))
	requireReuseConstructor(t, reuse, reuseBody)
	gotReuse := requireReuseTransport(t, reuseBody, oracleReceiptSignature(reuseBody, true))
	signedReuse := requireSignedReuseVector(t, reuseBody, requireReuseConstructor(t, reuse, reuseBody), receiptVectorReuseBinding(t))

	for _, record := range [][]byte{got.BodyBytes(), gotReuse.BodyBytes()} {
		for _, absent := range []string{"payload_probe_7", `"theme"`, `"document"`} {
			if bytes.Contains(record, []byte(absent)) {
				t.Fatal("record body includes a preference payload value or field")
			}
		}
	}
	for _, record := range [][]byte{signed.BodyBytes(), signedReuse.BodyBytes()} {
		for _, absent := range []string{"payload_probe_7", `"theme"`, `"document"`} {
			if bytes.Contains(record, []byte(absent)) {
				t.Fatal("signed body includes a preference payload value or field")
			}
		}
	}
}

func testReceiptFixedFormats(t *testing.T) {
	limits := codecVectorLimits()
	f, u := receiptFields0(t), reuseFields0(t)
	r := requireReceiptConstructor(t, f, wireR0)
	refusal := requireReuseConstructor(t, u, wireU0)
	signed := requireOrdinaryTransport(t, wireR0, oracleReceiptSignature(wireR0, false))
	signedReuse := requireReuseTransport(t, wireU0, oracleReceiptSignature(wireU0, true))
	ref := requireReceiptReference(t, wireID(3), OperationPrior(wireID(4)))
	prior := BaselinePrior(BaselineEvidence{CaptureEpoch: 1, SnapshotID: wireID(5), RevisionID: wireID(6)})
	causal := requireRefusalResult(t, &ref, nil, []Dependency{{Kind: "operation", ID: wireID(4)}})
	envelope := requireWire(t, wireE0, wireE0)
	computed := requireInputOracle(t, envelope, binding0(), hmacKey0, wireE0)
	ef := envelope.Fields()
	decimal, err := ParseDecimal("12.3400", limits)
	if err != nil {
		t.Fatal("decimal formatting fixture was refused")
	}
	alias, err := LegacyBaselineAliasFromBytes([]byte("receipt-format-alias-probe-test!"))
	if err != nil {
		t.Fatal("baseline alias formatting fixture was refused")
	}
	values := []any{
		f.Subject, f.Issuer, f.Issuer.AuthorityEpoch, f, u, f.CausalResult, causal, ref, u.CausalResult,
		r, refusal, signed, signedReuse, signed.open().signature,
		limits, decimal, parseVectorValue(t, `{"marker":"formatting-probe"}`, limits), ef.Context.Actions[0].OccurredAt,
		f.InputCommitment, alias, envelope, ef, ef.Context, ef.Context.Incarnation, ef.Context.Origin, ef.Context.Actor,
		ef.Context.Actions[0], ef.Payload, ef.Payload.Document, ef.Basis, Dependency{Kind: "operation", ID: wireID(4)},
		prior.open().baseline, prior, binding0(), computed, PreferenceResult{Context: ef.Context, Payload: ef.Payload},
	}
	historicalBinding := receiptVectorOrdinaryBinding(t)
	issuer := receiptVectorIssuer(historicalBinding)
	historical := assertReceiptVectorVerification(t, verifyOrdinaryVector(signed), issuer, historicalBinding, "", 1)
	values = append(values, historicalBinding, issuer, historical, requireReceiptVectorOperation(t, wireE0, binding0()),
		receiptVectorSubject(t), ExpectedCoordinate{Issuer: issuer, AcceptanceOrdinal: 1})
	for _, value := range values {
		typ := reflect.TypeOf(value)
		t.Run(typ.Name(), func(t *testing.T) {
			pointer := reflect.New(typ)
			pointer.Elem().Set(reflect.ValueOf(value))
			for _, operand := range []any{value, pointer.Interface()} {
				assertReceiptFixedFormat(t, operand, typ.Name())
			}
		})
	}
}

func assertReceiptFixedFormat(t *testing.T, operand any, want string) {
	t.Helper()
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%020.3v"} {
		if fmt.Sprintf(format, operand) != want {
			t.Fatalf("%s did not return fixed text for %q", want, format)
		}
	}
	named, ok := operand.(interface {
		String() string
		GoString() string
	})
	if !ok || named.String() != want || named.GoString() != want {
		t.Fatalf("%s did not return fixed text from both string methods", want)
	}
}

func testReceiptClosedCodes(t *testing.T) {
	limits := codecVectorLimits()
	parsed, parseErr := ParseTypedJSON([]byte("receipt-malformed-probe"), limits)
	requireCodecFailure(t, parsed, parseErr, "invalid_json")
	assertReceiptFixedFormat(t, parseErr, "invalid_json")

	f := receiptFields0(t)
	f.Status = "receipt-outcome-probe"
	receipt, receiptErr := NewReceipt(f, limits)
	requireCodecFailure(t, receipt, receiptErr, "invalid_value")
	assertReceiptFixedFormat(t, receiptErr, "invalid_value")

	envelope := requireWire(t, wireE0, wireE0)
	probe := errors.New("comparison-provider-receipt-probe")
	value, compareErr := ComputeInput(envelope, binding0(), hmacSHA256(func([]byte) ([32]byte, error) {
		return [32]byte{}, probe
	}), limits)
	requireCodecFailure(t, value, compareErr, "comparison_unavailable")
	assertReceiptFixedFormat(t, compareErr, "comparison_unavailable")
	assertNoProviderError(t, compareErr, probe)
	if errors.Unwrap(compareErr) != nil {
		t.Fatal("closed comparison error wraps another error")
	}
	binding := receiptVectorOrdinaryBinding(t)
	valid := requireReceiptConstructor(t, receiptFields0(t), wireR0)
	gotSigned, signErr := SignReceipt(valid, binding, receiptVectorSigner(func([]byte) ([]byte, error) {
		return nil, probe
	}), limits)
	requireCodecFailure(t, gotSigned, signErr, "signing_unavailable")
	assertReceiptFixedFormat(t, signErr, "signing_unavailable")
	assertNoProviderError(t, signErr, probe)
	signed := parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false))
	gotHistorical, trustErr := VerifyReceiptSignature(t.Context(), signed, receiptVectorIssuer(binding), receiptVectorTrust(func(context.Context, ExpectedIssuer) (HistoricalKeyBinding, error) {
		return HistoricalKeyBinding{}, probe
	}))
	requireCodecFailure(t, gotHistorical, trustErr, "trust_unavailable")
	assertReceiptFixedFormat(t, trustErr, "trust_unavailable")
	assertNoProviderError(t, trustErr, probe)
	if errors.Unwrap(signErr) != nil || errors.Unwrap(trustErr) != nil {
		t.Fatal("closed signing or trust error wraps another error")
	}
	for _, err := range []CodecError{{}, {codecCode(255)}} {
		if err.Code() != "invalid_value" || err.Error() != "invalid_value" {
			t.Fatal("invalid code did not reduce to the closed default")
		}
		assertReceiptFixedFormat(t, err, "invalid_value")
	}
}

type receiptVectorSigner func([]byte) ([]byte, error)

func (sign receiptVectorSigner) Sign(message []byte) ([]byte, error) {
	return sign(message)
}

type receiptVectorTrust func(context.Context, ExpectedIssuer) (HistoricalKeyBinding, error)

func (trust receiptVectorTrust) HistoricalKey(ctx context.Context, issuer ExpectedIssuer) (HistoricalKeyBinding, error) {
	return trust(ctx, issuer)
}

func receiptVectorBinding(account AccountID, issuer Issuer, reuse bool) HistoricalKeyBinding {
	public := oracleReceiptSigningKey(reuse).Public().(ed25519.PublicKey)
	return HistoricalKeyBinding{AccountID: account, Issuer: issuer, PublicKey: [32]byte(public)}
}

func receiptVectorIssuer(binding HistoricalKeyBinding) ExpectedIssuer {
	return ExpectedIssuer{AccountID: binding.AccountID, Issuer: binding.Issuer}
}

func receiptVectorOrdinaryBinding(t testing.TB) HistoricalKeyBinding {
	return receiptVectorBinding("acct-a", receiptFields0(t).Issuer, false)
}

func receiptVectorReuseBinding(t testing.TB) HistoricalKeyBinding {
	return receiptVectorBinding("acct-a", reuseFields0(t).Issuer, true)
}

func requireReceiptVectorOperation(t *testing.T, rawEnvelope string, binding ComparisonBinding) ExpectedOperation {
	t.Helper()
	e := requireWire(t, rawEnvelope, rawEnvelope)
	computed := requireInputOracle(t, e, binding, hmacKey0, rawEnvelope)
	want, err := ExpectOperation(e, computed)
	if err != nil || reflect.ValueOf(want).IsZero() {
		t.Fatal("independently checked comparison did not bind the retained envelope")
	}
	return want
}

func receiptVectorSubject(t *testing.T) ExpectedReceiptSubject {
	t.Helper()
	f := receiptFields0(t)
	return ExpectedReceiptSubject{Subject: f.Subject, KeyID: "compare-a", Input: receiptAssertion(t, inputR0)}
}

func requireReceiptVectorCheck(t *testing.T, err error, code ErrorCode) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatal("independent expectation did not match")
		}
		return
	}
	requireCodecFailure(t, struct{}{}, err, code)
}

func requireReceiptVectorSigner(t *testing.T, key ed25519.PrivateKey) ReceiptSigner {
	t.Helper()
	provider, err := NewEd25519Signer(key)
	if err != nil || provider == nil {
		t.Fatal("valid expanded Ed25519 key did not construct a signer")
	}
	return provider
}

func requireSignedOrdinaryVector(t *testing.T, body string, record Receipt, binding HistoricalKeyBinding) SignedReceipt {
	t.Helper()
	provider := requireReceiptVectorSigner(t, oracleReceiptSigningKey(false))
	got, err := SignReceipt(record, binding, provider, codecVectorLimits())
	if err != nil {
		t.Fatal("ordinary signing refused a valid body and binding")
	}
	assertReceiptBytes(t, got, body, oracleReceiptSignature(body, false))
	assertReceiptSignatureOracle(t, got, body, false)
	return got
}

func requireSignedReuseVector(t *testing.T, body string, record ReuseRefusal, binding HistoricalKeyBinding) SignedReuseRefusal {
	t.Helper()
	provider := requireReceiptVectorSigner(t, oracleReceiptSigningKey(true))
	got, err := SignReuseRefusal(record, binding, provider, codecVectorLimits())
	if err != nil {
		var failure CodecError
		if errors.As(err, &failure) {
			t.Fatalf("reuse signing refused a valid body and binding with %s", failure.Code())
		}
		t.Fatal("reuse signing refused a valid body and binding")
	}
	assertReceiptBytes(t, got, body, oracleReceiptSignature(body, true))
	assertReceiptSignatureOracle(t, got, body, true)
	return got
}

type receiptVectorVerify func(context.Context, ExpectedIssuer, ReceiptTrustVerifier) (HistoricalSignature, error)

func verifyOrdinaryVector(got SignedReceipt) receiptVectorVerify {
	return func(ctx context.Context, expected ExpectedIssuer, trust ReceiptTrustVerifier) (HistoricalSignature, error) {
		return VerifyReceiptSignature(ctx, got, expected, trust)
	}
}

func verifyReuseVector(got SignedReuseRefusal) receiptVectorVerify {
	return func(ctx context.Context, expected ExpectedIssuer, trust ReceiptTrustVerifier) (HistoricalSignature, error) {
		return VerifyReuseSignature(ctx, got, expected, trust)
	}
}

func assertReceiptVectorVerification(t *testing.T, verify receiptVectorVerify, expected ExpectedIssuer, binding HistoricalKeyBinding, code ErrorCode, wantCalls int) HistoricalSignature {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	provider := receiptVectorTrust(func(gotCtx context.Context, got ExpectedIssuer) (HistoricalKeyBinding, error) {
		calls++
		if gotCtx != ctx || got != expected {
			t.Fatal("trust received a different context or independently selected issuer")
		}
		return binding, nil
	})
	result, err := verify(ctx, expected, provider)
	if calls != wantCalls {
		t.Fatalf("trust calls = %d, want %d", calls, wantCalls)
	}
	if code != "" {
		requireCodecFailure(t, result, err, code)
		return result
	}
	if err != nil || reflect.ValueOf(result).IsZero() {
		t.Fatal("valid known historical signature was refused")
	}
	return result
}

// verifiedOrdinaryVector verifies an oracle-signed receipt under the oracle key
// at its own coordinates: the expectation checks take only a verified value.
func verifiedOrdinaryVector(t *testing.T, got SignedReceipt) HistoricalSignature {
	t.Helper()
	f := got.Fields()
	binding := receiptVectorBinding(f.Subject.Context.AccountID, f.Issuer, false)
	return assertReceiptVectorVerification(t, verifyOrdinaryVector(got), receiptVectorIssuer(binding), binding, "", 1)
}

// verifiedReuseVector verifies an oracle-signed reuse refusal in the same way.
func verifiedReuseVector(t *testing.T, got SignedReuseRefusal) HistoricalSignature {
	t.Helper()
	f := got.Fields()
	binding := receiptVectorBinding(f.Subject.Context.AccountID, f.Issuer, true)
	return assertReceiptVectorVerification(t, verifyReuseVector(got), receiptVectorIssuer(binding), binding, "", 1)
}

func parseOrdinaryVector(t *testing.T, body string, signature []byte) SignedReceipt {
	t.Helper()
	got, err := ParseSignedReceipt([]byte(body), signature, codecVectorLimits())
	if err != nil {
		t.Fatal("fixture did not reach ordinary signature checks")
	}
	return got
}

func parseReuseVector(t *testing.T, body string, signature []byte) SignedReuseRefusal {
	t.Helper()
	got, err := ParseSignedReuseRefusal([]byte(body), signature, codecVectorLimits())
	if err != nil {
		t.Fatal("fixture did not reach reuse signature checks")
	}
	return got
}

func assertReceiptVectorSubjectMismatch(t *testing.T, body string) SignedReceipt {
	t.Helper()
	got := parseOrdinaryVector(t, body, oracleReceiptSignature(body, false))
	held := verifiedOrdinaryVector(t, got)
	requireReceiptVectorCheck(t, CheckReceiptOperation(held, requireReceiptVectorOperation(t, wireE0, binding0())), "expectation_mismatch")
	requireReceiptVectorCheck(t, CheckReceiptSubject(held, receiptVectorSubject(t)), "expectation_mismatch")
	return got
}

func testReceiptWrongPublicKey(t *testing.T) {
	ordinary := parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false))
	binding := receiptVectorBinding("acct-a", receiptFields0(t).Issuer, true)
	assertReceiptVectorVerification(t, verifyOrdinaryVector(ordinary), receiptVectorIssuer(binding), binding, "signature_invalid", 1)
}

func testReceiptSignatureBindsFields(t *testing.T) {
	// The other independently signed variants also reject the unchanged R0
	// signature. These two isolate the fields named in the framing mutation.
	t.Run("stream", func(t *testing.T) {
		f := receiptFields0(t)
		f.Issuer.AuthorityStream = "stream-a-b"
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, `"stream-a"`, `"stream-a-b"`))
	})
	t.Run("ordinal", func(t *testing.T) {
		f := receiptFields0(t)
		f.AcceptanceOrdinal = 2
		testReceiptOrdinaryVariant(t, f, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"2"`))
	})
}

func testReceiptWrongRoleSignature(t *testing.T) {
	ordinarySignature := oracleReceiptSignature(wireR0, false)
	foreign := parseReuseVector(t, wireU0, ordinarySignature)
	// Select the public key that really signed the ordinary record. This keeps
	// the wrong record/domain as the only reason mathematical verification fails.
	binding := receiptVectorBinding("acct-a", reuseFields0(t).Issuer, false)
	assertReceiptVectorVerification(t, verifyReuseVector(foreign), receiptVectorIssuer(binding), binding, "signature_invalid", 1)
}

type receiptVectorSigningCall func(HistoricalKeyBinding, ReceiptSigner, Limits) (receiptByteAccessor, error)

type receiptVectorSigningPath struct {
	body, domain string
	reuse        bool
	binding      HistoricalKeyBinding
	sign, zero   receiptVectorSigningCall
}

func eachReceiptVectorSigningPath(t *testing.T, run func(*testing.T, receiptVectorSigningPath)) {
	t.Helper()
	t.Run("ordinary", func(t *testing.T) {
		bind := func(r Receipt) receiptVectorSigningCall {
			return func(binding HistoricalKeyBinding, signer ReceiptSigner, limits Limits) (receiptByteAccessor, error) {
				return SignReceipt(r, binding, signer, limits)
			}
		}
		path := receiptVectorSigningPath{
			body: wireR0, domain: oracleReceiptDomain, binding: receiptVectorOrdinaryBinding(t),
			sign: bind(requireReceiptConstructor(t, receiptFields0(t), wireR0)), zero: bind(Receipt{}),
		}
		run(t, path)
	})
	t.Run("reuse", func(t *testing.T) {
		bind := func(r ReuseRefusal) receiptVectorSigningCall {
			return func(binding HistoricalKeyBinding, signer ReceiptSigner, limits Limits) (receiptByteAccessor, error) {
				return SignReuseRefusal(r, binding, signer, limits)
			}
		}
		path := receiptVectorSigningPath{
			body: wireU0, domain: oracleReuseDomain, reuse: true, binding: receiptVectorReuseBinding(t),
			sign: bind(requireReuseConstructor(t, reuseFields0(t), wireU0)), zero: bind(ReuseRefusal{}),
		}
		run(t, path)
	})
}

func requireReceiptSigningFailure(t *testing.T, got receiptByteAccessor, err error, want ErrorCode) {
	t.Helper()
	requireReceiptVectorCheck(t, err, want)
	if got == nil || !reflect.ValueOf(got).IsZero() {
		t.Fatal("signing failure did not return the zero record")
	}
}

func testReceiptAcceptedSignatureCopy(t *testing.T) {
	eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
		want := oracleReceiptSignature(path.body, path.reuse)
		frame := oracleReceiptMessage(path.domain, path.body)
		t.Run("sign-original", func(t *testing.T) {
			var retainedMessage, retainedSignature []byte
			calls := 0
			provider := receiptVectorSigner(func(message []byte) ([]byte, error) {
				calls++
				if !bytes.Equal(message, frame) {
					t.Fatal("signer did not receive the exact independent message")
				}
				retainedMessage = message
				retainedSignature = ed25519.Sign(oracleReceiptSigningKey(path.reuse), message)
				message[0] ^= 1
				return retainedSignature, nil
			})
			got, err := path.sign(path.binding, provider, codecVectorLimits())
			if calls != 1 || err != nil {
				t.Fatal("signature over original bytes failed after mutation of the throwaway argument")
			}
			clear(retainedMessage)
			clear(retainedSignature)
			assertReceiptBytes(t, got, path.body, want)
		})
		t.Run("sign-mutated", func(t *testing.T) {
			calls := 0
			provider := receiptVectorSigner(func(message []byte) ([]byte, error) {
				calls++
				if !bytes.Equal(message, frame) {
					t.Fatal("signer did not receive the exact independent message")
				}
				message[len(message)-1] ^= 1
				return ed25519.Sign(oracleReceiptSigningKey(path.reuse), message), nil
			})
			got, err := path.sign(path.binding, provider, codecVectorLimits())
			if calls != 1 {
				t.Fatal("signer must be invoked once for a shape-valid record")
			}
			requireReceiptSigningFailure(t, got, err, "signature_invalid")
		})
	})
}

func testReceiptSeparateSigner(t *testing.T) {
	record := requireReuseConstructor(t, reuseFields0(t), wireU0)
	binding := receiptVectorReuseBinding(t)
	frame := oracleReceiptMessage(oracleReuseDomain, wireU0)
	for _, wrong := range []bool{false, true} {
		name := "reuse"
		if wrong {
			name = "ordinary"
		}
		t.Run(name, func(t *testing.T) {
			key := oracleReceiptSigningKey(!wrong)
			calls := 0
			provider := receiptVectorSigner(func(message []byte) ([]byte, error) {
				calls++
				if !bytes.Equal(message, frame) {
					t.Fatal("injected signer got a different reuse frame")
				}
				return ed25519.Sign(key, message), nil
			})
			got, err := SignReuseRefusal(record, binding, provider, codecVectorLimits())
			if calls != 1 {
				t.Fatal("well-formed reuse binding must invoke signer exactly once")
			}
			if wrong {
				requireCodecFailure(t, got, err, "signature_invalid")
				return
			}
			if err != nil {
				t.Fatal("selected correct reuse signer was refused")
			}
			assertReceiptBytes(t, got, wireU0, oracleReceiptSignature(wireU0, true))
		})
	}
}

func testReceiptExpectedReuse(t *testing.T) {
	got := verifiedReuseVector(t, parseReuseVector(t, wireU0, oracleReceiptSignature(wireU0, true)))
	dark := requireReceiptVectorOperation(t, wireE0Dark, binding0())
	original := receiptAssertion(t, inputR0)
	changedOriginal := inputR0
	changedOriginal[0] ^= 1
	t.Run("original-input", func(t *testing.T) {
		assertion := receiptAssertion(t, changedOriginal)
		requireReceiptVectorCheck(t, CheckReuseOperation(got, dark, assertion, "compare-a"), "expectation_mismatch")
	})
	t.Run("original-key", func(t *testing.T) {
		requireReceiptVectorCheck(t, CheckReuseOperation(got, dark, original, "compare-a-b"), "expectation_mismatch")
	})
	t.Run("body-key", func(t *testing.T) {
		changed := swapWire(t, wireU0, `"compare-a"`, `"compare-a-b"`)
		binding := receiptVectorReuseBinding(t)
		signed := parseReuseVector(t, changed, oracleReceiptSignature(changed, true))
		held := assertReceiptVectorVerification(t, verifyReuseVector(signed), receiptVectorIssuer(binding), binding, "", 1)
		requireReceiptVectorCheck(t, CheckReuseOperation(held, dark, original, "compare-a"), "expectation_mismatch")
	})
	t.Run("computed-key", func(t *testing.T) {
		e := requireWire(t, wireE0Dark, wireE0Dark)
		binding := binding0()
		binding.KeyID = "compare-a-b"
		// The controlled comparison assertion isolates binding identity from the
		// conflicting assertion comparison, which is tested independently below.
		p := hmacSHA256(func([]byte) ([32]byte, error) { return inputU0, nil })
		computed, err := ComputeInput(e, binding, p, codecVectorLimits())
		if err != nil {
			t.Fatal("controlled conflicting assertion could not be computed")
		}
		operation, err := ExpectOperation(e, computed)
		if err != nil {
			t.Fatal("controlled conflicting assertion could not be paired")
		}
		requireReceiptVectorCheck(t, CheckReuseOperation(got, operation, original, "compare-a"), "expectation_mismatch")
	})
	t.Run("conflicting-input", func(t *testing.T) {
		auto := requireReceiptVectorOperation(t, wireE0, binding0())
		requireReceiptVectorCheck(t, CheckReuseOperation(got, auto, original, "compare-a"), "expectation_mismatch")
	})
	t.Run("different-account-operation", func(t *testing.T) {
		changed := swapWire(t, wireE0Dark, `"account_id":"acct-a"`, `"account_id":"acct-a-b"`)
		changed = strings.ReplaceAll(changed, strconv.Quote(wireHex(1)), strconv.Quote(wireHex(33)))
		binding := ComparisonBinding{AccountID: "acct-a-b", OperationID: wireID(33), KeyID: "compare-a"}
		operation := requireReceiptVectorOperation(t, changed, binding)
		requireReceiptVectorCheck(t, CheckReuseOperation(got, operation, original, "compare-a"), "expectation_mismatch")
	})
	t.Run("subject-sequence", func(t *testing.T) {
		edit := func(raw string) string {
			return swapWire(t, raw, `"origin_sequence":"0"`, `"origin_sequence":"1"`)
		}
		withSequence := edit(wireU0)
		commitment := oracleMAC(hmacKey0, oracleFrame("witself.sync.input.v1", binding0(), edit(wireE0Dark)))
		changed := swapWire(t, withSequence, receiptAssertionText(inputU0), receiptAssertionText(commitment))
		binding := receiptVectorReuseBinding(t)
		f := reuseFields0(t)
		f.Subject.Context.Origin.OriginSequence = 1
		f.ConflictingCommitment = receiptAssertion(t, commitment)
		signed := requireSignedReuseVector(t, changed, requireReuseConstructor(t, f, changed), binding)
		held := assertReceiptVectorVerification(t, verifyReuseVector(signed), receiptVectorIssuer(binding), binding, "", 1)
		requireReceiptVectorCheck(t, CheckReuseOperation(held, dark, original, "compare-a"), "expectation_mismatch")

		// Neither the conflicting assertion nor the stable original scope can
		// excuse another context carrying a correctly signed subject.
		stale := parseReuseVector(t, withSequence, oracleReceiptSignature(withSequence, true))
		heldStale := assertReceiptVectorVerification(t, verifyReuseVector(stale), receiptVectorIssuer(binding), binding, "", 1)
		requireReceiptVectorCheck(t, CheckReuseOperation(heldStale, dark, original, "compare-a"), "expectation_mismatch")
	})
}

func testReceiptBadSigner(t *testing.T) {
	eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
		var typedNil receiptVectorSigner
		for _, tc := range []struct {
			name   string
			signer ReceiptSigner
		}{{"nil", nil}, {"typed-nil", typedNil}} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := path.sign(path.binding, tc.signer, codecVectorLimits())
				requireReceiptSigningFailure(t, got, err, "signing_unavailable")
			})
		}
		t.Run("provider-error", func(t *testing.T) {
			probe := errors.New("signing-provider-receipt-probe")
			calls := 0
			// A returned valid width and bytes cannot mask a provider error.
			provider := receiptVectorSigner(func([]byte) ([]byte, error) {
				calls++
				return oracleReceiptSignature(path.body, path.reuse), probe
			})
			got, err := path.sign(path.binding, provider, codecVectorLimits())
			if calls != 1 {
				t.Fatal("failing signer was invoked a different number of times")
			}
			requireReceiptSigningFailure(t, got, err, "signing_unavailable")
			assertReceiptFixedFormat(t, err, "signing_unavailable")
			assertNoProviderError(t, err, probe)
		})
	})
}

func testReceiptSigningInvalidSignature(t *testing.T) {
	eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
		valid := oracleReceiptSignature(path.body, path.reuse)
		bad := bytes.Clone(valid)
		bad[0] ^= 1
		for _, test := range []struct {
			name      string
			signature []byte
		}{
			{"short", valid[:63]},
			{"long", append(bytes.Clone(valid), 0)},
			{"invalid", bad},
		} {
			t.Run(test.name, func(t *testing.T) {
				calls := 0
				provider := receiptVectorSigner(func([]byte) ([]byte, error) {
					calls++
					return test.signature, nil
				})
				got, err := path.sign(path.binding, provider, codecVectorLimits())
				if calls != 1 {
					t.Fatal("provider signature was checked without exactly one call")
				}
				requireReceiptSigningFailure(t, got, err, "signature_invalid")
			})
		}
	})
	t.Run("expanded-key", func(t *testing.T) {
		key := oracleReceiptSigningKey(false)
		bad := bytes.Clone(key)
		bad[len(bad)-1] ^= 1
		for _, test := range []struct {
			name string
			key  ed25519.PrivateKey
		}{
			{"short", key[:63]},
			{"long", append(bytes.Clone(key), 0)},
			{"corrupted", bad},
		} {
			t.Run(test.name, func(t *testing.T) {
				got, err := NewEd25519Signer(test.key)
				requireCodecFailure(t, got, err, "invalid_value")
			})
		}
		t.Run("owned", func(t *testing.T) {
			provider := requireReceiptVectorSigner(t, key)
			clear(key)
			frame := oracleReceiptMessage(oracleReceiptDomain, wireR0)
			got, err := provider.Sign(frame)
			if err != nil || !bytes.Equal(got, oracleReceiptSignature(wireR0, false)) {
				t.Fatal("signer no longer owned a valid independent key after caller mutation")
			}
		})
	})
}

func testReceiptSigningPreflight(t *testing.T) {
	eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
		type testCase struct {
			name    string
			sign    receiptVectorSigningCall
			binding HistoricalKeyBinding
			limits  Limits
			want    ErrorCode
		}
		limits := codecVectorLimits()
		wrongAccount, wrongIssuer, staleEpoch, malformedAccount := path.binding, path.binding, path.binding, path.binding
		wrongAccount.AccountID = "acct-a-b"
		malformedAccount.AccountID = "acct a"
		wrongIssuer.Issuer.IssuerID = "issuer-a-b"
		staleEpoch.Issuer.Incarnation.LifecycleEpoch = 1
		staleEpoch.Issuer.AuthorityEpoch.Epoch = 1
		short := limits
		short.MaxCanonicalBytes = len(path.body) + 109
		invalid := limits
		invalid.MaxNodes = 0
		for _, tc := range []testCase{
			{"account", path.sign, wrongAccount, limits, "invalid_scope"},
			{"issuer", path.sign, wrongIssuer, limits, "invalid_scope"},
			{"stale-epoch", path.sign, staleEpoch, limits, "invalid_scope"},
			{"malformed-account", path.sign, malformedAccount, limits, "invalid_identifier"},
			{"zero-body", path.zero, path.binding, limits, "invalid_value"},
			{"zero-body-before-scope", path.zero, wrongIssuer, limits, "invalid_value"},
			{"limits-before-body", path.zero, path.binding, invalid, "invalid_limits"},
			{"transport-budget", path.sign, path.binding, short, "canonical_limit"},
			{"transport-before-scope", path.sign, wrongIssuer, short, "canonical_limit"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				calls := 0
				provider := receiptVectorSigner(func([]byte) ([]byte, error) {
					calls++
					return nil, nil
				})
				got, err := tc.sign(tc.binding, provider, tc.limits)
				if calls != 0 {
					t.Fatalf("signer called %d times before refusal, want zero", calls)
				}
				requireReceiptSigningFailure(t, got, err, tc.want)
			})
		}
	})
}

func testReceiptProviderPanic(t *testing.T) {
	type providerPanic struct{ marker int }
	sentinel := &providerPanic{marker: 1}
	expectPanic := func(t *testing.T, call func(*int)) {
		t.Helper()
		calls := 0
		defer func() {
			if recover() != sentinel {
				t.Fatal("injected provider panic did not propagate unchanged")
			}
			if calls != 1 {
				t.Fatal("panicking provider must be called exactly once")
			}
		}()
		call(&calls)
	}
	t.Run("signer", func(t *testing.T) {
		eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
			expectPanic(t, func(calls *int) {
				_, _ = path.sign(path.binding, receiptVectorSigner(func([]byte) ([]byte, error) {
					(*calls)++
					panic(sentinel)
				}), codecVectorLimits())
			})
		})
	})
	t.Run("trust", func(t *testing.T) {
		ordinary := parseOrdinaryVector(t, wireR0, oracleReceiptSignature(wireR0, false))
		reuse := parseReuseVector(t, wireU0, oracleReceiptSignature(wireU0, true))
		for _, test := range []struct {
			name    string
			verify  receiptVectorVerify
			binding HistoricalKeyBinding
		}{
			{"ordinary", verifyOrdinaryVector(ordinary), receiptVectorOrdinaryBinding(t)},
			{"reuse", verifyReuseVector(reuse), receiptVectorReuseBinding(t)},
		} {
			t.Run(test.name, func(t *testing.T) {
				expectPanic(t, func(calls *int) {
					_, _ = test.verify(t.Context(), receiptVectorIssuer(test.binding), receiptVectorTrust(func(context.Context, ExpectedIssuer) (HistoricalKeyBinding, error) {
						(*calls)++
						panic(sentinel)
					}))
				})
			})
		}
	})
}
