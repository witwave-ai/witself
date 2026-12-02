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
		f.expectUnobserved(name)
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

const syncDObserveRecordNames = `ReentrySource ReentryInbound MismatchRealm MismatchAgent MismatchPurpose RecordInInitialPhase PhaseObservedWithoutRecord RecordNotObject RecordNull RecordExtraKey RecordMissingRealm RecordRealmNumber RecordRealmNull RecordAgentNumber RecordPurposeNull RecordPurposeTargetOnly RecordPurposeUnknown RecordStatusAbsent RecordStatusOperation RecordStatusMissing RecordStatusNumber RecordStatusNull`

const syncDObserveRecordPaths = `
TestSyncDAdmissionSQL/Observe/Record/ReentrySource
TestSyncDAdmissionSQL/Observe/Record/ReentryInbound
TestSyncDAdmissionSQL/Observe/Record/MismatchRealm
TestSyncDAdmissionSQL/Observe/Record/MismatchAgent
TestSyncDAdmissionSQL/Observe/Record/MismatchPurpose
TestSyncDAdmissionSQL/Observe/Record/RecordInInitialPhase
TestSyncDAdmissionSQL/Observe/Record/PhaseObservedWithoutRecord
TestSyncDAdmissionSQL/Observe/Record/RecordNotObject
TestSyncDAdmissionSQL/Observe/Record/RecordNull
TestSyncDAdmissionSQL/Observe/Record/RecordExtraKey
TestSyncDAdmissionSQL/Observe/Record/RecordMissingRealm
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

// syncDObserveRecordLeaves: A82 and A85 (3). The first observe writes the
// record; the same call again is answered from it and changes nothing; a
// record of another shape is D0003 and another bound target or purpose D0001.
func syncDObserveRecordLeaves(f syncDBindingFixture, name string) {
	mode, purpose := "inbound", "ordinary"
	if name == "ReentrySource" {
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
	case "MismatchRealm", "MismatchAgent", "MismatchPurpose":
		key := map[string]string{"MismatchRealm": "realm", "MismatchAgent": "agent", "MismatchPurpose": "purpose"}[name]
		value := `"other-target"`
		if key == "purpose" {
			value = `"source"`
		}
		f.patchPath(name+": record patch failed", "{observed,"+key+"}", value)
		f.observeRefused(f.observeArgs(purpose), "D0001", syncDObsMismatch, name+": a call that is not the bound target and purpose was not refused D0001")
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
	case "RecordMissingRealm":
		f.patchRemove(name+": record key removal failed", "{observed,realm}")
	case "RecordStatusMissing":
		f.patchRemove(name+": record key removal failed", "{observed,status}")
	default:
		patch := map[string][2]string{
			"RecordRealmNumber": {"realm", "5"}, "RecordRealmNull": {"realm", "null"}, "RecordAgentNumber": {"agent", "5"},
			"RecordPurposeNull": {"purpose", "null"}, "RecordPurposeTargetOnly": {"purpose", `"target_only"`},
			"RecordPurposeUnknown": {"purpose", `"weird"`}, "RecordStatusAbsent": {"status", `"absent"`},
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
	f.expectUnobserved(name)
}
