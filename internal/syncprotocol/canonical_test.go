package syncprotocol

import (
	"bytes"
	"crypto/ed25519"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func codecVectorLimits() Limits {
	return Limits{
		MaxInputBytes: 65536, MaxCanonicalBytes: 65536, MaxDepth: 32, MaxNodes: 4096,
		MaxContainerMembers: 1024, MaxStringBytes: 8192, MaxNumberBytes: 4096,
		MaxCoefficientDigits: 4096, MaxAbsExponent: 1000000,
	}
}

func requireCodecFailure[T any](t *testing.T, got T, err error, want ErrorCode) {
	t.Helper()
	var failure CodecError
	if !errors.As(err, &failure) {
		t.Fatalf("expected CodecError with code %s", want)
	}
	if failure.Code() != want {
		t.Fatalf("wrong codec error code, want %s", want)
	}
	var zero T
	if !reflect.DeepEqual(got, zero) {
		t.Fatalf("failure with code %s returned a nonzero result", want)
	}
}

func requireCanonicalBytes(t *testing.T, got []byte, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatal("canonical encoding refused a valid value")
	}
	if string(got) != want {
		t.Fatal("canonical bytes differ from the literal oracle")
	}
}

func parseVectorValue(t *testing.T, raw string, limits Limits) Value {
	t.Helper()
	v, err := ParseTypedJSON([]byte(raw), limits)
	if err != nil {
		t.Fatal("typed parser refused valid JSON")
	}
	return v
}

func checkTypedVector(t *testing.T, raw, want string, limits Limits) {
	t.Helper()
	v := parseVectorValue(t, raw, limits)
	got, err := CanonicalTypedJSON(v, limits)
	requireCanonicalBytes(t, got, err, want)
}

func checkDecimalVector(t *testing.T, raw, want string, limits Limits) {
	t.Helper()
	d, err := ParseDecimal(raw, limits)
	if err != nil {
		t.Fatal("decimal parser refused a valid number")
	}
	got, err := d.CanonicalToken()
	if err != nil || got != want {
		t.Fatal("canonical decimal token differs from the literal oracle")
	}
}

