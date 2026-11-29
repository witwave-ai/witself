package syncprotocol

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestSyncDReceiptNoAuthority(t *testing.T) {
	t.Run("valid-is-historical", testHistoricalSignatureOnly)
	t.Run("no-trust-provider", testHistoricalTrustUnavailable)
	t.Run("returned-binding-disagrees", testHistoricalReturnedBinding)
	t.Run("small-order-keys", testHistoricalSmallOrderKeys)
	t.Run("foreign-before-provider", testHistoricalForeignScope)
	t.Run("exact-source-surface", testExactCodecSurface)
	t.Run("constant-time-sites", testReceiptConstantTime)
}

type authorityFixture struct {
	name     string
	body     string
	envelope string
	issuer   ExpectedIssuer
	reuse    bool
}

func authorityFixtures(t *testing.T) []authorityFixture {
	t.Helper()
	return []authorityFixture{
		{"ordinary", wireR0, wireE0, ExpectedIssuer{"acct-a", receiptFields0(t).Issuer}, false},
		{"reuse", wireU0, wireE0Dark, ExpectedIssuer{"acct-a", reuseFields0(t).Issuer}, true},
	}
}

func (f authorityFixture) binding() HistoricalKeyBinding {
	key := oracleReceiptSigningKey(f.reuse).Public().(ed25519.PublicKey)
	return HistoricalKeyBinding{f.issuer.AccountID, f.issuer.Issuer, [32]byte(key)}
}

type authorityChecks struct {
	verify    func(context.Context, ExpectedIssuer, ReceiptTrustVerifier) (HistoricalSignature, error)
	operation func(HistoricalSignature, ExpectedOperation) error
}

func (f authorityFixture) parse(t *testing.T) authorityChecks {
	t.Helper()
	signature := oracleReceiptSignature(f.body, f.reuse)
	if f.reuse {
		r := requireReuseTransport(t, f.body, signature)
		original := receiptAssertion(t, inputR0)
		return authorityChecks{
			verify: func(ctx context.Context, issuer ExpectedIssuer, trust ReceiptTrustVerifier) (HistoricalSignature, error) {
				return VerifyReuseSignature(ctx, r, issuer, trust)
			},
			operation: func(verified HistoricalSignature, expected ExpectedOperation) error {
				return CheckReuseOperation(verified, expected, original, "compare-a")
			},
		}
	}
	r := requireOrdinaryTransport(t, f.body, signature)
	return authorityChecks{
		verify: func(ctx context.Context, issuer ExpectedIssuer, trust ReceiptTrustVerifier) (HistoricalSignature, error) {
			return VerifyReceiptSignature(ctx, r, issuer, trust)
		},
		operation: func(verified HistoricalSignature, expected ExpectedOperation) error {
			return CheckReceiptOperation(verified, expected)
		},
	}
}

type authorityProbe struct {
	calls   int
	ctx     context.Context
	request ExpectedIssuer
	binding HistoricalKeyBinding
	err     error
}

func (p *authorityProbe) HistoricalKey(ctx context.Context, issuer ExpectedIssuer) (HistoricalKeyBinding, error) {
	p.calls++
	p.ctx, p.request = ctx, issuer
	return p.binding, p.err
}

func (p *authorityProbe) requireRequest(ctx context.Context, t *testing.T, expected ExpectedIssuer) {
	t.Helper()
	if p.calls != 1 || p.ctx != ctx || p.request != expected {
		t.Fatal("trust must receive the original context and independently selected issuer exactly once")
	}
}

func testHistoricalSignatureOnly(t *testing.T) {
	for _, fixture := range authorityFixtures(t) {
		t.Run(fixture.name, func(t *testing.T) {
			checks := fixture.parse(t)
			probe := &authorityProbe{binding: fixture.binding()}

			var consumer struct {
				historical       HistoricalSignature
				currentAuthority bool
				published        bool
			}
			var err error
			consumer.historical, err = checks.verify(t.Context(), fixture.issuer, probe)
			if err != nil || consumer.historical.open == nil {
				t.Fatal("selected historical key did not establish historical evidence")
			}
			probe.requireRequest(t.Context(), t, fixture.issuer)

			expected := requireReceiptVectorOperation(t, fixture.envelope, binding0())
			if err := checks.operation(consumer.historical, expected); err != nil {
				t.Fatal("independently retained operation did not match the historically signed record")
			}
			if consumer.currentAuthority || consumer.published {
				t.Fatal("historical evidence changed independent current-authority or publication state")
			}
		})
	}
}

func testHistoricalTrustUnavailable(t *testing.T) {
	sentinel := errors.New("synthetic historical provider diagnostic")
	for _, fixture := range authorityFixtures(t) {
		t.Run(fixture.name, func(t *testing.T) {
			checks := fixture.parse(t)
			failing := &authorityProbe{binding: fixture.binding(), err: sentinel}
			ctx := t.Context()
			for _, row := range []struct {
				name  string
				trust ReceiptTrustVerifier
			}{
				{"nil", nil},
				{"typed-nil", (*authorityProbe)(nil)},
				{"provider-error", failing},
			} {
				t.Run(row.name, func(t *testing.T) {
					got, err := checks.verify(ctx, fixture.issuer, row.trust)
					requireCodecFailure(t, got, err, "trust_unavailable")
					assertNoProviderError(t, err, sentinel)
					if errors.Unwrap(err) != nil {
						t.Fatal("historical verification wrapped an underlying error")
					}
				})
			}
			failing.requireRequest(ctx, t, fixture.issuer)
		})
	}
}

