package store

import (
	"fmt"
	"strings"
)

// The binding's own records, read by sync_d_observe (A82, A83, A85 (3), A87):
// the disposition sync_d_open recorded, the observed record this routine
// writes, and every capsule member it reads, each refused D0003 in any shape
// its writer does not write. A test reaches a corrupt capsule by the owner's
// change of it, and says so.

const syncDObserveDispositionNames = `InboundTerminal InboundTerminalWithoutNew InboundLegacy InboundSourceOnly InboundUnknown InboundNull InboundMissing InboundNumber InboundSourceValue SourceAbsentValue SourceMissing SourceNull`

const syncDObserveDispositionPaths = `
TestSyncDAdmissionSQL/Observe/Disposition/InboundTerminal
TestSyncDAdmissionSQL/Observe/Disposition/InboundTerminalWithoutNew
TestSyncDAdmissionSQL/Observe/Disposition/InboundLegacy
TestSyncDAdmissionSQL/Observe/Disposition/InboundSourceOnly
TestSyncDAdmissionSQL/Observe/Disposition/InboundUnknown
TestSyncDAdmissionSQL/Observe/Disposition/InboundNull
TestSyncDAdmissionSQL/Observe/Disposition/InboundMissing
TestSyncDAdmissionSQL/Observe/Disposition/InboundNumber
TestSyncDAdmissionSQL/Observe/Disposition/InboundSourceValue
TestSyncDAdmissionSQL/Observe/Disposition/SourceAbsentValue
TestSyncDAdmissionSQL/Observe/Disposition/SourceMissing
TestSyncDAdmissionSQL/Observe/Disposition/SourceNull`

// syncDObserveDispositionLeaves: A87. The three refused dispositions are the
// ones sync_d_open records for an existing operation, reached by a real
// opening; the malformed ones are the owner's change of an absent binding.
func syncDObserveDispositionLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "InboundTerminal", "InboundTerminalWithoutNew", "InboundLegacy", "InboundSourceOnly":
		in := f.openInput("inbound")
		row := newSyncDOpenRetained(in, syncDOp)
		switch name {
		case "InboundTerminal", "InboundTerminalWithoutNew":
			row.state, row.selfRef = "terminal", true
		case "InboundLegacy":
			row.label = "local-capture-v1"
		}
		f.seedOpenRetained(row, name+": existing operation")
		if row.state == "terminal" {
			f.seedOpenReceipt(row, "accepted", "applied", name+": terminal receipt")
		}
		got := f.openAccepted(in, name+": opening")
		f.xid, f.pid = got.xid, got.pid
		if name == "InboundTerminalWithoutNew" {
			// The disposition is decided after the inspect right and before
			// the new right: a terminal binding is refused as not new even
			// when the new right is missing.
			f.capability("preferences.d.new")
		}
		want := map[string]string{"InboundTerminal": "terminal", "InboundTerminalWithoutNew": "terminal", "InboundLegacy": "legacy",
			"InboundSourceOnly": "source_only"}[name]
		syncDAssert(f.t, got.disposition == want, name+": the opening did not record the expected disposition")
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsNotNew, name+": an ordinary observe of an existing operation was not refused")
	case "InboundUnknown", "InboundNull", "InboundMissing", "InboundNumber", "InboundSourceValue":
		f.observeOpen("inbound", true, name)
		if name == "InboundMissing" {
			f.patchRemove(name+": disposition removal failed", "{disposition}")
		} else {
			value := map[string]string{"InboundUnknown": `"foreign"`, "InboundNull": "null", "InboundNumber": "5",
				"InboundSourceValue": `"source"`}[name]
			f.patchPath(name+": disposition patch failed", "{disposition}", value)
		}
		f.observeRefused(f.observeArgs("ordinary"), "D0003", syncDObsDisposition, name+": a disposition sync_d_open does not write for an inbound binding was not refused D0003")
	case "SourceAbsentValue", "SourceMissing", "SourceNull":
		f.observeOpen("source", true, name)
		switch name {
		case "SourceAbsentValue":
			f.patchPath(name+": disposition patch failed", "{disposition}", `"absent"`)
		case "SourceMissing":
			f.patchRemove(name+": disposition removal failed", "{disposition}")
		case "SourceNull":
			f.patchPath(name+": disposition patch failed", "{disposition}", "null")
		}
		f.observeRefused(f.observeArgs("source"), "D0003", syncDObsDisposition, name+": a source binding's disposition other than source was not refused D0003")
	default:
		f.t.Fatal("unknown observe disposition leaf: " + name)
	}
}

