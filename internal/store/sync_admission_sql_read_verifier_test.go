package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// The verifier lookup returns stored verifier material for the bound locator.
// "found" in these leaves means a stored row was returned; no leaf claims that
// SQL authenticated a key (A2).
const (
	syncDVerifierKey     = "5555555555555555555555555555555555555555555555555555555555555555"
	syncDVerifierSibling = "6666666666666666666666666666666666666666666666666666666666666666"
	syncDVerifierFound   = "1:true/" + syncDVerifierKey + "/2026-01-01 00:00:00/-"
	syncDVerifierRetired = "1:true/" + syncDVerifierKey + "/2026-01-01 00:00:00/2026-03-01 00:00:00"
	syncDVerifierAbsent  = "1:false/-/-/-"
	// syncDVerifierOnly is a key no other row of the fixture or of a committed
	// leaf holds, so an answer from any row but the bound one is visible (A53).
	syncDVerifierOnly      = "7777777777777777777777777777777777777777777777777777777777777777"
	syncDVerifierOnlyFound = "1:true/" + syncDVerifierOnly + "/2026-01-01 00:00:00/-"
)

// syncDReadVerifierNames lists every Verifier leaf by its short name; the
// paths below are the same set, written out, so a leaf that stops running is
// a census mismatch of the Read parent.
const syncDReadVerifierNames = `Issue IssuePhaseObserved IssuePhaseStaged IssuePhaseReserved IssuePhaseDone IssueReuse IssueReuseNeedsMiss IssueReuseRequiresReuse IssueRequiresNew IssueDispositionLegacy IssueLegacyWithMiss IssueSourceMode HistorySourceMode UnknownUsage NullUsage HistoryAfterReadFound HistoryAfterReadRetired HistoryBranchReuse HistoryInspectOnly HistoryRequiresInspect HistoryWithoutRead NoHistoryRow OtherOperation ExtraExpectedKey ExpectedScalar ExpectedNull IssueMismatchesOpenIssuerId IssueMismatchesOpenAuthorityStream IssueMismatchesOpenSigningKey IssueMismatchesOpenLifecycle IssueMismatchesOpenRestoreMarker IssueMismatchesOpenAuthorityEpoch HistoryMismatchesReadIssuerId HistoryMismatchesReadAuthorityStream HistoryMismatchesReadSigningKey HistoryMismatchesReadLifecycle HistoryMismatchesReadRestoreMarker HistoryMismatchesReadAuthorityEpoch ExpectedMissingIssuerId ExpectedMissingAuthorityStream ExpectedMissingSigningKey ExpectedMissingLifecycle ExpectedMissingRestoreMarker ExpectedMissingAuthorityEpoch MissingIncarnation IncarnationOtherMarker IncarnationOtherAccount HistoryAfterReadBadMaterial AmbiguousHistory CastFailure VerifierOtherAccount VerifierOtherIssuer VerifierOtherStream VerifierOtherKey ReadMissNonObject ReadMissArrayOfKeys ReadMissMissingConflict ReadMissMissingOriginalInput ReadMissMissingComparisonKey ReadMissExtraKey ReadMissConflictTypeDigits64 ReadMissOriginalInputTypeDigits64 ReadMissComparisonKeyNonString ReadMissConflictBadHex ReadMissConflictShortHex ReadMissOriginalInputBadHex ReadMissOriginalInputShortHex ReadMissComparisonKeyEmpty ReadLastMissingBranch ReadLastMissingIssuerId ReadLastMissingAuthorityStream ReadLastMissingSigningKey ReadLastMissingLifecycle ReadLastMissingRestoreMarker ReadLastMissingAuthorityEpoch ReadLastMissingComparisonKey ReadLastMissingOrdinal ReadLastBranchUnknown ReadLastBranchNonString ReadLastIssuerIdEmpty ReadLastIssuerIdTypeDigits ReadLastAuthorityStreamEmpty ReadLastAuthorityStreamTypeDigits ReadLastSigningKeyEmpty ReadLastSigningKeyTypeDigits ReadLastLifecycleBadGrammar ReadLastLifecycleTypeDigits ReadLastRestoreMarkerBadHex ReadLastRestoreMarkerShortHex ReadLastRestoreMarkerTypeDigits ReadLastAuthorityEpochNonObject ReadLastComparisonKeyEmpty ReadLastComparisonKeyTypeDigits ReadLastOrdinalBadGrammar ReadLastOrdinalTypeDigits ReadLastExtraKey ReadLastNonObject ReadLastArrayOfKeys IssuePhaseInitial IssuePhaseNull HistoryPhaseObserved HistoryPhaseStaged HistoryPhaseReserved HistoryPhaseDone HistoryPhaseNull ReadLastLifecycleAtBound ReadLastLifecycleAboveBound ReadLastOrdinalAtBound ReadLastOrdinalAboveBound ReadMissConflictLongHex ReadMissOriginalInputLongHex ReadLastRestoreMarkerLongHex ReadLastLifecycleLongDigits ReadLastOrdinalLongDigits ReadLastOrdinalLeadingZero ReadLastOrdinalTrailingNewline HistoryAfterReadLongMaterial IssuerTamperedCast HistoryRealRead HistoryRealReadOtherIssuerId HistoryRealReadOtherAuthorityStream HistoryRealReadOtherSigningKey HistoryRealReadOtherLifecycle HistoryRealReadOtherRestoreMarker HistoryRealReadOtherAuthorityEpoch`