func testHistoricalReturnedBinding(t *testing.T) {
	for _, fixture := range authorityFixtures(t) {
		t.Run(fixture.name, func(t *testing.T) {
			checks := fixture.parse(t)
			for _, row := range []struct {
				name   string
				change func(*HistoricalKeyBinding)
				code   ErrorCode
			}{
				{"account", func(b *HistoricalKeyBinding) { b.AccountID = "acct-a-b" }, "trust_unavailable"},
				{"issuer", func(b *HistoricalKeyBinding) { b.Issuer.IssuerID = "issuer-a-b" }, "trust_unavailable"},
				{"key-id", func(b *HistoricalKeyBinding) { b.Issuer.SigningKeyID += "-b" }, "trust_unavailable"},
				{"stream", func(b *HistoricalKeyBinding) { b.Issuer.AuthorityStream = "stream-a-b" }, "trust_unavailable"},
				{"restore", func(b *HistoricalKeyBinding) { b.Issuer.Incarnation.RestoreMarker = wireID(39) }, "trust_unavailable"},
				{"epoch", func(b *HistoricalKeyBinding) {
					b.Issuer.Incarnation.LifecycleEpoch = 1
					b.Issuer.AuthorityEpoch.Epoch = 1
				}, "trust_unavailable"},
				{"wrong-public-key", func(b *HistoricalKeyBinding) {
					b.PublicKey = [32]byte(oracleReceiptSigningKey(!fixture.reuse).Public().(ed25519.PublicKey))
				}, "signature_invalid"},
			} {
				t.Run(row.name, func(t *testing.T) {
					probe := &authorityProbe{binding: fixture.binding()}
					row.change(&probe.binding)
					got, err := checks.verify(t.Context(), fixture.issuer, probe)
					requireCodecFailure(t, got, err, row.code)
					probe.requireRequest(t.Context(), t, fixture.issuer)
				})
			}
		})
	}
}

// smallOrderEncodings transcribes ruling S19: seven encodings that, with the
// top bit of the last byte clear and set, are the fourteen encodings of a
// point of small order that the Ed25519 decoder accepts.
func smallOrderEncodings() [][32]byte {
	high := func(first byte) [32]byte {
		key := [32]byte{first}
		for i := 1; i < 31; i++ {
			key[i] = 0xff
		}
		key[31] = 0x7f
		return key
	}
	var out [][32]byte
	for _, key := range [][32]byte{
		{},
		{0x01},
		{0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0, 0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0,
			0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39, 0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x05},
		{0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f, 0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f,
			0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6, 0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0x7a},
		high(0xec),
		high(0xed),
		high(0xee),
	} {
		signBit := key
		signBit[31] |= 0x80
		out = append(out, key, signBit)
	}
	return out
}

// smallOrderForgery is the signature "identity point, zero scalar".
func smallOrderForgery() []byte {
	forged := make([]byte, ed25519.SignatureSize)
	forged[0] = 1
	return forged
}

// smallOrderBodies are the 64 fixed record bodies whose acceptance ordinal
// runs from 1 to 64; their signed messages are the 64 fixed messages.
func smallOrderBodies(t *testing.T, reuse bool) []string {
	t.Helper()
	base, from := wireR0, `"acceptance_ordinal":"1"`
	if reuse {
		base, from = wireU0, `"acceptance_ordinal":"2"`
	}
	bodies := make([]string, 64)
	for i := range bodies {
		bodies[i] = swapWire(t, base, from, `"acceptance_ordinal":"`+strconv.Itoa(i+1)+`"`)
	}
	return bodies
}

// smallOrderAccepted returns the bodies whose message the standard library
// verifies under key with the forged signature.
func smallOrderAccepted(key [32]byte, bodies []string, reuse bool) []string {
	domain := oracleReceiptDomain
	if reuse {
		domain = oracleReuseDomain
	}
	var accepted []string
	for _, body := range bodies {
		if ed25519.Verify(key[:], oracleReceiptMessage(domain, body), smallOrderForgery()) {
			accepted = append(accepted, body)
		}
	}
	return accepted
}

func testHistoricalSmallOrderKeys(t *testing.T) {
	listed := smallOrderEncodings()
	ordinaryBodies, reuseBodies := smallOrderBodies(t, false), smallOrderBodies(t, true)
	t.Run("listed-encodings-forge", func(t *testing.T) {
		if len(listed) != 14 || len(slices.Compact(slices.SortedFunc(slices.Values(listed), func(a, b [32]byte) int {
			return bytes.Compare(a[:], b[:])
		}))) != 14 {
			t.Fatal("the transcribed list does not hold fourteen distinct encodings")
		}
		for i, key := range listed {
			if len(smallOrderAccepted(key, ordinaryBodies, false)) == 0 {
				t.Fatalf("listed encoding %d verifies none of the 64 fixed messages", i)
			}
			if !smallOrderKey(key) {
				t.Fatalf("listed encoding %d is not refused", i)
			}
		}
	})
	t.Run("controls-forge-nothing", func(t *testing.T) {
		honest := [32]byte(oracleReceiptSigningKey(false).Public().(ed25519.PublicKey))
		first, second := listed[4], listed[6] // the two order-eight constants
		first[0] ^= 1
		second[0] ^= 1
		for i, key := range [][32]byte{honest, first, second} {
			if accepted := smallOrderAccepted(key, ordinaryBodies, false); len(accepted) != 0 {
				t.Fatalf("control %d verifies %d forged messages", i, len(accepted))
			}
			if smallOrderKey(key) {
				t.Fatalf("control %d is refused as a small-order key", i)
			}
		}
	})
	t.Run("exactly-the-listed-encodings", func(t *testing.T) {
		// Every one-bit neighbour of a listed encoding is refused exactly when
		// it is itself listed, so no byte or bit of a key escapes the decision.
		for _, key := range listed {
			for bit := range 256 {
				neighbour := key
				neighbour[bit/8] ^= 1 << (bit % 8)
				if smallOrderKey(neighbour) != slices.Contains(listed, neighbour) {
					t.Fatalf("one-bit neighbour %d of a listed encoding is decided wrongly", bit)
				}
			}
		}
	})
	t.Run("verification", func(t *testing.T) {
		for i, key := range listed {
			for _, fixture := range authorityFixtures(t) {
				bodies := ordinaryBodies
				if fixture.reuse {
					bodies = reuseBodies
				}
				forgeable := smallOrderAccepted(key, bodies, fixture.reuse)
				if len(forgeable) == 0 {
					t.Fatalf("listed encoding %d verifies no forged %s record", i, fixture.name)
				}
				var verify receiptVectorVerify
				if fixture.reuse {
					verify = verifyReuseVector(parseReuseVector(t, forgeable[0], smallOrderForgery()))
				} else {
					verify = verifyOrdinaryVector(parseOrdinaryVector(t, forgeable[0], smallOrderForgery()))
				}
				weak := fixture.binding()
				weak.PublicKey = key
				probe := &authorityProbe{binding: weak}
				got, err := verify(t.Context(), fixture.issuer, probe)
				requireCodecFailure(t, got, err, "trust_unavailable")
				probe.requireRequest(t.Context(), t, fixture.issuer)

				// The same forged record under the honest key fails the arithmetic.
				probe = &authorityProbe{binding: fixture.binding()}
				got, err = verify(t.Context(), fixture.issuer, probe)
				requireCodecFailure(t, got, err, "signature_invalid")
				probe.requireRequest(t.Context(), t, fixture.issuer)

				// A missing key leaves even an honest record pending: the key is
				// refused before any signature arithmetic.
				probe = &authorityProbe{binding: weak}
				got, err = fixture.parse(t).verify(t.Context(), fixture.issuer, probe)
				requireCodecFailure(t, got, err, "trust_unavailable")
				probe.requireRequest(t.Context(), t, fixture.issuer)
			}
		}
	})
	t.Run("signing", func(t *testing.T) {
		eachReceiptVectorSigningPath(t, func(t *testing.T, path receiptVectorSigningPath) {
			for _, key := range listed {
				weak := path.binding
				weak.PublicKey = key
				calls := 0
				forger := receiptVectorSigner(func([]byte) ([]byte, error) {
					calls++
					return smallOrderForgery(), nil
				})
				got, err := path.sign(weak, forger, codecVectorLimits())
				if calls != 0 {
					t.Fatal("a small-order binding reached the signer")
				}
				requireReceiptSigningFailure(t, got, err, "trust_unavailable")
				// The binding's key is refused before the signer is looked at.
				got, err = path.sign(weak, nil, codecVectorLimits())
				requireReceiptSigningFailure(t, got, err, "trust_unavailable")
			}
		})
	})
}

