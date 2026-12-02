package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
)

// syncDContextCall calls sync_d_context on the fixture and returns a row that
// scans to (original_present, issuer_present). The context routine is the one
// public ReadSQL entry piece 1 installs; it is read-only and takes no row lock.
func (f syncDBindingFixture) syncDContextCall(realm, agent string) *sql.Row {
	return f.tx.QueryRowContext(context.Background(),
		"SELECT original_present, issuer_present FROM sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
		f.account, syncDOp, f.xid, f.pid, realm, agent)
}

// syncDContextExpect scans a healthy sync_d_context call and asserts the pair.
func (f syncDBindingFixture) syncDContextExpect(realm, agent string, wantOriginal, wantIssuer bool, failure string) {
	f.t.Helper()
	var op, ip bool
	err := f.syncDContextCall(realm, agent).Scan(&op, &ip)
	syncDAssert(f.t, err == nil, f.text(failure+": sync_d_context returned an error"))
	syncDAssert(f.t, op == wantOriginal && ip == wantIssuer, f.text(failure+": present flags differ"))
}

// syncDReadFoundationPaths is the exact expected visited-leaf set for the Read
// parent's piece-1 cut. One line per leaf, dark-leaf friendly (no re-ordering
// below).
const syncDReadFoundationPaths = `
TestSyncDAdmissionSQL/Read/DraftNamespace
TestSyncDAdmissionSQL/Read/Context/Absent
TestSyncDAdmissionSQL/Read/Context/AccountSpecificPeek
TestSyncDAdmissionSQL/Read/Context/AmbiguousOriginal
TestSyncDAdmissionSQL/Read/Context/AmbiguousIssuer
TestSyncDAdmissionSQL/Read/Context/BothPresent
TestSyncDAdmissionSQL/Read/Context/BranchAbsentNew
TestSyncDAdmissionSQL/Read/Context/BranchPhaseInitial
TestSyncDAdmissionSQL/Read/Context/BranchTerminalReuse
TestSyncDAdmissionSQL/Read/Context/CastFailure
TestSyncDAdmissionSQL/Read/Context/DispositionTerminalOnly
TestSyncDAdmissionSQL/Read/Context/DispositionUnknown
TestSyncDAdmissionSQL/Read/Context/EnabledFilter
TestSyncDAdmissionSQL/Read/Context/ForeignPrincipalPeek
TestSyncDAdmissionSQL/Read/Context/IncarnationAccountFilter
TestSyncDAdmissionSQL/Read/Context/IncarnationLifecycleFilter
TestSyncDAdmissionSQL/Read/Context/IncarnationRestoreMarker
TestSyncDAdmissionSQL/Read/Context/IncomingLifecycleNull
TestSyncDAdmissionSQL/Read/Context/IncomingMarkerNull
TestSyncDAdmissionSQL/Read/Context/IssuerIncarnationAccount
TestSyncDAdmissionSQL/Read/Context/IssuerIncarnationLifecycle
TestSyncDAdmissionSQL/Read/Context/IssuerIncarnationMarker
TestSyncDAdmissionSQL/Read/Context/IssuerLifecycleNull
TestSyncDAdmissionSQL/Read/Context/IssuerMarkerNull
TestSyncDAdmissionSQL/Read/Context/MalformedTarget
TestSyncDAdmissionSQL/Read/Context/ModePeekMissing
TestSyncDAdmissionSQL/Read/Context/ModePeekRevokedFilter
TestSyncDAdmissionSQL/Read/Context/OriginalAbsent
TestSyncDAdmissionSQL/Read/Context/ReadMissComparisonKeyNonString
TestSyncDAdmissionSQL/Read/Context/ReadMissConflictBadHex
TestSyncDAdmissionSQL/Read/Context/ReadMissConflictShortHex
TestSyncDAdmissionSQL/Read/Context/ReadMissConflictTypeDigits64
TestSyncDAdmissionSQL/Read/Context/ReadMissCorrupt
TestSyncDAdmissionSQL/Read/Context/ReadMissExtraKey
TestSyncDAdmissionSQL/Read/Context/ReadMissMissingKey
TestSyncDAdmissionSQL/Read/Context/ReadMissNonObject
TestSyncDAdmissionSQL/Read/Context/ReadMissNonString
TestSyncDAdmissionSQL/Read/Context/ReadMissOriginalInputBadHex
TestSyncDAdmissionSQL/Read/Context/ReadMissOriginalInputShortHex
TestSyncDAdmissionSQL/Read/Context/ReadMissOriginalInputTypeDigits64
TestSyncDAdmissionSQL/Read/Context/SourceIssuerTrue
TestSyncDAdmissionSQL/Read/Context/SourceOriginalPresent
TestSyncDAdmissionSQL/Read/Context/TerminalNoMissDenied
TestSyncDAdmissionSQL/Read/Context/TerminalWithPhaseObserved
TestSyncDAdmissionSQL/Read/Context/WrongAgent
TestSyncDAdmissionSQL/Read/Context/WrongRealm`

