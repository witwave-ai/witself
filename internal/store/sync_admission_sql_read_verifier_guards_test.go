package store

import (
	"strings"
)

// syncDVerifierReadMissCase is one malformed read_miss for the issuance arm,
// which reads that key (A56(3)): the patch and the leaf's own fatal text.
type syncDVerifierReadMissCase struct{ readMiss, fatal string }

func syncDVerifierMiss(conflict, original, key string) string {
	return `{"read_miss":{"conflict":` + conflict + `,"original_input":` + original + `,"comparison_key_id":` + key + `}}`
}

var (
	syncDVerifierConflict = `"` + strings.Repeat("ab", 32) + `"`
	syncDVerifierOriginal = `"` + strings.Repeat("cd", 32) + `"`
	syncDVerifierDigits64 = strings.Repeat("1234567890123456", 4)
)

var syncDVerifierReadMissCases = map[string]syncDVerifierReadMissCase{
	"ReadMissNonObject": {`{"read_miss":"x"}`, "ReadMissNonObject: a non-object read_miss was not refused D0003"},
	// An array of the three key names satisfies ?& and is refused only by the
	// object type check or the extra-key check: the hardest non-object value.
	"ReadMissArrayOfKeys": {`{"read_miss":["conflict","original_input","comparison_key_id"]}`,
		"ReadMissArrayOfKeys: a read_miss array of its key names was not refused D0003"},
	"ReadMissMissingConflict": {`{"read_miss":{"original_input":` + syncDVerifierOriginal + `,"comparison_key_id":"ck-v1"}}`,
		"ReadMissMissingConflict: read_miss without conflict was not refused D0003"},
	"ReadMissMissingOriginalInput": {`{"read_miss":{"conflict":` + syncDVerifierConflict + `,"comparison_key_id":"ck-v1"}}`,
		"ReadMissMissingOriginalInput: read_miss without original_input was not refused D0003"},
	"ReadMissMissingComparisonKey": {`{"read_miss":{"conflict":` + syncDVerifierConflict + `,"original_input":` + syncDVerifierOriginal + `}}`,
		"ReadMissMissingComparisonKey: read_miss without comparison_key_id was not refused D0003"},
	"ReadMissExtraKey": {`{"read_miss":{"conflict":` + syncDVerifierConflict + `,"original_input":` + syncDVerifierOriginal +
		`,"comparison_key_id":"ck-v1","extra":"x"}}`, "ReadMissExtraKey: read_miss with an extra key was not refused D0003"},
	"ReadMissConflictTypeDigits64": {syncDVerifierMiss(syncDVerifierDigits64, syncDVerifierOriginal, `"ck-v1"`),
		"ReadMissConflictTypeDigits64: a 64-digit number conflict was not refused D0003"},
	"ReadMissOriginalInputTypeDigits64": {syncDVerifierMiss(syncDVerifierConflict, syncDVerifierDigits64, `"ck-v1"`),
		"ReadMissOriginalInputTypeDigits64: a 64-digit number original_input was not refused D0003"},
	"ReadMissComparisonKeyNonString": {syncDVerifierMiss(syncDVerifierConflict, syncDVerifierOriginal, `7`),
		"ReadMissComparisonKeyNonString: a number comparison_key_id was not refused D0003"},
	"ReadMissConflictBadHex": {syncDVerifierMiss(`"`+strings.Repeat("gg", 32)+`"`, syncDVerifierOriginal, `"ck-v1"`),
		"ReadMissConflictBadHex: a non-hex conflict was not refused D0003"},
	"ReadMissConflictShortHex": {syncDVerifierMiss(`"`+strings.Repeat("ab", 31)+`a"`, syncDVerifierOriginal, `"ck-v1"`),
		"ReadMissConflictShortHex: a 63-character conflict was not refused D0003"},
	"ReadMissOriginalInputBadHex": {syncDVerifierMiss(syncDVerifierConflict, `"`+strings.Repeat("gg", 32)+`"`, `"ck-v1"`),
		"ReadMissOriginalInputBadHex: a non-hex original_input was not refused D0003"},
	"ReadMissOriginalInputShortHex": {syncDVerifierMiss(syncDVerifierConflict, `"`+strings.Repeat("cd", 31)+`c"`, `"ck-v1"`),
		"ReadMissOriginalInputShortHex: a 63-character original_input was not refused D0003"},
	"ReadMissComparisonKeyEmpty": {syncDVerifierMiss(syncDVerifierConflict, syncDVerifierOriginal, `""`),
		"ReadMissComparisonKeyEmpty: an empty comparison_key_id was not refused D0003"},
	// A72: each anchored grammar gets one value one character too long, of its own class.
	"ReadMissConflictLongHex": {syncDVerifierMiss(`"`+strings.Repeat("ab", 32)+`a"`, syncDVerifierOriginal, `"ck-v1"`),
		"ReadMissConflictLongHex: a 65-character conflict was not refused D0003"},
	"ReadMissOriginalInputLongHex": {syncDVerifierMiss(syncDVerifierConflict, `"`+strings.Repeat("cd", 32)+`c"`, `"ck-v1"`),
		"ReadMissOriginalInputLongHex: a 65-character original_input was not refused D0003"},
}