func testHistoricalForeignScope(t *testing.T) {
	for _, fixture := range authorityFixtures(t) {
		t.Run(fixture.name, func(t *testing.T) {
			checks := fixture.parse(t)
			testHistoricalPreflight(t, fixture, checks)
			for _, row := range []struct {
				name   string
				change func(*ExpectedIssuer)
			}{
				{"account", func(i *ExpectedIssuer) { i.AccountID = "acct-a-b" }},
				{"issuer", func(i *ExpectedIssuer) { i.Issuer.IssuerID = "issuer-a-b" }},
			} {
				t.Run(row.name, func(t *testing.T) {
					probe := &authorityProbe{binding: fixture.binding()}
					expected := fixture.issuer
					row.change(&expected)
					got, err := checks.verify(t.Context(), expected, probe)
					requireCodecFailure(t, got, err, "expectation_mismatch")
					if probe.calls != 0 {
						t.Fatal("foreign expected issuer reached the historical provider")
					}
				})
			}

			foreign := fixture
			foreign.issuer.AccountID = "acct-a-b"
			foreign.body = swapWire(t, fixture.body, `"acct-a"`, `"acct-a-b"`)
			foreignChecks := foreign.parse(t)
			probe := &authorityProbe{binding: foreign.binding()}
			got, err := foreignChecks.verify(t.Context(), foreign.issuer, probe)
			if err != nil || got.open == nil {
				t.Fatal("historical verification refused the independently selected foreign issuer")
			}
			probe.requireRequest(t.Context(), t, foreign.issuer)

			expected := requireReceiptVectorOperation(t, fixture.envelope, binding0())
			requireReceiptVectorCheck(t, foreignChecks.operation(got, expected), "expectation_mismatch")
		})
	}
}

type nilAuthorityContext struct{ context.Context }

func testHistoricalPreflight(t *testing.T, f authorityFixture, checks authorityChecks) {
	t.Helper()
	zero := func(ctx context.Context, issuer ExpectedIssuer, trust ReceiptTrustVerifier) (HistoricalSignature, error) {
		if f.reuse {
			return VerifyReuseSignature(ctx, SignedReuseRefusal{}, issuer, trust)
		}
		return VerifyReceiptSignature(ctx, SignedReceipt{}, issuer, trust)
	}
	badAccount, badIssuer := f.issuer, f.issuer
	badAccount.AccountID = "?"
	badIssuer.Issuer.SigningKeyID = "?"
	for _, row := range []struct {
		name   string
		ctx    context.Context
		issuer ExpectedIssuer
		verify func(context.Context, ExpectedIssuer, ReceiptTrustVerifier) (HistoricalSignature, error)
		code   ErrorCode
	}{
		{"zero-record", t.Context(), f.issuer, zero, "invalid_value"},
		{"nil-context", nil, f.issuer, checks.verify, "invalid_value"},
		{"typed-nil-context", (*nilAuthorityContext)(nil), f.issuer, checks.verify, "invalid_value"},
		{"malformed-account", t.Context(), badAccount, checks.verify, "invalid_identifier"},
		{"malformed-issuer", t.Context(), badIssuer, checks.verify, "invalid_identifier"},
		{"context-before-expectation", nil, badIssuer, checks.verify, "invalid_value"},
	} {
		t.Run(row.name, func(t *testing.T) {
			probe := &authorityProbe{binding: f.binding()}
			got, err := row.verify(row.ctx, row.issuer, probe)
			requireCodecFailure(t, got, err, row.code)
			if probe.calls != 0 {
				t.Fatal("invalid verification input reached the historical provider")
			}
		})
	}
}

