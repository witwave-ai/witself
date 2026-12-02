package store

import (
	"database/sql"
	"strings"
)

// The shape guards of sync_d_read's two records (A56(3), A58, A63, A71, A72).
// From A76 on, sync_d_read reads its own `read_last` and `read_miss`, so it
// refuses a value that is not of the exact shape it writes with D0003, as
// every other reader of the two keys does. Each leaf, as owner, writes one
// malformed record into a fresh binding and makes an ordinary read: only the
// guard condition the leaf names refuses it with D0003. Without that
// condition the read goes on to refuse otherwise (D0001 by A76 (3) for a
// read_miss, D0002 for the missing operation of this fixture), never with
// D0003. The two AtBound leaves are well formed at their writer's bound: the
// read gets past the guards and stops at the missing operation (D0002).

// syncDReadGuardHex64 and syncDReadGuardInput are well-formed read_miss
// digests (64 lowercase hexadecimal characters).
var (
	syncDReadGuardHex64 = strings.Repeat("ab", 32)
	syncDReadGuardInput = strings.Repeat("cd", 32)
)

// readMissPatch builds a read_miss patch from raw JSON values; an empty value
// leaves the key out, and extra is appended inside the object.
func readMissPatch(conflict, input, key, extra string) string {
	var parts []string
	for _, kv := range [][2]string{{"conflict", conflict}, {"original_input", input}, {"comparison_key_id", key}} {
		if kv[1] != "" {
			parts = append(parts, `"`+kv[0]+`":`+kv[1])
		}
	}
	return `{"read_miss":{` + strings.Join(parts, ",") + extra + `}}`
}

// syncDReadGuardCases maps each leaf to its capsule patch and the SQLSTATE the
// ordinary read answers.
var syncDReadGuardCases = func() map[string][2]string {
	q := func(s string) string { return `"` + s + `"` }
	last := func(key, value string) string { return readLastWithOverride("", map[string]string{key: value}, "") }
	miss := func(conflict, input, key string) string { return readMissPatch(conflict, input, key, "") }
	h, in, ck := q(syncDReadGuardHex64), q(syncDReadGuardInput), q("ck-v1")
	cases := map[string][2]string{
		"LastNonObject":                {`{"read_last":"nope"}`, "D0003"},
		"LastExtraKey":                 {readLastWithOverride(`,"extra":"x"`, nil, ""), "D0003"},
		"LastBranchNonString":          {last("branch", "1"), "D0003"},
		"LastBranchUnknown":            {last("branch", q("other")), "D0003"},
		"LastIssuerIdNonString":        {last("issuer_id", "7"), "D0003"},
		"LastIssuerIdEmpty":            {last("issuer_id", q("")), "D0003"},
		"LastAuthorityStreamNonString": {last("authority_stream", "7"), "D0003"},
		"LastAuthorityStreamEmpty":     {last("authority_stream", q("")), "D0003"},
		"LastSigningKeyNonString":      {last("signing_key_id", "7"), "D0003"},
		"LastSigningKeyEmpty":          {last("signing_key_id", q("")), "D0003"},
		"LastLifecycleTypeDigits":      {last("issuer_lifecycle_epoch", "1234"), "D0003"},
		"LastLifecycleBadGrammar":      {last("issuer_lifecycle_epoch", q("01")), "D0003"},
		"LastLifecycleTrailingNewline": {last("issuer_lifecycle_epoch", `"1234\n"`), "D0003"},
		"LastLifecycleLongDigits":      {last("issuer_lifecycle_epoch", q("1"+strings.Repeat("0", 19))), "D0003"},
		"LastLifecycleAtBound":         {last("issuer_lifecycle_epoch", q(syncDVerifierLifecycleBound)), "D0002"},
		"LastLifecycleAboveBound":      {last("issuer_lifecycle_epoch", q("9007199254740992")), "D0003"},
		"LastLifecycleBeyondBigint":    {last("issuer_lifecycle_epoch", q("9999999999999999999")), "D0003"},
		"LastRestoreMarkerTypeDigits":  {last("issuer_restore_marker", strings.Repeat("12345678", 4)), "D0003"},
		"LastRestoreMarkerBadHex":      {last("issuer_restore_marker", q(strings.Repeat("gg", 16))), "D0003"},
		"LastRestoreMarkerUppercase":   {last("issuer_restore_marker", q(strings.Repeat("AB", 16))), "D0003"},
		"LastRestoreMarkerLongHex":     {last("issuer_restore_marker", q(strings.Repeat("22", 16)+"2")), "D0003"},
		"LastAuthorityEpochNonObject":  {last("issuer_authority_epoch", q("nope")), "D0003"},
		"LastComparisonKeyNonString":   {last("comparison_key_id", "7"), "D0003"},
		"LastComparisonKeyEmpty":       {last("comparison_key_id", q("")), "D0003"},
		"LastOrdinalTypeDigits":        {last("ordinal", "7"), "D0003"},
		"LastOrdinalBadGrammar":        {last("ordinal", q("0")), "D0003"},
		"LastOrdinalLongDigits":        {last("ordinal", q("1"+strings.Repeat("0", 19))), "D0003"},
		"LastOrdinalLeadingZero":       {last("ordinal", q("01")), "D0003"},
		"LastOrdinalTrailingNewline":   {last("ordinal", `"7\n"`), "D0003"},
		"LastOrdinalAtBound":           {last("ordinal", q(syncDVerifierOrdinalBound)), "D0002"},
		"LastOrdinalAboveBound":        {last("ordinal", q("9223372036854775808")), "D0003"},
		"MissNonObject":                {`{"read_miss":"nope"}`, "D0003"},
		"MissExtraKey":                 {readMissPatch(h, in, ck, `,"extra":"x"`), "D0003"},
		"MissMissingConflict":          {miss("", in, ck), "D0003"},
		"MissMissingOriginalInput":     {miss(h, "", ck), "D0003"},
		"MissMissingComparisonKey":     {miss(h, in, ""), "D0003"},
		"MissConflictTypeDigits64":     {miss(strings.Repeat("1234567890", 6)+"1234", in, ck), "D0003"},
		"MissOriginalInputTypeDigits":  {miss(h, strings.Repeat("1234567890", 6)+"1234", ck), "D0003"},
		"MissComparisonKeyNonString":   {miss(h, in, "7"), "D0003"},
		"MissConflictBadHex":           {miss(q(strings.Repeat("gg", 32)), in, ck), "D0003"},
		"MissConflictShortHex":         {miss(q(syncDReadGuardHex64[:63]), in, ck), "D0003"},
		"MissConflictLongHex":          {miss(q(syncDReadGuardHex64+"a"), in, ck), "D0003"},
		"MissOriginalInputBadHex":      {miss(h, q(strings.Repeat("gg", 32)), ck), "D0003"},
		"MissOriginalInputShortHex":    {miss(h, q(syncDReadGuardInput[:63]), ck), "D0003"},
		"MissOriginalInputLongHex":     {miss(h, q(syncDReadGuardInput+"c"), ck), "D0003"},
		"MissComparisonKeyEmpty":       {miss(h, in, q("")), "D0003"},
	}
	for _, key := range []string{"branch", "issuer_id", "authority_stream", "signing_key_id", "issuer_lifecycle_epoch",
		"issuer_restore_marker", "issuer_authority_epoch", "comparison_key_id", "ordinal"} {
		cases["LastMissing"+syncDGuardCamel(key)] = [2]string{readLastMissing(key), "D0003"}
	}
	return cases
}()