// syncDVerifierReadLastCase is one malformed read_last for the history arm: a
// key to drop or to replace (raw JSON), and the leaf's own fatal text.
type syncDVerifierReadLastCase struct{ key, value, fatal string }

var syncDVerifierReadLastCases = map[string]syncDVerifierReadLastCase{
	"ReadLastMissingBranch":             {"branch", "", "ReadLastMissingBranch: read_last without branch was not refused D0003"},
	"ReadLastMissingIssuerId":           {"issuer_id", "", "ReadLastMissingIssuerId: read_last without issuer_id was not refused D0003"},
	"ReadLastMissingAuthorityStream":    {"authority_stream", "", "ReadLastMissingAuthorityStream: read_last without authority_stream was not refused D0003"},
	"ReadLastMissingSigningKey":         {"signing_key_id", "", "ReadLastMissingSigningKey: read_last without signing_key_id was not refused D0003"},
	"ReadLastMissingLifecycle":          {"issuer_lifecycle_epoch", "", "ReadLastMissingLifecycle: read_last without issuer_lifecycle_epoch was not refused D0003"},
	"ReadLastMissingRestoreMarker":      {"issuer_restore_marker", "", "ReadLastMissingRestoreMarker: read_last without issuer_restore_marker was not refused D0003"},
	"ReadLastMissingAuthorityEpoch":     {"issuer_authority_epoch", "", "ReadLastMissingAuthorityEpoch: read_last without issuer_authority_epoch was not refused D0003"},
	"ReadLastMissingComparisonKey":      {"comparison_key_id", "", "ReadLastMissingComparisonKey: read_last without comparison_key_id was not refused D0003"},
	"ReadLastMissingOrdinal":            {"ordinal", "", "ReadLastMissingOrdinal: read_last without ordinal was not refused D0003"},
	"ReadLastBranchUnknown":             {"branch", `"other"`, "ReadLastBranchUnknown: an unknown branch was not refused D0003"},
	"ReadLastBranchNonString":           {"branch", `1`, "ReadLastBranchNonString: a number branch was not refused D0003"},
	"ReadLastIssuerIdEmpty":             {"issuer_id", `""`, "ReadLastIssuerIdEmpty: an empty issuer_id was not refused D0003"},
	"ReadLastIssuerIdTypeDigits":        {"issuer_id", `7`, "ReadLastIssuerIdTypeDigits: a number issuer_id was not refused D0003"},
	"ReadLastAuthorityStreamEmpty":      {"authority_stream", `""`, "ReadLastAuthorityStreamEmpty: an empty authority_stream was not refused D0003"},
	"ReadLastAuthorityStreamTypeDigits": {"authority_stream", `7`, "ReadLastAuthorityStreamTypeDigits: a number authority_stream was not refused D0003"},
	"ReadLastSigningKeyEmpty":           {"signing_key_id", `""`, "ReadLastSigningKeyEmpty: an empty signing_key_id was not refused D0003"},
	"ReadLastSigningKeyTypeDigits":      {"signing_key_id", `7`, "ReadLastSigningKeyTypeDigits: a number signing_key_id was not refused D0003"},
	"ReadLastLifecycleBadGrammar":       {"issuer_lifecycle_epoch", `"01"`, "ReadLastLifecycleBadGrammar: a leading-zero lifecycle was not refused D0003"},
	"ReadLastLifecycleTypeDigits":       {"issuer_lifecycle_epoch", `1234`, "ReadLastLifecycleTypeDigits: a number lifecycle was not refused D0003"},
	"ReadLastRestoreMarkerBadHex": {"issuer_restore_marker", `"` + strings.Repeat("gg", 16) + `"`,
		"ReadLastRestoreMarkerBadHex: a non-hex restore marker was not refused D0003"},
	"ReadLastRestoreMarkerShortHex": {"issuer_restore_marker", `"` + strings.Repeat("22", 15) + `2"`,
		"ReadLastRestoreMarkerShortHex: a 31-character restore marker was not refused D0003"},
	"ReadLastRestoreMarkerTypeDigits": {"issuer_restore_marker", strings.Repeat("12345678", 4),
		"ReadLastRestoreMarkerTypeDigits: a 32-digit number restore marker was not refused D0003"},
	"ReadLastAuthorityEpochNonObject": {"issuer_authority_epoch", `"nope"`, "ReadLastAuthorityEpochNonObject: a non-object authority epoch was not refused D0003"},
	"ReadLastComparisonKeyEmpty":      {"comparison_key_id", `""`, "ReadLastComparisonKeyEmpty: an empty comparison_key_id was not refused D0003"},
	"ReadLastComparisonKeyTypeDigits": {"comparison_key_id", `7`, "ReadLastComparisonKeyTypeDigits: a number comparison_key_id was not refused D0003"},
	"ReadLastOrdinalBadGrammar":       {"ordinal", `"0"`, "ReadLastOrdinalBadGrammar: a zero ordinal was not refused D0003"},
	"ReadLastOrdinalTypeDigits":       {"ordinal", `7`, "ReadLastOrdinalTypeDigits: a number ordinal was not refused D0003"},
	"ReadLastExtraKey":                {"", `,"extra":"x"`, "ReadLastExtraKey: read_last with an extra key was not refused D0003"},
	"ReadLastNonObject":               {"", "", "ReadLastNonObject: a non-object read_last was not refused D0003"},
	"ReadLastArrayOfKeys":             {"", "", "ReadLastArrayOfKeys: a read_last array of its key names was not refused D0003"},
	// A72: one character too long for each anchored grammar. Twenty digits are
	// refused by the grammar and by the bound alike (A71), so the ordinal's two
	// anchors are pinned by a leading zero and a trailing newline as well.
	"ReadLastRestoreMarkerLongHex": {"issuer_restore_marker", `"` + strings.Repeat("22", 16) + `2"`,
		"ReadLastRestoreMarkerLongHex: a 33-character restore marker was not refused D0003"},
	"ReadLastLifecycleLongDigits": {"issuer_lifecycle_epoch", `"10000000000000000000"`,
		"ReadLastLifecycleLongDigits: a 20-digit lifecycle was not refused D0003"},
	"ReadLastOrdinalLongDigits": {"ordinal", `"10000000000000000000"`,
		"ReadLastOrdinalLongDigits: a 20-digit ordinal was not refused D0003"},
	"ReadLastOrdinalLeadingZero": {"ordinal", `"01"`, "ReadLastOrdinalLeadingZero: a leading-zero ordinal was not refused D0003"},
	"ReadLastOrdinalTrailingNewline": {"ordinal", `"1\n"`,
		"ReadLastOrdinalTrailingNewline: a trailing-newline ordinal was not refused D0003"},
}