func TestSyncDCanonicalEnvelopeVectors(t *testing.T) {
	testSyncDAdmissionVectors(t)
	limits := codecVectorLimits()
	t.Run("SemanticNormalization", testEnvelopeSemanticNormalization)
	t.Run("StrictShape", func(t *testing.T) {
		const e0 = `{"basis":{"dependencies":[],"object_generation":"00000000000000000000000000000003","prior":{"kind":"absent"}},` +
			`"context":{"account_id":"acct-a","actions":[{"action_id":"00000000000000000000000000000001","kind":"preferences.put","occurred_at":"2026-01-02T03:04:05.000006000Z"}],` +
			`"actor":{"access_profile":"full","agent_id":"agent-a","enrollment_generation_id":"enroll-a","grant_id":"grant-a","policy_revision_id":"policy-a","principal_id":"agent-a","principal_kind":"agent"},` +
			`"agent_id":"agent-a","capture_epoch":"1","incarnation":{"lifecycle_epoch":"0","restore_marker":"00000000000000000000000000000002"},"operation_id":"00000000000000000000000000000001",` +
			`"origin":{"installation_id":"install-a","origin_sequence":"0","replica_id":"replica-a","write_lineage_id":"lineage-a"},"realm_id":"realm-a"},` +
			`"envelope_version":1,"family":"preferences","kind":"preferences.put","payload":{"adapter_version":1,"document":{"schema":"witself.dashboard-prefs.v1","theme":"auto"}},"protocol_version":1,"schema_version":1}`
		for _, tc := range []struct {
			name string
			raw  string
			code ErrorCode
		}{
			{"DuplicateKind", e0[:len(e0)-1] + `,"kind":"preferences.put"}`, "duplicate_field"},
			{"EscapedDuplicateKind", e0[:len(e0)-1] + `,"ki\u006ed":"preferences.put"}`, "duplicate_field"},
			{"TrailingValue", e0 + ` {}`, "invalid_json"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v, err := ParseTypedJSON([]byte(tc.raw), limits)
				requireCodecFailure(t, v, err, tc.code)
				rejectWire(t, tc.raw, string(tc.code))
			})
		}
		t.Run("TypedLiterals", func(t *testing.T) {
			checkTypedVector(t, " \t\r\n"+`{ "yes" : true, "no" : false, "none" : null }`+"\n ", `{"no":false,"none":null,"yes":true}`, limits)
		})
		t.Run("Syntax", func(t *testing.T) {
			for _, tc := range []struct{ name, raw string }{
				{"Empty", ""}, {"BOM", "\ufeff0"}, {"Comment", `/*x*/0`},
				{"TrailingComma", `[0,]`}, {"BareKey", `{a:0}`}, {"BadEscape", `"\q"`},
				{"BareControl", "\"\x01\""}, {"ShortHexEscape", `"\u01"`}, {"NonJSONSpace", "0\u00a0"},
				{"VerticalTabBetweenValues", "[0,\v1]"}, {"MissingColon", `{"a" 0}`},
				{"MissingComma", `[0 1]`}, {"MissingKeyOpeningQuote", `{a":0}`},
				{"TruncatedSecondEscape", `"\ud800\u01`}, {"NonHexEscape", `"\u00g0"`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					v, err := ParseTypedJSON([]byte(tc.raw), limits)
					requireCodecFailure(t, v, err, "invalid_json")
					rejectWire(t, tc.raw, "invalid_json")
				})
			}
		})
		testEnvelopeStrictShape(t)
	})

	t.Run("UnicodeAndIdentifiers", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  []string
			want string
		}{
			{"SurrogatePair", []string{`"\ud83d\ude00"`, "\"\U0001f600\""}, "\"\U0001f600\""},
			{"SurrogateLowCeiling", []string{`"\ud800\udfff"`}, "\"\U000103ff\""},
			{"SurrogateHighCeiling", []string{`"\udbff\udc00"`}, "\"\U0010fc00\""},
			{"ByteKeyOrder", []string{`{"\ud800\udc00":1,"\ue000":2}`}, "{\"\ue000\":2,\"\U00010000\":1}"},
			{"Composed", []string{`"\u00e9"`, "\"\u00e9\""}, "\"\u00e9\""},
			{"Decomposed", []string{`"e\u0301"`}, "\"e\u0301\""},
			{"ControlAndLiteralScalars", []string{`"\b\t\n\f\r/\u2028<&"`}, `"\u0008\u0009\u000a\u000c\u000d/` + "\u2028" + `<&"`},
			{"AdditionalEscapes", []string{`"\/\u0000\u007F\u2029\"\\"`}, `"/\u0000` + "\x7f\u2029" + `\"\\"`},
			{"LiteralSpace", []string{`"a b"`}, `"a b"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, raw := range tc.raw {
					checkTypedVector(t, raw, tc.want, limits)
				}
			})
		}
		for _, tc := range []struct{ name, raw string }{
			{"InvalidUTF8", "\"\xc0\xaf\""}, {"UTF8Surrogate", "\"\xed\xa0\x80\""},
			{"HighSurrogate", `"\ud800"`}, {"LowSurrogate", `"\udc00"`},
			{"WrongSurrogatePair", `"\ud800\u0061"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v, err := ParseTypedJSON([]byte(tc.raw), limits)
				requireCodecFailure(t, v, err, "invalid_unicode")
			})
		}
		testEnvelopeIdentifierSpelling(t)
	})

	t.Run("ExactDecimals", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  []string
			want string
		}{
			{"fraction-tail", []string{"12.3400"}, "1234e-2"},
			{"exponent-cancels-fraction", []string{"1.2300e2"}, "123"},
			{"exponent-spelling", []string{"1e+003"}, "1e3"},
			{"fraction-leading-zeroes", []string{"0.00100"}, "1e-3"},
			{"zero", []string{"-0", "0.000", "-0e9", "-0.0e5"}, "0"},
			{"zero-uppercase-exponent", []string{"0E9"}, "0"},
			{"integer-tail", []string{"100"}, "1e2"},
			{"negative-coefficient", []string{"-0.01200"}, "-12e-3"},
			{"long-mantissa", []string{"12345678901234567890123456789.0123"}, "123456789012345678901234567890123e-4"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, raw := range tc.raw {
					checkDecimalVector(t, raw, tc.want, limits)
					checkTypedVector(t, raw, tc.want, limits)
				}
			})
		}
		t.Run("adjacent-large-integers", func(t *testing.T) {
			for _, n := range []string{"9007199254740993", "9007199254740992"} {
				checkDecimalVector(t, n, n, limits)
				checkTypedVector(t, n, n, limits)
			}
		})
		t.Run("typed-equality", func(t *testing.T) {
			checkTypedVector(t, `[1,1.0,1e0,"1"]`, `[1,1,1,"1"]`, limits)
			checkTypedVector(t, `"1"`, `"1"`, limits)
			checkTypedVector(t, `1`, `1`, limits)
		})
		t.Run("retained-lexeme", func(t *testing.T) {
			v := parseVectorValue(t, "10", limits)
			if v.open == nil || v.open().text != "10" {
				t.Fatal("typed number did not retain its original lexeme")
			}
			got, err := CanonicalTypedJSON(v, limits)
			requireCanonicalBytes(t, got, err, "1e1")
		})
		t.Run("invalid-utf8", func(t *testing.T) {
			d, err := ParseDecimal("1\xff", limits)
			requireCodecFailure(t, d, err, "invalid_unicode")
		})
		t.Run("scalar-whitespace", func(t *testing.T) {
			for _, spaced := range []string{" 1", "1\t"} {
				d, err := ParseDecimal(spaced, limits)
				requireCodecFailure(t, d, err, "invalid_json")
				checkTypedVector(t, spaced, "1", limits)
			}
		})
		t.Run("invalid-lexemes", func(t *testing.T) {
			for _, raw := range []string{"+1", "01", ".1", "1.", "1e", "1e+", "NaN", "Infinity", "-Infinity"} {
				t.Run(raw, func(t *testing.T) {
					d, err := ParseDecimal(raw, limits)
					requireCodecFailure(t, d, err, "invalid_json")
					v, err := ParseTypedJSON([]byte(raw), limits)
					requireCodecFailure(t, v, err, "invalid_json")
				})
			}
		})
		testEnvelopeCounterSpelling(t)
	})

	t.Run("ArraySetDistinction", func(t *testing.T) {
		t.Run("ordered-array", func(t *testing.T) {
			checkTypedVector(t, `["b","a"]`, `["b","a"]`, limits)
			checkTypedVector(t, `["a","b"]`, `["a","b"]`, limits)
		})
		for _, tc := range []struct{ name, first, second, want string }{
			{"declared-order", `"b"`, `"a"`, `["a","b"]`},
			{"ordered-children", `[2,1]`, `[1,2]`, `[[1,2],[2,1]]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				first, second := parseVectorValue(t, tc.first, limits), parseVectorValue(t, tc.second, limits)
				for _, order := range [][]Value{{first, second}, {second, first}} {
					got, err := CanonicalDeclaredSet(order, limits)
					requireCanonicalBytes(t, got, err, tc.want)
				}
			})
		}
		for _, tc := range []struct{ name, first, second string }{
			{"numeric-duplicate", `1`, `1.0`},
			{"object-duplicate", `{"b":2,"a":1}`, `{"a":1,"b":2.0}`},
			{"escaped-string-duplicate", `"a"`, `"\u0061"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				members := []Value{parseVectorValue(t, tc.first, limits), parseVectorValue(t, tc.second, limits)}
				got, err := CanonicalDeclaredSet(members, limits)
				requireCodecFailure(t, got, err, "duplicate_field")
			})
		}
		t.Run("empty-set", func(t *testing.T) {
			for _, members := range [][]Value{nil, {}} {
				got, err := CanonicalDeclaredSet(members, limits)
				requireCanonicalBytes(t, got, err, `[]`)
			}
		})
		testDependencyMemberBytes(t, limits)
	})

	t.Run("OwnershipAndDiagnostics", func(t *testing.T) {
		raw := []byte(`{"decoded-key":"decoded-value","number":12.34}`)
		const want = `{"decoded-key":"decoded-value","number":1234e-2}`
		v, err := ParseTypedJSON(raw, limits)
		if err != nil {
			t.Fatal("typed parser refused valid JSON")
		}
		clear(raw)
		got, err := CanonicalTypedJSON(v, limits)
		requireCanonicalBytes(t, got, err, want)
		clear(got)
		got, err = CanonicalTypedJSON(v, limits)
		requireCanonicalBytes(t, got, err, want)

		got, err = CanonicalTypedJSON(Value{}, limits)
		requireCodecFailure(t, got, err, "invalid_value")
		got, err = CanonicalDeclaredSet([]Value{{}}, limits)
		requireCodecFailure(t, got, err, "invalid_value")
		token, err := (Decimal{}).CanonicalToken()
		requireCodecFailure(t, token, err, "invalid_value")
		var failure CodecError
		if !errors.As(err, &failure) {
			t.Fatal("expected an inspectable value-free codec error")
		}
		for _, e := range []CodecError{{}, {code: 255}} {
			if e.Code() != "invalid_value" || e.Error() != "invalid_value" {
				t.Fatal("unchecked error did not report the invalid_value code")
			}
		}
		t.Run("SignatureInvalidCode", func(t *testing.T) {
			if (CodecError{code: signatureInvalid}).Code() != "signature_invalid" {
				t.Fatal("signature_invalid is missing from the closed error codes")
			}
		})
		t.Run("ReturnedErrorString", func(t *testing.T) {
			_, err := ParseTypedJSON([]byte("{"), limits)
			var failure CodecError
			if !errors.As(err, &failure) || failure.String() != "invalid_json" {
				t.Fatal("returned error String did not report the code")
			}
		})
		d, err := ParseDecimal("12.34", limits)
		if err != nil {
			t.Fatal("decimal parser refused a valid number")
		}
		for _, tc := range []struct {
			values []any
			want   string
		}{
			{[]any{v, &v, Value{}}, "Value"},
			{[]any{d, &d, Decimal{}}, "Decimal"},
			{[]any{limits, &limits, Limits{}}, "Limits"},
			{[]any{failure, &failure, CodecError{}, CodecError{code: 255}}, "invalid_value"},
			{[]any{CodecError{code: invalidJSON}}, "invalid_json"},
			{[]any{Timestamp{seal("2026-01-02T03:04:05.000006000Z")}, Timestamp{}}, "Timestamp"},
			{[]any{Commitment{seal([32]byte{23})}, Commitment{}}, "Commitment"},
			{[]any{LegacyBaselineAlias{seal([32]byte{39})}, LegacyBaselineAlias{}}, "LegacyBaselineAlias"},
		} {
			for _, value := range tc.values {
				for _, format := range []string{"%v", "%+v", "%#v", "%s", "%-40.1x"} {
					if fmt.Sprintf(format, value) != tc.want {
						t.Fatalf("diagnostic text for %s changed with format %q", tc.want, format)
					}
				}
			}
		}
	})
	t.Run("ExactScalars", func(t *testing.T) {
		t.Run("Timestamp", func(t *testing.T) {
			const wire = "2026-01-02T03:04:05.000006000Z"
			local := time.Date(2026, time.January, 1, 20, 4, 5, 6000, time.FixedZone("west", -7*60*60))
			got, err := NewTimestamp(local)
			if err != nil || got.open == nil || got.open() != wire {
				t.Fatal("timestamp differs from the literal UTC oracle")
			}
			for _, instant := range []string{wire, "0001-01-01T00:00:00.000000001Z", "9999-12-31T23:59:59.999999999Z", "2000-02-29T00:00:00.000000000Z"} {
				parsed, err := ParseTimestamp(instant)
				if err != nil || parsed.open == nil || parsed.open() != instant {
					t.Fatal("timestamp parser did not preserve a canonical instant")
				}
			}
			for _, instant := range []string{
				"0001-01-01T00:00:00.000000000Z", "0000-01-01T00:00:00.000000001Z", "10000-01-01T00:00:00.000000000Z",
				"1900-02-29T00:00:00.000000000Z", "2026-01-02T03:04:60.000006000Z", "2026-01-02T03:04:05,000006000Z",
				"2026-01-02T03:04:05.00000600Z", "2026-01-02T03:04:05.0000060000Z", "2026-01-02T03:04:05.000006000+00:00",
			} {
				parsed, err := ParseTimestamp(instant)
				requireCodecFailure(t, parsed, err, "invalid_value")
			}
			for _, instant := range []time.Time{{}, time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)} {
				got, err := NewTimestamp(instant)
				requireCodecFailure(t, got, err, "invalid_value")
			}
		})
		t.Run("Assertions", func(t *testing.T) {
			want := [32]byte{0: 23, 31: 39}
			raw := []byte{23, 31: 39}
			commitment, err := CommitmentFromBytes(raw)
			if err != nil {
				t.Fatal("valid commitment width was refused")
			}
			alias, err := LegacyBaselineAliasFromBytes(raw)
			if err != nil {
				t.Fatal("valid retained alias width was refused")
			}
			clear(raw)
			if commitment.open == nil || alias.open == nil || commitment.open() != want || alias.open() != want {
				t.Fatal("assertions lost owned bytes after caller mutation")
			}
			commitment, err = CommitmentFromBytes(raw)
			if err != nil || commitment.open == nil || commitment.open() != ([32]byte{}) {
				t.Fatal("zero-filled commitment did not create a valid assertion")
			}
			alias, err = LegacyBaselineAliasFromBytes(raw)
			if err != nil || alias.open == nil || alias.open() != ([32]byte{}) {
				t.Fatal("zero-filled retained alias did not create a valid assertion")
			}
			for _, size := range []int{31, 33} {
				commitment, err := CommitmentFromBytes(make([]byte, size))
				requireCodecFailure(t, commitment, err, "invalid_value")
				alias, err := LegacyBaselineAliasFromBytes(make([]byte, size))
				requireCodecFailure(t, alias, err, "invalid_value")
			}
			t.Run("EveryByte", func(t *testing.T) {
				want := [32]byte{
					11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26,
					27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42,
				}
				raw := want
				commitment, commitmentErr := CommitmentFromBytes(raw[:])
				alias, aliasErr := LegacyBaselineAliasFromBytes(raw[:])
				clear(raw[:])
				if commitmentErr != nil || aliasErr != nil || commitment.open == nil || alias.open == nil || commitment.open() != want || alias.open() != want {
					t.Fatal("fixed assertions did not keep all 32 owned bytes")
				}
			})
		})
	})
}

