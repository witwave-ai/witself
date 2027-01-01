package localcell

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strings"
	"testing"
)

type hostEffectClass string

const (
	hostEffectRefused hostEffectClass = "refused"
	hostEffectLimited hostEffectClass = "limited"
	hostEffectInner   hostEffectClass = "inner"
	hostEffectOpen    hostEffectClass = "open"
)

type hostEffectName struct{ file, name string }

func (n hostEffectName) String() string { return n.file + ":" + n.name }

type hostEffectCheck struct {
	hostEffectName
	condition, result string
}

func (c hostEffectCheck) statement() string {
	return "if " + c.condition + " { return " + c.result + " }"
}

// A new product function that takes or makes the store gets its line in this
// list in the same order. If A2 forbids its work to a starting host, its first
// statement is the refusal and its check gets a row in the refusal table.
var hostEffectRefusals = []hostEffectCheck{
	{hostEffectName{"update_admit_cold_linux.go", "admitCommandCold"}, "s.store.heldByStartingHost()", "updateColdAdmission{}, errUpdateStartingHost"},
	{hostEffectName{"update_admit_linux.go", "admitUpdateCold"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_admit_linux.go", "readUpdateSource"}, "s.store.heldByStartingHost()", "port.Layouts{}, errUpdateStartingHost"},
	{hostEffectName{"update_admit_linux.go", "reapCommandPreparations"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateCandidateSourceFile, "migrateCommandCandidate"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateCandidateSourceFile, "startCommandCandidate"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "advanceUpdateStageTicket"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "consumeUpdateStageClaim"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "readUpdateStageClaims"}, "s.heldByStartingHost()", "nil, errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "settleUpdateStageTicket"}, "s.heldByStartingHost()", "m, errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "sweepUpdateStageTemporary"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "writeUpdateStageClaim"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_claim.go", "writeUpdateStageTicket"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_copy_linux.go", "copyUpdateCold"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_copy_port_linux.go", "copyCommandCold"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_copy_port_linux.go", "finishCommandCopy"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_copy_port_linux.go", "startCommandCopy"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateDiscardFile, "backOutCommandAbort"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateDiscardFile, "decideCommandAbort"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateDiscardFile, "readCommandSwitch"}, "s.store.heldByStartingHost()", "port.Switch{}, errUpdateStartingHost"},
	{hostEffectName{updateDiscardFile, "releaseCommandAbort"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_health_linux.go", "withUpdateHealth"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_log.go", "acknowledgeUpdateMaintenance"}, "s.heldByStartingHost()", "updateFenceAcknowledgment{}, errUpdateStartingHost"},
	{hostEffectName{"update_log.go", "openUpdateLog"}, "s.heldByStartingHost()", "updateLog{}, errUpdateStartingHost"},
	{hostEffectName{"update_migrate_linux.go", "runUpdateMigration"}, "s.heldByStartingHost()", "updateMigrationProofLogin{}, errUpdateStartingHost"},
	{hostEffectName{"update_migrate_linux.go", "runUpdateMigrationAttempt"}, "s.heldByStartingHost()", "updateMigrationAttempt{}, errUpdateStartingHost"},
	{hostEffectName{updatePreparationSourceFile, "readCommandRoom"}, "s.store.heldByStartingHost()", "port.Room{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}"},
	{hostEffectName{updatePreparationSourceFile, "prepareCommandUpdate"}, "s.store.heldByStartingHost()", "port.Prepared{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}"},
	{hostEffectName{updatePreparationSourceFile, "openCommandUpdate"}, "s.store.heldByStartingHost()", "&update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}"},
	{hostEffectName{updateQuiesceSourceFile, "beginCommandUpdate"}, "s.store.heldByStartingHost()", "&update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}"},
	{hostEffectName{updateQuiesceSourceFile, "quiesceCommandUpdate"}, "s.store.heldByStartingHost()", "&update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}"},
	{hostEffectName{"update_progress.go", "writeUpdateDerived"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_prole_linux.go", "createUpdateProofRole"}, "s.heldByStartingHost()", `"", errUpdateStartingHost`},
	{hostEffectName{"update_reap.go", "readUpdateReapInventory"}, "s.heldByStartingHost()", "view, errUpdateStartingHost"},
	{hostEffectName{"update_reap.go", "reapUpdatePreparations"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_reserve_linux.go", "createUpdateReserve"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "advanceCommandStageTicket"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "consumeCommandStageClaim"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "issueCommandStageTicket"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "settleCommandStageTicket"}, "s.store.heldByStartingHost()", "update.StageMember{}, errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "sweepCommandStageRecord"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_stage_port_linux.go", "writeCommandStageClaim"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{updateSwitchPortSourceFile, "proveCommandCandidate"}, "s.store.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_store.go", "observeUpdatePreparation"}, "s.heldByStartingHost()", "updateTxnUnknown, updatePreparation{}, errUpdateStartingHost"},
	{hostEffectName{"update_store.go", "publishUpdatePreparation"}, "s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_store.go", "spendUpdateGeneration"}, "s.heldByStartingHost()", "0, errUpdateStartingHost"},
	{hostEffectName{"update_witness_linux.go", "publishUpdateCopyWitness"}, "s.heldByStartingHost()", `"", errUpdateStartingHost`},
}

var hostEffectLimits = []hostEffectCheck{
	{hostEffectName{"update_progress.go", "appendUpdateProgress"}, "event.link.revision != 17 && event.link.revision != 18 && s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_postgres_linux.go", "runUpdatePostgres"}, "gone == nil && s.heldByStartingHost()", "p, ready, errUpdateStartingHost"},
	{hostEffectName{"update_permit.go", "beginUpdatePermit"}, "intent.Role != updatePGPermitRole(true) && s.heldByStartingHost()", "errUpdateStartingHost"},
	{hostEffectName{"update_sql_linux.go", "recordUpdateSQL"}, "!final && s.heldByStartingHost()", "update.SQLEvidence{}, errUpdateStartingHost"},
	{hostEffectName{updateSettlementSourceFile, "finishCommandUpdate"}, "given.Asker == update.NextCommand && s.store.heldByStartingHost()", "port.Settlement{}, errUpdateStartingHost"},
	{hostEffectName{updateForwardSourceFile, "finishCommandForward"}, "given.Asker == update.NextCommand && s.store.heldByStartingHost()", "port.Forwarded{}, errUpdateStartingHost"},
	{hostEffectName{"update_reserve_linux.go", "shrinkUpdateReserve"}, "returned != total && s.heldByStartingHost()", "errUpdateStartingHost"},
}

var hostEffectInnerByFile = map[string]string{
	"update_admit_cold_linux.go": "readUpdateAdmissionService",
	"update_budget_linux.go":     "measureUpdateBudget measureUpdateBudgetVolume measureUpdateBudgetWith approveUpdateBudget",
	"update_claim.go": `readUpdateStageMembers readUpdateStageTemporary readUpdateStageTickets ensureUpdateStageDir
		settleUpdateStageOpener updateStageWriteView removeUpdateStageRecord advanceUpdateStageRecords`,
	"update_cold_linux.go": "syncUpdateCold syncUpdateColdWith",
	"update_copy_linux.go": `admitCopyEffects giveBack makeDirectory createCopyFile writeUpdateCopyChunk copyUpdateFile
		verifySource fill publishInventory sealCopyRecord`,
	"update_health_linux.go":   "exchangeUpdateHealth",
	"update_migrate_linux.go":  "proveUpdateMigrationDeparture appendHeldUpdateEvent",
	"update_permit.go":         "reapUpdatePermit writeUpdatePermit",
	"update_postgres_linux.go": "prepareUpdatePGProfile checkUpdatePGCopy waitUpdatePG",
	"update_prepare_linux.go":  "buildUpdatePreparation estimateCommandPreparation withCommandEffect answerCommandEffect",
	"update_process_linux.go":  "launchUpdateProcess",
	"update_prole_linux.go":    "waitUpdateMigrationSessions",
	"update_quiesce_linux.go":  "keptCommandPreparation appendCommandEvent",
	"update_reap.go":           "readUpdateReapFolder syncUpdateReapDirectory removeUpdateCounterPending removeUpdateReapMember",
	"update_reserve_linux.go":  "allocateReserveFile",
	"update_store.go":          "canInitializeUpdateCounter publishUpdateSQL writeUpdateCopyWitness",
	"update_witness_linux.go":  "compareAdmittedCopyMembers",
}

var hostEffectOpenByFile = map[string]string{
	"update_abort_linux.go":      "settleUpdateAbortFacts decideUpdateAbort",
	"update_admit_cold_linux.go": "recheckCommandCold",
	"update_admit_linux.go":      "readUpdateServiceArtifacts",
	"update_attempts_linux.go": `
		readUpdateAttempts
		readUpdateAttemptsWith
		checkUpdateAttemptPreparation
		observeUpdateAttempts
	`,
	"update_budget_linux.go": `
		estimateUpdatePreparationRecordBytes
		checkUpdateWorkRoom
		readUpdateSettlementRoom
		readUpdateBudgetRoom
		readUpdateForwardBudgetRoom
		readUpdateBudgetVolumeRoom
	`,
	updateCandidateSourceFile: "keptCommandCold measureCommandTarget closeCommandCandidate readCommandMigrationCopy",
	"update_claim.go":         "updateStageClaimPath",
	"update_cold_linux.go":    "rebuildUpdateCopyPlan checkUpdateColdBeforeSwitch",
	"update_copy_linux.go": `
		setInventoryTemplate
		withUpdateCopy
		withUpdateCopyReader
		checkCopyHolds
		openDirectory
		checkCopyTarget
		effect
		readUpdateCopy
		observe
		scan
		fullTree
		inventoryPrefix
	`,
	"update_copy_port_linux.go": `
		readCommandCopyEvent
		checkCommandCopyRoom
		checkCommandStageRoom
		checkCommandSweptRoom
		checkCommandMigrationRoom
		checkCommandRoom
		recheckCommandSource
	`,
	"update_custody_linux.go": "settleUpdateCustody settleUpdateCopyCustody",
	"update_dispose_linux.go": `
		withUpdateDisposal
		disposalHeld
		syncDisposalRecord
		disposalAbsent
		readUpdateDisposal
		projectUpdateDisposal
		checkDisposalDeparture
		publishUpdateDisposal
		proveDisposalSource
		recheckDisposalSource
		disposalSourceInPlace
		disposalEffect
		settleUpdateDisposal
	`,
	"update_event_linux.go": `
		continueUpdateProgress
		updateEventHeld
		readUpdateEventStart
		readUpdateEventSelection
		readUpdateEventLanding
	`,
	"update_evidence.go": `
		readUpdateEvidence
		collectUpdateEvidence
		joinUpdateEvidence
		readUpdateIdleEvidence
	`,
	"update_exit_linux.go": `
		stopUpdateExitProcess
		updateExitInertHelper
		proveUpdateRestrictedExit
		proveUpdateExit
		observeUpdateMigrationExit
		proveUpdateDeparture
		proveUpdateExitWithMode
		proveUpdateExitStage
		observeUpdateExitAttempt
	`,
	updateFinalFile:              "readCommandFinal",
	"update_forward_pg_linux.go": "withUpdateForwardPG persistUpdateForwardSQL recoverUpdateForwardPG readUpdateForwardPassword",
	"update_health_linux.go":     "readUpdateHealthBinding readUpdateHealthProgress",
	"update_land_step_linux.go":  "landUpdateOperation",
	"update_log.go": `
		checkUpdateMaintenancePreparation
		settleUpdateStoreRecord
		publishUpdateMaintenance
		settleUpdateLog
		closeUpdateLog
		changeUpdateLog
	`,
	"update_manifest_linux.go": "withUpdateLandingNames publishUpdateManifest publishUpdateLandingRecord",
	"update_migrate_linux.go":  "checkHeldUpdateProgress checkHeldUpdatePrefix checkUpdateMigrationStart",
	"update_owner.go":          "matchesUpdatePreparation",
	"update_permit.go":         "checkUpdatePermitScope",
	"update_pgdepart_linux.go": `
		checkUpdatePGDeparture
		recheckUpdatePGDeparture
		readUpdatePGDeparture
		readUpdatePGDepartureProgress
		updatePGDepartureHeld
		departUpdatePostgres
		readUpdatePGDepartureAttempts
		checkUpdatePGDepartureFinal
		readUpdatePGDepartureFinal
		finishUpdatePGDeparture
	`,
	"update_pgstop_linux.go": `
		stopUpdatePostgres
		hardAbortUpdatePostgres
		finishUpdatePGStop
		readStoppedUpdatePostgres
		readUpdatePostgresStopState
		reapUpdatePGStopEntries
	`,
	"update_plan.go": "updatePreparationRecords updatePreparationRecordBytes",
	"update_port_linux.go": `
		withUpdateStore
		checkCommandScope
		withCommandRead
		landedUpdateTicket
		readCommandPrefix
		readCommandTargetVersions
		readCommandClaims
		readCommandVolume
	`,
	"update_physical_read_linux.go": `
		readCommandPhysical
		observeCommandPhysical
		readClosedUpdateDirection
		readUpdatePhysicalTerminal
		readUpdatePhysicalData
		readUpdatePhysicalLayout
		readUpdatePhysicalCandidate
		readUpdatePhysicalSQL
		readUpdatePhysicalSettings
		readUpdatePhysicalReference
		readUpdatePhysicalNames
		readUpdatePhysicalReserve
	`,
	"update_postgres_linux.go": `
		startUpdatePostgres
		recoverUpdatePostgres
		updatePGCommand
		removeUpdatePGSettings
	`,
	"update_prefix_linux.go":     "readUpdateOpening normalizeCommandOpening settleCommandOpening",
	updateDiscardFile:            "readCommandSwitchPreparation withCommandAbortStep selectCommandSwitch",
	updateForwardSourceFile:      "forwardCommandUpdate appendCommandSwitchCommit departCommandPostgres readCommandSelection readCommandForwardRoom releaseCommandForwardRoom",
	updateStatusSourceFile:       "readUpdateStatusRecords",
	"update_private_pg_linux.go": "updatePrivatePGOrigin updatePrivatePGLaunchedHere",
	"update_process_linux.go":    "updateProcessHolds",
	"update_progress.go":         "settleUpdateProgress",
	"update_prole_linux.go":      "withUpdateProofAdmin removeUpdateProofRole",
	"update_recovery_source_linux.go": `
		readUpdateRecoverySource
		observeUpdateRecoverySource
		observeUpdateRecoveryBeforeCommit
		observeUpdateRecoveryCommitted
		compareUpdateRecoveryWitness
		observeUpdateRecoveryTicket
	`,
	"update_reference.go": `
		validUpdateReference
		updateReferenceBytes
		readUpdateReference
		currentUpdateReference
		updateLandingReference
		readUpdateLandingNames
		publishUpdateReference
	`,
	"update_remainder_linux.go": "settleUpdateRemainder readUpdateAbortDeparture backOutUpdate disposeUpdateAbortReserve",
	"update_reserve_linux.go": `
		withUpdateReserve
		useUpdateReserve
		reserveNamed
		reserveEffect
		observeReserve
		pinReserveFile
		reserveFileBytes
		readUpdateReserve
		inspectUpdateReserve
		syncReserveWorking
		removeReserveFile
		releaseUpdateReserve
		disposeUpdateReserve
		clearUpdateReserve
	`,
	"update_sql_history_linux.go": "readUpdateFinalSQL",
	"update_sql_linux.go":         "updateSQLVersions checkUpdateSQLShutdown",
	"update_store.go": `
		newUpdateStore
		underUpdateColdSource
		underUpdateTarget
		heldByStartingHost
		checkStartingHold
		checkUpdateStore
		checkReadUpdateStore
		withUpdateOperation
		canInitializeUpdateJournalNames
		writeUpdateStoreRecord
		ensureUpdateStoreRecord
		readUpdateDisposalProgress
		readUpdateDisposalRecords
		writeUpdateDisposalRecord
		syncUpdateDisposalRecord
		saveUpdatePrivateRecord
		recordUpdateAbort
		checkUpdateSQLRecord
		readUpdateSQL
		useUpdateSQL
		updatePreparationBytes
		decodeUpdatePreparation
		readUpdatePreparationSet
		updateLandingScope
		landUpdateData
	`,
	updateSettlementSourceFile: "settleCommandUpdate",
	updateSwitchPortSourceFile: "completeCommandSwitchRound checkCommandSwitchSource permitCommandSwitchRelease",
	"update_target_linux.go":   "withUpdateTargetPostgres useCommandTarget keptTargetVersions",
	"update_terminal.go":       "advanceUpdateTerminal",
	"update_ticket_linux.go": `
		prepareUpdateMoveTicket
		prepareUpdateMoveTicketAt
		readPhysicalUpdateMoveTicket
		proveUpdateTicket
		checkExistingUpdateMoveTicket
		readUpdateTicketProgress
		readUpdateTicketInventory
		proveUpdateTicketData
	`,
	"update_versions_linux.go": "readUpdateTargetVersions measureTargetVersions",
	"update_witness_linux.go": `
		copyWitnessBytes
		readCopyWitness
		readCopyMember
		withCopyMember
		readCopyInventory
		compareCopyTree
		compareCopyMember
		readCopyManifest
		readWitnessedCopy
		verifyUpdateCopyBytes
		verifyUpdateSourceBytes
		verifyWitnessedBytes
	`,
}

type hostEffectEdge struct {
	caller hostEffectName
	callee string
}

var hostEffectOpenEdges = []hostEffectEdge{
	{hostEffectName{"update_event_linux.go", "continueUpdateProgress"}, "appendUpdateProgress"},
	{hostEffectName{"update_forward_pg_linux.go", "persistUpdateForwardSQL"}, "recordUpdateSQL"},
	{hostEffectName{"update_postgres_linux.go", "startUpdatePostgres"}, "runUpdatePostgres"},
	{hostEffectName{"update_postgres_linux.go", "recoverUpdatePostgres"}, "runUpdatePostgres"},
	{hostEffectName{"update_port_linux.go", "readCommandClaims"}, "readUpdateStageClaims"},
	{hostEffectName{"update_reference.go", "currentUpdateReference"}, "readUpdateReapInventory"},
	{hostEffectName{updateSettlementSourceFile, "settleCommandUpdate"}, "finishCommandUpdate"},
	{hostEffectName{updateForwardSourceFile, "forwardCommandUpdate"}, "finishCommandForward"},
	{hostEffectName{updateForwardSourceFile, "releaseCommandForwardRoom"}, "shrinkUpdateReserve"},
	{hostEffectName{"update_evidence.go", "readUpdateIdleEvidence"}, "readUpdateReapInventory"},
}

// These four writers accept a store as their final argument. The contract
// also inventories callers that could otherwise reach the writer with a hold alone.
var hostEffectJournalWriters = map[string]bool{
	"settleUpdateLog": true, "closeUpdateLog": true, "changeUpdateLog": true, "settleUpdateProgress": true,
}

var hostEffectRecordWriters = map[string]bool{
	"ensureUpdateStoreRecord": true, "writeUpdateStoreRecord": true,
}

// The migration census uses the first postmaster's role without creating an account.
var hostEffectProofCallers = map[hostEffectName]string{
	{"update_prole_linux.go", "createUpdateProofRole"}:       "true",
	{"update_prole_linux.go", "waitUpdateMigrationSessions"}: "true",
	{"update_prole_linux.go", "removeUpdateProofRole"}:       "false",
}

var hostEffectCommandAssembly = hostEffectName{"update_port_linux.go", "WithCommandUpdate"}
var hostEffectStartingAssembly = hostEffectName{updateStartingHoldFile, "WithStartingUpdate"}

var hostEffectCommandMembers = map[string]bool{
	"readUpdateSource": true, "admitUpdateCold": true, "reapCommandPreparations": true, "readCommandRoom": true, "readCommandSwitch": true,
	"decideCommandAbort": true, "backOutCommandAbort": true, "releaseCommandAbort": true,
	"prepareCommandUpdate": true, "openCommandUpdate": true, "beginCommandUpdate": true, "quiesceCommandUpdate": true,
	"startCommandCopy": true, "copyCommandCold": true, "finishCommandCopy": true,
	"startCommandCandidate": true, "migrateCommandCandidate": true, "proveCommandCandidate": true,
	"writeCommandStageClaim": true, "issueCommandStageTicket": true, "settleCommandStageTicket": true,
	"sweepCommandStageRecord": true, "consumeCommandStageClaim": true, "advanceCommandStageTicket": true,
}

func hostEffectTables() (map[hostEffectName]hostEffectClass, map[hostEffectName]hostEffectCheck, []string) {
	classes := map[hostEffectName]hostEffectClass{}
	checks := map[hostEffectName]hostEffectCheck{}
	var failures []string
	add := func(name hostEffectName, class hostEffectClass) {
		if _, exists := classes[name]; exists {
			failures = append(failures, fmt.Sprintf("%s: duplicate effect class", name))
		}
		classes[name] = class
	}
	for class, rows := range map[hostEffectClass][]hostEffectCheck{hostEffectRefused: hostEffectRefusals, hostEffectLimited: hostEffectLimits} {
		for _, row := range rows {
			add(row.hostEffectName, class)
			checks[row.hostEffectName] = row
		}
	}
	for class, files := range map[hostEffectClass]map[string]string{hostEffectInner: hostEffectInnerByFile, hostEffectOpen: hostEffectOpenByFile} {
		for file, names := range files {
			for name := range strings.FieldsSeq(names) {
				add(hostEffectName{file, name}, class)
			}
		}
	}
	return classes, checks, failures
}

func hostEffectNamesCarrier(node ast.Node, carriers map[string]bool) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && carriers[id.Name] {
			found = true
		}
		return !found
	})
	return found
}

func hostEffectCarriers(files map[string]*ast.File) map[string]bool {
	types := map[string]*ast.TypeSpec{}
	for _, file := range files {
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				typed := spec.(*ast.TypeSpec)
				types[typed.Name.Name] = typed
			}
		}
	}
	carriers := map[string]bool{"updateStore": true}
	for {
		n := len(carriers)
		for name, spec := range types {
			if !carriers[name] && hostEffectNamesCarrier(spec.Type, carriers) {
				carriers[name] = true
			}
		}
		if len(carriers) == n {
			return carriers
		}
	}
}

