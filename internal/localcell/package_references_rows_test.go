package localcell

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Anchors the rows share; each matches its file exactly once.
const (
	referencesAtRecover  = "func (c *Cell) recoverPostgresRecord("
	referencesAtProgress = "// journalProgress contains only"
	referencesAtPending  = "func (c *Cell) sweepPostgresPending() {"
	referencesAtImports  = "import (\n"
	referencesAtVersion  = "\tif version, err := readRegular(ctx, openPostgresReader, func(info os.FileInfo) bool { return info.Size() <= 64 }, c.path(\"pg\", \"PG_VERSION\"), errCheckpointSource"
	referencesAtJournal  = "\tf, err := openRegularWriter(ctx, path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600, irregular, errors.New(\"cannot open local cell journal\"))\n\tif err != nil {\n\t\treturn err\n\t}\n"
	referencesAtTail     = "\tf, err := openRegularWriter(ctx, c.path(\"journal\", \"operations.jsonl\"), os.O_WRONLY, 0, torn, torn)\n"
	referencesAtVars     = "var (\n"
	referencesAtIdentity = "func processIdentity("
	referencesAtVerify   = "func verifyCheckpointDocuments(ctx context.Context, budget *checkpointRetryBudget, ops checkpointOperations, dir, id string) (checkpointWitness, checkpointInventory, error) {\n"
	referencesAtManifest = "\tif err := c.reinstallBoundary(\"operation_manifest\"); err != nil {\n\t\treturn err\n\t}\n"
	referencesAtDrill    = "\tdefer func() { _ = drill.Close() }()\n"
	referencesAtControl  = "func startServiceControlServer("
	referencesAtSystemd  = "func systemdTool(name string) string {"
	referencesAtInspect  = "\tresult := Inspection{Processes: map[string]ProcessState{}}\n"
	referencesAtRemoval  = "func (c *Cell) finishRemoval("
	referencesAtRemove   = "\tif err := os.Remove(c.path(\"manifest.json\")); err != nil {\n"
	referencesUseRemove  = "\tif zzRemove != nil {\n\t\t_ = zzRemove(c.path(\"pg\"))\n\t}\n"
)

// packageReferencesRows edit the sources in memory: each edit is a file, a
// mode, an anchor and a text. Modes: before, after or replace the anchor;
// "append" ends the file with the text; "+" adds the file, "=" copies the
// anchor's file, "-" drops it; "guard" adds a guarded name and "dir" a
// directory entry. A row names every key it reports.
var packageReferencesRows = []struct {
	name  string
	edits [][4]string
	keys  []string
}{
	{"update_operation_setter_value", [][4]string{{"process_linux.go", "append", "", "\nvar updateContextProbe = WithUpdateOperation\n"}},
		[]string{"ref:process_linux.go:updateContextProbe:WithUpdateOperation"}},
	{"update_operation_setter_call", [][4]string{{"process_linux.go", "append", "", "\nfunc updateContextProbe() { _ = WithUpdateOperation(nil, nil) }\n"}},
		[]string{"ref:process_linux.go:updateContextProbe:WithUpdateOperation"}},
	{"update_pg_departure_saved_method", [][4]string{{"process_linux.go", "append", "", "\nvar savePGDirection = (updateStore).checkUpdatePGDeparture\n"}},
		[]string{"ref:process_linux.go:savePGDirection:(updateStore).checkUpdatePGDeparture"}},
	{"update_pg_active_departure_saved_method", [][4]string{{"process_linux.go", "append", "", "\nvar savePGDeparture = (updateStore).departUpdatePostgres\n"}},
		[]string{"ref:process_linux.go:savePGDeparture:(updateStore).departUpdatePostgres"}},
	{"update_pg_departure_other_stop_owner", [][4]string{{"update_pgdepart_linux.go", "append", "", "\nvar misplacedPGStop = (updateStore).stopUpdatePostgres\n"}},
		[]string{"ref:update_pgdepart_linux.go:misplacedPGStop:(updateStore).stopUpdatePostgres"}},
	{"update_pg_departure_saved_final_check", [][4]string{{"update_pgdepart_linux.go", "append", "", "\nvar savedPGFinal = (updatePGDeparture).checkUpdatePGDepartureFinal\n"}},
		[]string{"ref:update_pgdepart_linux.go:savedPGFinal:(updatePGDeparture).checkUpdatePGDepartureFinal"}},
	{"update_pg_departure_other_settlement_owner", [][4]string{{"update_pgdepart_linux.go", "append", "", "\nvar misplacedPGSettlement = (updateStore).syncUpdateDisposalRecord\n"}},
		[]string{"ref:update_pgdepart_linux.go:misplacedPGSettlement:(updateStore).syncUpdateDisposalRecord"}},
	{"update_pg_departure_other_publication_owner", [][4]string{{"update_pgdepart_linux.go", "append", "", "\nfunc misplacedPGPublication(h *UpdateHold) bool { return h.PublicationUnproved() }\n"}},
		[]string{"ref:update_pgdepart_linux.go:misplacedPGPublication:(*UpdateHold).PublicationUnproved"}},
	{"update_pg_departure_shipped_selector", [][4]string{{"process_linux.go", "append", "", "\nvar shippedPGSelection = updateTxnSelect\n"}},
		[]string{"ref:process_linux.go:shippedPGSelection:updateTxnSelect"}},
	{"update_migration_attempt_saved_method", [][4]string{{"update_exit_linux.go", "append", "", "\nvar savedMigrationAttempt = (updateStore).runUpdateMigrationAttempt\n"}},
		[]string{"ref:update_exit_linux.go:savedMigrationAttempt:" + updateMigrationAttemptOwner}},
	{"update_migration_join_saved_method", [][4]string{{"update_exit_linux.go", "append", "", "\nvar savedMigrationJoin = (updateStore).runUpdateMigration\n"}},
		[]string{"ref:update_exit_linux.go:savedMigrationJoin:" + updateMigrationJoinOwner}},
	{"update_migration_measurement_other_owner", [][4]string{{updateMigrationAttemptFile, "append", "", "\nvar misplacedMigrationMeasure = update.MeasureMigration\n"}},
		[]string{"ref:" + updateMigrationAttemptFile + ":misplacedMigrationMeasure:" + updateNextImport + ".MeasureMigration"}},
	{"update_migration_evidence_other_owner", [][4]string{{updateMigrationAttemptFile, "append", "", "\nvar misplacedMigrationEvidence = update.MigratedProgress\n"}},
		[]string{"ref:" + updateMigrationAttemptFile + ":misplacedMigrationEvidence:" + updateNextImport + ".MigratedProgress"}},
	{"update_migration_departure_other_producer", [][4]string{{updateMigrationAttemptFile, "append", "", "\nvar misplacedMigrationProof = update.MigrationFirstAttemptDeparted\n"}},
		[]string{"ref:" + updateMigrationAttemptFile + ":misplacedMigrationProof:" + updateNextImport + ".MigrationFirstAttemptDeparted"}},
	{"update_migration_departure_second_producer", [][4]string{{updateMigrationAttemptFile, "before", "\treturn attempt, update.MigrationFirstAttemptDeparted, nil\n", "\t_ = update.MigrationFirstAttemptDeparted\n"}},
		[]string{"ref:" + updateMigrationAttemptFile + ":" + updateMigrationDepartureOwner + ":" + updateNextImport + ".MigrationFirstAttemptDeparted"}},
	{"command_entry_method_expression", [][4]string{{"process_linux.go", "append", "", "\nvar commandProbe = (*Cell).WithCommandUpdate\n"}},
		[]string{"ref:process_linux.go:commandProbe:(*Cell).WithCommandUpdate"}},
	{"starting_entry_method_expression", [][4]string{{"process_linux.go", "append", "", "\nvar startUpdateProbe = (*Cell).WithStartingUpdate\n"}},
		[]string{"ref:process_linux.go:startUpdateProbe:(*Cell).WithStartingUpdate"}},
	{"opening_normalization_ordinary_reference", [][4]string{{"process_linux.go", "append", "", "\nvar openUpdateProbe = (*updateCommandScope).normalizeCommandOpening\n"}},
		[]string{"ref:process_linux.go:openUpdateProbe:(*updateCommandScope).normalizeCommandOpening"}},
	{"command_switch_ordinary_reference", [][4]string{{"process_linux.go", "append", "", "\nvar switchProbe = (*updateCommandScope).readCommandSwitch\n"}},
		[]string{"ref:process_linux.go:switchProbe:(*updateCommandScope).readCommandSwitch"}},
	{"command_scope_escape", [][4]string{{"process_linux.go", "append", "", "\nvar commandScopeProbe = (*updateCommandScope).withCommandRead\n"}},
		[]string{"ref:process_linux.go:commandScopeProbe:(*updateCommandScope).withCommandRead"}},
	{"command_copy_start_escape", [][4]string{{"process_linux.go", "append", "", "\nvar copyStartProbe = (*updateCommandScope).startCommandCopy\n"}},
		[]string{"ref:process_linux.go:copyStartProbe:(*updateCommandScope).startCommandCopy"}},
	{"command_cold_copy_escape", [][4]string{{"process_linux.go", "append", "", "\nvar coldCopyProbe = (*updateCommandScope).copyCommandCold\n"}},
		[]string{"ref:process_linux.go:coldCopyProbe:(*updateCommandScope).copyCommandCold"}},
	{"command_candidate_start_escape", [][4]string{{"process_linux.go", "append", "", "\nvar candidateStartProbe = (*updateCommandScope).startCommandCandidate\n"}},
		[]string{"ref:process_linux.go:candidateStartProbe:(*updateCommandScope).startCommandCandidate"}},
	{"command_candidate_migration_escape", [][4]string{{"process_linux.go", "append", "", "\nvar candidateMigrationProbe = (*updateCommandScope).migrateCommandCandidate\n"}},
		[]string{"ref:process_linux.go:candidateMigrationProbe:(*updateCommandScope).migrateCommandCandidate"}},
	{"command_copy_progress_escape", [][4]string{{"update_copy_port_linux.go", "append", "", "\nvar copyProgressProbe = update.CopyProgress\n"}},
		[]string{"ref:update_copy_port_linux.go:copyProgressProbe:" + updateNextImport + ".CopyProgress"}},
	{"command_cold_unit_reader_escape", [][4]string{{"process_linux.go", "append", "", "\nvar commandUnitProbe = (*systemdUserAdapter).ownedUnit\n"}},
		[]string{"ref:process_linux.go:commandUnitProbe:(*systemdUserAdapter).ownedUnit"}},
	{"budget_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetExtraOwner = measureUpdateCopy\n"}},
		[]string{"ref:update_budget_linux.go:budgetExtraOwner:measureUpdateCopy"}},
	{"budget_preparation_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetPrepOwner = (updateStore).updatePreparationRecordBytes\n"}},
		[]string{"ref:update_budget_linux.go:budgetPrepOwner:(updateStore).updatePreparationRecordBytes"}},
	{"budget_check_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetCheckOwner = update.CheckBudget\n"}},
		[]string{"ref:update_budget_linux.go:budgetCheckOwner:github.com/witwave-ai/witself/internal/localcell/update.CheckBudget"}},
	{"budget_layout_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetLayoutOwner = update.ReserveAllocation\n"}},
		[]string{"ref:update_budget_linux.go:budgetLayoutOwner:github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation"}},
	{"budget_hold_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetHoldOwner = (*UpdateHold).PublicationUnproved\n"}},
		[]string{"ref:update_budget_linux.go:budgetHoldOwner:(*UpdateHold).PublicationUnproved"}},
	{"budget_funded_starts_extra_owner", [][4]string{{"update_budget_linux.go", "append", "", "\nvar budgetStartsOwner = update.FundedRecoveryStarts\n"}},
		[]string{"ref:update_budget_linux.go:budgetStartsOwner:github.com/witwave-ai/witself/internal/localcell/update.FundedRecoveryStarts"}},
	{"budget_unlisted_file", [][4]string{{"zz_update_budget_linux.go", "+", "", "package localcell\nvar savedBudgetMeasure = (*updateCommandScope).measureUpdateBudget\n"}},
		[]string{"file:zz_update_budget_linux.go", "ref:zz_update_budget_linux.go:savedBudgetMeasure:(*updateCommandScope).measureUpdateBudget"}},
	{"budget_approval_unlisted_file", [][4]string{{"zz_update_budget_approval_linux.go", "+", "", "package localcell\nvar savedBudgetApproval = (*updateCommandScope).approveUpdateBudget\n"}},
		[]string{"file:zz_update_budget_approval_linux.go", "ref:zz_update_budget_approval_linux.go:savedBudgetApproval:(*updateCommandScope).approveUpdateBudget"}},
	{"budget_estimate_unlisted_file", [][4]string{{"zz_update_budget_layout_linux.go", "+", "", "package localcell\nvar savedBudgetEstimate = (updateStore).estimateUpdatePreparationRecordBytes\n"}},
		[]string{"file:zz_update_budget_layout_linux.go", "ref:zz_update_budget_layout_linux.go:savedBudgetEstimate:(updateStore).estimateUpdatePreparationRecordBytes"}},
	{"budget_extra_import", [][4]string{{"update_budget_linux.go", "after", "import (\n", "\t_ \"container/list\"\n"}},
		[]string{"import:update_budget_linux.go:container/list"}},
	{"command_store_bind_escape", [][4]string{{"process_linux.go", "append", "", "\nvar commandBindProbe = (updateStore).underUpdateColdSource\n"}},
		[]string{"ref:process_linux.go:commandBindProbe:(updateStore).underUpdateColdSource"}},
	{"command_capacity_read_escape", [][4]string{{"process_linux.go", "append", "", "\nvar commandCapacityProbe = observeUpdateCapacityVolume\n"}},
		[]string{"ref:process_linux.go:commandCapacityProbe:observeUpdateCapacityVolume"}},
	{"update_next_ordinary_reference", [][4]string{{"update_selector.go", "append", "", "\nfunc ordinaryNext() { _ = update.NextUpdateStep }\n"}},
		[]string{"ref:update_selector.go:ordinaryNext:github.com/witwave-ai/witself/internal/localcell/update.NextUpdateStep"}},
	{"update_private_pg_origin_saved_method", [][4]string{{"update_store.go", "append", "", "\nvar savedPrivatePGOrigin = (updateStore).updatePrivatePGOrigin\n"}},
		[]string{"ref:update_store.go:savedPrivatePGOrigin:" + updatePrivatePGOriginOwner}},
	{"update_private_pg_launched_here_saved_method", [][4]string{{"update_store.go", "append", "", "\nvar savedPrivatePGLaunch = (updateStore).updatePrivatePGLaunchedHere\n"}},
		[]string{"ref:update_store.go:savedPrivatePGLaunch:" + updatePrivatePGLaunchOwner}},
	{"update_private_pg_origin_pidfd_info_omitted", [][4]string{{updatePrivatePGOriginFile, "replace", `info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(fd), 10))`, "info, err := []byte(nil), error(nil)"}},
		[]string{"ref:" + updatePrivatePGOriginFile + ":" + updatePrivatePGOriginOwner + ":os.ReadFile"}},
	{"update_evidence_ordinary_reference", [][4]string{{"update_evidence.go", "append", "", "\nvar ordinaryEvidence = (updateStore).readUpdateEvidence\n"}},
		[]string{"ref:update_evidence.go:ordinaryEvidence:(updateStore).readUpdateEvidence"}},
	{"update_progress_direct_pair_check", [][4]string{{"update_progress.go", "before", "\tseen.progress.tail = updateTxnCleanTail", "\t_ = hold.RevalidatePair\n"}},
		[]string{"ref:update_progress.go:(*Cell).settleUpdateProgress:(*UpdateHold).RevalidatePair"}},
	{"update_progress_other_publication_owner", [][4]string{{"update_progress.go", "append", "", "\nfunc updateProgressPublicationElsewhere() { _ = (*UpdateHold).PublicationUnproved }\n"}},
		[]string{"ref:update_progress.go:updateProgressPublicationElsewhere:(*UpdateHold).PublicationUnproved"}},
	{"update_abort_other_withdrawal_owner", [][4]string{{"update_abort_linux.go", "append", "", "\nfunc withdrawPublicationElsewhere(h *UpdateHold) { h.withdrawUpdatePublication() }\n"}},
		[]string{"ref:update_abort_linux.go:withdrawPublicationElsewhere:(*UpdateHold).withdrawUpdatePublication"}},
	{"update_evidence_status_settlement", [][4]string{{"update_evidence.go", "append", "", "\nvar unheldSettlement = (*Cell).settleUpdateProgress\n"}},
		[]string{"ref:update_evidence.go:unheldSettlement:(*Cell).settleUpdateProgress"}},
	{"update_binding_ordinary_reference", [][4]string{{"update_selector.go", "append", "", "\nfunc ordinaryBinding() { _ = update.BindingCommitment }\n"}},
		[]string{"ref:update_selector.go:ordinaryBinding:github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment"}},
	{"update_switch_binding_ordinary_reference", [][4]string{{"update_selector.go", "append", "", "\nvar ordinarySwitchBinding = updateTxnSwitchBinding\n"}},
		[]string{"ref:update_selector.go:ordinarySwitchBinding:updateTxnSwitchBinding"}},
	{"update_health_programs_builder_bypass", [][4]string{{updateHealthFile, "replace", "update.ProgramsProgress(server.Attempt, worker.Attempt)", "string(\"\"), []byte(nil), error(nil)"}},
		[]string{"ref:update_health_linux.go:" + updateHealthOwner + ":" + updateNextImport + ".ProgramsProgress"}},
	{"update_health_evidence_builder_bypass", [][4]string{{updateHealthFile, "replace", "return update.HealthProgress(update.Digest(raw), live)", "_ = raw\n\treturn \"\", nil, nil"}},
		[]string{"ref:update_health_linux.go:updateHealthProgress:" + updateNextImport + ".HealthProgress"}},
	{"update_health_binding_builder_bypass", [][4]string{{updateHealthFile, "replace", "return updateTxnSwitchBinding(plan.updatePlanIntent(prep), scan), nil", "_ = scan\n\treturn update.Binding{}, nil"}},
		[]string{"ref:update_health_linux.go:(updateStore).readUpdateHealthBinding:updateTxnSwitchBinding"}},
	{"update_switch_port_binding_bypass", [][4]string{{updateSwitchPortSourceFile, "replace", "round.Binding = update.BindingCommitment(binding)", "round.Binding = \"\""}},
		[]string{"ref:" + updateSwitchPortSourceFile + ":(*updateCommandScope).completeCommandSwitchRound:" + updateNextImport + ".BindingCommitment"}},
	{"update_switch_port_cold_wrong_owner", [][4]string{{updateSwitchPortSourceFile, "append", "", "\nvar misplacedColdCheck = (updateStore).checkUpdateColdBeforeSwitch\n"}},
		[]string{"ref:" + updateSwitchPortSourceFile + ":misplacedColdCheck:(updateStore).checkUpdateColdBeforeSwitch"}},
	{"update_switch_port_publication_reread_wrong_owner", [][4]string{{updateHealthFile, "append", "", "\nvar misplacedHealthReading = (updateStore).readUpdateHealthProgress\n"}},
		[]string{"ref:" + updateHealthFile + ":misplacedHealthReading:(updateStore).readUpdateHealthProgress"}},
	{"update_switch_port_prove_wrong_owner", [][4]string{{updateSwitchPortSourceFile, "append", "", "\nvar misplacedProof = (*updateCommandScope).proveCommandCandidate\n"}},
		[]string{"ref:" + updateSwitchPortSourceFile + ":misplacedProof:(*updateCommandScope).proveCommandCandidate"}},
	{"update_switch_port_gate_value_wrong_owner", [][4]string{{updateHealthFile, "append", "", "\nvar misplacedRound = newUpdateSwitchRound\n"}},
		[]string{"ref:" + updateHealthFile + ":misplacedRound:newUpdateSwitchRound"}},
	{"update_switch_port_shared_append_wrong_owner", [][4]string{{updateSwitchPortSourceFile, "append", "", "\nvar misplacedSwitchAppend = (*updateCommandScope).appendCommandSwitchCommit\n"}},
		[]string{"ref:" + updateSwitchPortSourceFile + ":misplacedSwitchAppend:(*updateCommandScope).appendCommandSwitchCommit"}},
	{"update_health_saved_grant_method", [][4]string{{updateHealthFile, "append", "", "\nvar savedProofGrant = (updateLaunchedProcess).sendUpdateProofGrant\n"}},
		[]string{"ref:update_health_linux.go:savedProofGrant:(updateLaunchedProcess).sendUpdateProofGrant"}},
	{"update_progress_writer_validator_bypass", [][4]string{{"update_progress.go", "replace", "validateUpdateProgressProof(envelope, event, int(revision), seen.preparation.StopEpoch)", "(updateProgressEvidence{}), true"}},
		[]string{"ref:update_progress.go:(updateStore).appendUpdateProgress:validateUpdateProgressProof"}},
	{"update_progress_orphan_validator_bypass", [][4]string{{"update_progress.go", "replace", "if _, ok := validateUpdateProgressProof(proof, proofScope, i+1, prep.StopEpoch);", "if _, ok := (updateProgressEvidence{}), true;"}},
		[]string{"ref:update_progress.go:(*Cell).observeUpdateProgressPrefix:validateUpdateProgressProof"}},
	{"update_progress_record_validator_bypass", [][4]string{{"update_progress.go", "replace", "evidence, proofOK := validateUpdateProgressProof(proof, proofScope, i+1, prep.StopEpoch)", "evidence, proofOK := updateProgressEvidence{}, true"}},
		[]string{"ref:update_progress.go:(*Cell).observeUpdateProgressPrefix:validateUpdateProgressProof"}},
	{"update_progress_shared_decoder_bypass", [][4]string{{"update_progress.go", "replace", "update.DecodeProgressEvidence(number, proof.Kind, proof.Body)", "(updateProgressEvidence{}).ProgressEvidence, true"}},
		[]string{"ref:update_progress.go:validateUpdateProgressProof:github.com/witwave-ai/witself/internal/localcell/update.DecodeProgressEvidence"}},
	{"update_continuation_shipped_reference", [][4]string{{"process_linux.go", "append", "", "\nvar ordinaryContinuation = (updateStore).continueUpdateProgress\n"}},
		[]string{"ref:process_linux.go:ordinaryContinuation:(updateStore).continueUpdateProgress"}},
	{"update_landing_shipped_reference", [][4]string{{"process_linux.go", "append", "", "\nvar ordinaryLanding = (updateStore).landUpdateOperation\n"}},
		[]string{"ref:process_linux.go:ordinaryLanding:" + updateLandStepOwner}},
	{"update_landing_constructed_target", [][4]string{{updateLandStepFile, "replace", "selection.journal.rows.target.binding", "update.BindingCommitment(binding)"}},
		[]string{"ref:" + updateLandStepFile + ":" + updateLandStepOwner + ":github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment"}},
	{"update_continuation_second_writer", [][4]string{{"update_event_linux.go", "append", "", "\nfunc (s updateStore) secondContinuation(ctx context.Context) error {\n\treturn s.appendUpdateProgress(ctx, updateTxnEvent{}, \"\", \"\", nil, updateFenceAcknowledgment{})\n}\n"}},
		[]string{"ref:update_event_linux.go:(updateStore).secondContinuation:(updateStore).appendUpdateProgress"}},
	{"update_continuation_direct_proof_write", [][4]string{{"update_event_linux.go", "append", "", "\nfunc (s updateStore) writeProgressProof(ctx context.Context, path string, proof []byte) error {\n\treturn s.writeUpdateStoreRecord(ctx, path, nil, proof)\n}\n"}},
		[]string{"ref:update_event_linux.go:(updateStore).writeProgressProof:(updateStore).writeUpdateStoreRecord"}},
	{"update_continuation_commit_builder_escape", [][4]string{{"update_selector.go", "append", "", "\nvar ordinaryCommitBody = update.CommitProgress\n"}},
		[]string{"ref:update_selector.go:ordinaryCommitBody:github.com/witwave-ai/witself/internal/localcell/update.CommitProgress"}},
	{"update_continuation_landing_builder_escape", [][4]string{{"update_selector.go", "append", "", "\nvar ordinaryLandingBody = update.LandedProgress\n"}},
		[]string{"ref:update_selector.go:ordinaryLandingBody:github.com/witwave-ai/witself/internal/localcell/update.LandedProgress"}},
	{"update_continuation_ticket_reader_escape", [][4]string{{"update_event_linux.go", "append", "", "\nvar ordinaryTicketReader = update.ReadMoveTicket\n"}},
		[]string{"ref:update_event_linux.go:ordinaryTicketReader:github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket"}},
	{"update_physical_ticket_reader_escape", [][4]string{{"update_ticket_linux.go", "append", "", "\nvar ordinaryTicketReader = update.ReadMoveTicket\n"}},
		[]string{"ref:update_ticket_linux.go:ordinaryTicketReader:github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket"}},
	{"update_custody_ordinary_reference", [][4]string{{"update_selector.go", "append", "", "\nfunc ordinaryCustody() { _ = update.CustodyIdentifier }\n"}},
		[]string{"ref:update_selector.go:ordinaryCustody:github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier"}},
	{"update_set_ordinary_reference", [][4]string{{"update_record.go", "append", "", "\nfunc ordinarySet() { _ = update.ValidSet }\n"}},
		[]string{"ref:update_record.go:ordinarySet:github.com/witwave-ai/witself/internal/localcell/update.ValidSet"}},
	{"update_sql_catalog_wrong_owner", [][4]string{{"update_sql_linux.go", "append", "", "\nfunc misplacedCatalog() { _, _, _, _, _ = store.VerifySyncPrincipalCatalog, installerOwnerCatalogSQL, installerMigratorCatalogSQL, installerStartupGrantsSQL, installerStartupAccessGrantSQL }\n"}},
		[]string{"ref:update_sql_linux.go:misplacedCatalog:github.com/witwave-ai/witself/internal/store.VerifySyncPrincipalCatalog",
			"ref:update_sql_linux.go:misplacedCatalog:installerOwnerCatalogSQL", "ref:update_sql_linux.go:misplacedCatalog:installerMigratorCatalogSQL",
			"ref:update_sql_linux.go:misplacedCatalog:installerStartupGrantsSQL", "ref:update_sql_linux.go:misplacedCatalog:installerStartupAccessGrantSQL"}},
	{"update_barrier_boot_reader_swap", [][4]string{{"update_barrier.go", "replace", "openRegularBy(ctx, openUpdateColdReader, ", "openRegularBy(ctx, openPrivateReader, "}},
		[]string{"ref:update_barrier.go:(*Cell).readUpdateBarrierBoot:openPrivateReader"}},
	{"update_open_log_unlisted_caller", [][4]string{{"update_log.go", "append", "", "\nvar openLogOutsideAdmission = (*updateStore).openUpdateLog\n"}},
		[]string{"ref:update_log.go:openLogOutsideAdmission:(*updateStore).openUpdateLog"}},
	{"update_open_log_unlisted_writer", [][4]string{{"update_log.go", "append", "", "\nvar openLogSecondWriter = writeUpdateOpenBytes\n"}},
		[]string{"ref:update_log.go:openLogSecondWriter:(*os.File).Write"}},
	{"update_open_log_hash_omitted", [][4]string{{"update_log.go", "replace", "_, _ = settled.prefix.Write(line)", ""}},
		[]string{"ref:update_log.go:(*updateStore).openUpdateLog:(*os.File).Write"}},
	{"update_open_log_directory_sync_omitted", [][4]string{{"update_log.go", "replace", "!checkJournalName(written) ||\n\t\tsyncUpdateJournalDirectory(c.path(\"journal\")) != nil", "!checkJournalName(written)"}},
		[]string{"ref:update_log.go:(*updateStore).openUpdateLog:syncDirectory"}},
	{"update_open_log_legacy_opener", [][4]string{{"update_log.go", "append", "", "\nvar openLogLegacyOpener = (*Cell).appendUpdateJournalEntry\n"}},
		[]string{"ref:update_log.go:openLogLegacyOpener:(*Cell).appendUpdateJournalEntry"}},
	{"update_open_log_legacy_record", [][4]string{{"update_log.go", "append", "", "\nvar openLogLegacyRecord = (*Cell).writeUpdateRecord\n"}},
		[]string{"ref:update_log.go:openLogLegacyRecord:(*Cell).writeUpdateRecord"}},
	{"update_open_log_legacy_record_path", [][4]string{{"update_log.go", "append", "", "\nvar openLogLegacyRecordPath = (*Cell).updateRecordPath\n"}},
		[]string{"ref:update_log.go:openLogLegacyRecordPath:(*Cell).updateRecordPath"}},
	{"update_open_log_legacy_intent_path", [][4]string{{"update_log.go", "append", "", "\nvar openLogLegacyIntentPath = (*Cell).updateIntentPath\n"}},
		[]string{"ref:update_log.go:openLogLegacyIntentPath:(*Cell).updateIntentPath"}},
	{"update_open_log_legacy_derived", [][4]string{{"update_log.go", "append", "", "\nvar openLogLegacyDerived = updateStore.writeUpdateDerived\n"}},
		[]string{"ref:update_log.go:openLogLegacyDerived:(updateStore).writeUpdateDerived"}},
	{"update_process_pidfd_lookup", [][4]string{{"update_process_linux.go", "after", "p.PID = cmd.Process.Pid\n", "\t_, _ = unix.PidfdOpen(p.PID, 0)\n"}},
		[]string{"ref:update_process_linux.go:launchUpdateProcess:golang.org/x/sys/unix.PidfdOpen"}},
	{"update_process_pidfd_signal_outside_exit", [][4]string{{"update_process_linux.go", "append", "", "\nvar signalWithoutDepartureProof = unix.PidfdSendSignal\n"}},
		[]string{"ref:update_process_linux.go:signalWithoutDepartureProof:golang.org/x/sys/unix.PidfdSendSignal"}},
	{"update_pg_stop_second_signal", [][4]string{{"update_pgstop_linux.go", "append", "", "\nvar secondStopSignal = unix.PidfdSendSignal\n"}},
		[]string{"ref:update_pgstop_linux.go:secondStopSignal:golang.org/x/sys/unix.PidfdSendSignal"}},
	{"update_pg_stop_raw_pid", [][4]string{{"update_pgstop_linux.go", "append", "", "\nvar signalRawPID = unix.Kill\n"}},
		[]string{"ref:update_pgstop_linux.go:signalRawPID:golang.org/x/sys/unix.Kill"}},
	{"update_pg_stop_second_wait", [][4]string{{"update_pgstop_linux.go", "append", "", "\nvar secondStopWait = unix.Ppoll\n"}},
		[]string{"ref:update_pgstop_linux.go:secondStopWait:golang.org/x/sys/unix.Ppoll"}},
	{"update_pg_stop_path_removal", [][4]string{{"update_pgstop_linux.go", "append", "", "\nvar removeStopPath = os.Remove\n"}},
		[]string{"ref:update_pgstop_linux.go:removeStopPath:os.Remove"}},
	{"update_process_pidfd_info_omitted", [][4]string{{"update_process_linux.go", "replace", `info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(fd), 10))`, "var info []byte\n\t\tvar err error"}},
		[]string{"ref:update_process_linux.go:(updateLaunchedProcess).verifyUpdateProofPeer:os.ReadFile"}},
	{"update_process_endpoint_alias", [][4]string{{"update_process_linux.go", "append", "", "\nvar endpointOutsideVerifier = (*probe.UpdateLink).VerifyEndpoint\n"}},
		[]string{"ref:update_process_linux.go:endpointOutsideVerifier:(*" + updateProbeImport + ".UpdateLink).VerifyEndpoint",
			"ref:update_process_linux.go:endpointOutsideVerifier:" + updateProbeImport + ".UpdateLink"}},
	{"update_process_log_outside_launch", [][4]string{{"update_process_linux.go", "append", "", "\nvar logOutsideLaunch = openUpdateProcessLog\n"}},
		[]string{"ref:update_process_linux.go:logOutsideLaunch:openUpdateProcessLog"}},
	{"update_process_helper_outside_dispatch", [][4]string{{"update_process_linux.go", "append", "", "\nvar runOutsideDispatch = runUpdateProcessHelper\n"}},
		[]string{"ref:update_process_linux.go:runOutsideDispatch:runUpdateProcessHelper"}},
	{"update_migration_grant_extra_reference", [][4]string{{"update_process_linux.go", "before", "\treturn line.SendMigrationGrant(ctx, grant, order,", "\t_ = line.SendMigrationGrant\n"}},
		[]string{"ref:update_process_linux.go:" + updateMigrationSender + ":(*" + updateProbeImport + ".UpdateLink).SendMigrationGrant"}},
	{"update_migration_grant_saved_method", [][4]string{{"update_process_linux.go", "append", "", "\nvar savedMigrationGrant = (*probe.UpdateLink).SendMigrationGrant\n"}},
		[]string{"ref:update_process_linux.go:savedMigrationGrant:(*" + updateProbeImport + ".UpdateLink).SendMigrationGrant",
			"ref:update_process_linux.go:savedMigrationGrant:" + updateProbeImport + ".UpdateLink"}},
	{"update_migration_verifier_wrong_owner", [][4]string{{"update_process_linux.go", "append", "", "\nvar savedVerifier = (updateLaunchedProcess).verifyUpdateProofPeer\n"}},
		[]string{"ref:update_process_linux.go:savedVerifier:(updateLaunchedProcess).verifyUpdateProofPeer"}},
	{"update_postgres_peer_outside_dial", [][4]string{{"update_postgres_linux.go", "append", "", "\nvar peerOutsideDial = unix.GetsockoptUcred\n"}},
		[]string{"ref:update_postgres_linux.go:peerOutsideDial:golang.org/x/sys/unix.GetsockoptUcred"}},
	{"update_land_rename_elsewhere", [][4]string{{"update_land_linux.go", "append", "", "\nvar renameOutsideLanding = unix.Renameat2\n"}},
		[]string{"ref:update_land_linux.go:renameOutsideLanding:golang.org/x/sys/unix.Renameat2"}},
	{"update_land_open_elsewhere", [][4]string{{"update_land_linux.go", "append", "", "\nvar openOutsideLanding = unix.Openat2\n"}},
		[]string{"ref:update_land_linux.go:openOutsideLanding:golang.org/x/sys/unix.Openat2"}},
	{"update_land_mkdir_elsewhere", [][4]string{{"update_land_linux.go", "append", "", "\nvar mkdirOutsideLanding = unix.Mkdirat\n"}},
		[]string{"ref:update_land_linux.go:mkdirOutsideLanding:golang.org/x/sys/unix.Mkdirat"}},
	{"update_manifest_rename_elsewhere", [][4]string{{"update_manifest_linux.go", "append", "", "\nvar renameOutsideUpdatePublication = unix.Renameat\n"}},
		[]string{"ref:update_manifest_linux.go:renameOutsideUpdatePublication:golang.org/x/sys/unix.Renameat"}},
	{"update_reference_unlink_elsewhere", [][4]string{{"update_reference.go", "append", "", "\nvar unlinkOutsideUpdatePublication = unix.Unlinkat\n"}},
		[]string{"ref:update_reference.go:unlinkOutsideUpdatePublication:golang.org/x/sys/unix.Unlinkat"}},
	{"update_cold_pair_as_host", [][4]string{{"update_cold_linux.go", "append", "", "\nvar _ = updateColdSource{hostSession: updateColdPairHold(nil)}\n"}},
		[]string{"types:linux:update_cold_linux.go"}},
	{"update_cold_host_as_pair", [][4]string{{"update_cold_linux.go", "append", "", "\nvar _ = updateColdSource{hold: updateColdHostSession(nil)}\n"}},
		[]string{"types:linux:update_cold_linux.go"}},
	{"same_file_wrapper", [][4]string{{"files.go", "after", referencesAtJournal, "\t_ = f.Close()\n\tif f, err = reopenJournal(path); err != nil {\n\t\treturn err\n\t}\n"},
		{"files.go", "before", referencesAtProgress, "func reopenJournal(path string) (*os.File, error) {\n\treturn os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)\n}\n\n"}}, []string{"ref:files.go:reopenJournal:os.OpenFile"}},
	{"package_alias", [][4]string{{"files.go", "before", referencesAtProgress, "var journalOpener = openPrivateFile\n\n"},
		{"files.go", "after", referencesAtJournal, "\t_ = f.Close()\n\tif f, err = journalOpener(path, os.O_WRONLY|os.O_APPEND, 0); err != nil {\n\t\treturn err\n\t}\n"}}, []string{"ref:files.go:(*Cell).journalCause:openPrivateFile", "ref:files.go:journalOpener:openPrivateFile"}},
	{"function_value", [][4]string{{"files.go", "before", referencesAtTail, "\topen := os.OpenFile\n\t_, _ = open(c.path(\"journal\", \"operations.jsonl\"), os.O_WRONLY, 0)\n"}}, []string{"ref:files.go:(*Cell).discardJournalTail:os.OpenFile"}},
	{"other_file_site", [][4]string{{"reinstall.go", "after", "\tif err := c.reinstallBoundary(\"operation_manifest\"); err != nil {\n\t\treturn err\n\t}\n",
		"\tif f, err := openPrivateFile(c.path(\"journal\", \"operations.jsonl\"), os.O_WRONLY|os.O_APPEND, 0); err == nil {\n\t\t_ = f.Close()\n\t}\n"}}, []string{"ref:reinstall.go:(*Cell).finishReinstall:openPrivateFile"}},
	{"helper_existing_file", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "func zzHelperOpen(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0) }\n\n"},
		{"commands.go", "before", "\treturn openRegularWriter(ctx, path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600, irregular, errors.New(\"cannot open local cell log\"))\n", "\tif probe, err := zzHelperOpen(path); err == nil {\n\t\t_ = probe.Close()\n\t}\n"}}, []string{"ref:postgres_pending.go:zzHelperOpen:os.OpenFile"}},
	{"alias_existing_file", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "var zzAliasOpen = openPrivateFile\n\n"},
		{"checkpoint.go", "before", referencesAtVersion, "\tif probe, err := zzAliasOpen(filepath.Join(c.cfg.Root, \"pg\", \"PG_VERSION\"), os.O_RDWR|os.O_APPEND, 0); err == nil {\n\t\t_ = probe.Close()\n\t}\n"}}, []string{"ref:postgres_pending.go:zzAliasOpen:openPrivateFile", "ref:checkpoint.go:(*Cell).admitCheckpoint:openPrivateFile"}},
	{"existing_seam_elsewhere", [][4]string{{"checkpoint.go", "before", referencesAtVersion, "\tif probe, err := openUpdateJournalFile(filepath.Join(c.cfg.Root, \"pg\", \"PG_VERSION\"), os.O_RDONLY, 0); err == nil {\n\t\t_ = probe.Close()\n\t}\n"}}, []string{"ref:checkpoint.go:(*Cell).admitCheckpoint:openPrivateFile"}},
	{"renamed_import", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\tzzos \"os\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzRenamed(path string) { _, _ = zzos.ReadFile(path) }\n\n"}}, []string{"ref:lifecycle.go:zzRenamed:os.ReadFile"}},
	{"dot_import", [][4]string{{"zz_dot.go", "+", "", "package localcell\n\nimport . \"io/ioutil\"\n\nfunc zzDot() { _, _ = ReadFile(\".\") }\n"}}, []string{"file:zz_dot.go", "import:zz_dot.go:io/ioutil", "ref:zz_dot.go:zzDot:io/ioutil.ReadFile"}},
	{"method_value", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzMethodValue(root *os.Root) {\n\topen := root.Open\n\t_, _ = open(\".\")\n}\n\n"}}, []string{"ref:lifecycle.go:zzMethodValue:(*os.Root).Open"}},
	{"interface_dispatch", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzIface(root *os.Root) {\n\tvar r interface{ Open(string) (*os.File, error) } = root\n\t_, _ = r.Open(\".\")\n}\n\n"}}, []string{"ref:lifecycle.go:zzIface:(*os.Root).Open"}},
	{"field_use", [][4]string{{"checkpoint.go", "after", "\tfail := func(cause error) error { _ = discard(); return cause }\n\tplanned := make(map[string]bool, len(plan.entries))\n", "\tif f, err := ops.open(dir); err == nil {\n\t\t_ = f.Close()\n\t}\n"}}, []string{"ref:checkpoint.go:(*Cell).inventoryCheckpoint:openPrivateReader"}},
	{"generic_value", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzGeneric[F ~func(string) (*os.File, error)](f F) { _, _ = f(\".\") }\n\nfunc zzGenericCall() { zzGeneric(os.Open) }\n\n"}}, []string{"ref:lifecycle.go:zzGenericCall:os.Open"}},
	{"other_spelling", [][4]string{{"checkpoint.go", "after", referencesAtImports, "\t\"io/ioutil\"\n"},
		{"checkpoint.go", "before", referencesAtVersion, "\tif _, err := ioutil.ReadFile(filepath.Join(c.cfg.Root, \"pg\", \"PG_VERSION\")); err != nil {\n\t\treturn nil, errCheckpointSource\n\t}\n"}}, []string{"import:checkpoint.go:io/ioutil", "ref:checkpoint.go:(*Cell).admitCheckpoint:io/ioutil.ReadFile"}},
	{"windows_file", [][4]string{{"files_windows.go", "after", "func readPrivateFile(path string) ([]byte, error) {\n", "\tif data, err := os.ReadFile(path); err == nil {\n\t\treturn data, nil\n\t}\n"}}, []string{"ref:files_windows.go:readPrivateFile:os.ReadFile"}},
	{"darwin_file", [][4]string{{"process_darwin.go", "after", "func processIdentity(pid int) (string, bool, error) {\n", "\tif f, err := unix.Open(\"/dev/null\", unix.O_RDONLY, 0); err == nil {\n\t\t_ = unix.Close(f)\n\t}\n"}}, []string{"ref:process_darwin.go:processIdentity:golang.org/x/sys/unix.Open"}},
	{"other_system_file", [][4]string{{"checkpoint_other.go", "before", "\treturn nil, nil, errCheckpointState\n", "\t_, _ = os.Open(\".\")\n"}}, []string{"ref:checkpoint_other.go:(*Cell).openCheckpointSource:os.Open"}},
	{"platform_twin", [][4]string{{"files_linux_twin.go", "=", "files_other.go", ""},
		{"files_linux_twin.go", "replace", "//go:build !windows\n", "//go:build linux\n"},
		{"files_linux_twin.go", "replace", "\t\treturn os.OpenFile(path, flags|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, mode)\n", "\t\treturn os.OpenFile(path, flags, mode)\n"},
		{"files_other.go", "replace", "//go:build !windows\n", "//go:build !windows && !linux\n"}}, []string{"file:files_linux_twin.go", "import:files_linux_twin.go:context", "import:files_linux_twin.go:errors", "import:files_linux_twin.go:os", "import:files_linux_twin.go:runtime", "import:files_linux_twin.go:syscall", "import:files_linux_twin.go:time",
		"ref:files_linux_twin.go:openAdmissionRecord:openServiceRecord", "ref:files_linux_twin.go:readManifestJSON:readJSON", "ref:files_linux_twin.go:readServiceRecordJSON:readJSON",
		"ref:files_linux_twin.go:createPrivateTemp:os.CreateTemp", "ref:files_linux_twin.go:openPlainReader:openPrivateReader", "ref:files_linux_twin.go:openPostgresReader:openPrivateReader", "ref:files_linux_twin.go:openPrivateFile:os.OpenFile",
		"ref:files_linux_twin.go:openPrivateReader:os.OpenFile", "ref:files_linux_twin.go:openPrivateWriter:os.OpenFile", "ref:files_linux_twin.go:readPostgresFile:readPrivateFile", "ref:files_linux_twin.go:readPrivateFile:os.ReadFile",
		"ref:files_linux_twin.go:(*Cell).validatePostgresDirectory:privateDir", "ref:files_linux_twin.go:(*Cell).writePostgresConfig:writeAtomicBytes", "ref:files_linux_twin.go:makePrivateDir:os.Mkdir", "ref:files_linux_twin.go:publishPrivateFile:os.Rename", "ref:files_linux_twin.go:removePrivateFile:os.Remove", "ref:files_linux_twin.go:removeServiceEndpointFile:removePrivateFile"}},
	{"custom_tag_twin", [][4]string{{"zz_twin.go", "+", "", "//go:build witselfreviewtwin\n\npackage localcell\n\nimport \"os\"\n\nfunc zzTwin() { _, _ = os.Open(\".\") }\n"}}, []string{"file:zz_twin.go", "uncompiled:zz_twin.go"}},
	{"linkname", [][4]string{{"zz_link.go", "+", "", "package localcell\n\nimport (\n\t\"os\"\n\t_ \"unsafe\"\n)\n\n//go:linkname zzOpen os.Open\nfunc zzOpen(name string) (*os.File, error)\n"}}, []string{"bodyless:zz_link.go:zzOpen", "file:zz_link.go", "import:zz_link.go:os", "import:zz_link.go:unsafe", "linkname:zz_link.go"}},
	{"reflective_call", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"reflect\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzReflect(f *os.File) { _ = reflect.ValueOf(f).MethodByName(\"Sync\").Call(nil) }\n\n"}}, []string{"import:lifecycle.go:reflect", "ref:lifecycle.go:zzReflect:(reflect.Value).Call", "ref:lifecycle.go:zzReflect:(reflect.Value).MethodByName"}},
	{"unsafe_pointer", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"unsafe\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzUnsafe(p *int) uintptr { return uintptr(unsafe.Pointer(p)) }\n\n"}}, []string{"import:lifecycle.go:unsafe", "ref:lifecycle.go:zzUnsafe:unsafe.Pointer"}},
	{"raw_syscall", [][4]string{{"process_linux.go", "before", "func processIdentity(", "func zzRaw() { _, _, _ = syscall.Syscall(syscall.SYS_GETPID, 0, 0, 0) }\n\n"}}, []string{"ref:process_linux.go:zzRaw:syscall.Syscall"}},
	{"dll_procedure", [][4]string{{"stop_windows.go", "before", "var (\n", "var zzProc = windows.NewLazySystemDLL(\"kernel32.dll\").NewProc(\"CreateFileW\")\n\n"}}, []string{"ref:stop_windows.go:zzProc:golang.org/x/sys/windows.NewLazySystemDLL", "ref:stop_windows.go:zzProc:(*golang.org/x/sys/windows.LazyDLL).NewProc"}},
	{"reference_removed", [][4]string{{"files.go", "replace", "\td, err := os.Open(path + string(filepath.Separator) + \".\")\n", "\td, err := openPlainDirectory(path)\n"},
		{"files.go", "before", referencesAtProgress, "func openPlainDirectory(string) (*os.File, error) { return nil, errInterrupted }\n\n"}}, []string{"ref:files.go:syncDirectory:os.Open"}},
	{"update_reap_recursive_remove", [][4]string{{"update_reap.go", "replace", "os.Remove", "os.RemoveAll"}},
		[]string{"ref:update_reap.go:removeUpdateReap:os.Remove", "ref:update_reap.go:removeUpdateReap:os.RemoveAll",
			"ref:update_reap.go:(updateStore).removeUpdateCounterPending:os.Remove", "ref:update_reap.go:(updateStore).removeUpdateCounterPending:os.RemoveAll",
			"ref:update_reap.go:(updateStore).removeUpdateReapMember:os.Remove", "ref:update_reap.go:(updateStore).removeUpdateReapMember:os.RemoveAll"}},
	{"update_reserve_writer_alias", [][4]string{{"process_linux.go", "append", "", "\nvar reserveProbe = (updateStore).createUpdateReserve\n"}},
		[]string{"ref:process_linux.go:reserveProbe:(updateStore).createUpdateReserve"}},
	{"update_preparation_reader_alias", [][4]string{{"process_linux.go", "append", "", "\nvar preparationProbe = readUpdateStoreFileLimited\n"}},
		[]string{"ref:process_linux.go:preparationProbe:readUpdateStoreFileLimited"}},
	{"update_reserve_layout_alias", [][4]string{{"update_reserve_linux.go", "append", "", "\nvar reserveLayoutProbe = update.ReserveAllocation\n"}},
		[]string{"ref:update_reserve_linux.go:reserveLayoutProbe:github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation"}},
	{"update_plan_layout_extra_owner", [][4]string{{"update_plan.go", "append", "", "\nvar planLayoutProbe = update.ReserveAllocation\n"}},
		[]string{"ref:update_plan.go:planLayoutProbe:github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation"}},
	{"update_reserve_pin_alias", [][4]string{{"process_linux.go", "append", "", "\nvar reservePinProbe = (*updateReserveSession).pinReserveFile\n"}},
		[]string{"ref:process_linux.go:reservePinProbe:(*updateReserveSession).pinReserveFile"}},
	{"update_stage_ticket_writer_alias", [][4]string{{"process_linux.go", "append", "", "\nvar stageTicketProbe = (updateStore).advanceUpdateStageTicket\n"}},
		[]string{"ref:process_linux.go:stageTicketProbe:(updateStore).advanceUpdateStageTicket"}},
	{"update_copy_writer_alias", [][4]string{{"process_linux.go", "append", "", "\nvar copyProbe = (updateStore).copyUpdateCold\n"}},
		[]string{"ref:process_linux.go:copyProbe:(updateStore).copyUpdateCold"}},
	{"update_copy_reader_alias", [][4]string{{"process_linux.go", "append", "", "\nvar copyProbe = (updateStore).readUpdateCopy\n"}},
		[]string{"ref:process_linux.go:copyProbe:(updateStore).readUpdateCopy"}},
	{"start_guard_reader_alias", [][4]string{{"service_health.go", "append", "", "\nvar startReader = (*Cell).updateLineAllows\n"}},
		[]string{"ref:service_health.go:startReader:(*Cell).updateLineAllows"}},
	{"start_guard_registration_alias", [][4]string{{"service_health.go", "append", "", "\nvar registrationGuard = (*Cell).AdmitServiceRegistration\n"}},
		[]string{"ref:service_health.go:registrationGuard:(*Cell).AdmitServiceRegistration"}},
	{"update_abort_writer_alias", [][4]string{{"process_linux.go", "append", "", "\nvar abortProbe = (updateStore).recordUpdateAbort\n"}},
		[]string{"ref:process_linux.go:abortProbe:(updateStore).recordUpdateAbort"}},
	{"update_abort_step_alias", [][4]string{{"process_linux.go", "append", "", "\nvar abortStepProbe = (updateStore).decideUpdateAbort\n"}},
		[]string{"ref:process_linux.go:abortStepProbe:(updateStore).decideUpdateAbort"}},
	{"update_abort_facts_alias", [][4]string{{"process_linux.go", "append", "", "\nvar abortFactsProbe = (updateStore).settleUpdateAbortFacts\n"}},
		[]string{"ref:process_linux.go:abortFactsProbe:(updateStore).settleUpdateAbortFacts"}},
	{"update_disposal_record_writer_alias", [][4]string{{"process_linux.go", "append", "", "\nvar disposalRecordProbe = (updateStore).writeUpdateDisposalRecord\n"}},
		[]string{"ref:process_linux.go:disposalRecordProbe:(updateStore).writeUpdateDisposalRecord"}},
	{"update_disposal_effect_alias", [][4]string{{"process_linux.go", "append", "", "\nvar disposalEffectProbe = (*updateDisposalSession).settleUpdateDisposal\n"}},
		[]string{"ref:process_linux.go:disposalEffectProbe:(*updateDisposalSession).settleUpdateDisposal"}},
	{"update_disposal_departure_alias", [][4]string{{"process_linux.go", "append", "", "\nvar disposalDepartureProbe = (*updateDisposalSession).checkDisposalDeparture\n"}},
		[]string{"ref:process_linux.go:disposalDepartureProbe:(*updateDisposalSession).checkDisposalDeparture"}},
	{"update_disposal_remainder_alias", [][4]string{{"process_linux.go", "append", "", "\nvar disposalRemainderProbe = (*updateDisposalSession).settleUpdateRemainder\n"}},
		[]string{"ref:process_linux.go:disposalRemainderProbe:(*updateDisposalSession).settleUpdateRemainder"}},
	{"update_backout_alias", [][4]string{{"process_linux.go", "append", "", "\nvar backOutProbe = (updateStore).backOutUpdate\n"}},
		[]string{"ref:process_linux.go:backOutProbe:(updateStore).backOutUpdate"}},
	{"update_abort_reserve_alias", [][4]string{{"process_linux.go", "append", "", "\nvar abortReserveProbe = (updateStore).disposeUpdateAbortReserve\n"}},
		[]string{"ref:process_linux.go:abortReserveProbe:(updateStore).disposeUpdateAbortReserve"}},
	{"update_abort_departure_input_alias", [][4]string{{"process_linux.go", "append", "", "\nvar abortDepartureProbe = (*updateDisposalSession).readUpdateAbortDeparture\n"}},
		[]string{"ref:process_linux.go:abortDepartureProbe:(*updateDisposalSession).readUpdateAbortDeparture"}},
	{"update_disposal_remainder_profile_alias", [][4]string{{"process_linux.go", "append", "", "\nvar remainderProfileProbe = updateRemainderProfileMember\n"}},
		[]string{"ref:process_linux.go:remainderProfileProbe:updateRemainderProfileMember"}},
	{"update_disposal_remainder_socket_alias", [][4]string{{"process_linux.go", "append", "", "\nvar remainderSocketProbe = readUpdateRemainderSocket\n"}},
		[]string{"ref:process_linux.go:remainderSocketProbe:readUpdateRemainderSocket"}},
	{"update_disposal_remainder_socket_entry_alias", [][4]string{{"process_linux.go", "append", "", "\nvar remainderSocketEntryProbe = readUpdatePGLeftover\n"}},
		[]string{"ref:process_linux.go:remainderSocketEntryProbe:readUpdatePGLeftover"}},
	{"update_stage_ticket_place_alias", [][4]string{{"update_selector.go", "append", "", "\nvar stageTicketPlaceProbe = update.StageTicket.SweepPlace\n"}},
		[]string{"ref:update_selector.go:stageTicketPlaceProbe:(github.com/witwave-ai/witself/internal/localcell/update.StageTicket).SweepPlace"}},
	{"file_removed", [][4]string{{"doc.go", "-", "", ""}}, []string{"file:doc.go"}},
	{"type_error", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzBroken() { _ = zzUndefined }\n\n"}}, []string{"types:darwin:lifecycle.go", "types:freebsd:lifecycle.go", "types:linux:lifecycle.go", "types:solaris:lifecycle.go", "types:windows:lifecycle.go"}},
	{"unknown_name", [][4]string{{"", "guard", "", "os.OpenFil"}}, []string{"unknown:os.OpenFil"}},
	{"foreign_file", [][4]string{{"zz_asm_amd64.s", "dir", "", ""}}, []string{"foreign:zz_asm_amd64.s"}},
	{"shadowing_local", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzShadow() {\n\topenPrivateFile := func(string) error { return nil }\n\t_ = openPrivateFile(\"x\")\n}\n\n"}}, nil},
	{"line_directive", [][4]string{{"service_lease_publish.go", "replace", "package localcell\n", "//line service_lease_publish_gen.go:1\npackage localcell\n"},
		{"service_lease_publish.go", "append", "", "\nfunc zzHiddenOpen(path string) {\n\tif f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {\n\t\t_ = f.Close()\n\t}\n}\n"}}, []string{"line:service_lease_publish.go", "ref:service_lease_publish.go:zzHiddenOpen:os.OpenFile"}},
	{"struct_conversion", [][4]string{{"checkpoint_verify.go", "after", referencesAtVerify, "\ttype zzOps struct {\n\t\tcontrol     func(context.Context) (pgControlData, error)\n\t\tfree        func(string) (uint64, uint64, error)\n\t\tafterCopy   func(string)\n\t\tbeforeClose func()\n\t\tnewID       func() (string, error)\n\t\tpublish     func(string, string) error\n\t\topen        func(string) (*os.File, error)\n\t\ttransient   func(error) bool\n\t\tsleep       func(context.Context, time.Duration)\n\t\tnow         func() time.Time\n\t\tbeforeStep  func(step, path string)\n\t}\n\tif f, err := zzOps(ops).open(filepath.Join(dir, \"..\", \"zz\")); err == nil {\n\t\t_ = f.Close()\n\t}\n"}}, []string{"ref:checkpoint_verify.go:verifyCheckpointDocuments:openPrivateReader"}},
	{"type_method_interface", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"reflect\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzTypeMethod(root *os.Root) {\n\tvar typ interface {\n\t\tMethodByName(string) (reflect.Method, bool)\n\t} = reflect.TypeOf(root)\n\tif method, ok := typ.MethodByName(\"Open\"); ok {\n\t\tif open, ok := method.Func.Interface().(func(*os.Root, string) (*os.File, error)); ok {\n\t\t\t_, _ = open(root, \".\")\n\t\t}\n\t}\n}\n\n"}}, []string{"import:lifecycle.go:reflect", "ref:lifecycle.go:zzTypeMethod:(reflect.Type).MethodByName"}},
	{"template_execute", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"io\"\n\t\"text/template\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzTemplate(root *os.Root) {\n\t_ = template.Must(template.New(\"zz\").Parse(`{{.ReadFile \"zz\"}}`)).Execute(io.Discard, root)\n}\n\n"}}, []string{"import:lifecycle.go:io", "import:lifecycle.go:text/template"}},
	{"zip_reader", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"archive/zip\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzZip(path string) {\n\tif r, err := zip.OpenReader(path); err == nil {\n\t\t_ = r.Close()\n\t}\n}\n\n"}}, []string{"import:lifecycle.go:archive/zip"}},
	{"tls_key_pair", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"crypto/tls\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzKeyPair(cert, key string) { _, _ = tls.LoadX509KeyPair(cert, key) }\n\n"}}, []string{"import:lifecycle.go:crypto/tls"}},
	{"unix_dial", [][4]string{{"lifecycle.go", "after", referencesAtImports, "\t\"net\"\n"},
		{"lifecycle.go", "before", referencesAtRecover, "func zzDial(path string) {\n\tif conn, err := net.Dial(\"unix\", path); err == nil {\n\t\t_ = conn.Close()\n\t}\n}\n\n"}}, []string{"import:lifecycle.go:net", "ref:lifecycle.go:zzDial:(*net.UnixListener).Close", "ref:lifecycle.go:zzDial:net.Dial"}},
	{"nt_create_file", [][4]string{{"stop_windows.go", "before", referencesAtVars, "func zzNtCreate(oa *windows.OBJECT_ATTRIBUTES) {\n\tvar handle windows.Handle\n\tvar status windows.IO_STATUS_BLOCK\n\t_ = windows.NtCreateFile(&handle, windows.GENERIC_READ, oa, &status, nil, 0, 0, windows.FILE_OPEN, 0, 0, 0)\n}\n\n"}}, []string{"ref:stop_windows.go:zzNtCreate:golang.org/x/sys/windows.NtCreateFile"}},
	{"find_first_file", [][4]string{{"stop_windows.go", "before", referencesAtVars, "func zzFindFirst(pattern *uint16) {\n\tvar data windows.Win32finddata\n\tif handle, err := windows.FindFirstFile(pattern, &data); err == nil {\n\t\t_ = windows.FindClose(handle)\n\t}\n}\n\n"}}, []string{"ref:stop_windows.go:zzFindFirst:golang.org/x/sys/windows.FindFirstFile"}},
	{"syscall_dll", [][4]string{{"stop_windows.go", "before", referencesAtVars, "func zzStdDLL() { _, _, _ = syscall.NewLazyDLL(\"kernel32.dll\").NewProc(\"GetTickCount\").Call() }\n\n"}},
		[]string{"ref:stop_windows.go:zzStdDLL:(*syscall.LazyDLL).NewProc", "ref:stop_windows.go:zzStdDLL:(*syscall.LazyProc).Call", "ref:stop_windows.go:zzStdDLL:syscall.NewLazyDLL"}},
	{"syscall18", [][4]string{{"stop_windows.go", "before", referencesAtVars, "func zzSyscall18(proc uintptr) { _, _, _ = syscall.Syscall18(proc, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0) }\n\n"}}, []string{"ref:stop_windows.go:zzSyscall18:syscall.Syscall18"}},
	{"all_threads_syscall", [][4]string{{"process_linux.go", "before", referencesAtIdentity, "func zzAllThreads() { _, _, _ = syscall.AllThreadsSyscall(syscall.SYS_GETPID, 0, 0, 0) }\n\n"}}, []string{"ref:process_linux.go:zzAllThreads:syscall.AllThreadsSyscall"}},
	{"darwin_syscall9", [][4]string{{"process_darwin.go", "before", referencesAtIdentity, "func zzSyscall9() { _, _, _ = unix.Syscall9(unix.SYS_GETPID, 0, 0, 0, 0, 0, 0, 0, 0, 0) }\n\n"}}, []string{"ref:process_darwin.go:zzSyscall9:golang.org/x/sys/unix.Syscall9"}},
	{"forged_field", [][4]string{{"checkpoint_verify.go", "after", referencesAtVerify, "\tif open, ok := reflect.NewAt(reflect.TypeFor[func(string) (*os.File, error)](), reflect.ValueOf(&ops).Elem().FieldByName(\"open\").Addr().UnsafePointer()).Elem().Interface().(func(string) (*os.File, error)); ok {\n\t\tif f, err := open(filepath.Join(dir, \"..\", \"zz\")); err == nil {\n\t\t\t_ = f.Close()\n\t\t}\n\t}\n"}},
		[]string{"ref:checkpoint_verify.go:verifyCheckpointDocuments:(reflect.Value).UnsafePointer", "ref:checkpoint_verify.go:verifyCheckpointDocuments:reflect.NewAt"}},
	{"freebsd_file", [][4]string{{"zz_freebsd.go", "+", "", "package localcell\n\nimport \"os\"\n\nfunc zzFreeBSD() { _, _ = os.Open(\".\") }\n"}}, []string{"file:zz_freebsd.go", "import:zz_freebsd.go:os", "ref:zz_freebsd.go:zzFreeBSD:os.Open"}},
	{"solaris_file", [][4]string{{"lock_unsupported.go", "after", "func openLockFile(context.Context, string, bool) (*os.File, error) {\n", "\tif f, err := os.Open(\".\"); err == nil {\n\t\t_ = f.Close()\n\t}\n"}}, []string{"ref:lock_unsupported.go:openLockFile:os.Open"}},
	{"generic_field", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzBox[T any] struct{ zzOpen func(T) (*os.File, error) }\n\nvar zzBoxed = zzBox[string]{zzOpen: os.Open}\n\nfunc zzBoxUse() { _, _ = zzBoxed.zzOpen(\".\") }\n\n"}}, []string{"ref:lifecycle.go:zzBoxUse:os.Open", "ref:lifecycle.go:zzBoxed:os.Open"}},
	{"interface_other_signature", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzOpenNoArgs(v interface{ Open() error }) { _ = v.Open() }\n\n"}}, nil},
	{"receiver_spelling", [][4]string{{"", "guard", "", "(os.Root).Open"}}, []string{"unknown:(os.Root).Open"}},
	{"darwin_only_count", [][4]string{{"service_launchd_darwin.go", "before", "func NewServiceAdapter() ServiceAdapter {", "var zzPlatformReadDir = os.ReadDir\n\n"},
		{"zz_platform.go", "+", "", "//go:build !darwin\n\npackage localcell\n\nfunc zzPlatformReadDir(string) (any, error) { return nil, nil }\n"},
		{"lifecycle.go", "before", "\tlock, err := c.own(context.Background(), true)\n", "\t_, _ = zzPlatformReadDir(\".\")\n"}}, []string{"file:zz_platform.go", "ref:lifecycle.go:(*Cell).Install:os.ReadDir", "ref:service_launchd_darwin.go:zzPlatformReadDir:os.ReadDir"}},
	{"alias_chain", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzCopy struct{ open func(string) (*os.File, error) }\n\nvar zzChained = zzCopy{}.open\n\nfunc zzChainUse() { _, _ = zzChained(\".\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzChainUse:openPrivateReader", "ref:lifecycle.go:zzChained:openPrivateReader"}},
	{"generic_interface", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzGenOpener[T any] interface{ Open(T) (*os.File, error) }\n\nfunc zzGenIface(root *os.Root) {\n\tvar r zzGenOpener[string] = root\n\t_, _ = r.Open(\".\")\n}\n\n"}},
		[]string{"ref:lifecycle.go:zzGenIface:(*os.Root).Open"}},
	{"generic_constraint", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzGenOpenT[T any, R interface{ Open(T) (*os.File, error) }](r R, name T) { _, _ = r.Open(name) }\n\nfunc zzGenRootT(root *os.Root) { zzGenOpenT(root, \".\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzGenRootT:(*os.Root).Open"}},
	// Writers and removers: each shape for a writer and for a remover, then the review's three survivors and the unlink switch.
	{"writer_new_call", [][4]string{{"reinstall.go", "after", referencesAtManifest, "\t_ = os.Truncate(c.path(\"journal\", \"operations.jsonl\"), 0)\n"}}, []string{"ref:reinstall.go:(*Cell).finishReinstall:os.Truncate"}},
	{"remover_new_call", [][4]string{{"reinstall.go", "after", referencesAtManifest, "\t_ = os.RemoveAll(c.path(\"pg\"))\n"}}, []string{"ref:reinstall.go:(*Cell).finishReinstall:os.RemoveAll"}},
	{"writer_same_file_wrapper", [][4]string{{"files.go", "before", referencesAtProgress, "func zzRenameJournal(from, to string) error { return os.Rename(from, to) }\n\n"},
		{"files.go", "after", referencesAtJournal, "\t_ = zzRenameJournal(path, path)\n"}}, []string{"ref:files.go:zzRenameJournal:os.Rename"}},
	{"remover_same_file_wrapper", [][4]string{{"checkpoint_root_windows.go", "before", "// removeCheckpointHeld removes every entry", "func zzRemoveHeldName(path string) error { return os.Remove(path) }\n\n"},
		{"checkpoint_root_windows.go", "after", "\tc.checkpointStage(\"directory\")\n", "\t_ = zzRemoveHeldName(c.recoveryDir())\n"}}, []string{"ref:checkpoint_root_windows.go:zzRemoveHeldName:os.Remove"}},
	{"writer_package_alias", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "var zzPublish = publishPrivateFile\n\n"},
		{"checkpoint.go", "before", referencesAtVersion, "\t_ = zzPublish(c.path(\"pg\", \"PG_VERSION\"), c.path(\"pg\", \"PG_VERSION\"))\n"}}, []string{"ref:checkpoint.go:(*Cell).admitCheckpoint:publishPrivateFile", "ref:postgres_pending.go:zzPublish:publishPrivateFile"}},
	{"remover_package_alias", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "var zzRemoveAll = os.RemoveAll\n\n"},
		{"reinstall.go", "after", referencesAtManifest, "\t_ = zzRemoveAll(c.path(\"pg\"))\n"}}, []string{"ref:postgres_pending.go:zzRemoveAll:os.RemoveAll", "ref:reinstall.go:(*Cell).finishReinstall:os.RemoveAll"}},
	{"writer_function_value", [][4]string{{"service_health.go", "after", "\tpath := c.path(\"service\", \"api.secret\")\n", "\twrite := writeAtomicBytes\n\t_ = write(path, nil, nil)\n"}}, []string{"ref:service_health.go:(*Cell).serviceAPICredential:writeAtomicBytes"}},
	{"remover_function_value", [][4]string{{"service_systemd_adapter.go", "before", "\t// Draining needs the operation lock and must finish before either lock.\n", "\tremove := os.RemoveAll\n\t_ = remove(\"zz\")\n"}},
		[]string{"ref:service_systemd_adapter.go:(*systemdUserAdapter).Remove:os.RemoveAll"}},
	{"writer_helper_other_file", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "func zzHelperWrite(path string) error { return writeAtomicBytes(path, nil, nil) }\n\n"},
		{"drill_root.go", "after", referencesAtDrill, "\t_ = zzHelperWrite(c.recoveryDir())\n"}}, []string{"ref:postgres_pending.go:zzHelperWrite:writeAtomicBytes"}},
	{"remover_helper_other_file", [][4]string{{"postgres_pending.go", "before", referencesAtPending, "func zzHelperRemove(path string) error { return os.RemoveAll(path) }\n\n"},
		{"drill_root.go", "after", referencesAtDrill, "\t_ = zzHelperRemove(c.recoveryDir())\n"}}, []string{"ref:postgres_pending.go:zzHelperRemove:os.RemoveAll"}},
	{"writer_wrapper_elsewhere", [][4]string{{"drill_root.go", "after", referencesAtDrill, "\t_ = c.journal(context.Background(), \"remove\", \"runtime_cleanup\", \"started\")\n"}}, []string{"ref:drill_root.go:(*Cell).deleteDrillLocked:(*Cell).journal"}},
	{"remover_wrapper_elsewhere", [][4]string{{"drill_root.go", "after", referencesAtDrill, "\t_ = c.finishRemoval(context.Background(), manifest, false)\n"}}, []string{"ref:drill_root.go:(*Cell).deleteDrillLocked:(*Cell).finishRemoval"}},
	{"writer_held_root_method", [][4]string{{"drill_root.go", "after", referencesAtDrill, "\trename := drill.Rename\n\t_ = rename(\"zz\", drillRootRecordName)\n"}}, []string{"ref:drill_root.go:(*Cell).deleteDrillLocked:(*os.Root).Rename"}},
	{"remover_held_root_method", [][4]string{{"checkpoint_root_windows.go", "after", "\tc.checkpointStage(\"unseal\")\n", "\tremove := recovery.RemoveAll\n\t_ = remove(checkpointID)\n"}},
		[]string{"ref:checkpoint_root_windows.go:(*Cell).unsealCheckpointHeld:(*os.Root).RemoveAll"}},
	{"writer_one_system_file", [][4]string{{"files_windows.go", "after", "func readPrivateFile(path string) ([]byte, error) {\n", "\t_ = os.Chmod(path, 0o600)\n"}}, []string{"ref:files_windows.go:readPrivateFile:os.Chmod"}},
	{"remover_one_system_file", [][4]string{{"process_darwin.go", "after", "func processIdentity(pid int) (string, bool, error) {\n", "\t_ = unix.Unlink(\"zz\")\n"}}, []string{"ref:process_darwin.go:processIdentity:golang.org/x/sys/unix.Unlink"}},
	{"writer_interface_method", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzTruncate(f *os.File) {\n\tvar t interface{ Truncate(int64) error } = f\n\t_ = t.Truncate(0)\n}\n\n"}}, []string{"ref:lifecycle.go:zzTruncate:(*os.File).Truncate"}},
	{"remover_interface_method", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "func zzRemoveIface(root *os.Root) {\n\tvar r interface{ RemoveAll(string) error } = root\n\t_ = r.RemoveAll(\"zz\")\n}\n\n"}},
		[]string{"ref:lifecycle.go:zzRemoveIface:(*os.Root).RemoveAll"}},
	{"writer_literal_variable", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var zzWriteHook = func(path string) error { return writeAtomicBytes(path, nil, nil) }\n\nfunc zzUseWriteHook() { _ = zzWriteHook(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzUseWriteHook:writeAtomicBytes", "ref:lifecycle.go:zzWriteHook:writeAtomicBytes"}},
	{"remover_literal_field", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzDropper struct{ drop func(string) error }\n\nvar zzDrop = zzDropper{drop: func(path string) error { return os.RemoveAll(path) }}\n\nfunc zzUseDrop() { _ = zzDrop.drop(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzDrop:os.RemoveAll", "ref:lifecycle.go:zzUseDrop:os.RemoveAll"}},
	{"copy_fs", [][4]string{{"checkpoint.go", "before", "func checkpointComplete(", "func zzCopyFS(dir string, fsys fs.FS) { _ = os.CopyFS(dir, fsys) }\n\n"}}, []string{"ref:checkpoint.go:zzCopyFS:os.CopyFS"}},
	{"make_fifo", [][4]string{{"service_systemd_linux.go", "before", "func systemdTool(name string) string {", "func zzMkfifo(path string) { _ = unix.Mkfifo(path, 0o600) }\n\n"}}, []string{"ref:service_systemd_linux.go:zzMkfifo:golang.org/x/sys/unix.Mkfifo"}},
	{"unix_socket_listen", [][4]string{{"service_control_unix.go", "before", "func (c *Cell) removeServiceControlEndpoint(ctx context.Context) error {", "func zzListenGram(path string) {\n\tvar config net.ListenConfig\n\tif conn, err := config.ListenPacket(context.Background(), \"unixgram\", path); err == nil {\n\t\t_ = conn.Close()\n\t}\n}\n\n"}},
		[]string{"ref:service_control_unix.go:zzListenGram:(*net.ListenConfig).ListenPacket", "ref:service_control_unix.go:zzListenGram:(*net.UnixListener).Close"}},
	{"unlink_on_close", [][4]string{{"service_control_unix.go", "after", "\tlistener.SetUnlinkOnClose(false)\n", "\tdefer listener.SetUnlinkOnClose(true)\n"}}, []string{"ref:service_control_unix.go:(*Cell).listenServiceControl:(*net.UnixListener).SetUnlinkOnClose"}},
	// The second review of writers and removers: primitives it found unguarded, a writer laundered through a local, a conversion,
	// an identity call, a parameter, a send, a range or a literal, a caller-chosen target, writes through plumbing and the armed listener.
	{"dialer_dial_unix", [][4]string{{"service_control.go", "before", referencesAtControl, "func zzBindGram(path string) {\n\tvar dialer net.Dialer\n\tif conn, err := dialer.DialUnix(context.Background(), \"unixgram\", &net.UnixAddr{Name: path, Net: \"unixgram\"}, nil); err == nil {\n\t\t_ = conn.Close()\n\t}\n}\n\n"}},
		[]string{"ref:service_control.go:zzBindGram:(*net.Dialer).DialUnix"}},
	{"ioctl_clone", [][4]string{{"service_systemd_linux.go", "before", referencesAtSystemd, "func zzClone(dst, src *os.File) { _ = unix.IoctlSetInt(int(dst.Fd()), unix.FICLONE, int(src.Fd())) }\n\n"}}, []string{"ref:service_systemd_linux.go:zzClone:golang.org/x/sys/unix.IoctlSetInt"}},
	{"pick_reconfigure", [][4]string{{"service_systemd_linux.go", "before", referencesAtSystemd, "func zzRemount(path string) {\n\tif fd, err := unix.Fspick(unix.AT_FDCWD, path, 0); err == nil {\n\t\t_ = unix.FsconfigSetFlag(fd, \"ro\")\n\t\t_ = unix.FsconfigReconfigure(fd)\n\t\t_ = unix.Close(fd)\n\t}\n}\n\n"}},
		[]string{"ref:service_systemd_linux.go:zzRemount:golang.org/x/sys/unix.FsconfigReconfigure", "ref:service_systemd_linux.go:zzRemount:golang.org/x/sys/unix.FsconfigSetFlag", "ref:service_systemd_linux.go:zzRemount:golang.org/x/sys/unix.Fspick"}},
	{"process_accounting", [][4]string{{"process_linux.go", "before", referencesAtIdentity, "func zzAcct(path string) { _ = syscall.Acct(path) }\n\n"}}, []string{"ref:process_linux.go:zzAcct:syscall.Acct"}},
	{"multipart_form", [][4]string{{"service_control.go", "before", referencesAtControl, "func zzReadForm(r *http.Request) {\n\tif reader, err := r.MultipartReader(); err == nil {\n\t\tif form, err := reader.ReadForm(0); err == nil {\n\t\t\t_ = form.RemoveAll()\n\t\t}\n\t}\n}\n\n"}},
		[]string{"ref:service_control.go:zzReadForm:(*mime/multipart.Form).RemoveAll", "ref:service_control.go:zzReadForm:(*mime/multipart.Reader).ReadForm"}},
	{"cert_file_store", [][4]string{{"service_control_windows.go", "before", "func (c *Cell) removeServiceControlEndpoint(ctx context.Context) error {", "func zzCertFile(path string) {\n\tname, err := windows.UTF16PtrFromString(path)\n\tif err != nil {\n\t\treturn\n\t}\n\tvar address uintptr\n\tif _, err := fmt.Sscanf(fmt.Sprintf(\"%p\", name), \"0x%x\", &address); err != nil {\n\t\treturn\n\t}\n\tif store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_FILENAME, windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING, 0, windows.CERT_FILE_STORE_COMMIT_ENABLE_FLAG|windows.CERT_STORE_CREATE_NEW_FLAG, address); err == nil {\n\t\t_ = windows.CertCloseStore(store, 0)\n\t}\n\t_ = *name\n}\n\n"}},
		[]string{"ref:service_control_windows.go:zzCertFile:golang.org/x/sys/windows.CertOpenStore"}},
	{"alias_through_local", [][4]string{{"lifecycle.go", "before", referencesAtRemoval, "var zzRemove func(string) error\n\n"},
		{"lifecycle.go", "replace", referencesAtRemove, "\tremove := os.Remove\n\tzzRemove = remove\n\tif err := remove(c.path(\"manifest.json\")); err != nil {\n"},
		{"lifecycle.go", "after", referencesAtInspect, referencesUseRemove}}, []string{"ref:lifecycle.go:(*Cell).Inspect:os.Remove", "ref:lifecycle.go:(*Cell).finishRemoval:os.Remove"}},
	{"alias_through_conversion", [][4]string{{"lifecycle.go", "before", referencesAtRemoval, "var zzRemove func(string) error\n\n"},
		{"lifecycle.go", "replace", referencesAtRemove, "\tzzRemove = (func(string) error)(os.Remove)\n\tif err := zzRemove(c.path(\"manifest.json\")); err != nil {\n"},
		{"lifecycle.go", "after", referencesAtInspect, referencesUseRemove}}, []string{"ref:lifecycle.go:(*Cell).Inspect:os.Remove", "ref:lifecycle.go:(*Cell).finishRemoval:os.Remove"}},
	{"alias_through_identity", [][4]string{{"lifecycle.go", "before", referencesAtRemoval, "var zzRemove func(string) error\n\nfunc zzKeep[T any](v T) T { return v }\n\n"},
		{"lifecycle.go", "replace", referencesAtRemove, "\tzzRemove = zzKeep(os.Remove)\n\tif err := zzRemove(c.path(\"manifest.json\")); err != nil {\n"},
		{"lifecycle.go", "after", referencesAtInspect, referencesUseRemove}}, []string{"ref:lifecycle.go:(*Cell).Inspect:os.Remove", "ref:lifecycle.go:(*Cell).finishRemoval:os.Remove"}},
	{"alias_through_parameter", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var zzRemoved func(string) error\n\nfunc zzSetRemove(remove func(string) error) { zzRemoved = remove }\n\nfunc zzUseRemoved() { zzSetRemove(os.Remove); _ = zzRemoved(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzSetRemove:os.Remove", "ref:lifecycle.go:zzUseRemoved:os.Remove"}},
	{"alias_through_send", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var zzRemovers = make(chan func(string) error, 1)\n\nfunc zzSendRemove() { zzRemovers <- os.Remove }\n\nfunc zzUseRemovers() { _ = (<-zzRemovers)(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzSendRemove:os.Remove", "ref:lifecycle.go:zzUseRemovers:os.Remove"}},
	{"alias_through_range", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var zzRanged func(string) error\n\nfunc zzRangeRemove() {\n\tfor _, remove := range []func(string) error{os.Remove} {\n\t\tzzRanged = remove\n\t}\n}\n\nfunc zzUseRanged() { _ = zzRanged(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzRangeRemove:os.Remove", "ref:lifecycle.go:zzUseRanged:os.Remove"}},
	{"alias_through_literal", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var zzWrapped func(string) error\n\nfunc zzWrap(f func(string) error) func(string) error { return f }\n\nfunc zzWrapRemove() { zzWrapped = zzWrap(func(path string) error { return os.Remove(path) }) }\n\nfunc zzUseWrapped() { _ = zzWrapped(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzUseWrapped:os.Remove", "ref:lifecycle.go:zzWrapRemove:os.Remove"}},
	{"alias_through_result", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzHolder struct{ run func(string) error }\n\nvar zzBoxed zzHolder\n\nfunc zzBox(run func(string) error) zzHolder { return zzHolder{run} }\n\nfunc zzBoxRemove() { zzBoxed = zzBox(os.Remove) }\n\nfunc zzUseBoxed() { _ = zzBoxed.run(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzBoxRemove:os.Remove", "ref:lifecycle.go:zzUseBoxed:os.Remove"}},
	{"generic_interface_parameter", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzGenParam[T any] interface{ Open(T) (*os.File, error) }\n\nfunc zzGenCall(r zzGenParam[string]) { _, _ = r.Open(\".\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzGenCall:(*os.Root).Open"}},
	{"wrapper_caller_target", [][4]string{{"lifecycle.go", "after", referencesAtInspect, "\t_ = c.bindServiceProcessBootWithReader(ctx, \"postgres\", serviceBootID)\n"}}, []string{"ref:lifecycle.go:(*Cell).Inspect:(*Cell).bindServiceProcessBootWithReader"}},
	{"plumbing_copy", [][4]string{{"files.go", "before", referencesAtProgress, "func zzFill(f *os.File, r io.Reader) { _, _ = io.Copy(f, r) }\n\n"}}, []string{"ref:files.go:zzFill:(*os.File).Write"}},
	{"plumbing_return", [][4]string{{"files.go", "before", referencesAtProgress, "func zzWriter(f *os.File) io.Writer { return f }\n\n"}}, []string{"ref:files.go:zzWriter:(*os.File).Write"}},
	{"plumbing_send", [][4]string{{"files.go", "before", referencesAtProgress, "func zzSend(f *os.File, out chan<- io.Writer) { out <- f }\n\n"}}, []string{"ref:files.go:zzSend:(*os.File).Write"}},
	{"plumbing_other_sites", [][4]string{{"files.go", "before", referencesAtProgress, "func zzConversion(f *os.File) { _ = io.Writer(f) }\n\nfunc zzInitializer(f *os.File) {\n\tvar w io.Writer = f\n\t_ = w\n}\n\nfunc zzMapKey(f *os.File, seen map[io.Writer]bool) bool { return seen[f] }\n\nfunc zzCompositeKey(f *os.File) { _ = map[io.Writer]bool{f: true} }\n\nfunc zzComposite(f *os.File) { _ = []io.Writer{f} }\n\nfunc zzAssertion(v any) { _, _ = v.(io.Writer) }\n\nfunc zzTypeSwitch(v any) {\n\tswitch v.(type) {\n\tcase io.Writer:\n\t}\n}\n\nfunc zzRangeAssign(files []*os.File) {\n\tvar w io.Writer\n\tfor _, w = range files {\n\t}\n\t_ = w\n}\n\n"}},
		[]string{"ref:files.go:zzAssertion:(*os.File).Write", "ref:files.go:zzComposite:(*os.File).Write", "ref:files.go:zzCompositeKey:(*os.File).Write", "ref:files.go:zzConversion:(*os.File).Write", "ref:files.go:zzInitializer:(*os.File).Write", "ref:files.go:zzMapKey:(*os.File).Write", "ref:files.go:zzRangeAssign:(*os.File).Write", "ref:files.go:zzTypeSwitch:(*os.File).Write"}},
	{"alias_through_named_conversion", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "type zzRemoveA func(string) error\n\ntype zzRemoveB func(string) error\n\nvar zzNamedB zzRemoveB\n\nfunc zzConvertRemove() {\n\ta := zzRemoveA(os.Remove)\n\tzzNamedB = zzRemoveB(a)\n}\n\nfunc zzUseNamedB() { _ = zzNamedB(\"zz\") }\n\n"}},
		[]string{"ref:lifecycle.go:zzConvertRemove:os.Remove", "ref:lifecycle.go:zzUseNamedB:os.Remove"}},
	{"copy_writer_alias", [][4]string{{drillTransferFile, "before", "func drillCopyTransfer(", "var copyProbe = (*os.File).WriteAt\n"}}, []string{"ref:drill_copy.go:copyProbe:(*os.File).WriteAt"}},
	{"copy_old_record_caller", [][4]string{{"checkpoint.go", "before", "func checkpointDigits(",
		"func (c *Cell) copyProbe(ctx context.Context, id string) { _, _ = c.copyReservedDrillLocked(ctx, id, \"\", \"\", 0) }\n\n"}},
		[]string{"ref:checkpoint.go:(*Cell).copyProbe:(*Cell).copyReservedDrillLocked"}},
	{"copy_before_reservation", [][4]string{{drillSequenceFile, "before", "drillID, err := " + drillSequenceReserve,
		"_, _ = c.copyReservedDrillLocked(ctx, checkpointID, checkpointID, op, allowance)\n\t"}},
		[]string{"ref:drill_copy_sequence.go:(*Cell).reserveAndCopyDrillOperation:(*Cell).copyReservedDrillLocked"}},
	{"copy_record_alias", [][4]string{{drillCopyRecordFile, "before", "func drillCopySameName(", "var recordProbe = (*os.Root).Rename\n"}}, []string{"ref:drill_copy_record.go:recordProbe:(*os.Root).Rename"}},
	{"process_record_extra", [][4]string{{drillProcessRecordFile, "after", "next, err = drillProduceArm(s, step.evidence)", "\n\t\t_, _ = drillProduceArm(s, step.evidence)"}}, []string{"ref:drill_process_record.go:(*Cell).publishDrillProcessRecord:drillProduceArm"}},
	{"process_record_outside", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = (*Cell).publishDrillProcessRecord\n"}}, []string{"ref:lifecycle.go:processProbe:(*Cell).publishDrillProcessRecord"}},
	{"process_record_alias", [][4]string{{drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = (*Cell).publishDrillProcessRecord\n"}}, []string{"ref:drill_process_record.go:processProbe:(*Cell).publishDrillProcessRecord"}},
	{"process_record_extra_launch", [][4]string{{drillProcessRecordFile, "after", "next, err = drillProduceLaunch(s, step.evidence)", "\n\t\t_, _ = drillProduceLaunch(s, step.evidence)"}}, []string{"ref:drill_process_record.go:(*Cell).publishDrillProcessRecord:drillProduceLaunch"}},
	{"process_record_extra_stop", [][4]string{{drillProcessRecordFile, "after", "next, err = drillProduceStop(s, step.proof)", "\n\t\t_, _ = drillProduceStop(s, step.proof)"}}, []string{"ref:drill_process_record.go:(*Cell).publishDrillProcessRecord:drillProduceStop"}},
	{"process_record_outside_arm", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = drillProduceArm\n"}}, []string{"ref:lifecycle.go:processProbe:drillProduceArm"}},
	{"process_record_alias_arm", [][4]string{{drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = drillProduceArm\n"}}, []string{"ref:drill_process_record.go:processProbe:drillProduceArm"}},
	{"process_record_outside_launch", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = drillProduceLaunch\n"}}, []string{"ref:lifecycle.go:processProbe:drillProduceLaunch"}},
	{"process_record_alias_launch", [][4]string{{drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = drillProduceLaunch\n"}}, []string{"ref:drill_process_record.go:processProbe:drillProduceLaunch"}},
	{"process_record_outside_stop", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = drillProduceStop\n"}}, []string{"ref:lifecycle.go:processProbe:drillProduceStop"}},
	{"process_record_alias_stop", [][4]string{{drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = drillProduceStop\n"}}, []string{"ref:drill_process_record.go:processProbe:drillProduceStop"}},
	{"process_record_outside_open", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = (*os.Root).Open\n"}}, []string{"ref:lifecycle.go:processProbe:(*os.Root).Open"}},
	{"process_record_alias_open", [][4]string{{drillProcessRecordFile, "after", `"encoding/json"`, "\n\t\"os\""}, {drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = (*os.Root).Open\n"}}, []string{"import:drill_process_record.go:os", "ref:drill_process_record.go:processProbe:(*os.Root).Open"}},
	{"process_record_outside_rename", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = (*os.Root).Rename\n"}}, []string{"ref:lifecycle.go:processProbe:(*os.Root).Rename"}},
	{"process_record_alias_rename", [][4]string{{drillProcessRecordFile, "after", `"encoding/json"`, "\n\t\"os\""}, {drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = (*os.Root).Rename\n"}}, []string{"import:drill_process_record.go:os", "ref:drill_process_record.go:processProbe:(*os.Root).Rename"}},
	{"process_record_outside_write", [][4]string{{"lifecycle.go", "before", referencesAtRecover, "var processProbe = (*os.File).Write\n"}}, []string{"ref:lifecycle.go:processProbe:(*os.File).Write"}},
	{"stream_writer_alias", [][4]string{{drillStreamFile, "before", "func (s *drillProcessStreams) drain(", "var streamWriteProbe = (*os.File).Write\n"}}, []string{"ref:drill_process_log.go:streamWriteProbe:(*os.File).Write"}},
	{"process_record_alias_write", [][4]string{{drillProcessRecordFile, "after", `"encoding/json"`, "\n\t\"os\""}, {drillProcessRecordFile, "before", "func (c *Cell) publishDrillProcessRecord(", "var processProbe = (*os.File).Write\n"}}, []string{"import:drill_process_record.go:os", "ref:drill_process_record.go:processProbe:(*os.File).Write"}},
	{"launch_helper_record", [][4]string{{"launch_unix.go", "before", "\t// A crashed parent closes the pipe:", "\t_ = writeAtomic(c.path(\"run\", component+\".json\"), ProcessRecord{PID: os.Getpid()}, nil)\n"}},
		[]string{"ref:launch_unix.go:DispatchProcessHelper:writeAtomic"}},
	{"copy_second_writer", [][4]string{{"drill_copy_windows.go", "after", "\tif write {\n", "\t\t_, _ = runtimeconfig.WindowsPrivateBeneathWriter(root, name)\n"}},
		[]string{"ref:drill_copy_windows.go:drillCopyOpen:github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateBeneathWriter"}},
	{"copy_second_metadata", [][4]string{{"drill_copy_linux.go", "before", "\t\tfd, err := unix.Openat", "\t\t_, _ = unix.Openat(dir, last, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)\n"}},
		[]string{"ref:drill_copy_linux.go:drillCopyOpen:golang.org/x/sys/unix.Openat"}},
	{"copy_joined_kept", [][4]string{{drillAdmissionFile, "before", drillAdmissionAnchor, "func zzCopyProbe(c *Cell, name string) { _, _ = os.Open(c.recoveryDir() + name) }\n"}}, []string{"ref:drill_copy_admission.go:zzCopyProbe:os.Open"}},
	{"copy_live_custody", [][4]string{{drillAdmissionFile, "before", drillAdmissionAnchor, "func zzCopyProbe(ctx context.Context, c *Cell) { p, _ := c.credentialPath(credentialBootstrap); _, _ = openPrivateReader(ctx, p) }\n"}}, []string{"ref:drill_copy_admission.go:zzCopyProbe:openPrivateReader"}},
	{"copy_extra_witness", [][4]string{{drillAdmissionFile, "before", drillAdmissionAnchor, "func zzCopyProbe(ops checkpointOperations) { _, _ = ops.open(checkpointWitnessName) }\n"}}, []string{"ref:drill_copy_admission.go:zzCopyProbe:openPrivateReader"}},
	{"copy_writer_value", [][4]string{{"drill_copy_windows.go", "before", "func drillCopySingleLink", "var copyWriter = runtimeconfig.WindowsPrivateBeneathWriter\n\n"}},
		[]string{"ref:drill_copy_windows.go:copyWriter:github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateBeneathWriter"}},
	{"armed_listener_close", [][4]string{{"service_control_unix.go", "after", "\tlistener, err := net.ListenUnix(\"unix\", &net.UnixAddr{Name: path, Net: \"unix\"})\n\tif err != nil {\n\t\treturn nil, errors.New(\"localcell: service_control_unavailable\")\n\t}\n", "\t_ = listener.Close()\n"}},
		[]string{"ref:service_control_unix.go:(*Cell).listenServiceControl:(*net.UnixListener).Close"}},
	{"stage_temporary_without_bytes", [][4]string{{"update_claim.go", "replace", "raw, err := readUpdateStoreBytes(ctx, path)\n\tif err != nil {\n\t\treturn errUpdateStageClaim\n\t}\n\tmembers", "var raw []byte\n\tmembers"}},
		[]string{"ref:update_claim.go:(updateStore).sweepUpdateStageTemporary:readUpdateStoreBytes"}},
	{"stage_temporary_without_view", [][4]string{{"update_claim.go", "replace", "members, ok := s.updateStageWriteView(ctx)\n\tm, found := members[path]", "var members map[string]update.StageMember\n\tok := true\n\tm, found := members[path]"}},
		[]string{"ref:update_claim.go:(updateStore).sweepUpdateStageTemporary:(updateStore).updateStageWriteView"}},
	{"stage_temporary_without_remove", [][4]string{{"update_claim.go", "replace", "effect, removed := s.removeUpdateStageRecord(ctx, path, raw)", "_ = raw\n\teffect, removed := false, false"}},
		[]string{"ref:update_claim.go:(updateStore).sweepUpdateStageTemporary:(updateStore).removeUpdateStageRecord"}},
	{"stage_temporary_writer_value", [][4]string{{"update_claim.go", "append", "", "\nvar extraStageWriter = updateStore.sweepUpdateStageTemporary\n"}},
		[]string{"ref:update_claim.go:extraStageWriter:(updateStore).sweepUpdateStageTemporary"}},
}

// referencesEnding returns the sources with every line ended by ending.
func referencesEnding(sources map[string]string, ending string) map[string]string {
	ended := map[string]string{}
	for name, source := range sources {
		ended[name] = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\n", ending)
	}
	return ended
}

// Every non-test file compiles on one of the five systems and references the
// guarded set exactly as the list says, by file, declaration and count, with
// LF and with CRLF; every guarded name resolves; no entry of the directory is
// non-Go source.
func TestPackageReferencesSourceContract(t *testing.T) {
	sources, names := admissionReadSources(t), []string{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("cannot list the local cell package directory")
	}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	keys, details := packageReferencesForeign(names), map[string]string{}
	for _, ending := range []string{"\n", "\r\n"} {
		ended := referencesEnding(sources, ending)
		views := referencesCheck(referencesViews{}, referencesAll, ended, packageReferencesGuarded)
		found, counts := packageReferencesContract(views, ended, packageReferencesGuarded, packageReferencesList)
		keys = append(keys, found...)
		maps.Copy(details, counts)
	}
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if strings.HasSuffix(key, ":(*Cell).observePostmaster") {
			t.Log(key, details[key])
			t.Fatal("observePostmaster references differ from the package inventory")
		}
		if strings.HasSuffix(key, ":(*Cell).postmaster") {
			t.Log(key, details[key])
			t.Fatal("postmaster references differ from the package inventory")
		}
		t.Errorf("package references contract key %s%s", key, details[key])
	}
}

const (
	updateNextSource           = "update/next.go"
	updateNextPackage          = "internal/localcell/update"
	updateNextFile             = updateNextPackage + "/next.go"
	updateNextImport           = "github.com/witwave-ai/witself/" + updateNextPackage
	updateFactImport           = updateNextImport + "/bridge"
	updatePrivatePGOriginFile  = "update_private_pg_linux.go"
	updatePrivatePGOriginOwner = "(updateStore).updatePrivatePGOrigin"
	updatePrivatePGLaunchOwner = "(updateStore).updatePrivatePGLaunchedHere"
	updateLandStepPath         = "internal/localcell/" + updateLandStepFile
	updatePGDepartureFile      = "update_pgdepart_linux.go"
	updatePGDepartureFinal     = "(updatePGDeparture).checkUpdatePGDepartureFinal"
)

// Reserve the classifier's declarations in both source guards.
var updateNextDeclarations = sync.OnceValues(func() (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), updateNextSource, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == "init" {
			return nil, errors.New("update classifier declares init")
		}
		if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.VAR {
			for _, spec := range general.Specs {
				if updateSweepInitialization(spec) != "" {
					return nil, errors.New("update classifier calls code at package initialization")
				}
			}
		}
		referencesDeclarations(declaration, func(_ string, node ast.Node) {
			switch declaration := node.(type) {
			case *ast.FuncDecl:
				names[declaration.Name.Name] = true
			case *ast.TypeSpec:
				names[declaration.Name.Name] = true
			case *ast.ValueSpec:
				for _, name := range declaration.Names {
					if name.Name != "_" {
						names[name.Name] = true
					}
				}
			}
		})
	}
	return names, nil
})

// Reserve private helpers within update and match exported names through
// actual update imports. Other packages may have fields of the same spelling.
func updateNextReferences(path string, file *ast.File, names map[string]bool) map[*ast.Ident]bool {
	if path == updateNextFile {
		return nil
	}
	sibling := filepath.ToSlash(filepath.Dir(path)) == updateNextPackage
	return updateNamedReferences(file, names, updateNextImport, sibling)
}

func updateNamedReferences(file *ast.File, names map[string]bool, importedPackage string, sibling bool) map[*ast.Ident]bool {
	qualifiers := map[string]bool{}
	for _, imported := range file.Imports {
		if path, _ := strconv.Unquote(imported.Path.Value); path == importedPackage {
			qualifier := filepath.Base(importedPackage)
			if imported.Name != nil {
				qualifier = imported.Name.Name
			}
			qualifiers[qualifier] = true
		}
	}
	if !sibling && len(qualifiers) == 0 {
		return nil
	}
	refs := make(map[*ast.Ident]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if prefix, ok := node.X.(*ast.Ident); ok && qualifiers[prefix.Name] && node.Sel.IsExported() && names[node.Sel.Name] {
				refs[node.Sel] = true
			}
		case *ast.Ident:
			if names[node.Name] && (sibling || qualifiers["."] && node.IsExported()) {
				refs[node] = true
			}
		}
		return true
	})
	return refs
}

const updateRemainderPath = "internal/localcell/update_remainder_linux.go"
const updateRemainderOwner = "(*updateDisposalSession).settleUpdateRemainder"
const updateBackOutOwner = "(updateStore).backOutUpdate"
const updateAbortReserveOwner = "(updateStore).disposeUpdateAbortReserve"

func updateNextDisposalReference(path, owner, name string) bool {
	if path == updateRemainderPath {
		switch owner {
		case updateBackOutOwner:
			return slices.Contains([]string{"NextExact", "NextNoDisposal", "NextDisposalTicket", "NextDisposalRemoved",
				"NextDisposalDurable", "NextDisposalRemainder", "NextDisposalComplete", "NextRemoveCandidate",
				"NextSyncDisposal", "NextCompleteDisposal"}, name)
		case updateRemainderOwner:
			return name == "NextExact" || name == "NextDisposalRemainder"
		case updateAbortReserveOwner:
			return name == "NextExact" || name == "NextDisposalComplete"
		}
		return false
	}
	if path != "internal/localcell/update_dispose_linux.go" {
		return false
	}
	switch owner {
	case "(*updateDisposalSession).readUpdateDisposal":
		return slices.Contains([]string{"NextProof", "NextDisposal", "NextOther", "NextDisposalOther"}, name)
	case "(*updateDisposalSession).projectUpdateDisposal":
		switch name {
		case "NextProof", "NextDisposal", "NextExact", "NextAbsent", "NextOther", "NextNoDisposal", "NextDisposalTicket",
			"NextDisposalRemoved", "NextDisposalDurable", "NextDisposalRemainder", "NextDisposalComplete", "NextDisposalOther":
			return true
		}
	case "(*updateDisposalSession).settleUpdateDisposal":
		switch name {
		case "NextStep", "NextRemoveCandidate", "NextSyncDisposal", "NextCompleteDisposal":
			return true
		}
	}
	return false
}

func updateNextMarkReference(path, owner, name string) bool {
	switch {
	case path == "internal/localcell/update_mark.go" && owner == "(*Cell).readUpdateMark":
		return slices.Contains([]string{"NextProof", "NextAbsent", "NextOther", "NextExact"}, name)
	case path == "internal/localcell/update_writer.go" && owner == "(*Cell).RemovalBegun":
		return name == "NextExact"
	case path == updateStatusFile && owner == updateStatusLook:
		return name == "NextExact" || name == "NextAbsent"
	case path == updateLandStepPath && owner == updateLandStepOwner:
		return name == "NextAbsent"
	default:
		return false
	}
}

// The status words judge the names of a closed update as the next step does.
// The two readings before them only carry such a name.
func updateStatusNameReference(path, owner, name string) bool {
	switch {
	case path == updateStatusWordsFile && owner == "JudgeUpdateStatus":
		return slices.Contains([]string{"NextVersion", "NextFacts", "NextFenceAbsent", "nextClosed", "NextOriginal", "NextResult", "NextDone"}, name)
	case path == updateStatusTrustFile && owner == updateStatusObserve, path == updateStatusRunFile && owner == "readStatus":
		return name == "NextVersion"
	default:
		return false
	}
}

func updateDiscardRunReference(path, owner, name string) bool {
	switch {
	case path == updateRunForwardLinux && owner == "FinishCommitted":
		return name == "UpdateSession" || name == "NextCommand"
	case path == updateRunForwardLinux && owner == "commandForwardCalls":
		return slices.Contains([]string{"UpdateSession", "UpdateHandoffSettlement", "SettledHandoff", "ObserveNames",
			"ReadUpdateSelection", "ProjectEntry", "ProjectBinding", "Selection", "NextAsker", "NextFacts", "NextOtherSelection", "NextCommit", "NextExact", "NextCommand"}, name)
	case path == updateRunReconcileLinux && owner == "Reconcile":
		return name == "UpdateSession" || name == "NextCommand"
	case path == updateRunStartLinux && owner == "RecoverStart":
		return slices.Contains([]string{"UpdateSession", "SettleHandoff", "ObserveNames", "ReadUpdateSelection", "UpdateSelectionInput"}, name)
	case path == updateRunReconcileFile && owner == "ReplacedRelease":
		return name == "NextOpen"
	case path == updateRunApplyFile && slices.Contains([]string{"Apply", "DiscardAndAbort", "apply"}, owner):
		return name == "UpdateSession"
	case path == updateRunApplyFile && owner == "discardAndAbort":
		return name == "UpdateSession" || name == "NextOpen" || name == "DiscardReadHappened" || name == "DiscardNothingToDiscard"
	case path == updateRunEndingFile && owner == "EndingOf":
		return slices.Contains([]string{"NextOpen", "NextAbsent", "NextExact", "NextHold", "DiscardReadHappened"}, name)
	case path == updateRunFinishFile && owner == "Finish":
		return slices.Contains([]string{"UpdateSession", "LookIdleNames", "ReadUpdateSelection", "NextOperation", "NextClosedAbort", "NextClosedForward"}, name)
	case path == updateRunResultFile && owner == "finalReadings":
		return name == "NextOperation"
	case path == updateRunResultFile && owner == "finish":
		return name == "NextOpen" || name == "NextFenceAbsent"
	case path != updateDiscardRunFile:
		return false
	}
	switch owner {
	case "DiscardResult":
		return name == "UpdateSwitchResult" || name == "UpdateHandoffSettlement"
	case "Discard":
		return slices.Contains([]string{"UpdateSession", "FaultBound", "UpdateSwitchUnproved", "UpdateSwitchReplaced", "UpdateSwitchNotReplaced",
			"NextAbsent", "NextExact", "NextOpen", "NextFenceExact"}, name)
	case "ReadDiscarded":
		return name == "UpdateSession" || name == "NextOpen"
	case "settleDiscardHandoff":
		return slices.Contains([]string{"UpdateSession", "UpdateHandoffSettlement", "SettleHandoff", "SettledHandoff"}, name)
	case "switchHandoff":
		return name == "DecodeSavedHandoff"
	default:
		return false
	}
}

func updateRunSwitchReference(path, owner, name string) bool {
	if path != updateRunSwitchFile {
		return false
	}
	switch name {
	case "commitTarget":
		return owner == "CommitTarget"
	case "applySwitchRound":
		return owner == "commitTarget"
	case "judgeSwitchCommit", "switchPublication":
		return owner == "applySwitchRound"
	case "UpdateSession":
		return owner == "CommitTarget" || owner == "commitTarget" || owner == "applySwitchRound"
	case "ProveCandidate":
		return owner == "commitTarget"
	case "PublishActivationIntent", "PublishActivationCommit", "SettleHandoff":
		return owner == "applySwitchRound"
	case "UpdateSwitchResult":
		return owner == "CommitTargetResult" || owner == "switchPublication"
	case "UpdateSwitchReplaced", "UpdateSwitchNotReplaced":
		return owner == "switchPublication"
	case "UpdateHandoffSettlement", "SettledHandoff":
		return owner == "judgeSwitchCommit"
	}
	return false
}

func updateRunDriverReference(path, owner, name string) bool {
	if path != updateRunDriverFile {
		return false
	}
	switch name {
	case "CommitTarget", "FinishCommitted", "Reconcile", "UpdateSession", "SettleHandoff":
		return owner == "sessionSteps"
	case "UpdateHandoffSettlement":
		return owner == "driverSteps"
	case "UpdateStageRequest":
		return owner == "driveUpdate"
	case "UpdateSwitchResult", "UpdateSwitchUnproved":
		return owner == "publicationUnproved"
	}
	return false
}

func checkUpdateSwitchPublications(report func(string, ...any), fset *token.FileSet, file *ast.File) {
	counts := map[string]int{"PublishActivationIntent": 0, "PublishActivationCommit": 0}
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		if _, tracked := counts[id.Name]; !tracked {
			return true
		}
		counts[id.Name]++
		selector, selects := stack[len(stack)-1].(*ast.SelectorExpr)
		var direct bool
		if selects && selector.Sel == id {
			call, invokes := stack[len(stack)-2].(*ast.CallExpr)
			direct = invokes && call.Fun == selector
		}
		if !direct {
			report("%s: %s must be a direct publication call", fset.PositionFor(id.Pos(), false), id.Name)
		}
		for _, parent := range stack {
			switch parent.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				report("%s: %s must stand outside loops", fset.PositionFor(id.Pos(), false), id.Name)
				return true
			}
		}
		return true
	})
	for _, name := range []string{"PublishActivationIntent", "PublishActivationCommit"} {
		if counts[name] != 1 {
			report("%s: %s has %d references, want one", fset.PositionFor(file.Pos(), false), name, counts[name])
		}
	}
}

func TestUpdateSwitchRunReferenceFixtures(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	for _, row := range []struct{ owner, member string }{
		{"CommitTarget", "commitTarget"},
		{"commitTarget", "applySwitchRound"},
		{"applySwitchRound", "judgeSwitchCommit"},
		{"applySwitchRound", "switchPublication"},
		{"CommitTarget", "UpdateSession"},
		{"commitTarget", "UpdateSession"},
		{"commitTarget", "ProveCandidate"},
		{"applySwitchRound", "UpdateSession"},
		{"applySwitchRound", "PublishActivationIntent"},
		{"applySwitchRound", "PublishActivationCommit"},
		{"applySwitchRound", "SettleHandoff"},
		{"CommitTargetResult", "UpdateSwitchResult"},
		{"switchPublication", "UpdateSwitchResult"},
		{"switchPublication", "UpdateSwitchReplaced"},
		{"switchPublication", "UpdateSwitchNotReplaced"},
		{"judgeSwitchCommit", "UpdateHandoffSettlement"},
		{"judgeSwitchCommit", "SettledHandoff"},
	} {
		t.Run(row.owner+"/"+row.member, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				for _, owner := range []string{row.owner, "wrongOwner"} {
					source := "package run\nfunc " + owner + "() { _ = value." + row.member + " }\n"
					file, err := parses.parse(updateRunSwitchFile, strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
					if err != nil {
						t.Fatal(err)
					}
					decl := file.Decls[0].(*ast.FuncDecl)
					selection := decl.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.SelectorExpr)
					if got := updateRunSwitchReference(updateRunSwitchFile, decl.Name.Name, selection.Sel.Name); got != (owner == row.owner) {
						t.Errorf("line ending %q: %s permission for %s = %v", ending, owner, row.member, got)
					}
				}
			}
		})
	}
}

func TestUpdateDriverRunReferenceFixtures(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	for _, row := range []struct{ owner, wrong, member string }{
		{"sessionSteps", "driveUpdate", "CommitTarget"},
		{"sessionSteps", "driveUpdate", "FinishCommitted"},
		{"sessionSteps", "driveUpdate", "Reconcile"},
		{"sessionSteps", "driveUpdate", "UpdateSession"},
		{"sessionSteps", "driveUpdate", "SettleHandoff"},
		{"driverSteps", "driveUpdate", "UpdateHandoffSettlement"},
		{"driveUpdate", "sessionSteps", "UpdateStageRequest"},
		{"publicationUnproved", "driveUpdate", "UpdateSwitchResult"},
		{"publicationUnproved", "driveUpdate", "UpdateSwitchUnproved"},
	} {
		t.Run(row.owner+"/"+row.member, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				for _, owner := range []string{row.owner, row.wrong} {
					source := "package run\nfunc " + owner + "() { _ = value." + row.member + " }\n"
					file, err := parses.parse(updateRunDriverFile, strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
					if err != nil {
						t.Fatal(err)
					}
					decl := file.Decls[0].(*ast.FuncDecl)
					selection := decl.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.SelectorExpr)
					if got := updateRunDriverReference(updateRunDriverFile, decl.Name.Name, selection.Sel.Name); got != (owner == row.owner) {
						t.Errorf("line ending %q: %s permission for %s = %v", ending, owner, row.member, got)
					}
				}
			}
			if updateRunDriverReference(updateRunApplyFile, row.owner, row.member) {
				t.Errorf("another file can use %s", row.member)
			}
		})
	}
}

func TestUpdateSwitchRunPublicationFixtures(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	for _, moment := range []string{"Intent", "Commit"} {
		member := "PublishActivation" + moment
		call := "session." + member + "()"
		const body = "package run\nfunc applySwitchRound() {\n session.PublishActivationIntent()\n session.PublishActivationCommit()\n}\n"
		for _, row := range []struct{ name, replacement, want string }{
			{"direct", call, ""},
			{"missing", "", member + " has 0 references, want one"},
			{"duplicate", call + "\n" + call, member + " has 2 references, want one"},
			{"loop", "for { " + call + " }", member + " must stand outside loops"},
			{"range", "for range inputs { " + call + " }", member + " must stand outside loops"},
			{"value", "_ = session." + member, member + " must be a direct publication call"},
		} {
			t.Run(moment+"/"+row.name, func(t *testing.T) {
				for _, ending := range []string{"\n", "\r\n"} {
					source := strings.ReplaceAll(strings.Replace(body, call, row.replacement, 1), "\n", ending)
					file, err := parses.parse(updateRunSwitchFile, source, parser.SkipObjectResolution)
					if err != nil {
						t.Fatal(err)
					}
					var diagnostics []string
					checkUpdateSwitchPublications(func(format string, args ...any) {
						diagnostics = append(diagnostics, fmt.Sprintf(format, args...))
					}, sourceFileSet, file)
					if row.want == "" && len(diagnostics) == 0 || len(diagnostics) == 1 && strings.HasSuffix(diagnostics[0], ": "+row.want) {
						continue
					}
					t.Errorf("line ending %q: want only %q, got %v", ending, row.want, diagnostics)
				}
			})
		}
	}
}

func updateNextPhysicalReference(path, owner, name string) bool {
	switch {
	case path == updateCommandPortLocal && owner == "Physical":
		return name == "NextFacts"
	case path == updateRecoveryPortFile && owner == "Recovery":
		return name == "NextSelection"
	case path == updateCommandPortLocal && owner == "Final":
		return name == "NextOperation"
	case path == updateCommandFinalFile && owner == "(*updateCommandScope).readCommandFinal":
		return name == "NextAbsent" || name == "NextFenceAbsent"
	case path == updateRunFactsFile && owner == "readPhysical":
		return name == "NextFacts" || name == "NextSelection"
	case path == updatePhysicalFile && owner == "(*updateCommandScope).readCommandPhysical":
		return name == "NextSelection"
	case path == updatePhysicalFile && owner == updatePhysicalObserveOwner:
		return slices.Contains([]string{"NextSelection", "NextFacts", "NextAbsent", "NextExact", "NextFenceExact",
			"NextCommit", "NextUntouched", "NextPrestaged", "NextStaged", "NextDiscarded", "NextPrivatePG"}, name)
	case path == updatePhysicalFile && owner == "(*updateCommandScope).readClosedUpdateDirection":
		return slices.Contains([]string{"NextOperation", "NextClosedAbort", "NextClosedForward"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalTerminal":
		return slices.Contains([]string{"NextProof", "NextAbsent", "NextExact"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalData":
		return slices.Contains([]string{"NextExact", "NextAbsent", "NextOther", "NextOtherLayout", "NextOriginal"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalLayout":
		return slices.Contains([]string{"NextLayout", "NextOtherLayout", "NextSourceLayout", "NextFirstMove", "NextSecondMove"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalCandidate":
		return slices.Contains([]string{"NextLayout", "NextCandidate", "NextOtherLayout", "NextNoCandidate", "NextPartial", "NextSecondMove", "NextClean", "NextDirty"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalSQL":
		return slices.Contains([]string{"NextProof", "NextExact", "NextAbsent", "NextOther"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalSettings":
		return slices.Contains([]string{"NextProof", "NextExact", "NextPending"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalReference":
		return slices.Contains([]string{"NextVersion", "NextProof", "NextResult", "NextOriginal", "NextMissingVersion", "NextOtherVersion", "NextPending", "NextExact"}, name)
	case path == updatePhysicalFile && owner == "(*updateDisposalSession).readUpdatePhysicalNames":
		return slices.Contains([]string{"NextLayout", "NextVersion", "NextProof", "NextSourceLayout", "NextSecondMove",
			"NextOriginal", "NextResult", "NextEqual", "NextOtherVersion", "NextPending", "NextExact"}, name)
	case path == updatePhysicalFile && owner == "(updateStore).readUpdatePhysicalReserve":
		return slices.Contains([]string{"NextProof", "NextAbsent", "NextExact", "NextOther", "NextPending"}, name)
	case path == updatePhysicalFile && owner == "updatePhysicalPrograms":
		return slices.Contains([]string{"NextPrograms", "NextNever", "NextRecoveryPending", "NextRestricted", "NextPrivatePG", "NextDeparted", "NextDepartureUnproved"}, name)
	default:
		return false
	}
}

// The settling step takes the judge's answer. Only its own four steps are named.
// The loop above it names the two steps that only a command may take.
func updateNextSettlementReference(path, owner, name string) bool {
	switch {
	case path == updateCommandPortLocal && owner == "Settlement":
		return name == "NextStep" || name == "NextReason"
	case path == updateRecoveryPortFile && owner == "Recovery", path == updateSettlementFile && owner == "(*updateCommandScope).settleCommandUpdate":
		return name == "NextFacts"
	case path == updateSettlementFile && owner == updateSettlementOwner:
		return slices.Contains([]string{"NextFacts", "NextUpdateStep", "NextCommand", "NextCommit", "NextDisposeReserve",
			"NextPublishForwardTerminal", "NextPublishAbortTerminal", "NextRemoveFence"}, name)
	case path == updateRunSettleFile && owner == "settleCalls":
		return name == "NextFacts"
	case path == updateRunSettleFile && owner == "settle":
		return slices.Contains([]string{"NextCommand", "NextCommit", "NextOtherSelection", "NextOriginal", "NextResult",
			"NextWriteEntry", "NextWriteBinding"}, name)
	default:
		return false
	}
}

// The forward step names the judge, the answers of its own arms and no others.
func updateNextForwardReference(path, owner, name string) bool {
	switch {
	case path == updateCommandPortLocal && owner == "Forwarded":
		return name == "NextStep" || name == "NextReason"
	case path == updateForwardFile && owner == "(*updateCommandScope).forwardCommandUpdate":
		return name == "NextFacts"
	case path == updateForwardFile && owner == "updateForwardRoomWork":
		return name == "NextStep" || name == "NextLayout" || name == "NextVersion"
	case path == updateForwardFile && owner == updateForwardOwner:
		return slices.Contains([]string{"NextFacts", "NextUpdateStep", "NextCommand", "NextUnfinished", "NextAppendCommit", "NextEndRestricted",
			"NextEndPrivatePG", "NextPersistSQL", "NextRecoverCandidate", "NextRestoreSettings", "NextPublishTicket", "NextMoveSource", "NextAppendLanding", "NextReleaseReserve", "NextExact"}, name)
	case path == updateForwardFile && owner == "(*updateCommandScope).appendCommandSwitchCommit":
		return name == "NextAppendCommit"
	case path == updateForwardFile && owner == "updateForwardArm":
		return slices.Contains([]string{"NextStep", "NextSelection", "NextCommit", "NextUnfinished", "NextAppendCommit", "NextEndRestricted",
			"NextEndPrivatePG", "NextPersistSQL", "NextRecoverCandidate", "NextRestoreSettings", "NextPublishTicket", "NextMoveSource", "NextSyncSource", "NextMoveCandidate", "NextSyncCandidate",
			"NextPublishManifest", "NextAdvanceReference", "NextSyncReference", "NextAppendLanding", "NextReleaseReserve"}, name)
	case path == updateForwardBudgetFile && owner == "updateForwardRoomDemand":
		return slices.Contains([]string{"NextAppendCommit", "NextAppendLanding", "NextPublishTicket", "NextMoveSource", "NextSyncSource",
			"NextMoveCandidate", "NextSyncCandidate", "NextPublishManifest", "NextAdvanceReference", "NextSyncReference", "NextSourceLayout",
			"NextOriginal", "NextPersistSQL", "NextRecoverCandidate"}, name)
	case path == updateRunForwardFile && owner == "forwardCalls":
		return name == "NextFacts"
	case path == updateRunForwardFile && owner == "forward":
		return slices.Contains([]string{"NextOpen", "NextReleaseReserve", "NextCommit", "NextDisposeReserve", "NextPublishForwardTerminal",
			"NextRemoveFence", "NextWriteEntry", "NextWriteBinding"}, name)
	case path == updateRunReconcileFile && owner == "Reconciled":
		return name == "NextSelection"
	case path == updateRunReconcileFile && owner == "reconcileCalls":
		return name == "NextFacts"
	case path == updateRunReconcileFile && owner == "reconcile":
		return slices.Contains([]string{"NextFacts", "NextVersion", "NextExact", "NextOtherSelection", "NextOriginal", "NextResult",
			"NextUntouched", "NextPrestaged", "NextStaged", "NextDiscarded", "NextRecordAbort", "NextEndRestricted", "NextEndPrivatePG",
			"NextPublishDisposal", "NextRemoveCandidate", "NextSyncDisposal", "NextCompleteDisposal", "NextSettleRemainder",
			"NextDisposeReserve", "NextWriteEntry", "NextWriteBinding", "NextPublishAbortTerminal", "NextRemoveFence"}, name)
	case path == updateRunStartFile && owner == "canContinueStart":
		return slices.Contains([]string{"NextExact", "NextAbsent", "NextFenceAbsent", "NextNoOperation", "NextTornOpener"}, name)
	case path == updateRunStartFile && owner == "recoveryWhileWorking":
		return name == "NextFacts"
	case path == updateRunStartLinux && owner == "RecoverStart":
		return name == "NextHost"
	default:
		return false
	}
}

// updateSettledLiteral finds the one literal that the settling step passes on
// directly, as the fourth argument of its one call. Every other maker stays a
// production reference, and a second call allows none.
func updateSettledLiteral(path, owner string, function *ast.FuncDecl) *ast.Ident {
	if path != updateSettlementFile || owner != updateSettlementOwner || function == nil {
		return nil
	}
	var found *ast.Ident
	calls := 0
	ast.Inspect(function, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "advanceUpdateTerminal" && len(call.Args) == 6 {
			calls++
			if literal, ok := call.Args[3].(*ast.CompositeLit); ok {
				found, _ = literal.Type.(*ast.Ident)
			}
		}
		return true
	})
	if calls != 1 {
		return nil
	}
	return found
}

func updateNextOpeningReference(path, owner, name string) bool {
	switch {
	case path == updateCommandPortLocal && owner == "Opening":
		return slices.Contains([]string{"NextProof", "NextOperation", "NextFence", "NextCount"}, name)
	case path == "internal/localcell/"+updatePrefixFile && owner == "(*Cell).readUpdateOpening":
		return slices.Contains([]string{"NextCount", "NextAbsent", "NextExact", "NextPending", "NextFenceAbsent", "NextFenceForeign",
			"NextForeign", "NextTornOpener", "NextOpen", "NextNoOperation", "NextFenceUnsynced", "NextFenceExact", "NextUnlinked"}, name)
	case path == "internal/localcell/"+updatePrefixFile && owner == "(*updateCommandScope).settleCommandOpening":
		return slices.Contains([]string{"NextFenceAbsent", "NextPending", "NextFacts", "NextUpdateStep", "NextSyncPrefix", "NextReplayFence", "NextSyncFence"}, name)
	case path == updateNormalizeFile && owner == "checkDiscard":
		return slices.Contains([]string{"NextAbsent", "NextFenceAbsent", "NextNoOperation", "NextOpen"}, name)
	case path == updateRunAdmissionFile && owner == "classifyAdmissionOpening":
		return slices.Contains([]string{"NextAbsent", "NextExact", "NextNoOperation", "NextOpen", "NextTornOpener", "NextForeign", "NextFenceAbsent"}, name)
	default:
		return false
	}
}

func updateNextPrivatePGReference(path, owner, name string) bool {
	if path == updateMigrationAttemptPath && owner == "(updateStore).checkHeldUpdateProgress" {
		return name == "NextExact"
	}
	if path != "internal/localcell/"+updatePrivatePGOriginFile {
		return false
	}
	switch owner {
	case updatePrivatePGLaunchOwner:
		return name == "NextExact"
	case updatePrivatePGOriginOwner:
		return slices.Contains([]string{"NextProof", "NextExact", "NextAbsent", "NextOther"}, name)
	default:
		return false
	}
}

// The departure callback may compare the origin reader's result. It must
// neither name its type nor produce another classifier value.
func updatePGDepartureOriginComparisons(path, owner string, node ast.Node) map[*ast.Ident]bool {
	if path != "internal/localcell/"+updatePGDepartureFile || owner != updatePGDepartureFinal {
		return nil
	}
	comparisons := map[*ast.Ident]bool{}
	for child := range ast.Preorder(node) {
		comparison, ok := child.(*ast.BinaryExpr)
		if !ok || types.ExprString(comparison.X) != "origin" {
			continue
		}
		constant, ok := comparison.Y.(*ast.SelectorExpr)
		if ok && (comparison.Op == token.NEQ && (constant.Sel.Name == "NextExact" || constant.Sel.Name == "NextAbsent") ||
			comparison.Op == token.EQL && constant.Sel.Name == "NextAbsent") {
			comparisons[constant.Sel] = true
		}
	}
	return comparisons
}

func TestUpdateMarkNextReferenceFixtures(t *testing.T) {
	const file = "internal/localcell/update_mark.go"
	const read = "(*Cell).readUpdateMark"
	const writer = "internal/localcell/update_writer.go"
	const begun = "(*Cell).RemovalBegun"
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{file, read, "NextProof", true},
		{file, read, "NextFacts", false},
		{file, "(*Cell).Start", "NextProof", false},
		{writer, begun, "NextExact", true},
		{writer, begun, "NextAbsent", false},
		{writer, "(*Cell).RemovalAllows", "NextExact", false},
		{updateLandStepPath, updateLandStepOwner, "NextAbsent", true},
		{updateLandStepPath, updateLandStepOwner, "NextExact", false},
		{updateLandStepPath, "(updateStore).landUpdateData", "NextAbsent", false},
		{updateStatusFile, updateStatusLook, "NextExact", true},
		{updateStatusFile, updateStatusLook, "NextAbsent", true},
		{updateStatusFile, updateStatusLook, "NextOther", false},
		{updateStatusFile, "(*Cell).readUpdateStatusRecords", "NextExact", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextMarkReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("mark classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateStatusNameReferenceFixtures(t *testing.T) {
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextVersion", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextFacts", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextFenceAbsent", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "nextClosed", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextOriginal", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextResult", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextDone", true},
		{updateStatusWordsFile, "JudgeUpdateStatus", "NextUpdateStep", false},
		{updateStatusWordsFile, "StatusReading", "NextVersion", false},
		{updateNextPackage + "/pair.go", "JudgeUpdateStatus", "NextVersion", false},
		{updateStatusTrustFile, updateStatusObserve, "NextVersion", true},
		{updateStatusTrustFile, updateStatusObserve, "NextOriginal", false},
		{updateStatusTrustFile, "viewUpdateStatus", "NextVersion", false},
		{updateStatusRunFile, "readStatus", "NextVersion", true},
		{updateStatusRunFile, "readStatus", "NextDone", false},
		{updateStatusRunFile, "ReadStatus", "NextVersion", false},
		{updateDiscardRunFile, "readStatus", "NextVersion", false},
	} {
		t.Run(row.path+"/"+row.owner+"/"+row.name, func(t *testing.T) {
			if got := updateStatusNameReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("status name reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateDiscardRunReferenceRows(t *testing.T) {
	for _, name := range []string{"UpdateSession", "UpdateHandoffSettlement", "SettledHandoff", "ObserveNames",
		"ReadUpdateSelection", "ProjectEntry", "ProjectBinding", "Selection", "NextAsker", "NextFacts", "NextOtherSelection", "NextCommit", "NextExact", "NextCommand"} {
		t.Run("forward_"+name, func(t *testing.T) {
			if !updateDiscardRunReference(updateRunForwardLinux, "commandForwardCalls", name) {
				t.Fatalf("commandForwardCalls cannot use %s", name)
			}
			if updateDiscardRunReference(updateRunForwardLinux, "otherFunction", name) ||
				updateDiscardRunReference(updateDiscardRunFile, "commandForwardCalls", name) {
				t.Fatalf("%s is admitted for a foreign owner or file", name)
			}
		})
	}
	for _, name := range []string{"UpdateSession", "SettleHandoff", "ObserveNames", "ReadUpdateSelection", "UpdateSelectionInput"} {
		for _, row := range []struct {
			path, owner string
			allowed     bool
		}{
			{updateRunStartLinux, "RecoverStart", true},
			{updateRunStartLinux, "otherFunction", false},
			{updateRunStartFile, "RecoverStart", false},
		} {
			t.Run(name+"/"+row.path+"/"+row.owner, func(t *testing.T) {
				if got := updateDiscardRunReference(row.path, row.owner, name); got != row.allowed {
					t.Fatalf("trust reference allowed = %v, want %v", got, row.allowed)
				}
			})
		}
	}
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateDiscardRunFile, "DiscardResult", "UpdateSwitchResult", true},
		{updateDiscardRunFile, "DiscardResult", "UpdateHandoffSettlement", true},
		{updateDiscardRunFile, "Discard", "UpdateSession", true},
		{updateDiscardRunFile, "Discard", "FaultBound", true},
		{updateDiscardRunFile, "Discard", "UpdateSwitchUnproved", true},
		{updateDiscardRunFile, "Discard", "UpdateSwitchReplaced", true},
		{updateDiscardRunFile, "Discard", "UpdateSwitchNotReplaced", true},
		{updateDiscardRunFile, "Discard", "NextAbsent", true},
		{updateDiscardRunFile, "Discard", "NextExact", true},
		{updateDiscardRunFile, "Discard", "NextOpen", true},
		{updateDiscardRunFile, "Discard", "NextFenceExact", true},
		{updateDiscardRunFile, "ReadDiscarded", "UpdateSession", true},
		{updateDiscardRunFile, "ReadDiscarded", "NextOpen", true},
		{updateDiscardRunFile, "settleDiscardHandoff", "UpdateSession", true},
		{updateDiscardRunFile, "settleDiscardHandoff", "UpdateHandoffSettlement", true},
		{updateDiscardRunFile, "settleDiscardHandoff", "SettleHandoff", true},
		{updateDiscardRunFile, "settleDiscardHandoff", "SettledHandoff", true},
		{updateDiscardRunFile, "switchHandoff", "DecodeSavedHandoff", true},
		{updateRunForwardLinux, "FinishCommitted", "UpdateSession", true},
		{updateRunForwardLinux, "FinishCommitted", "NextCommand", true},
		{updateRunForwardLinux, "otherFunction", "NextCommand", false},
		{updateRunForwardFile, "FinishCommitted", "NextCommand", false},
		{updateRunForwardLinux, "FinishCommitted", "ObserveNames", false},
		{updateRunReconcileLinux, "Reconcile", "UpdateSession", true},
		{updateRunReconcileLinux, "Reconcile", "NextCommand", true},
		{updateRunReconcileLinux, "otherFunction", "NextCommand", false},
		{updateRunReconcileFile, "Reconcile", "NextCommand", false},
		{updateRunReconcileLinux, "Reconcile", "ObserveNames", false},
		{updateRunReconcileLinux, "otherFunction", "UpdateSession", false},
		{updateRunReconcileFile, "Reconcile", "UpdateSession", false},
		{updateRunReconcileFile, "ReplacedRelease", "NextOpen", true},
		{updateRunReconcileFile, "otherFunction", "NextOpen", false},
		{updateRunApplyFile, "Apply", "UpdateSession", true},
		{updateRunApplyFile, "DiscardAndAbort", "UpdateSession", true},
		{updateRunApplyFile, "apply", "UpdateSession", true},
		{updateRunApplyFile, "discardAndAbort", "UpdateSession", true},
		{updateRunApplyFile, "otherFunction", "UpdateSession", false},
		{updateRunApplyFile, "discardAndAbort", "NextOpen", true},
		{updateRunApplyFile, "discardAndAbort", "DiscardReadHappened", true},
		{updateRunApplyFile, "discardAndAbort", "DiscardNothingToDiscard", true},
		{updateRunApplyFile, "otherFunction", "NextOpen", false},
		{updateRunApplyFile, "otherFunction", "DiscardReadHappened", false},
		{updateRunApplyFile, "otherFunction", "DiscardNothingToDiscard", false},
		{updateDiscardRunFile, "Discard", "NextUpdateStep", false},
		{updateDiscardRunFile, "ReadDiscarded", "FaultBound", false},
		{updateStageRunFile, "Discard", "FaultBound", false},
		{updateRunEndingFile, "EndingOf", "NextOpen", true},
		{updateRunEndingFile, "EndingOf", "NextAbsent", true},
		{updateRunEndingFile, "EndingOf", "NextExact", true},
		{updateRunEndingFile, "EndingOf", "NextHold", true},
		{updateRunEndingFile, "EndingOf", "DiscardReadHappened", true},
		{updateRunEndingFile, "EndingOf", "NextCommit", false},
		{updateRunEndingFile, "otherFunction", "NextOpen", false},
		{updateRunEndingFile, "otherFunction", "DiscardReadHappened", false},
		{updateRunFinishFile, "Finish", "UpdateSession", true},
		{updateRunFinishFile, "Finish", "LookIdleNames", true},
		{updateRunFinishFile, "Finish", "ReadUpdateSelection", true},
		{updateRunFinishFile, "Finish", "NextOperation", true},
		{updateRunFinishFile, "Finish", "NextClosedAbort", true},
		{updateRunFinishFile, "Finish", "NextClosedForward", true},
		{updateRunFinishFile, "Finish", "RestoreIdleNames", false},
		{updateRunFinishFile, "Finish", "ProjectEntry", false},
		{updateRunFinishFile, "Finish", "ProjectBinding", false},
		{updateRunFinishFile, "Finish", "FaultBound", false},
		{updateRunFinishFile, "finish", "LookIdleNames", false},
		{updateRunResultFile, "Finish", "LookIdleNames", false},
		{updateRunResultFile, "finalReadings", "NextOperation", true},
		{updateRunResultFile, "finish", "NextOpen", true},
		{updateRunResultFile, "finish", "NextFenceAbsent", true},
		{updateRunResultFile, "finish", "NextUpdateStep", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateDiscardRunReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("discard driver reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdatePhysicalNextReferenceFixtures(t *testing.T) {
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateCommandPortLocal, "Physical", "NextFacts", true},
		{updateCommandPortLocal, "Physical", "NextSelection", false},
		{updateCommandPortLocal, "Local", "NextSelection", false},
		{updateCommandPortLocal, "Local", "NextFacts", false},
		{updateRecoveryPortFile, "Recovery", "NextSelection", true},
		{updateRecoveryPortFile, "Recovery", "NextFacts", false},
		{updatePhysicalFile, "(*updateCommandScope).readCommandPhysical", "NextSelection", true},
		{updatePhysicalFile, "(*updateCommandScope).readCommandPhysical", "NextFacts", false},
		{updatePhysicalFile, updatePhysicalObserveOwner, "NextFacts", true},
		{updatePhysicalFile, updatePhysicalObserveOwner, "NextCommit", true},
		{updatePhysicalFile, updatePhysicalObserveOwner, "NextUpdateStep", false},
		{updateCommandFile, updatePhysicalObserveOwner, "NextFacts", false},
		{updatePhysicalFile, "(*updateCommandScope).readClosedUpdateDirection", "NextClosedAbort", true},
		{updatePhysicalFile, "(*updateCommandScope).readClosedUpdateDirection", "NextAbsent", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalTerminal", "NextProof", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalTerminal", "NextOther", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalData", "NextOriginal", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalData", "NextSourceLayout", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalLayout", "NextSourceLayout", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalLayout", "NextPartial", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalCandidate", "NextPartial", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalCandidate", "NextWhole", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalSQL", "NextAbsent", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalSQL", "NextPending", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalSettings", "NextPending", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalSettings", "NextAbsent", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalReference", "NextMissingVersion", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalReference", "NextEqual", false},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalNames", "NextEqual", true},
		{updatePhysicalFile, "(*updateDisposalSession).readUpdatePhysicalNames", "NextMissingVersion", false},
		{updatePhysicalFile, "(updateStore).readUpdatePhysicalReserve", "NextPending", true},
		{updatePhysicalFile, "(updateStore).readUpdatePhysicalReserve", "NextOther", true},
		{updatePhysicalFile, "(updateStore).readUpdatePhysicalReserve", "NextReleaseReserve", false},
		{updatePhysicalFile, updatePhysicalObserveOwner, "NextPending", false},
		{updatePhysicalFile, "updatePhysicalPrograms", "NextDepartureUnproved", true},
		{updatePhysicalFile, "updatePhysicalPrograms", "NextCommit", false},
		{updateRunFactsFile, "readPhysical", "NextFacts", true},
		{updateRunFactsFile, "readPhysical", "NextSelection", true},
		{updateRunFactsFile, "readPhysical", "NextCommit", false},
		{updateRunFactsFile, "otherReader", "NextFacts", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextPhysicalReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("physical classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateSettlementNextReferenceFixtures(t *testing.T) {
	const entrance = "(*updateCommandScope).settleCommandUpdate"
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateCommandPortLocal, "Settlement", "NextStep", true},
		{updateCommandPortLocal, "Settlement", "NextReason", true},
		{updateCommandPortLocal, "Settlement", "NextFacts", false},
		{updateCommandPortLocal, "Local", "NextStep", false},
		{updateRecoveryPortFile, "Recovery", "NextFacts", true},
		{updateRecoveryPortFile, "Recovery", "NextStep", false},
		{updateSettlementFile, updateSettlementOwner, "NextUpdateStep", true},
		{updateSettlementFile, updateSettlementOwner, "NextRemoveFence", true},
		{updateSettlementFile, updateSettlementOwner, "NextReplayFence", false},
		{updateSettlementFile, updateSettlementOwner, "NextCloseOperation", false},
		{updateSettlementFile, updateSettlementOwner, "NextHost", false},
		{updateSettlementFile, entrance, "NextFacts", true},
		{updateSettlementFile, entrance, "NextUpdateStep", false},
		{updateCommandFile, updateSettlementOwner, "NextUpdateStep", false},
		{updateRunSettleFile, "settleCalls", "NextFacts", true},
		{updateRunSettleFile, "settleCalls", "NextWriteEntry", false},
		{updateRunSettleFile, "settle", "NextCommand", true},
		{updateRunSettleFile, "settle", "NextCommit", true},
		{updateRunSettleFile, "settle", "NextOtherSelection", true},
		{updateRunSettleFile, "settle", "NextOriginal", true},
		{updateRunSettleFile, "settle", "NextResult", true},
		{updateRunSettleFile, "settle", "NextWriteEntry", true},
		{updateRunSettleFile, "settle", "NextWriteBinding", true},
		{updateRunSettleFile, "settle", "NextUpdateStep", false},
		{updateRunSettleFile, "settle", "NextDisposeReserve", false},
		{updateRunSettleFile, "otherLoop", "NextWriteEntry", false},
		{updateNormalizeFile, "settle", "NextWriteEntry", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextSettlementReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("settlement classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateForwardNextReferenceFixtures(t *testing.T) {
	const entrance, arm = "(*updateCommandScope).forwardCommandUpdate", "updateForwardArm"
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateCommandPortLocal, "Forwarded", "NextStep", true},
		{updateCommandPortLocal, "Forwarded", "NextReason", true},
		{updateCommandPortLocal, "Forwarded", "NextFacts", false},
		{updateForwardFile, entrance, "NextFacts", true},
		{updateForwardFile, entrance, "NextUpdateStep", false},
		{updateForwardFile, "updateForwardRoomWork", "NextStep", true},
		{updateForwardFile, "updateForwardRoomWork", "NextLayout", true},
		{updateForwardFile, "updateForwardRoomWork", "NextVersion", true},
		{updateForwardFile, "updateForwardRoomWork", "NextCommit", false},
		{updateForwardFile, updateForwardOwner, "NextUpdateStep", true},
		{updateForwardFile, updateForwardOwner, "NextAppendLanding", true},
		{updateForwardFile, updateForwardOwner, "NextReleaseReserve", true},
		{updateForwardFile, updateForwardOwner, "NextExact", true},
		{updateForwardFile, updateForwardOwner, "NextRecordAbort", false},
		{updateForwardFile, updateForwardOwner, "NextWriteEntry", false},
		{updateForwardFile, updateForwardOwner, "NextHost", false},
		{updateForwardFile, "(*updateCommandScope).appendCommandSwitchCommit", "NextAppendCommit", true},
		{updateForwardFile, "(*updateCommandScope).appendCommandSwitchCommit", "NextUpdateStep", false},
		{updateForwardFile, arm, "NextCommit", true},
		{updateForwardFile, arm, "NextSyncReference", true},
		{updateForwardFile, arm, "NextUpdateStep", false},
		{updateForwardFile, arm, "NextReleaseReserve", true},
		{updateForwardFile, arm, "NextPersistSQL", true},
		{updateForwardFile, arm, "NextRecoverCandidate", true},
		{updateForwardFile, updateForwardOwner, "NextPersistSQL", true},
		{updateForwardFile, updateForwardOwner, "NextRecoverCandidate", true},
		{updateForwardFile, "(*updateCommandScope).departCommandPostgres", "NextEndRestricted", false},
		{updateSettlementFile, updateForwardOwner, "NextUpdateStep", false},
		{updateForwardBudgetFile, "updateForwardRoomDemand", "NextRecoverCandidate", true},
		{updateForwardBudgetFile, "updateForwardRoomDemand", "NextReleaseReserve", false},
		{updateRunForwardFile, "forwardCalls", "NextFacts", true},
		{updateRunForwardFile, "forwardCalls", "NextOpen", false},
		{updateRunForwardFile, "forward", "NextOpen", true},
		{updateRunForwardFile, "forward", "NextReleaseReserve", true},
		{updateRunForwardFile, "forward", "NextCommit", true},
		{updateRunForwardFile, "forward", "NextDisposeReserve", true},
		{updateRunForwardFile, "forward", "NextPublishForwardTerminal", true},
		{updateRunForwardFile, "forward", "NextRemoveFence", true},
		{updateRunForwardFile, "forward", "NextWriteEntry", true},
		{updateRunForwardFile, "forward", "NextWriteBinding", true},
		{updateRunForwardFile, "forward", "NextUpdateStep", false},
		{updateRunForwardFile, "otherFunction", "NextReleaseReserve", false},
		{updateRunSettleFile, "forward", "NextReleaseReserve", false},
		{updateRunReconcileFile, "Reconciled", "NextSelection", true},
		{updateRunReconcileFile, "reconcileCalls", "NextFacts", true},
		{updateRunReconcileFile, "reconcile", "NextRecordAbort", true},
		{updateRunReconcileFile, "reconcile", "NextDisposeReserve", true},
		{updateRunReconcileFile, "reconcile", "NextUpdateStep", false},
		{updateRunReconcileFile, "otherFunction", "NextRecordAbort", false},
		{updateRunForwardFile, "reconcile", "NextRecordAbort", false},
		{updateRunStartFile, "canContinueStart", "NextExact", true},
		{updateRunStartFile, "canContinueStart", "NextAbsent", true},
		{updateRunStartFile, "canContinueStart", "NextFenceAbsent", true},
		{updateRunStartFile, "canContinueStart", "NextNoOperation", true},
		{updateRunStartFile, "canContinueStart", "NextTornOpener", true},
		{updateRunStartFile, "otherFunction", "NextTornOpener", false},
		{updateRunStartLinux, "canContinueStart", "NextTornOpener", false},
		{updateRunStartFile, "recoveryWhileWorking", "NextFacts", true},
		{updateRunStartFile, "canContinueStart", "NextFacts", false},
		{updateRunStartLinux, "recoveryWhileWorking", "NextFacts", false},
		{updateRunStartLinux, "RecoverStart", "NextHost", true},
		{updateRunStartLinux, "otherFunction", "NextHost", false},
		{updateRunStartFile, "RecoverStart", "NextHost", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextForwardReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("forward classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

// The product source with one change each. The count is that of the makers that
// stay production references.
func TestUpdateSettledLiteralFixtures(t *testing.T) {
	const literal = "updateSettled{operationID: named.ID}"
	const loop = "	for range 2 {\n"
	for _, row := range []struct {
		name, path, old, new string
		refused              int
	}{
		{"product", updateSettlementFile, "", "", 0},
		{"second_literal", updateSettlementFile, loop, "	_ = " + literal + "\n" + loop, 1},
		{"entrance_literal", updateSettlementFile, "	var settlement port.Settlement\n", "	var settlement port.Settlement\n	_ = updateSettled{}\n", 1},
		{"saved_literal", updateSettlementFile, loop, "	settled := " + literal + "\n" + loop, 1},
		{"made_by_new", updateSettlementFile, literal, "*new(updateSettled)", 1},
		{"second_call", updateSettlementFile, loop, "	_, _ = s.store.advanceUpdateTerminal(ctx, opening.prep, opening.subject, " + literal + ", direction, nil)\n" + loop, 2},
		{"port_method", updateCommandFile, "", "\nfunc (s *updateCommandScope) otherEnd(ctx context.Context) {\n	_, _ = s.store.advanceUpdateTerminal(ctx, updatePreparation{}, updateTxnSubject{}, updateSettled{}, \"\", nil)\n}\n", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Base(row.path))
			if err != nil {
				t.Fatal(err)
			}
			source := strings.ReplaceAll(string(raw), "\r\n", "\n")
			if row.old == "" {
				source += row.new
			} else {
				if strings.Count(source, row.old) != 1 {
					t.Fatalf("fixture anchor occurs %d times", strings.Count(source, row.old))
				}
				source = strings.Replace(source, row.old, row.new, 1)
			}
			if row.name == "saved_literal" {
				source = strings.Replace(source, "opening.subject, "+literal, "opening.subject, settled", 1)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				var parses sourceParses
				file, err := parses.parse(row.path, strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				refused := 0
				for _, declaration := range file.Decls {
					referencesDeclarations(declaration, func(owner string, node ast.Node) {
						function, _ := node.(*ast.FuncDecl)
						allowed := updateSettledLiteral(row.path, owner, function)
						ast.Inspect(node, func(node ast.Node) bool {
							if id, ok := node.(*ast.Ident); ok && id.Name == "updateSettled" && id != allowed {
								refused++
							}
							return true
						})
					})
				}
				parses.close()
				if refused != row.refused {
					t.Errorf("line ending %q: %d settled makers refused, want %d", ending, refused, row.refused)
				}
			}
		})
	}
}

func TestUpdateOpeningNextReferenceFixtures(t *testing.T) {
	const file = "internal/localcell/" + updatePrefixFile
	const read, settle = "(*Cell).readUpdateOpening", "(*updateCommandScope).settleCommandOpening"
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{updateCommandPortLocal, "Opening", "NextProof", true},
		{updateCommandPortLocal, "Opening", "NextFacts", false},
		{updateCommandPortLocal, "Local", "NextProof", false},
		{file, read, "NextFenceUnsynced", true},
		{file, read, "NextCount", true},
		{file, read, "NextUpdateStep", false},
		{file, settle, "NextUpdateStep", true},
		{file, settle, "NextTrimSuffix", false},
		{file, "(*updateCommandScope).normalizeCommandOpening", "NextSyncFence", false},
		{updateCommandFile, settle, "NextUpdateStep", false},
		{updateNormalizeFile, "checkDiscard", "NextAbsent", true},
		{updateNormalizeFile, "checkDiscard", "NextFenceAbsent", true},
		{updateNormalizeFile, "checkDiscard", "NextNoOperation", true},
		{updateNormalizeFile, "checkDiscard", "NextOpen", true},
		{updateNormalizeFile, "checkDiscard", "NextUpdateStep", false},
		{updateNormalizeFile, "normalize", "NextOpen", false},
		{updateStageRunFile, "checkDiscard", "NextOpen", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextOpeningReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("opening classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateAdmissionNextReferenceFixtures(t *testing.T) {
	const owner = "classifyAdmissionOpening"
	for _, name := range []string{"NextAbsent", "NextExact", "NextNoOperation", "NextOpen", "NextTornOpener", "NextForeign", "NextFenceAbsent"} {
		for _, row := range []struct {
			name, path string
			allowed    bool
		}{
			{"admission", updateRunAdmissionFile, true},
			{"other_run", updateStageRunFile, false},
			{"install", "internal/localcell/install/install_linux_amd64.go", false},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				if got := updateNextOpeningReference(row.path, owner, name); got != row.allowed {
					t.Fatalf("admission classifier reference allowed = %v, want %v", got, row.allowed)
				}
			})
		}
	}
}

func TestUpdatePrivatePGNextReferenceFixtures(t *testing.T) {
	const file = "internal/localcell/" + updatePrivatePGOriginFile
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{file, updatePrivatePGOriginOwner, "NextProof", true},
		{file, updatePrivatePGOriginOwner, "NextExact", true},
		{file, updatePrivatePGOriginOwner, "NextAbsent", true},
		{file, updatePrivatePGOriginOwner, "NextOther", true},
		{file, updatePrivatePGOriginOwner, "NextPending", false},
		{file, updatePrivatePGOriginOwner, "NextFacts", false},
		{file, updatePrivatePGLaunchOwner, "NextExact", true},
		{file, updatePrivatePGLaunchOwner, "NextAbsent", false},
		{"internal/localcell/update_forward_pg_linux.go", "(updateStore).persistUpdateForwardSQL", "NextExact", false},
		{file, "(*updateStore).updatePrivatePGOrigin", "NextProof", false},
		{updateMigrationAttemptPath, "(updateStore).checkHeldUpdateProgress", "NextExact", true},
		{updateMigrationAttemptPath, "(updateStore).checkHeldUpdateProgress", "NextAbsent", false},
		{updateMigrationAttemptPath, updateMigrationAttemptOwner, "NextExact", false},
		{file, "(updateStore).otherOrigin", "NextExact", false},
		{"internal/localcell/update_permit.go", updatePrivatePGOriginOwner, "NextProof", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextPrivatePGReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("private PostgreSQL classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func TestUpdateDisposalNextReferenceFixtures(t *testing.T) {
	const file = "internal/localcell/update_dispose_linux.go"
	const read = "(*updateDisposalSession).readUpdateDisposal"
	const project = "(*updateDisposalSession).projectUpdateDisposal"
	const settle = "(*updateDisposalSession).settleUpdateDisposal"
	for _, row := range []struct {
		path, owner, name string
		allowed           bool
	}{
		{file, project, "NextDisposalComplete", true},
		{file, read, "NextDisposalComplete", false},
		{file, read, "NextDisposalOther", true},
		{file, project, "NextRemoveCandidate", false},
		{file, settle, "NextRemoveCandidate", true},
		{file, settle, "NextUpdateStep", false},
		{file, read, "NextRemoveCandidate", false},
		{file, "(*Cell).Start", "NextDisposalComplete", false},
		{"internal/localcell/trust/update_session_linux.go", read, "NextDisposalComplete", false},
		{updateRemainderPath, updateRemainderOwner, "NextExact", true},
		{updateRemainderPath, updateRemainderOwner, "NextDisposalRemainder", true},
		{updateRemainderPath, updateRemainderOwner, "NextDisposalComplete", false},
		{updateRemainderPath, settle, "NextDisposalRemainder", false},
		{file, updateRemainderOwner, "NextDisposalRemainder", false},
		{updateRemainderPath, updateBackOutOwner, "NextRemoveCandidate", true},
		{updateRemainderPath, updateBackOutOwner, "NextPublishDisposal", false},
		{updateRemainderPath, settle, "NextRemoveCandidate", false},
		{file, updateBackOutOwner, "NextRemoveCandidate", false},
		{updateRemainderPath, updateAbortReserveOwner, "NextDisposalComplete", true},
		{updateRemainderPath, updateAbortReserveOwner, "NextDisposalRemainder", false},
		{updateRemainderPath, read, "NextDisposalComplete", false},
		{file, updateAbortReserveOwner, "NextDisposalComplete", false},
	} {
		t.Run(row.path+"/"+contractRowName(row.owner)+"/"+row.name, func(t *testing.T) {
			if got := updateNextDisposalReference(row.path, row.owner, row.name); got != row.allowed {
				t.Fatalf("disposal classifier reference allowed = %v, want %v", got, row.allowed)
			}
		})
	}
}

func updateBridgeFactReferences(file *ast.File) map[*ast.Ident]bool {
	qualifiers := map[string]bool{}
	for _, imported := range file.Imports {
		if path, _ := strconv.Unquote(imported.Path.Value); path == updateFactImport {
			qualifier := "bridge"
			if imported.Name != nil {
				qualifier = imported.Name.Name
			}
			qualifiers[qualifier] = true
		}
	}
	if len(qualifiers) == 0 {
		return nil
	}
	isFact := func(name string) bool { return name == "Selection" || name == "RefusedSettlement" }
	refs := map[*ast.Ident]bool{}
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if prefix, ok := node.X.(*ast.Ident); ok && qualifiers[prefix.Name] && isFact(node.Sel.Name) {
				refs[node.Sel] = true
			}
			ast.Inspect(node.X, visit)
			return false
		case *ast.Ident:
			if qualifiers["."] && isFact(node.Name) {
				refs[node] = true
			}
		}
		return true
	}
	ast.Inspect(file, visit)
	return refs
}

func TestUpdateNextReferenceFixtures(t *testing.T) {
	names, err := updateNextDeclarations()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, path, source string
		want               []string
	}{
		{"private_sibling", updateNextPackage + "/pair.go", "package update\nfunc shipped(f NextFacts) { _, _ = nextFirst(); _ = f.nextForward }\n", []string{"NextFacts", "nextFirst", "nextForward"}},
		{"classifier_owner", updateNextFile, "package update\nfunc own() { _, _ = nextFirst() }\n", nil},
		{"trust_alias", "internal/localcell/trust/update_session_linux.go", "package trust\nimport classifier " + strconv.Quote(updateNextImport) + "\nvar shipped = classifier.NextUpdateStep\n", []string{"NextUpdateStep"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				file, err := parser.ParseFile(token.NewFileSet(), row.path, strings.ReplaceAll(row.source, "\n", ending), parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for ref := range updateNextReferences(row.path, file, names) {
					got = append(got, ref.Name)
				}
				slices.Sort(got)
				if !slices.Equal(got, row.want) {
					t.Errorf("line ending %q: references = %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

// The installer laboratory reserves these names for test-only code. The check
// also catches declarations promoted into a shipped file along with a caller.
func laboratoryReferences(file *ast.File) []*ast.Ident {
	var references []*ast.Ident
	ast.Inspect(file, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		name := id.Name
		switch {
		case strings.HasPrefix(name, "updatePair"), strings.Contains(name, "UpdatePair"),
			strings.HasPrefix(name, "updatePicture"), strings.Contains(name, "UpdatePicture"),
			strings.HasPrefix(name, "updateCut"), strings.Contains(name, "UpdateCut"):
			references = append(references, id)
		}
		return true
	})
	return references
}

func TestUpdateLaboratoryProductionReferenceRows(t *testing.T) {
	for _, row := range []struct{ name, source, want string }{
		{"pair_call", `func shipped() { newUpdatePair() }`, "newUpdatePair"},
		{"picture_selector", `var picture = install.UpdatePicture`, "UpdatePicture"},
		{"cut_declaration", `func TestUpdateCutChild() {}`, "TestUpdateCutChild"},
		{"ordinary_activation", `var activation = trust.Activate`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "shipped.go", "package install\n"+row.source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, id := range laboratoryReferences(file) {
				names = append(names, id.Name)
			}
			if got := strings.Join(names, ", "); got != row.want {
				t.Fatalf("installer laboratory references = %q, want %q", got, row.want)
			}
		})
	}
}

// Catch production references to the update entry points. The named files of
// the unwired update may keep, borrow and check a hold which their caller took.
// Only the server and worker main calls supply the restricted order readers.
func TestUpdateHoldEntriesHaveNoProductionCallers(t *testing.T) {
	nextNames, err := updateNextDeclarations()
	if err != nil {
		t.Fatal(err)
	}
	const pair = "internal/localcell/update_hold_linux.go"
	const record = "internal/localcell/trust/installation_hold_linux.go"
	const session = "internal/localcell/trust/update_session_linux.go"
	const author = "internal/localcell/trust/update_author_linux.go"
	const host = "internal/localcell/trust/update_host_linux.go"
	const reader = "internal/localcell/trust/update_read.go"
	const namesReader = "internal/localcell/trust/update_names_linux.go"
	const idleNames = "internal/localcell/trust/update_idle_names_linux.go"
	const handoff = "internal/localcell/trust/handoff.go"
	const handoffBridge = "internal/localcell/trust/handoff_bridge.go"
	const switchSet = "internal/localcell/trust/update_switch.go"
	const switchStep = "internal/localcell/trust/update_switch_linux.go"
	const publicationEvidence = "internal/localcell/trust/update_publication.go"
	const trustBudget = "internal/localcell/trust/update_budget.go"
	const pairBudget = "internal/localcell/update/budget.go"
	const localBudget = "internal/localcell/update_budget_linux.go"
	const switchProof = "internal/localcell/update/switch_proof.go"
	const migrationEvidence = "internal/localcell/update/migration.go"
	const progressEvidence = "internal/localcell/update/progress_evidence.go"
	const progressEvent = "internal/localcell/update_event_linux.go"
	const copyPort = "internal/localcell/update_copy_port_linux.go"
	const reserve = "internal/localcell/update_reserve_linux.go"
	const identifier = "internal/localcell/update/identifier.go"
	const discard = "internal/localcell/update/discard.go"
	const permit = "internal/localcell/update_permit.go"
	const claim = "internal/localcell/update/claim.go"
	const land = "internal/localcell/update/land.go"
	const bridge = "internal/localcell/update/bridge/bridge.go"
	const bridgeFacts = "internal/localcell/update/bridge/facts.go"
	const projection = "internal/localcell/trust/update_project_linux.go"
	const publication = "internal/localcell/trust/managed_publication_unix.go"
	const entryWriter = "internal/localcell/trust/entry_unix.go"
	const bindingWriter = "internal/localcell/trust/binding_unix.go"
	const privateWriter = "internal/localcell/trust/private_record.go"
	const privateWriterUnix = "internal/localcell/trust/private_record_unix.go"
	const stableLock = "internal/localcell/lockfile/lock.go"
	const log = "internal/localcell/update_log.go"
	const claimStore = "internal/localcell/update_claim.go"
	const plan = "internal/localcell/update_plan.go"
	const store = "internal/localcell/update_store.go"
	const pgDeparture = "internal/localcell/" + updatePGDepartureFile
	const recoverySource = "internal/localcell/update_recovery_source_linux.go"
	const sqlEvidence = "internal/localcell/update/sql_evidence.go"
	const evidenceJoin = "internal/localcell/update_evidence.go"
	const cold = "internal/localcell/update_cold_linux.go"
	const terminal = "internal/localcell/update_terminal.go"
	const startGuard = "internal/localcell/update_writer.go"
	const markReader = "internal/localcell/update_mark.go"
	const remove = "internal/localcell/install/remove_linux.go"
	const registration = "internal/localcell/install/registration_linux.go"
	const serviceLaunch = "internal/localcell/install/service_linux_amd64.go"
	const repairEntry = "internal/localcell/install/repair_linux_amd64.go"
	const repairOutcome = "internal/localcell/install/repair.go"
	const hostLaunch = "cmd/witself-service-host/launch_linux.go"
	projectionOwners := []string{
		"(*updateSession).projectEntry", "(*updateSession).projectBinding", "(*updateSession).projectUpdateName", "(*updateSession).projectionCheck",
		"(*updateSession).projectServiceBinding", "projectionPair", "projectionRelease", "projectionTargetUnavailable", "projectionEntryState", "projectionBindingState", "settleProjection",
	}
	const process = "internal/localcell/update_process_linux.go"
	repo := os.DirFS(filepath.Join("..", ".."))
	fset := token.NewFileSet()
	err = fs.WalkDir(repo, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "secrets", "testdata", "vendor"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := fs.ReadFile(repo, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, id := range laboratoryReferences(file) {
			t.Errorf("%s: production reference to installer laboratory member %s", fset.PositionFor(id.Pos(), false), id.Name)
		}
		checkUpdateHelperEntryReferences(t.Errorf, fset, path, file)
		checkUpdateProbeBoundary(t.Errorf, fset, path, file)
		checkUpdateSelectionReferences(t.Errorf, fset, path, file)
		if path == updateRunSwitchFile {
			checkUpdateSwitchPublications(t.Errorf, fset, file)
		}
		nextRefs := updateNextReferences(path, file, nextNames)
		factRefs := updateBridgeFactReferences(file)
		for _, declaration := range file.Decls {
			referencesDeclarations(declaration, func(owner string, node ast.Node) {
				checkUpdateProbeReferences(t.Errorf, fset, path, owner, node)
				if path == updateSweepFile || path == updateStageFile {
					if issue := updateSweepInitialization(node); issue != "" {
						t.Errorf("%s: %s", fset.PositionFor(node.Pos(), false), issue)
					}
				}
				if path == updateInputFile {
					if owner == "init" {
						t.Errorf("%s: private set intake declares init", fset.PositionFor(node.Pos(), false))
					}
					checkPrivateProbeInitializer(t.Errorf, fset, node, "set intake")
				}
				retainedHoldType := updateRetainedHoldType(path, owner, node)
				portDeclaration := updateCommandPortDeclaration(path, owner, node)
				abortPortEntries := updateCommandAbortEntries(path, owner, node)
				faultSessionEntry := updateSessionMemberReferences(path, owner, node, "FaultBound", "faultBound")
				stageMeasurementEntry := updateSessionMemberReferences(path, owner, node, "MeasureUpdateStage", "measureUpdateStage")
				faultMethod := path == updateFaultFile && owner == updateFaultOwner
				entryDeclaration := path == session && owner == "WithUpdateSession" || path == host && owner == "WithUpdateHost" ||
					path == reader && (owner == "readUpdateTrust" || owner == "revalidateUpdateJournal") ||
					path == stableLock && owner == "(*Guard).RevalidateAt"
				function, isFunction := node.(*ast.FuncDecl)
				commandHolder := path == updateInstallFile && owner == updateInstallHolder
				startingGuardCheck := updateStartingGuardSelector(path, owner, function)
				settledLiteral := updateSettledLiteral(path, owner, function)
				originComparisons := updatePGDepartureOriginComparisons(path, owner, node)
				typeSpec, isTypeSpec := node.(*ast.TypeSpec)
				var registrationAdmission *ast.Ident
				if path == registration && owner == "recordRegistration" && isFunction {
					registrationAdmission = registrationStartAdmission(function)
					if registrationAdmission == nil {
						t.Errorf("%s: missing registration admission under the owner lock", path)
					}
				}
				if isFunction && (path == pair || path == record || entryDeclaration) {
					if function.Body == nil {
						return
					}
					node = function.Body
				}
				ast.Inspect(node, func(node ast.Node) bool {
					id, ok := node.(*ast.Ident)
					if !ok {
						return true
					}
					var referenced bool
					switch id.Name {
					case "RemovalBegun":
						referenced = (path != startGuard || owner != "(*Cell).RemovalAllows" &&
							(owner != "(*Cell).RemovalBegun" || !isFunction || id != function.Name)) &&
							(path != remove || owner != "Remove" && owner != "removeInspectService")
					case "readUpdateMark":
						referenced = (path != markReader || owner != "(*Cell).readUpdateMark" || !isFunction || id != function.Name) &&
							(path != startGuard || owner != "(*Cell).RemovalBegun") &&
							(path != updateLandStepPath || owner != updateLandStepOwner) &&
							(path != "internal/localcell/"+updatePrefixFile || owner != "(*Cell).readUpdateOpening") &&
							(path != updateStatusFile || owner != updateStatusLook)
					case "ReadMoveTicket":
						referenced = (path != land || owner != "ReadMoveTicket" || !isFunction || id != function.Name) &&
							(path != progressEvent || owner != "(updateStore).readUpdateEventLanding") &&
							(path != store || owner != "(updateStore).updateLandingScope") &&
							(path != markReader || owner != "(*Cell).readUpdateMark") &&
							(path != recoverySource || owner != "(*updateDisposalSession).observeUpdateRecoveryTicket") &&
							(path != "internal/localcell/update_ticket_linux.go" || owner != "(updateStore).prepareUpdateMoveTicketAt" && owner != "(updateStore).readPhysicalUpdateMoveTicket")
					case "CommitProgress", "LandedProgress", "CopyProgress":
						declaration := path == progressEvidence && owner == id.Name && isFunction && function.Recv == nil && id == function.Name
						consumer := path == progressEvent && (id.Name == "CommitProgress" && owner == "(updateStore).continueUpdateProgress" ||
							id.Name == "LandedProgress" && owner == "(updateStore).readUpdateEventLanding") ||
							path == copyPort && owner == "(*updateCommandScope).finishCommandCopy" && id.Name == "CopyProgress"
						referenced = !declaration && !consumer
					case "AdmitServiceRegistration":
						declaration := path == startGuard && owner == "(*Cell).AdmitServiceRegistration" && isFunction && id == function.Name
						referenced = !declaration && id != registrationAdmission
					case "ErrUpdateOpen":
						referenced = (path != startGuard || owner != "ErrUpdateOpen" && owner != "(*Cell).updateLineAllows" && owner != "(*Cell).OrdinaryWriterAdvice" && owner != "(*Cell).RemovalAllows") &&
							(path != "internal/localcell/service_boot.go" || owner != "(*Cell).reconcileServiceBootLocked") &&
							(path != updateHostStartFile || owner != "(*Start).recoverUpdate") && (path != hostLaunch || owner != "refusalWord") &&
							(path != serviceLaunch || owner != "serviceFailure") &&
							(path != repairEntry || owner != "republishRepairEntry") && (path != repairOutcome || owner != "repairEntryOutcome")
					case "HoldUpdate":
						referenced = !commandHolder && (path != repairEntry || owner != "holdRepairEntryPair")
					case "HoldInstallation":
						referenced = !commandHolder && (path != repairEntry || owner != "republishRepairEntry")
					case "WithUpdateSession":
						referenced = !commandHolder
					case "HoldUpdateForStart", "WithUpdateHost":
						referenced = path != updateHostStartFile || owner != "(*Start)."+updateHostStartHolder
					case "PublishUpdateRecord", "SettleUpdateRecord":
						referenced = true
					case updateCommandEntryName:
						referenced = !commandHolder && (path != updateCommandFile || owner != "(*Cell).WithCommandUpdate" || !isFunction || id != function.Name)
					case "ReadUpdateStatus":
						referenced = (path != updateStatusFile || owner != "(*Cell).ReadUpdateStatus" || !isFunction || id != function.Name) &&
							(path != updateStatusInstallFile || owner != "UpdateStatus")
					case "DecideAbort", "BackOut", "DisposeAbortReserve":
						referenced = !abortPortEntries[id] && (path != updateRecoveryPortFile || owner != "Recovery") &&
							(path != updateRunReconcileFile || owner != "reconcile" && owner != "reconcileCalls") &&
							(path != updateRunReconcileLinux || owner != "Reconcile") &&
							(path != updateRunStartFile || owner != "recoveryWhileWorking") &&
							(path != updateRunStartLinux || owner != "RecoverStart")
					case updateStartingEntryName:
						referenced = (path != updateStartingFile || owner != "(*Cell).WithStartingUpdate" || !isFunction || id != function.Name) &&
							(path != updateHostStartFile || owner != "(*Start)."+updateHostStartHolder)
					case "WithUpdateOperation":
						referenced = (path != updateInstallFile || owner != "updateContexts") && (path != updateHostStartFile || owner != "startOperation") &&
							(path != "internal/localcell/update_context_linux.go" || !isFunction || function.Recv != nil || id != function.Name)
					case "OrdinaryWriterAdvice":
						referenced = (path != startGuard || !isFunction || id != function.Name) && (path != repairEntry || owner != "republishRepairEntry") &&
							(path != updateHostStartFile || owner != "(*Start).recoverUpdate")
					case "CommitTarget", "commitTarget", "applySwitchRound", "judgeSwitchCommit", "switchPublication":
						referenced = (path != updateRunSwitchFile || !isFunction || id != function.Name) &&
							!updateRunSwitchReference(path, owner, id.Name) && !updateRunDriverReference(path, owner, id.Name)
					case "ProveCandidate":
						referenced = (path != updateCommandPortLocal || owner != "Local") &&
							(path != updateCommandFile || owner != "(*Cell).WithCommandUpdate") && !updateRunSwitchReference(path, owner, id.Name)
					case "PublishActivationIntent", "PublishActivationCommit":
						referenced = (path != session || owner != "WithUpdateSession" && owner != "UpdateSession") &&
							!updateRunSwitchReference(path, owner, id.Name)
					case "publishActivationIntent", "publishActivationCommit":
						referenced = (path != session || owner != "WithUpdateSession") &&
							(path != switchStep || owner != "(*updateSession)."+id.Name || !isFunction || id != function.Name)
					case "FaultBound", "faultBound":
						faultDeclaration := faultMethod && isFunction && id == function.Name
						referenced = !faultSessionEntry[id] && !faultDeclaration && !updateDiscardRunReference(path, owner, id.Name)
					case "MeasureUpdateStage", "measureUpdateStage":
						referenced = !stageMeasurementEntry[id] && updateSweepProductionReference(path, owner, id.Name, isFunction && id == function.Name)
					case "AdmitDiscard", "ValidHealth":
						referenced = strings.HasPrefix(path, "internal/localcell/trust/") && !faultMethod
					case "switchActivation":
						referenced = path != switchStep || !slices.Contains([]string{"(*updateSession).switchActivation",
							"(*updateSession).publishActivationIntent", "(*updateSession).publishActivationCommit"}, owner)
					case "activationSwitchImage":
						referenced = path != switchStep || owner != "(*updateSession).activationSwitchImage" && owner != "(*updateSession).switchActivation"
					case "selectionReceipt":
						referenced = path != switchStep || owner != "selectionReceipt" && owner != "(*updateSession).activationSwitchImage"
					case "issueSwitchObservation":
						referenced = (path != switchStep || owner != "(*updateSession).issueSwitchObservation" && owner != "(*updateSession).publishHandoff") &&
							(path != session || owner != "(*updateSession).observe" && owner != "(*updateSession).checkOrdinaryStaged") &&
							(path != updateSelectionFile || owner != "(*updateSession).readUpdateSelection") &&
							(path != updateStageFile || !slices.Contains([]string{"(*updateSession).stageUpdate", "(*updateSession).advanceStageTrust",
								"(*updateSession).recheckStageAuthority", stageMeasurementOwner}, owner))
					case "sameUpdateSwitchContext":
						referenced = path != switchStep || owner != id.Name && owner != "(*updateSession).classifyHandoffPublication"
					case "completeUpdateReplacement":
						referenced = (path != switchStep || owner != id.Name && owner != "(*updateSession).classifyHandoffPublication") &&
							(path != updateStageFile || owner != "(*updateSession).advanceStageTrust")
					case "updateObservationSeal":
						referenced = (path != reader || owner != "UpdateObservation" && owner != id.Name) &&
							(path != session || owner != "updateSession") && (path != switchStep || owner != "(*updateSession).issueSwitchObservation") &&
							(path != host || owner != "withUpdateHost") && (path != updateStageFile || owner != "updateStagePublication")
					case "HandoffReceiptIdentity":
						referenced = (path != handoffBridge || owner != id.Name || !isFunction || id != function.Name) &&
							(path != bridge || owner != "Handoff" && owner != "handoffProjection") &&
							(path != updateSelectionFile || owner != "(*updateSession).collectUpdateSelection") &&
							(path != switchStep || owner != "(*updateSession).activationSwitchImage")
					case "UpdateSwitchResult":
						referenced = (path != switchStep || !slices.Contains([]string{"UpdateSwitchResult", "(*updateSession).publishActivationIntent",
							"(*updateSession).publishActivationCommit", "(*updateSession).switchActivation", "(*updateSession).publishHandoff", "(*updateSession).classifyHandoffPublication"}, owner)) &&
							(path != session || owner != "UpdateSession") && (path != updateStageFile || owner != "(*updateSession).publishStage") && !faultMethod &&
							!updateStageRunReference(path, owner, id.Name) && !updateDiscardRunReference(path, owner, id.Name) &&
							!updateRunSwitchReference(path, owner, id.Name) && !updateRunDriverReference(path, owner, id.Name)
					case "UpdateSwitchOutcome":
						referenced = (path != switchStep || owner != "UpdateSwitchResult" && owner != "(*updateSession).classifyHandoffPublication") &&
							(path != publicationEvidence || owner != id.Name && owner != "UpdateSwitchUnproved")
					case "UpdateSwitchUnproved", "UpdateSwitchReplaced":
						referenced = (path != publicationEvidence || owner != id.Name) &&
							(path != switchStep || owner != "(*updateSession).publishHandoff" && owner != "(*updateSession).classifyHandoffPublication") &&
							(path != updateStageFile || owner != "(*updateSession).publishStage") &&
							(path != updateStageCandidateFile || owner != "finishStage" || id.Name != "UpdateSwitchReplaced") &&
							!updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name) &&
							!updateRunDriverReference(path, owner, id.Name)
					case "UpdateSwitchNotReplaced":
						referenced = (path != publicationEvidence || owner != id.Name) &&
							(path != switchStep || owner != "(*updateSession).publishHandoff" && owner != "(*updateSession).classifyHandoffPublication" &&
								owner != "(*updateSession).switchActivation") && !updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name)
					case "UpdateSwitchPublicationEvidence":
						referenced = path != switchStep || owner != "UpdateSwitchResult" && owner != id.Name
					case "PublishedIdentity":
						referenced = path != switchStep || owner != "UpdateSwitchPublicationEvidence" && owner != "(*updateSession).publishHandoff" &&
							owner != "(*updateSession).classifyHandoffPublication"
					case "publishedIdentity", "publishedPin":
						referenced = (path != switchStep || owner != "(*updateSession).publishHandoff") &&
							(path != publication || owner != "managedPublicationProbe" && owner != "(*managedRecordTarget).publishRecord")
					case "NewSwitchProof":
						referenced = (path != switchProof || owner != id.Name) &&
							(path != updateProbeSwitchLinux || owner != "(*switchGate).SwitchProof")
					case "SwitchProof", "SwitchMoment", "SwitchIntent":
						referenced = (path != switchProof || !slices.Contains([]string{id.Name, "SwitchIntent", "SwitchProof", "NewSwitchProof", "(SwitchProof).SwitchChecks"}, owner)) &&
							(path != updateProbeSwitchLinux || owner != "(*switchGate).SwitchProof") &&
							(path != session || owner != "UpdateSession") && (path != switchStep ||
							!slices.Contains([]string{"(*updateSession).publishActivationIntent", "(*updateSession).publishActivationCommit",
								"(*updateSession).switchActivation", "(*updateSession).activationSwitchImage"}, owner)) &&
							!updateCommandSwitchProofReference(path, owner, id.Name)
					case "SwitchCommit":
						referenced = (path != switchProof || owner != id.Name && owner != "(SwitchProof).SwitchChecks") &&
							(path != updateProbeSwitch || owner != id.Name && owner != "nextSwitch") &&
							(path != updateProbeSwitchLinux || owner != "(*switchGate).SwitchProof" && owner != "(*switchGate).Resolve") &&
							(path != switchStep || owner != "(*updateSession).publishActivationCommit" && owner != "(*updateSession).activationSwitchImage") &&
							!updateCommandSwitchProofReference(path, owner, id.Name)
					case "SwitchChecks":
						referenced = (path != switchProof || owner != "(SwitchProof).SwitchChecks") &&
							(path != switchStep || owner != "(*updateSession).switchActivation")
					case "RenameTried":
						referenced = (path != publicationEvidence || owner != "UpdatePublicationStages") &&
							(path != publication || owner != "(*managedRecordTarget).publishRecord" && owner != "(*managedRecordTarget).afterFailure") &&
							(path != switchStep || owner != "(*updateSession).classifyHandoffPublication" && owner != "completeUpdateReplacement")
					case "HandoffUpdateStage", "HandoffUpdateIntent", "HandoffUpdateCommit", "HandoffUpdateFault":
						declaration := path == switchSet && isFunction && function.Recv == nil && id == function.Name
						budgetImage := path == trustBudget && owner == "MeasureUpdateHandoff"
						switchImage := path == switchStep && (owner == "activationSwitchImage" || owner == "(*updateSession).activationSwitchImage") &&
							(id.Name == "HandoffUpdateIntent" || id.Name == "HandoffUpdateCommit")
						stageImage := path == updateStageFile && owner == "(*updateSession).publishStage" && id.Name == "HandoffUpdateStage"
						faultImage := faultMethod && id.Name == "HandoffUpdateFault"
						referenced = !declaration && !budgetImage && !switchImage && !stageImage && !faultImage
					case "MeasureUpdateHandoff", "MeasureUpdateTrust":
						referenced = (path != trustBudget || !isFunction || function.Recv != nil || id != function.Name) &&
							(path != updateStageFile || owner != stageCensusMeasurementOwner)
					case "UpdateHandoffSizes":
						referenced = path != trustBudget && (path != updateStageFile || owner != "UpdateStageMeasurement")
					case "CheckBudget":
						declaration := path == pairBudget && isFunction && function.Recv == nil && id == function.Name
						referenced = !declaration && (path != localBudget || owner != "(*updateCommandScope).approveUpdateBudget")
					case "MeasureMigration", "MigratedProgress":
						declarationFile := migrationEvidence
						if id.Name == "MigratedProgress" {
							declarationFile = progressEvidence
						}
						declaration := path == declarationFile && isFunction && function.Recv == nil && id == function.Name
						referenced = !declaration && (path != updateMigrationAttemptPath || owner != updateMigrationJoinOwner)
					case "MigrationFirstAttemptDeparted":
						measured := path == migrationEvidence && (owner == id.Name || owner == "MeasureMigration")
						referenced = !measured && (path != updateMigrationAttemptPath || owner != updateMigrationDepartureOwner)
					case "BuildMigrationOrder":
						referenced = (path != updateProbeMigrate || !isFunction || id != function.Name) &&
							(path != updateProbeLauncher || owner != updateMigrationBuilder)
					case "SendMigrationGrant":
						referenced = (path != updateProbeLink || !isFunction || id != function.Name) &&
							(path != updateProbeLauncher || owner != updateMigrationSender)
					case "ReceiveMigrationAnswer":
						referenced = (path != updateProbeLink || !isFunction || id != function.Name) &&
							(path != updateProbeLauncher || owner != updateMigrationReceiver)
					case "ServerProgramOrderReader":
						referenced = (path != updateProbeOrder || !isFunction || id != function.Name) &&
							(path != updateProbeServerEntry || owner != "readServerProgramOrder")
					case "RunCandidateMigration":
						referenced = (path != "internal/store/migration_range.go" || !isFunction || id != function.Name) &&
							(path != updateRestrictedMigrate || owner != "runRestrictedMigration")
					case "runRestrictedMigration":
						referenced = (path != updateRestrictedMigrate || !isFunction || id != function.Name) &&
							(path != updateProbeServerEntry || owner != "runServerEntry")
					case "ReserveAllocation":
						inBudget := path == pairBudget && (owner == "CheckBudget" || isFunction && function.Recv == nil && id == function.Name)
						inReserve := path == reserve && (owner == "(updateReserveRecord).valid" || owner == "(updateStore).createUpdateReserve")
						inPlan := path == plan && owner == "(updatePlan).validUpdatePlan"
						inBudgetReading := path == localBudget && (owner == "(updateStore).estimateUpdatePreparationRecordBytes" || owner == "(updateStore).readUpdateBudgetRoom" || owner == "(*updateCommandScope).approveUpdateBudget")
						referenced = !inBudget && !inReserve && !inPlan && !inBudgetReading
					case "ReserveLayout":
						referenced = path != pairBudget
					case "ReservePieces":
						referenced = path != pairBudget && path != reserve
					case "FundedRecoveryStarts":
						referenced = (path != pairBudget || owner != "FundedRecoveryStarts") &&
							(path != localBudget || owner != "measureUpdateRecordBudget" && owner != "updateForwardRoomDemand")
					case "MoveSourceExact", "MoveSourceDiffers":
						ticketState := path == "internal/localcell/update_ticket_linux.go" && owner == "(updateStore).proveUpdateTicketData"
						landingState := path == "internal/localcell/update_land_linux.go" && owner == "(updateLanding).observeUpdateLand" && id.Name == "MoveSourceDiffers"
						referenced = !ticketState && !landingState && (path != land || owner != id.Name && owner != "(MoveTicket).Valid")
					case "ValidOperationIdentifier", "ValidAttemptIdentifier", "ValidProcessNumber":
						if path == identifier && isFunction && function.Recv == nil && id == function.Name {
							return true
						}
						binding := path == updateProbePath+"/probe.go" && owner == "validUpdateProbeBinding"
						evidence := path == updateLiveProbeFile && owner == "(liveRecord).valid" || path == sqlEvidence && owner == "(SQLEvidence).Bytes"
						switch id.Name {
						case "ValidOperationIdentifier":
							referenced = !binding && !evidence && (path != bridge || owner != "Handoff") &&
								(path != plan || owner != "(updatePlan).validUpdatePlan") &&
								(path != land || owner != "(MoveTicket).Valid") &&
								(path != claim || owner != "(StageClaim).Valid" && owner != "(StageTicket).Valid") &&
								(path != discard || owner != "ConsentToDiscard")
						case "ValidAttemptIdentifier":
							referenced = !binding && !evidence && (path != permit || owner != "validUpdatePermitAttempt") &&
								(path != store || owner != "(updateStore).useUpdateSQL") &&
								(path != land || owner != "(MoveTicket).Valid") &&
								(path != progressEvidence || owner != "progressEvidenceV1")
						case "ValidProcessNumber":
							referenced = !evidence && (path != updateLiveProbeFile || owner != "(*liveJudgement).AcceptAnswer") &&
								(path != updateProbeOrder || owner != "(programOrder).valid") &&
								(path != migrationEvidence || owner != "MeasureMigration") &&
								(path != updateProbePath+"/probe.go" || owner != "runUpdateProbe")
						}
					case "RevalidatePair":
						ownerReader := path == "internal/localcell/update_owner.go" && owner == "(*Cell).readUpdateStableOwner"
						journalWriter := path == log && owner == "(*Cell).changeUpdateLog"
						coldReader := path == cold && (owner == "updateColdPairHold" || owner == "(updateColdSource).checkUpdateColdHolds")
						trustEntry := path == session && (owner == "revalidateUpdateOperationPair" || owner == "UpdateOperationPair")
						processLauncher := path == process && owner == "updateProcessHolds"
						repairPair := path == repairEntry && owner == "holdRepairEntryPair"
						evidenceReader := path == evidenceJoin && slices.Contains([]string{
							"(updateStore).readUpdateEvidence", "(*Cell).collectUpdateEvidence", "(*Cell).joinUpdateEvidence", "(*Cell).readUpdateIdleEvidence",
						}, owner)
						referenced = !ownerReader && !journalWriter && !coldReader && !trustEntry && !processLauncher && !repairPair && !evidenceReader
					case "MarkPublicationAttempted":
						referenced = path != session || owner != "UpdateOperationPair" && owner != "(*updateSession).withUpdatePublication"
					case "PublicationAttempted":
						referenced = (path != session || owner != "UpdateOperationPair" && owner != "(*updateSession).withUpdatePublication" && owner != "WithUpdateSession") &&
							(path != host || owner != "withUpdateHost") && (path != switchStep || owner != "(*updateSession).activationSwitchImage") &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).settleTrust" && owner != "(*updateSession).checkSettledHandoff")
					case "MarkPublicationUnproved":
						referenced = (path != session || owner != "UpdateOperationPair") &&
							(path != switchStep || owner != "(*updateSession).publishHandoff") &&
							(path != idleNames || owner != "(*updateSession).restoreIdleNames") &&
							(path != updateStageFile || owner != "(*updateSession).advanceStageTrust")
					case "PublicationUnproved":
						referenced = (path != session || !slices.Contains([]string{"UpdateOperationPair",
							"(*updateSession).checkPublicationEffect", "(*updateSession).use", "(*updateSession).observe"}, owner)) &&
							(path != switchStep || owner != "(*updateSession).publishHandoff" && owner != "(*updateSession).classifyHandoffPublication") &&
							(path != host || owner != "withUpdateHost") &&
							(path != progressEvent || owner != "(updateStore).updateEventHeld") &&
							(path != localBudget || owner != "(updateStore).readUpdateBudgetRoom" && owner != "(updateStore).readUpdateForwardBudgetRoom") &&
							(path != "internal/localcell/update_progress.go" || owner != "(*Cell).settleUpdateProgress") &&
							(path != log || owner != "(*updateStore).openUpdateLog") &&
							(path != updateCommandFile || owner != "(*updateCommandScope).checkCommandScope") &&
							(path != pgDeparture || owner != "(updatePGDeparture).updatePGDepartureHeld")
					case "PublicationWithdrawn":
						referenced = (path != session || owner != "UpdateOperationPair") &&
							(path != switchStep || owner != "(*updateSession).publishHandoff")
					case "withdrawUpdatePublication":
						referenced = path != store || owner != "(updateStore).recordUpdateAbort"
					case "migrationTurnTaken":
						referenced = path != pair || owner != "UpdateHold" && owner != "(*UpdateHold).takeUpdateMigrationTurn"
					case "UpdateOperationPair":
						referenced = (path != session || !slices.Contains([]string{"UpdateOperationPair", "missingUpdateOperationPair", "revalidateUpdateOperationPair", "WithUpdateSession", "updateSession"}, owner)) &&
							(path != host || owner != "WithUpdateHost" && owner != "withUpdateHost")
					case "missingUpdateOperationPair", "revalidateUpdateOperationPair":
						referenced = (path != session || owner != id.Name && owner != "WithUpdateSession") &&
							(path != host || owner != "withUpdateHost")
					case "UpdateHostSession", "HostSession", "RevalidateHostSession":
						coldHost := id.Name == "RevalidateHostSession" && path == cold && (owner == "updateColdHostSession" || owner == "(updateColdSource).checkUpdateColdHolds")
						startingHost := id.Name == "RevalidateHostSession" && path == updateStartingFile && owner == "(*startingUpdateHold).RevalidateHostSession" && isFunction && id == function.Name
						referenced = (id.Name != "HostSession" || !commandHolder) && !portDeclaration[id] && !coldHost && !startingHost && (path != session || !slices.Contains([]string{"UpdateHostSession", "UpdateSession", "WithUpdateSession", "(*updateSession).RevalidateHostSession"}, owner))
					case "RevalidateAt":
						referenced = id != startingGuardCheck && (path != host || owner != "withUpdateHost")
					case "updateSettled":
						// Recovery borrows settled evidence. Only the settling step attests it, in its one call.
						settledParameter := path == terminal && owner == "(updateStore).advanceUpdateTerminal" && isFunction &&
							slices.ContainsFunc(function.Type.Params.List, func(field *ast.Field) bool { return field.Type == id })
						borrowed := false
						if isTypeSpec && path == recoverySource && owner == "updateRecoveryOperation" {
							if record, ok := typeSpec.Type.(*ast.StructType); ok {
								borrowed = slices.ContainsFunc(record.Fields.List, func(field *ast.Field) bool {
									return len(field.Names) == 1 && field.Names[0].Name == "settled" && field.Type == id
								})
							}
						}
						referenced = id != settledLiteral && !settledParameter && !borrowed && (path != log || owner != "updateSettled" && owner != "updateLogClosure")
					case "holdUpdate":
						referenced = path != pair || owner != "(*Cell).HoldUpdate" && owner != "(*Cell).HoldUpdateForStart"
					case "RevalidateInstallation":
						startingInstallation := path == updateStartingFile && owner == "(*startingUpdateHold).RevalidateInstallation" && isFunction && id == function.Name
						referenced = !startingInstallation && (path != repairEntry || owner != "republishRepairEntry") && (path != record || owner != "HoldInstallation") && (path != session || owner != "WithUpdateSession") &&
							(path != claimStore || owner != "updateInstallationHold") && (path != store || owner != "(updateStore).checkReadUpdateStore") && !portDeclaration[id]
					case "UpdateHold":
						referenced = path != pair && id != retainedHoldType
					case "InstallationHold":
						referenced = path != record && id != retainedHoldType
					case "UpdateSession":
						commandSession := path == updateInstallFile && slices.Contains([]string{updateInstallHolder, "updateGenerationConfig", updateInstallAnswer, "sessionInstalledTag", "recoverUpdate", "applyUpdate", "discardUpdate", "sessionRegistration"}, owner)
						referenced = !commandSession && (path != session || owner != "WithUpdateSession" && owner != "UpdateSession") &&
							!updateStageRunReference(path, owner, id.Name) && (path != updateStageCandidateFile || owner != "StageCandidate") &&
							(path != updateRunCandidateFile || owner != "MigrateTarget") &&
							(path != updateRunAdmissionFile || owner != "admitUpdate" && owner != "judgeAdmissionError") &&
							!updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name) &&
							!updateRunDriverReference(path, owner, id.Name)
					case "readUpdateTrust":
						referenced = (path != switchStep || owner != "(*updateSession).issueSwitchObservation") && (path != host || owner != "withUpdateHost") &&
							(path != updateSweepFile || owner != "(*updateSession).generationCapacity") && (path != updateStatusTrustFile || owner != updateStatusObserve)
					case "UnreadRecord":
						referenced = (path != reader || owner != "UpdateObservation") &&
							(path != updateStatusTrustFile || owner != updateStatusObserve) && (path != updateStatusRunFile || owner != "readStatus")
					case "revalidateUpdateJournal":
						referenced = (path != session || owner != "(*updateSession).revalidate") &&
							(path != host || owner != "withUpdateHost") && (path != projection || owner != "(*updateSession).projectionCheck")
					case "withUpdateHost":
						referenced = path != host || owner != "WithUpdateHost" && (owner != id.Name || !isFunction || id != function.Name)
					case "openUpdateRecordTarget", "settleManagedUpdateRecord":
						sessionCaller := owner == "(*updateSession).withUpdatePublication" && id.Name == "openUpdateRecordTarget" ||
							owner == "(*updateSession).settleUpdateRecord" && id.Name == "settleManagedUpdateRecord" || owner == "settleObservedUpdateRecord"
						referenced = (path != session || !sessionCaller && (owner != id.Name || !isFunction || id != function.Name)) &&
							(path != host || owner != "withUpdateHost")
					case "updateSettlementProbe":
						referenced = (path != session || !slices.Contains([]string{id.Name, "updateSession", "settleManagedUpdateRecord", "(*updateSession).settleUpdateRecord", "settleObservedUpdateRecord"}, owner)) &&
							(path != host || owner != "WithUpdateHost" && owner != "withUpdateHost")
					case "managedSettlementBeforeFileSync":
						referenced = path != session || owner != id.Name && owner != "settleManagedUpdateRecord"
					case "updateObservedRecord":
						referenced = (path != reader || !slices.Contains([]string{id.Name, "UpdateObservation", "updateObservationSeal", "readUpdateTrust", "UpdateHandoffSettlement", "(UpdateObservation).checkUpdateHandoff"}, owner)) &&
							(path != host || owner != "withUpdateHost") && (path != session || owner != "settleManagedUpdateRecord" && owner != "settleObservedUpdateRecord" && owner != "updateSession") &&
							(path != author || owner != "(*updateSession).checkSettledHandoff")
					case "updateObservedRecordOps":
						referenced = path != reader || !slices.Contains([]string{id.Name, "(*updateObservedRecordOps).inspectHandle", "readObservedUpdateRecord"}, owner)
					case "handoffRecord":
						referenced = (path != reader || !slices.Contains([]string{"UpdateObservation", "readUpdateTrust", "(UpdateObservation).SettledHandoff", "(UpdateObservation).checkUpdateHandoff", "sealUpdateHandoff"}, owner)) &&
							(path != author || owner != "(*updateSession).settleHandoff") && (path != namesReader || owner != "readUpdateNames") &&
							(path != host || owner != "withUpdateHost") && (path != switchStep || !slices.Contains([]string{"(*updateSession).publishHandoff",
							"(*updateSession).issueSwitchObservation", "(*updateSession).classifyHandoffPublication", "sameUpdateSwitchContext"}, owner))
					case "trustRecord":
						referenced = (path != reader || owner != "UpdateObservation" && owner != "readUpdateTrust") &&
							(path != author || owner != "(*updateSession).settleTrust") &&
							(path != host || owner != "withUpdateHost") &&
							(path != switchStep || owner != "(*updateSession).issueSwitchObservation") &&
							(path != updateStageFile || owner != "(*updateSession).advanceStageTrust")
					case "readObservedUpdateRecord", "decodeObservedUpdateTrust":
						referenced = path != reader || owner != "readUpdateTrust" && owner != "(UpdateObservation).checkUpdateHandoff" && (owner != id.Name || !isFunction || id != function.Name)
					case "decodeInstalledHandoff":
						referenced = (path != handoff || owner != "loadHandoff" && (owner != id.Name || !isFunction || id != function.Name)) &&
							(path != reader || owner != "readUpdateTrust" && owner != "(UpdateObservation).SettledHandoff") &&
							(path != namesReader || owner != "readUpdateNames")
					case "SettledHandoff":
						referenced = (path != reader || owner != "(UpdateObservation).SettledHandoff" || !isFunction || id != function.Name) &&
							(path != bridgeFacts || owner != "Selection") && !updateStageRunReference(path, owner, id.Name) &&
							!updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name)
					case "checkUpdateHandoff":
						referenced = (path != reader || !slices.Contains([]string{"(UpdateObservation).checkUpdateHandoff", "sealUpdateHandoff"}, owner)) &&
							(path != namesReader || owner != "readUpdateNames")
					case "SettleHandoff":
						referenced = (path != session || owner != "UpdateSession" && owner != "WithUpdateSession") &&
							(path != reader || owner != "(UpdateObservation).SettleHandoff" || !isFunction || id != function.Name) &&
							!updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name) &&
							!updateRunDriverReference(path, owner, id.Name)
					case "SettleTrust":
						referenced = path != session || owner != "UpdateSession" && owner != "WithUpdateSession"
					case "settleHandoff":
						referenced = (path != reader || owner != "UpdateObservation" && owner != "(UpdateObservation).SettleHandoff") &&
							(path != session || owner != "WithUpdateSession") &&
							(path != author || owner != "(*updateSession).settleHandoff" || !isFunction || id != function.Name) &&
							(path != host || owner != "withUpdateHost")
					case "settleTrust":
						referenced = (path != session || owner != "WithUpdateSession") &&
							(path != author || owner != "(*updateSession).settleTrust" || !isFunction || id != function.Name)
					case "settleObservedUpdateRecord":
						referenced = (path != session || owner != id.Name || !isFunction || id != function.Name) &&
							(path != host || owner != "withUpdateHost") &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).settleTrust")
					case "sealUpdateHandoff":
						referenced = (path != reader || owner != id.Name || !isFunction || id != function.Name) &&
							(path != host || owner != "withUpdateHost") &&
							(path != author || owner != "(*updateSession).settleHandoff")
					case "settledHandoff":
						referenced = (path != session || owner != "updateSession") &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).checkSettledHandoff") &&
							(path != switchStep || owner != "(*updateSession).publishHandoff") &&
							(path != updateStageFile || owner != "(*updateSession).advanceStageTrust") && !faultMethod
					case "handoffPublicationRefused":
						referenced = (path != session || owner != "updateSession" && owner != "WithUpdateSession") &&
							(path != switchStep || owner != "(*updateSession).publishHandoff")
					case "settlementProbe":
						referenced = (path != session || owner != "updateSession") &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).settleTrust")
					case "checkSettledHandoff":
						referenced = path != author || owner != "(*updateSession).settleHandoff" &&
							(owner != "(*updateSession).checkSettledHandoff" || !isFunction || id != function.Name)
					case "classifyHandoffPublication":
						referenced = path != switchStep || owner != "(*updateSession).publishHandoff" &&
							(owner != "(*updateSession).classifyHandoffPublication" || !isFunction || id != function.Name)
					case "UpdateHandoffSettlement":
						referenced = (path != reader || !slices.Contains([]string{"UpdateObservation", "UpdateHandoffSettlement", "(UpdateObservation).SettleHandoff", "(UpdateObservation).SettledHandoff", "sealUpdateHandoff"}, owner)) &&
							(path != session || owner != "UpdateSession") && (path != author || owner != "(*updateSession).settleHandoff") &&
							(path != host || owner != "withUpdateHost") && (path != bridgeFacts || owner != "Selection") && !updateStageRunReference(path, owner, id.Name) &&
							!updateDiscardRunReference(path, owner, id.Name) && !updateRunSwitchReference(path, owner, id.Name) &&
							!updateRunDriverReference(path, owner, id.Name)
					case "publishUpdateRecord", "settleUpdateRecord":
						referenced = path != session || owner != "(*updateSession)."+id.Name || !isFunction || id != function.Name
					case "publishUpdateRecordWith":
						referenced = (path != session || owner != "(*updateSession).publishUpdateRecord" &&
							(owner != "(*updateSession).publishUpdateRecordWith" || !isFunction || id != function.Name)) &&
							(path != switchStep || owner != "(*updateSession).publishHandoff") &&
							(path != updateStageFile || owner != "(*updateSession).advanceStageTrust")
					case "withUpdatePublication":
						referenced = path != session || (owner != "(*updateSession).publishUpdateRecordWith" &&
							owner != "(*updateSession).settleUpdateRecord" &&
							(owner != "(*updateSession).withUpdatePublication" || !isFunction || id != function.Name))
					case "checkHolds":
						referenced = (path != publication || owner != "managedPublicationProbe" && owner != "(*managedPublicationProbe).revalidateHolds") &&
							(path != session || owner != "(*updateSession).publishUpdateRecordWith" && owner != "(*updateSession).settleUpdateRecord") &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).settleTrust") &&
							(path != host || owner != "withUpdateHost")
					case "finalCheck":
						referenced = (path != publication || owner != "managedPublicationProbe" && owner != "(*managedRecordTarget).publishRecord") &&
							(path != switchStep || owner != "(*updateSession).switchActivation" && owner != "(*updateSession).publishHandoff")
					case "checkPublicationEffect":
						sweepEffect := path == updateSweepFile &&
							slices.Contains([]string{"(*updateSession).stageEffect", "(*updateSession).observeStages", "(*updateSession).sweepStage"}, owner)
						stageEffect := path == updateStageFile && slices.Contains([]string{"(*updateSession).stageUpdate",
							"(*updateSession).publishStage", "(*updateSession).proveStageClaim", "(*updateSession).sweepUpdateStage", "(*updateSession).stageBefore"}, owner)
						setInputHolds := path == updateInputFile && owner == "(*updateSession).readUpdateInput"
						selectionHolds := path == updateSelectionFile && owner == "(*updateSession).readUpdateSelection"
						referenced = !sweepEffect && !stageEffect && !setInputHolds && !selectionHolds && (path != session || !slices.Contains([]string{"(*updateSession).publishUpdateRecordWith",
							"(*updateSession).settleUpdateRecord", "(*updateSession).checkPublicationEffect"}, owner)) &&
							(path != author || owner != "(*updateSession).settleHandoff" && owner != "(*updateSession).settleTrust")
					case "revalidateHolds":
						referenced = (path != publication || !slices.Contains([]string{"(*managedPublicationProbe).revalidateHolds", "(*managedRecordTarget).createPending",
							"(*managedRecordTarget).publishRecord", "(*managedRecordTarget).afterFailure", "(*managedRecordTarget).syncDirectory"}, owner)) &&
							(path != session || owner != "settleManagedUpdateRecord" && owner != "settleObservedUpdateRecord")
					case "ProjectEntry", "ProjectBinding":
						referenced = (path != session || owner != "WithUpdateSession" && owner != "UpdateSession") && !updateDiscardRunReference(path, owner, id.Name)
					case "LookIdleNames":
						referenced = (path != session || owner != "WithUpdateSession" && owner != "UpdateSession") &&
							(path != updateRunAdmissionFile || owner != "admitUpdate") && !updateDiscardRunReference(path, owner, id.Name)
					case "RestoreIdleNames":
						referenced = (path != session || owner != "WithUpdateSession" && owner != "UpdateSession") &&
							(path != updateRunAdmissionFile || owner != "admitUpdate")
					case "projectEntry", "projectBinding":
						referenced = (path != session || owner != "WithUpdateSession") &&
							(path != projection || owner != "(*updateSession)."+id.Name || !isFunction || id != function.Name)
					case "lookIdleNames", "restoreIdleNames":
						referenced = (path != session || owner != "WithUpdateSession") &&
							(path != idleNames || owner != "(*updateSession)."+id.Name || !isFunction || id != function.Name)
					case "readIdleNames":
						referenced = (path != idleNames || owner != "(*updateSession).lookIdleNames" && owner != "(*updateSession).restoreIdleNames" &&
							(owner != "(*updateSession).readIdleNames" || !isFunction || id != function.Name)) &&
							(path != updateStageFile || owner != stageCensusMeasurementOwner)
					case "readIdleServiceBinding", "expectIdleServiceBinding":
						referenced = path != idleNames || owner != "(*updateSession).restoreIdleNames" &&
							(id.Name != "readIdleServiceBinding" || owner != "(*updateSession).readIdleNames") &&
							(owner != id.Name || !isFunction || id != function.Name)
					case "projectionProbe":
						referenced = (path != session || owner != "updateSession") && (path != projection || owner != "(*updateSession).projectionCheck")
					case "projectionPair", "projectionRelease", "projectionTargetUnavailable", "projectionEntryState", "projectionBindingState", "projectionCheck",
						"projectUpdateName", "projectServiceBinding", "settleProjection":
						nameRead := path == namesReader && owner == "readUpdateNames" && slices.Contains([]string{"projectionPair", "projectionEntryState", "projectionBindingState"}, id.Name)
						idleUse := path == idleNames && (id.Name == "projectionCheck" && owner == "(*updateSession).readIdleNames" ||
							(id.Name == "projectionCheck" || id.Name == "settleProjection") && owner == "(*updateSession).restoreIdleNames")
						referenced = !nameRead && !idleUse && (path != projection || !slices.Contains(projectionOwners, owner))
					case "ObserveNames":
						referenced = (path != session || owner != "UpdateSession" && owner != "WithUpdateSession") &&
							(path != namesReader || owner != "(UpdateObservation).ObserveNames" || !isFunction || id != function.Name) &&
							(path != updateStatusRunFile || owner != "ReadStatus") && !updateDiscardRunReference(path, owner, id.Name)
					case "observeNames":
						referenced = (path != session || owner != "WithUpdateSession") && (path != host || owner != "withUpdateHost") &&
							(path != reader || owner != "UpdateObservation") && (path != namesReader || owner != "(*updateSession).observeNames" && owner != "(UpdateObservation).ObserveNames") &&
							(path != updateStatusTrustFile || owner != updateStatusObserve)
					case "readUpdateNames", "updateNameVersion":
						referenced = (path != namesReader || !slices.Contains([]string{"(*updateSession).observeNames", "readUpdateNames", "updateNameVersion"}, owner)) &&
							(path != host || owner != "withUpdateHost" || id.Name != "readUpdateNames") &&
							(path != updateStatusTrustFile || owner != updateStatusObserve || id.Name != "readUpdateNames")
					case "writeInstallationEntry":
						referenced = (path != entryWriter || owner != "publishInstallationEntry" &&
							(owner != id.Name || !isFunction || id != function.Name)) &&
							(path != projection || owner != "(*updateSession).projectUpdateName") &&
							(path != idleNames || owner != "(*updateSession).restoreIdleNames")
					case "expectInstallationEntry":
						referenced = (path != entryWriter || owner != "writeInstallationEntry" &&
							(owner != id.Name || !isFunction || id != function.Name)) &&
							(path != projection || owner != "(*updateSession).projectUpdateName") &&
							(path != idleNames || owner != "(*updateSession).restoreIdleNames")
					case "publishServiceBinding":
						referenced = (path != bindingWriter || owner != "republishServiceBinding" &&
							(owner != id.Name || !isFunction || id != function.Name)) &&
							(path != projection || owner != "(*updateSession).projectServiceBinding") &&
							(path != idleNames || owner != "(*updateSession).restoreIdleNames")
					case "writeServiceBindingRecord":
						referenced = path != bindingWriter || owner != "publishServiceBinding" &&
							(owner != id.Name || !isFunction || id != function.Name)
					case "writeGuardedPrivateRecord":
						referenced = (path != bindingWriter || owner != "writeServiceBindingRecord") &&
							(path != privateWriter || owner != id.Name || !isFunction || id != function.Name)
					case "writePrivateRecordWithCheck":
						referenced = path != privateWriter || owner != "writePrivateRecord" && owner != "writeGuardedPrivateRecord" &&
							(owner != id.Name || !isFunction || id != function.Name)
					case "beforeBindingCleanup":
						referenced = (path != bindingWriter || owner != "writeServiceBindingRecord") &&
							(path != privateWriterUnix || owner != "unixPrivateRecordOps" && owner != "(*unixPrivateRecordOps).removeOwned")
					default:
						factReader := path == bridgeFacts && owner == "Selection" && slices.Contains([]string{"NextSelection", "NextOtherSelection", "NextUntouched", "NextPrestaged", "NextStaged", "NextIntent", "NextCommit", "NextDiscarded"}, id.Name) ||
							id.Name == "NextVersion" && (path == session && owner == "UpdateSession" || path == host && owner == "withUpdateHost" ||
								path == reader && owner == "UpdateObservation" || path == namesReader && slices.Contains([]string{"(UpdateObservation).ObserveNames", "(*updateSession).observeNames", "readUpdateNames"}, owner)) ||
							path == namesReader && owner == "updateNameVersion" && slices.Contains([]string{"NextVersion", "NextOriginal", "NextResult", "NextMissingVersion", "NextNotApplicable", "NextOtherVersion"}, id.Name)
						referenced = factRefs[id] && !updateDiscardRunReference(path, owner, id.Name) || nextRefs[id] && !factReader && !updateNextDisposalReference(path, owner, id.Name) &&
							!updateNextMarkReference(path, owner, id.Name) && !updateNextOpeningReference(path, owner, id.Name) && !updateNextPhysicalReference(path, owner, id.Name) &&
							!updateNextSettlementReference(path, owner, id.Name) && !updateNextForwardReference(path, owner, id.Name) && !updateDiscardRunReference(path, owner, id.Name) && !updateStatusNameReference(path, owner, id.Name) &&
							!updateNextPrivatePGReference(path, owner, id.Name) && !originComparisons[id] ||
							updateSweepProductionReference(path, owner, id.Name, isFunction && id == function.Name) || updateInputProductionReference(path, owner, id.Name)
					}
					if referenced {
						t.Errorf("%s: production reference to %s in %s", fset.PositionFor(id.Pos(), false), id.Name, owner)
					}
					return true
				})
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

const (
	updateHelperEntryName      = "DispatchUpdateProcessHelper"
	updateHelperEntryLinuxFile = "update_helper_entry_linux.go"
	updateHelperEntryOtherFile = "update_helper_entry_other.go"
)

func checkUpdateHelperEntryReferences(report func(string, ...any), fset *token.FileSet, path string, file *ast.File) {
	allowed := make(map[*ast.Ident]bool)
	mainFile := path == "cmd/witself/main.go" || path == "cmd/witself-service-host/main.go"
	entryFile := path == "internal/localcell/"+updateHelperEntryLinuxFile || path == "internal/localcell/"+updateHelperEntryOtherFile
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if entryFile && fn.Name.Name == updateHelperEntryName {
			allowed[fn.Name] = true
		}
		if mainFile && fn.Name.Name == "main" && fn.Body != nil && len(fn.Body.List) != 0 {
			if stmt, ok := fn.Body.List[0].(*ast.ExprStmt); ok {
				if selector := updateProbeEntryForwarding(stmt.X, "localcell."+updateHelperEntryName, "context.Background()"); selector != nil {
					allowed[selector.Sel] = true
				}
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && id.Name == updateHelperEntryName && !allowed[id] {
			report("%s: private update process dispatch outside its entry", fset.PositionFor(id.Pos(), false))
		}
		return true
	})
}

func TestUpdateHelperEntryReferenceFixtures(t *testing.T) {
	const cli = "cmd/witself/main.go"
	const host = "cmd/witself-service-host/main.go"
	const dispatch = "localcell.DispatchUpdateProcessHelper(context.Background())"
	const mainBody = "func main() { " + dispatch + "; ordinary() }\n"
	for _, row := range []struct {
		name, path, body string
		refusals         int
	}{
		{"cli_entry", cli, mainBody, 0},
		{"host_entry", host, mainBody, 0},
		{"late_cli_entry", cli, "func main() { ordinary(); " + dispatch + " }\n", 1},
		{"late_host_entry", host, "func main() { ordinary(); " + dispatch + " }\n", 1},
		{"command_calls_entry", "cmd/witself/local.go", "func start() { " + dispatch + " }\n", 1},
		{"entry_init_alias", cli, mainBody + "var dispatch = localcell.DispatchUpdateProcessHelper\n", 1},
		{"duplicate_entry", host, mainBody + "func run() { " + dispatch + " }\n", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				fset := token.NewFileSet()
				source := strings.ReplaceAll("package main\n"+row.body, "\n", ending)
				file, err := parser.ParseFile(fset, row.path, source, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var refusals int
				checkUpdateHelperEntryReferences(func(message string, args ...any) {
					refusal := fmt.Sprintf(message, args...)
					if !strings.HasSuffix(refusal, "private update process dispatch outside its entry") {
						t.Errorf("unexpected entry refusal: %s", refusal)
					}
					refusals++
				}, fset, row.path, file)
				if refusals != row.refusals {
					t.Errorf("helper entry with %q reported %d refusals, want %d", ending, refusals, row.refusals)
				}
			}
		})
	}
}

// The single registration admission belongs immediately after the owner lock
// and before either inspecting or publishing the registration record.
const registrationStartPrefix = `
root := d.Root
paths := plannedPaths(adapter, d)
if !paths.valid(d.InstallationID) { return false, ServiceConflict }
owner, err := lockfile.AcquireExisting(ctx, root, ".owner.lock")
for err == lockfile.ErrBusy && wait != nil && wait(ctx) {
 owner, err = lockfile.AcquireExisting(ctx, root, ".owner.lock")
}
if err != nil { return false, err }
defer func() { _ = owner.Close() }()
cell, err := localcell.New(localcell.Config{Root: root})
if err != nil { return false, ServiceConflict }
if err := cell.AdmitServiceRegistration(ctx); err != nil { return false, err }
`

func registrationStartAdmission(fn *ast.FuncDecl) *ast.Ident {
	want := admissionStatements(registrationStartPrefix)
	if fn.Body == nil || len(fn.Body.List) < len(want) {
		return nil
	}
	for index, statement := range want {
		if admissionNodeText(fn.Body.List[index]) != statement {
			return nil
		}
	}
	last := fn.Body.List[len(want)-1].(*ast.IfStmt)
	return last.Init.(*ast.AssignStmt).Rhs[0].(*ast.CallExpr).Fun.(*ast.SelectorExpr).Sel
}

func TestRegistrationStartAdmissionRows(t *testing.T) {
	const gate = "if err := cell.AdmitServiceRegistration(ctx); err != nil { return false, err }"
	for _, row := range []struct {
		name, source string
		accepted     bool
	}{
		{"held", registrationStartPrefix, true},
		{"missing", strings.Replace(registrationStartPrefix, gate, "", 1), false},
		{"late", strings.Replace(registrationStartPrefix, gate, "readExistingRecord()\n"+gate, 1), false},
		{"released", strings.Replace(registrationStartPrefix, gate, "_ = owner.Close()\n"+gate, 1), false},
		{"not_propagated", strings.Replace(registrationStartPrefix, gate, "_ = cell.AdmitServiceRegistration(ctx)", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				source := "package install\nfunc recordRegistration() (bool, error) {" + row.source + "}"
				file, err := parser.ParseFile(token.NewFileSet(), "registration_linux.go", strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				fn := file.Decls[0].(*ast.FuncDecl)
				if accepted := registrationStartAdmission(fn) != nil; accepted != row.accepted {
					t.Fatalf("registration admission accepted = %t, want %t", accepted, row.accepted)
				}
			}
		})
	}
}

const updateSweepFile = "internal/localcell/trust/update_sweep_linux.go"
const updateStageFile = "internal/localcell/trust/update_stage_linux.go"
const stageMeasurementOwner = "(*updateSession).measureUpdateStage"
const stageCensusMeasurementOwner = "(*updateSession).measureStageCensus"
const updateInputFile = "internal/localcell/trust/update_input_linux.go"
const updateSelectionFile = "internal/localcell/trust/update_selection_linux.go"
const updateFaultFile = "internal/localcell/trust/update_fault_linux.go"
const updateFaultOwner = "(*updateSession).faultBound"

func updateSessionMemberReferences(path, owner string, node ast.Node, public, private string) map[*ast.Ident]bool {
	if path != "internal/localcell/trust/update_session_linux.go" {
		return nil
	}
	allowed := map[*ast.Ident]bool{}
	switch owner {
	case "UpdateSession":
		if spec, ok := node.(*ast.TypeSpec); ok {
			if session, ok := spec.Type.(*ast.StructType); ok {
				for _, field := range session.Fields.List {
					if len(field.Names) == 1 && field.Names[0].Name == public {
						allowed[field.Names[0]] = true
					}
				}
			}
		}
	case "WithUpdateSession":
		ast.Inspect(node, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			name, ok := literal.Type.(*ast.Ident)
			if !ok || name.Name != "UpdateSession" {
				return true
			}
			for _, element := range literal.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					key, named := field.Key.(*ast.Ident)
					value, selected := field.Value.(*ast.SelectorExpr)
					if named && key.Name == public && selected && types.ExprString(value) == "s."+private {
						allowed[key], allowed[value.Sel] = true, true
					}
				}
			}
			return true
		})
	}
	return allowed
}

func updateInputProductionReference(path, owner, name string) bool {
	const session = "internal/localcell/trust/update_session_linux.go"
	switch name {
	case "ReadUpdateInput":
		return (path != session || owner != "UpdateSession" && owner != "WithUpdateSession") &&
			(path != updateRunAdmissionFile || owner != "admitUpdate")
	case "readUpdateInput":
		return (path != session || owner != "WithUpdateSession") &&
			(path != updateInputFile || owner != "(*updateSession).readUpdateInput")
	case "updateInputReceipt", "inputProbe":
		return (path != session || owner != "updateSession") && path != updateInputFile
	case "openUpdateInput", "updateInputDirectory", "sameUpdateInput":
		return path != updateInputFile
	}
	return false
}

func TestUpdateInputProductionReferenceRows(t *testing.T) {
	for _, name := range []string{"ReadUpdateInput", "readUpdateInput", "updateInputReceipt", "inputProbe", "openUpdateInput", "updateInputDirectory", "sameUpdateInput"} {
		t.Run(name, func(t *testing.T) {
			if !updateInputProductionReference("internal/localcell/install/install_linux_amd64.go", "install", name) {
				t.Fatalf("installation can reach set intake through %s", name)
			}
		})
	}
}

// updateHeldCallIssue pins what the entrance, the launch, the three callers of the answer,
// and the answer itself hand on. Both contexts have one type, and only the source
// shows an exchange. A function without a case here gets no issue: a name that
// only the lists of checkUpdateSelectionReferences admit is not pinned, and a new
// caller of one of the two needs its case.
func updateHeldCallIssue(function *ast.FuncDecl) string {
	type step struct {
		name     string
		contexts []string
	}
	both := []string{"work", "operation"}
	callee, fourth, command, started := updateInstallAnswer, "run.Finish", "update.ResultApply", `""`
	discarded, reconciled := "run.DiscardResult{}", "result"
	calls := func(node ast.Node, name string) (found []*ast.CallExpr) {
		ast.Inspect(node, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && types.ExprString(call.Fun) == name {
				found = append(found, call)
			}
			return true
		})
		return found
	}
	var wanted []step
	switch function.Name.Name {
	case "recoverUpdate":
		wanted = []step{{"run.Reconcile", both[1:]}}
	case "discardUpdate":
		wanted, command = []step{{"run.DiscardAndAbort", both}}, "update.ResultDiscard"
		discarded, reconciled = "result", "reconciled"
	case "applyUpdate":
		wanted, started, reconciled = []step{{"run.Apply", both}}, "result.Operation", "result.Reconciled"
	case updateInstallAnswer:
		callee, fourth, command = updateInstallHolder, "run.ReplacedRelease", ""
		wanted = []step{{"step", both}, {"finish", both[1:]}}
	case updateInstallRun:
		// Without the ID another installation at the same root would be updated under this one's name.
		for _, name := range []string{"recoverUpdate", "discardUpdate", "applyUpdate"} {
			if found := calls(function, name); len(found) != 1 || len(found[0].Args) < 3 || types.ExprString(found[0].Args[2]) != "id" {
				return "does not hand " + name + " the installation's ID"
			}
		}
		return ""
	case updateLaunchCalls:
		// The member is a literal. Its own three parameters go on in their order.
		found, uses := calls(function, "recoverUpdate"), 0
		ast.Inspect(function, func(node ast.Node) bool {
			if name, ok := node.(*ast.Ident); ok && name.Name == "recoverUpdate" {
				uses++
			}
			return true
		})
		if len(found) != 1 || uses != 1 {
			return "does not call recoverUpdate once"
		}
		var given []string
		ast.Inspect(function, func(node ast.Node) bool {
			if literal, ok := node.(*ast.FuncLit); ok && literal.Pos() <= found[0].Pos() && found[0].End() <= literal.End() {
				given = nil
				for _, field := range literal.Type.Params.List {
					for _, name := range field.Names {
						given = append(given, name.Name)
					}
				}
			}
			return true
		})
		if len(given) != 3 || len(found[0].Args) != 3 {
			return "does not hand recoverUpdate the member's three arguments"
		}
		for i, what := range []string{"context", "root", "ID"} {
			if types.ExprString(found[0].Args[i]) != given[i] {
				return "does not hand recoverUpdate the member's " + what
			}
		}
		return ""
	default:
		return ""
	}
	held := calls(function, callee)
	if len(held) != 1 || len(held[0].Args) != 5 {
		return "does not call " + callee + " once"
	}
	if types.ExprString(held[0].Args[3]) != fourth {
		return "does not hand on " + fourth
	}
	callback, ok := held[0].Args[4].(*ast.FuncLit)
	if !ok {
		return "does not hand on a function literal"
	}
	var names []string
	for _, field := range callback.Type.Params.List {
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	// Without a name for WORK, the literal would ask the caller's own context.
	if len(names) < 2 || !slices.Equal(names[:2], both) {
		return "does not name its contexts work and operation"
	}
	for _, step := range wanted {
		found := calls(callback, step.name)
		if len(found) != 1 || len(found[0].Args) < len(step.contexts) {
			return "does not call " + step.name + " once"
		}
		for i, want := range step.contexts {
			if types.ExprString(found[0].Args[i]) != want {
				return "does not hand " + step.name + " the right contexts"
			}
		}
	}
	if command == "" {
		return ""
	}
	endings := calls(callback, "run.EndingOf")
	if len(endings) != 1 || len(endings[0].Args) != 6 {
		return "does not call run.EndingOf once"
	}
	for _, rule := range []struct {
		argument int
		want     string
	}{{0, command}, {1, started}, {2, discarded}, {3, reconciled}, {4, "work.Err() != nil"}, {5, "stepErr"}} {
		if types.ExprString(endings[0].Args[rule.argument]) != rule.want {
			return "does not hand run.EndingOf " + rule.want
		}
	}
	return ""
}

func checkUpdateSelectionReferences(report func(string, ...any), fset *token.FileSet, path string, file *ast.File) {
	const session = "internal/localcell/trust/update_session_linux.go"
	const bridge = "internal/localcell/trust/handoff_bridge.go"
	runSibling := filepath.ToSlash(filepath.Dir(path))+"/" == updateRunPath
	runRefs := updateNamedReferences(file, map[string]bool{
		"Reconcile": true, "reconcile": true, "RecoverStart": true, "ReplacedRelease": true,
		"Apply": true, "apply": true, "admitUpdate": true, "DiscardAndAbort": true, "discardAndAbort": true, "Discard": true,
	}, updateRunPackage, runSibling)
	discardRefs := updateNamedReferences(file, map[string]bool{
		"DiscardReadHappened": true, "DiscardNothingToDiscard": true,
	}, updateNextImport, filepath.ToSlash(filepath.Dir(path)) == updateNextPackage)
	for _, declaration := range file.Decls {
		referencesDeclarations(declaration, func(owner string, node ast.Node) {
			if path == updateSelectionFile {
				if owner == "init" {
					report("%s: private update selection declares init", fset.PositionFor(node.Pos(), false))
				}
				checkPrivateProbeInitializer(report, fset, node, "update selection")
			}
			function, isFunction := node.(*ast.FuncDecl)
			if isFunction && (path == updateInstallFile || path == updateLaunchFile) {
				if issue := updateHeldCallIssue(function); issue != "" {
					report("%s: %s %s", fset.PositionFor(function.Pos(), false), owner, issue)
				}
			}
			wiring := map[*ast.Ident]bool{}
			ast.Inspect(node, func(node ast.Node) bool {
				if literal, ok := node.(*ast.CompositeLit); ok && path == session && owner == "WithUpdateSession" {
					selectionSessionWiring(literal, wiring)
				}
				id, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				definition := isFunction && function.Name == id
				selectionRead := path == updateSelectionFile && owner == "(*updateSession).readUpdateSelection"
				selectionCollect := path == updateSelectionFile && owner == "(*updateSession).collectUpdateSelection"
				var forbidden bool
				switch id.Name {
				case "FinishCommitted":
					forbidden = (path != updateRunForwardLinux || owner != id.Name || !definition) && !updateRunDriverReference(path, owner, id.Name)
				case "Reconcile":
					forbidden = runRefs[id] && (path != updateRunReconcileLinux || !definition) &&
						(path != updateRunApplyFile || owner != "Apply" && owner != "DiscardAndAbort") &&
						(path != updateInstallFile || owner != "recoverUpdate") && !updateRunDriverReference(path, owner, id.Name)
				case "reconcile":
					forbidden = runRefs[id] && (path != updateRunReconcileFile || !definition) &&
						(path != updateRunReconcileLinux || owner != "Reconcile") && (path != updateRunStartLinux || owner != "RecoverStart")
				case "RecoverStart":
					forbidden = runRefs[id] && (path != updateRunStartLinux || owner != id.Name || !definition) &&
						(path != updateHostStartFile || owner != "newUpdateSteps")
				case "ReplacedRelease":
					forbidden = runRefs[id] && (path != updateRunReconcileFile || !definition) &&
						(path != updateInstallFile || owner != updateInstallAnswer) &&
						(path != updateHostStartFile || owner != "newUpdateSteps")
				case "newUpdateSteps":
					forbidden = !definition && (path != updateHostStartFile || owner != "(*Start).RecoverUpdate")
				case "RecoverUpdate":
					forbidden = !definition && (path != "cmd/witself-service-host/launch_linux.go" || owner != "launch")
				case "Apply":
					forbidden = runRefs[id] && (path != updateRunApplyFile || !definition) && (path != updateInstallFile || owner != "applyUpdate")
				case "DiscardAndAbort":
					forbidden = runRefs[id] && (path != updateRunApplyFile || !definition) && (path != updateInstallFile || owner != "discardUpdate")
				case "apply", "admitUpdate":
					forbidden = runRefs[id] && (path != updateRunApplyFile || owner != "Apply") &&
						(path != updateRunApplyFile || id.Name != "apply" || !definition) &&
						(path != updateRunAdmissionFile || id.Name != "admitUpdate" || !definition)
				case "discardAndAbort", "Discard":
					forbidden = runRefs[id] && (path != updateRunApplyFile || owner != "DiscardAndAbort") &&
						(path != updateRunApplyFile || id.Name != "discardAndAbort" || !definition) &&
						(path != updateDiscardRunFile || id.Name != "Discard" || !definition)
				case "DiscardReadHappened":
					forbidden = discardRefs[id] && (path != updateDiscardRunFile || owner != "Discard") &&
						(path != updateNextPackage+"/discard.go" || owner != "DiscardReadHappened" && owner != "ReadDiscard") &&
						!updateDiscardRunReference(path, owner, id.Name)
				case "DiscardNothingToDiscard":
					forbidden = discardRefs[id] && (path != updateNormalizeFile || owner != "checkDiscard") &&
						(path != updateRunResultFile || owner != "finish") &&
						(path != updateNextPackage+"/discard.go" || owner != "DiscardNothingToDiscard" && owner != "AdmitDiscard") &&
						!updateDiscardRunReference(path, owner, id.Name)
				case "recoverUpdate", "applyUpdate", "discardUpdate":
					forbidden = strings.HasPrefix(path, "internal/localcell/install/") &&
						(path != updateInstallFile || !definition && owner != updateInstallRun) &&
						(path != updateLaunchFile || owner != updateLaunchCalls || id.Name != "recoverUpdate")
				case updateInstallAnswer:
					forbidden = strings.HasPrefix(path, "internal/localcell/install/") &&
						(path != updateInstallFile || !definition && owner != "recoverUpdate" && owner != "applyUpdate" && owner != "discardUpdate")
				case updateInstallHolder:
					forbidden = strings.HasPrefix(path, "internal/localcell/install/") &&
						(path != updateInstallFile || !definition && owner != updateInstallAnswer)
				case "ReadUpdateSelection":
					forbidden = !wiring[id] && (path != session || owner != "UpdateSession") &&
						(path != updateStageCandidateFile || owner != "StageCandidate") &&
						(path != updateRunAdmissionFile || owner != "admitUpdate") && !updateDiscardRunReference(path, owner, id.Name)
				case "UpdateSelectionInput":
					forbidden = !selectionRead && !selectionCollect && (path != session || owner != "UpdateSession") &&
						(path != updateSelectionFile || owner != id.Name) && (path != updateRunAdmissionFile || owner != "admissionAnswer") &&
						!updateDiscardRunReference(path, owner, id.Name)
				case "readUpdateSelection":
					forbidden = !wiring[id] && (!selectionRead || !definition)
				case "collectUpdateSelection":
					forbidden = !selectionRead && (!selectionCollect || !definition)
				case "sameUpdateSelectionObservation":
					forbidden = !selectionRead && (path != updateSelectionFile || !definition) &&
						(path != updateStageFile || owner != stageMeasurementOwner)
				case "DecodeSavedHandoff":
					forbidden = (path != bridge || !definition) && !updateDiscardRunReference(path, owner, id.Name)
				case "prospectiveHandoffAnchor":
					forbidden = !selectionCollect && (path != bridge || !definition)
				}
				if forbidden {
					report("%s: production reference to %s in %s", fset.PositionFor(id.Pos(), false), id.Name, owner)
				}
				return true
			})
		})
	}
}

func selectionSessionWiring(literal *ast.CompositeLit, allowed map[*ast.Ident]bool) {
	kind, ok := literal.Type.(*ast.Ident)
	if !ok || kind.Name != "UpdateSession" {
		return
	}
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		id, ok := field.Key.(*ast.Ident)
		if !ok || id.Name != "ReadUpdateSelection" {
			continue
		}
		allowed[id] = true
		if method, ok := field.Value.(*ast.SelectorExpr); ok && method.Sel.Name == "readUpdateSelection" && types.ExprString(method.X) == "s" {
			allowed[method.Sel] = true
		}
	}
}

func TestUpdateSelectionProductionReferenceRows(t *testing.T) {
	held := func(caller, callee, fourth, contexts, steps string) string {
		return "package install; import \"" + updateRunPackage + "\"; func " + caller + "() { " + callee +
			"(work, root, id, " + fourth + ", func(" + contexts + " context.Context) { " + steps + " }) }"
	}
	const named = "work, operation"
	const reconciled, discarded, applied = "run.Reconcile(operation); ", "run.DiscardAndAbort(work, operation); ", "run.Apply(work, operation); "
	const answered = "step(work, operation); finish(operation)"
	ending := func(arguments string) string { return "run.EndingOf(" + arguments + ")" }
	recovered := ending(`update.ResultApply, "", run.DiscardResult{}, result, work.Err() != nil, stepErr`)
	gaveUp := ending(`update.ResultDiscard, "", result, reconciled, work.Err() != nil, stepErr`)
	started := ending("update.ResultApply, result.Operation, run.DiscardResult{}, result.Reconciled, work.Err() != nil, stepErr")
	entrance := func(recovery, discard, apply string) string {
		return "package install; func " + updateInstallRun + "() { recoverUpdate(ctx, root, " + recovery + "); discardUpdate(ctx, root, " + discard + "); applyUpdate(ctx, root, " + apply + ") }"
	}
	launch := func(steps string) string {
		return "package install; func " + updateLaunchCalls + "() { calls.update = func(ctx context.Context, root, id string) { " + steps + " } }"
	}
	recovery := func(fourth, contexts, steps string) string {
		return held("recoverUpdate", updateInstallAnswer, fourth, contexts, steps)
	}
	discard := func(fourth, contexts, steps string) string {
		return held("discardUpdate", updateInstallAnswer, fourth, contexts, steps)
	}
	apply := func(fourth, contexts, steps string) string {
		return held("applyUpdate", updateInstallAnswer, fourth, contexts, steps)
	}
	answer := func(fourth, contexts, steps string) string {
		return held(updateInstallAnswer, updateInstallHolder, fourth, contexts, steps)
	}
	for _, row := range []struct {
		name, path, source, refusal string
	}{
		{"shipped_caller", "cmd/witself/selection.go",
			"package main; func command(s interface{}) { _, _ = s.ReadUpdateSelection(nil) }",
			"production reference to ReadUpdateSelection in command"},
		{"shipped_forward_caller", "cmd/witself/selection.go",
			"package main; func command() { _ = run.FinishCommitted }",
			"production reference to FinishCommitted in command"},
		{"shipped_reconcile_caller", "cmd/witself/selection.go",
			"package main; import updateRun \"" + updateRunPackage + "\"; func command() { _ = updateRun.Reconcile }",
			"production reference to Reconcile in command"},
		{"shipped_reconcile_sibling", updateRunForwardLinux,
			"package run; func command() { _ = reconcile }",
			"production reference to reconcile in command"},
		{"reconcile_start_wrong_owner", updateRunStartLinux,
			"package run; func otherFunction() { _ = reconcile }",
			"production reference to reconcile in otherFunction"},
		{"shipped_recover_start_caller", updateStatusInstallFile,
			"package install; import updateRun \"" + updateRunPackage + "\"; func start() { _ = updateRun.RecoverStart }",
			"production reference to RecoverStart in start"},
		{"host_start_recover_wrong_owner", updateHostStartFile,
			"package hostentry; import \"" + updateRunPackage + "\"; func other() { _ = run.RecoverStart }",
			"production reference to RecoverStart in other"},
		{"host_start_recover_other_file", "internal/localcell/hostentry/start_linux.go",
			"package hostentry; import \"" + updateRunPackage + "\"; func newUpdateSteps() { _ = run.RecoverStart }",
			"production reference to RecoverStart in newUpdateSteps"},
		{"host_start_replaced_wrong_owner", updateHostStartFile,
			"package hostentry; import \"" + updateRunPackage + "\"; func other() { _ = run.ReplacedRelease }",
			"production reference to ReplacedRelease in other"},
		{"host_start_replaced_other_file", "internal/localcell/hostentry/start_linux.go",
			"package hostentry; import \"" + updateRunPackage + "\"; func newUpdateSteps() { _ = run.ReplacedRelease }",
			"production reference to ReplacedRelease in newUpdateSteps"},
		{"host_start_steps_wrong_owner", updateHostStartFile,
			"package hostentry; func other() { _ = newUpdateSteps }",
			"production reference to newUpdateSteps in other"},
		{"host_start_steps_other_file", "internal/localcell/hostentry/start_linux.go",
			"package hostentry; func (*Start) RecoverUpdate() { _ = newUpdateSteps }",
			"production reference to newUpdateSteps in (*Start).RecoverUpdate"},
		{"host_start_entry_other_caller", "cmd/witself-service-host/launch_linux.go",
			"package main; func other() { _ = start.RecoverUpdate }",
			"production reference to RecoverUpdate in other"},
		{"host_start_entry_install", updateStatusInstallFile,
			"package install; func launch() { _ = start.RecoverUpdate }",
			"production reference to RecoverUpdate in launch"},
		{"foreign_apply_reconcile", updateRunApplyFile,
			"package run; func command() { _ = Reconcile }",
			"production reference to Reconcile in command"},
		{"foreign_driver_finish", updateRunDriverFile,
			"package run; func driveUpdate() { _ = FinishCommitted }",
			"production reference to FinishCommitted in driveUpdate"},
		{"foreign_driver_reconcile", updateRunDriverFile,
			"package run; func driveUpdate() { _ = Reconcile }",
			"production reference to Reconcile in driveUpdate"},
		{"foreign_replaced_release", updateInstallFile,
			"package install; import \"" + updateRunPackage + "\"; func command() { _ = run.ReplacedRelease }",
			"production reference to ReplacedRelease in command"},
		{"foreign_apply", updateInstallFile,
			"package install; import \"" + updateRunPackage + "\"; func command() { _ = run.Apply }",
			"production reference to Apply in command"},
		{"foreign_apply_step", updateRunApplyFile,
			"package run; func command() { _ = apply }",
			"production reference to apply in command"},
		{"foreign_admission", updateRunApplyFile,
			"package run; func command() { _ = admitUpdate }",
			"production reference to admitUpdate in command"},
		{"foreign_discard_and_abort", updateInstallFile,
			"package install; import \"" + updateRunPackage + "\"; func command() { _ = run.DiscardAndAbort }",
			"production reference to DiscardAndAbort in command"},
		{"foreign_discard_and_abort_step", updateRunApplyFile,
			"package run; func command() { _ = discardAndAbort }",
			"production reference to discardAndAbort in command"},
		{"foreign_discard", updateRunApplyFile,
			"package run; func command() { _ = Discard }",
			"production reference to Discard in command"},
		{"foreign_discard_readback", updateRunApplyFile,
			"package run; import \"" + updateNextImport + "\"; func command() { _ = update.DiscardReadHappened }",
			"production reference to DiscardReadHappened in command"},
		{"foreign_discard_refusal", updateRunApplyFile,
			"package run; import \"" + updateNextImport + "\"; func command() { _ = update.DiscardNothingToDiscard }",
			"production reference to DiscardNothingToDiscard in command"},
		{"shipped_install_recover", "internal/localcell/install/service_linux_amd64.go",
			"package install; func command() { _ = recoverUpdate }",
			"production reference to recoverUpdate in command"},
		{"shipped_install_apply", "internal/localcell/install/service_linux_amd64.go",
			"package install; func command() { _ = applyUpdate }",
			"production reference to applyUpdate in command"},
		{"shipped_install_discard", "internal/localcell/install/service_linux_amd64.go",
			"package install; func command() { _ = discardUpdate }",
			"production reference to discardUpdate in command"},
		{"shipped_install_holder", "internal/localcell/install/service_linux_amd64.go",
			"package install; func command() { _ = " + updateInstallHolder + " }",
			"production reference to " + updateInstallHolder + " in command"},
		{"shipped_install_answer", "internal/localcell/install/service_linux_amd64.go",
			"package install; func command() { _ = " + updateInstallAnswer + " }",
			"production reference to " + updateInstallAnswer + " in command"},
		{"foreign_recover", updateInstallFile, "package install; func command() { _ = recoverUpdate }",
			"production reference to recoverUpdate in command"},
		{"foreign_answer", updateInstallFile, "package install; func command() { _ = " + updateInstallAnswer + " }",
			"production reference to " + updateInstallAnswer + " in command"},
		{"foreign_holder", updateInstallFile, "package install; func command() { _ = " + updateInstallHolder + " }",
			"production reference to " + updateInstallHolder + " in command"},
		{"held_recover_fourth", updateInstallFile, recovery("idle", named, reconciled+recovered),
			"recoverUpdate does not hand on run.Finish"},
		{"held_recover_names", updateInstallFile, recovery("run.Finish", "operation, work", reconciled+recovered),
			"recoverUpdate does not name its contexts work and operation"},
		{"held_recover_unnamed_work", updateInstallFile, recovery("run.Finish", "_, operation", reconciled+recovered),
			"recoverUpdate does not name its contexts work and operation"},
		{"held_recover_work", updateInstallFile, recovery("run.Finish", named, "run.Reconcile(work); "+recovered),
			"recoverUpdate does not hand run.Reconcile the right contexts"},
		{"held_recover_second_scope", updateInstallFile, recovery("run.Finish", named, reconciled+recovered+"; "+updateInstallAnswer+"()"),
			"recoverUpdate does not call " + updateInstallAnswer + " once"},
		{"held_recover_second_step", updateInstallFile, recovery("run.Finish", named, reconciled+reconciled+recovered),
			"recoverUpdate does not call run.Reconcile once"},
		{"held_recover_literal", updateInstallFile, "package install; import \"" + updateRunPackage + "\"; func recoverUpdate() { " + updateInstallAnswer + "(work, root, id, run.Finish, saved) }",
			"recoverUpdate does not hand on a function literal"},
		{"held_recover_second_ending", updateInstallFile, recovery("run.Finish", named, reconciled+recovered+"; "+recovered),
			"recoverUpdate does not call run.EndingOf once"},
		{"held_recover_ending_command", updateInstallFile, recovery("run.Finish", named, reconciled+gaveUp),
			"recoverUpdate does not hand run.EndingOf update.ResultApply"},
		{"held_recover_ending_canceled", updateInstallFile, recovery("run.Finish", named, reconciled+strings.Replace(recovered, "work.Err()", "operation.Err()", 1)),
			"recoverUpdate does not hand run.EndingOf work.Err() != nil"},
		{"held_recover_ending_discard", updateInstallFile, recovery("run.Finish", named, reconciled+strings.Replace(recovered, "run.DiscardResult{}", "discard", 1)),
			"recoverUpdate does not hand run.EndingOf run.DiscardResult{}"},
		{"held_recover_ending_error", updateInstallFile, recovery("run.Finish", named, reconciled+strings.Replace(recovered, "stepErr", "nil", 1)),
			"recoverUpdate does not hand run.EndingOf stepErr"},
		{"held_discard_ending_result", updateInstallFile, discard("run.Finish", named, discarded+strings.Replace(gaveUp, "result", "run.DiscardResult{}", 1)),
			"discardUpdate does not hand run.EndingOf result"},
		{"held_discard_ending_reconciled", updateInstallFile, discard("run.Finish", named, discarded+strings.Replace(gaveUp, "reconciled", "run.Reconciled{}", 1)),
			"discardUpdate does not hand run.EndingOf reconciled"},
		{"held_apply_ending_reconciled", updateInstallFile, apply("run.Finish", named, applied+strings.Replace(started, "result.Reconciled", "run.Reconciled{}", 1)),
			"applyUpdate does not hand run.EndingOf result.Reconciled"},
		{"held_run_recover_id", updateInstallFile, entrance(`""`, "id", "id"),
			updateInstallRun + " does not hand recoverUpdate the installation's ID"},
		{"held_run_discard_id", updateInstallFile, entrance("id", `""`, "id"),
			updateInstallRun + " does not hand discardUpdate the installation's ID"},
		{"held_run_apply_id", updateInstallFile, entrance("id", "id", `""`),
			updateInstallRun + " does not hand applyUpdate the installation's ID"},
		{"launch_recover_owner", updateLaunchFile, "package install; func command() { _ = recoverUpdate }",
			"production reference to recoverUpdate in command"},
		{"launch_recover_file", "internal/localcell/install/service_linux_amd64.go",
			"package install; func " + updateLaunchCalls + "() { _ = recoverUpdate }",
			"production reference to recoverUpdate in " + updateLaunchCalls},
		{"launch_apply", updateLaunchFile, launch("recoverUpdate(ctx, root, id); applyUpdate()"),
			"production reference to applyUpdate in " + updateLaunchCalls},
		{"launch_discard", updateLaunchFile, launch("recoverUpdate(ctx, root, id); discardUpdate()"),
			"production reference to discardUpdate in " + updateLaunchCalls},
		{"launch_recover_no_id", updateLaunchFile, launch(`recoverUpdate(ctx, root, "")`),
			updateLaunchCalls + " does not hand recoverUpdate the member's ID"},
		{"launch_recover_root", updateLaunchFile, launch("recoverUpdate(ctx, path, id)"),
			updateLaunchCalls + " does not hand recoverUpdate the member's root"},
		{"launch_recover_context", updateLaunchFile, launch("recoverUpdate(work, root, id)"),
			updateLaunchCalls + " does not hand recoverUpdate the member's context"},
		{"launch_recover_second", updateLaunchFile, launch("recoverUpdate(ctx, root, id); recoverUpdate(ctx, root, id)"),
			updateLaunchCalls + " does not call recoverUpdate once"},
		{"launch_recover_value", updateLaunchFile, launch(`recoverUpdate(ctx, root, id); again := recoverUpdate; again(ctx, root, "")`),
			updateLaunchCalls + " does not call recoverUpdate once"},
		{"launch_recover_outside", updateLaunchFile, "package install; func " + updateLaunchCalls + "(ctx context.Context, root, id string) { recoverUpdate(ctx, root, id) }",
			updateLaunchCalls + " does not hand recoverUpdate the member's three arguments"},
		{"held_discard_fourth", updateInstallFile, discard("idle", named, discarded+gaveUp),
			"discardUpdate does not hand on run.Finish"},
		{"held_discard_names", updateInstallFile, discard("run.Finish", "operation, work", discarded+gaveUp),
			"discardUpdate does not name its contexts work and operation"},
		{"held_discard_unnamed_work", updateInstallFile, discard("run.Finish", "_, operation", discarded+gaveUp),
			"discardUpdate does not name its contexts work and operation"},
		{"held_discard_exchange", updateInstallFile, discard("run.Finish", named, "run.DiscardAndAbort(operation, work); "+gaveUp),
			"discardUpdate does not hand run.DiscardAndAbort the right contexts"},
		{"held_discard_ending_command", updateInstallFile, discard("run.Finish", named, discarded+recovered),
			"discardUpdate does not hand run.EndingOf update.ResultDiscard"},
		{"held_apply_fourth", updateInstallFile, apply("idle", named, applied+started),
			"applyUpdate does not hand on run.Finish"},
		{"held_apply_names", updateInstallFile, apply("run.Finish", "operation, work", applied+started),
			"applyUpdate does not name its contexts work and operation"},
		{"held_apply_unnamed_work", updateInstallFile, apply("run.Finish", "_, operation", applied+started),
			"applyUpdate does not name its contexts work and operation"},
		{"held_apply_exchange", updateInstallFile, apply("run.Finish", named, "run.Apply(operation, work); "+started),
			"applyUpdate does not hand run.Apply the right contexts"},
		{"held_apply_ending_started", updateInstallFile, apply("run.Finish", named, applied+recovered),
			"applyUpdate does not hand run.EndingOf result.Operation"},
		{"held_answer_fourth", updateInstallFile, answer("idle", named, answered),
			updateInstallAnswer + " does not hand on run.ReplacedRelease"},
		{"held_answer_names", updateInstallFile, answer("run.ReplacedRelease", "operation, work", answered),
			updateInstallAnswer + " does not name its contexts work and operation"},
		{"held_answer_unnamed_work", updateInstallFile, answer("run.ReplacedRelease", "_, operation", answered),
			updateInstallAnswer + " does not name its contexts work and operation"},
		{"held_answer_exchange", updateInstallFile, answer("run.ReplacedRelease", named, "step(operation, work); finish(operation)"),
			updateInstallAnswer + " does not hand step the right contexts"},
		{"held_answer_finish_work", updateInstallFile, answer("run.ReplacedRelease", named, "step(work, operation); finish(work)"),
			updateInstallAnswer + " does not hand finish the right contexts"},
		{"held_answer_second_scope", updateInstallFile, answer("run.ReplacedRelease", named, answered+"; "+updateInstallHolder+"()"),
			updateInstallAnswer + " does not call " + updateInstallHolder + " once"},
		{"held_answer_second_step", updateInstallFile, answer("run.ReplacedRelease", named, "step(work, operation); "+answered),
			updateInstallAnswer + " does not call step once"},
		{"held_answer_second_finish", updateInstallFile, answer("run.ReplacedRelease", named, answered+"; finish(operation)"),
			updateInstallAnswer + " does not call finish once"},
		{"host_method_value", "internal/localcell/trust/update_host_linux.go",
			"//go:build plan9\n\npackage trust; func withUpdateHost(s *updateSession) { _ = s.readUpdateSelection }",
			"production reference to readUpdateSelection in withUpdateHost"},
		{"saved_image_alias", "internal/localcell/trust/handoff_bridge.go",
			"package trust; var load = DecodeSavedHandoff",
			"production reference to DecodeSavedHandoff in load"},
		{"discard_saved_image_wrong_owner", updateDiscardRunFile,
			"package run; func Discard() { _ = trust.DecodeSavedHandoff }",
			"production reference to DecodeSavedHandoff in Discard"},
		{"anchor_initializer", "internal/localcell/trust/handoff_bridge.go",
			"package trust; func init() { _, _ = prospectiveHandoffAnchor(nil, StateSnapshot{}) }",
			"production reference to prospectiveHandoffAnchor in init"},
		{"selection_init", updateSelectionFile, "package trust; func init() {}",
			"private update selection declares init"},
		{"selection_initializer", updateSelectionFile, "package trust; var loaded = new(bool)",
			"private update selection calls from a package initializer"},
		{"session_alias", "internal/localcell/trust/update_session_linux.go",
			"package trust; func WithUpdateSession(s *updateSession) { _ = s.readUpdateSelection }",
			"production reference to readUpdateSelection in WithUpdateSession"},
		{"stage_comparator_wrong_owner", updateStageFile,
			"package trust; func (s *updateSession) stageUpdate() { _ = sameUpdateSelectionObservation }",
			"production reference to sameUpdateSelectionObservation in (*updateSession).stageUpdate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var parses sourceParses
			defer parses.close()
			for _, ending := range []string{"\n", "\r\n"} {
				source := strings.ReplaceAll(row.source, "\n", ending)
				file, err := parses.parse(row.path, source, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var reported []string
				checkUpdateSelectionReferences(func(format string, args ...any) {
					message := fmt.Sprintf(format, args...)
					_, refusal, _ := strings.Cut(message, ": ")
					reported = append(reported, refusal)
				}, sourceFileSet, row.path, file)
				if !slices.Equal(reported, []string{row.refusal}) {
					t.Errorf("selection reference with %q reported %q, want %q", ending, reported, row.refusal)
				}
			}
		})
	}
}

func updateSweepInitialization(node ast.Node) string {
	switch declaration := node.(type) {
	case *ast.FuncDecl:
		if declaration.Recv == nil && declaration.Name.Name == "init" {
			return "stage sweep declares init"
		}
	case *ast.ValueSpec:
		for _, value := range declaration.Values {
			called := false
			ast.Inspect(value, func(node ast.Node) bool {
				switch node.(type) {
				case *ast.FuncLit:
					return false
				case *ast.CallExpr:
					called = true
				}
				return !called
			})
			if called {
				return "stage sweep calls code at package initialization"
			}
		}
	}
	return ""
}

func updateStageRunReference(path, owner, name string) bool {
	if path != updateStageRunFile {
		return false
	}
	switch name {
	case "StageUpdate", "PublishStage", "ReadMembers", "WriteClaim", "StageRecord", "UpdateSession", "SettledHandoff":
		return owner == "StageTarget"
	case "UpdateStageRequest", "UpdateHandoffSettlement":
		return owner == "StageTargetRequest"
	case "UpdateSwitchResult":
		return owner == "StageTargetResult"
	default:
		return false
	}
}

func updateSweepProductionReference(path, owner, name string, definition bool) bool {
	const session = "internal/localcell/trust/update_session_linux.go"
	const idleNames = "internal/localcell/trust/update_idle_names_linux.go"
	const switchStep = "internal/localcell/trust/update_switch_linux.go"
	const payload = "internal/localcell/trust/payload.go"
	const extract = "internal/localcell/trust/extract.go"
	const claim = "internal/localcell/update/claim.go"
	const claimStore = "internal/localcell/update_claim.go"
	switch name {
	case "StageUpdate", "PublishStage":
		return (path != session || owner != "UpdateSession" && owner != "WithUpdateSession") && !updateStageRunReference(path, owner, name)
	case "MeasureUpdateStage":
		return (path != updateStageCandidateFile || owner != "StageCandidate") && (path != updateRunApplyFile || owner != "apply")
	case "measureUpdateStage":
		return path != updateStageFile || owner != stageMeasurementOwner || !definition
	case "measureStageCensus":
		return path != updateStageFile || owner != stageMeasurementOwner && (owner != stageCensusMeasurementOwner || !definition)
	case "measureUpdateStageTree":
		return path != updateStageFile || owner != stageCensusMeasurementOwner && (owner != name || !definition)
	case "encodeStageMetadata":
		return path != updateStageFile || owner != "measureUpdateStageTree" && owner != "(*updateSession).writeStageMetadata" && (owner != name || !definition)
	case "UpdateStageMeasurementRequest", "UpdateStageMeasurement":
		return (path != session || owner != "UpdateSession") &&
			(path != updateStageFile || owner != name && owner != stageMeasurementOwner && owner != stageCensusMeasurementOwner) &&
			(path != updateStageCandidateFile || owner != "StageCandidate" || name != "UpdateStageMeasurementRequest") &&
			(path != updateRunPrepareFile || owner != "admissionRoom")
	case "UpdateStageRequest":
		return (path != session || owner != "UpdateSession") && path != updateStageFile &&
			!updateStageRunReference(path, owner, name) && !updateRunDriverReference(path, owner, name)
	case "stageUpdate":
		return path != updateStageFile && (path != session || owner != "WithUpdateSession")
	case "checkStageInput":
		return path != updateStageFile || owner != "(*updateSession).stageUpdate" && owner != stageCensusMeasurementOwner &&
			(owner != "(*updateSession).checkStageInput" || !definition)
	case "examineStageCensus":
		return path != updateStageFile || owner != "(*updateSession).sweepUpdateStage" && owner != stageCensusMeasurementOwner &&
			(owner != name || !definition)
	case "stageDescriptor":
		return (path != updateStageFile || owner != stageCensusMeasurementOwner) &&
			(path != idleNames || owner != "(*updateSession).stageDescriptor" || !definition)
	case "stageRevisions":
		return (path != updateStageFile || owner != stageCensusMeasurementOwner) &&
			(path != idleNames || owner != "(idleServiceBinding).stageRevisions" || !definition)
	case "CheckRoom":
		return (path != updateStageFile || owner != "UpdateStageRequest" && owner != "(*updateSession).stageUpdate") &&
			(path != updateStageCandidateFile || owner != "StageCandidate")
	case "publishStage":
		return (path != updateStageFile || owner != "(*updateSession).publishStage") && (path != session || owner != "WithUpdateSession")
	case "publishHandoff":
		return (path != switchStep || owner != "(*updateSession).publishHandoff" && owner != "(*updateSession).switchActivation") &&
			(path != updateStageFile || owner != "(*updateSession).publishStage") &&
			(path != updateFaultFile || owner != updateFaultOwner)
	case "updateStagePublication":
		return (path != updateStageFile || owner != name && owner != "(*updateSession).stageUpdate" && owner != "(*updateSession).publishStage") &&
			(path != session || owner != "updateSession")
	case "stagePublication":
		return (path != updateStageFile || owner != "(*updateSession).stageUpdate" && owner != "(*updateSession).publishStage") &&
			(path != session || owner != "updateSession")
	case "checkStageClaim":
		return path != updateStageFile || owner != name && owner != "(*updateSession).proveStageClaim" && owner != "(*updateSession).publishStage"
	case "stageStarted", "stageProbe":
		return path != updateStageFile && (path != session || owner != "updateSession")
	case "checkOrdinaryStaged":
		return (path != updateStageFile || owner != "(*updateSession).stageUpdate" && owner != "(*updateSession).publishStage") &&
			(path != session || owner != "(*updateSession).checkOrdinaryStaged")
	case "stagedUpdateRow", "sameStagedUpdateGeneration":
		return (path != updateStageFile || owner != stageCensusMeasurementOwner) &&
			(path != session || owner != "(*updateSession).checkOrdinaryStaged" && (owner != name || !definition))
	case "recheckStageAuthority":
		return path != updateStageFile || owner != "(*updateSession).stageUpdate" && owner != "(*updateSession).recheckStageAuthority"
	case "advanceStageTrust", "proveStageClaim", "sweepUpdateStage", "stageBefore", "buildUpdateStage", "introduceUpdateStage",
		"extractUpdateStage", "stageMutation", "writeStageMetadata", "verifyUpdateStageTree":
		return path != updateStageFile
	case "ReadMembers", "WriteClaim", "StageRecord":
		return path != updateStageFile && !updateStageRunReference(path, owner, name)
	case "extractArchive":
		return (path != extract || owner != "extractArchive" && owner != "extractVerified") && path != updateStageFile
	case "archiveWriteFunc":
		return path != extract || owner != "archiveWriteFunc" && owner != "(archiveWriteFunc).Write" && owner != "extractArchive"
	case "ObserveStages", "Sweep", "GenerationCapacity":
		return path != session || owner != "UpdateSession" && owner != "WithUpdateSession"
	case "observeStages", "sweepStage":
		return path != updateSweepFile && (path != updateStageFile || owner != "(*updateSession).sweepUpdateStage") &&
			(path != session || owner != "WithUpdateSession")
	case "openStageName":
		return path != updateSweepFile && path != updateStageFile && (path != idleNames || owner != "(*updateSession).stageDescriptor")
	case "stageEntryLimit", "stageDepthLimit", "stageForeign", "openStageParent", "stageNames", "stageTemporary",
		"stageOperation", "stageObjectName", "stageStatMatches", "stageNode", "stageTree", "stageSite", "openStageSite", "stageRetained", "observeStageObject", "stageMetadata",
		"inspectStage", "checkStageParent", "stageEffect", "stageSync", "removeStageNode", "syncStageAbsence", "syncStageBuilder", "openStageIssuer", "moveStage", "deleteStage",
		"stageFolderNames", "stageCensus", "checkStageInventory":
		return path != updateSweepFile && path != updateStageFile
	case "stageTrustTemporary":
		return path != updateSweepFile || owner != name && owner != "stageObjectName" && owner != "(*updateSession).stageCensus"
	case "stageTemporaryNumber":
		return path != updateSweepFile || owner != name && owner != "stageTemporary" && owner != "stageTrustTemporary"
	case "generationCapacity":
		return (path != payload || owner != "stageAcceptedGeneration" && owner != "generationCapacity") &&
			(path != session || owner != "WithUpdateSession" && owner != "(*updateSession).generationCapacity") &&
			(path != updateSweepFile || owner != "(*updateSession).generationCapacity")
	case "PayloadCapacity", "readGenerationCapacity":
		stageUse := path == updateStageFile && (name == "PayloadCapacity" && owner == "UpdateStageMeasurement" ||
			name == "readGenerationCapacity" && (owner == "(*updateSession).stageUpdate" || owner == "(*updateSession).publishStage"))
		return !stageUse && (path != payload || owner != name && owner != "readGenerationCapacity") &&
			(path != session || owner != "UpdateSession" && owner != "(*updateSession).generationCapacity") &&
			(path != updateSweepFile || owner != "(*updateSession).generationCapacity")
	case "SweepPlace":
		return (path != claim || owner != "(StageTicket).SweepPlace") &&
			(path != claimStore || owner != "(updateStore).readUpdateStageTickets") && path != updateSweepFile
	case "PayloadTemporary":
		return (path != claim || owner != "StageObservation" && owner != "ClassifyStageClaim") && path != updateSweepFile &&
			(path != updateStageFile || owner != "(*updateSession).sweepUpdateStage" && owner != "examineStageCensus")
	case "OriginalSynced":
		return path != claim && path != claimStore && path != updateSweepFile &&
			(path != updateStageFile || owner != "(*updateSession).sweepUpdateStage" && owner != "examineStageCensus")
	case "StageAbsence", "StageMove", "StageSettle", "TicketDurable", "TicketKind", "StageTicketID", "TicketSynced", "StageUnsealed":
		return path != claim && path != claimStore && path != updateSweepFile &&
			(path != updateStageFile || owner != "(*updateSession).sweepUpdateStage" || name != "StageSettle") &&
			(path != updateStageRecordsFile || owner != "recordStageStep" || name != "StageSettle")
	}
	return false
}

func TestUpdateStageRunReferenceRows(t *testing.T) {
	for _, row := range []struct{ name, owner string }{
		{"StageUpdate", "StageTarget"},
		{"PublishStage", "StageTarget"},
		{"ReadMembers", "StageTarget"},
		{"WriteClaim", "StageTarget"},
		{"StageRecord", "StageTarget"},
		{"UpdateStageRequest", "StageTargetRequest"},
		{"UpdateSession", "StageTarget"},
		{"SettledHandoff", "StageTarget"},
		{"UpdateHandoffSettlement", "StageTargetRequest"},
		{"UpdateSwitchResult", "StageTargetResult"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !updateStageRunReference(updateStageRunFile, row.owner, row.name) {
				t.Fatalf("%s cannot use %s", row.owner, row.name)
			}
			if updateStageRunReference(updateStageRunFile, "ordinaryStageRun", row.name) {
				t.Fatalf("wrong owner ordinaryStageRun can use %s", row.name)
			}
		})
	}
}

func TestUpdateSweepProductionReferenceRows(t *testing.T) {
	for _, name := range []string{"ObserveStages", "Sweep", "GenerationCapacity", "observeStages", "sweepStage", "readGenerationCapacity", "PayloadCapacity",
		"SweepPlace", "PayloadTemporary", "stageTree", "generationCapacity",
		"StageAbsence", "StageMove", "StageSettle", "TicketDurable", "TicketKind", "StageTicketID", "OriginalSynced", "TicketSynced", "StageUnsealed",
		"StageUpdate", "UpdateStageRequest", "stageUpdate", "MeasureUpdateStage", "measureUpdateStage", "measureStageCensus", "measureUpdateStageTree", "encodeStageMetadata", "UpdateStageMeasurementRequest",
		"UpdateStageMeasurement", "CheckRoom", "checkStageInput", "examineStageCensus", "stageDescriptor", "stageRevisions", "stagedUpdateRow", "sameStagedUpdateGeneration",
		"stageStarted", "stageProbe", "checkOrdinaryStaged", "advanceStageTrust", "checkStageInventory",
		"proveStageClaim", "sweepUpdateStage", "stageBefore", "buildUpdateStage", "introduceUpdateStage", "extractUpdateStage", "stageMutation", "recheckStageAuthority",
		"writeStageMetadata", "verifyUpdateStageTree", "extractArchive", "archiveWriteFunc", "ReadMembers", "WriteClaim", "StageRecord",
		"PublishStage", "publishStage", "publishHandoff", "updateStagePublication", "stagePublication", "checkStageClaim", "stageTrustTemporary", "stageTemporaryNumber"} {
		t.Run(name, func(t *testing.T) {
			if !updateSweepProductionReference("internal/localcell/start.go", "(*Cell).Start", name, false) {
				t.Fatalf("start can reach the stage sweep through %s", name)
			}
		})
	}
	for _, row := range []struct{ path, owner, name string }{
		{updateStageFile, "(*updateSession).stageUpdate", "publishStage"},
		{updateStageFile, "(*updateSession).stageUpdate", "measureUpdateStage"},
		{updateStageFile, stageMeasurementOwner, "measureUpdateStage"},
		{updateStageFile, "(*updateSession).stageUpdate", "measureStageCensus"},
		{updateStageFile, "(*updateSession).stageUpdate", "measureUpdateStageTree"},
		{updateStageFile, "(*updateSession).stageUpdate", "encodeStageMetadata"},
		{updateStageFile, "(*updateSession).stageUpdate", "UpdateStageMeasurement"},
		{updateStageFile, "(*updateSession).stageUpdate", "UpdateStageMeasurementRequest"},
		{updateRunPrepareFile, "updatePreparation", "UpdateStageMeasurement"},
		{updateRunPrepareFile, "updatePreparation", "UpdateStageMeasurementRequest"},
		{updateRunAdmissionFile, "admissionRoom", "UpdateStageMeasurement"},
		{updateRunAdmissionFile, "admissionRoom", "UpdateStageMeasurementRequest"},
		{updateRunPrepareFile, "admissionRoom", "MeasureUpdateStage"},
		{updateRunApplyFile, "Apply", "MeasureUpdateStage"},
		{updateStageFile, "(*updateSession).publishStage", "CheckRoom"},
		{updateStageCandidateFile, "finishStage", "CheckRoom"},
		{updateStageCandidateFile, "finishStage", "MeasureUpdateStage"},
		{updateStageFile, "(*updateSession).publishStage", "checkStageInput"},
		{updateStageFile, "(*updateSession).publishStage", "examineStageCensus"},
		{updateStageFile, "(*updateSession).publishStage", "stageDescriptor"},
		{updateStageFile, "(*updateSession).publishStage", "stageRevisions"},
		{updateStageFile, "(*updateSession).publishStage", "stagedUpdateRow"},
		{updateStageFile, "(*updateSession).publishStage", "sameStagedUpdateGeneration"},
		{updateStageFile, stageCensusMeasurementOwner, "PayloadTemporary"},
		{updateStageFile, stageCensusMeasurementOwner, "OriginalSynced"},
		{updateStageFile, "examineStageCensus", "StageSettle"},
		{updateStageRecordsFile, "ordinaryStageRecord", "StageSettle"},
		{"internal/localcell/trust/update_idle_names_linux.go", "(*updateSession).restoreIdleNames", "openStageName"},
		{updateStageFile, "(*updateSession).stageUpdate", "publishHandoff"},
		{updateFaultFile, "ordinaryFault", "publishHandoff"},
		{updateStageFile, "(*updateSession).advanceStageTrust", "updateStagePublication"},
		{updateStageFile, "(*updateSession).advanceStageTrust", "stagePublication"},
		{updateStageFile, "(*updateSession).stageUpdate", "checkStageClaim"},
		{updateStageFile, "(*updateSession).advanceStageTrust", "checkOrdinaryStaged"},
		{updateStageFile, "(*updateSession).advanceStageTrust", "readGenerationCapacity"},
		{updateSweepFile, "inspectStage", "stageTrustTemporary"},
		{updateSweepFile, "stageObjectName", "stageTemporaryNumber"},
	} {
		t.Run(row.name+"/wrong_owner", func(t *testing.T) {
			if !updateSweepProductionReference(row.path, row.owner, row.name, false) {
				t.Fatalf("wrong owner %s can use %s", row.owner, row.name)
			}
		})
	}
}

func TestUpdateSweepInitializationRows(t *testing.T) {
	for _, row := range []struct{ name, source, want string }{
		{"constant", "const maxNames = 8 * maxInventory", ""},
		{"init", "func init() { sweepStage() }", "stage sweep declares init"},
		{"initializer", "var swept = sweepStage()", "stage sweep calls code at package initialization"},
		{"callback", "var callback = func() { sweepStage() }", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				source := "package trust" + ending + row.source + ending
				file, err := parser.ParseFile(token.NewFileSet(), updateSweepFile, source, parser.SkipObjectResolution)
				if err != nil || len(file.Decls) != 1 {
					t.Fatal("stage sweep initialization row does not parse")
				}
				referencesDeclarations(file.Decls[0], func(_ string, node ast.Node) {
					if got := updateSweepInitialization(node); got != row.want {
						t.Fatalf("stage sweep initialization check = %q, want %q", got, row.want)
					}
				})
			}
		})
	}
}

const (
	updateProbePath         = "internal/localcell/update/probe"
	updateProbeImport       = "github.com/witwave-ai/witself/" + updateProbePath
	updateLiveProbeFile     = updateProbePath + "/live.go"
	updateProbeSupplier     = updateProbePath + "/dial_linux.go"
	updateProbeLink         = updateProbePath + "/link_linux.go"
	updateProbeSwitch       = updateProbePath + "/switch.go"
	updateProbeSwitchLinux  = updateProbePath + "/switch_linux.go"
	updateProbeOrder        = updateProbePath + "/order.go"
	updateProbeOrderLinux   = updateProbePath + "/order_linux.go"
	updateProbeOrderOther   = updateProbePath + "/order_other.go"
	updateProbeServerEntry  = "cmd/witself-server/update_restricted_entry.go"
	updateProbeServerRole   = "cmd/witself-server/update_restricted_probe.go"
	updateProbeWorkerEntry  = "cmd/witself-worker/update_restricted_entry.go"
	updateProbeMigrate      = updateProbePath + "/migrate.go"
	updateRestrictedMigrate = "cmd/witself-server/update_restricted_migrate.go"
	updateProbeLauncher     = "internal/localcell/update_process_linux.go"
	updateProbeGrantSender  = "(updateLaunchedProcess).sendUpdateProofGrant"
	updateProbeEndpoint     = "(updateLaunchedProcess).checkUpdateProofEndpoint"
	updateProbeHealth       = "internal/localcell/" + updateHealthFile
	updateMigrationSender   = "(updateLaunchedProcess).sendUpdateMigrationGrant"
	updateMigrationBuilder  = "buildUpdateMigrationOrder"
	updateMigrationReceiver = "(updateMigrationLine).receiveUpdateMigrationAnswer"
)

const (
	updateHealthFile              = "update_health_linux.go"
	updateHealthOwner             = "(updateStore).withUpdateHealth"
	updateHealthExchangeOwner     = "(updateStore).exchangeUpdateHealth"
	updateHealthRoundOwner        = "newUpdateSwitchRound"
	updateHealthRoundUse          = "useUpdateSwitchRound"
	updateMigrationAttemptFile    = "update_migrate_linux.go"
	updateMigrationAttemptPath    = "internal/localcell/" + updateMigrationAttemptFile
	updateMigrationAttemptOwner   = "(updateStore).runUpdateMigrationAttempt"
	updateMigrationJoinOwner      = "(updateStore).runUpdateMigration"
	updateMigrationDepartureOwner = "(updateStore).proveUpdateMigrationDeparture"
)

func updateCommandSwitchProofReference(path, owner, name string) bool {
	return path == updateCommandPortLocal && owner == "Round" && (name == "SwitchProof" || name == "SwitchMoment") ||
		path == updateProbeHealth && owner == updateHealthRoundOwner && slices.Contains([]string{"SwitchProof", "SwitchMoment", "SwitchIntent", "SwitchCommit"}, name) ||
		path == updateRunSwitchFile && owner == "applySwitchRound" && (name == "SwitchIntent" || name == "SwitchCommit")
}

func TestUpdateSwitchProofReferenceFixtures(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	for _, row := range []struct{ path, owner, member string }{
		{updateCommandPortLocal, "Round", "SwitchProof"},
		{updateCommandPortLocal, "Round", "SwitchMoment"},
		{updateProbeHealth, updateHealthRoundOwner, "SwitchProof"},
		{updateProbeHealth, updateHealthRoundOwner, "SwitchMoment"},
		{updateProbeHealth, updateHealthRoundOwner, "SwitchIntent"},
		{updateProbeHealth, updateHealthRoundOwner, "SwitchCommit"},
		{updateRunSwitchFile, "applySwitchRound", "SwitchIntent"},
		{updateRunSwitchFile, "applySwitchRound", "SwitchCommit"},
	} {
		t.Run(row.owner+"/"+row.member, func(t *testing.T) {
			for _, owner := range []string{row.owner, "other"} {
				for _, ending := range []string{"\n", "\r\n"} {
					source := "package fixture\nfunc " + owner + "() { _ = update." + row.member + " }\n"
					file, err := parses.parse(row.path, strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
					if err != nil {
						t.Fatal(err)
					}
					referencesDeclarations(file.Decls[0], func(owner string, node ast.Node) {
						ast.Inspect(node, func(node ast.Node) bool {
							selector, ok := node.(*ast.SelectorExpr)
							if ok && updateCommandSwitchProofReference(row.path, owner, selector.Sel.Name) != (owner == row.owner) {
								t.Errorf("line ending %q: switch proof owner %s has wrong permission for %s", ending, owner, row.member)
							}
							return true
						})
					})
				}
			}
		})
	}
}

func checkUpdateProbeBoundary(report func(string, ...any), fset *token.FileSet, path string, file *ast.File) {
	if path == updateProbeServerRole && !updateProbeServerRoleBound(file) {
		report("%s: server restricted entry must declare the server proof role", fset.PositionFor(file.Pos(), false))
	}
	for _, imported := range file.Imports {
		name, _ := strconv.Unquote(imported.Path.Value)
		if path == updateLiveProbeFile && (imported.Name != nil || !slices.Contains(updateLiveProbeImports, name)) {
			report("%s: live update judgement imports %s", fset.PositionFor(imported.Pos(), false), name)
		}
		if path == updateProbeSwitch {
			report("%s: switch decision imports %s", fset.PositionFor(imported.Pos(), false), name)
		}
		if path == updateProbeSwitchLinux && (imported.Name != nil || !slices.Contains(updateProbeSwitchLinuxImports, name)) {
			report("%s: private switch gate imports %s", fset.PositionFor(imported.Pos(), false), name)
		}
		if strings.HasPrefix(path, updateProbePath+"/") {
			switch name {
			case "github.com/witwave-ai/witself/internal/store", "github.com/witwave-ai/witself/internal/localcell",
				"github.com/witwave-ai/witself/internal/localcell/trust":
				report("%s: private update probe imports %s", fset.PositionFor(imported.Pos(), false), name)
			}
		}
		if name == updateProbeImport && (imported.Name != nil ||
			path != updateProbeServerEntry && path != updateProbeServerRole && path != updateProbeWorkerEntry && path != updateProbeLauncher && path != updateProbeHealth) {
			report("%s: private update probe import outside its restricted entry", fset.PositionFor(imported.Pos(), false))
		}
	}
}

func updateLiveProbeName(name string) bool {
	return strings.HasPrefix(name, "Live") || strings.HasPrefix(name, "live") || slices.Contains(updateLiveProbeNames, name)
}

func updateSwitchUsesLive(path, owner, member string) bool {
	if path == updateProbeSwitch {
		return owner == "nextSwitch" && slices.Contains([]string{"LiveMoment", "BeforeIntent", "BeforeCommit"}, member)
	}
	if path != updateProbeSwitchLinux {
		return false
	}
	switch member {
	case "LiveJudge", "LivePending", "switchClaimed":
		return owner == "NewSwitchGate"
	case "liveJudgement":
		return owner == "NewSwitchGate" || owner == "switchGate"
	case "LiveMoment":
		return slices.Contains([]string{"switchGate", "(*switchGate).SwitchProof", "(*switchGate).full", "(*switchGate).final", "(*switchGate).Resolve"}, owner)
	case "BeforeIntent":
		return owner == "NewSwitchGate" || owner == "(*switchGate).SwitchProof"
	case "BeforeCommit":
		return owner == "(*switchGate).Resolve" || owner == "(*switchGate).SwitchProof"
	case "LiveOK":
		return slices.Contains([]string{"(*switchGate).full", "(*switchGate).sample", "(*switchGate).final"}, owner)
	case "ask":
		return owner == "(*switchGate).full"
	}
	return false
}

func checkUpdateLiveProbeReferences(report func(string, ...any), fset *token.FileSet, path, owner string, declaration ast.Node) {
	if path != updateLiveProbeFile {
		ast.Inspect(declaration, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && updateLiveProbeName(id.Name) {
				if path == updateProbeLink && owner == "(*ProgramLink).sendAnswer" && id.Name == "AddressFingerprint" ||
					path == updateProbeLink && (owner == "linkExchange" || owner == "(*UpdateLink).ReceiveAnswer") && id.Name == "validProofFingerprint" ||
					updateSwitchUsesLive(path, owner, id.Name) ||
					path == updateProbeOrder && owner == "(programOrder).valid" && id.Name == "liveRecordMember" {
					return true
				}
				report("%s: live update judgement member %s outside live.go", fset.PositionFor(id.Pos(), false), id.Name)
			}
			return true
		})
		return
	}
	if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "init" {
		report("%s: live update judgement has init", fset.PositionFor(fn.Pos(), false))
	}
	if value, ok := declaration.(*ast.ValueSpec); ok {
		for _, initializer := range value.Values {
			ast.Inspect(initializer, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncLit:
					return false
				case *ast.CallExpr:
					report("%s: live update judgement calls code at package initialization", fset.PositionFor(node.Pos(), false))
				}
				return true
			})
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if id, ok := selector.X.(*ast.Ident); ok && id.Name == "time" && selector.Sel.Name != "Time" && selector.Sel.Name != "Duration" {
				report("%s: live update judgement uses time.%s", fset.PositionFor(selector.Pos(), false), selector.Sel.Name)
			}
		}
		return true
	})
}

func updateProbeServerRoleBound(file *ast.File) bool {
	for _, declaration := range file.Decls {
		constant, ok := declaration.(*ast.GenDecl)
		if !ok || constant.Tok != token.CONST {
			continue
		}
		for _, spec := range constant.Specs {
			value := spec.(*ast.ValueSpec)
			if len(value.Names) == 1 && value.Names[0].Name == "updateProbeServerRole" &&
				len(value.Values) == 1 && admissionNodeText(value.Values[0]) == "probe.ServerRole" {
				return true
			}
		}
	}
	return false
}

func checkUpdateProbeReferences(report func(string, ...any), fset *token.FileSet, path, owner string, declaration ast.Node) {
	slash := strings.LastIndexByte(path, '/') + 1
	directory, file := path[:slash], path[slash:]
	var wrapper, reader, role string
	switch directory {
	case "internal/localcell/":
		checkUpdateProbeLauncherReferences(report, fset, path, owner, declaration)
		return
	case updateProbePath + "/":
		checkUpdateLiveProbeReferences(report, fset, path, owner, declaration)
		if path == updateProbeSwitch || path == updateProbeSwitchLinux {
			if owner == "init" {
				report("%s: private switch gate declares init", fset.PositionFor(declaration.Pos(), false))
			}
			checkPrivateProbeInitializer(report, fset, declaration, "switch gate")
			if path == updateProbeSwitchLinux {
				checkUpdateSwitchHandleReferences(report, fset, declaration)
			}
		} else {
			ast.Inspect(declaration, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok && slices.Contains(updateProbeSwitchNames, id.Name) {
					report("%s: private switch gate member %s is reachable from %s", fset.PositionFor(id.Pos(), false), id.Name, owner)
				}
				return true
			})
		}
		if path != updateProbeSupplier {
			ast.Inspect(declaration, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok && slices.Contains(updateProbeSupplierNames[:], id.Name) {
					if path == updateProbeOrderLinux && (owner == "readProgramOrder" && (id.Name == "Dial" || id.Name == "DialInput") ||
						owner == "runMigration" && (id.Name == "DialInput" || id.Name == "migrationConfig")) {
						return true
					}
					report("%s: private probe supplier %s outside its defining file", fset.PositionFor(id.Pos(), false), id.Name)
				}
				return true
			})
		}
		switch {
		case path != updateProbeLink:
			ast.Inspect(declaration, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok {
					switch id.Name {
					case "NewLink", "OpenProgramLink", "UpdateLink", "ProgramLink", "SendGrant", "VerifyEndpoint", "verifyEndpoint", "SendRequest", "ReceiveAnswer", "ReceiveSample", "switchReady",
						"SendMigrationGrant", "ReceiveMigrationAnswer", "takeBoundGrant", "sendMigrationAnswer", "sendGrant",
						"proofLink", "linkError", "linkGrant", "linkAnswer", "linkSample", "linkPacket", "linkTurns", "maxLinkPacket",
						"linkExchange", "readLinkPacket", "linkNetwork", "bindingDigest",
						"errLinkClosed", "errLinkPacket", "errLinkOrder", "errLinkLimit", "errLinkPeer":
						if id.Name == "OpenProgramLink" && path == updateProbeOrderLinux && owner == "readProgramOrder" {
							return true
						}
						if path == updateProbeSwitchLinux && updateSwitchUsesLink(owner, id.Name) {
							return true
						}
						if path == updateProbeOrderLinux && owner == "runMigration" &&
							(id.Name == "ProgramLink" || id.Name == "takeBoundGrant" || id.Name == "sendMigrationAnswer") {
							return true
						}
						report("%s: private proof link member %s is reachable from %s", fset.PositionFor(id.Pos(), false), id.Name, owner)
					}
				}
				return true
			})
		case owner == "init":
			report("%s: private proof link declares init", fset.PositionFor(declaration.Pos(), false))
		default:
			checkPrivateProbeInitializer(report, fset, declaration, "proof link")
		}
		checkUpdateProbeOrderReferences(report, fset, path, owner, declaration)
		return
	case "cmd/witself-server/":
		wrapper, reader, role = "runServerEntry", "readServerProgramOrder", "updateProbeServerRole"
	case "cmd/witself-worker/":
		wrapper, reader, role = "runWorkerEntry", "readWorkerProgramOrder", "probe.WorkerRole"
	default:
		return
	}
	function, isFunction := declaration.(*ast.FuncDecl)
	var allowedWrapper, allowedReader *ast.Ident
	var allowedRunEntry, allowedOrderReader *ast.SelectorExpr
	main := isFunction && function.Recv == nil && file == "main.go" && owner == "main"
	var mainHasWrapper bool
	entry := path == updateProbeServerEntry || path == updateProbeWorkerEntry
	if entry && isFunction && function.Recv == nil {
		switch owner {
		case wrapper:
			allowedWrapper = function.Name
			if path == updateProbeServerEntry {
				allowedRunEntry = updateProbeServerForwarding(function)
			} else {
				allowedRunEntry = updateProbeEntryForwarding(updateProbeReturnedExpression(function), "probe.RunEntry", role,
					"store.SchemaVersion", "store.SyncSchemaVersion", "restricted", "ordinary")
			}
			if allowedRunEntry == nil {
				report("%s: restricted entry %s must forward directly to probe.RunEntry", fset.PositionFor(function.Pos(), false), wrapper)
			}
		case reader:
			allowedReader = function.Name
			orderReader := "probe.ProgramOrderReader"
			if path == updateProbeServerEntry {
				orderReader = "probe.ServerProgramOrderReader"
			}
			allowedOrderReader = updateProbeEntryForwarding(updateProbeReturnedExpression(function), orderReader, "args")
			if allowedOrderReader == nil {
				report("%s: restricted reader %s must forward directly to %s", fset.PositionFor(function.Pos(), false), reader, orderReader)
			}
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		switch expression := node.(type) {
		case *ast.CallExpr:
			if main && allowedWrapper == nil {
				allowedWrapper, allowedReader = updateProbeMainOrder(expression, wrapper, reader)
			}
		case *ast.Ident:
			if expression.Name == wrapper {
				mainHasWrapper = main
				if expression != allowedWrapper {
					report("%s: restricted entry %s is reachable outside the main call with its order reader", fset.PositionFor(expression.Pos(), false), wrapper)
				}
			}
			if expression.Name == reader && expression != allowedReader {
				report("%s: restricted reader %s is reachable outside the main entry call", fset.PositionFor(expression.Pos(), false), reader)
			}
		case *ast.SelectorExpr:
			if id, ok := expression.X.(*ast.Ident); ok && id.Name == "probe" {
				member := expression.Sel.Name
				allowed := entry && (owner == wrapper && (member == "Request" || expression == allowedRunEntry ||
					path == updateProbeWorkerEntry && member == "WorkerRole") || owner == reader && (member == "Request" || expression == allowedOrderReader)) ||
					path == updateProbeServerEntry && member == "MigrationRequest" && (owner == wrapper || owner == reader) ||
					path == updateProbeServerRole && owner == "updateProbeServerRole"
				if !allowed && (entry || path == updateProbeServerRole) {
					report("%s: private proof member %s outside its role's restricted entry", fset.PositionFor(expression.Pos(), false), member)
				}
			}
		}
		return true
	})
	if main && !mainHasWrapper {
		report("%s: main does not call restricted entry %s", fset.PositionFor(declaration.Pos(), false), wrapper)
	}
}

func checkUpdateSwitchHandleReferences(report func(string, ...any), fset *token.FileSet, declaration ast.Node) {
	ast.Inspect(declaration, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if namespace, ok := selector.X.(*ast.Ident); ok {
				name := selector.Sel.Name
				if namespace.Name == "os" && name != "File" || namespace.Name == "unix" && !slices.Contains([]string{"Poll", "PollFd", "POLLIN", "EINTR", "Getrandom", "GRND_NONBLOCK"}, name) {
					report("%s: private switch gate uses %s.%s", fset.PositionFor(selector.Pos(), false), namespace.Name, name)
				}
			}
		}
		return true
	})
}

func checkUpdateProbeLauncherReferences(report func(string, ...any), fset *token.FileSet, path, owner string, declaration ast.Node) {
	direct := map[*ast.SelectorExpr]bool{}
	calls := map[string]int{}
	once := func(expression *ast.SelectorExpr, exchange string) {
		name := expression.Sel.Name
		calls[name]++
		if calls[name] > 1 {
			report("%s: private %s calls %s more than once", fset.PositionFor(expression.Pos(), false), exchange, name)
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				direct[selector] = true
			}
			return true
		}
		expression, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, named := expression.X.(*ast.Ident)
		member := expression.Sel.Name
		if member == "SendGrant" || member == "SendMigrationGrant" {
			sender := updateProbeGrantSender
			if member == "SendMigrationGrant" {
				sender = updateMigrationSender
			}
			if path != updateProbeLauncher || owner != sender || !named || id.Name != "line" || member == "SendGrant" && !direct[expression] {
				report("%s: private proof grant sent outside its launch verifier", fset.PositionFor(expression.Pos(), false))
			} else if member == "SendGrant" {
				once(expression, "health exchange")
			}
			return true
		}
		if member == "VerifyEndpoint" {
			if path != updateProbeLauncher || owner != updateProbeEndpoint || !named || id.Name != "line" {
				report("%s: private proof endpoint checked outside its launch verifier", fset.PositionFor(expression.Pos(), false))
			}
			return true
		}
		if member == "ReceiveMigrationAnswer" {
			if path != updateProbeLauncher || owner != updateMigrationReceiver ||
				admissionNodeText(expression.X) != "l.line" || !direct[expression] {
				report("%s: private migration answer received outside its launch exchange", fset.PositionFor(expression.Pos(), false))
			} else {
				once(expression, "migration exchange")
			}
			return true
		}
		if member == "ReceiveAnswer" {
			if path != updateProbeHealth || owner != updateHealthExchangeOwner ||
				admissionNodeText(expression.X) != "role.line" || !direct[expression] {
				report("%s: private health answer received outside its launch exchange", fset.PositionFor(expression.Pos(), false))
			} else {
				once(expression, "health exchange")
			}
			return true
		}
		if !named || id.Name != "probe" {
			return true
		}
		allowed := false
		switch path {
		case updateProbeLauncher:
			switch owner {
			case "updateLaunchedProcess", "launchUpdateProcess", "(updateLaunchedProcess).verifyUpdateProofPeer":
				allowed = member == "Binding"
			case "updateProcessProof":
				allowed = member == "Candidate"
			case "(updatePermitIntent).updateProofBinding":
				allowed = member == "Candidate" || member == "Binding" || member == "Process"
			case updateProbeGrantSender, updateMigrationSender:
				allowed = member == "UpdateLink" || member == "Grant"
			case updateProbeEndpoint:
				allowed = member == "UpdateLink" || member == "Binding"
			case updateMigrationBuilder:
				allowed = member == "ProgramConnection" || member == "Grant" || member == "Candidate" || member == "Marker"
				if (member == "NewLink" || member == "BuildMigrationOrder") && direct[expression] {
					allowed = true
					once(expression, "migration exchange")
				}
			case "updateMigrationExchange":
				allowed = member == "Grant"
			case "updateMigrationLine":
				allowed = member == "UpdateLink"
			case "updateMigratorPermitRole":
				allowed = member == "MigratorRole"
			}
		case updateProbeHealth:
			switch owner {
			case updateHealthOwner:
				allowed = member == "SwitchGate"
				if member == "NewSwitchGate" && direct[expression] {
					allowed = true
					once(expression, "health operation")
				}
			case updateHealthExchangeOwner:
				allowed = member == "LiveOK"
			case updateHealthRoundOwner:
				allowed = slices.Contains([]string{"SwitchGate", "LiveMoment", "BeforeIntent", "BeforeCommit",
					"SwitchUnproved", "SwitchNotReplaced", "SwitchReplaced", "SwitchNext", "SwitchStopHere",
					"SwitchGiveUp", "SwitchCommit", "SwitchForward", "SwitchHold"}, member)
			case updateHealthRoundUse:
				allowed = member == "SwitchGate"
			case "updateHealthProgress":
				allowed = member == "LiveOK"
				if member == "ReadLiveEvidence" && direct[expression] {
					allowed = true
					once(expression, "health evidence")
				}
			case "updateHealthProof":
				allowed = member == "LiveJudge"
			case "updateHealthRole":
				allowed = member == "UpdateLink" || member == "Grant"
			case "buildUpdateHealth":
				allowed = slices.Contains([]string{"Candidate", "Marker", "ServerRole", "WorkerRole", "Peer", "AddressFingerprint",
					"LiveRole", "LivePlan", "NewLiveJudge", "LiveOK", "ProgramConnection", "NewLink", "BuildProgramOrder"}, member)
			}
			if !allowed {
				report("%s: private proof member %s outside its health proof builder", fset.PositionFor(expression.Pos(), false), member)
			}
			return true
		}
		if !allowed {
			report("%s: private proof member %s outside its launch verifier", fset.PositionFor(expression.Pos(), false), member)
		}
		return true
	})
}

func updateSwitchUsesLink(owner, member string) bool {
	switch member {
	case "linkError":
		return owner == "errSwitchProof"
	case "UpdateLink":
		return owner == "switchGate" || owner == "NewSwitchGate"
	case "switchReady":
		return owner == "NewSwitchGate" || owner == "(*switchGate).final"
	case "SendRequest":
		return owner == "(*switchGate).sample" || owner == "(*switchGate).Release"
	case "ReceiveSample":
		return owner == "(*switchGate).sample"
	}
	return false
}

func updateProbeServerForwarding(function *ast.FuncDecl) *ast.SelectorExpr {
	const body = `{
	var restricted func() *probe.Request
	if read != nil {
		request, migration := read()
		if migration != nil {
			return migration.Run(runRestrictedMigration)
		}
		restricted = func() *probe.Request { return request }
	}
	return probe.RunEntry(updateProbeServerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)
}`
	if strings.Join(strings.Fields(admissionNodeText(function.Body)), " ") != strings.Join(strings.Fields(body), " ") {
		return nil
	}
	ret := function.Body.List[2].(*ast.ReturnStmt)
	return ret.Results[0].(*ast.CallExpr).Fun.(*ast.SelectorExpr)
}

func updateProbeMainOrder(call *ast.CallExpr, wrapper, reader string) (*ast.Ident, *ast.Ident) {
	entry, ok := call.Fun.(*ast.Ident)
	if !ok || entry.Name != wrapper || len(call.Args) != 2 {
		return nil, nil
	}
	read, ok := call.Args[0].(*ast.CallExpr)
	if !ok || len(read.Args) != 1 || admissionNodeText(read.Args[0]) != "os.Args[1:]" {
		return nil, nil
	}
	name, ok := read.Fun.(*ast.Ident)
	if !ok || name.Name != reader {
		return nil, nil
	}
	return entry, name
}

func updateProbeReturnedExpression(function *ast.FuncDecl) ast.Expr {
	if function.Body != nil && len(function.Body.List) == 1 {
		if ret, ok := function.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			return ret.Results[0]
		}
	}
	return nil
}

func updateProbeEntryForwarding(expression ast.Expr, callee string, want ...string) *ast.SelectorExpr {
	call, ok := expression.(*ast.CallExpr)
	if !ok || len(call.Args) != len(want) || admissionNodeText(call.Fun) != callee {
		return nil
	}
	for index, arg := range call.Args {
		if admissionNodeText(arg) != want[index] {
			return nil
		}
	}
	selector, _ := call.Fun.(*ast.SelectorExpr)
	return selector
}

func checkPrivateProbeInitializer(report func(string, ...any), fset *token.FileSet, declaration ast.Node, subject string) {
	if value, ok := declaration.(*ast.ValueSpec); ok {
		ast.Inspect(value, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				report("%s: private %s calls from a package initializer", fset.PositionFor(node.Pos(), false), subject)
			}
			return true
		})
	}
}

func checkUpdateProbeOrderReferences(report func(string, ...any), fset *token.FileSet, path, owner string, declaration ast.Node) {
	orderFile := slices.Contains(updateProbeOrderFiles[:], path)
	function, isFunction := declaration.(*ast.FuncDecl)
	if (orderFile || path == updateProbeMigrate) && isFunction && owner == "init" {
		report("%s: private program order declares init", fset.PositionFor(declaration.Pos(), false))
	}
	if orderFile || path == updateProbeMigrate {
		checkPrivateProbeInitializer(report, fset, declaration, "program order")
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok {
			definition := isFunction && id == function.Name
			var forbidden bool
			switch id.Name {
			case "BuildProgramOrder", "ProgramOrderReader", "ServerProgramOrderReader":
				forbidden = path != updateProbeOrder || !definition
			case "BuildMigrationOrder":
				forbidden = path != updateProbeMigrate || !definition
			case "readProgramOrder":
				calledBySelector := path == updateProbeOrder && owner == "programOrderReader"
				platformDefinition := (path == updateProbeOrderLinux || path == updateProbeOrderOther) && definition
				forbidden = !calledBySelector && !platformDefinition
			default:
				migrationOrderFile := path == updateProbeMigrate && (owner == "BuildMigrationOrder" || owner == "(programOrder).migrationOrder")
				forbidden = !orderFile && !migrationOrderFile && slices.Contains(updateProbeOrderNames[:], id.Name)
			}
			if forbidden {
				report("%s: private program order member %s is reachable from %s", fset.PositionFor(id.Pos(), false), id.Name, owner)
			}
		}
		return true
	})
}

func TestUpdateHoldProbeReferenceFixtures(t *testing.T) {
	const header = "package main\nimport \"" + updateProbeImport + "\"\n"
	const wrapper = "func runWorkerEntry(restricted func() *probe.Request, ordinary func() int) int {\n"
	const forward = wrapper + "return probe.RunEntry(probe.WorkerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)\n}\n"
	const wrongForward = "restricted entry runWorkerEntry must forward directly to probe.RunEntry"
	const reader = "func readWorkerProgramOrder(args []string) func() *probe.Request { return probe.ProgramOrderReader(args) }\n"
	const workerMain = "cmd/witself-worker/main.go"
	const main = "func main() { os.Exit(runWorkerEntry(readWorkerProgramOrder(os.Args[1:]), ordinary)) }\n"
	type fixture struct {
		name, path, statements, want string
	}
	rows := []fixture{
		{"forward", updateProbeWorkerEntry, forward, ""},
		{"reader_forward", updateProbeWorkerEntry, reader, ""},
		{"main_reader", workerMain, main, ""},
		{"main_missing", workerMain, "func main() { os.Exit(ordinary()) }\n", "main does not call restricted entry runWorkerEntry"},
		{"main_nil", workerMain, strings.Replace(main, "readWorkerProgramOrder(os.Args[1:])", "nil", 1), "restricted entry runWorkerEntry is reachable outside the main call with its order reader"},
		{"reader_called_elsewhere", workerMain, main + "var read = readWorkerProgramOrder\n", "restricted reader readWorkerProgramOrder is reachable outside the main entry call"},
		{"reader_wrong_forward", updateProbeWorkerEntry, strings.Replace(reader, "probe.ProgramOrderReader(args)", "other(args)", 1), "restricted reader readWorkerProgramOrder must forward directly to probe.ProgramOrderReader"},
		{"entry_order_writer", updateProbeWorkerEntry, forward + "var launch = probe.BuildProgramOrder\n", "private proof member BuildProgramOrder outside its role's restricted entry"},
		{"caller_import", "cmd/witself/main.go", "var _ probe.Sample\n", "private update probe import outside its restricted entry"},
		{"launcher_binding", updateProbeLauncher, "type updateLaunchedProcess struct { binding probe.Binding }\n", ""},
		{"launcher_grant", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateProofGrant(line *probe.UpdateLink, grant probe.Grant) { _ = line.SendGrant(ctx, grant, verify) }\n", ""},
		{"launcher_grant_value", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateProofGrant(line *probe.UpdateLink) { _ = line.SendGrant }\n", "private proof grant sent outside its launch verifier"},
		{"launcher_extra_grant", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateProofGrant() { line.SendGrant(ctx, grant, verify); line.SendGrant(ctx, grant, verify) }\n", "private health exchange calls SendGrant more than once"},
		{"launcher_endpoint", updateProbeLauncher, "func (updateLaunchedProcess) checkUpdateProofEndpoint(line *probe.UpdateLink, binding probe.Binding) { _ = line.VerifyEndpoint }\n", ""},
		{"launcher_other_endpoint", updateProbeLauncher, "func (updateLaunchedProcess) checkUpdateProofEndpoint(other *probe.UpdateLink) { _ = other.VerifyEndpoint }\n", "private proof endpoint checked outside its launch verifier"},
		{"service_endpoint", "internal/localcell/service.go", "func checkNormally(line otherLink) { _ = line.VerifyEndpoint }\n", "private proof endpoint checked outside its launch verifier"},
		{"health_builder", updateProbeHealth, "func buildUpdateHealth() { _ = probe.NewLiveJudge }\n", ""},
		{"health_role_builder", updateProbeHealth, "func buildUpdateHealth() { _, _ = probe.NewLink, probe.BuildProgramOrder }\n", ""},
		{"health_second_judge", updateProbeHealth, "func buildElsewhere() { _ = probe.NewLiveJudge }\n", "private proof member NewLiveJudge outside its health proof builder"},
		{"health_grant", updateProbeHealth, "func buildUpdateHealth(line otherLink) { line.SendGrant(ctx, grant, verify) }\n", "private proof grant sent outside its launch verifier"},
		{"health_answer", updateProbeHealth, "func (updateStore) exchangeUpdateHealth() { role.line.ReceiveAnswer(ctx) }\n", ""},
		{"health_extra_answer", updateProbeHealth, "func (updateStore) exchangeUpdateHealth() { role.line.ReceiveAnswer(ctx); role.line.ReceiveAnswer(ctx) }\n", "private health exchange calls ReceiveAnswer more than once"},
		{"health_answer_other_owner", updateProbeHealth, "func receiveElsewhere() { role.line.ReceiveAnswer(ctx) }\n", "private health answer received outside its launch exchange"},
		{"health_answer_value", updateProbeHealth, "func (updateStore) exchangeUpdateHealth() { _ = role.line.ReceiveAnswer }\n", "private health answer received outside its launch exchange"},
		{"health_gate", updateProbeHealth, "func (updateStore) withUpdateHealth(use func(*probe.SwitchGate)) { probe.NewSwitchGate() }\n", ""},
		{"health_extra_gate", updateProbeHealth, "func (updateStore) withUpdateHealth() { probe.NewSwitchGate(); probe.NewSwitchGate() }\n", "private health operation calls NewSwitchGate more than once"},
		{"health_gate_value", updateProbeHealth, "func (updateStore) withUpdateHealth() { _ = probe.NewSwitchGate }\n", "private proof member NewSwitchGate outside its health proof builder"},
		{"health_gate_other_owner", updateProbeHealth, "func gateElsewhere() { probe.NewSwitchGate() }\n", "private proof member NewSwitchGate outside its health proof builder"},
		{"health_gate_type_other_owner", updateProbeHealth, "func saveElsewhere(*probe.SwitchGate) {}\n", "private proof member SwitchGate outside its health proof builder"},
		{"health_round_gate_type", updateProbeHealth, "func " + updateHealthRoundOwner + "(*probe.SwitchGate) {}\n", ""},
		{"health_round_use_gate_type", updateProbeHealth, "func " + updateHealthRoundUse + "(*probe.SwitchGate) {}\n", ""},
		{"health_round_use_wrong_owner", updateProbeHealth, "func " + updateHealthRoundUse + "() { _ = probe.BeforeIntent }\n", "private proof member BeforeIntent outside its health proof builder"},
		{"health_evidence", updateProbeHealth, "func updateHealthProgress() { probe.ReadLiveEvidence(raw) }\n", ""},
		{"health_evidence_other_owner", updateProbeHealth, "func readElsewhere() { probe.ReadLiveEvidence(raw) }\n", "private proof member ReadLiveEvidence outside its health proof builder"},
		{"health_role_other_owner", updateProbeHealth, "const otherRole = probe.ServerRole\n", "private proof member ServerRole outside its health proof builder"},
		{"health_alias", updateProbeHealth, "import private \"" + updateProbeImport + "\"\n", "private update probe import outside its restricted entry"},
		{"launcher_migration_grant", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateMigrationGrant(line *probe.UpdateLink, grant probe.Grant) { _ = line.SendMigrationGrant(ctx, grant, order, verify) }\n", ""},
		{"launcher_migration_role", updateProbeLauncher, "const updateMigratorPermitRole = probe.MigratorRole\n", ""},
		{"launcher_migration_wrong_role_owner", updateProbeLauncher, "const otherPermitRole = probe.MigratorRole\n", "private proof member MigratorRole outside its launch verifier"},
		{"launcher_migration_builder", updateProbeLauncher, "func buildUpdateMigrationOrder() { probe.NewLink(); probe.BuildMigrationOrder(grant, hold, conn, migration, nil) }\n", ""},
		{"launcher_migration_extra_builder", updateProbeLauncher, "func buildUpdateMigrationOrder() { probe.BuildMigrationOrder(grant, hold, conn, migration, nil); probe.BuildMigrationOrder(grant, hold, conn, migration, nil) }\n", "private migration exchange calls BuildMigrationOrder more than once"},
		{"launcher_migration_extra_link", updateProbeLauncher, "func buildUpdateMigrationOrder() { probe.NewLink(); probe.NewLink() }\n", "private migration exchange calls NewLink more than once"},
		{"launcher_migration_builder_value", updateProbeLauncher, "func buildUpdateMigrationOrder() { _ = probe.BuildMigrationOrder }\n", "private proof member BuildMigrationOrder outside its launch verifier"},
		{"launcher_migration_link_other_owner", updateProbeLauncher, "func buildElsewhere() { probe.NewLink() }\n", "private proof member NewLink outside its launch verifier"},
		{"launcher_migration_receiver", updateProbeLauncher, "func (l updateMigrationLine) receiveUpdateMigrationAnswer() { l.line.ReceiveMigrationAnswer(ctx) }\n", ""},
		{"launcher_migration_extra_receiver", updateProbeLauncher, "func (l updateMigrationLine) receiveUpdateMigrationAnswer() { l.line.ReceiveMigrationAnswer(ctx); l.line.ReceiveMigrationAnswer(ctx) }\n", "private migration exchange calls ReceiveMigrationAnswer more than once"},
		{"launcher_migration_receiver_value", updateProbeLauncher, "func (l updateMigrationLine) receiveUpdateMigrationAnswer() { _ = l.line.ReceiveMigrationAnswer }\n", "private migration answer received outside its launch exchange"},
		{"launcher_migration_other_answer_owner", updateProbeLauncher, "func (l updateMigrationLine) receiveElsewhere() { l.line.ReceiveMigrationAnswer(ctx) }\n", "private migration answer received outside its launch exchange"},
		{"launcher_migration_other_answer_receiver", updateProbeLauncher, "func (l updateMigrationLine) receiveUpdateMigrationAnswer() { other.ReceiveMigrationAnswer(ctx) }\n", "private migration answer received outside its launch exchange"},
		{"launcher_migration_other_owner", updateProbeLauncher, "func sendElsewhere(line otherLink) { _ = line.SendMigrationGrant(ctx, grant, order, verify) }\n", "private proof grant sent outside its launch verifier"},
		{"launcher_migration_other_receiver", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateMigrationGrant() { _ = other.SendMigrationGrant(ctx, grant, order, verify) }\n", "private proof grant sent outside its launch verifier"},
		{"launcher_migration_link_type_elsewhere", updateProbeLauncher, "func sendElsewhere(line *probe.UpdateLink) {}\n", "private proof member UpdateLink outside its launch verifier"},
		{"launcher_migration_grant_type_elsewhere", updateProbeLauncher, "func sendElsewhere(grant probe.Grant) {}\n", "private proof member Grant outside its launch verifier"},
		{"launcher_proof_sender_migration_grant", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateProofGrant() { _ = line.SendMigrationGrant(ctx, grant, order, verify) }\n", "private proof grant sent outside its launch verifier"},
		{"launcher_migration_sender_proof_grant", updateProbeLauncher, "func (updateLaunchedProcess) sendUpdateMigrationGrant() { _ = line.SendGrant(ctx, grant, verify) }\n", "private proof grant sent outside its launch verifier"},
		{"launcher_other_api", updateProbeLauncher, "func launchUpdateProcess() { _ = probe.Dial }\n", "private proof member Dial outside its launch verifier"},
		{"launcher_other_sender", updateProbeLauncher, "func sendElsewhere(line otherLink) { _ = line.SendGrant }\n", "private proof grant sent outside its launch verifier"},
		{"ordinary_sender", "internal/localcell/service.go", "func sendNormally(line otherLink) { _ = line.SendGrant }\n", "private proof grant sent outside its launch verifier"},
		{"link_init", updateProbeLink, "func init() { NewLink() }\n", "private proof link declares init"},
		{"link_initializer", updateProbeLink, "var link, file, err = NewLink()\n", "private proof link calls from a package initializer"},
		{"switch_init", updateProbeSwitchLinux, "func init() {}\n", "private switch gate declares init"},
		{"switch_initializer", updateProbeSwitchLinux, "var gate = NewSwitchGate()\n", "private switch gate calls from a package initializer"},
		{"switch_decision_import", updateProbeSwitch, "import \"os\"\n", "switch decision imports os"},
		{"switch_driver_import", updateProbeSwitchLinux, "import \"path/filepath\"\n", "private switch gate imports path/filepath"},
		{"switch_driver_open", updateProbeSwitchLinux, "import \"os\"\nfunc open() { _ = os.Open }\n", "private switch gate uses os.Open"},
		{"switch_driver_unix_open", updateProbeSwitchLinux, "import \"golang.org/x/sys/unix\"\nfunc open() { _ = unix.Open }\n", "private switch gate uses unix.Open"},
		{"switch_historical_evidence", updateProbeSwitchLinux, "func NewSwitchGate() { _ = ReadLiveEvidence }\n", "live update judgement member ReadLiveEvidence outside live.go"},
		{"switch_open_program_endpoint", updateProbeSwitchLinux, "func NewSwitchGate() { _ = OpenProgramLink }\n", "private proof link member OpenProgramLink is reachable from NewSwitchGate"},
		{"switch_release_request", updateProbeSwitchLinux, "func (g *switchGate) Release() { _ = g.line.SendRequest }\n", ""},
		{"switch_implicit_release", updateProbeSwitchLinux, "func (g *switchGate) release() { _ = g.line.SendRequest }\n", "private proof link member SendRequest is reachable from (*switchGate).release"},
		{"release_in_program_order", updateProbeOrderLinux, "func readProgramOrder(g any) { _ = g.Release }\n", "private switch gate member Release is reachable from readProgramOrder"},
		{"switch_in_program_order", updateProbeOrderLinux, "func readProgramOrder() { _ = NewSwitchGate }\n", "private switch gate member NewSwitchGate is reachable from readProgramOrder"},
		{"switch_proof_in_program_order", updateProbeOrderLinux, "func readProgramOrder(g any) { _ = g.SwitchProof }\n", "private switch gate member SwitchProof is reachable from readProgramOrder"},
		{"switch_in_worker_entry", updateProbeWorkerEntry, forward + "var gate = probe.NewSwitchGate\n", "private proof member NewSwitchGate outside its role's restricted entry"},
		{"order_init", updateProbeOrderLinux, "func init() {}\n", "private program order declares init"},
		{"order_initializer", updateProbeOrder, "var order = decodeOrder()\n", "private program order calls from a package initializer"},
		{"order_reader_in_probe", updateProbePath + "/probe.go", "var entry = ProgramOrderReader\n", "private program order member ProgramOrderReader is reachable from entry"},
		{"server_order_reader_in_probe", updateProbePath + "/probe.go", "var entry = ServerProgramOrderReader\n", "private program order member ServerProgramOrderReader is reachable from entry"},
		{"migration_order_writer_in_probe", updateProbePath + "/probe.go", "var entry = BuildMigrationOrder\n", "private program order member BuildMigrationOrder is reachable from entry"},
		{"migration_supplier_in_probe", updateProbePath + "/probe.go", "var entry = migrationConfig\n", "private probe supplier migrationConfig outside its defining file"},
		{"migration_grant_in_probe", updateProbePath + "/probe.go", "var entry = SendMigrationGrant\n", "private proof link member SendMigrationGrant is reachable from entry"},
		{"migration_answer_in_probe", updateProbePath + "/probe.go", "var entry = ReceiveMigrationAnswer\n", "private proof link member ReceiveMigrationAnswer is reachable from entry"},
		{"migration_init", updateProbeMigrate, "func init() {}\n", "private program order declares init"},
		{"migration_initializer", updateProbeMigrate, "var entry = startMigration()\n", "private program order calls from a package initializer"},
		{"order_writer_in_probe", updateProbePath + "/probe.go", "var entry = BuildProgramOrder\n", "private program order member BuildProgramOrder is reachable from entry"},
		{"order_connection_in_probe", updateProbePath + "/probe.go", "var connection ProgramConnection\n", "private program order member ProgramConnection is reachable from connection"},
		{"order_native_reader_in_probe", updateProbePath + "/probe.go", "var entry = readProgramOrder\n", "private program order member readProgramOrder is reachable from entry"},
		{"order_opens_link", updateProbeOrderLinux, "func readProgramOrder() { _ = OpenProgramLink }\n", ""},
		{"order_other_opens_link", updateProbeOrderOther, "func readProgramOrder() { _ = OpenProgramLink }\n", "private proof link member OpenProgramLink is reachable from readProgramOrder"},
		{"order_dial_supplier", updateProbeOrderLinux, "func readProgramOrder() { _ = Dial; _ = DialInput{} }\n", ""},
		{"order_dial_private", updateProbeOrderLinux, "func readProgramOrder() { _ = dialProbe }\n", "private probe supplier dialProbe outside its defining file"},
		{"wrong_forward", updateProbeWorkerEntry, strings.Replace(forward, "probe.RunEntry", "other.RunEntry", 1), wrongForward},
		{"hold_in_wrapper", updateProbeWorkerEntry, wrapper + `
request := probe.Request{HoldDeadline: time.Now()}
_, _ = request.Channel.NextRequest(context.Background())
_ = request.Channel.SendSample
return ordinary()
}`, wrongForward},
	}
	for _, member := range []string{"HoldRequest", "HoldRequestKind", "Sample", "RequestSample", "RequestRelease", "Released", "ChannelLost", "SessionLost", "SampleDisagreed", "HoldExpired",
		"NewLink", "OpenProgramLink", "UpdateLink", "ProgramLink"} {
		declaration := "var _ = probe."
		if slices.Contains([]string{"HoldRequest", "HoldRequestKind", "Sample", "UpdateLink", "ProgramLink"}, member) {
			declaration = "var _ probe."
		}
		rows = append(rows, fixture{member, updateProbeWorkerEntry, forward + declaration + member + "\n", "private proof member " + member + " outside its role's restricted entry"})
	}
	rows = append(rows, fixture{"live_judge", updateProbeWorkerEntry, forward + "var _ = probe.NewLiveJudge\n", "private proof member NewLiveJudge outside its role's restricted entry"})
	for _, member := range []string{"Dial", "DialInput"} {
		declaration := "var _ = "
		if member == "DialInput" {
			declaration = "var _ "
		}
		rows = append(rows,
			fixture{"entry_" + member, updateProbeWorkerEntry, forward + declaration + "probe." + member + "\n", "private proof member " + member + " outside its role's restricted entry"},
			fixture{"probe_" + member, updateProbePath + "/entry.go", declaration + member + "\n", "private probe supplier " + member + " outside its defining file"},
			fixture{"supplier_" + member, updateProbeSupplier, declaration + member + "\n", ""},
		)
	}
	for _, member := range []string{"LiveMoment", "BeforeIntent", "BeforeCommit", "SwitchUnproved", "SwitchNotReplaced",
		"SwitchReplaced", "SwitchNext", "SwitchStopHere", "SwitchGiveUp", "SwitchCommit", "SwitchForward", "SwitchHold"} {
		rows = append(rows,
			fixture{"health_round_" + member, updateProbeHealth, "func " + updateHealthRoundOwner + "() { _ = probe." + member + " }\n", ""},
			fixture{"health_round_other_owner_" + member, updateProbeHealth, "func saveElsewhere() { _ = probe." + member + " }\n",
				"private proof member " + member + " outside its health proof builder"},
		)
	}
	for _, member := range []string{"dialProbe", "probeSocket", "probeNode", "probeProcess"} {
		rows = append(rows, fixture{"probe_" + member, updateProbePath + "/entry.go", "var _ = " + member + "\n", "private probe supplier " + member + " outside its defining file"})
	}
	for _, name := range []string{"NewLink", "OpenProgramLink", "UpdateLink", "ProgramLink", "SendGrant", "VerifyEndpoint", "verifyEndpoint", "SendRequest", "ReceiveAnswer", "ReceiveSample", "linkExchange"} {
		rows = append(rows, fixture{"link_in_probe_" + name, updateProbePath + "/probe.go", "var reachable = " + name + "\n", "private proof link member " + name + " is reachable from reachable"})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			source := header + row.statements
			if strings.HasPrefix(row.path, updateProbePath+"/") {
				source = "package probe\n" + row.statements
			} else if row.path == workerMain || row.name == "ordinary_sender" || row.name == "service_endpoint" {
				source = "package main\n" + row.statements
			} else if row.name == "health_alias" {
				source = "package localcell\n" + row.statements
			}
			for _, ending := range []string{"\n", "\r\n"} {
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, row.path, strings.ReplaceAll(source, "\n", ending), parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var diagnostics []string
				report := func(format string, args ...any) { diagnostics = append(diagnostics, fmt.Sprintf(format, args...)) }
				checkUpdateProbeBoundary(report, fset, row.path, file)
				for _, declaration := range file.Decls {
					referencesDeclarations(declaration, func(owner string, node ast.Node) {
						checkUpdateProbeReferences(report, fset, row.path, owner, node)
					})
				}
				if row.want == "" && len(diagnostics) == 0 || row.want != "" && len(diagnostics) == 1 && strings.HasSuffix(diagnostics[0], ": "+row.want) {
					continue
				}
				t.Errorf("line ending %q: want only %q, got %v", ending, row.want, diagnostics)
			}
		})
	}
}

func TestUpdateLiveProbeReferenceFixtures(t *testing.T) {
	for _, row := range []struct{ name, path, source, want string }{
		{"pure", updateLiveProbeFile, `import "time"; func judge(now time.Time) { _ = now }`, ""},
		{"file", updateLiveProbeFile, `import "os"`, "live update judgement imports os"},
		{"network", updateLiveProbeFile, `import "net"`, "live update judgement imports net"},
		{"process", updateLiveProbeFile, `import "os/exec"`, "live update judgement imports os/exec"},
		{"alias", updateLiveProbeFile, `import clock "time"`, "live update judgement imports time"},
		{"clock", updateLiveProbeFile, `import "time"; func judge() { _ = time.Now }`, "live update judgement uses time.Now"},
		{"init", updateLiveProbeFile, `func init() {}`, "live update judgement has init"},
		{"initializer", updateLiveProbeFile, `var judge = makeJudge()`, "live update judgement calls code at package initialization"},
		{"sibling_call", updateProbePath + "/hold.go", `func shipped() { _ = NewLiveJudge }`, "live update judgement member NewLiveJudge outside live.go"},
		{"link_address", updateProbeLink, `func (l *ProgramLink) sendAnswer() { _ = AddressFingerprint }`, ""},
		{"sibling_address", updateProbePath + "/hold.go", `func shipped() { _ = AddressFingerprint }`, "live update judgement member AddressFingerprint outside live.go"},
		{"link_fingerprint", updateProbeLink, `func linkExchange() { _ = validProofFingerprint }`, ""},
		{"sibling_fingerprint", updateProbePath + "/hold.go", `func shipped() { _ = validProofFingerprint }`, "live update judgement member validProofFingerprint outside live.go"},
		{"order_member", updateProbeOrder, `func (order programOrder) valid() { _ = liveRecordMember }`, ""},
		{"sibling_evidence", updateProbePath + "/entry.go", `var _ = LiveEvidence{}`, "live update judgement member LiveEvidence outside live.go"},
		{"sibling_private", updateProbePath + "/probe.go", `func forged() { _ = liveRecord{} }`, "live update judgement member liveRecord outside live.go"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				fset := token.NewFileSet()
				source := "package probe" + ending + row.source + ending
				file, err := parser.ParseFile(fset, row.path, source, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				var diagnostics []string
				report := func(format string, args ...any) { diagnostics = append(diagnostics, fmt.Sprintf(format, args...)) }
				checkUpdateProbeBoundary(report, fset, row.path, file)
				for _, declaration := range file.Decls {
					referencesDeclarations(declaration, func(owner string, node ast.Node) {
						checkUpdateProbeReferences(report, fset, row.path, owner, node)
					})
				}
				if row.want == "" && len(diagnostics) == 0 || row.want != "" && len(diagnostics) == 1 && strings.HasSuffix(diagnostics[0], ": "+row.want) {
					continue
				}
				t.Errorf("line ending %q: want only %q, got %v", ending, row.want, diagnostics)
			}
		})
	}
}

const (
	updateCommandEntryName  = "WithCommandUpdate"
	updateCommandFile       = "internal/localcell/update_port_linux.go"
	updateCommandTest       = "internal/localcell/update_port_linux_test.go"
	updateAdmissionFile     = "internal/localcell/" + updateAdmissionSourceFile
	updateAdmissionTest     = "internal/localcell/update_admit_linux_test.go"
	updatePreparationFile   = "internal/localcell/" + updatePreparationSourceFile
	updatePreparationTest   = "internal/localcell/update_prepare_linux_test.go"
	updateOpeningFile       = "internal/localcell/" + updatePrefixFile
	updateOpeningTest       = "internal/localcell/update_prefix_linux_test.go"
	updatePhysicalFile      = "internal/localcell/" + updatePhysicalSourceFile
	updatePhysicalTest      = "internal/localcell/update_physical_read_linux_test.go"
	updateSettlementFile    = "internal/localcell/" + updateSettlementSourceFile
	updateSettlementTest    = "internal/localcell/update_settle_linux_test.go"
	updateForwardFile       = "internal/localcell/" + updateForwardSourceFile
	updateForwardBudgetFile = "internal/localcell/update_budget_linux.go"
	updateForwardTest       = "internal/localcell/update_forward_linux_test.go"
	updateCommandSwitchFile = "internal/localcell/" + updateDiscardFile
	updateCommandSwitchTest = "internal/localcell/update_discard_linux_test.go"
	updateSwitchPortFile    = "internal/localcell/" + updateSwitchPortSourceFile
	updateHealthTest        = "internal/localcell/update_health_linux_test.go"
	updateHostEffectsTest   = "internal/localcell/update_host_effects_linux_test.go"
	updateCandidateFile     = "internal/localcell/" + updateCandidateSourceFile
	updateCandidateTest     = "internal/localcell/update_candidate_linux_test.go"
	updateCommandFinalFile  = "internal/localcell/" + updateFinalFile
	updateCommandFinalTest  = "internal/localcell/update_final_linux_test.go"
	updateReserveTest       = "internal/localcell/update_reserve_linux_test.go"
	updateStatusFile        = "internal/localcell/" + updateStatusSourceFile
	updateStatusTest        = "internal/localcell/update_status_linux_test.go"
	updateStatusLook        = "(*Cell).readUpdateStatusOnce"
	updateStatusWordsFile   = updateNextPackage + "/status.go"
	updateStatusTrustFile   = "internal/localcell/trust/update_status_linux.go"
	updateStatusObserve     = "observeUpdateStatus"
	updateStatusInstallFile = "internal/localcell/install/update_status_linux.go"
	updateInstallFile       = "internal/localcell/install/update_linux_amd64.go"
	updateInstallTest       = "internal/localcell/install/update_linux_amd64_test.go"
	updateInstallHolder     = "withHeldUpdate"
	updateInstallAnswer     = "answerUpdate"
	updateInstallRun        = "runUpdate"
	updateLaunchFile        = "internal/localcell/install/update_start_linux_amd64.go"
	updateLaunchCalls       = "recoveringCalls"
	updateHostStartFile     = "internal/localcell/hostentry/update_start_linux.go"
	updateHostStartTest     = "internal/localcell/hostentry/update_start_linux_test.go"
	updateHostStartHolder   = "finishUpdate"
	updateStatusRunFile     = updateRunPath + "status_linux.go"
	updateStatusRunTest     = updateRunPath + "status_linux_test.go"
	updateStartingEntryName = "WithStartingUpdate"
	updateStartingFile      = "internal/localcell/update_start_hold_linux.go"
	updateStartingTest      = "internal/localcell/update_start_hold_linux_test.go"
	updateCommandPortPath   = "internal/localcell/update/port/"
	updateCommandPortLocal  = updateCommandPortPath + "local.go"
	updateRecoveryPortFile  = updateCommandPortPath + "recovery.go"
	updateCommandPort       = "github.com/witwave-ai/witself/internal/localcell/update/port"
	updateRunPath           = "internal/localcell/update/run/"
	updateRunPackage        = "github.com/witwave-ai/witself/internal/localcell/update/run"
	updateNormalizeFile     = updateRunPath + "normalize.go"
	updateNormalizeTest     = updateRunPath + "normalize_test.go"
	updateRunSettleFile     = updateRunPath + "settle.go"
	updateRunSettleTest     = updateRunPath + "settle_test.go"
	updateRunForwardFile    = updateRunPath + "forward.go"
	updateRunForwardTest    = updateRunPath + "forward_test.go"
	updateRunForwardLinux   = updateRunPath + "forward_linux.go"
	updateForwardWiringTest = "internal/localcell/update_forward_run_linux_test.go"
	updateRunReconcileFile  = updateRunPath + "reconcile.go"
	updateRunReconcileLinux = updateRunPath + "reconcile_linux.go"
	updateRunReconcileTest  = updateRunPath + "reconcile_test.go"
	updateRunStartFile      = updateRunPath + "start.go"
	updateRunStartTest      = updateRunPath + "start_test.go"
	updateRunStartLinux     = updateRunPath + "start_linux.go"
	updateRunStartLinuxTest = updateRunPath + "start_linux_test.go"
	updateRunApplyFile      = updateRunPath + "apply_linux.go"
	updateRunApplyTest      = updateRunPath + "apply_linux_test.go"
	updateDiscardRunFile    = updateRunPath + "discard_linux.go"
	updateDiscardRunTest    = updateRunPath + "discard_linux_test.go"
	updateRunResultFile     = updateRunPath + "result.go"
	updateRunResultTest     = updateRunPath + "result_test.go"
	updateRunFinishFile     = updateRunPath + "result_linux.go"
	updateRunEndingFile     = updateRunPath + "ending_linux.go"
	updateRunEndingTest     = updateRunPath + "ending_linux_test.go"
	updateRunAdmissionFile  = updateRunPath + "admission_linux.go"
	updateRunAdmissionTest  = updateRunPath + "admission_linux_amd64_test.go"
	updateRunPrepareFile    = updateRunPath + "prepare_linux.go"
	updateRunPrepareTest    = updateRunPath + "prepare_linux_amd64_test.go"
	updateRunQuiesceFile    = updateRunPath + "quiesce_linux.go"
	updateRunQuiesceTest    = updateRunPath + "quiesce_linux_test.go"
	updateRunCandidateFile  = updateRunPath + "candidate_linux.go"
	updateRunCandidateTest  = updateRunPath + "candidate_linux_test.go"
	updateRunSwitchFile     = updateRunPath + "switch_linux.go"
	updateRunSwitchTest     = updateRunPath + "switch_linux_test.go"
	updateRunDriverFile     = updateRunPath + "driver_linux.go"
	updateRunDriverTest     = updateRunPath + "driver_linux_test.go"
	updateQuiesceTest       = "internal/localcell/update_quiesce_linux_test.go"
	updateRunFactsFile      = updateRunPath + "facts.go"
	updateRunFactsTest      = updateRunPath + "facts_test.go"
	updateStageRecordsFile  = updateRunPath + "stage_records.go"
	updateStageRecordsTest  = updateRunPath + "stage_records_test.go"
	updateStageRunFile      = updateRunPath + "stage_run_linux.go"
	updateRunCopyFile       = updateRunPath + "copy.go"
	updateRunCopyTest       = updateRunPath + "copy_test.go"
	updateStagePortTest     = "internal/localcell/update_stage_port_linux_test.go"

	updateStageCandidateFile = updateRunPath + "stage_linux.go"
	updateStageCandidateTest = updateRunPath + "stage_linux_test.go"
)

func updateStartingGuardSelector(path, owner string, function *ast.FuncDecl) *ast.Ident {
	if path != updateStartingFile || function == nil || function.Body == nil || len(function.Body.List) == 0 ||
		owner != "(*startingUpdateHold).RevalidateInstallation" && owner != "(*startingUpdateHold).RevalidateHostSession" {
		return nil
	}
	last := function.Body.List[len(function.Body.List)-1]
	result, ok := last.(*ast.ReturnStmt)
	if !ok || len(result.Results) != 1 {
		return nil
	}
	if selector := updateProbeEntryForwarding(result.Results[0], "h.guard.RevalidateAt", "ctx", "root", `".service-host.lock"`); selector != nil {
		return selector.Sel
	}
	return nil
}

func updateCommandPortDeclaration(path, owner string, node ast.Node) map[*ast.Ident]bool {
	if path == updateCommandFile && owner == "(*Cell).WithCommandUpdate" {
		if fn, ok := node.(*ast.FuncDecl); ok {
			for _, parameter := range fn.Type.Params.List {
				if selector, ok := parameter.Type.(*ast.SelectorExpr); ok && len(parameter.Names) == 1 &&
					parameter.Names[0].Name == "host" && types.ExprString(selector) == "port.HostSession" {
					return map[*ast.Ident]bool{selector.Sel: true}
				}
			}
		}
	}
	if path == updateCommandPortLocal && (owner == "HostSession" || owner == "Installation") {
		if declaration, ok := node.(*ast.TypeSpec); ok {
			if contract, ok := declaration.Type.(*ast.InterfaceType); ok {
				allowed := map[*ast.Ident]bool{declaration.Name: true}
				for _, field := range contract.Methods.List {
					if len(field.Names) == 1 && field.Names[0].Name == "Revalidate"+owner {
						allowed[field.Names[0]] = true
					}
				}
				return allowed
			}
		}
	}
	return nil
}

func updateCommandAbortEntries(path, owner string, node ast.Node) map[*ast.Ident]bool {
	if (path != updateCommandFile || owner != "(*Cell).WithCommandUpdate") &&
		(path != updateStartingFile || owner != "(*Cell).WithStartingUpdate") {
		return nil
	}
	methods := map[string]string{
		"DecideAbort":         "scope.decideCommandAbort",
		"BackOut":             "scope.backOutCommandAbort",
		"DisposeAbortReserve": "scope.releaseCommandAbort",
	}
	allowed := make(map[*ast.Ident]bool, len(methods))
	ast.Inspect(node, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok || types.ExprString(literal.Type) != "port.Recovery" {
			return true
		}
		for _, element := range literal.Elts {
			field, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			name, named := field.Key.(*ast.Ident)
			method, selected := field.Value.(*ast.SelectorExpr)
			if named && selected && methods[name.Name] == types.ExprString(method) {
				allowed[name] = true
				allowed[method.Sel] = true
			}
		}
		return false
	})
	return allowed
}

func checkUpdateCommandReferences(report func(string, ...any), fset *token.FileSet, path string, file *ast.File) {
	allowedImport := path == updateCommandFile || path == updateCommandTest || path == updateStartingFile || path == updateStartingTest ||
		path == updateAdmissionFile || path == updateAdmissionTest || path == updatePreparationFile || path == updatePreparationTest ||
		path == "internal/localcell/update_target_linux.go" || path == "internal/localcell/update_target_linux_test.go" || path == updateOpeningFile || path == updateOpeningTest ||
		path == updateCommandSwitchFile || path == updateCommandSwitchTest || path == updateCandidateFile || path == updateCandidateTest || path == updateStatusFile || path == updateStatusTest ||
		path == updateSwitchPortFile || path == updateProbeHealth || path == updateHealthTest || path == updateHostEffectsTest ||
		path == updateCommandFinalFile || path == updateCommandFinalTest ||
		path == updateDiscardRunFile || path == updateDiscardRunTest ||
		path == updateRunResultFile || path == updateRunResultTest || path == updateRunFinishFile || path == updateRunEndingTest ||
		path == updateNormalizeFile || path == updateNormalizeTest ||
		path == updateRunSettleFile || path == updateRunSettleTest ||
		path == updateRunForwardFile || path == updateRunForwardTest || path == updateRunForwardLinux || path == updateForwardWiringTest ||
		path == updateRunReconcileFile || path == updateRunReconcileLinux || path == updateRunReconcileTest ||
		path == updateRunStartFile || path == updateRunStartTest || path == updateRunStartLinux || path == updateRunStartLinuxTest ||
		path == updateInstallFile || path == updateInstallTest || path == updateRunApplyFile || path == updateRunApplyTest ||
		path == updateHostStartFile || path == updateHostStartTest ||
		path == updateRunAdmissionFile || path == updateRunAdmissionTest ||
		path == updateRunPrepareFile || path == updateRunPrepareTest ||
		path == updateRunQuiesceFile || path == updateRunQuiesceTest ||
		path == updateRunCandidateFile || path == updateRunCandidateTest || path == updateQuiesceTest ||
		path == updateRunSwitchFile || path == updateRunSwitchTest ||
		path == updateRunDriverFile || path == updateRunDriverTest ||
		path == updatePhysicalFile || path == updatePhysicalTest || path == updateSettlementFile || path == updateSettlementTest || path == updateForwardFile || path == updateForwardTest || path == updateReserveTest || path == updateRunFactsFile || path == updateRunFactsTest ||
		path == updateCommandPortPath+"local_test.go" || path == updateCommandPortPath+"recovery_test.go" ||
		path == updateStageRecordsFile || path == updateStageRecordsTest || path == updateStagePortTest || path == updateStageRunFile ||
		path == updateStageCandidateFile || path == updateStageCandidateTest ||
		path == updateRunCopyFile || path == updateRunCopyTest ||
		path == updateStatusRunFile || path == updateStatusRunTest
	allowedRunImport := path == updateCommandTest || path == updateStagePortTest || path == updateCommandSwitchTest || path == updateForwardWiringTest ||
		path == updateStatusInstallFile || path == updateInstallFile || path == updateInstallTest || path == updateHostStartFile
	for _, spec := range file.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		if imported == updateCommandPort && (!allowedImport || spec.Name != nil) {
			report("%s: command update port import outside the allowed files", fset.PositionFor(spec.Pos(), false))
		}
		if imported == updateRunPackage && (!allowedRunImport || spec.Name != nil) {
			report("%s: update run import outside the allowed files", fset.PositionFor(spec.Pos(), false))
		}
	}
	entry := func(name string) (production, test, label string) {
		switch name {
		case updateCommandEntryName:
			return updateCommandFile, updateCommandTest, "command"
		case updateStartingEntryName:
			return updateStartingFile, updateStartingTest, "starting"
		default:
			return "", "", ""
		}
	}
	const linkPrefix = "github.com/witwave-ai/witself/internal/localcell.(*Cell)."
	for _, group := range file.Comments {
		for _, comment := range group.List {
			fields := strings.Fields(comment.Text)
			if len(fields) == 3 && fields[0] == "//go:linkname" && strings.HasPrefix(fields[2], linkPrefix) {
				if _, _, label := entry(strings.TrimPrefix(fields[2], linkPrefix)); label != "" {
					report("%s: %s update entry reference through a linker alias", fset.PositionFor(comment.Pos(), false), label)
				}
			}
		}
	}
	allowed := make(map[*ast.Ident]bool)
	// One function of each holding file may open its two scopes.
	var holder *ast.FuncDecl
	var heldEntry string
	var heldCalls int
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			if path == updateInstallFile && node.Recv == nil && node.Name.Name == updateInstallHolder {
				holder, heldEntry = node, updateCommandEntryName
			}
			if path == updateHostStartFile && node.Name.Name == updateHostStartHolder && node.Recv.NumFields() == 1 &&
				types.ExprString(node.Recv.List[0].Type) == "*Start" {
				holder, heldEntry = node, updateStartingEntryName
			}
			production, _, _ := entry(node.Name.Name)
			if path == production && node.Recv.NumFields() == 1 &&
				types.ExprString(node.Recv.List[0].Type) == "*Cell" {
				allowed[node.Name] = true
			}
		case *ast.CallExpr:
			if selection, ok := node.Fun.(*ast.SelectorExpr); ok {
				_, test, _ := entry(selection.Sel.Name)
				heldCall := holder != nil && selection.Sel.Name == heldEntry &&
					holder.Pos() < node.Pos() && node.End() <= holder.End()
				if path != test && !heldCall {
					break
				}
				receiver := ast.Unparen(selection.X)
				for !heldCall {
					field, ok := receiver.(*ast.SelectorExpr)
					if !ok {
						break
					}
					receiver = ast.Unparen(field.X)
				}
				if variable, ok := receiver.(*ast.Ident); ok && variable.Obj != nil && variable.Obj.Kind == ast.Var {
					if heldCall {
						if variable.Obj.Pos() < holder.Pos() || variable.Obj.Pos() >= node.Pos() {
							break
						}
						heldCalls++
					}
					allowed[selection.Sel] = true
				}
			}
		case *ast.Ident:
			if _, _, label := entry(node.Name); label != "" && !allowed[node] {
				report("%s: %s update entry reference outside an approved direct local call", fset.PositionFor(node.Pos(), false), label)
			}
		}
		return true
	})
	if holder != nil && heldCalls != 2 {
		_, _, label := entry(heldEntry)
		report("%s: %s update entry count is %d, want 2", fset.PositionFor(holder.Pos(), false), label, heldCalls)
	}
}

func TestUpdateCommandPortReferences(t *testing.T) {
	repo := os.DirFS(filepath.Join("..", ".."))
	fset := token.NewFileSet()
	err := fs.WalkDir(repo, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "secrets", "vendor"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := fs.ReadFile(repo, path)
		if err != nil {
			return err
		}
		mode := parser.ParseComments | parser.SkipObjectResolution
		if path == updateCommandTest || path == updateStartingTest || path == updateInstallFile || path == updateHostStartFile {
			mode = parser.ParseComments
		}
		file, err := parser.ParseFile(fset, path, source, mode)
		if err == nil {
			checkUpdateCommandReferences(t.Errorf, fset, path, file)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpdateCommandReferenceFixtures(t *testing.T) {
	const heldScope = "func " + updateInstallHolder + "(cell *Cell) { cell.WithCommandUpdate(); "
	const heldScopes = heldScope + "cell.WithCommandUpdate(); "
	const hostScope = "func (*Start) " + updateHostStartHolder + "(cell *Cell) { cell.WithStartingUpdate(); "
	const hostScopes = hostScope + "cell.WithStartingUpdate(); "
	for _, row := range []struct{ name, path, source, want string }{
		{"entry", updateCommandFile, "func (*Cell) WithCommandUpdate() {}", ""},
		{"test_call", updateCommandTest, "func use(c *Cell) { c.WithCommandUpdate() }", ""},
		{"install_scopes", updateInstallFile, heldScopes + "}", ""},
		{"install_wrong_owner", updateInstallFile, heldScopes + "}\nfunc use(c *Cell) { c.WithCommandUpdate() }", "command update entry reference"},
		{"install_other_file", "internal/localcell/install/other_linux.go", heldScope + "}", "command update entry reference"},
		{"install_saved_method", updateInstallFile, heldScopes + "_ = cell.WithCommandUpdate }", "command update entry reference"},
		{"install_extra_call", updateInstallFile, heldScopes + "cell.WithCommandUpdate() }", "command update entry count"},
		{"install_outer_cell", updateInstallFile, "var outer *Cell\n" + heldScopes + "outer.WithCommandUpdate() }", "command update entry reference"},
		{"install_missing_call", updateInstallFile, heldScope + "}", "command update entry count"},
		{"host_start_scopes", updateHostStartFile, hostScopes + "}", ""},
		{"host_start_wrong_owner", updateHostStartFile, hostScopes + "}\nfunc use(c *Cell) { c.WithStartingUpdate() }", "starting update entry reference"},
		{"host_start_other_receiver", updateHostStartFile, "func (*Other) " + updateHostStartHolder + "(cell *Cell) { cell.WithStartingUpdate() }", "starting update entry reference"},
		{"host_start_other_file", "internal/localcell/hostentry/start_linux.go", hostScope + "}", "starting update entry reference"},
		{"host_start_saved_method", updateHostStartFile, hostScopes + "_ = cell.WithStartingUpdate }", "starting update entry reference"},
		{"host_start_outer_cell", updateHostStartFile, "var outer *Cell\n" + hostScopes + "outer.WithStartingUpdate() }", "starting update entry reference"},
		{"host_start_extra_call", updateHostStartFile, hostScopes + "cell.WithStartingUpdate() }", "starting update entry count"},
		{"host_start_missing_call", updateHostStartFile, hostScope + "}", "starting update entry count"},
		{"ordinary_call", "internal/localcell/start.go", "func use(c *Cell) { c.WithCommandUpdate() }", "command update entry reference"},
		{"saved_method", updateCommandTest, "func use(c *Cell) { _ = c.WithCommandUpdate }", "command update entry reference"},
		{"parenthesized_method", updateCommandTest, "func use(c *Cell) { (c.WithCommandUpdate)() }", "command update entry reference"},
		{"method_expression", updateCommandTest, "func use(c *Cell) { (*Cell).WithCommandUpdate(c) }", "command update entry reference"},
		{"method_expression_alias", updateCommandTest, "type Pointer = *Cell\nfunc use(c *Cell) { Pointer.WithCommandUpdate(c) }", "command update entry reference"},
		{"linker_alias", "internal/localcell/other_plan9.go", "//go:linkname updateProbe github.com/witwave-ai/witself/internal/localcell.(*Cell).WithCommandUpdate\nfunc updateProbe()", "command update entry reference"},
		{"foreign_test_import", "internal/localcell/trust/port_plan9_test.go", "import \"" + updateCommandPort + "\"", "command update port import"},
		{"foreign_testdata_import", "internal/localcell/testdata/foreign/port_plan9_test.go", "import \"" + updateCommandPort + "\"", "command update port import"},
		{"renamed_import", updateCommandTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"admission_import", updateAdmissionFile, "import \"" + updateCommandPort + "\"", ""},
		{"admission_test_import", updateAdmissionTest, "import \"" + updateCommandPort + "\"", ""},
		{"preparation_import", updatePreparationFile, "import \"" + updateCommandPort + "\"", ""},
		{"preparation_test_import", updatePreparationTest, "import \"" + updateCommandPort + "\"", ""},
		{"opening_import", updateOpeningFile, "import \"" + updateCommandPort + "\"", ""},
		{"opening_test_import", updateOpeningTest, "import \"" + updateCommandPort + "\"", ""},
		{"opening_renamed_import", updateOpeningFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"physical_port_import", updatePhysicalFile, "import \"" + updateCommandPort + "\"", ""},
		{"physical_test_port_import", updatePhysicalTest, "import \"" + updateCommandPort + "\"", ""},
		{"physical_reserve_test_port_import", updateReserveTest, "import \"" + updateCommandPort + "\"", ""},
		{"physical_reserve_product_port_import", "internal/localcell/update_reserve_linux.go", "import \"" + updateCommandPort + "\"", "command update port import"},
		{"physical_renamed_port_import", updatePhysicalFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"settlement_port_import", updateSettlementFile, "import \"" + updateCommandPort + "\"", ""},
		{"settlement_test_port_import", updateSettlementTest, "import \"" + updateCommandPort + "\"", ""},
		{"settlement_renamed_port_import", updateSettlementFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"forward_port_import", updateForwardFile, "import \"" + updateCommandPort + "\"", ""},
		{"forward_test_port_import", updateForwardTest, "import \"" + updateCommandPort + "\"", ""},
		{"forward_renamed_port_import", updateForwardFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_facts_port_import", updateRunFactsFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_facts_test_port_import", updateRunFactsTest, "import \"" + updateCommandPort + "\"", ""},
		{"switch_import", updateCommandSwitchFile, "import \"" + updateCommandPort + "\"", ""},
		{"switch_test_import", updateCommandSwitchTest, "import \"" + updateCommandPort + "\"", ""},
		{"switch_renamed_import", updateCommandSwitchFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"switch_round_port_import", updateSwitchPortFile, "import \"" + updateCommandPort + "\"", ""},
		{"switch_round_renamed_port_import", updateSwitchPortFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"health_port_import", updateProbeHealth, "import \"" + updateCommandPort + "\"", ""},
		{"health_test_port_import", updateHealthTest, "import \"" + updateCommandPort + "\"", ""},
		{"health_renamed_port_import", updateProbeHealth, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"starting_effects_test_port_import", updateHostEffectsTest, "import \"" + updateCommandPort + "\"", ""},
		{"candidate_import", updateCandidateFile, "import \"" + updateCommandPort + "\"", ""},
		{"candidate_test_import", updateCandidateTest, "import \"" + updateCommandPort + "\"", ""},
		{"candidate_renamed_import", updateCandidateFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"status_port_import", updateStatusFile, "import \"" + updateCommandPort + "\"", ""},
		{"status_test_port_import", updateStatusTest, "import \"" + updateCommandPort + "\"", ""},
		{"status_renamed_port_import", updateStatusFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"final_import", updateCommandFinalFile, "import \"" + updateCommandPort + "\"", ""},
		{"final_test_import", updateCommandFinalTest, "import \"" + updateCommandPort + "\"", ""},
		{"final_run_import", updateCommandFinalFile, "import \"" + updateRunPackage + "\"", "update run import"},
		{"final_test_run_import", updateCommandFinalTest, "import \"" + updateRunPackage + "\"", "update run import"},
		{"result_port_import", updateRunResultFile, "import \"" + updateCommandPort + "\"", ""},
		{"result_test_port_import", updateRunResultTest, "import \"" + updateCommandPort + "\"", ""},
		{"finish_port_import", updateRunFinishFile, "import \"" + updateCommandPort + "\"", ""},
		{"finish_renamed_port_import", updateRunFinishFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"ending_test_port_import", updateRunEndingTest, "import \"" + updateCommandPort + "\"", ""},
		{"ending_port_import", updateRunEndingFile, "import \"" + updateCommandPort + "\"", "command update port import"},
		{"ending_test_renamed_port_import", updateRunEndingTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"status_run_port_import", updateStatusRunFile, "import \"" + updateCommandPort + "\"", ""},
		{"status_run_test_port_import", updateStatusRunTest, "import \"" + updateCommandPort + "\"", ""},
		{"status_run_renamed_port_import", updateStatusRunFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"discard_port_import", updateDiscardRunFile, "import \"" + updateCommandPort + "\"", ""},
		{"discard_test_port_import", updateDiscardRunTest, "import \"" + updateCommandPort + "\"", ""},
		{"discard_renamed_port_import", updateDiscardRunFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"normalize_port_import", updateNormalizeFile, "import \"" + updateCommandPort + "\"", ""},
		{"normalize_test_port_import", updateNormalizeTest, "import \"" + updateCommandPort + "\"", ""},
		{"normalize_renamed_port_import", updateNormalizeFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_settle_port_import", updateRunSettleFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_settle_test_port_import", updateRunSettleTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_settle_renamed_port_import", updateRunSettleFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_forward_port_import", updateRunForwardFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_forward_test_port_import", updateRunForwardTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_forward_linux_port_import", updateRunForwardLinux, "import \"" + updateCommandPort + "\"", ""},
		{"run_reconcile_port_import", updateRunReconcileFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_reconcile_linux_port_import", updateRunReconcileLinux, "import \"" + updateCommandPort + "\"", ""},
		{"run_reconcile_test_port_import", updateRunReconcileTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_reconcile_renamed_port_import", updateRunReconcileLinux, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_start_port_import", updateRunStartFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_start_test_port_import", updateRunStartTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_start_linux_port_import", updateRunStartLinux, "import \"" + updateCommandPort + "\"", ""},
		{"run_start_linux_test_port_import", updateRunStartLinuxTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_start_renamed_port_import", updateRunStartLinux, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"install_port_import", updateInstallFile, "import \"" + updateCommandPort + "\"", ""},
		{"install_test_port_import", updateInstallTest, "import \"" + updateCommandPort + "\"", ""},
		{"install_renamed_port_import", updateInstallFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"host_start_port_import", updateHostStartFile, "import \"" + updateCommandPort + "\"", ""},
		{"host_start_renamed_port_import", updateHostStartFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"host_start_test_port_import", updateHostStartTest, "import \"" + updateCommandPort + "\"", ""},
		{"host_start_test_renamed_port_import", updateHostStartTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"host_start_run_import", updateHostStartFile, "import \"" + updateRunPackage + "\"", ""},
		{"host_start_renamed_run_import", updateHostStartFile, "import renamed \"" + updateRunPackage + "\"", "update run import"},
		{"run_apply_port_import", updateRunApplyFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_apply_test_port_import", updateRunApplyTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_apply_renamed_port_import", updateRunApplyFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"install_run_import", updateInstallFile, "import \"" + updateRunPackage + "\"", ""},
		{"install_test_run_import", updateInstallTest, "import \"" + updateRunPackage + "\"", ""},
		{"install_renamed_run_import", updateInstallFile, "import renamed \"" + updateRunPackage + "\"", "update run import"},
		{"forward_wiring_test_port_import", updateForwardWiringTest, "import \"" + updateCommandPort + "\"", ""},
		{"forward_wiring_renamed_port_import", updateForwardWiringTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"forward_wiring_test_run_import", updateForwardWiringTest, "import \"" + updateRunPackage + "\"", ""},
		{"forward_wiring_prod_run_import", updateRunForwardLinux, "import \"" + updateRunPackage + "\"", "update run import"},
		{"run_admission_port_import", updateRunAdmissionFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_admission_test_port_import", updateRunAdmissionTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_admission_renamed_port_import", updateRunAdmissionFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_prepare_port_import", updateRunPrepareFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_prepare_test_port_import", updateRunPrepareTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_quiesce_port_import", updateRunQuiesceFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_quiesce_test_port_import", updateRunQuiesceTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_candidate_port_import", updateRunCandidateFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_candidate_test_port_import", updateRunCandidateTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_candidate_renamed_port_import", updateRunCandidateFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_switch_port_import", updateRunSwitchFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_switch_test_port_import", updateRunSwitchTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_switch_renamed_port_import", updateRunSwitchFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"run_driver_port_import", updateRunDriverFile, "import \"" + updateCommandPort + "\"", ""},
		{"run_driver_test_port_import", updateRunDriverTest, "import \"" + updateCommandPort + "\"", ""},
		{"run_driver_renamed_port_import", updateRunDriverFile, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"quiesce_test_port_import", updateQuiesceTest, "import \"" + updateCommandPort + "\"", ""},
		{"quiesce_test_renamed_port_import", updateQuiesceTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
		{"quiesce_production_port_import", "internal/localcell/update_quiesce_linux.go", "import \"" + updateCommandPort + "\"", "command update port import"},
		{"stage_record_import", updateStageRecordsFile, "import \"" + updateCommandPort + "\"", ""},
		{"stage_record_test_import", updateStageRecordsTest, "import \"" + updateCommandPort + "\"", ""},
		{"stage_run_port_import", updateStageRunFile, "import \"" + updateCommandPort + "\"", ""},
		{"stage_candidate_port_import", updateStageCandidateFile, "import \"" + updateCommandPort + "\"", ""},
		{"stage_candidate_test_port_import", updateStageCandidateTest, "import \"" + updateCommandPort + "\"", ""},
		{"stage_port_test_import", updateStagePortTest, "import \"" + updateCommandPort + "\"", ""},
		{"command_port_test_run_import", updateCommandTest, "import \"" + updateRunPackage + "\"", ""},
		{"stage_port_test_run_import", updateStagePortTest, "import \"" + updateRunPackage + "\"", ""},
		{"switch_test_run_import", updateCommandSwitchTest, "import \"" + updateRunPackage + "\"", ""},
		{"switch_production_run_import", updateCommandSwitchFile, "import \"" + updateRunPackage + "\"", "update run import"},
		{"status_install_run_import", updateStatusInstallFile, "import \"" + updateRunPackage + "\"", ""},
		{"status_install_renamed_run_import", updateStatusInstallFile, "import renamed \"" + updateRunPackage + "\"", "update run import"},
		{"status_install_port_import", updateStatusInstallFile, "import \"" + updateCommandPort + "\"", "command update port import"},
		{"other_install_run_import", "internal/localcell/install/status_linux.go", "import \"" + updateRunPackage + "\"", "update run import"},
		{"renamed_run_import", updateStagePortTest, "import renamed \"" + updateRunPackage + "\"", "update run import"},
		{"copy_source_import", updateRunCopyFile, "import \"" + updateCommandPort + "\"", ""},
		{"copy_source_test_import", updateRunCopyTest, "import \"" + updateCommandPort + "\"", ""},
		{"command_run_import", "cmd/witself/local_update_command.go", "import \"" + updateRunPackage + "\"", "update run import"},
		{"hostentry_run_import", "internal/localcell/hostentry/update_linux.go", "import \"" + updateRunPackage + "\"", "update run import"},
		{"starting_entry", updateStartingFile, "func (*Cell) WithStartingUpdate() {}", ""},
		{"starting_test_call", updateStartingTest, "func use(c *Cell) { c.WithStartingUpdate() }", ""},
		{"starting_wrong_file", updateCommandTest, "func use(c *Cell) { c.WithStartingUpdate() }", "starting update entry reference"},
		{"starting_shipped_call", "internal/localcell/start.go", "func use(c *Cell) { c.WithStartingUpdate() }", "starting update entry reference"},
		{"starting_value_receiver", updateStartingFile, "func (Cell) WithStartingUpdate() {}", "starting update entry reference"},
		{"starting_saved_method", updateStartingTest, "func use(c *Cell) { _ = c.WithStartingUpdate }", "starting update entry reference"},
		{"starting_parenthesized_method", updateStartingTest, "func use(c *Cell) { (c.WithStartingUpdate)() }", "starting update entry reference"},
		{"starting_method_expression", updateStartingTest, "func use(c *Cell) { (*Cell).WithStartingUpdate(c) }", "starting update entry reference"},
		{"starting_method_expression_alias", updateStartingTest, "type Pointer = *Cell\nfunc use(c *Cell) { Pointer.WithStartingUpdate(c) }", "starting update entry reference"},
		{"starting_linker_alias", "internal/localcell/other_plan9.go", "//go:linkname updateProbe github.com/witwave-ai/witself/internal/localcell.(*Cell).WithStartingUpdate\nfunc updateProbe()", "starting update entry reference"},
		{"starting_import", updateStartingFile, "import \"" + updateCommandPort + "\"", ""},
		{"starting_renamed_import", updateStartingTest, "import renamed \"" + updateCommandPort + "\"", "command update port import"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				source := strings.ReplaceAll("//go:build witselfreviewtwin\n\npackage localcell\n"+row.source+"\n", "\n", ending)
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, row.path, source, parser.ParseComments)
				if err != nil {
					t.Fatal(err)
				}
				var diagnostics []string
				checkUpdateCommandReferences(func(format string, args ...any) {
					diagnostics = append(diagnostics, fmt.Sprintf(format, args...))
				}, fset, row.path, file)
				if row.want == "" && len(diagnostics) == 0 || len(diagnostics) == 1 && strings.Contains(diagnostics[0], ": "+row.want+" ") {
					continue
				}
				t.Errorf("line ending %q: want only %q, got %v", ending, row.want, diagnostics)
			}
		})
	}
}

// The dark retained store and owner reader accept the actual pair hold. The
// approved references are the pointer types on their named fields.
func updateRetainedHoldType(path, owner string, node ast.Node) *ast.Ident {
	var fields []*ast.Field
	fieldName := "hold"
	evidenceCollection := path == "internal/localcell/update_evidence.go" && owner == "(*Cell).collectUpdateEvidence"
	switch declaration := node.(type) {
	case *ast.FuncDecl:
		if path == "internal/localcell/update_store.go" && owner == "newUpdateStore" ||
			path == "internal/localcell/update_owner.go" && owner == "(*Cell).readUpdateStableOwner" ||
			path == "internal/localcell/update_progress.go" && owner == "(*Cell).settleUpdateProgress" ||
			path == updateCommandFile && (owner == "(*Cell).WithCommandUpdate" || owner == "(*Cell).withUpdateStore") ||
			path == updateStartingFile && owner == "(*Cell).WithStartingUpdate" ||
			evidenceCollection || path == "internal/localcell/update_evidence.go" && owner == "(*Cell).readUpdateIdleEvidence" ||
			path == "internal/localcell/update_log.go" && slices.Contains([]string{"(*Cell).settleUpdateLog", "(*Cell).closeUpdateLog", "(*Cell).changeUpdateLog"}, owner) {
			fields = declaration.Type.Params.List
		}
		if path == "internal/localcell/update_log.go" && owner == "(*UpdateHold).failUpdatePublication" {
			fields, fieldName = declaration.Recv.List, "h"
		}
		if path == "internal/localcell/update_evidence.go" && (owner == "(*Cell).joinUpdateEvidence" || owner == "(updateStore).readUpdateEvidence") {
			fields, fieldName = declaration.Type.Params.List, "preparedHold"
		}
		if path == "internal/localcell/update_event_linux.go" && (owner == "(updateStore).continueUpdateProgress" || owner == "(updateStore).readUpdateEventSelection") {
			fields, fieldName = declaration.Type.Params.List, "preparedHold"
		}
	case *ast.TypeSpec:
		if structure, ok := declaration.Type.(*ast.StructType); ok && (path == "internal/localcell/update_store.go" && (owner == "updateStore" || owner == "updateLandingProof") ||
			path == "internal/localcell/update_log.go" && owner == "updateLogClosure" ||
			path == "internal/localcell/update_terminal.go" && owner == "updateTerminalRemoval" ||
			path == "internal/localcell/update_exit_linux.go" && owner == "updateAllGone" ||
			path == "internal/localcell/update_event_linux.go" && owner == "updateLandingPublicationReceipt" ||
			path == updateStartingFile && owner == "startingUpdateHold") {
			fields = structure.Fields.List
			if owner == "startingUpdateHold" {
				fieldName = "pair"
			}
		}
	}
	for _, field := range fields {
		if pointer, ok := field.Type.(*ast.StarExpr); ok &&
			(len(field.Names) == 1 && field.Names[0].Name == fieldName ||
				evidenceCollection && len(field.Names) == 2 && field.Names[0].Name == "hold" && field.Names[1].Name == "preparedHold") {
			identifier, _ := pointer.X.(*ast.Ident)
			if (path == updateCommandFile || path == updateStartingFile) && (identifier == nil || identifier.Name != "UpdateHold") {
				return nil
			}
			return identifier
		}
	}
	return nil
}

func TestUpdateHoldReleaseSourceOrder(t *testing.T) {
	const pair = "update_hold_linux.go"
	sources := admissionReadSources(t)
	wantClose := admissionStatements(`
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.lock.Close()
	h.lock = nil
	for i := len(h.directories) - 1; i >= 0; i-- {
		if directory := h.directories[i]; directory != nil {
			err = errors.Join(err, directory.Close())
			h.directories[i] = nil
		}
	}
	return err
`)
	wantRelease := admissionStatements(`
	for i := len(lock.files) - 1; i >= 0; i-- {
		result = errors.Join(result, unlockFile(lock.files[i]), lock.files[i].Close())
	}
`)[0]
	for _, ending := range []string{"\n", "\r\n"} {
		ended := referencesEnding(map[string]string{pair: sources[pair], "lock.go": sources["lock.go"]}, ending)
		closeHold := serviceAdmissionFunction(t, pair, ended[pair], "Close")
		if !slices.EqualFunc(closeHold.Body.List, wantClose, func(statement ast.Stmt, want string) bool { return admissionNodeText(statement) == want }) {
			t.Fatal("UpdateHold.Close must release the operation lock before closing the pinned directories")
		}
		closePair := serviceAdmissionFunction(t, "lock.go", ended["lock.go"], "Close")
		if !slices.ContainsFunc(closePair.Body.List, func(statement ast.Stmt) bool { return admissionNodeText(statement) == wantRelease }) {
			t.Fatal("operationLock.Close must unlock and close files in reverse acquisition order")
		}
	}
}

// referencesClean holds the clean package's LF views on every system, checked
// once per process.
var referencesClean struct {
	sync.Once
	views referencesViews
}

func referencesCleanViews(t *testing.T) referencesViews {
	referencesClean.Do(func() {
		referencesClean.views = referencesCheck(referencesViews{}, referencesAll, referencesEnding(admissionReadSources(t), "\n"), packageReferencesGuarded)
	})
	return referencesClean.views
}

// The plan: a row is type-checked on each system that compiles a file it edits
// in place, on all five when it adds a file or edits a build constraint, and
// replays CRLF on the first of them, or on each when it holds a line or //go:
// directive; a merge without a system's view fails closed.
func TestPackageReferencesSourceContractPlan(t *testing.T) {
	clean, all, every := referencesCleanViews(t), "darwin crlf:darwin freebsd linux solaris windows", "darwin crlf:darwin freebsd crlf:freebsd linux crlf:linux solaris crlf:solaris windows crlf:windows"
	plan := func(file, mode, text string) (named string) {
		lf, crlf := referencesPlan(clean, [][4]string{{file, mode, "\tzz := 1\n", text}})
		for index, system := range referencesSystems {
			named += map[bool]string{true: " " + system}[lf>>index&1 == 1] + map[bool]string{true: " crlf:" + system}[crlf>>index&1 == 1]
		}
		return strings.TrimSpace(named)
	}
	if plan("files_windows.go", "after", "\t_ = zz\n") != "windows crlf:windows" {
		t.Fatal("package references plan for a file only windows compiles is not windows alone")
	}
	if plan("files_other.go", "after", "\t_ = zz\n") != "darwin crlf:darwin freebsd linux solaris" {
		t.Fatal("package references plan for a file all but windows compile is not those four")
	}
	if plan("files.go", "after", "\t_ = zz\n") != all {
		t.Fatal("package references plan for a file every system compiles is not all five")
	}
	if plan("zz_plan.go", "+", "package localcell\n") != all || plan("zz_plan.go", "append", "func zzPlan() {}\n") != all {
		t.Fatal("package references plan for an added file is not all five")
	}
	if plan("files.go", "after", "//line zz_plan.go:1\n") != every || plan("files_other.go", "replace", "//go:build linux\n") != every {
		t.Fatal("package references plan for a line or build directive does not replay CRLF on all five")
	}
	if keys, _ := packageReferencesContract(referencesViews{}, nil, nil, ""); len(keys) != len(referencesSystems) || keys[0] != "unchecked:"+referencesSystems[0] {
		t.Fatal("package references contract merges a system it has no view of")
	}
}

// Each row reports exactly its keys, LF on each system its plan checks and
// CRLF on each it replays, every other system's view the clean package's (the
// clean test asserts it); a control row reports none.
func TestPackageReferencesSourceContractMutations(t *testing.T) {
	sources, clean := referencesEnding(admissionReadSources(t), "\n"), referencesCleanViews(t)
	for _, row := range packageReferencesRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			edited, guarded, listing := maps.Clone(sources), slices.Clone(packageReferencesGuarded), []string{}
			for _, edit := range row.edits {
				file, mode, anchor, text := edit[0], edit[1], edit[2], edit[3]
				switch {
				case mode == "guard":
					guarded = append(guarded, text)
				case mode == "dir":
					listing = append(listing, file)
				case mode == "+" || mode == "=":
					edited[file] = text + edited[anchor]
				case mode == "-":
					delete(edited, file)
				case mode == "append":
					edited[file] += text
				case strings.Count(edited[file], anchor) != 1:
					t.Fatal("package references row anchor does not match once")
				case mode == "before":
					edited[file] = strings.Replace(edited[file], anchor, text+anchor, 1)
				case mode == "after":
					edited[file] = strings.Replace(edited[file], anchor, anchor+text, 1)
				default:
					edited[file] = strings.Replace(edited[file], anchor, text, 1)
				}
			}
			lf, crlf := referencesPlan(clean, row.edits)
			if crlf == 0 || crlf&^lf != 0 {
				t.Fatal("package references row replays CRLF on no system it checks")
			}
			views := clean
			for _, pass := range []struct {
				ending string
				checks uint8
			}{{"\n", lf}, {"\r\n", crlf}} {
				ended := referencesEnding(edited, pass.ending)
				views = referencesCheck(views, pass.checks, ended, guarded)
				keys, _ := packageReferencesContract(views, ended, guarded, packageReferencesList)
				keys = slices.Sorted(slices.Values(append(keys, packageReferencesForeign(listing)...)))
				if want := slices.Sorted(slices.Values(row.keys)); !slices.Equal(keys, want) {
					for _, key := range keys {
						if !slices.Contains(want, key) {
							t.Errorf("package references row reports unlisted key %s", key)
						}
					}
					for _, key := range want {
						if !slices.Contains(keys, key) {
							t.Errorf("package references row lacks key %s", key)
						}
					}
				}
			}
		})
	}
}

// The dot import makes the other declaration of Less a position in cmp.
// In separate position spaces that offset can point into checkpoint.go.
func TestPackageReferencesDependencyPositions(t *testing.T) {
	var row sourceParses
	defer row.close()
	if _, err := row.parseDisk("checkpoint.go", parser.SkipObjectResolution); err != nil {
		t.Fatal(err)
	}
	var world referencesWorld
	sources := map[string]string{"zz.go": "package zz\nimport . \"cmp\"\nvar Less int\nvar _ = Compare(1, 2)\n"}
	for _, ending := range []string{"\n", "\r\n"} {
		view := world.check(&row, "linux", referencesEnding(sources, ending), []string{"cmp.Less"})
		maps.DeleteFunc(view.keys, func(_ string, bad bool) bool { return !bad })
		if !view.resolved["cmp.Less"] {
			t.Fatal("dependency position fixture did not resolve cmp.Less")
		}
		if keys := slices.Sorted(maps.Keys(view.keys)); !slices.Equal(keys, []string{"types:linux:zz.go"}) {
			t.Errorf("ending %q: dependency diagnostic reported keys %v, want only types:linux:zz.go", ending, keys)
		}
		less := world.packages["cmp"].Scope().Lookup("Less")
		if file := sourceFileSet.PositionFor(less.Pos(), false).Filename; filepath.Base(filepath.Dir(file)) != "cmp" {
			t.Errorf("cmp.Less position resolved to %q outside cmp", file)
		}
	}
}

// The world rows. A listing the go command failed, one cut short, one without
// runtime and an empty one each fail their system with world:, as a missing go
// command does; a dependency that does not type-check is refused, so the file
// importing it fails types:; two checks of one world at once report nothing;
// and a load writes nothing to the build cache.
func TestPackageReferencesSourceContractWorld(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	dir, listing, sources := t.TempDir(), `{"ImportPath":"runtime"}{"ImportPath":"zz"}`, map[string]string{"zz.go": "package zz\n\nimport \"zz/broken\"\n\nvar _ = broken.Broken\n"}
	if os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package broken\n\nvar Broken int = \"zz\"\n"), 0o600) != nil {
		t.Fatal("cannot write the package references broken dependency")
	}
	expect := func(view referencesView, key string) {
		maps.DeleteFunc(view.keys, func(_ string, bad bool) bool { return !bad })
		if keys := slices.Sorted(maps.Keys(view.keys)); !slices.Equal(keys, []string{key}) {
			t.Errorf("package references world row reports keys %s", strings.Join(keys, " "))
		}
	}
	for _, row := range []struct {
		output string
		err    error
		key    string
	}{{listing, nil, "types:linux:zz.go"}, {listing, errors.New("exit status 1"), "world:linux"}, {listing + "{", nil, "world:linux"},
		{`{"ImportPath":"zz"}`, nil, "world:linux"}, {"", nil, "world:linux"}} {
		var world referencesWorld
		world.admit([]byte(row.output), row.err)
		world.listed["zz/broken"] = &referencesListed{ImportPath: "zz/broken", Dir: dir, GoFiles: []string{"broken.go"}}
		expect(world.check(&parses, "linux", sources, nil), row.key)
	}
	cache := t.TempDir()
	t.Setenv("GOCACHE", cache)
	var loaded, missing referencesWorld
	if loaded.load("linux"); loaded.failed {
		t.Error("package references world cannot list the package")
	}
	// Two checks of one world at once take its listing and its imports under its
	// lock (a race build sees one taken without).
	var shared referencesWorld
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			view := shared.check(&parses, "linux", map[string]string{"zz.go": "package zz\n\nimport \"errors\"\n\nvar _ = errors.New\n"}, []string{"strings.Cut"})
			if maps.DeleteFunc(view.keys, func(_ string, bad bool) bool { return !bad }); len(view.keys) != 0 || !view.resolved["strings.Cut"] {
				t.Error("package references world checked twice at once reports keys")
			}
		})
	}
	group.Wait()
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 0 {
		t.Error("package references world load writes to the build cache")
	}
	t.Setenv("PATH", "")
	expect(missing.check(&parses, "linux", sources, nil), "world:linux")
}