// The manifest transcribes the types, fields and signatures in section 2.
// "formatters" is the table's F marker for three value-receiver methods.
const codecSurface = `
type AccountID string
type RealmID string
type AgentID string
type PrincipalID string
type InstallationID string
type ReplicaID string
type LineageID string
type PolicyRevisionID string
type EnrollmentID string
type GrantID string
type IssuerID string
type StreamID string
type ComparisonKeyID string
type SigningKeyID string
type OperationID [16]byte
type RestoreMarker [16]byte
type GenerationID [16]byte
type SnapshotID [16]byte
type RevisionID [16]byte
type Counter uint64
type PrincipalKind string
type DependencyKind string
type ReceiptStatus string
type ReceiptReason string
type ErrorCode string
type Timestamp struct
type Commitment struct
type LegacyBaselineAlias struct
type Signature struct
type Decimal struct
type Value struct
type Limits struct
type CodecError struct
type Envelope struct
type EnvelopeFields struct
type Context struct
type Incarnation struct
type Origin struct
type Actor struct
type Action struct
type PreferencePayload struct
type PreferenceDocument struct
type PreferenceBasis struct
type Dependency struct
type Prior struct
type BaselineEvidence struct
type ComparisonBinding struct
type ComparisonMAC interface
type ComputedInput struct
type PreferenceResult struct
type Subject struct
type Issuer struct
type AuthorityEpoch struct
type CausalResult struct
type Reference struct
type ReuseCausalResult struct
type ReceiptFields struct
type ReuseFields struct
type Receipt struct
type ReuseRefusal struct
type SignedReceipt struct
type SignedReuseRefusal struct
type ReceiptSigner interface
type HistoricalKeyBinding struct
type ExpectedIssuer struct
type ReceiptTrustVerifier interface
type HistoricalSignature struct
type ExpectedOperation struct
type ExpectedReceiptSubject struct
type ExpectedCoordinate struct
type hmacSHA256 func([]byte) ([32]byte, error)
type ed25519Signer func([]byte) ([]byte, error)

field Limits.MaxInputBytes int
field Limits.MaxCanonicalBytes int
field Limits.MaxDepth int
field Limits.MaxNodes int
field Limits.MaxContainerMembers int
field Limits.MaxStringBytes int
field Limits.MaxNumberBytes int
field Limits.MaxCoefficientDigits int
field Limits.MaxAbsExponent int
field EnvelopeFields.EnvelopeVersion uint32
field EnvelopeFields.SchemaVersion uint32
field EnvelopeFields.ProtocolVersion uint32
field EnvelopeFields.Family string
field EnvelopeFields.Kind string
field EnvelopeFields.Context Context
field EnvelopeFields.Basis PreferenceBasis
field EnvelopeFields.Payload PreferencePayload
field Context.AccountID AccountID
field Context.RealmID RealmID
field Context.AgentID AgentID
field Context.OperationID OperationID
field Context.Incarnation Incarnation
field Context.CaptureEpoch Counter
field Context.Origin Origin
field Context.Actor Actor
field Context.Actions []Action
field Incarnation.LifecycleEpoch Counter
field Incarnation.RestoreMarker RestoreMarker
field Origin.InstallationID InstallationID
field Origin.ReplicaID ReplicaID
field Origin.WriteLineageID LineageID
field Origin.OriginSequence Counter
field Actor.PrincipalKind PrincipalKind
field Actor.PrincipalID PrincipalID
field Actor.AgentID *AgentID
field Actor.AccessProfile string
field Actor.PolicyRevisionID PolicyRevisionID
field Actor.EnrollmentGenerationID EnrollmentID
field Actor.GrantID GrantID
field Action.ActionID OperationID
field Action.Kind string
field Action.OccurredAt Timestamp
field PreferencePayload.AdapterVersion uint32
field PreferencePayload.Document PreferenceDocument
field PreferenceDocument.Schema string
field PreferenceDocument.Theme string
field PreferenceBasis.ObjectGeneration GenerationID
field PreferenceBasis.Prior Prior
field PreferenceBasis.Dependencies []Dependency
field Dependency.Kind DependencyKind
field Dependency.ID [16]byte
field BaselineEvidence.SnapshotID SnapshotID
field BaselineEvidence.RevisionID RevisionID
field BaselineEvidence.CaptureEpoch Counter
field BaselineEvidence.LegacyAlias *LegacyBaselineAlias
field ComparisonBinding.AccountID AccountID
field ComparisonBinding.OperationID OperationID
field ComparisonBinding.KeyID ComparisonKeyID
field PreferenceResult.Context Context
field PreferenceResult.ObjectGeneration GenerationID
field PreferenceResult.Payload PreferencePayload
field Subject.EnvelopeVersion uint32
field Subject.SchemaVersion uint32
field Subject.ProtocolVersion uint32
field Subject.Family string
field Subject.Kind string
field Subject.Context Context
field Issuer.IssuerID IssuerID
field Issuer.SigningKeyID SigningKeyID
field Issuer.AuthorityStream StreamID
field Issuer.Incarnation Incarnation
field Issuer.AuthorityEpoch AuthorityEpoch
field AuthorityEpoch.Scope string
field AuthorityEpoch.Epoch Counter
field ReceiptFields.ReceiptVersion uint32
field ReceiptFields.RecordKind string
field ReceiptFields.Subject Subject
field ReceiptFields.ComparisonKeyID ComparisonKeyID
field ReceiptFields.InputCommitment Commitment
field ReceiptFields.Issuer Issuer
field ReceiptFields.AcceptanceOrdinal Counter
field ReceiptFields.Status ReceiptStatus
field ReceiptFields.Reason ReceiptReason
field ReceiptFields.CausalResult CausalResult
field ReceiptFields.ResultCommitment *Commitment
field ReuseFields.ReceiptVersion uint32
field ReuseFields.RecordKind string
field ReuseFields.Subject Subject
field ReuseFields.ComparisonKeyID ComparisonKeyID
field ReuseFields.OriginalInputCommitment Commitment
field ReuseFields.ConflictingCommitment Commitment
field ReuseFields.Issuer Issuer
field ReuseFields.AcceptanceOrdinal Counter
field ReuseFields.Status ReceiptStatus
field ReuseFields.Reason ReceiptReason
field ReuseFields.CausalResult ReuseCausalResult
field HistoricalKeyBinding.AccountID AccountID
field HistoricalKeyBinding.Issuer Issuer
field HistoricalKeyBinding.PublicKey [32]byte
field ExpectedIssuer.AccountID AccountID
field ExpectedIssuer.Issuer Issuer
field ExpectedReceiptSubject.Subject Subject
field ExpectedReceiptSubject.KeyID ComparisonKeyID
field ExpectedReceiptSubject.Input Commitment
field ExpectedCoordinate.Issuer ExpectedIssuer
field ExpectedCoordinate.AcceptanceOrdinal Counter

func ParseDecimal(string, Limits) (Decimal, error)
method (Decimal) CanonicalToken() (string, error)
func ParseTypedJSON([]byte, Limits) (Value, error)
func CanonicalTypedJSON(Value, Limits) ([]byte, error)
func CanonicalDeclaredSet([]Value, Limits) ([]byte, error)
func NewTimestamp(time.Time) (Timestamp, error)
func ParseTimestamp(string) (Timestamp, error)
func CommitmentFromBytes([]byte) (Commitment, error)
func LegacyBaselineAliasFromBytes([]byte) (LegacyBaselineAlias, error)
func AbsentPrior() Prior
func BaselinePrior(BaselineEvidence) Prior
func OperationPrior(OperationID) Prior
func DeletedPrior(GenerationID, OperationID) Prior
func ParseEnvelope([]byte, Limits) (Envelope, error)
func NewEnvelope(EnvelopeFields, Limits) (Envelope, error)
method (Envelope) Fields() EnvelopeFields
method (Envelope) CanonicalBytes() []byte
func PreferenceFromValidated([]byte, time.Time, Limits) (PreferencePayload, Timestamp, error)
func NewHMACSHA256([]byte) (ComparisonMAC, error)
method (hmacSHA256) Sum([]byte) ([32]byte, error)
interface ComparisonMAC.Sum([]byte) ([32]byte, error)
func ComputeInput(Envelope, ComparisonBinding, ComparisonMAC, Limits) (ComputedInput, error)
method (ComputedInput) Commitment() Commitment
func EqualInput(ComputedInput, ComputedInput) (bool, error)
func ComputePreferenceResult(PreferenceResult, ComparisonBinding, ComparisonMAC, Limits) (Commitment, error)
func AppliedResult(GenerationID, OperationID) CausalResult
func RefusalResult(*Reference, *Reference, []Dependency, Limits) (CausalResult, error)
func ReferenceFromPrior(GenerationID, Prior) (Reference, error)
func ReuseResult() ReuseCausalResult
func NewReceipt(ReceiptFields, Limits) (Receipt, error)
func NewReuseRefusal(ReuseFields, Limits) (ReuseRefusal, error)
func ValidateReceiptPair(ReceiptStatus, ReceiptReason) error
func NewEd25519Signer(ed25519.PrivateKey) (ReceiptSigner, error)
method (ed25519Signer) Sign([]byte) ([]byte, error)
interface ReceiptSigner.Sign([]byte) ([]byte, error)
func SignReceipt(Receipt, HistoricalKeyBinding, ReceiptSigner, Limits) (SignedReceipt, error)
func SignReuseRefusal(ReuseRefusal, HistoricalKeyBinding, ReceiptSigner, Limits) (SignedReuseRefusal, error)
func ParseSignedReceipt([]byte, []byte, Limits) (SignedReceipt, error)
func ParseSignedReuseRefusal([]byte, []byte, Limits) (SignedReuseRefusal, error)
func ParseReceiptWire([]byte, Limits) (SignedReceipt, error)
func ParseReuseWire([]byte, Limits) (SignedReuseRefusal, error)
method (SignedReceipt) BodyBytes() []byte
method (SignedReuseRefusal) BodyBytes() []byte
method (SignedReceipt) SignatureBytes() []byte
method (SignedReuseRefusal) SignatureBytes() []byte
method (SignedReceipt) WireBytes() []byte
method (SignedReuseRefusal) WireBytes() []byte
method (SignedReceipt) Fields() ReceiptFields
method (SignedReuseRefusal) Fields() ReuseFields
interface ReceiptTrustVerifier.HistoricalKey(context.Context, ExpectedIssuer) (HistoricalKeyBinding, error)
func VerifyReceiptSignature(context.Context, SignedReceipt, ExpectedIssuer, ReceiptTrustVerifier) (HistoricalSignature, error)
func VerifyReuseSignature(context.Context, SignedReuseRefusal, ExpectedIssuer, ReceiptTrustVerifier) (HistoricalSignature, error)
func ExpectOperation(Envelope, ComputedInput) (ExpectedOperation, error)
func CheckReceiptOperation(HistoricalSignature, ExpectedOperation) error
func CheckReceiptResult(HistoricalSignature, Commitment) error
func CheckReceiptOutcome(HistoricalSignature, ReceiptStatus, ReceiptReason) error
func CheckReuseOperation(HistoricalSignature, ExpectedOperation, Commitment, ComparisonKeyID) error
func CheckReceiptSubject(HistoricalSignature, ExpectedReceiptSubject) error
func CheckReceiptCoordinate(HistoricalSignature, ExpectedCoordinate) error
func CheckReuseCoordinate(HistoricalSignature, ExpectedCoordinate) error
method (CodecError) Code() ErrorCode
method (CodecError) Error() string

formatters Timestamp
formatters Commitment
formatters LegacyBaselineAlias
formatters Signature
formatters Decimal
formatters Value
formatters Limits
formatters CodecError
formatters Envelope
formatters EnvelopeFields
formatters Context
formatters Incarnation
formatters Origin
formatters Actor
formatters Action
formatters PreferencePayload
formatters PreferenceDocument
formatters PreferenceBasis
formatters Dependency
formatters Prior
formatters BaselineEvidence
formatters ComparisonBinding
formatters ComputedInput
formatters PreferenceResult
formatters Subject
formatters Issuer
formatters AuthorityEpoch
formatters CausalResult
formatters Reference
formatters ReuseCausalResult
formatters ReceiptFields
formatters ReuseFields
formatters Receipt
formatters ReuseRefusal
formatters SignedReceipt
formatters SignedReuseRefusal
formatters HistoricalKeyBinding
formatters ExpectedIssuer
formatters HistoricalSignature
formatters ExpectedOperation
formatters ExpectedReceiptSubject
formatters ExpectedCoordinate
`