type hostEffectReference struct {
	name       string
	pos        token.Pos
	call       *ast.CallExpr
	portMember bool
}

type hostEffectBody struct {
	refs               []hostEffectReference
	store, carrierFunc bool
	appends            int
}

func scanHostEffectBody(body ast.Node, tracked, carriers map[string]bool, portMembers map[*ast.Ident]bool) hostEffectBody {
	var got hostEffectBody
	calls := map[ast.Expr]*ast.CallExpr{}
	add := func(name *ast.Ident, use ast.Expr) {
		if !tracked[name.Name] {
			return
		}
		got.refs = append(got.refs, hostEffectReference{name.Name, use.Pos(), calls[use], portMembers[name]})
		if name.Name == "newUpdateStore" || hostEffectJournalWriters[name.Name] || hostEffectRecordWriters[name.Name] {
			got.store = true
		}
	}
	ast.PreorderStack(body, nil, func(node ast.Node, stack []ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			switch fun := ast.Unparen(node.Fun).(type) {
			case *ast.SelectorExpr:
				if tracked[fun.Sel.Name] {
					calls[fun] = node
				}
			case *ast.Ident:
				if tracked[fun.Name] {
					calls[fun] = node
				}
			}
		case *ast.SelectorExpr:
			add(node.Sel, node)
		case *ast.Ident:
			if len(stack) != 0 {
				if selector, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && node == selector.Sel {
					break
				}
			}
			if node.Obj == nil || node.Obj.Kind == ast.Fun {
				add(node, node)
			}
		case *ast.CompositeLit:
			if id, ok := ast.Unparen(node.Type).(*ast.Ident); ok {
				switch id.Name {
				case "updateStore":
					got.store = true
				case "updateLogAppend":
					if len(node.Elts) != 0 {
						got.appends++
					}
				}
			}
		case *ast.FuncLit:
			got.carrierFunc = got.carrierFunc || hostEffectNamesCarrier(node.Type, carriers)
		}
		return true
	})
	return got
}