// syncDReadVerifierLockNames lists the VerifierLocks leaves.
const syncDReadVerifierLockNames = `VerifierRowIssue VerifierRowHistory IncarnationUnlocked`

// syncDReadVerifierPaths is the exact visited set of the two verifier groups.
const syncDReadVerifierPaths = `
TestSyncDAdmissionSQL/Read/Verifier/Issue
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseObserved
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseStaged
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseReserved
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseDone
TestSyncDAdmissionSQL/Read/Verifier/IssueReuse
TestSyncDAdmissionSQL/Read/Verifier/IssueReuseNeedsMiss
TestSyncDAdmissionSQL/Read/Verifier/IssueReuseRequiresReuse
TestSyncDAdmissionSQL/Read/Verifier/IssueRequiresNew
TestSyncDAdmissionSQL/Read/Verifier/IssueDispositionLegacy
TestSyncDAdmissionSQL/Read/Verifier/IssueLegacyWithMiss
TestSyncDAdmissionSQL/Read/Verifier/IssueSourceMode
TestSyncDAdmissionSQL/Read/Verifier/HistorySourceMode
TestSyncDAdmissionSQL/Read/Verifier/UnknownUsage
TestSyncDAdmissionSQL/Read/Verifier/NullUsage
TestSyncDAdmissionSQL/Read/Verifier/HistoryAfterReadFound
TestSyncDAdmissionSQL/Read/Verifier/HistoryAfterReadRetired
TestSyncDAdmissionSQL/Read/Verifier/HistoryBranchReuse
TestSyncDAdmissionSQL/Read/Verifier/HistoryInspectOnly
TestSyncDAdmissionSQL/Read/Verifier/HistoryRequiresInspect
TestSyncDAdmissionSQL/Read/Verifier/HistoryWithoutRead
TestSyncDAdmissionSQL/Read/Verifier/NoHistoryRow
TestSyncDAdmissionSQL/Read/Verifier/OtherOperation
TestSyncDAdmissionSQL/Read/Verifier/ExtraExpectedKey
TestSyncDAdmissionSQL/Read/Verifier/ExpectedScalar
TestSyncDAdmissionSQL/Read/Verifier/ExpectedNull
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenIssuerId
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenAuthorityStream
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenSigningKey
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenLifecycle
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenRestoreMarker
TestSyncDAdmissionSQL/Read/Verifier/IssueMismatchesOpenAuthorityEpoch
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadIssuerId
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadAuthorityStream
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadSigningKey
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadLifecycle
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadRestoreMarker
TestSyncDAdmissionSQL/Read/Verifier/HistoryMismatchesReadAuthorityEpoch
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingIssuerId
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingAuthorityStream
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingSigningKey
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingLifecycle
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingRestoreMarker
TestSyncDAdmissionSQL/Read/Verifier/ExpectedMissingAuthorityEpoch
TestSyncDAdmissionSQL/Read/Verifier/MissingIncarnation
TestSyncDAdmissionSQL/Read/Verifier/IncarnationOtherMarker
TestSyncDAdmissionSQL/Read/Verifier/IncarnationOtherAccount
TestSyncDAdmissionSQL/Read/Verifier/HistoryAfterReadBadMaterial
TestSyncDAdmissionSQL/Read/Verifier/AmbiguousHistory
TestSyncDAdmissionSQL/Read/Verifier/CastFailure
TestSyncDAdmissionSQL/Read/Verifier/VerifierOtherAccount
TestSyncDAdmissionSQL/Read/Verifier/VerifierOtherIssuer
TestSyncDAdmissionSQL/Read/Verifier/VerifierOtherStream
TestSyncDAdmissionSQL/Read/Verifier/VerifierOtherKey
TestSyncDAdmissionSQL/Read/Verifier/ReadMissNonObject
TestSyncDAdmissionSQL/Read/Verifier/ReadMissArrayOfKeys
TestSyncDAdmissionSQL/Read/Verifier/ReadMissMissingConflict
TestSyncDAdmissionSQL/Read/Verifier/ReadMissMissingOriginalInput
TestSyncDAdmissionSQL/Read/Verifier/ReadMissMissingComparisonKey
TestSyncDAdmissionSQL/Read/Verifier/ReadMissExtraKey
TestSyncDAdmissionSQL/Read/Verifier/ReadMissConflictTypeDigits64
TestSyncDAdmissionSQL/Read/Verifier/ReadMissOriginalInputTypeDigits64
TestSyncDAdmissionSQL/Read/Verifier/ReadMissComparisonKeyNonString
TestSyncDAdmissionSQL/Read/Verifier/ReadMissConflictBadHex
TestSyncDAdmissionSQL/Read/Verifier/ReadMissConflictShortHex
TestSyncDAdmissionSQL/Read/Verifier/ReadMissOriginalInputBadHex
TestSyncDAdmissionSQL/Read/Verifier/ReadMissOriginalInputShortHex
TestSyncDAdmissionSQL/Read/Verifier/ReadMissComparisonKeyEmpty
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingBranch
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingIssuerId
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingAuthorityStream
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingSigningKey
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingLifecycle
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingRestoreMarker
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingAuthorityEpoch
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingComparisonKey
TestSyncDAdmissionSQL/Read/Verifier/ReadLastMissingOrdinal
TestSyncDAdmissionSQL/Read/Verifier/ReadLastBranchUnknown
TestSyncDAdmissionSQL/Read/Verifier/ReadLastBranchNonString
TestSyncDAdmissionSQL/Read/Verifier/ReadLastIssuerIdEmpty
TestSyncDAdmissionSQL/Read/Verifier/ReadLastIssuerIdTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastAuthorityStreamEmpty
TestSyncDAdmissionSQL/Read/Verifier/ReadLastAuthorityStreamTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastSigningKeyEmpty
TestSyncDAdmissionSQL/Read/Verifier/ReadLastSigningKeyTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastLifecycleBadGrammar
TestSyncDAdmissionSQL/Read/Verifier/ReadLastLifecycleTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastRestoreMarkerBadHex
TestSyncDAdmissionSQL/Read/Verifier/ReadLastRestoreMarkerShortHex
TestSyncDAdmissionSQL/Read/Verifier/ReadLastRestoreMarkerTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastAuthorityEpochNonObject
TestSyncDAdmissionSQL/Read/Verifier/ReadLastComparisonKeyEmpty
TestSyncDAdmissionSQL/Read/Verifier/ReadLastComparisonKeyTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalBadGrammar
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalTypeDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastExtraKey
TestSyncDAdmissionSQL/Read/Verifier/ReadLastNonObject
TestSyncDAdmissionSQL/Read/Verifier/ReadLastArrayOfKeys
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseInitial
TestSyncDAdmissionSQL/Read/Verifier/IssuePhaseNull
TestSyncDAdmissionSQL/Read/Verifier/HistoryPhaseObserved
TestSyncDAdmissionSQL/Read/Verifier/HistoryPhaseStaged
TestSyncDAdmissionSQL/Read/Verifier/HistoryPhaseReserved
TestSyncDAdmissionSQL/Read/Verifier/HistoryPhaseDone
TestSyncDAdmissionSQL/Read/Verifier/HistoryPhaseNull
TestSyncDAdmissionSQL/Read/Verifier/ReadLastLifecycleAtBound
TestSyncDAdmissionSQL/Read/Verifier/ReadLastLifecycleAboveBound
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalAtBound
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalAboveBound
TestSyncDAdmissionSQL/Read/Verifier/ReadMissConflictLongHex
TestSyncDAdmissionSQL/Read/Verifier/ReadMissOriginalInputLongHex
TestSyncDAdmissionSQL/Read/Verifier/ReadLastRestoreMarkerLongHex
TestSyncDAdmissionSQL/Read/Verifier/ReadLastLifecycleLongDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalLongDigits
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalLeadingZero
TestSyncDAdmissionSQL/Read/Verifier/ReadLastOrdinalTrailingNewline
TestSyncDAdmissionSQL/Read/Verifier/HistoryAfterReadLongMaterial
TestSyncDAdmissionSQL/Read/Verifier/IssuerTamperedCast
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealRead
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherIssuerId
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherAuthorityStream
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherSigningKey
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherLifecycle
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherRestoreMarker
TestSyncDAdmissionSQL/Read/Verifier/HistoryRealReadOtherAuthorityEpoch
TestSyncDAdmissionSQL/Read/VerifierLocks/VerifierRowIssue
TestSyncDAdmissionSQL/Read/VerifierLocks/VerifierRowHistory
TestSyncDAdmissionSQL/Read/VerifierLocks/IncarnationUnlocked`