// syncDReadVerifierGuardLeaves runs the leaves where the test, as owner,
// corrupts a capsule key the lookup reads (A56(3)); each must refuse D0003.
// The verifier row of the locator is stored, so a missing guard answers found.
func syncDReadVerifierGuardLeaves(f syncDBindingFixture, name string) bool {
	if miss, ok := syncDVerifierReadMissCases[name]; ok {
		// The owner's change of the capsule reaches observed (issueReady); no routine of this cut moves a phase.
		f.issueReady(name)
		f.patch(name+": disposition patch failed", `{"disposition":"terminal"}`)
		f.patch(name+": read_miss patch failed", miss.readMiss)
		f.verifierRefused("issue", syncDVerifierJSON(syncDVerifierIssuer()), "D0003", miss.fatal)
		return true
	}
	last, ok := syncDVerifierReadLastCases[name]
	if !ok {
		return false
	}
	var patch string
	switch {
	case name == "ReadLastNonObject":
		patch = `{"read_last":"nope"}`
	case name == "ReadLastArrayOfKeys":
		// Satisfies ?& like ReadMissArrayOfKeys: the hardest non-object value.
		patch = `{"read_last":["branch","issuer_id","authority_stream","signing_key_id","issuer_lifecycle_epoch",` +
			`"issuer_restore_marker","issuer_authority_epoch","comparison_key_id","ordinal"]}`
	case name == "ReadLastExtraKey":
		patch = readLastWithOverride(last.value, nil, "")
	case last.value == "":
		patch = readLastMissing(last.key)
	default:
		patch = readLastWithOverride("", map[string]string{last.key: last.value}, "")
	}
	f.historyReady(name, patch)
	f.verifierRefused("history", syncDVerifierJSON(syncDVerifierLocator()), "D0003", last.fatal)
	return true
}