func hostEffectText(node ast.Node) string {
	return strings.Join(strings.Fields(admissionNodeText(node)), " ")
}

func hostEffectFirst(fn *ast.FuncDecl) string {
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return ""
	}
	return hostEffectText(fn.Body.List[0])
}

func hostEffectReserveCheck(fn *ast.FuncDecl, check string) bool {
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || hostEffectText(call.Fun) != "s.withUpdateReserve" || len(call.Args) != 4 || hostEffectText(call.Args[2]) != "false" {
		return false
	}
	callback, ok := call.Args[3].(*ast.FuncLit)
	if !ok || len(callback.Body.List) < 6 {
		return false
	}
	beforeEffect := []string{
		"total := seen.record.WorkingBytes",
		"size, present := seen.files[updateReserveWorkingName]",
		"want := total - returned",
		"if !present || returned > total || returned%r.block != 0 || want > size { return errUpdateReserveInvalid }",
		check,
	}
	for i, want := range beforeEffect {
		if hostEffectText(callback.Body.List[i]) != want {
			return false
		}
	}
	guard, ok := callback.Body.List[len(beforeEffect)].(*ast.IfStmt)
	return ok && guard.Init == nil && hostEffectText(guard.Cond) == "len(guard) != 0"
}

type hostEffectReview struct {
	classes     map[hostEffectName]hostEffectClass
	targets     map[string]hostEffectClass
	openEdges   map[hostEffectEdge]int
	proofCalls  map[hostEffectName]int
	appendCount int
	failures    []string
}