// syncDVerifierIssuer is the open issuer object the fixture capsule carries.
func syncDVerifierIssuer() map[string]any {
	return map[string]any{"issuer_id": "fixture-issuer", "issuer_lifecycle_epoch": "0", "issuer_restore_marker": syncDMarker,
		"authority_stream": "fixture-stream", "issuer_authority_epoch": `{"epoch":"0","scope":"account"}`,
		"signing_key_id": "fixture-key"}
}

// syncDVerifierLocator is the locator of readLastGood(): the six keys sync_d_read
// returns as its history object, with the authority epoch as an object.
func syncDVerifierLocator() map[string]any {
	return map[string]any{"issuer_id": "fixture-issuer", "authority_stream": "fixture-rls", "signing_key_id": "fixture-key",
		"issuer_lifecycle_epoch": "0", "issuer_restore_marker": syncDMarker,
		"issuer_authority_epoch": map[string]any{"epoch": "0", "scope": "account"}}
}

func syncDVerifierJSON(fields map[string]any) string {
	encoded, _ := json.Marshal(fields)
	return string(encoded)
}

// syncDVerifierWith returns the object with one key replaced, or removed when value is nil.
func syncDVerifierWith(fields map[string]any, key string, value any) string {
	if value == nil {
		delete(fields, key)
	} else {
		fields[key] = value
	}
	return syncDVerifierJSON(fields)
}