const syncDObserveRecordNames = `ReentrySource ReentryInbound RecordOtherRealm RecordOtherAgent RecordPurposeOfSource SourceRecordPurposeOfInbound RecordOtherRealmCalled CollisionFalse CollisionString CollisionMissing AfterObserveOtherAgent AfterObserveSourcePurpose AfterObserveTargetOnly SourceAfterObserveOrdinary RecordInInitialPhase PhaseObservedWithoutRecord RecordNotObject RecordNull RecordExtraKey RecordMissingRealm RecordMissingAgent RecordMissingPurpose RecordRealmNumber RecordRealmNull RecordAgentNumber RecordPurposeNull RecordPurposeTargetOnly RecordPurposeUnknown RecordStatusAbsent RecordStatusOperation RecordStatusMissing RecordStatusNumber RecordStatusNull`

const syncDObserveRecordPaths = `
TestSyncDAdmissionSQL/Observe/Record/ReentrySource
TestSyncDAdmissionSQL/Observe/Record/ReentryInbound
TestSyncDAdmissionSQL/Observe/Record/RecordOtherRealm
TestSyncDAdmissionSQL/Observe/Record/RecordOtherAgent
TestSyncDAdmissionSQL/Observe/Record/RecordPurposeOfSource
TestSyncDAdmissionSQL/Observe/Record/SourceRecordPurposeOfInbound
TestSyncDAdmissionSQL/Observe/Record/RecordOtherRealmCalled
TestSyncDAdmissionSQL/Observe/Record/CollisionFalse
TestSyncDAdmissionSQL/Observe/Record/CollisionString
TestSyncDAdmissionSQL/Observe/Record/CollisionMissing
TestSyncDAdmissionSQL/Observe/Record/AfterObserveOtherAgent
TestSyncDAdmissionSQL/Observe/Record/AfterObserveSourcePurpose
TestSyncDAdmissionSQL/Observe/Record/AfterObserveTargetOnly
TestSyncDAdmissionSQL/Observe/Record/SourceAfterObserveOrdinary
TestSyncDAdmissionSQL/Observe/Record/RecordInInitialPhase
TestSyncDAdmissionSQL/Observe/Record/PhaseObservedWithoutRecord
TestSyncDAdmissionSQL/Observe/Record/RecordNotObject
TestSyncDAdmissionSQL/Observe/Record/RecordNull
TestSyncDAdmissionSQL/Observe/Record/RecordExtraKey
TestSyncDAdmissionSQL/Observe/Record/RecordMissingRealm
TestSyncDAdmissionSQL/Observe/Record/RecordMissingAgent
TestSyncDAdmissionSQL/Observe/Record/RecordMissingPurpose
TestSyncDAdmissionSQL/Observe/Record/RecordRealmNumber
TestSyncDAdmissionSQL/Observe/Record/RecordRealmNull
TestSyncDAdmissionSQL/Observe/Record/RecordAgentNumber
TestSyncDAdmissionSQL/Observe/Record/RecordPurposeNull
TestSyncDAdmissionSQL/Observe/Record/RecordPurposeTargetOnly
TestSyncDAdmissionSQL/Observe/Record/RecordPurposeUnknown
TestSyncDAdmissionSQL/Observe/Record/RecordStatusAbsent
TestSyncDAdmissionSQL/Observe/Record/RecordStatusOperation
TestSyncDAdmissionSQL/Observe/Record/RecordStatusMissing
TestSyncDAdmissionSQL/Observe/Record/RecordStatusNumber
TestSyncDAdmissionSQL/Observe/Record/RecordStatusNull`