var codecStandardPackages = sync.OnceValues(func() (map[string]bool, error) {
	out, err := exec.Command("go", "list", "std").Output()
	if err != nil {
		return nil, err
	}
	packages := make(map[string]bool)
	for _, pkg := range strings.Fields(string(out)) {
		packages[pkg] = true
	}
	return packages, nil
})

func codecProductionFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("cannot enumerate codec sources")
	}

	files := make(map[string]*ast.File)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatalf("cannot parse codec source %s", name)
			}
			files[name] = file
		}
	}
	return files
}

func testExactCodecSurface(t *testing.T) {
	files := codecProductionFiles(t)
	packages, err := codecStandardPackages()
	if err != nil {
		t.Fatal("cannot enumerate the selected Go toolchain's standard library")
	}
	violations := func() []string {
		return append(codecImportViolations(files, packages), codecSurfaceDifferences(files)...)
	}
	if differences := violations(); len(differences) != 0 {
		t.Fatalf("codec surface differs from the contract:\n%s", strings.Join(differences, "\n"))
	}

	for _, change := range []struct {
		file, addition string
		embed          [2]string // a struct of the file and the type it gains as an embedded field
		violation      string
	}{
		{"canonical.go", "func ExtraCodecAPI() {}", [2]string{}, "unexpected func ExtraCodecAPI()"},
		{"signing.go", "func (ed25519Signer) CurrentAuthority() bool { return true }", [2]string{}, "unexpected method (ed25519Signer) CurrentAuthority() bool"},
		// Embedding promotes Hours and the other methods of time.Duration into
		// the exported surface of ExpectedCoordinate.
		{"signing.go", "import \"time\"\ntype reviewerDuration = time.Duration", [2]string{"ExpectedCoordinate", "reviewerDuration"},
			"unexpected embedded field ExpectedCoordinate.reviewerDuration"},
		// Beside the sealing helper, a generic type is refused as well.
		{"signing.go", "import \"sync/atomic\"\ntype reviewerPointer[T any] = atomic.Pointer[T]", [2]string{"ExpectedOperation", "reviewerPointer[int]"},
			"unexpected embedded field ExpectedOperation.reviewerPointer[int]"},
		{"signing.go", "import _ \"unsafe\"", [2]string{}, "unsafe import in signing.go"},
	} {
		// Add a compilable addition to a freshly parsed, private copy of the file.
		mutated, err := parser.ParseFile(token.NewFileSet(), change.file, nil, 0)
		if err != nil {
			t.Fatalf("cannot parse codec source %s", change.file)
		}
		f, err := parser.ParseFile(token.NewFileSet(), "", "package syncprotocol\n"+change.addition, 0)
		if err != nil {
			t.Fatal("cannot parse source-surface mutation")
		}
		mutated.Imports = append(mutated.Imports, f.Imports...)
		mutated.Decls = append(mutated.Decls, f.Decls...)
		if change.embed[0] != "" {
			codecEmbedField(t, mutated, change.embed[0], change.embed[1])
		}
		original := files[change.file]
		files[change.file] = mutated
		differences := violations()
		files[change.file] = original
		if !slices.Equal(differences, []string{change.violation}) {
			t.Fatalf("surface guard did not name %s", change.violation)
		}
	}
}