// syncDVerifierReadMiss is a read_miss key of the exact shape sync_d_read writes.
func syncDVerifierReadMiss() string {
	return `{"read_miss":{"conflict":"` + strings.Repeat("ab", 32) + `","original_input":"` +
		strings.Repeat("cd", 32) + `","comparison_key_id":"ck-v1"}}`
}

// verifierCall returns one text row: the row count and each returned row.
func (f syncDBindingFixture) verifierCall(usage, expected any) *sql.Row {
	return f.tx.QueryRowContext(context.Background(), `SELECT count(*)::text || ':' || coalesce(string_agg(
		v.found::text || '/' || coalesce(encode(v.public_key,'hex'),'-') || '/' ||
		coalesce(to_char(v.valid_from AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS'),'-') || '/' ||
		coalesce(to_char(v.retired_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS'),'-'), ','),'')
		FROM sync_d_verifier($1,decode($2,'hex'),$3,$4,$5,$6::jsonb) AS v`,
		f.account, syncDOp, f.xid, f.pid, usage, expected)
}

func (f syncDBindingFixture) verifierExpect(usage, expected any, want, failure string) {
	f.t.Helper()
	var got string
	err := f.verifierCall(usage, expected).Scan(&got)
	syncDAssert(f.t, err == nil && got == want, f.text(failure))
}

