package store

import (
	"context"
	"database/sql"
	"testing"
)

func syncDOpenLeaves(runGroup func(string, string, func(syncDBindingFixture, string) string),
	t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	runGroup("InboundIndex", "ContradictoryNarrow InconsistentStateReference StagedClassifiedTerminal WrongKindClassifiedTerminal", syncDOpenIndexLeaves)
	runGroup("InboundMalformed", "NoBasis KnownGeneration MissingBasisKey NullExpected DeletedPriorPlaceholder", syncDOpenMalformedLeaves)
	runGroup("InboundIndependentGenerations", "Different Mismatch ZeroSequence", syncDOpenGenerationLeaves)
	runGroup("SourceCandidate", "Missing Present Overflow AlreadyUsed AlreadyUsedLegacy JsonNullIssuer DeniedOriginalGrant", syncDOpenSourceLeaves)
	runGroup("Shape", "OpenDeniedOverShape InboundExtra SourceExtra SourceMissingActor InboundMissingIssuer MarkerWidth EpochRange CounterSyntax CrossedSubjectOperation ActionOperation ActionKind ActorAgent Timestamp IssuerAuthority SourceActorKind SourceSequence WrongBinding Isolation SourceUnsupportedKind", syncDOpenShapeLeaves)
	runGroup("MutatedOpen", "Account Operation Mode ModeNull ModeUnknown Realm Agent Origin Expected Issuer SourceSequence IssuerNullness AfterImmediate", syncDOpenMutatedLeaves)
	runGroup("SourceOriginWait", "Commit Rollback", func(f syncDBindingFixture, name string) string { return syncDOpenWaitLeaves(f, "source", "gate", name) })
	runGroup("InboundOriginWait", "Commit Rollback", func(f syncDBindingFixture, name string) string {
		return syncDOpenWaitLeaves(f, "inbound", "gate", name)
	})
	runGroup("SourcePostOriginWait", "Commit Rollback", func(f syncDBindingFixture, name string) string {
		return syncDOpenWaitLeaves(f, "source", "origin", name)
	})
	runGroup("InboundPostOriginWait", "Commit Rollback", func(f syncDBindingFixture, name string) string {
		return syncDOpenWaitLeaves(f, "inbound", "origin", name)
	})
	runGroup("Locks", "AccountGateHeld OperationThenOrigin OperationHeld OriginHeld SecondAccountBeforeRelease SecondTransactionAfterRelease AlternateGateNotTaken ExactOrigin Applied Neighbor Refusal Legacy OtherAccount CoordinateLineage CoordinateInstallation CoordinateReplica TerminalSkipsOrigin", syncDOpenLockLeaves)
	runGroup("OpenReplay/Preflight", "UnderOtherBinding", func(f syncDBindingFixture, name string) string {
		f.realOpen = true
		return syncDPreflightLeaves(f, name)
	})
	runGroup("OpenReplay/StaleHeader", "Xid PID Operation", func(f syncDBindingFixture, name string) string {
		f.realOpen = true
		return syncDStaleHeaderLeaf(f, name)
	})
	runGroup("OpenReplay/Require", "QualifiedInspect QualifiedNew QualifiedReuse QualifiedSource Unknown NeitherModeSource SourceCannotInspect NewNeedsInspect ReuseNeedsInspect MissingNew MissingReuse SourceNeedsOriginal MissingInspect LostTarget ChangedFence", func(f syncDBindingFixture, name string) string { f.realOpen = true; return syncDRequireLeaves(f, name) })
	runGroup("OpenReplay/Phase", "Initial Unknown ObservedClean StagedCommit ReservedCommit", syncDOpenPhaseLeaves)
	runGroup("OpenReplay/Closure", "SourceClosureShape SourceUnsealed SourceWrongMember SourceWrongPosition SourceExtraMember SourceWrongBackend SourceReplay SourceMissingAdmission SourceWrongOrder InboundHealthy InboundRefusalHealthy InboundMissingReceipt InboundMissingOutbox InboundWrongOrdinal InboundWrongDescriptor InboundWrongPrefix InboundWrongReceipt ReuseHealthy ReuseMissingRefusal ReuseWrongPrefix ReuseMissingOutbox", syncDOpenReplayClosure)
	runGroup("OpenReplay/Cleanup", "Commit Rollback Immediate Missing Tampered PreheldSentinel", syncDOpenCleanupLeaves)
	runGroup("OpenReplay/Ledger", "CapsulePhysicalDiscriminator", syncDOpenLedgerLeaves)
	runGroup("PreferenceOnlyDispatch", "SQL", syncDOpenPreferenceDispatch)
	runGroup("OpenShapeCensus", syncDOpenShapeCensusNames, syncDOpenShapeCensus)
	runGroup("OpenLiveCensus", syncDOpenLiveNames, syncDOpenLiveLeaves)
	runGroup("OpenCensus", syncDOpenCensusNames, syncDOpenCensusLeaves)
	syncDOpenStandalone(t, db, leaf, "InboundAbsent", syncDOpenInboundLeaves)
	syncDOpenStandalone(t, db, leaf, "InboundLegacy", syncDOpenInboundLeaves)
	syncDOpenStandalone(t, db, leaf, "InboundSourceOnly", syncDOpenInboundLeaves)
	syncDOpenStandalone(t, db, leaf, "InboundTerminal", syncDOpenInboundLeaves)
	syncDOpenStandalone(t, db, leaf, "RepeatInbound", syncDOpenRepeatLeaves)
	syncDOpenStandalone(t, db, leaf, "RepeatSource", syncDOpenRepeatLeaves)
	syncDOpenStandalone(t, db, leaf, "FirstOpenUnderSavepoint", syncDOpenSavepointLeaves)
	syncDOpenStandalone(t, db, leaf, "RollbackToStillOpen", syncDOpenSavepointLeaves)
	syncDOpenStandalone(t, db, leaf, "ReleaseThenOpen", syncDOpenSavepointLeaves)
	syncDOpenStandalone(t, db, leaf, "SecondAccountSameTx", syncDBindSecondAccountSameTx)
}