func TestSyncDCodecResourceBounds(t *testing.T) {
	l0 := codecVectorLimits()
	for _, tc := range []struct {
		name, exact, excess, want string
		exactLimit, excessLimit   int
		set                       func(*Limits, int)
		code                      ErrorCode
	}{
		{"RawBytes", "0" + strings.Repeat(" ", 15), "0" + strings.Repeat(" ", 16), "0", 16, 16, func(l *Limits, n int) { l.MaxInputBytes = n }, "input_limit"},
		{"Depth", `[[0]]`, `[[0]]`, `[[0]]`, 3, 2, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
		{"Nodes", `[0,0]`, `[0,0]`, `[0,0]`, 3, 2, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
		{"Members", `[0,0]`, `[0,0,0]`, `[0,0]`, 2, 2, func(l *Limits, n int) { l.MaxContainerMembers = n }, "member_limit"},
		{"KeysAsNodes", `{"a":0}`, `{"a":0}`, `{"a":0}`, 3, 2, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
		{"DecodedString", `"\u0061bcd"`, `"abcde"`, `"abcd"`, 4, 4, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
		{"DecodedKey", `{"\u0061bcd":0}`, `{"abcde":0}`, `{"abcd":0}`, 4, 4, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
		{"ObjectMembers", `{"a":0,"b":0}`, `{"a":0,"b":0,"c":0}`, `{"a":0,"b":0}`, 2, 2, func(l *Limits, n int) { l.MaxContainerMembers = n }, "member_limit"},
		{"DecodedUTF8Bytes", `"\ud83d\ude00"`, "\"\U0001f600x\"", "\"\U0001f600\"", 4, 4, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
		{"DecodedUTF8Parse", `"é"`, `"é"`, `"é"`, 2, 1, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := l0
			tc.set(&limits, tc.exactLimit)
			checkTypedVector(t, tc.exact, tc.want, limits)
			tc.set(&limits, tc.excessLimit)
			v, err := ParseTypedJSON([]byte(tc.excess), limits)
			requireCodecFailure(t, v, err, tc.code)
		})
	}
	t.Run("DecimalInputBytes", func(t *testing.T) {
		limits := l0
		limits.MaxInputBytes = 1
		d, err := ParseDecimal("10", limits)
		requireCodecFailure(t, d, err, "input_limit")
	})
	t.Run("CanonicalBytes", func(t *testing.T) {
		limits := l0
		limits.MaxCanonicalBytes = 6
		checkTypedVector(t, `"abcd"`, `"abcd"`, limits)
		limits.MaxCanonicalBytes = 5
		v := parseVectorValue(t, `"abcd"`, limits)
		got, err := CanonicalTypedJSON(v, limits)
		requireCodecFailure(t, got, err, "canonical_limit")
	})
	for _, tc := range []struct {
		name, exact, excess, want string
		set                       func(*Limits, int)
	}{
		{"NumberLexeme", "1234", "12345", "1234", func(l *Limits, n int) { l.MaxNumberBytes = n }},
		{"Coefficient", "0.123", "0.1234", "123e-3", func(l *Limits, n int) { l.MaxCoefficientDigits = n }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := l0
			tc.set(&limits, 4)
			checkDecimalVector(t, tc.exact, tc.want, limits)
			d, err := ParseDecimal(tc.excess, limits)
			requireCodecFailure(t, d, err, "number_limit")
		})
	}
	t.Run("ExponentBoundary", func(t *testing.T) {
		for _, raw := range []string{"1e1000000", "1e-1000000"} {
			checkDecimalVector(t, raw, raw, l0)
			checkTypedVector(t, raw, raw, l0)
		}
		// The final two lexemes isolate the lexical check: each would adjust to a magnitude of 1,000,000.
		for _, raw := range []string{
			"1e1000001", "0e1000001", "10e1000000", "0.0e-1000000",
			"1.1e1000001", "10e-1000001",
		} {
			d, err := ParseDecimal(raw, l0)
			requireCodecFailure(t, d, err, "exponent_limit")
			v, err := ParseTypedJSON([]byte(raw), l0)
			requireCodecFailure(t, v, err, "exponent_limit")
		}
	})
	t.Run("AdjustedCancellation", func(t *testing.T) {
		checkDecimalVector(t, "10.0e-1000000", "1e-999999", l0)
		checkTypedVector(t, "10.0e-1000000", "1e-999999", l0)
	})
	testDeclaredSetBounds(t, l0)
	testEnvelopeBounds(t, l0)
	testInvalidCodecLimits(t, l0)
	testCodecStagePrecedence(t, l0)
	testReceiptTransportBounds(t, l0)
	t.Run("SignTransportBudget", testSignTransportBudget)
	testRefusalConstructorBounds(t, l0)
}

func testDependencyMemberBytes(t *testing.T, limits Limits) {
	t.Helper()
	const operationP = `{"id":"00000000000000000000000000000004","kind":"operation"}`
	const operationI8 = `{"id":"00000000000000000000000000000008","kind":"operation"}`
	const operationB = `{"id":"00000000000000000000000000000006","kind":"operation"}`
	const baselineB = `{"id":"00000000000000000000000000000006","kind":"baseline_revision"}`
	p := parseVectorValue(t, operationP, limits)
	i8 := parseVectorValue(t, operationI8, limits)
	t.Run("dependency-permutation", func(t *testing.T) {
		for _, order := range [][]Value{{p, i8}, {i8, p}} {
			got, err := CanonicalDeclaredSet(order, limits)
			requireCanonicalBytes(t, got, err, `[`+operationP+`,`+operationI8+`]`)
		}
		testEnvelopeDependencyPermutation(t)
	})
	t.Run("duplicate-dependency", func(t *testing.T) {
		got, err := CanonicalDeclaredSet([]Value{p, i8, p}, limits)
		requireCodecFailure(t, got, err, "duplicate_field")
		testEnvelopeDuplicateDependency(t)
	})
	t.Run("typed-dependency-distinction", func(t *testing.T) {
		members := []Value{parseVectorValue(t, operationB, limits), parseVectorValue(t, baselineB, limits)}
		got, err := CanonicalDeclaredSet(members, limits)
		requireCanonicalBytes(t, got, err, `[`+baselineB+`,`+operationB+`]`)
		testEnvelopeTypedDependencyDistinction(t)
	})
}

func testDeclaredSetBounds(t *testing.T, l0 Limits) {
	t.Helper()
	const operation = `{"id":"00000000000000000000000000000004","kind":"operation"}`
	const revision = `{"id":"00000000000000000000000000000006","kind":"baseline_revision"}`
	const d1 = `[` + operation + `,` + revision + `]`
	if len(d1) != 131 {
		t.Fatal("contract D1 literal is not 131 bytes")
	}
	members := []Value{parseVectorValue(t, revision, l0), parseVectorValue(t, operation, l0)}
	for _, tc := range []struct {
		name string
		cap  int
		set  func(*Limits, int)
		code ErrorCode
	}{
		{"DependencySetInput", 131, func(l *Limits, n int) { l.MaxInputBytes = n }, "input_limit"},
		{"DependencySetOutput", 131, func(l *Limits, n int) { l.MaxCanonicalBytes = n }, "canonical_limit"},
		{"DependencySetNodes", 11, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
		{"DependencySetDepth", 3, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := l0
			tc.set(&limits, tc.cap)
			got, err := CanonicalDeclaredSet(members, limits)
			requireCanonicalBytes(t, got, err, d1)
			tc.set(&limits, tc.cap-1)
			got, err = CanonicalDeclaredSet(members, limits)
			requireCodecFailure(t, got, err, tc.code)
		})
	}
	t.Run("SetDelimiters", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			set  func(*Limits, int)
			code ErrorCode
		}{
			{"Input", func(l *Limits, n int) { l.MaxInputBytes = n }, "input_limit"},
			{"Canonical", func(l *Limits, n int) { l.MaxCanonicalBytes = n }, "canonical_limit"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				limits := l0
				tc.set(&limits, 2)
				got, err := CanonicalDeclaredSet(nil, limits)
				requireCanonicalBytes(t, got, err, `[]`)
				tc.set(&limits, 1)
				got, err = CanonicalDeclaredSet(nil, limits)
				requireCodecFailure(t, got, err, tc.code)
			})
		}
	})
	t.Run("DeclaredSetWidth", func(t *testing.T) {
		limits := l0
		limits.MaxContainerMembers = 2
		got, err := CanonicalDeclaredSet(members, limits)
		requireCanonicalBytes(t, got, err, d1)
		got, err = CanonicalDeclaredSet([]Value{{}, members[0], members[1]}, limits)
		requireCodecFailure(t, got, err, "member_limit")
	})
}

func testInvalidCodecLimits(t *testing.T, l0 Limits) {
	t.Helper()
	t.Run("InvalidLimits", func(t *testing.T) {
		for _, field := range []struct {
			name string
			cap  int
			set  func(*Limits, int)
		}{
			{"MaxInputBytes", 65536, func(l *Limits, n int) { l.MaxInputBytes = n }},
			{"MaxCanonicalBytes", 65536, func(l *Limits, n int) { l.MaxCanonicalBytes = n }},
			{"MaxDepth", 32, func(l *Limits, n int) { l.MaxDepth = n }},
			{"MaxNodes", 4096, func(l *Limits, n int) { l.MaxNodes = n }},
			{"MaxContainerMembers", 1024, func(l *Limits, n int) { l.MaxContainerMembers = n }},
			{"MaxStringBytes", 8192, func(l *Limits, n int) { l.MaxStringBytes = n }},
			{"MaxNumberBytes", 4096, func(l *Limits, n int) { l.MaxNumberBytes = n }},
			{"MaxCoefficientDigits", 4096, func(l *Limits, n int) { l.MaxCoefficientDigits = n }},
			{"MaxAbsExponent", 1000000, func(l *Limits, n int) { l.MaxAbsExponent = n }},
		} {
			t.Run(field.name, func(t *testing.T) {
				for _, tc := range []struct {
					name string
					n    int
				}{{"Zero", 0}, {"Negative", -1}, {"OverCeiling", field.cap + 1}} {
					t.Run(tc.name, func(t *testing.T) {
						limits := l0
						field.set(&limits, tc.n)
						v, err := ParseTypedJSON([]byte{0xff}, limits)
						requireCodecFailure(t, v, err, "invalid_limits")
						d, err := ParseDecimal("+", limits)
						requireCodecFailure(t, d, err, "invalid_limits")
						got, err := CanonicalTypedJSON(Value{}, limits)
						requireCodecFailure(t, got, err, "invalid_limits")
						got, err = CanonicalDeclaredSet([]Value{{}}, limits)
						requireCodecFailure(t, got, err, "invalid_limits")
						testEnvelopeInvalidLimits(t, limits)
						testReceiptInvalidLimits(t, limits)
						testSigningInvalidLimits(t, limits)
					})
				}
			})
		}
	})
}

func testCodecStagePrecedence(t *testing.T, l0 Limits) {
	t.Helper()
	t.Run("EncoderRechecks", func(t *testing.T) {
		for _, tc := range []struct {
			name, oracle string
			cap          int
			set          func(*Limits, int)
			code         ErrorCode
		}{
			{"Depth", `{"a":[0]}`, 3, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
			{"Nodes", `{"a":0}`, 3, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
			{"Members", `[0,0]`, 2, func(l *Limits, n int) { l.MaxContainerMembers = n }, "member_limit"},
			{"String", `{"abcd":0}`, 4, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
			{"DecodedUTF8", `"é"`, 2, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
			{"NumberLexeme", `99e-5`, 5, func(l *Limits, n int) { l.MaxNumberBytes = n }, "number_limit"},
			{"Coefficient", `99e-5`, 2, func(l *Limits, n int) { l.MaxCoefficientDigits = n }, "number_limit"},
			{"Exponent", `99e-5`, 5, func(l *Limits, n int) { l.MaxAbsExponent = n }, "exponent_limit"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v := parseVectorValue(t, tc.oracle, l0)
				limits := l0
				tc.set(&limits, tc.cap)
				got, err := CanonicalTypedJSON(v, limits)
				requireCanonicalBytes(t, got, err, tc.oracle)
				tc.set(&limits, tc.cap-1)
				got, err = CanonicalTypedJSON(v, limits)
				requireCodecFailure(t, got, err, tc.code)
			})
		}
		limits := l0
		limits.MaxInputBytes = 1
		limits.MaxNumberBytes = 5
		limits.MaxCoefficientDigits = 2
		v := parseVectorValue(t, "0.00099", l0)
		got, err := CanonicalTypedJSON(v, limits)
		requireCanonicalBytes(t, got, err, "99e-5")
	})
	t.Run("DecimalCanonicalBytes", func(t *testing.T) {
		limits := l0
		limits.MaxCanonicalBytes = 4
		checkDecimalVector(t, "0.01", "1e-2", limits)
		limits.MaxCanonicalBytes = 3
		d, err := ParseDecimal("0.01", limits)
		requireCodecFailure(t, d, err, "canonical_limit")
	})
	t.Run("RawAndCanonicalNumberLexeme", func(t *testing.T) {
		limits := l0
		limits.MaxNumberBytes = 4
		v := parseVectorValue(t, "1230", limits)
		got, err := CanonicalTypedJSON(v, limits)
		requireCodecFailure(t, got, err, "number_limit")
		limits.MaxNumberBytes = 5
		got, err = CanonicalTypedJSON(v, limits)
		requireCanonicalBytes(t, got, err, "123e1")
	})
	t.Run("StagePrecedence", func(t *testing.T) {
		for _, tc := range []struct {
			name, raw string
			change    func(*Limits)
			code      ErrorCode
		}{
			{"InputBeforeUnicode", "0\xff", func(l *Limits) { l.MaxInputBytes = 1 }, "input_limit"},
			{"DepthBeforeNodes", "[0]", func(l *Limits) { l.MaxDepth, l.MaxNodes = 1, 1 }, "depth_limit"},
			{"MemberBeforeChild", "[0,?]", func(l *Limits) { l.MaxContainerMembers = 1 }, "member_limit"},
			{"DuplicateBeforeValue", `{"a":0,"\u0061":?}`, func(*Limits) {}, "duplicate_field"},
			{"NumberGrammarBeforeWidth", "123e+", func(l *Limits) { l.MaxNumberBytes = 1 }, "invalid_json"},
			{"NumberWidthBeforeExponent", "123e1000001", func(l *Limits) { l.MaxNumberBytes = 3 }, "number_limit"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				limits := l0
				tc.change(&limits)
				v, err := ParseTypedJSON([]byte(tc.raw), limits)
				requireCodecFailure(t, v, err, tc.code)
			})
		}
	})
	t.Run("SetStagePrecedence", func(t *testing.T) {
		one := parseVectorValue(t, "1", l0)
		same := parseVectorValue(t, "1.0", l0)
		two := parseVectorValue(t, "2", l0)
		limits := l0
		limits.MaxCanonicalBytes = 4
		got, err := CanonicalDeclaredSet([]Value{one, same}, limits)
		requireCodecFailure(t, got, err, "duplicate_field")
		limits = l0
		limits.MaxInputBytes = 6
		got, err = CanonicalDeclaredSet([]Value{one, same, two}, limits)
		requireCodecFailure(t, got, err, "input_limit")
	})
}

func TestSyncDPreDescentDepth(t *testing.T) {
	limits := codecVectorLimits()
	ceiling := strings.Repeat("[", 31) + "0" + strings.Repeat("]", 31)
	t.Run("ParserDepthCeiling", func(t *testing.T) {
		checkTypedVector(t, ceiling, ceiling, limits)
		v, err := ParseTypedJSON([]byte("["+ceiling+"]"), limits)
		requireCodecFailure(t, v, err, "depth_limit")
		v, err = ParseTypedJSON([]byte(strings.Repeat("[", 32)), limits)
		requireCodecFailure(t, v, err, "invalid_json")
	})
	t.Run("EncoderDepthCeiling", func(t *testing.T) {
		v := parseVectorValue(t, ceiling, limits)
		over := Value{seal(valueData{kind: '[', array: []Value{v}})}
		got, err := CanonicalTypedJSON(over, limits)
		requireCodecFailure(t, got, err, "depth_limit")
	})
	t.Run("ParserEnteredWithNodeCharged", func(t *testing.T) {
		p := scanState{raw: "0", limits: limits, nodes: limits.MaxNodes - 1}
		if err := p.chargeValue(limits.MaxDepth); err != nil {
			t.Fatal("parser refused the final allowed node before entry")
		}
		v, err := p.value(limits.MaxDepth)
		if err != nil || p.nodes != limits.MaxNodes {
			t.Fatal("parser value entry charged an already charged node")
		}
		got, err := CanonicalTypedJSON(v, limits)
		requireCanonicalBytes(t, got, err, "0")
	})
	t.Run("EncoderEnteredWithNodeCharged", func(t *testing.T) {
		v := parseVectorValue(t, "0", limits)
		e := encodeState{
			limits: limits, budget: limits.MaxCanonicalBytes, nodes: limits.MaxNodes - 1, excess: canonicalLimit,
		}
		if err := chargeNode(limits, &e.nodes, limits.MaxDepth); err != nil {
			t.Fatal("encoder refused the final allowed node before entry")
		}
		if err := e.value(v, limits.MaxDepth); err != nil || e.nodes != limits.MaxNodes {
			t.Fatal("encoder value entry charged an already charged node")
		}
		requireCanonicalBytes(t, e.out, nil, "0")
	})
}

func TestSyncDTightEmissionBeforeWork(t *testing.T) {
	t.Run("StringLengthBeforeUTF8", func(t *testing.T) {
		limits := codecVectorLimits()
		limits.MaxStringBytes = 1
		invalid := Value{seal(valueData{kind: '"', text: "\xff\xff"})}
		got, err := CanonicalTypedJSON(invalid, limits)
		requireCodecFailure(t, got, err, "string_limit")
		limits.MaxStringBytes++
		got, err = CanonicalTypedJSON(invalid, limits)
		requireCodecFailure(t, got, err, "invalid_unicode")
	})
	t.Run("NumberWidthBeforeSpelling", func(t *testing.T) {
		limits := codecVectorLimits()
		raw := "-" + strings.Repeat("7", 4090) + "e-1"
		v := parseVectorValue(t, raw, limits)
		limits.MaxNumberBytes = len(raw) - 1
		e := encodeState{limits: limits, budget: limits.MaxCanonicalBytes, nodes: 1, excess: canonicalLimit}
		if allocs := testing.AllocsPerRun(8, func() {
			if err := e.value(v, 1); err != (CodecError{numberLimit}) || len(e.out) != 0 {
				t.Fatal("encoder did not refuse the too-wide number before output")
			}
		}); allocs != 0 {
			t.Fatal("encoder allocated a spelling for a too-wide number")
		}
	})
	t.Run("FirstObjectKeyBeforeSorting", func(t *testing.T) {
		var raw strings.Builder
		raw.WriteByte('{')
		for i := range 1023 {
			if i > 0 {
				raw.WriteByte(',')
			}
			fmt.Fprintf(&raw, `"%04d":0`, i)
		}
		raw.WriteByte('}')
		limits := codecVectorLimits()
		v := parseVectorValue(t, raw.String(), limits)
		for _, tc := range []struct {
			name string
			set  func(*Limits)
			code codecCode
		}{
			{"Depth", func(l *Limits) { l.MaxDepth = 1 }, depthLimit},
			{"Nodes", func(l *Limits) { l.MaxNodes = 1 }, nodeLimit},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tight := limits
				tc.set(&tight)
				e := encodeState{
					limits: tight, budget: tight.MaxCanonicalBytes, nodes: 1, excess: canonicalLimit,
					out: make([]byte, 0, 1),
				}
				if allocs := testing.AllocsPerRun(8, func() {
					e.out = e.out[:0]
					if err := e.value(v, 1); err != (CodecError{tc.code}) || string(e.out) != "{" {
						t.Fatal("encoder did not refuse the first object key")
					}
				}); allocs != 0 {
					t.Fatal("encoder allocated a key slice before refusing the first object key")
				}
			})
		}
	})
}

func TestSyncDSealedPayloadDiagnostics(t *testing.T) {
	t.Run("UnsealedControl", testSealedPayloadDiagnosticControl)
	testEnvelopeSealedPayloads(t)
	limits := codecVectorLimits()
	t.Run("Value", func(t *testing.T) {
		const (
			rootString = "saffron-moth-in-an-arc"
			rootNumber = "-5.4760183279000E-0871237"
			arrayLeaf  = "coral-ibis-in-a-field"
			objectKey  = "cedar-shrew-on-a-ridge"
			objectLeaf = "ochre-tern-by-a-pool"
		)
		assertSealedDiagnostics(t, parseVectorValue(t, `"`+rootString+`"`, limits),
			diagnosticText("string", rootString))
		assertSealedDiagnostics(t, parseVectorValue(t, rootNumber, limits),
			diagnosticText("number lexeme", rootNumber),
			diagnosticText("number coefficient", "54760183279"),
			diagnosticText("number exponent", "-871247"))
		assertSealedDiagnostics(t, parseVectorValue(t, `["`+arrayLeaf+`"]`, limits),
			diagnosticText("array member", arrayLeaf))
		assertSealedDiagnostics(t, parseVectorValue(t, `{"`+objectKey+`":"`+objectLeaf+`"}`, limits),
			diagnosticText("object key", objectKey), diagnosticText("object value", objectLeaf))
	})

	t.Run("Decimal", func(t *testing.T) {
		decimal, err := ParseDecimal("-7058314029856431.0E-0734821", limits)
		if err != nil {
			t.Fatal("decimal canary construction failed")
		}
		assertSealedDiagnostics(t, decimal,
			diagnosticText("coefficient", "7058314029856431"),
			diagnosticText("exponent", "-734821"))
	})

	t.Run("Timestamp", func(t *testing.T) {
		const wire = "2087-06-25T17:43:58.274629531Z"
		stamp, err := ParseTimestamp(wire)
		if err != nil {
			t.Fatal("timestamp canary construction failed")
		}
		assertSealedDiagnostics(t, stamp, diagnosticText("wire instant", wire))
	})

	t.Run("Commitment", func(t *testing.T) {
		raw := []byte("violet-marten-under-winter-stars")
		commitment, err := CommitmentFromBytes(raw)
		if err != nil {
			t.Fatal("commitment canary construction failed")
		}
		assertSealedDiagnostics(t, commitment, diagnosticBytes("commitment bytes", [32]byte(raw)))
	})

	t.Run("LegacyBaselineAlias", func(t *testing.T) {
		raw := []byte("copper-badger-beyond-summer-dusk")
		alias, err := LegacyBaselineAliasFromBytes(raw)
		if err != nil {
			t.Fatal("retained alias canary construction failed")
		}
		assertSealedDiagnostics(t, alias, diagnosticBytes("retained alias bytes", [32]byte(raw)))
	})

	t.Run("CodecError", func(t *testing.T) {
		const raw = "indigo-heron-above-a-waterfall"
		got, err := ParseTypedJSON([]byte(raw), limits)
		requireCodecFailure(t, got, err, "invalid_json")
		failure, ok := err.(CodecError)
		if !ok {
			t.Fatal("parser failed to return a concrete codec error")
		}
		assertSealedDiagnostics(t, failure, diagnosticText("refused input", raw))
	})

	t.Run("PublicScalarsAndLimits", func(t *testing.T) {
		// ErrorCode is a documented public scalar and Limits is public configuration.
		const code = ErrorCode("invalid_identifier")
		assertSealedDiagnostics(t, code)
		assertSealedDiagnostics(t, limits)
		if fmt.Sprint(code) != "invalid_identifier" || fmt.Sprint(limits) != "Limits" {
			t.Fatal("public code or limits changed its fixed rendering")
		}
		out, err := json.Marshal(limits)
		if err != nil || !bytes.Contains(out, []byte(`"MaxInputBytes":65536`)) {
			t.Fatal("public limit stopped being visible to JSON")
		}
	})
}

type diagnosticCanary struct {
	position string
	forms    []string
}

func diagnosticText(position, marker string) diagnosticCanary {
	return diagnosticCanary{position, []string{
		marker, fmt.Sprintf("%x", marker), fmt.Sprintf("%X", marker),
		fmt.Sprintf("% x", marker), fmt.Sprintf("% X", marker),
	}}
}

func diagnosticBytes(position string, raw [32]byte) diagnosticCanary {
	needle := diagnosticText(position, string(raw[:]))
	// fmt also renders reflected byte arrays element by element.
	for _, verb := range []string{"v", "#v", "b", "c", "d", "o", "O", "U"} {
		form := fmt.Sprintf("%"+verb, raw)
		if verb == "#v" {
			form = strings.TrimPrefix(form, "[32]uint8")
		}
		needle.forms = append(needle.forms, form)
	}
	return needle
}

type diagnosticOuterError[T any] struct{ hidden T }

func (diagnosticOuterError[T]) Error() string { return "outer diagnostic error" }

func assertSealedDiagnostics[T any](t *testing.T, value T, canaries ...diagnosticCanary) {
	t.Helper()
	hidden := struct{ field T }{value}
	hiddenPointer := struct{ field *T }{&value}
	hiddenInterface := struct{ field any }{value}
	hiddenInterfacePointer := struct{ field any }{&value}
	operands := []struct {
		name  string
		value any
	}{
		{"value", value},
		{"pointer", &value},
		{"hidden value", hidden},
		{"hidden pointer", hiddenPointer},
		{"hidden interface", hiddenInterface},
		{"hidden pointer in interface", hiddenInterfacePointer},
		{"hidden slice", struct{ field []T }{[]T{value}}},
		{"hidden map", struct{ field map[string]T }{map[string]T{"entry": value}}},
		{"hidden array", struct{ field [1]T }{[1]T{value}}},
		{"nested hidden fields", struct{ outer struct{ field T } }{hidden}},
		{"pointer to hidden field wrapper", &hidden},
		{"slice of hidden field wrappers", []struct{ field T }{hidden}},
		{"map of hidden field wrappers", map[string]struct{ field T }{"entry": hidden}},
		{"direct slice", []T{value}},
		{"direct map", map[string]T{"entry": value}},
		{"visible field", struct{ Field T }{value}},
		{"visible pointer field", struct{ Field *T }{&value}},
		{"reflected hidden value", reflect.ValueOf(hidden).Field(0)},
		{"reflected hidden pointer", reflect.ValueOf(hiddenPointer).Field(0)},
		{"external error containing hidden value", diagnosticOuterError[T]{value}},
	}
	verbs := []string{
		"v", "+v", "#v", "T", "%", "t", "b", "c", "d", "o", "O", "q", "x", "X", "U",
		"e", "E", "f", "F", "g", "G", "s", "p", "w",
		"#p", "+q", "#q", "#U", " x", " X", "-40.19s", "020.3v",
		"j", "k", "z", "☃",
	}
	for _, operand := range operands {
		for _, verb := range verbs {
			format := "%" + verb
			assertDiagnosticOutput(t, operand.name, "Sprintf", format, fmt.Sprintf(format, operand.value), canaries)
			err := fmt.Errorf(format, operand.value)
			assertDiagnosticOutput(t, operand.name, "Errorf.Error", format, err.Error(), canaries)
			detail := fmt.Sprintf("%#v", err)
			assertDiagnosticOutput(t, operand.name, "Errorf reflected", format, detail, canaries)
		}
		assertDiagnosticOutput(t, operand.name, "Sprint", "", fmt.Sprint(operand.value), canaries)
		assertDiagnosticOutput(t, operand.name, "Sprintln", "", fmt.Sprintln(operand.value), canaries)
		encoded, err := json.Marshal(operand.value)
		checkDiagnosticEncoding(t, operand.name, "JSON", encoded, err, canaries)
		var buf bytes.Buffer
		err = gob.NewEncoder(&buf).Encode(operand.value)
		checkDiagnosticEncoding(t, operand.name, "gob", buf.Bytes(), err, canaries)
	}
}

func checkDiagnosticEncoding(t *testing.T, shape, sink string, out []byte, err error, canaries []diagnosticCanary) {
	t.Helper()
	assertDiagnosticOutput(t, shape, sink, "", string(out), canaries)
	if err != nil {
		assertDiagnosticOutput(t, shape, sink+" error", "", err.Error(), canaries)
	}
}

func assertDiagnosticOutput(t *testing.T, shape, sink, format, out string, canaries []diagnosticCanary) {
	t.Helper()
	for _, canary := range canaries {
		for _, form := range canary.forms {
			if strings.Contains(out, form) {
				t.Fatalf("%s leaked %s through %s with format %q", shape, canary.position, sink, format)
			}
		}
	}
}

type diagnosticUnsealedControl struct{ Payload string }

func (diagnosticUnsealedControl) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte("unsealed control"))
}

