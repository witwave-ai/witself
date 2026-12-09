package store

import (
	"context"
	"strings"
)

// syncDVerifierLifecycleBound and syncDVerifierOrdinalBound are what sync_d_read
// can write into read_last (A71): sync_receipts.issuer_lifecycle_epoch has
// CHECK 0..9007199254740991 (sync_migrations/0001_sync_schema.sql:85) and
// sync_publication_outbox.through_ordinal is a bigint (:199).
const (
	syncDVerifierLifecycleBound = "9007199254740991"
	syncDVerifierOrdinalBound   = "9223372036854775807"
)

// syncDVerifierRealReadOther names, per locator key, a value another locator
// has; the authority stream is the open issuer's, whose row is stored too.
var syncDVerifierRealReadOther = map[string][2]string{
	"HistoryRealReadOtherIssuerId":        {"issuer_id", `"other-issuer"`},
	"HistoryRealReadOtherAuthorityStream": {"authority_stream", `"fixture-stream"`},
	"HistoryRealReadOtherSigningKey":      {"signing_key_id", `"other-key"`},
	"HistoryRealReadOtherLifecycle":       {"issuer_lifecycle_epoch", `"1"`},
	"HistoryRealReadOtherRestoreMarker":   {"issuer_restore_marker", `"` + strings.Repeat("33", 16) + `"`},
	"HistoryRealReadOtherAuthorityEpoch":  {"issuer_authority_epoch", `{"epoch":"1","scope":"account"}`},
}

