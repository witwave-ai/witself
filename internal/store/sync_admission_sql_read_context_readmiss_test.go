package store

import (
	"database/sql"
	"strings"
)

// syncDReadContextReadMissLeaves holds the ReadMiss* leaves of
// TestSyncDAdmissionSQL/Read/Context/*. Split out of
// sync_admission_sql_read_context_test.go so neither file exceeds ~700 lines
// (per A19). The main leaf runner falls through to this helper when the name
// matches one of the ReadMiss* prefixes below.
func syncDReadContextReadMissLeaves(f syncDBindingFixture, name string) (handled bool, want string) {
	switch name {
	case "ReadMissCorrupt":
		// read_miss present but comparison_key_id is the empty string (an
		// identifier the writer never produces). The integrity SQLSTATE
		// D0003 of this cut family refuses it per A56(3). incoming is
		// well-formed so the capsule-incoming D0003 guard stays quiet and
		// the kill pins to the read_miss shape site alone.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissCorrupt: incoming patch failed")
		f.patch("ReadMissCorrupt: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissCorrupt: corrupt read_miss patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":""}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissCorrupt: empty comparison_key_id did not raise D0003")
		return true, ""
	case "ReadMissMissingKey":
		// read_miss missing the comparison_key_id: A56(3) refuses D0003.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissMissingKey: incoming patch failed")
		f.patch("ReadMissMissingKey: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissMissingKey: missing-key read_miss patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("cd", 32)+`"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissMissingKey: missing comparison_key_id did not raise D0003")
		return true, ""
	case "ReadMissExtraKey":
		// read_miss has an extra unknown key: A56(3) refuses D0003.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissExtraKey: incoming patch failed")
		f.patch("ReadMissExtraKey: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissExtraKey: extra-key read_miss patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":"ck-v1","extra":"x"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissExtraKey: extra key did not raise D0003")
		return true, ""
	case "ReadMissNonString":
		// conflict is a number, not a string: A56(3) refuses D0003.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissNonString: incoming patch failed")
		f.patch("ReadMissNonString: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissNonString: non-string read_miss patch failed",
			`{"read_miss":{"conflict":1,"original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissNonString: non-string conflict did not raise D0003")
		return true, ""
	case "ReadMissComparisonKeyNonString":
		// comparison_key_id is a number, not a string: the string-type
		// guard catches it, pinning the C11 mutant site that the other
		// read_miss leaves do not uniquely cover.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissComparisonKeyNonString: incoming patch failed")
		f.patch("ReadMissComparisonKeyNonString: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissComparisonKeyNonString: non-string ck_id read_miss patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":7}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissComparisonKeyNonString: non-string comparison_key_id did not raise D0003")
		return true, ""
	case "ReadMissConflictTypeDigits64":
		// A58: a JSON number with 64 decimal digits has a text form the
		// `^[0-9a-f]{64}$` regex accepts (digits are a subset of hex), so
		// the type-of-string guard on `read_miss.conflict` is NOT repeated
		// by the regex — it uniquely catches the non-string case. Pins C10.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissConflictTypeDigits64: incoming patch failed")
		f.patch("ReadMissConflictTypeDigits64: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissConflictTypeDigits64: 64-digit number conflict patch failed",
			`{"read_miss":{"conflict":`+strings.Repeat("1234567890", 6)+`1234,`+
				`"original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissConflictTypeDigits64: 64-digit-number conflict did not raise D0003")
		return true, ""
	case "ReadMissOriginalInputTypeDigits64":
		// Mirror of ReadMissConflictTypeDigits64 for original_input: pins
		// the type-of-string check on read_miss.original_input (B1) which
		// the regex alone does not cover because 64 decimal digits fit the
		// regex's hex alphabet.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissOriginalInputTypeDigits64: incoming patch failed")
		f.patch("ReadMissOriginalInputTypeDigits64: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissOriginalInputTypeDigits64: 64-digit number original_input patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":`+strings.Repeat("1234567890", 6)+`1234,`+
				`"comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissOriginalInputTypeDigits64: 64-digit-number original_input did not raise D0003")
		return true, ""
	case "ReadMissConflictBadHex":
		// A58: the conflict regex has to be tested with a 64-character
		// string that is NOT all hexadecimal digits. Pins B2.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissConflictBadHex: incoming patch failed")
		f.patch("ReadMissConflictBadHex: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissConflictBadHex: non-hex conflict patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("gg", 32)+
				`","original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissConflictBadHex: non-hex conflict did not raise D0003")
		return true, ""
	case "ReadMissConflictShortHex":
		// A58: the conflict regex also catches a 63-character hex string
		// (length guard). Pins B2's `{64}$` quantifier.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissConflictShortHex: incoming patch failed")
		f.patch("ReadMissConflictShortHex: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissConflictShortHex: 63-char hex conflict patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 31)+`c",`+
				`"original_input":"`+strings.Repeat("cd", 32)+
				`","comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissConflictShortHex: 63-char hex conflict did not raise D0003")
		return true, ""
	case "ReadMissOriginalInputBadHex":
		// A58: original_input regex, non-hex 64-character string. Pins B3.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissOriginalInputBadHex: incoming patch failed")
		f.patch("ReadMissOriginalInputBadHex: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissOriginalInputBadHex: non-hex original_input patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("gg", 32)+
				`","comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissOriginalInputBadHex: non-hex original_input did not raise D0003")
		return true, ""
	case "ReadMissOriginalInputShortHex":
		// A58: original_input regex, 63-character hex string. Pins B3's
		// `{64}$` quantifier.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissOriginalInputShortHex: incoming patch failed")
		f.patch("ReadMissOriginalInputShortHex: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("ReadMissOriginalInputShortHex: 63-char hex original_input patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+
				`","original_input":"`+strings.Repeat("cd", 31)+`e",`+
				`"comparison_key_id":"ck-v1"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissOriginalInputShortHex: 63-char hex original_input did not raise D0003")
		return true, ""
	case "ReadMissNonObject":
		// read_miss is a bare JSON string, not an object: the
		// jsonb_typeof-object check raises D0003. Pins C07b.
		f.bind("inbound")
		f.nonMatchingIncoming("ReadMissNonObject: incoming patch failed")
		f.patch("ReadMissNonObject: read_miss patch failed", `{"read_miss":"nope"}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"ReadMissNonObject: non-object read_miss did not raise D0003")
		return true, ""
	}
	return false, ""
}