// codecImportViolations refuses every import outside the standard library,
// and unsafe, which is inside it, by name.
func codecImportViolations(files map[string]*ast.File, packages map[string]bool) []string {
	var violations []string
	for name, file := range files {
		for _, spec := range file.Imports {
			pkg, _ := strconv.Unquote(spec.Path.Value)
			switch {
			case pkg == "unsafe":
				violations = append(violations, "unsafe import in "+name)
			case !packages[pkg]:
				violations = append(violations, "nonstandard import "+pkg+" in "+name)
			}
		}
	}
	slices.Sort(violations)
	return violations
}

// codecEmbedField adds an embedded field of the given type to a struct of file.
func codecEmbedField(t *testing.T, file *ast.File, structName, embedded string) {
	t.Helper()
	field, err := parser.ParseExpr(embedded)
	if err != nil {
		t.Fatal("cannot parse embedded field mutation")
	}
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			for _, spec := range gen.Specs {
				if typ, ok := spec.(*ast.TypeSpec); ok && typ.Name.Name == structName {
					shape := typ.Type.(*ast.StructType)
					shape.Fields.List = append(shape.Fields.List, &ast.Field{Type: field})
					return
				}
			}
		}
	}
	t.Fatalf("cannot find codec struct %s", structName)
}

func codecSourceImports(file *ast.File) map[string]string {
	imports := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		local := path.Base(pkg)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		imports[local] = pkg
	}
	return imports
}

func codecSurfaceDifferences(files map[string]*ast.File) []string {
	expected := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(codecSurface), "\n") {
		if name, ok := strings.CutPrefix(line, "formatters "); ok {
			expected["method ("+name+") String() string"] = true
			expected["method ("+name+") GoString() string"] = true
			expected["method ("+name+") Format(fmt.State, rune)"] = true
		} else if line != "" {
			expected[line] = true
		}
	}
	var differences []string
	add := func(row string) {
		if !expected[row] {
			differences = append(differences, "unexpected "+row)
		}
		delete(expected, row)
	}
	for _, file := range files {
		imports := codecSourceImports(file)
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Name.IsExported() {
					lead := "func "
					if decl.Recv != nil {
						lead = "method (" + codecSurfaceType(decl.Recv.List[0].Type, imports) + ") "
					}
					add(lead + decl.Name.Name + codecSurfaceSignature(decl.Type, imports))
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						codecSurfaceTypeSpec(spec, imports, add)
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							if name.IsExported() {
								add(decl.Tok.String() + " " + name.Name)
							}
						}
					}
				}
			}
		}
	}
	for row := range expected {
		differences = append(differences, "missing "+row)
	}
	slices.Sort(differences)
	return differences
}