// syncDObserveRecordLeaves: A82, A85 (3), A90. The first observe writes the
// record; the same call again is answered from it and changes nothing. A record
// its writer cannot have written (another shape, another target than the
// opened one, a purpose the binding's mode does not admit, a capsule that did
// not freeze a collision) is D0003 whatever the call asks; a call with another
// target or purpose than the opening's is D0001, decided before the record.
func syncDObserveRecordLeaves(f syncDBindingFixture, name string) {
	mode, purpose := "inbound", "ordinary"
	if name == "ReentrySource" || strings.HasPrefix(name, "Source") {
		mode, purpose = "source", "source"
	}
	f.observeOpen(mode, true, name)
	f.observeCollision(f.observeArgs(purpose), name+": the first observe did not answer collision")
	f.expectObserved(purpose, name+" first")
	switch name {
	case "ReentrySource", "ReentryInbound":
		before := f.capsuleRest(name + " before")
		f.observeCollision(f.observeArgs(purpose), name+": the same observe again was not answered from the record")
		f.expectObserved(purpose, name+" again")
		syncDAssert(f.t, f.capsuleRest(name+" after") == before, name+": the repeated observe changed the capsule")
		return
	case "RecordOtherRealm", "RecordOtherAgent", "RecordPurposeOfSource", "SourceRecordPurposeOfInbound":
		// The owner rewrites one value of the record; the call is the
		// opening's own target and purpose.
		patch := map[string][2]string{"RecordOtherRealm": {"realm", `"other-target"`}, "RecordOtherAgent": {"agent", `"other-target"`},
			"RecordPurposeOfSource": {"purpose", `"source"`}, "SourceRecordPurposeOfInbound": {"purpose", `"ordinary"`}}[name]
		f.patchPath(name+": record patch failed", "{observed,"+patch[0]+"}", patch[1])
		fatal := map[string]string{
			"RecordOtherRealm":             "a record of a realm other than the opened one",
			"RecordOtherAgent":             "a record of an agent other than the opened one",
			"RecordPurposeOfSource":        "an inbound binding's record of the purpose source",
			"SourceRecordPurposeOfInbound": "a source binding's record of the purpose ordinary",
		}[name]
		f.observeRefused(f.observeArgs(purpose), "D0003", syncDObsOutside, name+": "+fatal+" was not refused D0003")
		return
	case "RecordOtherRealmCalled":
		// The call names the rewritten record's realm: it is not the opened
		// target, which is decided before the record is read.
		f.patchPath(name+": record patch failed", "{observed,realm}", `"other-target"`)
		a := f.observeArgs(purpose)
		a.realm = "other-target"
		f.observeRefused(a, "D0001", syncDObsNotOpened, name+": a call naming a rewritten record's realm was not refused D0001 as not opened")
		return
	case "CollisionFalse", "CollisionString", "CollisionMissing":
		// A90 on the look's N4: the repeat reads the capsule's frozen bit.
		if name == "CollisionMissing" {
			f.patchRemove(name+": collision removal failed", "{collision}")
		} else {
			f.patchPath(name+": collision patch failed", "{collision}", map[string]string{"CollisionFalse": "false", "CollisionString": `"true"`}[name])
		}
		f.observeRefused(f.observeArgs(purpose), "D0003", syncDObsNoCollision, name+": a collision record over a capsule that did not freeze a collision was not refused D0003")
		return
	case "AfterObserveOtherAgent":
		a := f.observeArgs(purpose)
		a.agent = f.agent + ".other"
		f.observeRefused(a, "D0001", syncDObsNotOpened, name+": another target after an observe was not refused D0001")
		return
	case "AfterObserveSourcePurpose", "AfterObserveTargetOnly", "SourceAfterObserveOrdinary":
		// The call's purpose is checked against the bound mode before the
		// record is read (A82, A90).
		// Piece OBS3 (A96): target_only after an ordinary observation is the
		// other purpose of the binding, refused against the record.
		call := map[string][2]string{"AfterObserveSourcePurpose": {"source", syncDObsMismatchIn},
			"AfterObserveTargetOnly": {"target_only", syncDObsPurposeTaken}, "SourceAfterObserveOrdinary": {"ordinary", syncDObsMismatchSrc}}[name]
		f.observeRefused(f.observeArgs(call[0]), "D0001", call[1], name+": another purpose after an observe was not refused D0001")
		return
	case "RecordInInitialPhase":
		f.patch(name+": phase patch failed", `{"phase":"initial"}`)
	case "PhaseObservedWithoutRecord":
		f.patchRemove(name+": record removal failed", "{observed}")
		f.observeRefused(f.observeArgs(purpose), "D0003", syncDObsPhaseCorrupt, name+": the phase observed without its record was not refused D0003")
		return
	case "RecordNotObject", "RecordNull":
		f.patchPath(name+": record patch failed", "{observed}", map[string]string{"RecordNotObject": `"collision"`, "RecordNull": "null"}[name])
	case "RecordExtraKey":
		f.patchPath(name+": record patch failed", "{observed,extra}", `"x"`)
	case "RecordPurposeTargetOnly":
		// Piece OBS3 (A96): a target_only record of status collision over a
		// binding that froze a collision is one this routine writes; the
		// ordinary call is the binding's other purpose.
		f.patchPath(name+": record patch failed", "{observed,purpose}", `"target_only"`)
		f.observeRefused(f.observeArgs(purpose), "D0001", syncDObsPurposeTaken, name+": an ordinary call over a target_only record was not refused D0001 as the other purpose")
		return
	case "RecordStatusAbsent":
		// Piece OBS2 (A93): `absent` is a status this routine writes, but not
		// over a capsule that froze a collision.
		f.patchPath(name+": record patch failed", "{observed,status}", `"absent"`)
		f.observeRefused(f.observeArgs(purpose), "D0003", syncDObsNoCollision, name+": a record this routine does not write was not refused D0003")
		return
	case "RecordMissingRealm", "RecordMissingAgent", "RecordMissingPurpose", "RecordStatusMissing":
		key := map[string]string{"RecordMissingRealm": "realm", "RecordMissingAgent": "agent", "RecordMissingPurpose": "purpose",
			"RecordStatusMissing": "status"}[name]
		f.patchRemove(name+": record key removal failed", "{observed,"+key+"}")
	default:
		patch := map[string][2]string{
			"RecordRealmNumber": {"realm", "5"}, "RecordRealmNull": {"realm", "null"}, "RecordAgentNumber": {"agent", "5"},
			"RecordPurposeNull": {"purpose", "null"}, "RecordPurposeUnknown": {"purpose", `"weird"`},
			"RecordStatusOperation": {"status", `"operation"`}, "RecordStatusNumber": {"status", "5"},
			"RecordStatusNull": {"status", "null"},
		}[name]
		syncDAssert(f.t, patch[0] != "", "unknown observe record leaf: "+name)
		f.patchPath(name+": record patch failed", "{observed,"+patch[0]+"}", patch[1])
	}
	f.observeRefused(f.observeArgs(purpose), "D0003", syncDObsRecord, name+": a record this routine does not write was not refused D0003")
}