// syncDReadParent runs TestSyncDAdmissionSQL/Read. Piece 1 of the ReadSQL cut
// installs sync_d_context only; the other three ReadSQL routines belong to
// piece 2 (LC-S6D-S0B-READ2) with the leaves this file names in its STOPs.
func syncDReadParent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	ctx := context.Background()
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "sync_d_context leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	leaf(t, "DraftNamespace", func(t *testing.T) {
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, db, schema, true), "sync_d_context draft namespace catalog mismatch")
	})
	runGroup := func(group, names string, run func(syncDBindingFixture, string) string) {
		t.Run(group, func(t *testing.T) {
			for _, name := range strings.Fields(names) {
				leaf(t, name, func(t *testing.T) {
					account := "fixture.Read." + group + "." + name
					conn, err := db.Conn(ctx)
					syncDAssert(t, err == nil, "sync_d_context leaf database connection unavailable")
					defer func() { _ = conn.Close() }()
					tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
					syncDAssert(t, err == nil, "sync_d_context leaf transaction did not begin")
					defer func() { _ = tx.Rollback() }()
					f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
					syncDSeed(t, tx, "leaf fixture", f.account, f.realm, f.agent, "")
					want := run(f, name)
					if want == "" {
						want = "0/0/0/0/0/0/0/0/0/0"
					}
					_ = tx.Rollback()
					var got string
					err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
						(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'),
						(SELECT count(*) FROM sync_operations WHERE account_id=$1),
						(SELECT count(*) FROM sync_tx_admissions WHERE account_id=$1),
						(SELECT count(*) FROM sync_bundles WHERE account_id=$1),
						(SELECT count(*) FROM sync_bundle_operations WHERE account_id=$1),
						(SELECT count(*) FROM sync_finalized_counter WHERE account_id=$1),
						(SELECT count(*) FROM sync_receipts WHERE account_id=$1),
						(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1),
						(SELECT count(*) FROM sync_reuse_refusals WHERE account_id=$1),
						(SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1))`, f.account).Scan(&got)
					syncDAssert(t, err == nil && got == want, "sync_d_context leaf committed fixture row counts mismatch")
				})
			}
		})
	}
	runGroup("Context", syncDReadContextNames, syncDReadContextLeaves)
	runGroup("Prefix", syncDReadPrefixNames, syncDReadPrefixLeaves)
	runGroup("Ordinary", syncDReadOrdinaryNames, syncDReadOrdinaryLeaves)
	runGroup("OrdinaryHistory", syncDReadOrdinaryHistoryNames, syncDReadOrdinaryHistoryLeaves)
	runGroup("OrdinaryPhase", syncDReadOrdinaryPhaseNames, syncDReadOrdinaryPhaseLeaves)
	runGroup("Reuse", syncDReadReuseNames, syncDReadReuseLeaves)
	runGroup("ReuseRecord", syncDReadReuseRecordNames, syncDReadReuseRecordLeaves)
	runGroup("ReuseOrder", syncDReadReuseOrderNames, syncDReadReuseOrderLeaves)
	runGroup("ReadGuards", syncDReadGuardNames, syncDReadGuardLeaves)
	runGroup("ReuseLocator", syncDReadReuseLocatorNames, syncDReadReuseLocatorLeaves)
	runGroup("ReadEpoch", syncDReadEpochNames, syncDReadEpochLeaves)
	syncDReadOrdinaryLockLeaves(t, db, leaf)
	syncDReadOrdinaryCommitLeaves(t, db, leaf)
	syncDReadOrdinaryBytesLeaves(t, db, leaf)
	runGroup("Verifier", syncDReadVerifierNames, syncDReadVerifierLeaves)
	runGroup("VerifierLocks", syncDReadVerifierLockNames, syncDReadVerifierLockLeaves)
	syncDReadReuseLockLeaves(t, db, leaf)
	syncDReadReuseCommitLeaves(t, db, leaf)
	syncDReadEpochLockLeaves(t, db, leaf)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := strings.Fields(syncDReadFoundationPaths + syncDReadPrefixPathsForReadParent +
		syncDReadOrdinaryPathsForReadParent + syncDReadOrdinaryLockPaths +
		syncDReadOrdinaryHistoryPaths + syncDReadOrdinaryPhasePaths +
		syncDReadOrdinaryCommitPaths + syncDReadOrdinaryBytesPaths +
		syncDReadVerifierPaths +
		syncDReadReusePaths + syncDReadReuseRecordPaths + syncDReadReuseLockPaths + syncDReadReuseCommitPaths +
		syncDReadReuseOrderPaths + syncDReadGuardPaths + syncDReadReuseLocatorPaths + syncDReadEpochPaths)
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "sync_d_context leaf census mismatch")
}

// syncDReadPrefixPathsForReadParent is the prefix-only subset of
// syncDReadPrefixPaths: it drops the single Bind/SecondAccountSameTx leaf that
// belongs under Bind, not Read. Keeping the two subsets side by side means
// the Read parent census and the Bind parent census each match their own
// visited sets.
const syncDReadPrefixPathsForReadParent = `
TestSyncDAdmissionSQL/Read/Prefix/Zero
TestSyncDAdmissionSQL/Read/Prefix/ZeroWithoutReadLast
TestSyncDAdmissionSQL/Read/Prefix/TailAtOrdinalTwo
TestSyncDAdmissionSQL/Read/Prefix/BrokenLink
TestSyncDAdmissionSQL/Read/Prefix/MissingRowInTail
TestSyncDAdmissionSQL/Read/Prefix/StoredDigestMismatch
TestSyncDAdmissionSQL/Read/Prefix/ShortPrefixMembers
TestSyncDAdmissionSQL/Read/Prefix/UsesStoredDigestNotMembers
TestSyncDAdmissionSQL/Read/Prefix/UnboundStream
TestSyncDAdmissionSQL/Read/Prefix/NullStream
TestSyncDAdmissionSQL/Read/Prefix/NullOrdinal
TestSyncDAdmissionSQL/Read/Prefix/NegativeOrdinal
TestSyncDAdmissionSQL/Read/Prefix/OutboxOtherAccount
TestSyncDAdmissionSQL/Read/Prefix/OutboxOtherStream
TestSyncDAdmissionSQL/Read/Prefix/OutboxOtherOrdinal
TestSyncDAdmissionSQL/Read/Prefix/BoundByReadLast
TestSyncDAdmissionSQL/Read/Prefix/BoundByIssuerWithoutReadLast
TestSyncDAdmissionSQL/Read/Prefix/ReadLastNonObject
TestSyncDAdmissionSQL/Read/Prefix/ReadLastExtraKey
TestSyncDAdmissionSQL/Read/Prefix/ReadLastMissingBranch
TestSyncDAdmissionSQL/Read/Prefix/ReadLastMissingAuthorityStream
TestSyncDAdmissionSQL/Read/Prefix/ReadLastBranchUnknown
TestSyncDAdmissionSQL/Read/Prefix/ReadLastBranchNonString
TestSyncDAdmissionSQL/Read/Prefix/ReadLastIssuerIdEmpty
TestSyncDAdmissionSQL/Read/Prefix/ReadLastAuthorityStreamEmpty
TestSyncDAdmissionSQL/Read/Prefix/ReadLastSigningKeyEmpty
TestSyncDAdmissionSQL/Read/Prefix/ReadLastSigningKeyTypeDigits
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleBadGrammar
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleTypeDigits
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleTrailingNewline
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleAtBound
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleAboveBound
TestSyncDAdmissionSQL/Read/Prefix/ReadLastOrdinalAtBound
TestSyncDAdmissionSQL/Read/Prefix/ReadLastOrdinalAboveBound
TestSyncDAdmissionSQL/Read/Prefix/ReadLastLifecycleBeyondBigint
TestSyncDAdmissionSQL/Read/Prefix/ReadLastRestoreMarkerBadHex
TestSyncDAdmissionSQL/Read/Prefix/ReadLastRestoreMarkerTypeDigits
TestSyncDAdmissionSQL/Read/Prefix/ReadLastRestoreMarkerUppercase
TestSyncDAdmissionSQL/Read/Prefix/ReadLastAuthorityEpochNonObject
TestSyncDAdmissionSQL/Read/Prefix/ReadLastComparisonKeyEmpty
TestSyncDAdmissionSQL/Read/Prefix/ReadLastComparisonKeyTypeDigits
TestSyncDAdmissionSQL/Read/Prefix/ReadLastOrdinalBadGrammar
TestSyncDAdmissionSQL/Read/Prefix/ReadLastOrdinalTypeDigits
TestSyncDAdmissionSQL/Read/Prefix/CastFailure
TestSyncDAdmissionSQL/Read/Prefix/NoRequire`

// syncDReadContextNames lists every Context leaf by its short name. Every
// listed name has exactly one case in syncDReadContextLeaves below; the
// expected-visited set above matches this list joined under Context/.
const syncDReadContextNames = `Absent AccountSpecificPeek AmbiguousOriginal AmbiguousIssuer BothPresent BranchAbsentNew BranchPhaseInitial BranchTerminalReuse CastFailure DispositionTerminalOnly DispositionUnknown EnabledFilter ForeignPrincipalPeek IncarnationAccountFilter IncarnationLifecycleFilter IncarnationRestoreMarker IncomingLifecycleNull IncomingMarkerNull IssuerIncarnationAccount IssuerIncarnationLifecycle IssuerIncarnationMarker IssuerLifecycleNull IssuerMarkerNull MalformedTarget ModePeekMissing ModePeekRevokedFilter OriginalAbsent ReadMissComparisonKeyNonString ReadMissConflictBadHex ReadMissConflictShortHex ReadMissConflictTypeDigits64 ReadMissCorrupt ReadMissExtraKey ReadMissMissingKey ReadMissNonObject ReadMissNonString ReadMissOriginalInputBadHex ReadMissOriginalInputShortHex ReadMissOriginalInputTypeDigits64 SourceIssuerTrue SourceOriginalPresent TerminalNoMissDenied TerminalWithPhaseObserved WrongAgent WrongRealm`

// matchingIncoming patches the capsule's incoming object to point at the
// fixture's seeded incarnation (lifecycle_epoch=0, restore_marker=syncDMarker),
// so sync_d_context's original-present compute returns true.
func (f syncDBindingFixture) matchingIncoming(failure string) {
	f.t.Helper()
	f.patch(failure, `{"incoming":{"original_lifecycle_epoch":"0","original_restore_marker":"`+syncDMarker+`"}}`)
}

// nonMatchingIncoming patches the capsule's incoming to a well-formed pointer
// that intentionally refers to no seeded incarnation; sync_d_context's new
// D0003 corrupt-capsule guard requires both keys to be present, and the test
// fixture's default `incoming:'{}'` would otherwise raise D0003 for every
// leaf that reaches the incarnation lookup.
func (f syncDBindingFixture) nonMatchingIncoming(failure string) {
	f.t.Helper()
	f.patch(failure, `{"incoming":{"original_lifecycle_epoch":"99","original_restore_marker":"`+
		strings.Repeat("ee", 16)+`"}}`)
}

// readMissGood seeds a well-formed read_miss payload matching the writer that
// piece 2 (sync_d_read reuse-miss arm) will produce.
func readMissGood() string {
	return `{"read_miss":{"conflict":"` + strings.Repeat("ab", 32) +
		`","original_input":"` + strings.Repeat("cd", 32) + `","comparison_key_id":"ck-v1"}}`
}

// syncDReadContextLeaves is the runner for every Read/Context leaf. Every call
// site owns its own fatal text (A34); return the empty string when the leaf
// leaves exactly the fixture seed committed.
func syncDReadContextLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "Absent":
		// disposition=absent, phase=initial. incoming is a well-formed
		// non-matching pointer so the new-D0003 incoming-corrupt guard does
		// not fire; the issuer default points at the seeded incarnation, so
		// issuer_present is true, and original_present is false.
		f.bind("inbound")
		f.nonMatchingIncoming("Absent: incoming patch failed")
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context Absent")
		return ""
	case "OriginalAbsent":
		// incoming points at a lifecycle/marker that no row matches: the
		// original-present compute returns false even though incoming is
		// shaped like a real one.
		f.bind("inbound")
		f.patch("OriginalAbsent: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"99","original_restore_marker":"`+
				strings.Repeat("ee", 16)+`"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context OriginalAbsent")
		return ""
	case "BothPresent":
		// incoming lifecycle/marker matches the seeded incarnation.
		f.bind("inbound")
		f.matchingIncoming("BothPresent: incoming patch failed")
		f.syncDContextExpect(f.realm, f.agent, true, true, "sync_d_context BothPresent")
		return ""
	case "IncarnationAccountFilter":
		// Seed an incarnation on a different account with the same lifecycle
		// and restore marker; sync_d_context must not count it, because the
		// incarnation lookup filters on account_id. Otherwise original_present
		// would be true without a matching incarnation on our account.
		f.bind("inbound")
		otherAccount := f.account + ".foreign"
		f.exec("IncarnationAccountFilter: foreign account seed failed",
			"INSERT INTO accounts (id) VALUES ($1)", otherAccount)
		f.exec("IncarnationAccountFilter: foreign incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,7,decode($2,'hex'),decode(repeat('55',16),'hex'),decode(repeat('66',16),'hex'),'fixture','installed')`,
			otherAccount, strings.Repeat("ee", 16))
		f.patch("IncarnationAccountFilter: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"7","original_restore_marker":"`+
				strings.Repeat("ee", 16)+`"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context IncarnationAccountFilter")
		return ""
	case "IncarnationRestoreMarker":
		// Seed an incarnation on the right account/lifecycle with a DIFFERENT
		// restore_marker. The marker filter in the incarnation lookup must
		// refuse the match, so original_present stays false.
		f.bind("inbound")
		f.exec("IncarnationRestoreMarker: distinct marker incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,5,decode($2,'hex'),decode(repeat('77',16),'hex'),decode(repeat('88',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("dd", 16))
		f.patch("IncarnationRestoreMarker: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"5","original_restore_marker":"`+
				strings.Repeat("ee", 16)+`"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context IncarnationRestoreMarker")
		return ""
	case "IncarnationLifecycleFilter":
		// Seed an incarnation on the right account at a DIFFERENT lifecycle
		// but the same restore_marker as the incoming pointer; the lifecycle
		// filter must refuse the match. Pins C21b separately from
		// IncarnationRestoreMarker (C22) and IncarnationAccountFilter (C21).
		f.bind("inbound")
		f.exec("IncarnationLifecycleFilter: distinct-lifecycle incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,4,decode($2,'hex'),decode(repeat('aa',16),'hex'),decode(repeat('bb',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("ee", 16))
		f.patch("IncarnationLifecycleFilter: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"5","original_restore_marker":"`+
				strings.Repeat("ee", 16)+`"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context IncarnationLifecycleFilter")
		return ""
	case "IssuerIncarnationMarker":
		// Seed an incarnation at the issuer's lifecycle with a DIFFERENT
		// restore_marker; patch the issuer to that lifecycle with the
		// intended marker. The marker filter must refuse the distinct marker
		// so issuer_present stays false. Without the filter, the lookup
		// would ignore the marker and match the seeded row, returning true.
		f.bind("inbound")
		f.nonMatchingIncoming("IssuerIncarnationMarker: incoming patch failed")
		f.exec("IssuerIncarnationMarker: distinct marker incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,3,decode($2,'hex'),decode(repeat('77',16),'hex'),decode(repeat('88',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("dd", 16))
		f.patch("IssuerIncarnationMarker: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_lifecycle_epoch":"3","issuer_restore_marker":"`+
				strings.Repeat("aa", 16)+`",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, false, "sync_d_context IssuerIncarnationMarker")
		return ""
	case "AmbiguousOriginal":
		// Seed a second incarnation at a distinct lifecycle for the original
		// after dropping the PK inside the leaf's own transaction; patch the
		// capsule's issuer to a non-matching lifecycle so the issuer-side
		// count_iss > 1 defense-in-depth does not also catch the ambiguity,
		// and the kill is pinned to the original-side guard.
		f.bind("inbound")
		f.patch("AmbiguousOriginal: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"5","original_restore_marker":"`+
				strings.Repeat("ee", 16)+`"}}`)
		f.patch("AmbiguousOriginal: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_lifecycle_epoch":"99","issuer_restore_marker":"`+
				strings.Repeat("bb", 16)+`",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.exec("AmbiguousOriginal: PK drop failed",
			"ALTER TABLE sync_incarnations DROP CONSTRAINT sync_incarnations_pkey CASCADE")
		f.exec("AmbiguousOriginal: first distinct incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,5,decode($2,'hex'),decode(repeat('99',16),'hex'),decode(repeat('aa',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("ee", 16))
		f.exec("AmbiguousOriginal: duplicate distinct incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,5,decode($2,'hex'),decode(repeat('11',16),'hex'),decode(repeat('22',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("ee", 16))
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0002",
			"AmbiguousOriginal: duplicate incarnation did not raise D0002")
		return ""
	case "AmbiguousIssuer":
		// Same as AmbiguousOriginal but for the issuer side: drop the PK with
		// its FK cascade, seed a second incarnation that matches the issuer's
		// lifecycle/marker, then call sync_d_context.
		f.bind("inbound")
		f.nonMatchingIncoming("AmbiguousIssuer: incoming patch failed")
		f.exec("AmbiguousIssuer: PK drop failed",
			"ALTER TABLE sync_incarnations DROP CONSTRAINT sync_incarnations_pkey CASCADE")
		f.exec("AmbiguousIssuer: duplicate incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,0,decode($2,'hex'),decode(repeat('bb',16),'hex'),decode(repeat('cc',16),'hex'),'fixture','installed')`,
			f.account, syncDMarker)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0002",
			"AmbiguousIssuer: duplicate incarnation did not raise D0002")
		return ""
	case "BranchAbsentNew":
		// disposition=absent + phase=initial must call sync_d_require('new');
		// disable that right and sync_d_require refuses D0001.
		f.bind("inbound")
		f.capability("preferences.d.new")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"BranchAbsentNew: missing preferences.d.new right did not refuse")
		return ""
	case "BranchPhaseInitial":
		// disposition=absent but phase=observed: neither the new arm (needs
		// phase=initial) nor the reuse arm (needs disposition=terminal) is
		// reachable, so the ELSE path raises D0001.
		f.bind("inbound")
		f.patch("BranchPhaseInitial: phase patch failed", `{"phase":"observed"}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"BranchPhaseInitial: non-initial phase did not refuse")
		return ""
	case "BranchTerminalReuse":
		// disposition=terminal + phase=initial + read_miss present must call
		// sync_d_require('reuse'); disable that right and the call refuses
		// D0001 after the inspect call.
		f.bind("inbound")
		f.patch("BranchTerminalReuse: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("BranchTerminalReuse: read_miss patch failed", readMissGood())
		f.capability("preferences.d.reuse")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"BranchTerminalReuse: missing preferences.d.reuse right did not refuse")
		return ""
	case "TerminalNoMissDenied":
		// disposition=terminal + phase=initial but no read_miss: the dispatch
		// falls through to the ELSE, raising D0001.
		f.bind("inbound")
		f.patch("TerminalNoMissDenied: disposition patch failed", `{"disposition":"terminal"}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"TerminalNoMissDenied: terminal without read_miss did not refuse")
		return ""
	case "MalformedTarget":
		// NULL realm raises D0001 before any require call.
		f.bind("inbound")
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT original_present, issuer_present FROM sync_d_context($1,decode($2,'hex'),$3,$4,NULL::text,$5)",
				f.account, syncDOp, f.xid, f.pid, f.agent)
		}, "D0001", "MalformedTarget: NULL realm did not refuse")
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT original_present, issuer_present FROM sync_d_context($1,decode($2,'hex'),$3,$4,$5,NULL::text)",
				f.account, syncDOp, f.xid, f.pid, f.realm)
		}, "D0001", "MalformedTarget: NULL agent did not refuse")
		return ""
	case "WrongRealm":
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDContextCall("wrong-realm", f.agent) }, "D0001",
			"WrongRealm: wrong realm did not refuse")
		return ""
	case "WrongAgent":
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, "wrong-agent") }, "D0001",
			"WrongAgent: wrong agent did not refuse")
		return ""
	case "SourceIssuerTrue":
		// source mode: the issuer-present compute short-circuits to true.
		// incoming is a well-formed non-matching pointer so the D0003
		// incoming-corrupt guard is quiet and original_present_v is false.
		f.bind("source")
		f.nonMatchingIncoming("SourceIssuerTrue: incoming patch failed")
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context SourceIssuerTrue")
		return ""
	case "SourceOriginalPresent":
		// Point 5a: the source mode's second output is `true` (issuer short-
		// circuit); the FIRST output follows the incoming pointer, so a
		// matching incoming returns `(true, true)`. This leaf is the
		// source-side companion of BothPresent and shows that a source caller
		// with a seeded incarnation sees `original_present=true`.
		f.bind("source")
		f.matchingIncoming("SourceOriginalPresent: incoming patch failed")
		f.syncDContextExpect(f.realm, f.agent, true, true, "sync_d_context SourceOriginalPresent")
		return ""
	case "IncomingLifecycleNull":
		// Point 5a: `incoming.original_lifecycle_epoch` absent (null) is the
		// corrupted-capsule shape; the routine refuses it with D0003 rather
		// than counting zero and answering silently.
		f.bind("inbound")
		f.patch("IncomingLifecycleNull: incoming patch failed",
			`{"incoming":{"original_restore_marker":"`+strings.Repeat("ee", 16)+`"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"IncomingLifecycleNull: missing incoming lifecycle did not raise D0003")
		return ""
	case "IncomingMarkerNull":
		// Point 5a: `incoming.original_restore_marker` absent → D0003.
		f.bind("inbound")
		f.patch("IncomingMarkerNull: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"0"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"IncomingMarkerNull: missing incoming marker did not raise D0003")
		return ""
	case "IssuerLifecycleNull":
		// Point 5a (inbound only): `issuer.issuer_lifecycle_epoch` absent →
		// D0003. source mode never reaches the issuer compute (it short-
		// circuits to `true`), so the leaf stays on inbound.
		f.bind("inbound")
		f.nonMatchingIncoming("IssuerLifecycleNull: incoming patch failed")
		f.patch("IssuerLifecycleNull: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_restore_marker":"`+strings.Repeat("ee", 16)+`",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"IssuerLifecycleNull: missing issuer lifecycle did not raise D0003")
		return ""
	case "IssuerMarkerNull":
		// Point 5a (inbound only): `issuer.issuer_restore_marker` absent →
		// D0003.
		f.bind("inbound")
		f.nonMatchingIncoming("IssuerMarkerNull: incoming patch failed")
		f.patch("IssuerMarkerNull: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_lifecycle_epoch":"0",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0003",
			"IssuerMarkerNull: missing issuer marker did not raise D0003")
		return ""
	case "IssuerIncarnationAccount":
		// Point 3 / C30: the issuer-side incarnation lookup filters account_id.
		// Seed a foreign account with the same lifecycle/marker as the issuer
		// points at; the account filter must refuse the foreign match so
		// issuer_present stays false. Without the filter, count_iss would
		// become 1 and the leaf expectation flip to true.
		f.bind("inbound")
		f.nonMatchingIncoming("IssuerIncarnationAccount: incoming patch failed")
		otherAccount := f.account + ".other"
		f.exec("IssuerIncarnationAccount: foreign account seed failed",
			"INSERT INTO accounts (id) VALUES ($1)", otherAccount)
		f.exec("IssuerIncarnationAccount: foreign issuer-matching incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,4,decode($2,'hex'),decode(repeat('aa',16),'hex'),decode(repeat('bb',16),'hex'),'fixture','installed')`,
			otherAccount, strings.Repeat("cc", 16))
		f.patch("IssuerIncarnationAccount: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_lifecycle_epoch":"4","issuer_restore_marker":"`+
				strings.Repeat("cc", 16)+`",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, false, "sync_d_context IssuerIncarnationAccount")
		return ""
	case "IssuerIncarnationLifecycle":
		// Point 3 / C31: the issuer-side incarnation lookup filters lifecycle_epoch.
		// Seed one incarnation on our account with a DIFFERENT lifecycle but
		// the same marker as the issuer points at; the lifecycle filter must
		// refuse the mismatch so issuer_present stays false.
		f.bind("inbound")
		f.nonMatchingIncoming("IssuerIncarnationLifecycle: incoming patch failed")
		f.exec("IssuerIncarnationLifecycle: distinct-lifecycle incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,7,decode($2,'hex'),decode(repeat('aa',16),'hex'),decode(repeat('bb',16),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("cc", 16))
		f.patch("IssuerIncarnationLifecycle: issuer patch failed",
			`{"issuer":{"issuer_id":"fixture-issuer",
				"issuer_lifecycle_epoch":"6","issuer_restore_marker":"`+
				strings.Repeat("cc", 16)+`",
				"authority_stream":"fixture-stream","issuer_authority_epoch":{"epoch":"0","scope":"account"},
				"signing_key_id":"fixture-key"}}`)
		f.syncDContextExpect(f.realm, f.agent, false, false, "sync_d_context IssuerIncarnationLifecycle")
		return ""
	case "AccountSpecificPeek":
		// Point 2 / C02: the mode peek filters account_id because two accounts
		// can share the same `$d/open/<xid>/<pid>` capability within a single
		// backend/tx when control rows are inserted directly (bypassing
		// sync_d_open). Insert a foreign account's source-mode control row
		// BEFORE our own inbound row so the peek without an account filter
		// returns the foreign row first; its mode drives the dispatch into
		// the source branch and sync_d_require(source, ourAccount) refuses
		// our capsule's inbound mode with D0001. The original SQL takes the
		// inbound branch deterministically and the function returns rows.
		f.physical()
		f.exec("AccountSpecificPeek: sentinel lock failed",
			"SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		otherAccount := f.account + ".other"
		commitment := SyncWriterCoverageCommitment()
		f.exec("AccountSpecificPeek: foreign account seed failed",
			"INSERT INTO accounts (id) VALUES ($1)", otherAccount)
		f.exec("AccountSpecificPeek: foreign capture seed failed",
			`INSERT INTO sync_capture
			 (account_id,capture_epoch,lifecycle_epoch,restore_marker,capability,coverage_state,
			  protocol_version,min_writer_schema,min_writer_capability,coverage_manifest_version,coverage_manifest_commitment)
			 VALUES ($1,1,0,decode($2,'hex'),'preferences.put','bootstrapping',1,3,'preferences.put',$3,$4)`,
			otherAccount, syncDMarker, syncDManifest, commitment[:])
		f.exec("AccountSpecificPeek: foreign control row insert failed",
			`INSERT INTO sync_writer_capabilities
			 (account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			 VALUES ($1, session_user,
				 '$d/open/' || $2::bigint::text || '/' || $3::integer::text,
				 jsonb_build_object('mode','source')::text,
				 0, false, 1)`, otherAccount, f.xid, f.pid)
		f.insertControl("inbound", syncDOp, nil, "", "{}")
		f.nonMatchingIncoming("AccountSpecificPeek: incoming patch failed")
		f.syncDContextExpect(f.realm, f.agent, false, true, "sync_d_context AccountSpecificPeek")
		return ""
	case "ModePeekRevokedFilter":
		// A58/A59 (B4): the mode peek's `b.revoked_generation = 0` filter.
		// Role-free run with revoked_generation = 1 on our own control row:
		// the peek refuses mode=NULL → D0001. Removing the peek filter
		// alone leaves sync_d_require's own `AND b.revoked_generation = 0`
		// at :181 and sync_d_preflight's at :133 to refuse, so the Fix
		// pass 2 chain probe (run separately in the manifest) confirms
		// the full chain. See the chain-probe script in point 2.
		f.bind("inbound")
		f.nonMatchingIncoming("ModePeekRevokedFilter: incoming patch failed")
		f.exec("ModePeekRevokedFilter: revoked_generation bump failed",
			`UPDATE sync_writer_capabilities SET revoked_generation = 1
			 WHERE account_id = $1 AND principal = session_user AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"ModePeekRevokedFilter: revoked control row did not refuse")
		return ""
	case "EnabledFilter":
		// The mode peek filters NOT b.enabled; if the control row is enabled
		// the peek returns no row and sync_d_context raises D0001 before any
		// sync_d_require call. Enable the open row and assert D0001.
		f.bind("inbound")
		f.exec("EnabledFilter: control row enable failed",
			`UPDATE sync_writer_capabilities SET enabled=true
			 WHERE account_id=$1 AND principal=session_user AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"EnabledFilter: enabled control row did not refuse")
		return ""
	case "ForeignPrincipalPeek":
		// The mode peek filters session_user; a different principal's control
		// row is invisible to the peek (same backend/xid, different session
		// user). Here we delete our own control row; the peek finds nothing
		// and sync_d_context raises D0001 at the mode-null check.
		f.bind("inbound")
		f.exec("ForeignPrincipalPeek: control row rename failed",
			`UPDATE sync_writer_capabilities SET principal='unrelated-login'
			 WHERE account_id=$1 AND principal=session_user AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"ForeignPrincipalPeek: foreign-principal control row leaked")
		return ""
	case "DispositionUnknown":
		// disposition is neither 'absent' nor 'terminal'; the branch dispatch
		// falls through to the ELSE arm's D0001. With the ELSIF's
		// disposition='terminal' guard removed (C15), a valid read_miss plus
		// phase='initial' would send this capsule into the reuse arm.
		f.bind("inbound")
		f.patch("DispositionUnknown: disposition patch failed", `{"disposition":"unknown"}`)
		f.patch("DispositionUnknown: read_miss patch failed", readMissGood())
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"DispositionUnknown: unknown disposition with good read_miss did not refuse")
		return ""
	case "TerminalWithPhaseObserved":
		// disposition='terminal' + phase='observed' + read_miss (good): the
		// ELSE arm raises D0001. With the ELSIF's phase='initial' guard
		// removed (C16), the reuse arm would match this capsule.
		f.bind("inbound")
		f.patch("TerminalWithPhaseObserved: disposition patch failed", `{"disposition":"terminal"}`)
		f.patch("TerminalWithPhaseObserved: phase patch failed", `{"phase":"observed"}`)
		f.patch("TerminalWithPhaseObserved: read_miss patch failed", readMissGood())
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"TerminalWithPhaseObserved: terminal with observed phase did not refuse")
		return ""
	case "DispositionTerminalOnly":
		// disposition='absent' + phase='initial' + good read_miss: the IF arm
		// matches first and selects 'preferences.d.new'. Disabling the new
		// right and leaving the reuse right enabled proves the dispatcher
		// selected 'new' rather than 'reuse' (which would still succeed).
		// With the ELSIF's disposition='terminal' check removed (C15), the
		// IF arm still wins for absent+initial, so this leaf specifically
		// documents the IF-priority over the ELSIF rather than driving a
		// mutant kill — it keeps the dispatcher's order observable.
		f.bind("inbound")
		f.patch("DispositionTerminalOnly: read_miss patch failed", readMissGood())
		f.capability("preferences.d.new")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"DispositionTerminalOnly: absent+initial with read_miss did not require preferences.d.new")
		return ""
	case "CastFailure":
		// Patch incoming.original_restore_marker to a non-hex string. The
		// decode('..', 'hex') inside sync_d_context raises a data_exception,
		// which the EXCEPTION clause rewrites to D0002. Without that clause
		// (C29), the raw 22P02 would propagate; the leaf's D0002 expectation
		// catches the regression.
		f.bind("inbound")
		f.patch("CastFailure: incoming patch failed",
			`{"incoming":{"original_lifecycle_epoch":"0","original_restore_marker":"zz"}}`)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0002",
			"CastFailure: invalid-hex marker did not raise D0002")
		return ""
	case "ModePeekMissing":
		// The mode peek finds no row because no sync_d_open has run. We seed
		// a transaction header but skip bind() entirely; sync_d_context's
		// mode-null branch raises D0001.
		f.physical()
		f.exec("ModePeekMissing: sentinel lock failed",
			"SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"ModePeekMissing: absent control row did not refuse")
		return ""
	}
	if handled, want := syncDReadContextReadMissLeaves(f, name); handled {
		return want
	}
	f.t.Fatal("unknown sync_d_context leaf: " + name)
	return ""
}