func codecSurfaceTypeSpec(spec *ast.TypeSpec, imports map[string]string, add func(string)) {
	name := spec.Name.Name
	kind := codecSurfaceType(spec.Type, imports)
	switch spec.Type.(type) {
	case *ast.StructType:
		kind = "struct"
	case *ast.InterfaceType:
		kind = "interface"
	}
	if spec.Name.IsExported() || name == "hmacSHA256" || name == "ed25519Signer" {
		lead := "type " + name + " "
		if spec.Assign.IsValid() {
			lead += "= "
		}
		if spec.TypeParams != nil {
			lead += "generic "
		}
		add(lead + kind)
	}

	switch shape := spec.Type.(type) {
	case *ast.StructType:
		for _, field := range shape.Fields.List {
			typ := codecSurfaceType(field.Type, imports)
			// An embedded field promotes its methods into the surface of the
			// struct; only the sealing helper, which exports none, is allowed.
			if len(field.Names) == 0 && !codecSealingHelper(field.Type) {
				add("embedded field " + name + "." + typ)
			}
			for _, fieldName := range field.Names {
				if fieldName.IsExported() {
					add("field " + name + "." + fieldName.Name + " " + typ)
				}
			}
		}
	case *ast.InterfaceType:
		for _, field := range shape.Methods.List {
			if len(field.Names) == 0 && spec.Name.IsExported() {
				add("embedded interface " + name + "." + codecSurfaceType(field.Type, imports))
			}
			for _, methodName := range field.Names {
				if methodName.IsExported() || spec.Name.IsExported() {
					add("interface " + name + "." + methodName.Name + codecSurfaceSignature(field.Type.(*ast.FuncType), imports))
				}
			}
		}
	}
}

func codecSurfaceSignature(fn *ast.FuncType, imports map[string]string) string {
	params := codecSurfaceTypes(fn.Params, imports)
	results := codecSurfaceTypes(fn.Results, imports)
	signature := "(" + strings.Join(params, ", ") + ")"
	if fn.TypeParams != nil {
		signature = "generic" + signature
	}
	switch len(results) {
	case 0:
		return signature
	case 1:
		return signature + " " + results[0]
	default:
		return signature + " (" + strings.Join(results, ", ") + ")"
	}
}

func codecSurfaceTypes(fields *ast.FieldList, imports map[string]string) []string {
	if fields == nil {
		return nil
	}
	var types []string
	for _, field := range fields.List {
		for range max(1, len(field.Names)) {
			types = append(types, codecSurfaceType(field.Type, imports))
		}
	}
	return types
}

func codecSurfaceType(expr ast.Expr, imports map[string]string) string {
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		if qualifier, ok := expr.X.(*ast.Ident); ok && imports[qualifier.Name] != "" {
			return path.Base(imports[qualifier.Name]) + "." + expr.Sel.Name
		}
	case *ast.StarExpr:
		return "*" + codecSurfaceType(expr.X, imports)
	case *ast.ArrayType:
		length := ""
		if expr.Len != nil {
			length = codecSyntax(expr.Len)
		}
		return "[" + length + "]" + codecSurfaceType(expr.Elt, imports)
	case *ast.FuncType:
		return "func" + codecSurfaceSignature(expr, imports)
	case *ast.ParenExpr:
		return codecSurfaceType(expr.X, imports)
	}
	return codecSyntax(expr)
}

func codecSealingHelper(expr ast.Expr) bool {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return false
	}
	name, ok := index.X.(*ast.Ident)
	return ok && name.Name == "sealed"
}

func codecSyntax(node ast.Node) string {
	var out bytes.Buffer
	if err := format.Node(&out, token.NewFileSet(), node); err != nil {
		return "<invalid Go syntax>"
	}
	return out.String()
}

// The shapes pin each complete protected decision and its setup. In particular,
// executing another check before the constant-time decision, or calling
// ConstantTimeCompare and ignoring its result, changes the shape too.
type codecDecision struct {
	file     string
	function string
	body     string
	mutants  [][2]string
}

func testReceiptConstantTime(t *testing.T) {
	testInputConstantTime(t) // EqualInput was already pinned with its full setup in cut B.

	files := codecProductionFiles(t)
	for _, decision := range codecReceiptDecisions {
		t.Run(decision.function, func(t *testing.T) {
			file := files[decision.file]
			if file == nil {
				t.Fatalf("cannot find codec source %s", decision.file)
			}
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == decision.function {
					checkCodecDecision(t, file, fn.Body, decision)
					return
				}
			}
			t.Fatalf("cannot find protected decision %s", decision.function)
		})
	}
}

func checkCodecDecision(t *testing.T, file *ast.File, body *ast.BlockStmt, decision codecDecision) {
	t.Helper()
	want := codecSyntax(parseCodecDecision(t, decision.body))
	got, approved := codecDecisionSyntax(file, body)
	if !approved || got != want {
		t.Fatalf("%s must make only the specified constant-time decision over the protected bytes", decision.function)
	}
	for _, mutant := range decision.mutants {
		if strings.Count(got, mutant[0]) != 1 {
			t.Fatalf("source mutation does not select one comparison in %s", decision.function)
		}
		mutated := strings.Replace(got, mutant[0], mutant[1], 1)
		mutatedFile, err := parser.ParseFile(token.NewFileSet(), "", "package syncprotocol\nimport \"crypto/subtle\"\nfunc test() "+mutated, 0)
		if err != nil {
			t.Fatalf("cannot parse comparison mutation in %s", decision.function)
		}
		fn := mutatedFile.Decls[1].(*ast.FuncDecl)
		mutatedShape, approved := codecDecisionSyntax(mutatedFile, fn.Body)
		if approved && mutatedShape == want {
			t.Fatalf("source guard accepted a changed comparison in %s", decision.function)
		}
	}
}

func parseCodecDecision(t *testing.T, body string) *ast.BlockStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "", "package syncprotocol\nfunc test() "+body, 0)
	if err != nil {
		t.Fatal("cannot parse expected protected decision")
	}
	return file.Decls[0].(*ast.FuncDecl).Body
}

func codecDecisionSyntax(file *ast.File, body *ast.BlockStmt) (string, bool) {
	imports := codecSourceImports(file)
	aliases := make(map[*ast.Ident]string)
	defer func() {
		for id, name := range aliases {
			id.Name = name
		}
	}()
	approved := true
	ast.Inspect(body, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "ConstantTimeCompare" {
			return true
		}
		id, ok := selector.X.(*ast.Ident)
		if !ok || id.Obj != nil || imports[id.Name] != "crypto/subtle" {
			approved = false
			return false
		}
		aliases[id] = id.Name
		id.Name = "subtle"
		return true
	})

	return codecSyntax(body), approved
}