func testSealedPayloadDiagnosticControl(t *testing.T) {
	const marker = "plum-sparrow-at-the-stone-gate"
	control := diagnosticUnsealedControl{marker}
	hidden := struct{ field diagnosticUnsealedControl }{control}
	if fmt.Sprint(control) != "unsealed control" {
		t.Fatal("negative control formatter was not called")
	}
	for _, tt := range []struct {
		verb    string
		operand any
	}{
		{"p", control},
		{"#v", hidden},
	} {
		format := "%" + tt.verb
		if !strings.Contains(fmt.Sprintf(format, tt.operand), marker) {
			t.Fatalf("negative control did not show the fmt bypass for %q", format)
		}
	}
	badWrap := "%" + string(rune('w'))
	if !strings.Contains(fmt.Errorf(badWrap, control).Error(), marker) ||
		!strings.Contains(fmt.Sprint(hidden), marker) || !strings.Contains(fmt.Sprintln(hidden), marker) {
		t.Fatal("negative control did not show the formatting bypass")
	}
	encoded, err := json.Marshal(control)
	if err != nil || !bytes.Contains(encoded, []byte(marker)) {
		t.Fatal("negative control did not show the JSON payload")
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(control); err != nil || !bytes.Contains(buf.Bytes(), []byte(marker)) {
		t.Fatal("negative control did not show the gob payload")
	}
}

func TestSyncDSealedPayloadStructure(t *testing.T) {
	testReceiptSealedStructure(t)
	for _, value := range []any{Value{}, Decimal{}, Timestamp{}, Commitment{}, LegacyBaselineAlias{}, Envelope{}, Prior{}, ComputedInput{}} {
		typ := reflect.TypeOf(value)
		t.Run(typ.Name(), func(t *testing.T) {
			if typ.Kind() != reflect.Struct || typ.NumField() != 1 {
				t.Fatal("payload wrapper must have exactly one field")
			}
			field := typ.Field(0)
			storage := field.Type
			if field.IsExported() || storage.Kind() != reflect.Struct || storage.PkgPath() != typ.PkgPath() ||
				!strings.HasPrefix(storage.Name(), "sealed[") || storage.NumField() != 1 {
				t.Fatal("payload wrapper must hold only the private sealed helper")
			}
			open := storage.Field(0)
			if open.Name != "open" || open.IsExported() || open.Type.Kind() != reflect.Func ||
				open.Type.NumIn() != 0 || open.Type.NumOut() != 1 || open.Type.IsVariadic() {
				t.Fatal("sealed helper must hold only a private zero-argument opener")
			}
			if !reflect.ValueOf(value).Field(0).Field(0).IsNil() {
				t.Fatal("zero payload wrapper must have no opener")
			}
		})
	}
	if reflect.TypeOf(hmacSHA256(nil)).Kind() != reflect.Func {
		t.Fatal("built-in MAC provider must store its key in a closure")
	}
	if reflect.TypeOf(ed25519Signer(nil)).Kind() != reflect.Func {
		t.Fatal("built-in signer must store its key in a closure")
	}
	errType := reflect.TypeOf(CodecError{})
	if !errType.Comparable() || errType.NumField() != 1 || errType.Field(0).IsExported() ||
		(errType.Field(0).Type.Kind() != reflect.Uint8 && errType.Field(0).Type.Kind() != reflect.Int8) {
		t.Fatal("CodecError must hold only one private, comparable, small integer")
	}
	limitsType := reflect.TypeOf(Limits{})
	if limitsType.NumField() != 9 {
		t.Fatal("Limits must hold exactly nine public integers")
	}
	for i := range limitsType.NumField() {
		if field := limitsType.Field(i); !field.IsExported() || field.Type.Kind() != reflect.Int {
			t.Fatal("Limits must hold only public integers")
		}
	}
	if reflect.TypeOf(ErrorCode("")).Kind() != reflect.String {
		t.Fatal("ErrorCode must retain its public scalar representation")
	}
}

// Rows a second independent look found unpinned. Each fails when its guard is changed.
func TestSyncDCanonicalEdgeRows(t *testing.T) {
	limits := codecVectorLimits()
	t.Run("StringOfOneSpace", func(t *testing.T) {
		checkTypedVector(t, `" "`, `" "`, limits)
		checkTypedVector(t, `"  a  "`, `"  a  "`, limits)
	})
	t.Run("EmptyObject", func(t *testing.T) {
		checkTypedVector(t, `{}`, `{}`, limits)
		checkTypedVector(t, `[{},[]]`, `[{},[]]`, limits)
	})
	t.Run("EmptyObjectAtNodeLimit", func(t *testing.T) {
		tight := limits
		tight.MaxNodes = 1
		got, err := CanonicalTypedJSON(parseVectorValue(t, `{}`, limits), tight)
		requireCanonicalBytes(t, got, err, `{}`)
	})
	t.Run("EveryErrorCode", func(t *testing.T) {
		// The closed list in the contract's order: the stored index of each code is its position here.
		want := []ErrorCode{
			"invalid_limits", "input_limit", "canonical_limit", "depth_limit", "node_limit", "member_limit",
			"string_limit", "number_limit", "exponent_limit", "invalid_json", "invalid_unicode", "duplicate_field",
			"unknown_field", "missing_field", "invalid_type", "invalid_identifier", "unsupported_version",
			"unsupported_capability", "invalid_value", "invalid_scope", "noncanonical_body", "legacy_unsupported",
			"comparison_unavailable", "signing_unavailable", "trust_unavailable", "signature_invalid",
			"expectation_mismatch",
		}
		for i, code := range want {
			failure := CodecError{code: codecCode(i + 1)}
			if got := failure.Code(); got != code {
				t.Fatalf("stored index %d reports %s, want %s", i+1, got, code)
			}
			if failure.Error() != string(code) {
				t.Fatalf("stored index %d has the wrong error text", i+1)
			}
		}
		for _, outside := range []codecCode{0, codecCode(len(want) + 1), 255} {
			if got := (CodecError{code: outside}).Code(); got != "invalid_value" {
				t.Fatalf("index %d outside the closed list reports %s", outside, got)
			}
		}
	})
	t.Run("DeclaredSetMemberDepth", func(t *testing.T) {
		shallow := limits
		shallow.MaxDepth = 1
		got, err := CanonicalDeclaredSet([]Value{parseVectorValue(t, `0`, limits)}, shallow)
		requireCodecFailure(t, got, err, "depth_limit")
		shallow.MaxDepth = 2
		got, err = CanonicalDeclaredSet([]Value{parseVectorValue(t, `0`, limits)}, shallow)
		requireCanonicalBytes(t, got, err, `[0]`)
	})
}

func testReceiptTransportBounds(t *testing.T, l0 Limits) {
	t.Helper()
	r0 := recordBoundOracle(wireR0, swapWire(t, wireR0, `"acceptance_ordinal":"1"`, `"acceptance_ordinal":"10"`), false)
	u0 := recordBoundOracle(wireU0, swapWire(t, wireU0, `"acceptance_ordinal":"2"`, `"acceptance_ordinal":"20"`), true)
	checkRecordBoundCounts(t, r0, 1469, 1533, 1579, 110, 6)
	checkRecordBoundCounts(t, u0, 1400, 1464, 1510, 106, 6)
	testRecordBoundPaths(t, l0, "", r0, 114, ParseSignedReceipt, ParseReceiptWire)
	testRecordBoundPaths(t, l0, "Reuse", u0, 110, ParseSignedReuseRefusal, ParseReuseWire)

	t.Run("SplitInputPrecedence", func(t *testing.T) {
		for _, row := range []struct {
			inputBytes int
			code       ErrorCode
		}{{64, "input_limit"}, {65, "signature_invalid"}} {
			limits := l0
			limits.MaxInputBytes = row.inputBytes
			for _, size := range []int{0, 63, 65} {
				signature := make([]byte, size)
				got, err := ParseSignedReceipt([]byte{0xff}, signature, limits)
				requireCodecFailure(t, got, err, row.code)
				reuse, err := ParseSignedReuseRefusal([]byte{0xff}, signature, limits)
				requireCodecFailure(t, reuse, err, row.code)
			}
		}
	})

	t.Run("TransportWrapperMembers", func(t *testing.T) {
		signature := oracleReceiptSignature("{}", false)
		wire := oracleReceiptWire("{}", signature)
		limits := l0
		limits.MaxContainerMembers = 1
		got, err := ParseSignedReceipt([]byte("{}"), signature, limits)
		requireCodecFailure(t, got, err, "member_limit")
		got, err = ParseReceiptWire([]byte(wire), limits)
		requireCodecFailure(t, got, err, "member_limit")

		limits.MaxContainerMembers = 2
		got, err = ParseSignedReceipt([]byte("{}"), signature, limits)
		requireCodecFailure(t, got, err, "missing_field")
		got, err = ParseReceiptWire([]byte(wire), limits)
		requireCodecFailure(t, got, err, "missing_field")
	})
}

type recordBoundFixture struct {
	body, longerBody           string
	signature, longerSignature []byte
	wire, longerWire           string
}

func recordBoundOracle(body, longerBody string, reuse bool) recordBoundFixture {
	signature := oracleReceiptSignature(body, reuse)
	longerSignature := oracleReceiptSignature(longerBody, reuse)
	return recordBoundFixture{
		body: body, longerBody: longerBody,
		signature: signature, longerSignature: longerSignature,
		wire: oracleReceiptWire(body, signature), longerWire: oracleReceiptWire(longerBody, longerSignature),
	}
}

func checkRecordBoundCounts(t *testing.T, f recordBoundFixture, bodyBytes, splitBytes, wireBytes, bodyNodes, bodyDepth int) {
	t.Helper()
	if len(f.body) != bodyBytes || len(f.longerBody) != bodyBytes+1 ||
		len(f.signature) != 64 || len(f.longerSignature) != 64 ||
		len(f.body)+len(f.signature) != splitBytes || len(f.longerBody)+len(f.longerSignature) != splitBytes+1 ||
		len(f.wire) != wireBytes || len(f.longerWire) != wireBytes+1 || wireBytes-bodyBytes != 110 {
		t.Fatal("literal record or signature does not match the counted byte budgets")
	}
	counts := []struct {
		literal      string
		nodes, depth int
	}{
		{f.body, bodyNodes, bodyDepth},
		{f.longerBody, bodyNodes, bodyDepth},
		{f.wire, bodyNodes + 4, bodyDepth + 1},
		{f.longerWire, bodyNodes + 4, bodyDepth + 1},
	}
	for _, count := range counts {
		nodes, depth := countLiteralJSONTree(t, count.literal)
		if nodes != count.nodes || depth != count.depth {
			t.Fatal("literal record does not match the counted tree budgets")
		}
	}
}

func countLiteralJSONTree(t *testing.T, literal string) (int, int) {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(literal), &value); err != nil {
		t.Fatal("budget oracle is not JSON")
	}
	return measureLiteralJSONTree(value)
}