func (r *hostEffectReview) record(owner hostEffectName, tip string) {
	r.failures = append(r.failures, fmt.Sprintf("%s: %s", owner, tip))
}

func (r *hostEffectReview) checkBody(owner hostEffectName, body hostEffectBody) {
	const appendOwner = "appendUpdateProgress"
	if body.appends != 0 {
		if owner != (hostEffectName{"update_progress.go", appendOwner}) {
			r.record(owner, "nonempty updateLogAppend outside appendUpdateProgress")
		} else {
			r.appendCount = body.appends
		}
	}
	for _, ref := range body.refs {
		r.checkReference(owner, ref)
	}
}

func (r *hostEffectReview) checkReference(owner hostEffectName, ref hostEffectReference) {
	class, target := r.classes[owner], r.targets[ref.name]
	line := sourceFileSet.PositionFor(ref.pos, false).Line
	switch {
	case target == hostEffectInner && class != hostEffectInner && class != hostEffectRefused && class != hostEffectLimited:
		r.record(owner, fmt.Sprintf("line %d uses inner effect %s outside a closed function", line, ref.name))
	case (target == hostEffectLimited || target == hostEffectRefused) && class == hostEffectOpen:
		edge := hostEffectEdge{owner, ref.name}
		count, allowed := r.openEdges[edge]
		if !allowed || count != 0 || ref.call == nil {
			r.record(owner, fmt.Sprintf("unexpected open use of %s", ref.name))
		} else {
			r.openEdges[edge]++
		}
	case (target == hostEffectLimited || target == hostEffectRefused) && class == "":
		commandMember := owner == hostEffectCommandAssembly && hostEffectCommandMembers[ref.name]
		startingMember := owner == hostEffectStartingAssembly && ref.portMember
		if !commandMember && !startingMember {
			r.record(owner, fmt.Sprintf("unclassified use of %s", ref.name))
		}
	case ref.name == "heldByStartingHost" && class != hostEffectLimited && class != hostEffectRefused:
		r.record(owner, "heldByStartingHost outside a refusal")
	case hostEffectJournalWriters[ref.name]:
		r.checkJournalCall(owner, ref)
	case ref.name == "withUpdateProofAdmin":
		want, allowed := hostEffectProofCallers[owner]
		if !allowed || ref.call == nil || len(ref.call.Args) != 6 || hostEffectText(ref.call.Args[4]) != want || r.proofCalls[owner] != 0 {
			r.record(owner, "unexpected withUpdateProofAdmin creating argument or caller")
		}
		r.proofCalls[owner]++
	case ref.name == "updateStep" || ref.name == "reconcileUpdateRecord":
		r.record(owner, fmt.Sprintf("legacy journal writer %s used in product", ref.name))
	}
}