// syncDObserveCapsuleCase is one change of one capsule member. An empty value
// removes the member; an empty message means the call must answer collision.
type syncDObserveCapsuleCase struct {
	name, mode, path, value, message string
}

var syncDObserveCapsuleCases = []syncDObserveCapsuleCase{
	{"IncomingNotObject", "inbound", "{incoming}", "7", syncDObsIncoming},
	{"IncomingMissing", "inbound", "{incoming}", "", syncDObsIncoming},
	{"CollisionString", "inbound", "{collision}", `"true"`, syncDObsCollision},
	{"CollisionNumber", "inbound", "{collision}", "1", syncDObsCollision},
	{"CollisionNull", "inbound", "{collision}", "null", syncDObsCollision},
	{"CollisionMissing", "source", "{collision}", "", syncDObsCollision},
	{"IncomingEpochMissing", "inbound", "{incoming,original_lifecycle_epoch}", "", syncDObsIncoming},
	{"IncomingEpochNumber", "inbound", "{incoming,original_lifecycle_epoch}", "0", syncDObsIncoming},
	{"IncomingEpochLeadingZero", "inbound", "{incoming,original_lifecycle_epoch}", `"01"`, syncDObsIncoming},
	{"IncomingEpochLeadingJunk", "inbound", "{incoming,original_lifecycle_epoch}", `"x1"`, syncDObsIncoming},
	{"IncomingEpochTrailingJunk", "inbound", "{incoming,original_lifecycle_epoch}", `"1x"`, syncDObsIncoming},
	{"IncomingEpochTooLong", "inbound", "{incoming,original_lifecycle_epoch}", `"10000000000000000000"`, syncDObsIncoming},
	{"IncomingEpochOverBound", "source", "{incoming,original_lifecycle_epoch}", `"9007199254740992"`, syncDObsIncoming},
	{"IncomingEpochAtBound", "inbound", "{incoming,original_lifecycle_epoch}", `"9007199254740991"`, ""},
	{"IncomingMarkerMissing", "inbound", "{incoming,original_restore_marker}", "", syncDObsIncoming},
	{"IncomingMarkerNumber", "inbound", "{incoming,original_restore_marker}", "1", syncDObsIncoming},
	{"IncomingMarkerDigits32", "inbound", "{incoming,original_restore_marker}", strings.Repeat("2", 32), syncDObsIncoming},
	{"IncomingMarkerShort", "inbound", "{incoming,original_restore_marker}", `"` + strings.Repeat("2", 31) + `"`, syncDObsIncoming},
	{"IncomingMarkerLong", "inbound", "{incoming,original_restore_marker}", `"` + strings.Repeat("2", 33) + `"`, syncDObsIncoming},
	{"IncomingMarkerUpper", "inbound", "{incoming,original_restore_marker}", `"` + strings.Repeat("AB", 16) + `"`, syncDObsIncoming},
	{"IncomingMarkerNotHex", "source", "{incoming,original_restore_marker}", `"` + strings.Repeat("2", 31) + `g"`, syncDObsIncoming},
	{"IncomingMarkerLeadingJunk", "inbound", "{incoming,original_restore_marker}", `"x` + strings.Repeat("2", 32) + `"`, syncDObsIncoming},
	{"IncomingMarkerTrailingJunk", "inbound", "{incoming,original_restore_marker}", `"` + strings.Repeat("2", 32) + `x"`, syncDObsIncoming},
	{"IssuerNotObject", "inbound", "{issuer}", `"x"`, syncDObsIssuer},
	{"IssuerNull", "inbound", "{issuer}", "null", syncDObsIssuer},
	{"IssuerEpochMissing", "inbound", "{issuer,issuer_lifecycle_epoch}", "", syncDObsIssuer},
	{"IssuerEpochNumber", "inbound", "{issuer,issuer_lifecycle_epoch}", "0", syncDObsIssuer},
	{"IssuerEpochLeadingZero", "inbound", "{issuer,issuer_lifecycle_epoch}", `"01"`, syncDObsIssuer},
	{"IssuerEpochTooLong", "inbound", "{issuer,issuer_lifecycle_epoch}", `"10000000000000000000"`, syncDObsIssuer},
	{"IssuerEpochOverBound", "inbound", "{issuer,issuer_lifecycle_epoch}", `"9007199254740992"`, syncDObsIssuer},
	{"IssuerEpochAtBound", "inbound", "{issuer,issuer_lifecycle_epoch}", `"9007199254740991"`, ""},
	{"IssuerMarkerMissing", "inbound", "{issuer,issuer_restore_marker}", "", syncDObsIssuer},
	{"IssuerMarkerNumber", "inbound", "{issuer,issuer_restore_marker}", "1", syncDObsIssuer},
	{"IssuerMarkerDigits32", "inbound", "{issuer,issuer_restore_marker}", strings.Repeat("2", 32), syncDObsIssuer},
	{"IssuerMarkerShort", "inbound", "{issuer,issuer_restore_marker}", `"` + strings.Repeat("2", 31) + `"`, syncDObsIssuer},
	{"IssuerMarkerLong", "inbound", "{issuer,issuer_restore_marker}", `"` + strings.Repeat("2", 33) + `"`, syncDObsIssuer},
	{"IssuerMarkerNotHex", "inbound", "{issuer,issuer_restore_marker}", `"` + strings.Repeat("2", 31) + `g"`, syncDObsIssuer},
	{"IssuerIdNumber", "inbound", "{issuer,issuer_id}", "5", syncDObsIssuer},
	{"IssuerIdEmpty", "inbound", "{issuer,issuer_id}", `""`, syncDObsIssuer},
	{"IssuerIdBadChar", "inbound", "{issuer,issuer_id}", `"a b"`, syncDObsIssuer},
	{"IssuerIdLeadingSymbol", "inbound", "{issuer,issuer_id}", `".x"`, syncDObsIssuer},
	{"IssuerIdTooLong", "inbound", "{issuer,issuer_id}", `"` + strings.Repeat("i", 129) + `"`, syncDObsIssuer},
	{"IssuerIdLongest", "inbound", "{issuer,issuer_id}", `"` + strings.Repeat("i", 128) + `"`, ""},
	{"StreamNumber", "inbound", "{issuer,authority_stream}", "5", syncDObsIssuer},
	{"StreamBadChar", "inbound", "{issuer,authority_stream}", `"a b"`, syncDObsIssuer},
	{"StreamMissing", "inbound", "{issuer,authority_stream}", "", syncDObsIssuer},
	{"SigningKeyNumber", "inbound", "{issuer,signing_key_id}", "5", syncDObsIssuer},
	{"SigningKeyBadChar", "inbound", "{issuer,signing_key_id}", `"a b"`, syncDObsIssuer},
	{"SigningKeyMissing", "inbound", "{issuer,signing_key_id}", "", syncDObsIssuer},
}