func (f syncDBindingFixture) verifierRefused(usage, expected any, state, failure string) {
	f.t.Helper()
	f.statement(func() *sql.Row { return f.verifierCall(usage, expected) }, state, failure)
}

// verifierSeed stores one verifier row; a retired row gets a fixed retirement.
func (f syncDBindingFixture) verifierSeed(failure, account, issuer, stream, key, public string, retired bool) {
	f.t.Helper()
	f.exec(failure, `INSERT INTO sync_verifier_history
		(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from,retired_at)
		VALUES ($1,$2,$3,$4,decode($5,'hex'),'2026-01-01T00:00:00Z',
			CASE WHEN $6 THEN '2026-03-01T00:00:00Z'::timestamptz END)`, account, issuer, stream, key, public, retired)
}

// issueReady binds an inbound admission with the default open issuer, moves
// the capsule to `observed` (the only phase of the issuance lookup, A70), and
// stores that issuer's verifier row.
func (f *syncDBindingFixture) issueReady(name string) {
	f.t.Helper()
	f.bind("inbound")
	// The owner's change of the capsule reaches observed; no routine of this cut moves a phase (A70).
	f.patch(name+": observed phase patch failed", `{"phase":"observed"}`)
	f.verifierSeed(name+": issuer verifier row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierKey, false)
}

// historyReady binds an inbound admission, writes as owner the read_last record
// sync_d_read writes (that routine is not at this head), and stores its verifier row.
func (f *syncDBindingFixture) historyReady(name, readLast string) {
	f.t.Helper()
	f.bind("inbound")
	f.patch(name+": read_last patch failed", readLast)
	f.verifierSeed(name+": history verifier row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierKey, false)
}

// seedForeignAccount stores another account that holds no binding.
func (f syncDBindingFixture) seedForeignAccount(name, account string) {
	f.t.Helper()
	f.exec(name+": foreign account seed failed", "INSERT INTO accounts (id) VALUES ($1)", account)
}

// syncDVerifierFields names the six locator keys with the value each mismatch leaf uses.
var syncDVerifierFields = []struct {
	suffix, key string
	issue       any
	history     any
}{
	{"IssuerId", "issuer_id", "other-issuer", "other-issuer"},
	{"AuthorityStream", "authority_stream", "other-stream", "other-stream"},
	{"SigningKey", "signing_key_id", "other-key", "other-key"},
	{"Lifecycle", "issuer_lifecycle_epoch", "1", "1"},
	{"RestoreMarker", "issuer_restore_marker", strings.Repeat("33", 16), strings.Repeat("33", 16)},
	{"AuthorityEpoch", "issuer_authority_epoch", `{"epoch":"1","scope":"account"}`, map[string]any{"epoch": "1", "scope": "account"}},
}

// syncDReadVerifierFieldLeaves runs the per-key leaves: a mismatch of one key
// of the expected object against the open issuer or the read_last locator, and
// an expected object without one key.
func syncDReadVerifierFieldLeaves(f syncDBindingFixture, name string) bool {
	for _, field := range syncDVerifierFields {
		switch name {
		case "IssueMismatchesOpen" + field.suffix:
			f.issueReady(name)
			f.verifierRefused("issue", syncDVerifierWith(syncDVerifierIssuer(), field.key, field.issue), "D0001",
				"IssueMismatchesOpen"+field.suffix+": expected differing from the open issuer in "+field.key+" was not refused D0001")
			return true
		case "HistoryMismatchesRead" + field.suffix:
			f.historyReady(name, readLastGood())
			f.verifierRefused("history", syncDVerifierWith(syncDVerifierLocator(), field.key, field.history), "D0001",
				"HistoryMismatchesRead"+field.suffix+": expected differing from read_last in "+field.key+" was not refused D0001")
			return true
		case "ExpectedMissing" + field.suffix:
			f.issueReady(name)
			f.verifierRefused("issue", syncDVerifierWith(syncDVerifierIssuer(), field.key, nil), "D0001",
				"ExpectedMissing"+field.suffix+": expected without "+field.key+" was not refused D0001")
			return true
		}
	}
	return false
}

// syncDReadVerifierLeaves runs every leaf of TestSyncDAdmissionSQL/Read/Verifier.
func syncDReadVerifierLeaves(f syncDBindingFixture, name string) string {
	if syncDReadVerifierFieldLeaves(f, name) || syncDReadVerifierGuardLeaves(f, name) || syncDReadVerifierPhaseLeaves(f, name) {
		return ""
	}
	issuer := syncDVerifierJSON(syncDVerifierIssuer())
	locator := syncDVerifierJSON(syncDVerifierLocator())
	switch name {
	case "Issue":
		// The owner's change of the capsule reaches observed (issueReady); no routine of this cut moves a phase.
		f.issueReady(name)
		f.verifierExpect("issue", issuer, syncDVerifierFound, "Issue: open issuer lookup did not return its stored row")
	case "IssuePhaseObserved":
		// The owner writes observed explicitly here, the one phase the issuance lookup accepts (A70).
		f.issueReady(name)
		f.patch(name+": phase patch failed", `{"phase":"observed"}`)
		f.verifierExpect("issue", issuer, syncDVerifierFound, name+": issuance lookup in observed did not return its stored row")
	case "IssueReuse":
		// The owner's change of the capsule reaches observed (issueReady); no routine of this cut moves a phase.
		f.issueReady(name)
		f.patch("IssueReuse: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("IssueReuse: read_miss patch failed", syncDVerifierReadMiss())
		f.verifierExpect("issue", issuer, syncDVerifierFound, "IssueReuse: terminal lookup with a recorded miss did not return its stored row")
	case "IssueReuseNeedsMiss":
		f.issueReady(name)
		f.patch("IssueReuseNeedsMiss: disposition patch failed", `{"disposition":"terminal"}`)
		f.verifierRefused("issue", issuer, "D0001", "IssueReuseNeedsMiss: terminal lookup without a recorded miss was not refused D0001")
	case "IssueReuseRequiresReuse":
		f.issueReady(name)
		f.patch("IssueReuseRequiresReuse: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("IssueReuseRequiresReuse: read_miss patch failed", syncDVerifierReadMiss())
		f.capability("preferences.d.reuse")
		f.verifierRefused("issue", issuer, "D0001", "IssueReuseRequiresReuse: terminal lookup without the reuse right was not refused D0001")
	case "IssueRequiresNew":
		f.issueReady(name)
		f.capability("preferences.d.new")
		f.verifierRefused("issue", issuer, "D0001", "IssueRequiresNew: absent lookup without the new right was not refused D0001")
	case "IssueDispositionLegacy":
		f.issueReady(name)
		f.patch("IssueDispositionLegacy: disposition patch failed", `{"disposition":"legacy"}`)
		f.verifierRefused("issue", issuer, "D0001", "IssueDispositionLegacy: legacy disposition was not refused D0001")
	case "IssueLegacyWithMiss":
		f.issueReady(name)
		f.patch("IssueLegacyWithMiss: disposition patch failed", `{"disposition":"legacy"}`)
		f.patch("IssueLegacyWithMiss: read_miss patch failed", syncDVerifierReadMiss())
		f.verifierRefused("issue", issuer, "D0001", "IssueLegacyWithMiss: legacy disposition with a recorded miss was not refused D0001")
	case "IssueSourceMode":
		f.bind("source")
		// The owner's change of the capsule reaches observed, so only the mode can refuse (A70).
		f.patch(name+": observed phase patch failed", `{"phase":"observed"}`)
		f.verifierSeed(name+": verifier row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierKey, false)
		f.verifierRefused("issue", issuer, "D0001", "IssueSourceMode: a source binding was not refused D0001")
	case "HistorySourceMode":
		// The source capsule carries a usable read_last and its row, so only
		// the binding's mode can refuse the lookup.
		f.bind("source")
		f.patch("HistorySourceMode: read_last patch failed", readLastGood())
		f.verifierSeed("HistorySourceMode: verifier row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierKey, false)
		f.verifierRefused("history", locator, "D0001", "HistorySourceMode: a source binding was not refused D0001")
	case "UnknownUsage", "NullUsage":
		// A read_last and its row are present, so a usage that slipped into the
		// history arm would answer found instead of being refused.
		f.historyReady(name, readLastGood())
		usage := map[string]any{"UnknownUsage": "other", "NullUsage": nil}[name]
		f.verifierRefused(usage, locator, "D0001", name+": the usage was not refused D0001")
	case "HistoryAfterReadFound":
		f.historyReady(name, readLastGood())
		f.verifierExpect("history", locator, syncDVerifierFound, "HistoryAfterReadFound: read_last locator lookup did not return its stored row")
	case "HistoryAfterReadRetired":
		f.bind("inbound")
		f.patch("HistoryAfterReadRetired: read_last patch failed", readLastGood())
		f.verifierSeed("HistoryAfterReadRetired: retired verifier row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierKey, true)
		f.verifierExpect("history", locator, syncDVerifierRetired, "HistoryAfterReadRetired: retired row was not returned with its retirement")
	case "HistoryBranchReuse":
		f.historyReady(name, readLastWithOverride("", map[string]string{"branch": `"reuse"`}, ""))
		f.verifierExpect("history", locator, syncDVerifierFound, "HistoryBranchReuse: a reuse read_last locator lookup did not return its stored row")
	case "HistoryInspectOnly":
		f.historyReady(name, readLastGood())
		f.capability("preferences.d.new")
		f.capability("preferences.d.reuse")
		f.verifierExpect("history", locator, syncDVerifierFound, "HistoryInspectOnly: history lookup with the inspect right only did not return its stored row")
	case "HistoryRequiresInspect":
		f.historyReady(name, readLastGood())
		f.capability("preferences.d.inspect")
		f.verifierRefused("history", locator, "D0001", "HistoryRequiresInspect: history lookup without the inspect right was not refused D0001")
	case "HistoryWithoutRead":
		f.bind("inbound")
		f.verifierSeed("HistoryWithoutRead: verifier row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierKey, false)
		f.verifierRefused("history", locator, "D0001", "HistoryWithoutRead: history lookup without read_last was not refused D0001")
	case "NoHistoryRow":
		f.bind("inbound")
		f.patch("NoHistoryRow: read_last patch failed", readLastGood())
		f.verifierExpect("history", locator, syncDVerifierAbsent, "NoHistoryRow: a locator without a stored row did not answer not found")
	case "OtherOperation":
		// The binding is for syncDOp; a lookup naming another operation of the
		// same account is refused before any row is read.
		f.issueReady(name)
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT count(*)::text FROM sync_d_verifier($1,decode($2,'hex'),$3,$4,'issue',$5::jsonb)",
				f.account, syncDPeerOp, f.xid, f.pid, issuer)
		}, "D0001", "OtherOperation: a lookup naming another operation was not refused D0001")
	case "ExtraExpectedKey":
		f.issueReady(name)
		f.verifierRefused("issue", syncDVerifierWith(syncDVerifierIssuer(), "extra", "x"), "D0001", "ExtraExpectedKey: expected with an extra key was not refused D0001")
	case "ExpectedScalar":
		f.issueReady(name)
		f.verifierRefused("issue", `"x"`, "D0001", "ExpectedScalar: a scalar expected was not refused D0001")
	case "ExpectedNull":
		f.issueReady(name)
		f.verifierRefused("issue", nil, "D0001", "ExpectedNull: a null expected was not refused D0001")
	default:
		return syncDReadVerifierEvidenceLeaves(f, name)
	}
	return ""
}

// syncDReadVerifierEvidenceLeaves are the leaves about the stored rows the lookup reads.
func syncDReadVerifierEvidenceLeaves(f syncDBindingFixture, name string) string {
	locator := syncDVerifierLocator()
	switch name {
	case "MissingIncarnation":
		// The issuer incarnation (5, marker) is absent; the account holds (0, marker).
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"5"`}, ""))
		f.verifierExpect("history", syncDVerifierWith(locator, "issuer_lifecycle_epoch", "5"), syncDVerifierAbsent,
			"MissingIncarnation: a locator whose issuer incarnation is absent did not answer not found")
	case "IncarnationOtherMarker":
		marker := strings.Repeat("33", 16)
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_restore_marker": `"` + marker + `"`}, ""))
		f.verifierExpect("history", syncDVerifierWith(locator, "issuer_restore_marker", marker), syncDVerifierAbsent,
			"IncarnationOtherMarker: an incarnation with another restore marker was used")
	case "IncarnationOtherAccount":
		// Only another account holds the issuer incarnation (7, marker).
		other := "Afixture.verifier.incarnation"
		f.seedForeignAccount(name, other)
		f.exec("IncarnationOtherAccount: foreign incarnation seed failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,7,decode($2,'hex'),decode(repeat('35',16),'hex'),decode(repeat('45',16),'hex'),'fixture','installed')`, other, syncDMarker)
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"7"`}, ""))
		f.verifierExpect("history", syncDVerifierWith(locator, "issuer_lifecycle_epoch", "7"), syncDVerifierAbsent,
			"IncarnationOtherAccount: another account's incarnation was used")
	case "HistoryAfterReadBadMaterial":
		f.bind("inbound")
		f.patch("HistoryAfterReadBadMaterial: read_last patch failed", readLastGood())
		f.exec("HistoryAfterReadBadMaterial: public key check drop failed",
			"ALTER TABLE sync_verifier_history DROP CONSTRAINT sync_verifier_history_public_key_check")
		f.verifierSeed("HistoryAfterReadBadMaterial: short key seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", strings.Repeat("55", 31), false)
		f.verifierExpect("history", syncDVerifierJSON(locator), syncDVerifierAbsent,
			"HistoryAfterReadBadMaterial: a stored key that is not 32 bytes was returned")
	case "AmbiguousHistory":
		f.bind("inbound")
		f.patch("AmbiguousHistory: read_last patch failed", readLastGood())
		f.exec("AmbiguousHistory: primary key drop failed", "ALTER TABLE sync_verifier_history DROP CONSTRAINT sync_verifier_history_pkey CASCADE")
		f.verifierSeed("AmbiguousHistory: first row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierKey, false)
		f.verifierSeed("AmbiguousHistory: second row seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", syncDVerifierSibling, false)
		f.verifierRefused("history", syncDVerifierJSON(locator), "D0002", "AmbiguousHistory: two stored rows for one locator were not refused D0002")
	case "CastFailure":
		// 19 digits match the read_last grammar but overflow bigint; the bound of
		// the writer's column refuses them before any cast (A71).
		const huge = "9999999999999999999"
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"` + huge + `"`}, ""))
		f.verifierRefused("history", syncDVerifierWith(locator, "issuer_lifecycle_epoch", huge), "D0003",
			"CastFailure: an out-of-range lifecycle epoch was not refused D0003")
	case "VerifierOtherAccount", "VerifierOtherIssuer", "VerifierOtherStream", "VerifierOtherKey":
		// A sibling row that differs in one key is stored first and sorts first,
		// then the bound row; only the bound row may count or be returned. The
		// bound row's key is held by no other row, committed rows of earlier
		// leaves included, so a row of another account cannot pass for it.
		f.bind("inbound")
		// The owner's change of the capsule reaches observed; no routine of this cut moves a phase (A70).
		f.patch(name+": observed phase patch failed", `{"phase":"observed"}`)
		account, issuer, stream, key := f.account, "fixture-issuer", "fixture-stream", "fixture-key"
		switch name {
		case "VerifierOtherAccount":
			account = "Afixture.verifier.sibling"
			f.seedForeignAccount(name, account)
		case "VerifierOtherIssuer":
			issuer = "a-issuer"
		case "VerifierOtherStream":
			stream = "a-stream"
		default:
			key = "a-key"
		}
		f.verifierSeed(name+": sibling row seed failed", account, issuer, stream, key, syncDVerifierSibling, false)
		f.verifierSeed(name+": bound row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierOnly, false)
		f.verifierExpect("issue", syncDVerifierJSON(syncDVerifierIssuer()), syncDVerifierOnlyFound,
			name+": a sibling row decided the lookup")
	default:
		f.t.Fatal("unknown verifier leaf " + name)
	}
	return ""
}
