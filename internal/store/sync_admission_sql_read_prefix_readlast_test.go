package store

import (
	"database/sql"
	"strings"
)

// syncDReadPrefixReadLastLeaves holds every ReadLast* leaf of
// TestSyncDAdmissionSQL/Read/Prefix. Each tests the A56(3) shape guard for
// the capsule's mutable key `read_last` (written by piece 3's `sync_d_read`).
// The tests, as owner, patch the key into a malformed shape and assert D0003.
func syncDReadPrefixReadLastLeaves(f syncDBindingFixture, name string) (handled bool, want string) {
	switch name {
	case "ReadLastNonObject":
		// read_last is a bare JSON string — the object-type guard refuses.
		f.bind("inbound")
		f.patch("ReadLastNonObject: read_last patch failed", `{"read_last":"nope"}`)
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastNonObject: non-object read_last did not raise D0003")
		return true, ""
	case "ReadLastExtraKey":
		f.bind("inbound")
		f.patch("ReadLastExtraKey: read_last patch failed",
			readLastWithOverride(`,"extra":"x"`, nil, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastExtraKey: extra key did not raise D0003")
		return true, ""
	case "ReadLastMissingBranch":
		// Drop the `branch` key — the ?& guard refuses.
		f.bind("inbound")
		f.patch("ReadLastMissingBranch: read_last patch failed", readLastMissing("branch"))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastMissingBranch: missing branch did not raise D0003")
		return true, ""
	case "ReadLastMissingAuthorityStream":
		f.bind("inbound")
		f.patch("ReadLastMissingAuthorityStream: read_last patch failed", readLastMissing("authority_stream"))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastMissingAuthorityStream: missing authority_stream did not raise D0003")
		return true, ""
	case "ReadLastBranchUnknown":
		// branch is a string but not in ('ordinary','reuse') — the IN list guard refuses.
		f.bind("inbound")
		f.patch("ReadLastBranchUnknown: read_last patch failed",
			readLastWithOverride("", map[string]string{"branch": `"other"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastBranchUnknown: unknown branch did not raise D0003")
		return true, ""
	case "ReadLastBranchNonString":
		// branch is a number — the jsonb_typeof-string guard refuses.
		f.bind("inbound")
		f.patch("ReadLastBranchNonString: read_last patch failed",
			readLastWithOverride("", map[string]string{"branch": "1"}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastBranchNonString: non-string branch did not raise D0003")
		return true, ""
	case "ReadLastIssuerIdEmpty":
		f.bind("inbound")
		f.patch("ReadLastIssuerIdEmpty: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_id": `""`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastIssuerIdEmpty: empty issuer_id did not raise D0003")
		return true, ""
	case "ReadLastAuthorityStreamEmpty":
		f.bind("inbound")
		f.patch("ReadLastAuthorityStreamEmpty: read_last patch failed",
			readLastWithOverride("", map[string]string{"authority_stream": `""`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastAuthorityStreamEmpty: empty authority_stream did not raise D0003")
		return true, ""
	case "ReadLastSigningKeyEmpty":
		f.bind("inbound")
		f.patch("ReadLastSigningKeyEmpty: read_last patch failed",
			readLastWithOverride("", map[string]string{"signing_key_id": `""`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastSigningKeyEmpty: empty signing_key_id did not raise D0003")
		return true, ""
	case "ReadLastLifecycleBadGrammar":
		// issuer_lifecycle_epoch is a string but doesn't match ^(0|[1-9][0-9]{0,18})$.
		f.bind("inbound")
		f.patch("ReadLastLifecycleBadGrammar: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"01"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastLifecycleBadGrammar: leading-zero lifecycle did not raise D0003")
		return true, ""
	case "ReadLastLifecycleTypeDigits":
		// A58: a JSON NUMBER of digits has the right text form for the regex, so
		// the type guard is NOT repeated by the regex — it uniquely catches the
		// non-string case. 1234 as a number must raise D0003 at the type guard.
		f.bind("inbound")
		f.patch("ReadLastLifecycleTypeDigits: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": "1234"}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastLifecycleTypeDigits: non-string lifecycle did not raise D0003")
		return true, ""
	case "ReadLastRestoreMarkerBadHex":
		// A 32-character string that is not all hex — the regex refuses.
		f.bind("inbound")
		f.patch("ReadLastRestoreMarkerBadHex: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_restore_marker": `"` + strings.Repeat("gg", 16) + `"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastRestoreMarkerBadHex: non-hex restore_marker did not raise D0003")
		return true, ""
	case "ReadLastRestoreMarkerTypeDigits":
		// A58: a JSON number whose decimal form is 32 digits fits the hex
		// regex (digits are a subset of hex). The jsonb_typeof-string guard
		// catches the non-string input where the regex would silently accept.
		f.bind("inbound")
		f.patch("ReadLastRestoreMarkerTypeDigits: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_restore_marker": strings.Repeat("12345678", 4)}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastRestoreMarkerTypeDigits: 32-digit number restore_marker did not raise D0003")
		return true, ""
	case "ReadLastAuthorityEpochNonObject":
		// issuer_authority_epoch must be an object — a string refuses.
		f.bind("inbound")
		f.patch("ReadLastAuthorityEpochNonObject: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_authority_epoch": `"nope"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastAuthorityEpochNonObject: non-object issuer_authority_epoch did not raise D0003")
		return true, ""
	case "ReadLastComparisonKeyEmpty":
		f.bind("inbound")
		f.patch("ReadLastComparisonKeyEmpty: read_last patch failed",
			readLastWithOverride("", map[string]string{"comparison_key_id": `""`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastComparisonKeyEmpty: empty comparison_key_id did not raise D0003")
		return true, ""
	case "ReadLastOrdinalBadGrammar":
		f.bind("inbound")
		f.patch("ReadLastOrdinalBadGrammar: read_last patch failed",
			readLastWithOverride("", map[string]string{"ordinal": `"0"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastOrdinalBadGrammar: zero ordinal did not raise D0003")
		return true, ""
	case "ReadLastOrdinalTypeDigits":
		// A58: a JSON number of digits fits the ordinal regex; the type
		// guard uniquely catches the non-string case.
		f.bind("inbound")
		f.patch("ReadLastOrdinalTypeDigits: read_last patch failed",
			readLastWithOverride("", map[string]string{"ordinal": "7"}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastOrdinalTypeDigits: non-string ordinal did not raise D0003")
		return true, ""
	case "ReadLastSigningKeyTypeDigits":
		// B1 (RC): the signing_key_id typeof-string check has no other guard
		// on that field in the helper (the only other check is `= ''`, which
		// `c#>>'{...}'` on a non-string scalar passes because PostgreSQL's
		// `#>>` returns the scalar's text form, non-empty for a number).
		// A JSON number (7) therefore refuses only at the typeof-string
		// guard. A JSON boolean (true/false) and a JSON object are the
		// same: only the type check catches them. A JSON null is caught
		// too, because `jsonb_typeof(c#>'...') = 'null'` is DISTINCT FROM
		// 'string' and `c#>>` on it is NULL (not '').
		f.bind("inbound")
		f.patch("ReadLastSigningKeyTypeDigits: read_last patch failed",
			readLastWithOverride("", map[string]string{"signing_key_id": "7"}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastSigningKeyTypeDigits: non-string signing_key_id did not raise D0003")
		return true, ""
	case "ReadLastComparisonKeyTypeDigits":
		// B2 (RC): same reasoning as B1 for comparison_key_id. Any non-string
		// scalar (number, boolean) or composite (object, array) whose text
		// form is non-empty passes the `= ''` check and is refused only by
		// the typeof-string guard.
		f.bind("inbound")
		f.patch("ReadLastComparisonKeyTypeDigits: read_last patch failed",
			readLastWithOverride("", map[string]string{"comparison_key_id": "7"}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastComparisonKeyTypeDigits: non-string comparison_key_id did not raise D0003")
		return true, ""
	case "ReadLastRestoreMarkerUppercase":
		// N1 (RC): the restore_marker regex uses the lowercase-only
		// character class `[0-9a-f]` so a 32-character uppercase hex
		// string refuses at the grammar check. Pins the regex's case
		// sensitivity in addition to its length.
		f.bind("inbound")
		f.patch("ReadLastRestoreMarkerUppercase: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_restore_marker": `"` + strings.Repeat("AB", 16) + `"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastRestoreMarkerUppercase: uppercase hex restore_marker did not raise D0003")
		return true, ""
	case "ReadLastLifecycleTrailingNewline":
		// N1 (RC): the lifecycle grammar `^(0|[1-9][0-9]{0,18})$` with
		// `COLLATE pg_catalog."C"` uses the `$` anchor for end-of-string,
		// not end-of-line; a decimal field with a trailing newline refuses
		// at the grammar check. Pins the grammar's end-of-string anchoring
		// independent of the session's regex_match_type setting.
		f.bind("inbound")
		f.patch("ReadLastLifecycleTrailingNewline: read_last patch failed",
			readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"1234\n"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			"ReadLastLifecycleTrailingNewline: trailing-newline lifecycle did not raise D0003")
		return true, ""
	case "ReadLastLifecycleAtBound", "ReadLastOrdinalAtBound":
		// A71: the largest value the writer, sync_d_read, can write is well formed.
		key, value := "issuer_lifecycle_epoch", syncDVerifierLifecycleBound
		if name == "ReadLastOrdinalAtBound" {
			key, value = "ordinal", syncDVerifierOrdinalBound
		}
		f.bind("inbound")
		f.patch(name+": read_last patch failed", readLastWithOverride("", map[string]string{key: `"` + value + `"`}, ""))
		f.syncDCheckPrefixExpect("fixture-stream", 0, syncDPrefixZeros, name+": a value at its writer's bound was refused")
		return true, ""
	case "ReadLastLifecycleAboveBound", "ReadLastOrdinalAboveBound", "ReadLastLifecycleBeyondBigint":
		// A71: above what the writer can write is malformed, D0003, also where a
		// bigint could not hold the value (the comparison is numeric, no cast fails).
		key, value := "issuer_lifecycle_epoch", "9007199254740992"
		switch name {
		case "ReadLastOrdinalAboveBound":
			key, value = "ordinal", "9223372036854775808"
		case "ReadLastLifecycleBeyondBigint":
			value = "9999999999999999999"
		}
		f.bind("inbound")
		f.patch(name+": read_last patch failed", readLastWithOverride("", map[string]string{key: `"` + value + `"`}, ""))
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0003",
			name+": a value above its writer's bound did not raise D0003")
		return true, ""
	}
	return false, ""
}

// readLastMissing builds a read_last object literal missing the named key.
func readLastMissing(missing string) string {
	defaults := readLastDefaults()
	delete(defaults, missing)
	return buildReadLastPatch(defaults, "")
}

// readLastWithOverride builds a read_last JSON patch, applying field overrides
// and an extra trailing JSON fragment. Each value in overrides is the raw JSON
// value (string, number, object) as it should appear after the colon.
func readLastWithOverride(extra string, overrides map[string]string, _ string) string {
	defaults := readLastDefaults()
	for k, v := range overrides {
		defaults[k] = v
	}
	return buildReadLastPatch(defaults, extra)
}

func readLastDefaults() map[string]string {
	return map[string]string{
		"branch":                 `"ordinary"`,
		"issuer_id":              `"fixture-issuer"`,
		"authority_stream":       `"fixture-rls"`,
		"signing_key_id":         `"fixture-key"`,
		"issuer_lifecycle_epoch": `"0"`,
		"issuer_restore_marker":  `"` + strings.Repeat("22", 16) + `"`,
		"issuer_authority_epoch": `{"epoch":"0","scope":"account"}`,
		"comparison_key_id":      `"ck-v1"`,
		"ordinal":                `"1"`,
	}
}

func buildReadLastPatch(fields map[string]string, extra string) string {
	// Deterministic key order so tests give the same bytes to PostgreSQL.
	keys := []string{"branch", "issuer_id", "authority_stream", "signing_key_id",
		"issuer_lifecycle_epoch", "issuer_restore_marker", "issuer_authority_epoch",
		"comparison_key_id", "ordinal"}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v, ok := fields[k]
		if !ok {
			continue
		}
		parts = append(parts, `"`+k+`":`+v)
	}
	return `{"read_last":{` + strings.Join(parts, ",") + extra + `}}`
}