func syncDObserveCapsuleNames() string {
	names := make([]string, 0, len(syncDObserveCapsuleCases))
	for _, c := range syncDObserveCapsuleCases {
		names = append(names, c.name)
	}
	return strings.Join(names, " ")
}

const syncDObserveCapsulePaths = `
TestSyncDAdmissionSQL/Observe/Capsule/IncomingNotObject
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMissing
TestSyncDAdmissionSQL/Observe/Capsule/CollisionString
TestSyncDAdmissionSQL/Observe/Capsule/CollisionNumber
TestSyncDAdmissionSQL/Observe/Capsule/CollisionNull
TestSyncDAdmissionSQL/Observe/Capsule/CollisionMissing
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochMissing
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochNumber
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochLeadingZero
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochLeadingJunk
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochTrailingJunk
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochTooLong
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochOverBound
TestSyncDAdmissionSQL/Observe/Capsule/IncomingEpochAtBound
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerMissing
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerNumber
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerDigits32
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerShort
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerLong
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerUpper
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerNotHex
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerLeadingJunk
TestSyncDAdmissionSQL/Observe/Capsule/IncomingMarkerTrailingJunk
TestSyncDAdmissionSQL/Observe/Capsule/IssuerNotObject
TestSyncDAdmissionSQL/Observe/Capsule/IssuerNull
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochMissing
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochNumber
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochLeadingZero
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochTooLong
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochOverBound
TestSyncDAdmissionSQL/Observe/Capsule/IssuerEpochAtBound
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerMissing
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerNumber
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerDigits32
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerShort
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerLong
TestSyncDAdmissionSQL/Observe/Capsule/IssuerMarkerNotHex
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdNumber
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdEmpty
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdBadChar
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdLeadingSymbol
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdTooLong
TestSyncDAdmissionSQL/Observe/Capsule/IssuerIdLongest
TestSyncDAdmissionSQL/Observe/Capsule/StreamNumber
TestSyncDAdmissionSQL/Observe/Capsule/StreamBadChar
TestSyncDAdmissionSQL/Observe/Capsule/StreamMissing
TestSyncDAdmissionSQL/Observe/Capsule/SigningKeyNumber
TestSyncDAdmissionSQL/Observe/Capsule/SigningKeyBadChar
TestSyncDAdmissionSQL/Observe/Capsule/SigningKeyMissing`

// syncDObserveCapsuleLeaves: A83, A71, A72. Each member the routine reads,
// changed by the owner on a collision binding, is refused D0003 with its own
// message before any cast; the bounds themselves are accepted.
func syncDObserveCapsuleLeaves(f syncDBindingFixture, name string) {
	var tc syncDObserveCapsuleCase
	for _, c := range syncDObserveCapsuleCases {
		if c.name == name {
			tc = c
		}
	}
	syncDAssert(f.t, tc.name == name, "unknown observe capsule leaf: "+name)
	purpose := "ordinary"
	if tc.mode == "source" {
		purpose = "source"
	}
	f.observeOpen(tc.mode, true, name)
	if tc.value == "" {
		f.patchRemove(name+": capsule member removal failed", tc.path)
	} else {
		f.patchPath(name+": capsule member patch failed", tc.path, tc.value)
	}
	if tc.message == "" {
		f.observeCollision(f.observeArgs(purpose), fmt.Sprintf("%s: a member at its writer's bound was not accepted", name))
		f.expectObserved(purpose, name)
		return
	}
	f.observeRefused(f.observeArgs(purpose), "D0003", tc.message, name+": a capsule member outside its writer's shape was not refused D0003")
}