func measureLiteralJSONTree(value any) (nodes, depth int) {
	nodes, depth = 1, 1
	switch value := value.(type) {
	case map[string]any:
		nodes += len(value)
		if len(value) > 0 {
			depth = 2 // Each key contributes a node at this depth.
		}
		for _, child := range value {
			n, d := measureLiteralJSONTree(child)
			nodes += n
			depth = max(depth, 1+d)
		}
	case []any:
		for _, child := range value {
			n, d := measureLiteralJSONTree(child)
			nodes += n
			depth = max(depth, 1+d)
		}
	}
	return nodes, depth
}

func testRecordBoundPaths[T receiptByteAccessor](t *testing.T, l0 Limits, prefix string, f recordBoundFixture,
	wireNodes int, parseSplit func([]byte, []byte, Limits) (T, error), parseWire func([]byte, Limits) (T, error),
) {
	t.Helper()
	wireBytes := len(f.wire)
	for _, path := range []struct {
		name     string
		rawBytes int
		parse    func(string, []byte, string, Limits) (T, error)
	}{
		{"Split", len(f.body) + len(f.signature), func(body string, sig []byte, _ string, limits Limits) (T, error) {
			return parseSplit([]byte(body), sig, limits)
		}},
		{"Wire", wireBytes, func(_ string, _ []byte, wire string, limits Limits) (T, error) {
			return parseWire([]byte(wire), limits)
		}},
	} {
		for _, boundary := range []struct {
			name       string
			exact      int
			growRecord bool
			set        func(*Limits, int)
			code       ErrorCode
		}{
			{"Input", path.rawBytes, true, func(l *Limits, n int) { l.MaxInputBytes = n }, "input_limit"},
			{"Canonical", wireBytes, true, func(l *Limits, n int) { l.MaxCanonicalBytes = n }, "canonical_limit"},
			{"Nodes", wireNodes, false, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
			{"Depth", 7, false, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
			{"SignatureString", 86, false, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
			{"Members", 11, false, func(l *Limits, n int) { l.MaxContainerMembers = n }, "member_limit"},
		} {
			t.Run(prefix+path.name+boundary.name, func(t *testing.T) {
				limits := l0
				boundary.set(&limits, boundary.exact)
				got, err := path.parse(f.body, f.signature, f.wire, limits)
				if err != nil {
					t.Fatalf("parser refused exact %s bound", boundary.name)
				}
				assertReceiptBytes(t, got, f.body, f.signature)

				if boundary.growRecord {
					got, err = path.parse(f.longerBody, f.longerSignature, f.longerWire, limits)
				} else {
					boundary.set(&limits, boundary.exact-1)
					got, err = path.parse(f.body, f.signature, f.wire, limits)
				}
				requireCodecFailure(t, got, err, boundary.code)
			})
		}

		t.Run(prefix+path.name+"CanonicalBeforeEquality", func(t *testing.T) {
			limits := l0
			limits.MaxCanonicalBytes = wireBytes - 1
			got, err := path.parse(" "+f.body, f.signature, " "+f.wire, limits)
			requireCodecFailure(t, got, err, "canonical_limit")
			limits.MaxCanonicalBytes = wireBytes
			got, err = path.parse(" "+f.body, f.signature, " "+f.wire, limits)
			requireCodecFailure(t, got, err, "noncanonical_body")
		})
	}
}

func testSignTransportBudget(t *testing.T) {
	l0 := codecVectorLimits()
	rf := receiptFields0(t)
	uf := reuseFields0(t)
	r, err := NewReceipt(rf, l0)
	if err != nil {
		t.Fatal("could not construct ordinary signing budget fixture")
	}
	u, err := NewReuseRefusal(uf, l0)
	if err != nil {
		t.Fatal("could not construct reuse signing budget fixture")
	}
	t.Run("Ordinary", func(t *testing.T) {
		binding := receiptVectorBinding(rf.Subject.Context.AccountID, rf.Issuer, false)
		testProspectiveSignLimits(t, wireR0, false, 1579, 114, func(signer ReceiptSigner, limits Limits) (SignedReceipt, error) {
			return SignReceipt(r, binding, signer, limits)
		})
	})
	t.Run("Reuse", func(t *testing.T) {
		binding := receiptVectorBinding(uf.Subject.Context.AccountID, uf.Issuer, true)
		testProspectiveSignLimits(t, wireU0, true, 1510, 110, func(signer ReceiptSigner, limits Limits) (SignedReuseRefusal, error) {
			return SignReuseRefusal(u, binding, signer, limits)
		})
	})
}

func testProspectiveSignLimits[T receiptByteAccessor](t *testing.T, body string, reuse bool, wireBytes, wireNodes int,
	sign func(ReceiptSigner, Limits) (T, error),
) {
	t.Helper()
	domain := oracleReceiptDomain
	if reuse {
		domain = oracleReuseDomain
	}
	signature := oracleReceiptSignature(body, reuse)
	wantMessage := oracleReceiptMessage(domain, body)
	for _, boundary := range []struct {
		name  string
		exact int
		set   func(*Limits, int)
		code  ErrorCode
	}{
		{"Canonical", wireBytes, func(l *Limits, n int) { l.MaxCanonicalBytes = n }, "canonical_limit"},
		{"Nodes", wireNodes, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
		{"Depth", 7, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
		{"SignatureString", 86, func(l *Limits, n int) { l.MaxStringBytes = n }, "string_limit"},
		{"Members", 11, func(l *Limits, n int) { l.MaxContainerMembers = n }, "member_limit"},
		{"NoRawInputCharge", 1, func(l *Limits, n int) { l.MaxInputBytes = n }, ""},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			calls := 0
			signer := receiptVectorSigner(func(message []byte) ([]byte, error) {
				calls++
				if !bytes.Equal(message, wantMessage) {
					t.Fatal("signer received a different prospective record message")
				}
				return ed25519.Sign(oracleReceiptSigningKey(reuse), message), nil
			})
			limits := codecVectorLimits()
			boundary.set(&limits, boundary.exact)
			got, err := sign(signer, limits)
			if err != nil || calls != 1 {
				t.Fatal("exact signing limit must succeed with one signer call")
			}
			assertReceiptBytes(t, got, body, signature)
			if boundary.code == "" {
				return
			}
			calls = 0
			boundary.set(&limits, boundary.exact-1)
			got, err = sign(signer, limits)
			requireCodecFailure(t, got, err, boundary.code)
			if calls != 0 {
				t.Fatal("exceeded signing limit must be checked before the signer")
			}
		})
	}
}

func testSigningInvalidLimits(t *testing.T, limits Limits) {
	t.Helper()
	calls := 0
	signer := receiptVectorSigner(func([]byte) ([]byte, error) {
		calls++
		return nil, errors.New("signer called before invalid limits")
	})
	r, err := SignReceipt(Receipt{}, HistoricalKeyBinding{}, signer, limits)
	requireCodecFailure(t, r, err, "invalid_limits")
	u, err := SignReuseRefusal(ReuseRefusal{}, HistoricalKeyBinding{}, signer, limits)
	requireCodecFailure(t, u, err, "invalid_limits")
	if calls != 0 {
		t.Fatal("invalid limits must be checked before the signer")
	}
}

func testRefusalConstructorBounds(t *testing.T, l0 Limits) {
	t.Helper()
	t.Run("RefusalSetWidthBeforeTraversal", func(t *testing.T) {
		limits := l0
		limits.MaxContainerMembers = 4
		members := []Dependency{
			{Kind: "operation", ID: wireID(4)}, {Kind: "operation", ID: wireID(6)},
			{Kind: "operation", ID: wireID(7)}, {Kind: "operation", ID: wireID(8)},
		}
		got, err := RefusalResult(nil, nil, members, limits)
		if err != nil || got.open == nil {
			t.Fatal("refusal constructor refused a set exactly at its member limit")
		}
		bad := Reference{}
		members[0].Kind = "invalid"
		members = append(members, Dependency{Kind: "operation", ID: wireID(9)})
		got, err = RefusalResult(&bad, nil, members, limits)
		requireCodecFailure(t, got, err, "member_limit")
		got, err = RefusalResult(nil, nil, members, limits)
		requireCodecFailure(t, got, err, "member_limit")
		members[0].Kind = "operation"
		got, err = RefusalResult(&bad, nil, members, limits)
		requireCodecFailure(t, got, err, "member_limit")
	})

	t.Run("RefusalTreeBudget", func(t *testing.T) {
		want := `{"dependencies":` + wireDependenciesE1 + `,"expected":{"kind":"absent"},"kind":"refusal","observed":` +
			`{"kind":"operation","object_generation":"` + wireHex(3) + `","operation_id":"` + wireHex(4) + `"}}`
		nodes, depth := countLiteralJSONTree(t, want)
		if len(want) != 331 || nodes != 27 || depth != 4 {
			t.Fatal("refusal literal does not match its counted bytes, nodes and depth")
		}

		expected, err := ReferenceFromPrior(wireID(3), AbsentPrior())
		if err != nil {
			t.Fatal("fixed absent reference refused")
		}
		observed, err := ReferenceFromPrior(wireID(3), OperationPrior(wireID(4)))
		if err != nil {
			t.Fatal("fixed operation reference refused")
		}
		members := []Dependency{{Kind: "baseline_revision", ID: wireID(6)}, {Kind: "operation", ID: wireID(4)}}
		for _, boundary := range []struct {
			name  string
			exact int
			set   func(*Limits, int)
			code  ErrorCode
		}{
			{"Canonical", 331, func(l *Limits, n int) { l.MaxCanonicalBytes = n }, "canonical_limit"},
			{"Nodes", 27, func(l *Limits, n int) { l.MaxNodes = n }, "node_limit"},
			{"Depth", 4, func(l *Limits, n int) { l.MaxDepth = n }, "depth_limit"},
		} {
			t.Run(boundary.name, func(t *testing.T) {
				limits := l0
				boundary.set(&limits, boundary.exact)
				got, err := RefusalResult(&expected, &observed, members, limits)
				if err != nil {
					t.Fatalf("refusal constructor refused exact %s bound", boundary.name)
				}
				out, err := CanonicalTypedJSON(causalResultValue(got), l0)
				requireCanonicalBytes(t, out, err, want)
				boundary.set(&limits, boundary.exact-1)
				got, err = RefusalResult(&expected, &observed, members, limits)
				requireCodecFailure(t, got, err, boundary.code)
			})
		}
		limits := l0
		limits.MaxInputBytes = 1
		got, err := RefusalResult(&expected, &observed, members, limits)
		if err != nil {
			t.Fatal("typed refusal constructor charged a raw input budget")
		}
		out, err := CanonicalTypedJSON(causalResultValue(got), l0)
		requireCanonicalBytes(t, out, err, want)
	})

	t.Run("RefusalEmpty", func(t *testing.T) {
		want := receiptRefusalBody(t, "rejected", "unauthorized", receiptEmptyRefusal)
		for _, members := range [][]Dependency{nil, make([]Dependency, 0)} {
			causal, err := RefusalResult(nil, nil, members, l0)
			if err != nil {
				t.Fatal("empty refusal constructor failed")
			}
			fields := receiptFields0(t)
			fields.Status, fields.Reason, fields.CausalResult, fields.ResultCommitment = "rejected", "unauthorized", causal, nil
			receipt, err := NewReceipt(fields, l0)
			if err != nil {
				t.Fatal("receipt constructor refused empty refusal evidence")
			}
			requireCanonicalBytes(t, receipt.open().canonical, nil, want)
		}
	})

	t.Run("RefusalStagePrecedence", func(t *testing.T) {
		dep := Dependency{Kind: "operation", ID: wireID(4)}
		duplicate := []Dependency{dep, dep}
		limits := l0
		limits.MaxCanonicalBytes = 1
		got, err := RefusalResult(nil, nil, duplicate, limits)
		requireCodecFailure(t, got, err, "duplicate_field")
		bad := Reference{}
		got, err = RefusalResult(&bad, nil, duplicate, limits)
		requireCodecFailure(t, got, err, "invalid_value")
	})
}

func testReceiptInvalidLimits(t *testing.T, limits Limits) {
	t.Helper()
	bad := Reference{}
	causal, err := RefusalResult(&bad, nil, nil, limits)
	requireCodecFailure(t, causal, err, "invalid_limits")
	r, err := NewReceipt(ReceiptFields{}, limits)
	requireCodecFailure(t, r, err, "invalid_limits")
	u, err := NewReuseRefusal(ReuseFields{}, limits)
	requireCodecFailure(t, u, err, "invalid_limits")
	signedReceipt, err := ParseSignedReceipt(nil, nil, limits)
	requireCodecFailure(t, signedReceipt, err, "invalid_limits")
	signedReuse, err := ParseSignedReuseRefusal(nil, nil, limits)
	requireCodecFailure(t, signedReuse, err, "invalid_limits")
	signedReceipt, err = ParseReceiptWire(nil, limits)
	requireCodecFailure(t, signedReceipt, err, "invalid_limits")
	signedReuse, err = ParseReuseWire(nil, limits)
	requireCodecFailure(t, signedReuse, err, "invalid_limits")
}