// syncDGuardCamel turns a snake_case key into the CamelCase of a leaf name.
func syncDGuardCamel(key string) string {
	var b strings.Builder
	for _, part := range strings.Split(key, "_") {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// syncDReadGuardNames lists the leaves of syncDReadGuardCases in a fixed order.
const syncDReadGuardNames = `LastNonObject LastExtraKey LastMissingBranch LastMissingIssuerId LastMissingAuthorityStream LastMissingSigningKeyId LastMissingIssuerLifecycleEpoch LastMissingIssuerRestoreMarker LastMissingIssuerAuthorityEpoch LastMissingComparisonKeyId LastMissingOrdinal LastBranchNonString LastBranchUnknown LastIssuerIdNonString LastIssuerIdEmpty LastAuthorityStreamNonString LastAuthorityStreamEmpty LastSigningKeyNonString LastSigningKeyEmpty LastLifecycleTypeDigits LastLifecycleBadGrammar LastLifecycleTrailingNewline LastLifecycleLongDigits LastLifecycleAtBound LastLifecycleAboveBound LastLifecycleBeyondBigint LastRestoreMarkerTypeDigits LastRestoreMarkerBadHex LastRestoreMarkerUppercase LastRestoreMarkerLongHex LastAuthorityEpochNonObject LastComparisonKeyNonString LastComparisonKeyEmpty LastOrdinalTypeDigits LastOrdinalBadGrammar LastOrdinalLeadingZero LastOrdinalTrailingNewline LastOrdinalLongDigits LastOrdinalAtBound LastOrdinalAboveBound MissNonObject MissExtraKey MissMissingConflict MissMissingOriginalInput MissMissingComparisonKey MissConflictTypeDigits64 MissOriginalInputTypeDigits MissComparisonKeyNonString MissConflictBadHex MissConflictShortHex MissConflictLongHex MissOriginalInputBadHex MissOriginalInputShortHex MissOriginalInputLongHex MissComparisonKeyEmpty`

// syncDReadGuardPaths lists the leaves of syncDReadGuardNames under the parent.
var syncDReadGuardPaths = func() string {
	var b strings.Builder
	for _, name := range strings.Fields(syncDReadGuardNames) {
		b.WriteString("\nTestSyncDAdmissionSQL/Read/ReadGuards/" + name)
	}
	return b.String()
}()

// syncDReadGuardLeaves runs TestSyncDAdmissionSQL/Read/ReadGuards.
func syncDReadGuardLeaves(f syncDBindingFixture, name string) string {
	c, ok := syncDReadGuardCases[name]
	syncDAssert(f.t, ok, "ReadGuards: no case for leaf "+name)
	f.bind("inbound")
	f.patch(name+": capsule patch failed", c[0])
	message := name + ": a malformed record was not refused D0003 by sync_d_read"
	if c[1] != "D0003" {
		message = name + ": a record at its writer's bound did not get past the guards of sync_d_read"
	}
	f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, c[1], message)
	return ""
}