var codecReceiptDecisions = []codecDecision{
	{
		file: "receipt.go", function: "checkReuseRecord",
		body: `{
	if f.Status != "conflict" || f.Reason != reuseReason {
		return CodecError{invalidValue}
	}
	original, conflicting := f.OriginalInputCommitment.open(), f.ConflictingCommitment.open()
	if subtle.ConstantTimeCompare(original[:], conflicting[:]) == 1 {
		return CodecError{invalidValue}
	}
	return nil
}`,
		mutants: [][2]string{
			{"subtle.ConstantTimeCompare(original[:], conflicting[:]) == 1", "original == conflicting"},
			{"subtle.ConstantTimeCompare(original[:], conflicting[:]) == 1", "bytes.Equal(original[:], conflicting[:])"},
		},
	},
	{
		file: "signing.go", function: "NewEd25519Signer",
		body: `{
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
}`,
		mutants: [][2]string{
			{"subtle.ConstantTimeCompare(key, expanded) != 1", "!bytes.Equal(key, expanded)"},
			{"if subtle.ConstantTimeCompare(key, expanded) != 1", "if _ = subtle.ConstantTimeCompare(key, expanded); !bytes.Equal(key, expanded)"},
		},
	},
	{
		file: "signing.go", function: "ExpectOperation",
		body: `{
	if e.open == nil || c.open == nil {
		return ExpectedOperation{}, CodecError{invalidValue}
	}
	d, data := e.open(), c.open()
	if d.fields.Context.AccountID != data.binding.AccountID || d.fields.Context.OperationID != data.binding.OperationID ||
		subtle.ConstantTimeCompare(d.canonical, data.canonical) != 1 {
		return ExpectedOperation{}, CodecError{invalidScope}
	}
	return ExpectedOperation{seal(expectedOperationData{envelope: e, input: c})}, nil
}`,
		mutants: [][2]string{{"subtle.ConstantTimeCompare(d.canonical, data.canonical) != 1", "!bytes.Equal(d.canonical, data.canonical)"}},
	},
	{
		file: "signing.go", function: "compareCommitments",
		body: `{
	left, right := a.open(), b.open()
	return subtle.ConstantTimeCompare(left[:], right[:])
}`,
		mutants: [][2]string{
			{"return subtle.ConstantTimeCompare(left[:], right[:])", "if left == right { return 1 }; return 0"},
			{"return subtle.ConstantTimeCompare(left[:], right[:])", "if bytes.Equal(left[:], right[:]) { return 1 }; return 0"},
			{"return subtle.ConstantTimeCompare(left[:], right[:])", "_ = subtle.ConstantTimeCompare(left[:], right[:]); if left == right { return 1 }; return 0"},
			{"return subtle.ConstantTimeCompare(left[:], right[:])", "if left != right { return 0 }; return subtle.ConstantTimeCompare(left[:], right[:])"},
		},
	},
	{
		file: "signing.go", function: "checkSubjectAssertions",
		body: `{
	if !sameSubject(f.Subject, expected.Subject) || f.ComparisonKeyID != expected.KeyID ||
		compareCommitments(f.InputCommitment, expected.Input) != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}`,
		mutants: [][2]string{{"compareCommitments(f.InputCommitment, expected.Input) != 1", "f.InputCommitment.open() != expected.Input.open()"}},
	},
	{
		file: "signing.go", function: "CheckReceiptOperation",
		body: `{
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
}`,
		mutants: [][2]string{{
			"envelope, input := want.envelope.open().fields, want.input.open()",
			"envelope, input := want.envelope.open().fields, want.input.open(); if f.InputCommitment.open() != input.commitment.open() { return CodecError{expectationMismatch} }",
		}},
	},
	{
		file: "signing.go", function: "CheckReceiptSubject",
		body: `{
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
}`,
		mutants: [][2]string{{
			"return checkSubjectAssertions(r.open().body.fields, expected)",
			"if r.open().body.fields.InputCommitment.open() != expected.Input.open() { return CodecError{expectationMismatch} }; return checkSubjectAssertions(r.open().body.fields, expected)",
		}},
	},
	{
		file: "signing.go", function: "CheckReceiptResult",
		body: `{
	r := verifiedReceipt(h)
	if r.open == nil || expectedResult.open == nil {
		return CodecError{invalidValue}
	}
	f := r.open().body.fields
	if f.Status != "accepted" || f.Reason != "applied" || compareCommitments(*f.ResultCommitment, expectedResult) != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}`,
		mutants: [][2]string{{"compareCommitments(*f.ResultCommitment, expectedResult) != 1", "f.ResultCommitment.open() != expectedResult.open()"}},
	},
	{
		file: "signing.go", function: "CheckReuseOperation",
		body: `{
	r := verifiedReuse(h)
	if r.open == nil || expected.open == nil || originalInput.open == nil {
		return CodecError{invalidValue}
	}
	if err := checkComparisonKey(originalKey); err != nil {
		return err
	}
	f, want := r.open().body.fields, expected.open()
	envelope, input := want.envelope.open().fields, want.input.open()
	if !sameSubject(f.Subject, envelopeSubject(envelope)) || f.ComparisonKeyID != originalKey || input.binding.KeyID != originalKey {
		return CodecError{expectationMismatch}
	}
	originalMatch := compareCommitments(f.OriginalInputCommitment, originalInput)
	conflictingMatch := compareCommitments(f.ConflictingCommitment, input.commitment)
	if originalMatch&conflictingMatch != 1 {
		return CodecError{expectationMismatch}
	}
	return nil
}`,
		mutants: [][2]string{
			{"originalMatch := compareCommitments(f.OriginalInputCommitment, originalInput)", "originalMatch := 0; if f.OriginalInputCommitment.open() == originalInput.open() { originalMatch = 1 }"},
			{"conflictingMatch := compareCommitments(f.ConflictingCommitment, input.commitment)", "conflictingMatch := 0; if f.ConflictingCommitment.open() == input.commitment.open() { conflictingMatch = 1 }"},
			{"conflictingMatch := compareCommitments(f.ConflictingCommitment, input.commitment)", "if originalMatch != 1 { return CodecError{expectationMismatch} }; conflictingMatch := compareCommitments(f.ConflictingCommitment, input.commitment)"},
		},
	},
}