func syncDOpenStandalone(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T)), name string,
	run func(syncDBindingFixture, string) string) {
	t.Helper()
	leaf(t, name, func(t *testing.T) {
		ctx := context.Background()
		tx, err := db.BeginTx(ctx, nil)
		syncDAssert(t, err == nil, "named opening fixture transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		account := "fixture." + name
		f := syncDBindingFixture{db: db, tx: tx, t: t, account: account, realm: account + ".realm", agent: account + ".agent"}
		syncDSeed(t, tx, "named opening fixture", f.account, f.realm, f.agent, "")
		syncDAssert(t, run(f, name) == "", "named opening fixture returned an unexpected committed result")
		_ = tx.Rollback()
		var none bool
		err = db.QueryRowContext(ctx, `SELECT NOT EXISTS(
            SELECT FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%')
            AND NOT EXISTS(SELECT FROM sync_operations WHERE account_id=$1)
            AND NOT EXISTS(SELECT FROM sync_finalized_counter WHERE account_id=$1)`, account).Scan(&none)
		syncDAssert(t, err == nil && none, "named opening fixture left a committed control, operation or frontier")
	})
}

var syncDOpenCapsuleKeys = []string{"v", "xid", "pid", "principal", "mode", "account", "op", "realm", "agent", "fence", "incoming", "expected", "issuer", "effective", "collision", "disposition", "original", "candidate", "phase"}

var syncDOpenCapsuleFatal = map[string]string{
	"v":           "opening capsule v absent or different",
	"xid":         "opening capsule xid absent or different",
	"pid":         "opening capsule pid absent or different",
	"principal":   "opening capsule principal absent or different",
	"mode":        "opening capsule mode absent or different",
	"account":     "opening capsule account absent or different",
	"op":          "opening capsule op absent or different",
	"realm":       "opening capsule realm absent or different",
	"agent":       "opening capsule agent absent or different",
	"fence":       "opening capsule fence absent or different",
	"incoming":    "opening capsule incoming absent or different",
	"expected":    "opening capsule expected absent or different",
	"issuer":      "opening capsule issuer absent or different",
	"effective":   "opening capsule effective absent or different",
	"collision":   "opening capsule collision absent or different",
	"disposition": "opening capsule disposition absent or different",
	"original":    "opening capsule original absent or different",
	"candidate":   "opening capsule candidate absent or different",
	"phase":       "opening capsule phase absent or different",
}

const syncDOpenPaths = `
TestSyncDAdmissionSQL/Bind/InboundIndex/ContradictoryNarrow
TestSyncDAdmissionSQL/Bind/InboundIndex/InconsistentStateReference
TestSyncDAdmissionSQL/Bind/InboundIndex/StagedClassifiedTerminal
TestSyncDAdmissionSQL/Bind/InboundIndex/WrongKindClassifiedTerminal
TestSyncDAdmissionSQL/Bind/InboundMalformed/NoBasis
TestSyncDAdmissionSQL/Bind/InboundMalformed/KnownGeneration
TestSyncDAdmissionSQL/Bind/InboundMalformed/MissingBasisKey
TestSyncDAdmissionSQL/Bind/InboundMalformed/NullExpected
TestSyncDAdmissionSQL/Bind/InboundMalformed/DeletedPriorPlaceholder
TestSyncDAdmissionSQL/Bind/InboundIndependentGenerations/Different
TestSyncDAdmissionSQL/Bind/InboundIndependentGenerations/Mismatch
TestSyncDAdmissionSQL/Bind/InboundIndependentGenerations/ZeroSequence
TestSyncDAdmissionSQL/Bind/SourceCandidate/Missing
TestSyncDAdmissionSQL/Bind/SourceCandidate/Present
TestSyncDAdmissionSQL/Bind/SourceCandidate/Overflow
TestSyncDAdmissionSQL/Bind/SourceCandidate/AlreadyUsed
TestSyncDAdmissionSQL/Bind/SourceCandidate/AlreadyUsedLegacy
TestSyncDAdmissionSQL/Bind/SourceCandidate/JsonNullIssuer
TestSyncDAdmissionSQL/Bind/SourceCandidate/DeniedOriginalGrant
TestSyncDAdmissionSQL/Bind/Shape/OpenDeniedOverShape
TestSyncDAdmissionSQL/Bind/Shape/InboundExtra
TestSyncDAdmissionSQL/Bind/Shape/SourceExtra
TestSyncDAdmissionSQL/Bind/Shape/SourceMissingActor
TestSyncDAdmissionSQL/Bind/Shape/InboundMissingIssuer
TestSyncDAdmissionSQL/Bind/Shape/MarkerWidth
TestSyncDAdmissionSQL/Bind/Shape/EpochRange
TestSyncDAdmissionSQL/Bind/Shape/CounterSyntax
TestSyncDAdmissionSQL/Bind/Shape/CrossedSubjectOperation
TestSyncDAdmissionSQL/Bind/Shape/ActionOperation
TestSyncDAdmissionSQL/Bind/Shape/ActionKind
TestSyncDAdmissionSQL/Bind/Shape/ActorAgent
TestSyncDAdmissionSQL/Bind/Shape/Timestamp
TestSyncDAdmissionSQL/Bind/Shape/IssuerAuthority
TestSyncDAdmissionSQL/Bind/Shape/SourceActorKind
TestSyncDAdmissionSQL/Bind/Shape/SourceSequence
TestSyncDAdmissionSQL/Bind/Shape/WrongBinding
TestSyncDAdmissionSQL/Bind/Shape/Isolation
TestSyncDAdmissionSQL/Bind/Shape/SourceUnsupportedKind
TestSyncDAdmissionSQL/Bind/MutatedOpen/Account
TestSyncDAdmissionSQL/Bind/MutatedOpen/Operation
TestSyncDAdmissionSQL/Bind/MutatedOpen/Mode
TestSyncDAdmissionSQL/Bind/MutatedOpen/ModeNull
TestSyncDAdmissionSQL/Bind/MutatedOpen/ModeUnknown
TestSyncDAdmissionSQL/Bind/MutatedOpen/Realm
TestSyncDAdmissionSQL/Bind/MutatedOpen/Agent
TestSyncDAdmissionSQL/Bind/MutatedOpen/Origin
TestSyncDAdmissionSQL/Bind/MutatedOpen/Expected
TestSyncDAdmissionSQL/Bind/MutatedOpen/Issuer
TestSyncDAdmissionSQL/Bind/MutatedOpen/SourceSequence
TestSyncDAdmissionSQL/Bind/MutatedOpen/IssuerNullness
TestSyncDAdmissionSQL/Bind/MutatedOpen/AfterImmediate
TestSyncDAdmissionSQL/Bind/SourceOriginWait/Commit
TestSyncDAdmissionSQL/Bind/SourceOriginWait/Rollback
TestSyncDAdmissionSQL/Bind/InboundOriginWait/Commit
TestSyncDAdmissionSQL/Bind/InboundOriginWait/Rollback
TestSyncDAdmissionSQL/Bind/SourcePostOriginWait/Commit
TestSyncDAdmissionSQL/Bind/SourcePostOriginWait/Rollback
TestSyncDAdmissionSQL/Bind/InboundPostOriginWait/Commit
TestSyncDAdmissionSQL/Bind/InboundPostOriginWait/Rollback
TestSyncDAdmissionSQL/Bind/Locks/AccountGateHeld
TestSyncDAdmissionSQL/Bind/Locks/OperationThenOrigin
TestSyncDAdmissionSQL/Bind/Locks/OperationHeld
TestSyncDAdmissionSQL/Bind/Locks/OriginHeld
TestSyncDAdmissionSQL/Bind/Locks/SecondAccountBeforeRelease
TestSyncDAdmissionSQL/Bind/Locks/SecondTransactionAfterRelease
TestSyncDAdmissionSQL/Bind/Locks/AlternateGateNotTaken
TestSyncDAdmissionSQL/Bind/Locks/ExactOrigin
TestSyncDAdmissionSQL/Bind/Locks/Applied
TestSyncDAdmissionSQL/Bind/Locks/Neighbor
TestSyncDAdmissionSQL/Bind/Locks/Refusal
TestSyncDAdmissionSQL/Bind/Locks/Legacy
TestSyncDAdmissionSQL/Bind/Locks/OtherAccount
TestSyncDAdmissionSQL/Bind/Locks/CoordinateLineage
TestSyncDAdmissionSQL/Bind/Locks/CoordinateInstallation
TestSyncDAdmissionSQL/Bind/Locks/CoordinateReplica
TestSyncDAdmissionSQL/Bind/Locks/TerminalSkipsOrigin
TestSyncDAdmissionSQL/Bind/OpenReplay/Preflight/UnderOtherBinding
TestSyncDAdmissionSQL/Bind/OpenReplay/StaleHeader/Xid
TestSyncDAdmissionSQL/Bind/OpenReplay/StaleHeader/PID
TestSyncDAdmissionSQL/Bind/OpenReplay/StaleHeader/Operation
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/QualifiedInspect
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/QualifiedNew
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/QualifiedReuse
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/QualifiedSource
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/Unknown
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/NeitherModeSource
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/SourceCannotInspect
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/NewNeedsInspect
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/ReuseNeedsInspect
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/MissingNew
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/MissingReuse
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/SourceNeedsOriginal
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/MissingInspect
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/LostTarget
TestSyncDAdmissionSQL/Bind/OpenReplay/Require/ChangedFence
TestSyncDAdmissionSQL/Bind/OpenReplay/Phase/Initial
TestSyncDAdmissionSQL/Bind/OpenReplay/Phase/Unknown
TestSyncDAdmissionSQL/Bind/OpenReplay/Phase/ObservedClean
TestSyncDAdmissionSQL/Bind/OpenReplay/Phase/StagedCommit
TestSyncDAdmissionSQL/Bind/OpenReplay/Phase/ReservedCommit
TestSyncDAdmissionSQL/Bind/Phase/ExactRepeat
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceClosureShape
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceUnsealed
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceWrongMember
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceWrongPosition
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceExtraMember
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceWrongBackend
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceReplay
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceMissingAdmission
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/SourceWrongOrder
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundHealthy
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundRefusalHealthy
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundMissingReceipt
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundMissingOutbox
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundWrongOrdinal
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundWrongDescriptor
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundWrongPrefix
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/InboundWrongReceipt
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/ReuseHealthy
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/ReuseMissingRefusal
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/ReuseWrongPrefix
TestSyncDAdmissionSQL/Bind/OpenReplay/Closure/ReuseMissingOutbox
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/Commit
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/Rollback
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/Immediate
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/Missing
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/Tampered
TestSyncDAdmissionSQL/Bind/OpenReplay/Cleanup/PreheldSentinel
TestSyncDAdmissionSQL/Bind/Cleanup/LaterSavepoint
TestSyncDAdmissionSQL/Bind/Cleanup/InitiallyImmediate
TestSyncDAdmissionSQL/Bind/OpenReplay/Ledger/CapsulePhysicalDiscriminator
TestSyncDAdmissionSQL/Bind/Ledger/ExactBackendKey
TestSyncDAdmissionSQL/Bind/PreferenceOnlyDispatch/SQL
TestSyncDAdmissionSQL/Bind/InboundAbsent
TestSyncDAdmissionSQL/Bind/InboundLegacy
TestSyncDAdmissionSQL/Bind/InboundSourceOnly
TestSyncDAdmissionSQL/Bind/InboundTerminal
TestSyncDAdmissionSQL/Bind/RepeatInbound
TestSyncDAdmissionSQL/Bind/RepeatSource
TestSyncDAdmissionSQL/Bind/FirstOpenUnderSavepoint
TestSyncDAdmissionSQL/Bind/RollbackToStillOpen
TestSyncDAdmissionSQL/Bind/ReleaseThenOpen
TestSyncDAdmissionSQL/Bind/SecondAccountSameTx
`