// A scope method hands over the one store it holds, and no copy of it.
var hostEffectScopedJournal = map[hostEffectName]bool{
	{"update_prefix_linux.go", "settleCommandOpening"}:             true,
	{"update_physical_read_linux.go", "observeCommandPhysical"}:    true,
	{"update_physical_read_linux.go", "readClosedUpdateDirection"}: true,
	{updateCandidateSourceFile, "migrateCommandCandidate"}:         true,
	{updateSwitchPortSourceFile, "proveCommandCandidate"}:          true,
}

func (r *hostEffectReview) checkJournalCall(owner hostEffectName, ref hostEffectReference) {
	if ref.call != nil && len(ref.call.Args) != 0 {
		last := hostEffectText(ref.call.Args[len(ref.call.Args)-1])
		scoped := last == "s.store" && hostEffectScopedJournal[owner]
		if last == "&s" || scoped || (last == "store" && hostEffectJournalWriters[owner.name]) {
			return
		}
	}
	r.record(owner, fmt.Sprintf("%s must receive the held journal store", ref.name))
}

func hostEffectViolations(sources map[string]string, extraOpen hostEffectName) []string {
	var parses sourceParses
	defer parses.close()
	files := make(map[string]*ast.File, len(sources))
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		file, err := parses.admissionReadOnlyParse(name, sources[name])
		if err != nil {
			return []string{fmt.Sprintf("%s: parse: %v", name, err)}
		}
		files[name] = file
	}
	carriers := hostEffectCarriers(files)
	wantCarriers := []string{"updateCommandScope", "updateCopySession", "updateDisposalSession", "updatePGDeparture", "updateReserveSession", "updateStore"}
	classes, checks, failures := hostEffectTables()
	if extraOpen.name != "" {
		classes[extraOpen] = hostEffectOpen
	}
	review := hostEffectReview{
		classes: classes, targets: map[string]hostEffectClass{},
		openEdges: map[hostEffectEdge]int{}, proofCalls: map[hostEffectName]int{}, failures: failures,
	}
	if got := slices.Sorted(maps.Keys(carriers)); !slices.Equal(got, wantCarriers) {
		review.failures = append(review.failures, fmt.Sprintf("store carriers = %v, want %v", got, wantCarriers))
	}
	for _, edge := range hostEffectOpenEdges {
		review.openEdges[edge] = 0
	}
	tracked := map[string]bool{
		"newUpdateStore": true, "heldByStartingHost": true, "withUpdateProofAdmin": true,
		"updateStep": true, "reconcileUpdateRecord": true,
	}
	maps.Copy(tracked, hostEffectJournalWriters)
	maps.Copy(tracked, hostEffectRecordWriters)
	// The installation volume gate traverses staging. The two cold syncs
	// touch the source. These lower effects have no store in their signature.
	effectsWithoutStore := map[hostEffectName]bool{
		{"update_budget_linux.go", "measureUpdateBudgetVolume"}: true,
		{"update_cold_linux.go", "syncUpdateCold"}:              true,
		{"update_cold_linux.go", "syncUpdateColdWith"}:          true,
	}
	for owner, class := range classes {
		if class != hostEffectOpen {
			tracked[owner.name] = true
			review.targets[owner.name] = class
		}
	}
	seen := map[hostEffectName]bool{}
	for fileName, file := range files {
		for _, node := range file.Decls {
			switch decl := node.(type) {
			case *ast.FuncDecl:
				owner := hostEffectName{fileName, decl.Name.Name}
				body := hostEffectBody{}
				if decl.Body != nil {
					portMembers := updateCommandAbortEntries("internal/localcell/"+fileName, "(*Cell)."+decl.Name.Name, decl)
					body = scanHostEffectBody(decl.Body, tracked, carriers, portMembers)
				}
				carries := hostEffectNamesCarrier(decl.Type, carriers) ||
					decl.Recv != nil && hostEffectNamesCarrier(decl.Recv, carriers)
				if carries || body.store || effectsWithoutStore[owner] {
					if classes[owner] == "" {
						review.record(owner, "missing starting-host effect class")
						continue
					}
					if seen[owner] {
						review.record(owner, "multiple functions share an effect class")
						continue
					}
					seen[owner] = true
				}
				if check, ok := checks[owner]; ok {
					switch {
					case owner.name == "shrinkUpdateReserve":
						if !hostEffectReserveCheck(decl, check.statement()) {
							review.record(owner, "reserve check must follow record validation and immediately precede the guard")
						}
					case hostEffectFirst(decl) != check.statement():
						review.record(owner, "first statement must be "+check.statement())
					}
				}
				if owner == hostEffectCommandAssembly && hostEffectFirst(decl) !=
					"if hold == nil || hold.starting || use == nil || missingUpdateColdHold(installation) || missingUpdateColdHold(host) { return errUpdateStoreScope }" {
					review.record(owner, "command assembly must refuse starting holds first")
				}
				review.checkBody(owner, body)
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				for _, raw := range decl.Specs {
					spec := raw.(*ast.ValueSpec)
					owner := hostEffectName{fileName, spec.Names[0].Name}
					body := scanHostEffectBody(spec, tracked, carriers, nil)
					if body.store || body.carrierFunc || spec.Type != nil && hostEffectNamesCarrier(spec.Type, carriers) {
						review.record(owner, "package variable carries the update store")
						continue
					}
					review.checkBody(owner, body)
				}
			}
		}
	}
	for name := range classes {
		if !seen[name] {
			review.record(name, "effect class without an inventoried function")
		}
	}
	for edge, count := range review.openEdges {
		if count == 0 {
			review.record(edge.caller, "missing open call of "+edge.callee)
		}
	}
	for name := range hostEffectProofCallers {
		if review.proofCalls[name] == 0 {
			review.record(name, "missing withUpdateProofAdmin call")
		}
	}
	if review.appendCount != 1 {
		review.record(hostEffectName{"update_progress.go", "appendUpdateProgress"}, "must have exactly one nonempty updateLogAppend")
	}
	slices.Sort(review.failures)
	return review.failures
}