// syncDReadVerifierPhaseLeaves runs the leaves of the phases (A70), the bounds
// of the numbers in read_last (A71), a stored key one byte too long and a
// corrupted immutable issuer (A71/A72), and the history usage against the real
// sync_d_read (A65). No routine of this cut moves a phase: every phase other
// than initial is the owner's change of the capsule, never a test of the
// routine that will move it.
func syncDReadVerifierPhaseLeaves(f syncDBindingFixture, name string) bool {
	issuer := syncDVerifierJSON(syncDVerifierIssuer())
	locator := syncDVerifierLocator()
	if other, ok := syncDVerifierRealReadOther[name]; ok {
		recorded := f.verifierRealRead(name)
		f.verifierRefused("history", f.jsonbSet(name, recorded, other[0], other[1]), "D0001",
			name+": a locator other than the one sync_d_read recorded was not refused D0001")
		return true
	}
	switch name {
	case "IssuePhaseInitial", "IssuePhaseStaged", "IssuePhaseDone":
		// The row is stored and expected is the open issuer, so only the phase can refuse.
		f.issueReady(name)
		f.patch(name+": phase patch failed", `{"phase":"`+strings.ToLower(strings.TrimPrefix(name, "IssuePhase"))+`"}`)
		f.verifierRefused("issue", issuer, "D0001", name+": issuance lookup outside observed and reserved was not refused D0001")
	case "IssuePhaseReserved":
		// A114 OC10 (piece FIN2): the finish needs the issuance lookup at
		// reserved, so it returns the stored row there as at observed.
		f.issueReady(name)
		f.patch(name+": phase patch failed", `{"phase":"reserved"}`)
		f.verifierExpect("issue", issuer, syncDVerifierFound, name+": issuance lookup at reserved did not return its stored row")
	case "HistoryPhaseObserved", "HistoryPhaseStaged", "HistoryPhaseReserved", "HistoryPhaseDone":
		// read_last and its row are present, so only the phase can refuse.
		f.historyReady(name, readLastGood())
		f.patch(name+": phase patch failed", `{"phase":"`+strings.ToLower(strings.TrimPrefix(name, "HistoryPhase"))+`"}`)
		f.verifierRefused("history", syncDVerifierJSON(locator), "D0001", name+": historical lookup outside initial was not refused D0001")
	case "IssuePhaseNull":
		// sync_d_require refuses a capsule without a phase (D0003) before the lookup's phase check.
		f.issueReady(name)
		f.patch(name+": phase patch failed", `{"phase":null}`)
		f.verifierRefused("issue", issuer, "D0003", "IssuePhaseNull: an issuance lookup on a capsule without a phase was not refused D0003")
	case "HistoryPhaseNull":
		f.historyReady(name, readLastGood())
		f.patch(name+": phase patch failed", `{"phase":null}`)
		f.verifierRefused("history", syncDVerifierJSON(locator), "D0003", "HistoryPhaseNull: a historical lookup on a capsule without a phase was not refused D0003")
	case "ReadLastLifecycleAtBound":
		// The largest epoch the writer can write is well formed; no incarnation has it.
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"` + syncDVerifierLifecycleBound + `"`}, ""))
		f.verifierExpect("history", syncDVerifierWith(locator, "issuer_lifecycle_epoch", syncDVerifierLifecycleBound), syncDVerifierAbsent,
			"ReadLastLifecycleAtBound: a lifecycle epoch at its writer's bound did not answer not found")
	case "ReadLastLifecycleAboveBound":
		const above = "9007199254740992"
		f.historyReady(name, readLastWithOverride("", map[string]string{"issuer_lifecycle_epoch": `"` + above + `"`}, ""))
		f.verifierRefused("history", syncDVerifierWith(locator, "issuer_lifecycle_epoch", above), "D0003",
			"ReadLastLifecycleAboveBound: a lifecycle epoch above its writer's bound was not refused D0003")
	case "ReadLastOrdinalAtBound":
		f.historyReady(name, readLastWithOverride("", map[string]string{"ordinal": `"` + syncDVerifierOrdinalBound + `"`}, ""))
		f.verifierExpect("history", syncDVerifierJSON(locator), syncDVerifierFound,
			"ReadLastOrdinalAtBound: an ordinal at its writer's bound did not return the stored row")
	case "ReadLastOrdinalAboveBound":
		f.historyReady(name, readLastWithOverride("", map[string]string{"ordinal": `"9223372036854775808"`}, ""))
		f.verifierRefused("history", syncDVerifierJSON(locator), "D0003",
			"ReadLastOrdinalAboveBound: an ordinal above its writer's bound was not refused D0003")
	case "HistoryAfterReadLongMaterial":
		// A72: a stored key one byte too long is not 32 bytes either.
		f.bind("inbound")
		f.patch(name+": read_last patch failed", readLastGood())
		f.exec(name+": public key check drop failed",
			"ALTER TABLE sync_verifier_history DROP CONSTRAINT sync_verifier_history_public_key_check")
		f.verifierSeed(name+": long key seed failed", f.account, "fixture-issuer", "fixture-rls", "fixture-key", strings.Repeat("55", 33), false)
		f.verifierExpect("history", syncDVerifierJSON(locator), syncDVerifierAbsent,
			"HistoryAfterReadLongMaterial: a stored key of 33 bytes was returned")
	case "IssuerTamperedCast":
		// The open issuer is immutable and sync_d_open validated it; the test, as
		// owner, corrupts its restore marker, the one way a cast of this routine
		// can still fail once read_last is bounded (A71). The handler answers D0002.
		f.issueReady(name)
		tampered := syncDVerifierWith(syncDVerifierIssuer(), "issuer_restore_marker", strings.Repeat("gg", 16))
		f.patch(name+": issuer patch failed", `{"issuer":`+tampered+`}`)
		f.verifierRefused("issue", tampered, "D0002", "IssuerTamperedCast: a cast failure was not refused D0002")
	case "HistoryRealRead":
		recorded := f.verifierRealRead(name)
		f.verifierExpect("history", recorded, syncDVerifierFound,
			"HistoryRealRead: the locator sync_d_read recorded did not return its stored row")
	default:
		return false
	}
	return true
}

// verifierRealRead runs the real sync_d_read (piece 3) on a receipt at ordinal 2
// of a stream that is not the open issuer's; no test writes read_last. The open
// issuer's stream holds a row with another key, so an answer from the wrong
// row is visible. It returns the locator the read recorded in read_last, after
// checking that it is the history object the read returned. The receiver is a
// pointer so the binding's header reaches the caller's later lookups.
func (f *syncDBindingFixture) verifierRealRead(name string) string {
	f.t.Helper()
	ctx := context.Background()
	f.bind("inbound")
	f.seedHistoricalChain(name, 2)
	f.verifierSeed(name+": open issuer row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierSibling, false)
	var history string
	err := f.tx.QueryRowContext(ctx, "SELECT history::text FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
		f.account, syncDOp, f.xid, f.pid).Scan(&history)
	syncDAssert(f.t, err == nil, f.text(name+": the real ordinary read did not succeed"))
	var recorded string
	var same bool
	err = f.tx.QueryRowContext(ctx, `SELECT l::text, l = $2::jsonb FROM (
		SELECT (manifest_version::jsonb->'read_last') - ARRAY['branch','comparison_key_id','ordinal'] AS l
		FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user AND NOT enabled
		AND capability LIKE '$d/open/%') AS r`, f.account, history).Scan(&recorded, &same)
	syncDAssert(f.t, err == nil && same && strings.Contains(recorded, `"authority_stream": "`+syncDReadHistoricalStream+`"`),
		f.text(name+": the read did not record the locator it returned"))
	return recorded
}

// jsonbSet returns the object with one key set to a raw JSON value.
func (f syncDBindingFixture) jsonbSet(name, object, key, value string) string {
	f.t.Helper()
	var out string
	err := f.tx.QueryRowContext(context.Background(), "SELECT ($1::jsonb || jsonb_build_object($2::text,$3::jsonb))::text",
		object, key, value).Scan(&out)
	syncDAssert(f.t, err == nil, f.text(name+": locator variant could not be built"))
	return out
}