func TestUpdateStartingHostEffectsContract(t *testing.T) {
	if failures := hostEffectViolations(admissionReadSources(t), hostEffectName{}); len(failures) != 0 {
		t.Fatalf("starting-host effects contract:\n%s", strings.Join(failures, "\n"))
	}
}

type hostEffectReversal struct {
	name, file, before, after, failure string
	extraOpen                          string
}

func TestUpdateStartingHostEffectsContractReversals(t *testing.T) {
	const stageCheck = `	if s.heldByStartingHost() {
		return nil, errUpdateStartingHost
	}
`
	const stageAdmission = `	if !s.checkReadUpdateStore(ctx) {
		return nil, errUpdateStageClaim
	}
`
	const holdOnly = `
func hostEffectHoldOnly(c *Cell, hold *UpdateHold) {
	_, _ = c.changeUpdateLog(context.Background(), hold, updateLog{}, updateLogClosure{}, updateLogAppend{}, nil)
}
`
	const otherProofCaller = `
func (s updateStore) hostEffectProofCaller(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation) error {
	return s.withUpdateProofAdmin(ctx, start, p, inc, true, nil)
}
`
	const measure = "\tvar current updateColdAdmission"
	const maintenance = "func (s updateStore) checkUpdateMaintenancePreparation(ctx context.Context, prep updatePreparation) error {\n"
	const legacyAppend = "\t_ = s.cell.updateStep(nil, \"\", nil)\n"
	const candidateLiteral = "\t_ = updateLogAppend{line: \"unexpected\"}\n"
	const callInner = "\t_, _ = s.store.readUpdateStageMembers(ctx, \"\", nil)\n"
	const saveInner = "\t_ = s.store.readUpdateStageMembers\n"
	const callSync = "\t_, _ = admission.witness.initial.syncUpdateCold(ctx, true)\n"
	const callVolumeGate = "\t_, _ = s.measureUpdateBudget(ctx, \"\", nil)\n"
	const callHostCheck = "\t_ = s.store.heldByStartingHost()\n"
	const openProgress = "\t_ = s.store.appendUpdateProgress(ctx, updateTxnEvent{}, \"\", \"\", nil, updateFenceAcknowledgment{})\n"
	rows := []hostEffectReversal{
		{name: "callback_carrier", file: "update_store.go", after: "\nfunc hostEffectCallback(_ func(*updateStore)) {}\n",
			failure: "update_store.go:hostEffectCallback: missing starting-host effect class"},
		{name: "new_carrier", file: "update_store.go", after: "\ntype hostEffectCarrier struct{ store *updateStore }\n",
			failure: "store carriers = [hostEffectCarrier updateCommandScope"},
		{name: "carrier_variable", file: "update_store.go", after: "\nvar hostEffectCarrierGlobal *updateStore\n",
			failure: "update_store.go:hostEffectCarrierGlobal: package variable carries the update store"},
		{name: "carrier_function_variable", file: "update_store.go", after: "\nvar hostEffectCarrierCallback = func(*updateStore) {}\n",
			failure: "update_store.go:hostEffectCarrierCallback: package variable carries the update store"},
		{name: "stale_class", file: "update_store.go", extraOpen: "hostEffectDeleted",
			failure: "update_store.go:hostEffectDeleted: effect class without an inventoried function"},
		{name: "shared_class", file: "update_store.go", after: "\nfunc (*updateCopySession) heldByStartingHost() {}\n",
			failure: "update_store.go:heldByStartingHost: multiple functions share an effect class"},
		{name: "removed_first_check", file: "update_claim.go", before: stageCheck + stageAdmission, after: stageAdmission,
			failure: "update_claim.go:readUpdateStageClaims: first statement must be"},
		{name: "moved_first_check", file: "update_claim.go", before: stageCheck + stageAdmission, after: stageAdmission + stageCheck,
			failure: "update_claim.go:readUpdateStageClaims: first statement must be"},
		{name: "migration_coordinator_check", file: "update_migrate_linux.go",
			before:  "\tif s.heldByStartingHost() {\n\t\treturn updateMigrationProofLogin{}, errUpdateStartingHost\n\t}\n",
			failure: "update_migrate_linux.go:runUpdateMigration: first statement must be"},
		{name: "command_switch_check", file: updateDiscardFile,
			before:  "\tif s.store.heldByStartingHost() {\n\t\treturn port.Switch{}, errUpdateStartingHost\n\t}\n",
			failure: updateDiscardFile + ":readCommandSwitch: first statement must be"},
		{name: "candidate_switch_check", file: updateSwitchPortSourceFile,
			before:  "\tif s.store.heldByStartingHost() {\n\t\treturn errUpdateStartingHost\n\t}\n",
			failure: updateSwitchPortSourceFile + ":proveCommandCandidate: first statement must be"},
		{name: "starting_abort_call", file: updateStartingHoldFile, before: "\t\treturn use(port.Recovery{",
			after:   "\t\t_ = scope.decideCommandAbort(ctx, port.Subject{}, nil)\n\t\treturn use(port.Recovery{",
			failure: updateStartingHoldFile + ":WithStartingUpdate: unclassified use of decideCommandAbort"},
		{name: "starting_abort_other_field", file: updateStartingHoldFile,
			before: "DecideAbort:         scope.decideCommandAbort", after: "DecideAbort:         scope.backOutCommandAbort",
			failure: updateStartingHoldFile + ":WithStartingUpdate: unclassified use of backOutCommandAbort"},
		{name: "progress_any_17_or_18", file: "update_progress.go",
			before:  "event.link.revision != 17 && event.link.revision != 18 && s.heldByStartingHost()",
			after:   "(event.link.revision != 17 || event.link.revision != 18) && s.heldByStartingHost()",
			failure: "update_progress.go:appendUpdateProgress: first statement must be"},
		{name: "progress_16", file: "update_progress.go",
			before:  "event.link.revision != 17 && event.link.revision != 18 && s.heldByStartingHost()",
			after:   "event.link.revision != 16 && event.link.revision != 18 && s.heldByStartingHost()",
			failure: "update_progress.go:appendUpdateProgress: first statement must be"},
		{name: "postgres_recovery", file: "update_postgres_linux.go",
			before: "gone == nil && s.heldByStartingHost()", after: "gone != nil && s.heldByStartingHost()",
			failure: "update_postgres_linux.go:runUpdatePostgres: first statement must be"},
		{name: "permit_recovery", file: "update_permit.go",
			before: "intent.Role != updatePGPermitRole(true) && s.heldByStartingHost()", after: "intent.Role != updatePGPermitRole(false) && s.heldByStartingHost()",
			failure: "update_permit.go:beginUpdatePermit: first statement must be"},
		{name: "final_sql", file: "update_sql_linux.go",
			before: "!final && s.heldByStartingHost()", after: "final && s.heldByStartingHost()",
			failure: "update_sql_linux.go:recordUpdateSQL: first statement must be"},
		{name: "reserve_total", file: "update_reserve_linux.go",
			before: "returned != total && s.heldByStartingHost()", after: "returned == total && s.heldByStartingHost()",
			failure: "update_reserve_linux.go:shrinkUpdateReserve: reserve check must follow record validation"},
		{name: "inner_call", file: "update_admit_cold_linux.go", before: measure, after: callInner + measure,
			failure: "uses inner effect readUpdateStageMembers outside a closed function"},
		{name: "inner_method_value", file: "update_admit_cold_linux.go", before: measure, after: saveInner + measure,
			failure: "uses inner effect readUpdateStageMembers outside a closed function"},
		{name: "cold_sync", file: "update_admit_cold_linux.go", before: measure, after: callSync + measure,
			failure: "uses inner effect syncUpdateCold outside a closed function"},
		{name: "staging_volume_walk", file: "update_admit_cold_linux.go", before: measure, after: callVolumeGate + measure,
			failure: "uses inner effect measureUpdateBudget outside a closed function"},
		{name: "open_helper_use", file: "update_admit_cold_linux.go", before: measure, after: callHostCheck + measure,
			failure: "update_admit_cold_linux.go:recheckCommandCold: heldByStartingHost outside a refusal"},
		{name: "open_extra_boundary", file: "update_admit_cold_linux.go", before: measure, after: openProgress + measure,
			failure: "update_admit_cold_linux.go:recheckCommandCold: unexpected open use of appendUpdateProgress"},
		{name: "proof_creating_caller", file: "update_prole_linux.go", after: otherProofCaller, extraOpen: "hostEffectProofCaller",
			failure: "update_prole_linux.go:hostEffectProofCaller: unexpected withUpdateProofAdmin creating argument or caller"},
		{name: "hold_only_writer", file: "update_log.go", after: holdOnly,
			failure: "update_log.go:hostEffectHoldOnly: missing starting-host effect class"},
		{name: "hold_only_nil_store", file: "update_log.go", after: holdOnly, extraOpen: "hostEffectHoldOnly",
			failure: "update_log.go:hostEffectHoldOnly: changeUpdateLog must receive the held journal store"},
		{name: "extra_append", file: "update_log.go", before: maintenance, after: maintenance + candidateLiteral,
			failure: "update_log.go:checkUpdateMaintenancePreparation: nonempty updateLogAppend outside appendUpdateProgress"},
		{name: "old_step_writer", file: "update_log.go", before: maintenance, after: maintenance + legacyAppend,
			failure: "update_log.go:checkUpdateMaintenancePreparation: legacy journal writer updateStep used in product"},
	}
	sources := admissionReadSources(t)
	for _, eol := range []struct{ name, value string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(eol.name, func(t *testing.T) {
			clean := maps.Clone(sources)
			for name, text := range clean {
				lf := strings.ReplaceAll(text, "\r\n", "\n")
				clean[name] = strings.ReplaceAll(lf, "\n", eol.value)
			}
			if failures := hostEffectViolations(clean, hostEffectName{}); len(failures) != 0 {
				t.Fatalf("unmodified %s sources:\n%s", eol.name, strings.Join(failures, "\n"))
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					edit := maps.Clone(clean)
					before := strings.ReplaceAll(row.before, "\n", eol.value)
					after := strings.ReplaceAll(row.after, "\n", eol.value)
					if before == "" {
						edit[row.file] += after
					} else {
						if strings.Count(edit[row.file], before) != 1 {
							t.Fatal("reversal must match one source site")
						}
						edit[row.file] = strings.Replace(edit[row.file], before, after, 1)
					}
					failures := hostEffectViolations(edit, hostEffectName{row.file, row.extraOpen})
					if len(failures) != 1 || !strings.Contains(failures[0], row.failure) {
						t.Fatalf("wanted one failure containing %q, got %v", row.failure, failures)
					}
				})
			}
		})
	}
}
