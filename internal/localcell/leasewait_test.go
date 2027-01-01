package localcell

import (
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/constant"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// leaseWaitSites reach the system only through waitOutLease (R3, R4); the dark
// drill record open is excluded (OQ9). The checkpoint tree's open reaches it
// through the private beneath walk (LC-CKPT-WALK-1C1).
var leaseWaitSites = []string{"files_other.go:openPrivateReader", "files_other.go:openPrivateWriter", "checkpoint_unix.go:openCheckpointSource", "lock_unix.go:openLockFile",
	"checkpoint_tree_unix.go:open", "checkpoint_journal_binding_unix.go:openCheckpointJournalFile", "update_cold_linux.go:openUpdateColdReader", leaseWaitDrillCopySite}

// leaseWaitExcluded: the dark drill record open (OQ9); leaseWaitPlain: the one
// plain open in a file holding a site, pinned to pass its caller's flags only.
const leaseWaitExcluded, leaseWaitPlain = "drill_root.go:drillRootHeld", "files_other.go:openPrivateFile"

const leaseWaitDrillCopySite = "drill_copy_linux.go:drillCopyOpen"
const leaseWaitLandStepSite = updateLandStepFile + ":" + updateLandStepOwner
const leaseWaitLandStepReader = "&updateCopySession{ctx: ctx, dir: copyDir}"
const leaseWaitUpdateAdmissionSource = updateAdmissionSourceFile + ":(*updateCommandScope).readUpdateSource"
const leaseWaitUpdateAdmissionCold = updateAdmissionSourceFile + ":(*updateCommandScope).admitUpdateCold"
const leaseWaitUpdateAdmissionReap = updateAdmissionSourceFile + ":(*updateCommandScope).reapCommandPreparations"
const leaseWaitUpdateServiceArtifacts = updateAdmissionSourceFile + ":(*updateCommandScope).readUpdateServiceArtifacts"
const leaseWaitUpdateRoom = updatePreparationSourceFile + ":(*updateCommandScope).readCommandRoom"
const leaseWaitUpdateEstimate = updatePreparationSourceFile + ":(*updateCommandScope).estimateCommandPreparation"
const leaseWaitUpdatePrepare = updatePreparationSourceFile + ":(*updateCommandScope).prepareCommandUpdate"
const leaseWaitUpdateOpen = updatePreparationSourceFile + ":(*updateCommandScope).openCommandUpdate"
const leaseWaitCommandEffect = updatePreparationSourceFile + ":(*updateCommandScope).withCommandEffect"
const leaseWaitCommandEvent = updateQuiesceSourceFile + ":(*updateCommandScope).appendCommandEvent"
const leaseWaitUpdateBegin = updateQuiesceSourceFile + ":(*updateCommandScope).beginCommandUpdate"
const leaseWaitUpdateQuiesce = updateQuiesceSourceFile + ":(*updateCommandScope).quiesceCommandUpdate"
const leaseWaitForwardPGFile = "update_forward_pg_linux.go"
const leaseWaitForwardPGEntry = leaseWaitForwardPGFile + ":(updateStore).withUpdateForwardPG"
const leaseWaitForwardPGRecovery = leaseWaitForwardPGFile + ":(updateStore).recoverUpdateForwardPG"
const leaseWaitForwardSQL = leaseWaitForwardPGFile + ":(updateStore).persistUpdateForwardSQL"
const leaseWaitPrivatePGLaunchedHere = updatePrivatePGOriginFile + ":(updateStore).updatePrivatePGLaunchedHere"
const leaseWaitForwardSQLLoginContext = "loginCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)"
const leaseWaitForwardSQLRecordContext = "recordCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)"
const leaseWaitForwardPGReader = "session := updateCopySession{ctx: ctx, store: s, key: key, prep: prep, parent: parent}"
const leaseWaitForwardPGScope = leaseWaitForwardPGFile + ":readUpdateForwardPassword:reader"
const leaseWaitRemainderFile = "update_remainder_linux.go"
const leaseWaitRemainderSite = leaseWaitRemainderFile + ":(*updateDisposalSession).settleUpdateRemainder"
const leaseWaitBackOutSite = leaseWaitRemainderFile + ":" + updateBackOutOwner
const leaseWaitAbortReserveSite = leaseWaitRemainderFile + ":" + updateAbortReserveOwner
const leaseWaitAbortDepartureSite = leaseWaitRemainderFile + ":(*updateDisposalSession).readUpdateAbortDeparture"
const leaseWaitCommandAbortStep = updateDiscardFile + ":(*updateCommandScope).withCommandAbortStep"
const leaseWaitCommandAbortStepCall = "step(store, ctx, key, func(seen updateProgressObservation)"

func TestLeaseWaitUpdateCapacity(t *testing.T) {
	source := strings.ReplaceAll(admissionReadSources(t)["update_capacity.go"], "\r\n", "\n")
	t.Run("entry", func(t *testing.T) {
		if strings.Count(source, "openUpdateCapacityEntry(parent, leaf, unix.O_PATH|unix.O_NOFOLLOW)") != 1 {
			t.Fatal("capacity entry must inspect a link leaf through a metadata-only descriptor")
		}
	})
	t.Run("directory", func(t *testing.T) {
		if strings.Count(source, `openUpdateCapacityEntry(entry, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOATIME)`) != 1 {
			t.Fatal("capacity enumeration must read only the pinned directory without updating its access time")
		}
	})
}

func TestLeaseWaitUpdateInput(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("trust", "update_input_linux.go"))
	if err != nil {
		t.Fatal("cannot read the set input source")
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, row := range []struct{ name, proof string }{
		{"directory_excludes_links", "Resolve: unix.RESOLVE_NO_SYMLINKS,"},
		{"member_opens_without_waiting", "unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(source, row.proof) != 1 {
				t.Fatal("set input does not pin the expected read-only opener")
			}
		})
	}
}

const leaseWaitDrillCopyOpen = `waitOutLease(ctx, last, func(string) (os.FileInfo, error) {
			return anchor.Stat()
		}, func() (int, error) {
			if err := ctx.Err(); err != nil {
				return -1, err
			}
			return unix.Openat(dir, last, flags, 0)
		})`

// leaseWaitBody and leaseWaitValues are waitOutLease and leaseWait's value as
// gofmt prints them, comments aside: calls time.Now(), open(), lstat(path),
// time.Now(), time.NewTimer(delay), leaseWaitDone(ctx), pause.Stop(), ctx.Err()
// (errors.Is, Add, After, Mode, IsRegular aside), EWOULDBLOCK only inside
// errors.Is, no other open or Stat, ctx only to end a pause with the cut.
const leaseWaitBody = `func waitOutLease[T any](ctx context.Context, path string, lstat func(string) (os.FileInfo, error), open func() (T, error)) (T, error) {
	deadline, delay := time.Now().Add(leaseWait.ceiling), leaseWait.first
	for {
		result, err := open()
		if runtime.GOOS != "linux" || !errors.Is(err, syscall.EWOULDBLOCK) {
			return result, err
		}
		if info, statErr := lstat(path); statErr != nil || !info.Mode().IsRegular() || time.Now().Add(delay).After(deadline) {
			return result, err
		}
		pause := time.NewTimer(delay)
		select {
		case <-leaseWaitDone(ctx):
			pause.Stop()
			return result, &leaseWaitCut{cause: ctx.Err()}
		case <-pause.C:
		}
		if delay *= 2; delay > leaseWait.longest {
			delay = leaseWait.longest
		}
	}
}`
const leaseWaitValues = "struct{ ceiling, first, longest time.Duration }{60 * time.Second, time.Millisecond, 100 * time.Millisecond}"

// leaseWaitLock is lock_unix.go's openLockFile as gofmt prints it (G1): its
// never-waiting flags and the one open, through waitOutLease, nothing else.
const leaseWaitLock = `func openLockFile(ctx context.Context, path string, create bool) (*os.File, error) {
	flags := syscall.O_RDWR | syscall.O_CLOEXEC | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if create {
		flags |= syscall.O_CREAT
	}
	fd, err := waitOutLease(ctx, path, os.Lstat, func() (int, error) { return syscall.Open(path, flags, 0o600) })
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err := validateLockFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}`

func leaseWaitPrint(fset *token.FileSet, node any) string {
	var printed strings.Builder
	_ = format.Node(&printed, fset, node)
	return printed.String()
}

// leaseWaitLiteral prints an opener, a function literal as its type and its one
// return (types.ExprString prints only a literal's type).
func leaseWaitLiteral(opener ast.Expr) string {
	if literal, ok := opener.(*ast.FuncLit); ok {
		return types.ExprString(literal.Type) + " { " + writerOneReturn(literal.Body) + " }"
	}
	return types.ExprString(opener)
}

// leaseWaitThrough: open is the one return of the function literal passed to a
// waitOutLease call among calls, with function's own context (nothing else),
// open's path and its namespace's Lstat.
func leaseWaitThrough(function *ast.FuncDecl, calls []*ast.CallExpr, open *ast.CallExpr) bool {
	lstat, selector := "os.Lstat", open.Fun.(*ast.SelectorExpr)
	if selector.Sel.Name == "OpenFile" && types.ExprString(selector.X) != "os" {
		lstat = types.ExprString(selector.X) + ".Lstat"
	}
	return len(open.Args) > 0 && slices.ContainsFunc(calls, func(wait *ast.CallExpr) bool {
		if len(wait.Args) != 4 || types.ExprString(wait.Fun) != "waitOutLease" || !leaseWaitOwnContext(function, wait.Args[0]) ||
			types.ExprString(wait.Args[1]) != types.ExprString(open.Args[0]) || types.ExprString(wait.Args[2]) != lstat {
			return false
		}
		literal, ok := wait.Args[3].(*ast.FuncLit)
		return ok && literal.Pos() < open.Pos() && open.End() < literal.End() && writerOneReturn(literal.Body) == "return "+types.ExprString(open)
	})
}

// leaseWaitBeneath: open, privateBeneathOpen(t.recovery, X, t.want, label), is
// the one return of the second function literal passed to a waitOutLease call
// among calls, with function's own context and label, whose first function
// literal's one return is privateBeneathLstat(t.recovery, X, t.want): the
// walk's no-follow stat of the same name and identity.
func leaseWaitBeneath(function *ast.FuncDecl, calls []*ast.CallExpr, open *ast.CallExpr) bool {
	if len(open.Args) != 4 || types.ExprString(open.Args[0]) != "t.recovery" || types.ExprString(open.Args[2]) != "t.want" {
		return false
	}
	return slices.ContainsFunc(calls, func(wait *ast.CallExpr) bool {
		if len(wait.Args) != 4 || types.ExprString(wait.Fun) != "waitOutLease" || !leaseWaitOwnContext(function, wait.Args[0]) ||
			types.ExprString(wait.Args[1]) != types.ExprString(open.Args[3]) {
			return false
		}
		lstat, isLstat := wait.Args[2].(*ast.FuncLit)
		opener, isOpener := wait.Args[3].(*ast.FuncLit)
		return isLstat && isOpener && opener.Pos() < open.Pos() && open.End() < opener.End() && writerOneReturn(opener.Body) == "return "+types.ExprString(open) &&
			writerOneReturn(lstat.Body) == "return privateBeneathLstat(t.recovery, "+types.ExprString(open.Args[1])+", t.want)"
	})
}

// leaseWaitOwnContext: argument is the identifier the parser resolved to a
// context.Context parameter of function itself.
func leaseWaitOwnContext(function *ast.FuncDecl, argument ast.Expr) bool {
	identifier, ok := argument.(*ast.Ident)
	for _, field := range function.Type.Params.List {
		for _, name := range field.Names {
			if ok && identifier.Obj != nil && identifier.Obj == name.Obj && types.ExprString(field.Type) == "context.Context" {
				return true
			}
		}
	}
	return false
}

// leaseWaitOpeners are the declarations that take the operation's context first
// (LC-LEASE-2A, 2B, 2C1, 2C2, 2D R5, 2D2 and 2D3; 2D's seam), in the package reference contract's notation.
var leaseWaitOpeners = slices.Concat(leaseWaitServiceOpeners, []string{"waitOutLease", "openPrivateReader", "openPrivateWriter", "openPostgresReader", "openPlainReader", "openLockFile",
	"(*Cell).openCheckpointSource", "(*Cell).repairOwnedJournal", "(*Cell).syncCheckpointJournalPrefix", "openCheckpointJournalFile", "openRegularBy", "readRegular", "openRegular", "openRegularWriter", "openServiceRecord", "checkpointComplete",
	"readMaintenanceFenceJSON", "(*Cell).readMaintenanceFence", "acquireLock", "(*Cell).readJournal", "(*Cell).journal", "(*Cell).journalCause",
	"(*Cell).HoldUpdate", "(*Cell).HoldUpdateForStart", "(*Cell).holdUpdate",
	"(*Cell).WithCommandUpdate", "(*Cell).WithStartingUpdate", "(*Cell).withUpdateStore", "(*updateCommandScope).checkCommandScope", "(*updateCommandScope).withCommandRead",
	"(*Cell).readUpdateOpening", "(*updateCommandScope).normalizeCommandOpening", "(*updateCommandScope).settleCommandOpening",
	"(*updateCommandScope).readCommandPhysical", "(*updateCommandScope).observeCommandPhysical", "(*updateCommandScope).readClosedUpdateDirection", "(*updateDisposalSession).readUpdatePhysicalTerminal",
	"(*updateCommandScope).settleCommandUpdate", "(*updateCommandScope).finishCommandUpdate",
	"(*updateCommandScope).forwardCommandUpdate", "(*updateCommandScope).finishCommandForward", "(*updateCommandScope).departCommandPostgres", "(*updateCommandScope).readCommandSelection",
	"(*updateCommandScope).proveCommandCandidate", "(*updateCommandScope).checkCommandSwitchSource", "(*updateCommandScope).appendCommandSwitchCommit", "(*updateCommandScope).permitCommandSwitchRelease",
	"(*updateCommandScope).readCommandForwardRoom", "(*updateCommandScope).releaseCommandForwardRoom", "(updateStore).readUpdateForwardBudgetRoom", "(updateStore).inspectUpdateReserve",
	"(*updateCommandScope).readCommandSwitch", "(updateStore).readCommandSwitchPreparation", "(updateStore).selectCommandSwitch",
	"(*Cell).ReadUpdateStatus", "(*Cell).readUpdateStatusOnce", "(*Cell).readUpdateStatusRecords", "(*Cell).updateStatusServer", "(*updateCommandScope).readCommandFinal",
	"(*updateDisposalSession).readUpdatePhysicalData", "(*updateDisposalSession).readUpdatePhysicalLayout", "(*updateDisposalSession).readUpdatePhysicalCandidate",
	"(*updateDisposalSession).readUpdatePhysicalSQL", "(*updateDisposalSession).readUpdatePhysicalSettings", "(*updateDisposalSession).readUpdatePhysicalReference",
	"(*updateDisposalSession).readUpdatePhysicalNames",
	"(updateStore).readUpdatePhysicalReserve",
	"(*updateCommandScope).decideCommandAbort", "(*updateCommandScope).backOutCommandAbort", "(*updateCommandScope).releaseCommandAbort", "(*updateCommandScope).withCommandAbortStep",
	"(*startingUpdateHold).RevalidateInstallation", "(*startingUpdateHold).RevalidateHostSession",
	"(*updateCommandScope).readCommandPrefix", "(*updateCommandScope).readCommandClaims", "(*updateCommandScope).readCommandVolume", "(*updateCommandScope).readCommandTargetVersions", "(*updateCommandScope).useCommandTarget",
	"(*updateCommandScope).readUpdateSource",
	"(*updateCommandScope).reapCommandPreparations",
	"(*updateCommandScope).readCommandRoom", "(*updateCommandScope).estimateCommandPreparation",
	"(*updateCommandScope).prepareCommandUpdate", "(*updateCommandScope).openCommandUpdate", "(*updateCommandScope).withCommandEffect", "(*updateCommandScope).answerCommandEffect",
	"(*updateCommandScope).appendCommandEvent", "(*updateCommandScope).beginCommandUpdate", "(*updateCommandScope).quiesceCommandUpdate",
	"(*updateCommandScope).writeCommandStageClaim", "(*updateCommandScope).issueCommandStageTicket", "(*updateCommandScope).settleCommandStageTicket",
	"(*updateCommandScope).sweepCommandStageRecord", "(*updateCommandScope).consumeCommandStageClaim", "(*updateCommandScope).advanceCommandStageTicket", "(*updateCommandScope).admitUpdateCold", "(*updateCommandScope).readUpdateServiceArtifacts",
	"(*updateCommandScope).startCommandCopy", "(*updateCommandScope).checkCommandCopyRoom", "(*updateCommandScope).copyCommandCold", "(*updateCommandScope).checkCommandStageRoom", "(*updateCommandScope).checkCommandRoom", "(*updateCommandScope).readCommandCopyEvent",
	"(*updateCommandScope).checkCommandSweptRoom", "(*updateCommandScope).finishCommandCopy", "(*updateCommandScope).checkCommandMigrationRoom", "(*updateCommandScope).recheckCommandSource",
	"(*updateCommandScope).measureCommandTarget", "(*updateCommandScope).startCommandCandidate", "(*updateCommandScope).migrateCommandCandidate", "(*updateCommandScope).readCommandMigrationCopy",
	"(*updateCommandScope).admitCommandCold", "(*updateCommandScope).recheckCommandCold",
	"(*updateCommandScope).readUpdateRecoverySource",
	"(*updateCommandScope).measureUpdateBudget", "measureUpdateBudgetVolume", "measureUpdateCapacityTree", "walkUpdateCapacityTree", "measureUpdateCopy",
	"(*updateCommandScope).approveUpdateBudget", "(*updateCommandScope).measureUpdateBudgetWith",
	"(*updateCommandScope).checkUpdateWorkRoom", "(updateStore).readUpdateBudgetRoom", "(updateStore).readUpdateSettlementRoom",
	"(*Cell).readUpdateStableOwner", "(*Cell).loadUpdateStableOwner", "openUpdateOwnerRecord", "(*Cell).matchesUpdatePreparation",
	"newUpdateStore", "(updateStore).checkUpdateStore", "(updateStore).checkReadUpdateStore", "readUpdateStoreBytes", "readUpdateStoreFile", "readUpdateStoreFileLimited", "(updateStore).canInitializeUpdateCounter", "(*updateStore).spendUpdateGeneration",
	"(updateStore).withUpdateLandingNames", "(updateStore).publishUpdateLandingRecord", "(updateStore).updateLandingReference", "clearUpdateReferenceTemps",
	updateLandStepOwner, "(updateStore).landUpdateData",
	"digestUpdateLandTree", "walkUpdateTree", "readUpdateLandOldControl", "(updateLanding).recheckUpdateLandTrees",
	"(updateStore).publishUpdateManifest", "(updateStore).publishUpdateReference", "(updateStore).readUpdateLandingNames",
	"(updateStore).writeUpdateStoreRecord", "(updateStore).ensureUpdateStoreRecord", "(updateStore).readUpdatePreparationSet", "(updateStore).observeUpdatePreparation", "(*updateStore).publishUpdatePreparation",
	"(updateStore).prepareUpdateMoveTicket", "(updateStore).prepareUpdateMoveTicketAt", "(updateStore).proveUpdateTicket", "(updateStore).proveUpdateTicketData",
	"(updateStore).checkExistingUpdateMoveTicket", "(updateStore).readUpdateTicketProgress", "(updateStore).readUpdateTargetVersions", "(updateStore).measureTargetVersions",
	"(updateStore).readPhysicalUpdateMoveTicket", "(updateStore).readUpdatePostgresStopState",
	"(updateStore).settleUpdateCustody", "(*updateCopySession).settleUpdateCopyCustody",
	"(updateStore).withUpdateTargetPostgres",
	"(*Cell).verifyUpdateTicketCold",
	"(updateStore).decideUpdateAbort", "(updateStore).settleUpdateAbortFacts",
	updateBackOutOwner, updateAbortReserveOwner,
	"(updateStore).recordUpdateAbort", "(updateStore).readUpdateDisposalProgress", "(updateStore).readUpdateDisposalRecords", "(updateStore).writeUpdateDisposalRecord", "(updateStore).syncUpdateDisposalRecord", "(updateStore).saveUpdatePrivateRecord", "readUpdateDisposalRecord",
	"(updateStore).checkUpdateSQLRecord", "(updateStore).readUpdateSQL", "(updateStore).publishUpdateSQL", "(updateStore).useUpdateSQL",
	"(updateStore).readUpdateFinalSQL",
	"observeUpdateSQL", "verifyUpdateSQLCatalog", "(updateStore).recordUpdateSQL", "(updateStore).updateSQLVersions", "(updateStore).checkUpdateSQLShutdown",
	"(*Cell).readUpdateLog", "(*Cell).observeUpdateLog", "(*Cell).observeUpdateLogCleanup", "(*Cell).settleUpdateLog", "(*Cell).closeUpdateLog", "(*Cell).changeUpdateLog", "(*updateStore).openUpdateLog",
	"openUpdateColdReader", "readUpdateColdRecord", "walkUpdateColdPG", "(*Cell).observeUpdateStopped", "(*Cell).observeUpdateStoppedProcesses", "(*Cell).observeUpdateService",
	"(updateColdSource).checkUpdateColdHolds", "(updateStore).checkUpdateMaintenancePreparation", "(updateStore).publishUpdateMaintenance", "(updateStore).acknowledgeUpdateMaintenance",
	"(updateStore).settleUpdateStoreRecord",
	"(*Cell).readUpdateColdPG", "(*Cell).readUpdateColdPGWithStat", "(updateColdPG).syncUpdateColdPG", "(updateColdSource).observeUpdateCold",
	"(updateColdSource).observeUpdateColdWithPrior", "(updateColdSource).observeUpdateDisposalSource", "(updateStore).withUpdateDisposal",
	"(*Cell).readUpdatePGControl", "(*Cell).readUpdateColdPGTree", "(updateColdWitness).measureUpdatePGSource",
	"(updateColdObservation).syncUpdateCold", "(updateColdObservation).recheckUpdateCold", "(updateColdWitness).checkUpdateColdAfterCopy", "(updateColdWitness).checkUpdateColdBeforeActivation",
	"(updateColdSource).updateColdFenceMatches", "(updateColdSource).observeUpdateColdData", "(updateStore).rebuildUpdateCopyPlan", "(updateStore).checkUpdateColdBeforeSwitch",
	"(updateColdObservation).proveUpdateBarrier", "(updateColdObservation).syncUpdateColdWith", "(updateColdSource).admitUpdateSource", "(*Cell).readUpdateBarrierBoot",
	"(updateColdWitness).readUpdateAdmissionPG", "(updateStore).readUpdateAdmissionService", "readUpdateAdmissionDescriptor",
	"(*Cell).observeUpdateProgress", "(*Cell).observeUpdateProgressPrefix", "(*Cell).settleUpdateProgress", "(updateStore).appendUpdateProgress", "readUpdateProgressRecord", "(*Cell).updateProgressFenceAllows", "readUpdateTerminal",
	"(updateStore).continueUpdateProgress", "(updateStore).readUpdateEventStart", "(updateStore).readUpdateEventSelection", "(updateStore).readUpdateEventLanding", "(updateStore).updateEventHeld",
	"readUpdateStageNames", "(updateStore).readUpdateStageClaims", "(updateStore).readUpdateStageMembers", "(updateStore).readUpdateStageTickets", "(updateStore).readUpdateStageTemporary", "(updateStore).ensureUpdateStageDir",
	"(updateStore).readUpdateEvidence", "(*Cell).observeUpdateEvidence", "(*Cell).collectUpdateEvidence", "(*Cell).joinUpdateEvidence",
	"(*Cell).readUpdateEvidenceScope", "(*Cell).readUpdateIdleEvidence",
	"(updateStore).writeUpdateStageClaim", "(updateStore).writeUpdateStageTicket", "(updateStore).advanceUpdateStageTicket",
	"(updateStore).updateStageWriteView", "(updateStore).removeUpdateStageRecord", "(updateStore).consumeUpdateStageClaim", "(updateStore).advanceUpdateStageRecords",
	"(updateStore).sweepUpdateStageTemporary",
	"(updateStore).settleUpdateStageOpener", "(updateStore).settleUpdateStageTicket",
	"(updateInstallationHold).RevalidateInstallation",
	"(updateStore).readUpdateReference", "(updateStore).currentUpdateReference", "(updateStore).readUpdateReapInventory", "(updateStore).readUpdateReapFolder", "(updateStore).reapUpdatePreparations", "(updateStore).removeUpdateReapMember", "(updateStore).removeUpdateCounterPending", "(updateStore).syncUpdateReapDirectory", "readUpdateHistoryNames",
	"(updateStore).withUpdateOperation", "(updateStore).withUpdateReserve", "(updateStore).useUpdateReserve", "(updateStore).createUpdateReserve", "(updateStore).readUpdateReserve", "(updateStore).shrinkUpdateReserve", "(updateStore).releaseUpdateReserve", "(updateStore).disposeUpdateReserve",
	"(updateStore).clearUpdateReserve", "(*updateReserveSession).observeReserve", "(*updateReserveSession).pinReserveFile", "(*updateReserveSession).reserveEffect", "(*updateReserveSession).removeReserveFile", "(*updateReserveSession).syncReserveWorking",
	"planUpdateCopy", "(updateStore).withUpdateCopy", "(updateStore).withUpdateCopyReader", "(updateStore).copyUpdateCold", "(updateStore).readUpdateCopy", "(*updateCopySession).admitCopyEffects",
	"(updateStore).publishUpdateCopyWitness", "(updateStore).verifyUpdateCopyBytes", "(updateStore).verifyUpdateSourceBytes", "(updateStore).verifyWitnessedBytes",
	"(*Cell).checkUpdateDerived", "(*Cell).readUpdateDerivedIntent", "(updateStore).writeUpdateDerived", "(updateStore).advanceUpdateTerminal",
	"observeUpdatePermit", "readUpdatePermit", "readUpdatePermits", "(updateStore).beginUpdatePermit", "(updateStore).reapUpdatePermit", "(updateStore).checkUpdatePermitScope", "(updateStore).writeUpdatePermit", "updateProcessHolds", "runUpdateProcessHelper",
	"(updateStore).readUpdateAttempts", "(updateStore).readUpdateAttemptsWith", "(updateStore).checkUpdateAttemptPreparation", "(updateStore).observeUpdateAttempts",
	updatePrivatePGOriginOwner, updateMigrationAttemptOwner, "(updateStore).checkHeldUpdateProgress", "(updateStore).checkUpdateMigrationStart",
	updateHealthOwner, updateHealthExchangeOwner, updateHealthBindingOwner, updateHealthProgressOwner, "(updateStore).appendHeldUpdateEvent", "(updateStore).checkHeldUpdatePrefix", "checkUpdateHealthEndpoint",
	"(updateLaunchedProcess).sendUpdateProofGrant", "(updateLaunchedProcess).checkUpdateProofEndpoint",
	updateMigrationSender, updateMigrationReceiver,
	"(updateStore).runUpdateMigration", "(updateStore).proveUpdateMigrationDeparture", "(updateLaunchedProcess).waitUpdateNaturalExit",
	"(updateStore).waitUpdateMigrationSessions", "pollUpdateMigrationSessions",
	"launchUpdateProcess", "observeUpdateProcess", "(updateStore).runUpdatePostgres", "(updateStore).prepareUpdatePGProfile", "(updateStore).checkUpdatePGCopy", "(updateStore).waitUpdatePG", "connectUpdatePG", "withUpdatePGSession", "dialUpdatePG",
	"(updateStore).withUpdateProofAdmin", "(updateStore).createUpdateProofRole", "(updateStore).removeUpdateProofRole", "removeUpdateProofSQL", "validateUpdateProofRights", "updateProofBool",
	"(updateStore).proveUpdateRestrictedExit", "(updateStore).proveUpdateExit", "(updateStore).observeUpdateMigrationExit", "(updateStore).proveUpdateDeparture", "(updateStore).proveUpdateExitWithMode",
	"(updateStore).proveUpdateExitStage", "(updateStore).observeUpdateExitAttempt", "(updateStore).stopUpdateExitProcess", "(*processSurvey).runUpdatePass",
	"(*processSurvey).look",
	"(updateStore).checkUpdatePGDeparture", "(updatePGDeparture).recheckUpdatePGDeparture",
	"(updateStore).withUpdateForwardPG", "(updateStore).recoverUpdateForwardPG", "(updateStore).readUpdateForwardPassword", "(updateStore).recoverUpdatePostgres",
	"(updateStore).persistUpdateForwardSQL", "(updateStore).updatePrivatePGLaunchedHere",
	"(updatePGDeparture).readUpdatePGDeparture", "(updatePGDeparture).readUpdatePGDepartureProgress", "(updatePGDeparture).updatePGDepartureHeld",
	"(updateStore).departUpdatePostgres", "(updatePGDeparture).readUpdatePGDepartureAttempts", "(updatePGDeparture).readUpdatePGDepartureFinal", "(updatePGDeparture).finishUpdatePGDeparture", updatePrivatePGOriginOwner,
	"(updateStore).stopUpdatePostgres", "(updateStore).hardAbortUpdatePostgres", "(updateStore).finishUpdatePGStop", "(updateStore).readStoppedUpdatePostgres", "(updateStore).reapUpdatePGStopEntries",
	"(updateStore).removeUpdatePGSettings", "removeUpdatePGProfile",
	"(*Cell).step", "(*Cell).begin", "(*Cell).syncLifecycleJournalPrefix", "(*Cell).finish", "(*Cell).discardJournalTail", "(*Cell).finishRemoval", "(*Cell).finishRetainedRemoval",
	"(*Cell).postmaster", "(*Cell).observePostmaster", "(*Cell).maintenanceFenceAllows", "(*Cell).OrdinaryWriterAdvice", "(*Cell).updateLineAllows", "(*Cell).settleUpdateJournalClosure", "(*Cell).refuseBeforeLockNames", "(*Cell).password", "(*Cell).logFile", "(*Cell).childEnvironment", "(*Cell).RemovalAllows", "(*Cell).RemovalBegun", "(*Cell).readUpdateMark",
	"(*Cell).prepareComponentPorts", "(*Cell).prepareComponentPortsFor", "(*Cell).credentialPassword", "(*Cell).validatePrincipalPasswords", "(*Cell).makePrincipalPasswords",
	"(*Cell).principalDSN", "(*Cell).maintenanceDSN", "(*Cell).lastValueFreeDiagnostic", "(*Cell).admitReinstall", "(*Cell).reinstallAvailable", "(*Cell).finishReinstall",
	"(*Cell).checkpointOps", "(*Cell).checkpointSummaries", "(*Cell).checkpointCustody", "(*Cell).checkpointRoom", "(*Cell).closeCheckpointFailure", "(*Cell).closeCheckpointLeftover", "(*Cell).listCheckpoints",
	"(*Cell).openCheckpointEntry", "(*Cell).admitDeleteCheckpoint", "openPrincipalCredentialFile", "(*checkpointTree).open", "(*checkpointTree).witness",
	"readJSON", "readManifest", "readManifestBy", "readServiceRecordJSON", "readManifestJSON", "openAdmissionRecord", "(*Cell).readServiceControlEndpointRecordBy", "(*Cell).serviceControlSecretBy", "(*Cell).cleanupInterruption", "(*Cell).processState", "(*Cell).processStateWithRecord", "serviceAdapterRemovalHostLock", "(*Cell).checkpointCold",
	"(*Cell).own", "(*Cell).ownExisting", "(*Cell).verifyAll", "(*Cell).recoverPostgresRecord", "drillCopyOpen", "drillCopyOpenRetry", "checkpointVerifyRead",
	"(*Cell).reserveAndCopyDrillOperation", "(*Cell).reserveDrillLocked", "(*Cell).copyReservedDrillLocked", "(*Cell).admitDrillCopy", "(*Cell).runDrillCopy",
	"(*Cell).prepareDrillStartupWithSource", "(*Cell).admitDrillLaunchLocked", "allocateDrillPort", "(*Cell).publishDrillConfig",
	"(*Cell).admitDrillProcess", "(*Cell).stageDrillConfig", "(*Cell).checkDrillProfileRecord", "drillProfileNamesMatch", "drillCopySameName", "drillReadHeldRecord",
	"(*Cell).publishDrillProcessRecord",
	"(*Cell).admitDrillTree", "(*Cell).drillSourceIntent", "(*Cell).drillMaintenanceAdmission", "(*Cell).drillSourceCold", "(*Cell).verifyClone", "(*Cell).checkCopyRecord", "drillReadStartup", "drillReadStartupFile"})

// The service entries can call only these lease-aware readers with their own context.
var leaseWaitServiceOpeners = strings.Fields(`(*Cell).serviceDescriptor (*Cell).serviceDescriptorForOwner (*Cell).readServiceDescriptor (*Cell).readServiceDescriptorForOwner
(*Cell).serviceControlSecret (*Cell).serviceStartFence (*Cell).setServiceDesiredStateLocked (*Cell).commitServiceFault (*Cell).validateTaskHost
(*Cell).readServiceControlSecret (*Cell).serveServiceControlForPlatform
(*Cell).readServiceControlEndpointRecord (*Cell).readServiceControlEndpoint (*Cell).readServiceControlEndpointWithBoot (*Cell).serviceListenerDescriptor (*Cell).completeServiceLease
(*Cell).publishServiceControlEndpoint (*Cell).publishServiceControlEndpointWithBoot (*Cell).removeOwnedServiceControlEndpoint (*Cell).removeOwnedServiceControlEndpointBy
(*Cell).validateHostExitEndpoint (*Cell).readHostExitEndpoint (*Cell).validateServiceControlEndpoint (*Cell).listenRunServiceControl (*Cell).listenServiceControl
(*Cell).removeServiceControlEndpoint (*Cell).reconcileServiceBoot (*Cell).reconcileServiceBootLocked (*Cell).reconcileStartBoot (*Cell).reconcileOldBoot (*Cell).checkOldPostmaster (*Cell).proveStopped (*Cell).bindServiceProcessBoot (*Cell).bindServiceProcessBootWithReader
serviceAdapterAdmission serviceAdapterRemovalAdmission serviceAdapterRepairAdmission serviceAdapterAdmissionForStep serviceAdapterExistingLocks (*systemdUserAdapter).ownedUnit (*systemdUserAdapter).cleanupPartial (*systemdUserAdapter).admitStartEffect
(*launchdAgentAdapter).ownedPlist (*launchdAgentAdapter).cleanupPartial
(*Cell).serviceHostExitIdentity (*Cell).validateHostExitEnvelope (*Cell).newHostExitEnvelope (*Cell).serviceHostLeaseHeld (*Cell).retainServiceExitHost (*Cell).exitServiceHostForRemoval (*Cell).setServiceDesiredStateForRemoval
(*Cell).acquireServiceLease (*Cell).acquireServiceLeaseWithBoot (*Cell).acquireServiceLeaseForPlatform
(*Cell).readServiceBinding (*Cell).AdmitServicePreparation
(*Cell).ServiceHealth (*Cell).healthPrincipal (*Cell).healthDSN (*Cell).healthStore (*Cell).serviceAPICredential (*Cell).serviceLiveTree
(*Cell).prepareSelectedHealthCredential (*Cell).verifyStartAccount (*supervisor).load (*supervisor).rememberProcesses`)

var leaseWaitServiceCalls = map[string]string{
	"removal_hold.go:(*Cell).ReconcileRemovalBoot":              "RemovalAllows acquireLock proveStopped reconcileOldBoot",
	"removal_hold.go:(*Cell).StopInterruptedInstall":            "RemovalAllows acquireLock readJournal readRegular recoverPostgresRecord",
	"removal_hold.go:(*Cell).HoldForRemoval":                    "acquireLock proveStopped",
	"removal_hold.go:(*Cell).proveStopped":                      "postmaster readJSON",
	drillProcessAdmissionFile + ":(*Cell).admitDrillProcess":    "checkDrillCopyBindings checkDrillProfileRecord drillCopyOpen drillCopySameName drillProfileBytesMatch drillSourceCold drillSourceIntent verifyClone",
	drillSequenceFile + ":(*Cell).reserveAndCopyDrillLocked":    "reserveAndCopyDrillOperation",
	drillSequenceFile + ":(*Cell).reserveAndCopyDrillOperation": "copyReservedDrillLocked reserveDrillLocked",
	drillSequenceFile + ":(*Cell).copyReservedDrillLocked":      "admitDrillCopy runDrillCopy",
	"drill_copy.go:(*drillCopyState).copyFile":                  "drillCopyOpenRetry drillCopyOpenRetry drillCopyOpenRetry drillCopySameName drillCopySameName",
	"drill_copy.go:(*Cell).runDrillCopy":                        "checkCopyRecord checkCopyRecord verifyClone",
	"drill_copy.go:(*Cell).verifyClone":                         "drillCopyOpenRetry drillCopyOpenRetry",
	"drill_copy_record.go:drillCopySameName":                    "drillCopyOpen",
	"drill_copy_record.go:(*Cell).publishDrillCopyRecord":       "drillCopyOpen drillCopySameName drillCopySameName",
	"drill_copy_admission.go:drillCopyCheckAllocation":          "drillCopyOpenRetry",
	"drill_copy_admission.go:(*Cell).admitDrillCopy":            "admitDrillTree",
	"drill_copy_admission.go:(*Cell).admitDrillTree":            "checkpointOps drillCopyOpenRetry drillCopyOpenRetry drillReadHeldRecord readManifest",
	"drill_copy_admission.go:drillCopyNamedReader":              "checkpointVerifyRead drillCopyOpen",
	"drill_copy_admission.go:drillCopyOpenRetry":                "drillCopyOpen",
	"checkpoint_verify.go:checkpointVerifyNamedReader":          "checkpointVerifyRead",
	"checkpoint_verify.go:(*Cell).verifyCheckpoint":             "checkpointVerifyRead checkpointVerifyRead",

	drillPublishFile + ":(*Cell).prepareDrillStartupLocked":       "prepareDrillStartupWithSource",
	drillPublishFile + ":(*Cell).prepareDrillStartupWithSource":   "admitDrillLaunchLocked allocateDrillPort publishDrillConfig",
	drillPublishFile + ":(*Cell).publishDrillConfig":              "checkDrillProfileRecord checkDrillProfileRecord drillCopyOpen drillProfileNamesMatch drillProfileNamesMatch stageDrillConfig stageDrillConfig stageDrillConfig",
	drillPublishFile + ":(*Cell).stageDrillConfig":                "drillCopyOpen drillCopySameName",
	drillPublishFile + ":(*Cell).checkDrillProfileRecord":         "checkCopyRecord drillReadHeldRecord",
	drillPublishFile + ":drillProfileNamesMatch":                  "drillCopySameName",
	drillCopyRecordFile + ":(*Cell).checkCopyRecord":              "drillCopySameName",
	drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked": "admitDrillTree checkCopyRecord drillReadStartup drillSourceCold drillSourceIntent verifyClone",
	drillStartupAdmissionFile + ":(*Cell).drillSourceIntent":      "drillMaintenanceAdmission serviceDescriptor",
	drillStartupAdmissionFile + ":(*Cell).drillSourceCold":        "checkpointCold",
	drillStartupAdmissionFile + ":drillReadStartup":               "drillReadStartupFile",
	drillStartupAdmissionFile + ":drillReadStartupFile":           "drillCopyOpenRetry",

	drillStartupAdmissionFile + ":(*Cell).drillMaintenanceAdmission": "maintenanceFenceAllows",

	// The dark repair has the same per-owner, exact-callee contract as the service entry points.
	"checkpoint_journal_binding_unix.go:openCheckpointJournalFile":           "waitOutLease",
	"checkpoint_journal_binding_unix.go:(*Cell).repairOwnedJournal":          "openCheckpointJournalFile",
	"checkpoint_journal_binding_unix.go:(*Cell).syncCheckpointJournalPrefix": "openCheckpointJournalFile",
	"checkpoint_journal_repair.go:(*Cell).RepairCheckpointJournal":           "acquireLock checkpointCold readManifest repairOwnedJournal",
	"lifecycle.go:(*Cell).syncLifecycleJournalPrefix":                        "syncCheckpointJournalPrefix",
	"lifecycle.go:(*Cell).begin":                                             "journal readJournal syncLifecycleJournalPrefix",
	"lifecycle.go:(*Cell).postmaster":                                        "observePostmaster",

	"update_attempts_linux.go:(updateStore).readUpdateAttempts":            "readUpdateAttemptsWith",
	"update_attempts_linux.go:(updateStore).readUpdateAttemptsWith":        "checkUpdateAttemptPreparation checkUpdateAttemptPreparation observeUpdateAttempts readUpdatePermits updateProcessHolds updateProcessHolds withUpdateOperation",
	"update_attempts_linux.go:(updateStore).checkUpdateAttemptPreparation": "readUpdatePreparationSet readUpdateStoreBytes",
	"update_attempts_linux.go:(updateStore).observeUpdateAttempts":         "look runUpdatePass runUpdatePass",
	updatePrivatePGOriginSite:                                "checkUpdateAttemptPreparation checkUpdateAttemptPreparation look readUpdatePermits updateProcessHolds updateProcessHolds withUpdateOperation",
	"process_census_linux.go:(*processSurvey).excludeFamily": "look",
	"process_census_linux.go:(*processSurvey).pass":          "look",

	updateMigrationAttemptSite: "checkHeldUpdateProgress checkUpdateMigrationStart launchUpdateProcess receiveUpdateMigrationAnswer sendUpdateMigrationGrant updateEventHeld updateEventHeld updateProcessHolds updateProcessHolds updateProcessHolds",
	updateHeldProgressSite:     "checkHeldUpdatePrefix readUpdateAttempts updatePrivatePGOrigin updateProcessHolds",
	updateMigrationAttemptFile + ":(updateStore).checkHeldUpdatePrefix": "observeUpdateProgress readUpdateEventStart updateEventHeld updateEventHeld withUpdateOperation",
	updateHeldEventSite:          "appendUpdateProgress updateEventHeld",
	updateMigrationReadSite:      "connectUpdatePG updateProcessHolds",
	updateMigrationJoinSite:      "appendHeldUpdateEvent createUpdateProofRole proveUpdateMigrationDeparture updateEventHeld updateEventHeld updateEventHeld",
	updateMigrationDepartureSite: "observeUpdateMigrationExit readUpdateAttempts runUpdateMigrationAttempt updateEventHeld updateEventHeld updateEventHeld updateEventHeld waitUpdateMigrationSessions waitUpdateNaturalExit",
	updateMigrationSessionsSite:  "pollUpdateMigrationSessions withUpdateProofAdmin",
	updateHealthSite:             "appendHeldUpdateEvent appendHeldUpdateEvent appendHeldUpdateEvent appendHeldUpdateEvent checkHeldUpdateProgress checkUpdateHealthEndpoint checkUpdateHealthEndpoint exchangeUpdateHealth exchangeUpdateHealth launchUpdateProcess launchUpdateProcess readUpdateHealthBinding recordUpdateSQL",
	updateHealthEndpointSite:     "checkUpdateProofEndpoint",
	updateHealthExchangeSite:     "sendUpdateProofGrant updateProcessHolds",
	updateHealthBindingSite:      "readUpdateHealthProgress",
	updateHealthProgressSite:     "readUpdateLog settleUpdateProgress",

	"service_adapter_admission.go:serviceAdapterAdmission":        "serviceAdapterAdmissionForStep",
	"service_adapter_admission.go:serviceAdapterRemovalAdmission": "serviceAdapterAdmissionForStep",
	"service_adapter_admission.go:serviceAdapterRepairAdmission":  "serviceAdapterAdmissionForStep",
	"service_adapter_admission.go:serviceAdapterAdmissionForStep": "own serviceAdapterExistingLocks serviceDescriptorForOwner",
	"service_adapter_admission.go:serviceAdapterExistingLocks":    "acquireLock",
	"update_hold_linux.go:(*Cell).HoldUpdate":                     "holdUpdate",
	"update_hold_linux.go:(*Cell).HoldUpdateForStart":             "holdUpdate",
	"update_hold_linux.go:(*Cell).holdUpdate":                     "acquireLock",
	"update_owner.go:(*Cell).loadUpdateStableOwner":               "openUpdateOwnerRecord openUpdateOwnerRecord readManifestBy",
	"update_owner.go:(*Cell).readUpdateStableOwner":               "loadUpdateStableOwner",
	"update_owner.go:openUpdateOwnerRecord":                       "openRegularBy",
	"update_store.go:(updateStore).checkUpdateStore":              "checkReadUpdateStore",
	"update_store.go:(updateStore).checkReadUpdateStore":          "RevalidateInstallation checkUpdateColdHolds newUpdateStore",
	"update_store.go:(updateStore).updateLandingScope":            "checkUpdateStore readMaintenanceFence readUpdateStoreBytes readUpdateStoreBytes",
	"update_store.go:(updateStore).ensureUpdateStoreRecord":       "checkUpdateStore checkUpdateStore checkUpdateStore readUpdateStoreBytes readUpdateStoreBytes writeUpdateStoreRecord",
	"update_store.go:(*updateStore).publishUpdatePreparation":     "checkUpdateStore checkUpdateStore checkUpdateStore readUpdatePreparationSet readUpdateStoreBytes",
	"update_store.go:(*updateStore).spendUpdateGeneration":        "canInitializeUpdateCounter checkUpdateStore checkUpdateStore checkUpdateStore readUpdateStoreBytes writeUpdateStoreRecord writeUpdateStoreRecord",
	"update_store.go:(updateStore).writeUpdateStoreRecord":        "checkUpdateStore readUpdateStoreBytes readUpdateStoreBytes",
	"update_store.go:newUpdateStore":                              "readUpdateStableOwner",
	"update_store.go:(updateStore).observeUpdatePreparation":      "checkUpdateStore checkUpdateStore checkUpdateStore readUpdatePreparationSet readUpdateStoreBytes readUpdateStoreFileLimited",
	"update_store.go:(updateStore).readUpdatePreparationSet":      "readUpdateStoreBytes",
	"update_store.go:(updateStore).checkUpdateSQLRecord":          "readUpdatePermit readUpdateStoreBytes readUpdateStoreBytes",
	"update_store.go:(updateStore).readUpdateSQL":                 "useUpdateSQL",
	"update_store.go:(updateStore).publishUpdateSQL":              "useUpdateSQL",
	"update_store.go:(updateStore).useUpdateSQL":                  "checkUpdateSQLRecord readUpdatePermit readUpdateSQL readUpdateStoreBytes readUpdateStoreBytes updateProcessHolds withUpdateOperation",
	"update_store.go:readUpdateStoreBytes":                        "readUpdateStoreFile",
	"update_store.go:readUpdateStoreFile":                         "readUpdateStoreFileLimited",
	"update_store.go:readUpdateStoreFileLimited":                  "openRegularBy",
	"update_log.go:(*Cell).readUpdateLog":                         "observeUpdateLog observeUpdateLogCleanup openRegular",
	"update_log.go:(*Cell).observeUpdateLog":                      "observeUpdateLogCleanup",
	"update_log.go:(*Cell).observeUpdateLogCleanup":               "cleanupInterruption",
	"update_log.go:(*Cell).settleUpdateLog":                       "changeUpdateLog",
	"update_log.go:(*Cell).closeUpdateLog":                        "changeUpdateLog",
	"update_log.go:(*Cell).changeUpdateLog":                       "checkUpdateStore observeUpdateLog observeUpdateLog openRegularWriter",
	"update_log.go:(*updateStore).openUpdateLog":                  "checkUpdateStore cleanupInterruption observeUpdateLog observeUpdateLog observeUpdateLog openRegularWriter readMaintenanceFence readUpdateStoreFile readUpdateStoreFile",
	"update_progress.go:(*Cell).observeUpdateProgress":            "observeUpdateProgressPrefix",
	"update_progress.go:(*Cell).observeUpdateProgressPrefix":      "checkUpdateDerived matchesUpdatePreparation readUpdateProgressRecord readUpdateProgressRecord readUpdateStoreBytes updateProgressFenceAllows",
	"update_progress.go:(*Cell).settleUpdateProgress":             "checkUpdateStore checkUpdateStore observeUpdateProgressPrefix observeUpdateProgressPrefix readUpdateTerminal settleUpdateLog settleUpdateLog",
	"update_progress.go:(updateStore).appendUpdateProgress":       "changeUpdateLog checkUpdateStore checkUpdateStore ensureUpdateStoreRecord ensureUpdateStoreRecord observeUpdateProgress observeUpdateProgress readUpdateLog settleUpdateLog updateProgressFenceAllows",
	"update_progress.go:(*Cell).updateProgressFenceAllows":        "readUpdateStoreBytes",
	"update_progress.go:readUpdateProgressRecord":                 "readUpdateStoreBytes",

	"update_event_linux.go:(updateStore).continueUpdateProgress":   "appendUpdateProgress observeUpdateProgress readUpdateEventLanding readUpdateEventSelection readUpdateEventStart readUpdateEventStart settleUpdateProgress updateEventHeld updateEventHeld updateEventHeld updateProgressFenceAllows withUpdateOperation",
	"update_event_linux.go:(updateStore).readUpdateEventStart":     "readUpdateLog readUpdatePreparationSet updateEventHeld updateProgressFenceAllows",
	"update_event_linux.go:(updateStore).readUpdateEventSelection": "joinUpdateEvidence readUpdateStoreBytes",
	"update_event_linux.go:(updateStore).readUpdateEventLanding":   "readUpdateLandingNames readUpdateStoreBytes readUpdateStoreBytes withUpdateLandingNames",
	"update_event_linux.go:(updateStore).updateEventHeld":          "checkUpdateStore",

	"update_claim.go:readUpdateStageNames":                        "readUpdateHistoryNames",
	"update_claim.go:(updateStore).readUpdateStageClaims":         "checkReadUpdateStore checkReadUpdateStore readUpdateStageMembers readUpdateStageNames",
	"update_claim.go:(updateStore).readUpdateStageMembers":        "readUpdateProgressRecord readUpdateStageNames readUpdateStageTemporary readUpdateStageTickets",
	"update_claim.go:(updateStore).readUpdateStageTickets":        "readUpdateProgressRecord readUpdateStageNames readUpdateStageTemporary",
	"update_evidence.go:(updateStore).readUpdateEvidence":         "collectUpdateEvidence settleUpdateProgress",
	"update_evidence.go:(*Cell).observeUpdateEvidence":            "collectUpdateEvidence observeUpdateProgress",
	"update_evidence.go:(*Cell).collectUpdateEvidence":            "joinUpdateEvidence loadUpdateStableOwner readMaintenanceFence readMaintenanceFence readUpdateEvidenceScope readUpdateIdleEvidence readUpdateLog readUpdatePreparationSet readUpdatePreparationSet readUpdateStableOwner readUpdateStoreBytes",
	"update_evidence.go:(*Cell).joinUpdateEvidence":               "currentUpdateReference readUpdateLog",
	"update_evidence.go:(*Cell).readUpdateEvidenceScope":          "readUpdateStoreFileLimited",
	"update_evidence.go:(*Cell).readUpdateIdleEvidence":           "newUpdateStore readMaintenanceFence readUpdateEvidenceScope readUpdateLog readUpdateReapInventory",
	"update_claim.go:(updateStore).readUpdateStageTemporary":      "readUpdateStoreBytes",
	"update_claim.go:(updateStore).ensureUpdateStageDir":          "checkUpdateStore checkUpdateStore",
	"update_claim.go:(updateStore).writeUpdateStageClaim":         "checkUpdateStore ensureUpdateStageDir ensureUpdateStoreRecord readUpdateStoreBytes settleUpdateStageOpener updateStageWriteView",
	"update_claim.go:(updateStore).writeUpdateStageTicket":        "ensureUpdateStageDir ensureUpdateStoreRecord settleUpdateStageOpener settleUpdateStoreRecord updateStageWriteView",
	"update_claim.go:(updateStore).settleUpdateStageOpener":       "readUpdateLog settleUpdateLog",
	"update_claim.go:(updateStore).settleUpdateStageTicket":       "settleUpdateStoreRecord updateStageWriteView",
	"update_claim.go:(updateStore).updateStageWriteView":          "readUpdateStageClaims",
	"update_claim.go:(updateStore).removeUpdateStageRecord":       "checkUpdateStore readUpdateStoreBytes",
	"update_claim.go:(updateStore).consumeUpdateStageClaim":       "checkUpdateStore checkUpdateStore removeUpdateStageRecord updateStageWriteView",
	"update_claim.go:(updateStore).sweepUpdateStageTemporary":     "readUpdateStoreBytes removeUpdateStageRecord updateStageWriteView",
	"update_claim.go:(updateStore).advanceUpdateStageTicket":      "advanceUpdateStageRecords checkUpdateStore checkUpdateStore settleUpdateStageTicket",
	"update_claim.go:(updateStore).advanceUpdateStageRecords":     "checkUpdateStore ensureUpdateStoreRecord ensureUpdateStoreRecord removeUpdateStageRecord removeUpdateStageRecord settleUpdateStoreRecord settleUpdateStoreRecord",
	"update_reference.go:(updateStore).currentUpdateReference":    "checkReadUpdateStore checkReadUpdateStore checkReadUpdateStore readUpdateLog readUpdateReapInventory readUpdateReference readUpdateStoreBytes",
	"update_reference.go:(updateStore).readUpdateReference":       "readUpdateStoreBytes",
	"update_reap.go:(updateStore).readUpdateReapFolder":           "readUpdateStoreFile readUpdateStoreFileLimited",
	"update_reap.go:(updateStore).readUpdateReapInventory":        "checkReadUpdateStore checkReadUpdateStore readUpdateHistoryNames readUpdateLog readUpdateReapFolder readUpdateReference readUpdateStageMembers readUpdateStoreFile",
	"update_reap.go:(updateStore).reapUpdatePreparations":         "canInitializeUpdateCounter checkUpdateStore readUpdateReapInventory readUpdateReapInventory removeUpdateCounterPending removeUpdateReapMember removeUpdateReapMember settleUpdateLog syncUpdateReapDirectory syncUpdateReapDirectory",
	"update_owner.go:(*Cell).matchesUpdatePreparation":            "readUpdatePreparationSet",
	"update_reap.go:(updateStore).removeUpdateCounterPending":     "checkUpdateStore readUpdateReapInventory syncUpdateReapDirectory",
	"update_reap.go:(updateStore).syncUpdateReapDirectory":        "checkUpdateStore",
	"update_reap.go:(updateStore).removeUpdateReapMember":         "checkUpdateStore readUpdateReapInventory syncUpdateReapDirectory",
	"update_permit.go:observeUpdatePermit":                        "readUpdateStoreBytes",
	"update_permit.go:readUpdatePermit":                           "observeUpdatePermit",
	"update_permit.go:readUpdatePermits":                          "observeUpdatePermit",
	"update_permit.go:(updateStore).beginUpdatePermit":            "checkUpdatePermitScope ensureUpdateStoreRecord readUpdatePermits reapUpdatePermit updateProcessHolds updateProcessHolds updateProcessHolds updateProcessHolds",
	"update_permit.go:(updateStore).checkUpdatePermitScope":       "readUpdateStoreBytes",
	"update_permit.go:(updateStore).reapUpdatePermit":             "updateProcessHolds updateProcessHolds updateProcessHolds",
	"update_permit.go:(updateStore).writeUpdatePermit":            "ensureUpdateStoreRecord readUpdatePermit",
	"update_exit_linux.go:(updateStore).proveUpdateExit":          "proveUpdateDeparture",
	"update_exit_linux.go:(updateStore).proveUpdateDeparture":     "proveUpdateExitWithMode",
	"update_exit_linux.go:(updateStore).proveUpdateExitWithMode":  "checkUpdatePermitScope proveUpdateExitStage proveUpdateExitStage readUpdatePermits updateProcessHolds",
	"update_exit_linux.go:(updateStore).proveUpdateExitStage":     "observeUpdateExitAttempt runUpdatePass updateProcessHolds",
	"update_exit_linux.go:(updateStore).observeUpdateExitAttempt": "stopUpdateExitProcess",
	"update_exit_linux.go:(updateStore).stopUpdateExitProcess":    "updateProcessHolds",
	"update_helper_entry_linux.go:DispatchUpdateProcessHelper":    "runUpdateProcessHelper",
	"update_process_linux.go:launchUpdateProcess":                 "beginUpdatePermit observeUpdateProcess updateProcessHolds updateProcessHolds updateProcessHolds updateProcessHolds updateProcessHolds updateProcessHolds writeUpdatePermit writeUpdatePermit",
	"update_process_linux.go:runUpdateProcessHelper":              "readUpdatePermit readUpdatePermit",
	"update_process_linux.go:updateProcessHolds":                  "checkUpdateStore",
	"service_systemd_adapter.go:(*systemdUserAdapter).Inspect":    "ownedUnit",
	"service_systemd_adapter.go:(*systemdUserAdapter).Apply":      "admitStartEffect admitStartEffect admitStartEffect admitStartEffect admitStartEffect admitStartEffect cleanupPartial maintenanceFenceAllows ownedUnit serviceAdapterAdmission updateLineAllows",
	"service_systemd_adapter.go:(*systemdUserAdapter).Remove":     "RemovalAllows exitServiceHostForRemoval ownedUnit serviceAdapterRemovalAdmission serviceAdapterRemovalHostLock",
	"service_systemd_adapter.go:(*systemdUserAdapter).ownedUnit":  "openPlainReader",
	"service_launchd.go:(*launchdAgentAdapter).Inspect":           "ownedPlist",
	"service_launchd.go:(*launchdAgentAdapter).Apply":             "cleanupPartial maintenanceFenceAllows ownedPlist ownedPlist serviceAdapterAdmission",
	"service_launchd.go:(*launchdAgentAdapter).Remove":            "exitServiceHostForRemoval maintenanceFenceAllows ownedPlist serviceAdapterRemovalAdmission serviceAdapterRemovalHostLock",
	"service_launchd.go:(*launchdAgentAdapter).ownedPlist":        "openPlainReader",

	"update_exit_linux.go:(updateStore).proveUpdateRestrictedExit":               "proveUpdateDeparture",
	"update_pgdepart_linux.go:(updateStore).checkUpdatePGDeparture":              "readUpdatePGDeparture readUpdatePGDeparture syncUpdateDisposalRecord withUpdateOperation",
	"update_pgdepart_linux.go:(updatePGDeparture).recheckUpdatePGDeparture":      "readUpdatePGDeparture withUpdateOperation",
	"update_pgdepart_linux.go:(updatePGDeparture).readUpdatePGDeparture":         "readUpdateDisposalRecords readUpdatePGDepartureProgress readUpdatePermits updatePGDepartureHeld",
	"update_pgdepart_linux.go:(updatePGDeparture).readUpdatePGDepartureProgress": "observeUpdateProgress readUpdateLog readUpdatePreparationSet readUpdateStoreBytes updatePGDepartureHeld",
	"update_pgdepart_linux.go:(updatePGDeparture).updatePGDepartureHeld":         "updateProcessHolds",
	updatePGDepartureFile + ":(updateStore).departUpdatePostgres":                "checkUpdatePGDeparture finishUpdatePGDeparture hardAbortUpdatePostgres proveUpdateRestrictedExit readUpdatePGDepartureAttempts readUpdatePGDepartureAttempts readUpdatePGDepartureAttempts stopUpdatePostgres stopUpdatePostgres",
	updatePGDepartureFile + ":" + updatePGDepartureFinal:                         "checkUpdateSQLShutdown readUpdatePGDepartureFinal recheckUpdatePGDeparture updatePGDepartureHeld updatePrivatePGOrigin",
	updatePGDepartureFile + ":(updatePGDeparture).readUpdatePGDepartureAttempts": "readUpdateAttempts recheckUpdatePGDeparture updatePGDepartureHeld",
	updatePGDepartureFile + ":(updatePGDeparture).readUpdatePGDepartureFinal":    "readUpdateFinalSQL updatePGDepartureHeld",
	updatePGDepartureFile + ":(updatePGDeparture).finishUpdatePGDeparture":       "readUpdatePGDepartureFinal readUpdatePermits recheckUpdatePGDeparture updatePGDepartureHeld updatePGDepartureHeld",

	"update_exit_linux.go:(updateStore).observeUpdateMigrationExit": "proveUpdateExitWithMode",

	"update_manifest_linux.go:updateManifestBytes":                      "readManifestBy",
	"update_manifest_linux.go:(updateStore).withUpdateLandingNames":     "readUpdateLandOldControl readUpdateStoreBytes",
	"update_manifest_linux.go:(updateStore).publishUpdateManifest":      "publishUpdateLandingRecord readManifest readUpdateStoreBytes withUpdateLandingNames",
	"update_manifest_linux.go:(updateStore).publishUpdateLandingRecord": "openUpdateOwnerRecord",
	"update_reference.go:(updateStore).updateLandingReference":          "currentUpdateReference",
	"update_land_linux.go:walkUpdateTree":                               "walkUpdateTree",
	"update_cold_linux.go:walkUpdateColdPG":                             "openUpdateColdReader walkUpdateTree",
	"update_land_linux.go:digestUpdateLandTree":                         "walkUpdateTree",
	"update_land_linux.go:(updateLanding).observeUpdateLand":            "readUpdateLandOldControl",
	"update_land_linux.go:(updateLanding).recheckUpdateLandTrees":       "readUpdateLandOldControl",
	"update_land_linux.go:(updateLanding).finishUpdateLanding":          "recheckUpdateLandTrees recheckUpdateLandTrees",
	"update_reference.go:(updateStore).readUpdateLandingNames":          "updateLandingReference withUpdateLandingNames",
	"update_reference.go:(updateStore).publishUpdateReference":          "clearUpdateReferenceTemps publishUpdateLandingRecord readUpdateStoreBytes updateLandingReference updateLandingReference updateLandingReference withUpdateLandingNames",

	leaseWaitLandStepSite: "digestUpdateLandTree landUpdateData prepareUpdateMoveTicketAt publishUpdateManifest publishUpdateReference readUpdateMark readUpdateStoreBytes readUpdateTicketProgress updateLandingReference withUpdateOperation",

	"update_cold_linux.go:(*Cell).observeUpdateStopped":                "observeUpdateService observeUpdateStoppedProcesses",
	"update_cold_linux.go:(*Cell).observeUpdateStoppedProcesses":       "readUpdateColdRecord readUpdateColdRecord",
	"update_cold_linux.go:(updateColdSource).observeUpdateColdData":    "checkUpdateColdHolds observeUpdateService observeUpdateStoppedProcesses readUpdateColdPG readUpdateColdPGTree",
	"update_cold_linux.go:(updateColdSource).updateColdFenceMatches":   "readUpdateColdRecord",
	"update_pgstop_linux.go:(updateStore).stopUpdatePostgres":          "finishUpdatePGStop proveUpdateExit",
	"update_pgstop_linux.go:(updateStore).hardAbortUpdatePostgres":     "finishUpdatePGStop proveUpdateDeparture",
	"update_pgstop_linux.go:(updateStore).finishUpdatePGStop":          "readStoppedUpdatePostgres updateProcessHolds",
	"update_pgstop_linux.go:(updateStore).readStoppedUpdatePostgres":   "readUpdatePostgresStopState reapUpdatePGStopEntries reapUpdatePGStopEntries",
	"update_pgstop_linux.go:(updateStore).readUpdatePostgresStopState": "readUpdatePGControl updateProcessHolds withUpdateTargetPostgres",
	"update_pgstop_linux.go:(updateStore).reapUpdatePGStopEntries":     "updateProcessHolds updateProcessHolds",
	"update_postgres_linux.go:(updateStore).removeUpdatePGSettings":    "removeUpdatePGProfile updateProcessHolds withUpdateOperation",
	"update_postgres_linux.go:removeUpdatePGProfile":                   "readUpdateStoreFileLimited",

	"checkpoint.go:(*Cell).checkpointCustody":                         "password validatePrincipalPasswords",
	"checkpoint.go:(*Cell).checkpointRoom":                            "listCheckpoints",
	"update_cold_linux.go:(updateColdSource).admitUpdateSource":       "checkpointCustody checkpointRoom listCheckpoints openRegularBy",
	"update_cold_linux.go:(updateColdObservation).syncUpdateColdWith": "admitUpdateSource planUpdateCopy proveUpdateBarrier recheckUpdateCold syncUpdateColdPG",
	"update_cold_linux.go:(updateStore).rebuildUpdateCopyPlan":        "checkUpdateStore observeUpdateColdWithPrior planUpdateCopy recheckUpdateCold withUpdateOperation",
	"update_cold_linux.go:(updateStore).checkUpdateColdBeforeSwitch":  "checkUpdateStore observeUpdateColdData observeUpdateService readUpdatePreparationSet updateColdFenceMatches withUpdateOperation",
	"update_copy_linux.go:planUpdateCopy":                             "openUpdateColdReader readManifestBy walkUpdateColdPG",
	"update_copy_linux.go:(updateStore).withUpdateCopy":               "withUpdateCopyReader",
	"update_copy_linux.go:(updateStore).withUpdateCopyReader":         "withUpdateOperation",
	"update_copy_linux.go:(updateStore).copyUpdateCold":               "admitCopyEffects readUpdateReserve withUpdateCopy",
	"update_copy_linux.go:(updateStore).readUpdateCopy":               "withUpdateCopy",
	"update_copy_linux.go:(*updateCopySession).admitCopyEffects":      "readUpdateLog",
	"update_copy_linux.go:(*updateCopySession).checkCopyHolds":        "checkUpdateColdHolds checkUpdateStore readUpdateColdRecord",
	"update_copy_linux.go:(*updateCopySession).giveBack":              "shrinkUpdateReserve",
	"update_copy_linux.go:(*updateCopySession).verifySource":          "checkUpdateColdAfterCopy",
	"update_witness_linux.go:(updateStore).publishUpdateCopyWitness":  "admitCopyEffects checkUpdateColdAfterCopy readUpdateColdPG readUpdatePreparationSet withUpdateCopyReader",
	"update_witness_linux.go:(updateStore).verifyUpdateCopyBytes":     "verifyWitnessedBytes",
	"update_witness_linux.go:(updateStore).verifyUpdateSourceBytes":   "verifyWitnessedBytes",
	"update_witness_linux.go:(updateStore).verifyWitnessedBytes":      "withUpdateCopyReader",
	"update_reserve_linux.go:(*updateReserveSession).observeReserve":  "pinReserveFile pinReserveFile",
	"update_reserve_linux.go:(*updateReserveSession).pinReserveFile":  "reserveEffect",
	"update_reserve_linux.go:(updateStore).useUpdateReserve":          "checkUpdateStore observeReserve readUpdatePreparationSet reserveEffect reserveEffect",
	"update_reserve_linux.go:(updateStore).withUpdateReserve":         "useUpdateReserve withUpdateOperation",
	"update_reserve_linux.go:(updateStore).inspectUpdateReserve":      "withUpdateReserve",
	"update_store.go:(updateStore).withUpdateOperation":               "checkUpdateStore",
	"update_cold_linux.go:(*Cell).readUpdateColdPGTree":               "readUpdatePGControl walkUpdateColdPG",
	"update_cold_linux.go:(updateColdWitness).measureUpdatePGSource":  "checkUpdateColdHolds checkUpdateColdHolds readUpdateColdPGTree",
	"update_postgres_linux.go:(updateStore).startUpdatePostgres":      "runUpdatePostgres",
	"update_postgres_linux.go:(updateStore).recoverUpdatePostgres":    "runUpdatePostgres",
	"update_postgres_linux.go:(updateStore).runUpdatePostgres":        "checkUpdatePGCopy checkUpdatePGCopy checkUpdatePermitScope launchUpdateProcess prepareUpdatePGProfile updateProcessHolds waitUpdatePG",
	"update_postgres_linux.go:(updateStore).prepareUpdatePGProfile":   "ensureUpdateStoreRecord readUpdateStoreBytes readUpdateStoreBytes updateProcessHolds updateProcessHolds updateProcessHolds",
	"update_postgres_linux.go:(updateStore).checkUpdatePGCopy":        "readUpdatePGControl readUpdatePermits readUpdateStoreBytes readUpdateStoreBytes readUpdateStoreBytes walkUpdateColdPG withUpdateTargetPostgres",
	"update_postgres_linux.go:(updateStore).waitUpdatePG":             "connectUpdatePG readUpdateStoreBytes readUpdateStoreBytes updateProcessHolds updateProcessHolds",
	"update_postgres_linux.go:connectUpdatePG":                        "withUpdatePGSession",
	"update_postgres_linux.go:withUpdatePGSession":                    "dialUpdatePG",
	"update_prole_linux.go:(updateStore).withUpdateProofAdmin":        "readUpdatePermit updateProcessHolds updateProcessHolds updateProofBool withUpdatePGSession",
	"update_prole_linux.go:(updateStore).createUpdateProofRole":       "validateUpdateProofRights withUpdateProofAdmin",
	"update_prole_linux.go:(updateStore).removeUpdateProofRole":       "readUpdateSQL removeUpdateProofSQL updateProcessHolds withUpdateProofAdmin",
	"update_prole_linux.go:removeUpdateProofSQL":                      "updateProofBool updateProofBool updateProofBool updateProofBool updateProofBool updateProofBool",
	"update_prole_linux.go:validateUpdateProofRights":                 "updateProofBool",
	"update_sql_history_linux.go:(updateStore).readUpdateFinalSQL":    "useUpdateSQL",
	"update_sql_linux.go:observeUpdateSQL":                            "verifyUpdateSQLCatalog",
	"update_sql_linux.go:verifyUpdateSQLCatalog":                      "updateProofBool",
	"update_sql_linux.go:(updateStore).recordUpdateSQL":               "observeUpdateSQL publishUpdateSQL readUpdatePreparationSet readUpdateSQL readUpdateSQL updateProcessHolds withUpdatePGSession",
	"update_sql_linux.go:(updateStore).updateSQLVersions":             "readUpdateSQL",
	"update_sql_linux.go:(updateStore).checkUpdateSQLShutdown":        "updateProcessHolds updateSQLVersions",

	"update_budget_linux.go:(*updateCommandScope).measureUpdateBudget": "measureUpdateBudgetWith",
	leaseWaitBudgetApproval:                                                "measureUpdateBudgetWith",
	leaseWaitBudgetMeasurement:                                             "measureUpdateBudgetVolume measureUpdateCopy measureUpdatePGSource withCommandRead",
	leaseWaitBudgetWork:                                                    "readUpdateBudgetRoom withCommandRead",
	leaseWaitBudgetSettlement:                                              "readUpdateBudgetRoom",
	leaseWaitBudgetRoom:                                                    "checkUpdateStore withUpdateReserve",
	leaseWaitBudgetForward:                                                 "checkUpdateStore withUpdateReserve",
	"update_budget_linux.go:measureUpdateBudgetVolume":                     "measureUpdateCapacityTree",
	"update_capacity.go:measureUpdateCapacityTree":                         "walkUpdateCapacityTree walkUpdateCapacityTree",
	"update_capacity.go:walkUpdateCapacityTree":                            "walkUpdateCapacityTree",
	"update_copy_linux.go:measureUpdateCopy":                               "measureUpdateCapacityTree",
	"update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold":    "observeUpdateCold readUpdateAdmissionPG readUpdateAdmissionService syncUpdateCold withCommandRead",
	"update_admit_cold_linux.go:(*updateCommandScope).recheckCommandCold":  "readUpdateAdmissionPG recheckUpdateCold withCommandRead",
	"update_admit_cold_linux.go:(updateColdWitness).readUpdateAdmissionPG": "measureUpdatePGSource password validatePrincipalPasswords",
	"update_admit_cold_linux.go:(updateStore).readUpdateAdmissionService":  "readUpdateAdmissionDescriptor",
	leaseWaitUpdateAdmissionSource:                                         "currentUpdateReference readManifestBy readUpdateLog readUpdateReapInventory withCommandRead",
	leaseWaitUpdateAdmissionCold:                                           "admitCommandCold measureUpdateBudget readUpdateServiceArtifacts",
	leaseWaitUpdateAdmissionReap:                                           "reapUpdatePreparations withCommandRead",
	leaseWaitUpdateServiceArtifacts:                                        "ownedUnit readUpdateAdmissionDescriptor",
	leaseWaitUpdateRoom:                                                    "approveUpdateBudget estimateCommandPreparation readUpdateStageClaims",
	leaseWaitUpdateEstimate:                                                "readUpdateStableOwner withCommandRead",
	leaseWaitUpdatePrepare:                                                 "currentUpdateReference publishUpdatePreparation readUpdateStableOwner spendUpdateGeneration withCommandEffect",
	leaseWaitUpdateOpen:                                                    "openUpdateLog readUpdateLog withCommandEffect",
	leaseWaitCommandEvent:                                                  "appendUpdateProgress",
	leaseWaitUpdateBegin:                                                   "appendCommandEvent publishUpdateMaintenance readUpdateLog withCommandEffect",
	leaseWaitUpdateQuiesce:                                                 "acknowledgeUpdateMaintenance answerCommandEffect appendCommandEvent appendCommandEvent appendCommandEvent appendCommandEvent readUpdateStoreBytes recheckCommandCold withCommandEffect withCommandEffect",
	leaseWaitCommandEffect:                                                 "answerCommandEffect withCommandRead",

	leaseWaitForwardPGEntry:        "checkUpdatePGDeparture readUpdateAttempts readUpdateLog readUpdateSQL readUpdateTicketProgress withUpdateOperation",
	leaseWaitForwardPGRecovery:     "readUpdateFinalSQL readUpdateForwardPassword recoverUpdatePostgres withUpdateForwardPG",
	leaseWaitForwardSQL:            "readUpdateAttempts recordUpdateSQL removeUpdateProofRole updatePrivatePGLaunchedHere withUpdateForwardPG",
	leaseWaitPrivatePGLaunchedHere: "updatePrivatePGOrigin",

	"update_abort_linux.go:(updateStore).decideUpdateAbort":      "readUpdateDisposalRecords recordUpdateAbort settleUpdateAbortFacts withUpdateOperation",
	"update_abort_linux.go:(updateStore).settleUpdateAbortFacts": "readUpdateLog readUpdatePreparationSet settleUpdateProgress updateColdFenceMatches",

	"update_ticket_linux.go:(updateStore).prepareUpdateMoveTicket":           "prepareUpdateMoveTicketAt updateProcessHolds updateProcessHolds withUpdateOperation",
	"update_ticket_linux.go:(updateStore).prepareUpdateMoveTicketAt":         "checkExistingUpdateMoveTicket digestUpdateLandTree digestUpdateLandTree proveUpdateTicket readUpdateLandOldControl readUpdateStoreBytes saveUpdatePrivateRecord updateProcessHolds updateProgressFenceAllows",
	"update_ticket_linux.go:(updateStore).checkExistingUpdateMoveTicket":     "readUpdateTicketProgress",
	"update_ticket_linux.go:(updateStore).proveUpdateTicket":                 "proveUpdateTicketData readUpdateFinalSQL readUpdatePermits readUpdateSQL readUpdateTicketProgress updateProcessHolds walkUpdateTree",
	"update_ticket_linux.go:(updateStore).readUpdateTicketProgress":          "readUpdateLog readUpdatePreparationSet settleUpdateProgress",
	"update_ticket_linux.go:(updateStore).proveUpdateTicketData":             "digestUpdateLandTree readUpdateLandOldControl verifyUpdateTicketCold withUpdateTargetPostgres",
	"update_target_linux.go:(updateStore).withUpdateTargetPostgres":          "updateProcessHolds updateProcessHolds",
	"update_versions_linux.go:(updateStore).readUpdateTargetVersions":        "measureTargetVersions readUpdateLog readUpdatePermits readUpdatePreparationSet readUpdateTicketProgress",
	"update_versions_linux.go:(updateStore).measureTargetVersions":           "updateProcessHolds updateProcessHolds",
	"update_target_linux.go:(*updateCommandScope).useCommandTarget":          "withCommandRead",
	"update_custody_linux.go:(updateStore).settleUpdateCustody":              "readUpdateFinalSQL readUpdatePermits readUpdateSQL readUpdateTicketProgress removeUpdatePGSettings settleUpdateCopyCustody updateProcessHolds updateProcessHolds withUpdateOperation",
	"update_custody_linux.go:(*updateCopySession).settleUpdateCopyCustody":   "updateProcessHolds",
	"update_cold_linux.go:(*Cell).verifyUpdateTicketCold":                    "readUpdateColdPG",
	"update_store.go:(updateStore).recordUpdateAbort":                        "readUpdateDisposalProgress withUpdateOperation writeUpdateDisposalRecord",
	"update_store.go:(updateStore).readUpdateDisposalRecords":                "readUpdateDisposalProgress readUpdateDisposalRecord",
	"update_store.go:(updateStore).readUpdateDisposalProgress":               "checkUpdateStore observeUpdateProgressPrefix readUpdateLog readUpdatePreparationSet",
	"update_store.go:(updateStore).writeUpdateDisposalRecord":                "saveUpdatePrivateRecord",
	"update_store.go:(updateStore).syncUpdateDisposalRecord":                 "saveUpdatePrivateRecord",
	"update_store.go:(updateStore).saveUpdatePrivateRecord":                  "readUpdateStoreFile readUpdateStoreFile readUpdateStoreFile updateProcessHolds updateProcessHolds updateProcessHolds",
	"update_store.go:readUpdateDisposalRecord":                               "readUpdateStoreBytes",
	"update_dispose_linux.go:(updateStore).withUpdateDisposal":               "withUpdateOperation",
	"update_dispose_linux.go:(*updateDisposalSession).disposalHeld":          "updateProcessHolds",
	"update_dispose_linux.go:(*updateDisposalSession).proveDisposalSource":   "observeUpdateDisposalSource",
	"update_dispose_linux.go:(*updateDisposalSession).recheckDisposalSource": "observeUpdateDisposalSource",
	"update_dispose_linux.go:(*updateDisposalSession).disposalSourceInPlace": "updateColdFenceMatches",
	"update_dispose_linux.go:(*updateDisposalSession).syncDisposalRecord":    "syncUpdateDisposalRecord",
	"update_dispose_linux.go:(*updateDisposalSession).readUpdateDisposal":    "syncUpdateDisposalRecord",
	"update_dispose_linux.go:(*updateDisposalSession).projectUpdateDisposal": "readUpdateDisposalRecords",
	"update_dispose_linux.go:(*updateDisposalSession).publishUpdateDisposal": "readUpdateDisposalRecords readUpdatePreparationSet writeUpdateDisposalRecord",
	"update_dispose_linux.go:(*updateDisposalSession).settleUpdateDisposal":  "readUpdateDisposalRecords writeUpdateDisposalRecord",
	"update_cold_linux.go:(updateColdSource).observeUpdateCold":              "observeUpdateColdWithPrior",
	"update_cold_linux.go:(updateColdSource).observeUpdateColdWithPrior":     "checkUpdateColdHolds observeUpdateColdData updateColdFenceMatches",
	"update_cold_linux.go:(updateColdSource).observeUpdateDisposalSource":    "observeUpdateColdWithPrior",
	leaseWaitRemainderSite:      "reapUpdatePGStopEntries",
	leaseWaitBackOutSite:        "departUpdatePostgres withUpdateDisposal",
	leaseWaitAbortReserveSite:   "checkUpdatePGDeparture disposeUpdateReserve withUpdateDisposal",
	leaseWaitAbortDepartureSite: "readUpdateAttempts readUpdateLog settleUpdateAbortFacts",

	"update_port_linux.go:(*Cell).WithCommandUpdate":                             "admitUpdateCold withUpdateStore",
	updateStartingHoldFile + ":(*Cell).WithStartingUpdate":                       "withUpdateStore",
	"update_port_linux.go:(*Cell).withUpdateStore":                               "checkCommandScope checkCommandScope newUpdateStore",
	"update_port_linux.go:(*updateCommandScope).checkCommandScope":               "checkUpdateStore",
	"update_port_linux.go:(*updateCommandScope).withCommandRead":                 "checkCommandScope checkCommandScope",
	"update_port_linux.go:(*updateCommandScope).readCommandPrefix":               "readMaintenanceFence readUpdateLog withCommandRead",
	"update_port_linux.go:(*updateCommandScope).readCommandClaims":               "readUpdateStageClaims withCommandRead",
	"update_port_linux.go:(*updateCommandScope).readCommandVolume":               "withCommandRead",
	"update_port_linux.go:(*updateCommandScope).readCommandTargetVersions":       "readUpdateTargetVersions withCommandRead",
	updatePrefixFile + ":(*Cell).readUpdateOpening":                              "observeUpdateProgressPrefix readUpdateLog readUpdateMark readUpdatePreparationSet readUpdateStoreFile readUpdateTerminal",
	updatePrefixFile + ":(*updateCommandScope).normalizeCommandOpening":          "readUpdateOpening settleCommandOpening withCommandRead",
	updatePrefixFile + ":(*updateCommandScope).settleCommandOpening":             "publishUpdateMaintenance readUpdateStoreFile settleUpdateLog settleUpdateProgress",
	updateDiscardFile + ":(*updateCommandScope).readCommandSwitch":               "observeUpdateProgressPrefix readCommandSwitchPreparation readUpdateOpening withCommandRead",
	updateDiscardFile + ":(updateStore).readCommandSwitchPreparation":            "readUpdatePreparationSet readUpdateStoreBytes",
	updateStatusSourceFile + ":(*Cell).ReadUpdateStatus":                         "readUpdateStatusOnce",
	updateStatusSourceFile + ":(*Cell).readUpdateStatusOnce":                     "cleanupInterruption readMaintenanceFence readUpdateLog readUpdateLog readUpdateMark readUpdateStatusRecords",
	updateStatusSourceFile + ":(*Cell).readUpdateStatusRecords":                  "observeUpdateEvidence observeUpdateProgressPrefix readCommandSwitchPreparation readUpdateEvidenceScope readUpdateTerminal updateStatusServer",
	updateStatusSourceFile + ":(*Cell).updateStatusServer":                       "readUpdatePermits",
	updateFinalFile + ":(*updateCommandScope).readCommandFinal":                  "observeUpdateStoppedProcesses readClosedUpdateDirection readCommandSwitchPreparation readUpdateOpening readUpdateOpening withCommandRead",
	updateDiscardFile + ":(*updateCommandScope).decideCommandAbort":              "withCommandAbortStep",
	updateDiscardFile + ":(*updateCommandScope).backOutCommandAbort":             "withCommandAbortStep",
	updateDiscardFile + ":(*updateCommandScope).releaseCommandAbort":             "withCommandAbortStep",
	leaseWaitCommandAbortStep:                                                    "selectCommandSwitch withCommandRead",
	updateDiscardFile + ":(updateStore).selectCommandSwitch":                     "readCommandSwitchPreparation",
	"update_stage_port_linux.go:(*updateCommandScope).writeCommandStageClaim":    "withCommandRead writeUpdateStageClaim",
	"update_stage_port_linux.go:(*updateCommandScope).issueCommandStageTicket":   "withCommandRead writeUpdateStageTicket",
	"update_stage_port_linux.go:(*updateCommandScope).settleCommandStageTicket":  "settleUpdateStageTicket withCommandRead",
	"update_stage_port_linux.go:(*updateCommandScope).sweepCommandStageRecord":   "sweepUpdateStageTemporary withCommandRead",
	"update_stage_port_linux.go:(*updateCommandScope).consumeCommandStageClaim":  "consumeUpdateStageClaim withCommandRead",
	"update_stage_port_linux.go:(*updateCommandScope).advanceCommandStageTicket": "advanceUpdateStageTicket withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).checkCommandCopyRoom":       "checkCommandRoom",
	"update_copy_port_linux.go:(*updateCommandScope).checkCommandMigrationRoom":  "measureUpdateCapacityTree readCommandCopyEvent readUpdateBudgetRoom withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).checkCommandRoom":           "readCommandCopyEvent readUpdateBudgetRoom withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).checkCommandStageRoom":      "checkCommandRoom",
	"update_copy_port_linux.go:(*updateCommandScope).checkCommandSweptRoom":      "readCommandCopyEvent readUpdateBudgetRoom withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).copyCommandCold":            "copyUpdateCold createUpdateReserve publishUpdateCopyWitness readCommandCopyEvent shrinkUpdateReserve withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).finishCommandCopy":          "appendUpdateProgress readCommandCopyEvent withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).readCommandCopyEvent":       "observeUpdateProgress readUpdateEventStart withUpdateOperation",
	"update_copy_port_linux.go:(*updateCommandScope).recheckCommandSource":       "checkUpdateColdBeforeActivation readCommandCopyEvent withCommandRead",
	"update_copy_port_linux.go:(*updateCommandScope).startCommandCopy":           "appendUpdateProgress readCommandCopyEvent withCommandRead",

	updateCandidateSourceFile + ":(*updateCommandScope).measureCommandTarget":     "measureTargetVersions withCommandRead",
	updateCandidateSourceFile + ":(*updateCommandScope).startCommandCandidate":    "appendUpdateProgress readCommandCopyEvent withCommandRead",
	updateCandidateSourceFile + ":(*updateCommandScope).migrateCommandCandidate":  "readCommandCopyEvent readCommandMigrationCopy readUpdateLog runUpdateMigration settleUpdateProgress withCommandRead",
	updateCandidateSourceFile + ":(*updateCommandScope).readCommandMigrationCopy": "withUpdateOperation",
	leaseWaitSwitchPortSite + "proveCommandCandidate":                             "permitCommandSwitchRelease readCommandCopyEvent readUpdateLog settleUpdateProgress withCommandRead withUpdateHealth",
	leaseWaitSwitchPortSite + "completeCommandSwitchRound":                        "appendCommandSwitchCommit checkCommandSwitchSource",
	leaseWaitSwitchPortSite + "checkCommandSwitchSource":                          "checkUpdateColdBeforeSwitch",
	leaseWaitSwitchPortSite + "permitCommandSwitchRelease":                        "readUpdateHealthProgress",

	leaseWaitPhysicalFile + ":(*updateCommandScope).readCommandPhysical":            "observeCommandPhysical withCommandRead",
	leaseWaitPhysicalFile + ":(*updateCommandScope).observeCommandPhysical":         "readClosedUpdateDirection readUpdateAttemptsWith readUpdateOpening readUpdateOpening readUpdatePhysicalData readUpdatePhysicalReserve readUpdatePhysicalTerminal settleUpdateProgress updatePrivatePGOrigin withUpdateOperation",
	leaseWaitPhysicalFile + ":(*updateCommandScope).readClosedUpdateDirection":      "readUpdatePreparationSet readUpdateTerminal settleUpdateProgress",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalTerminal":  "readUpdateTerminal",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalData":      "readPhysicalUpdateMoveTicket readUpdatePhysicalCandidate readUpdatePhysicalLayout readUpdatePhysicalNames readUpdatePhysicalReference readUpdatePhysicalSQL readUpdatePhysicalSettings readUpdatePreparationSet",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalCandidate": "readUpdatePostgresStopState",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalSQL":       "readUpdateFinalSQL",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalReference": "currentUpdateReference",
	leaseWaitPhysicalFile + ":(*updateDisposalSession).readUpdatePhysicalNames":     "readUpdateLandingNames readUpdatePhysicalReference readUpdateStoreBytes",
	leaseWaitPhysicalFile + ":(updateStore).readUpdatePhysicalReserve":              "checkUpdateStore useUpdateReserve",

	updateSettlementSourceFile + ":(*updateCommandScope).settleCommandUpdate": "finishCommandUpdate withCommandRead",
	leaseWaitSettlementSite: "advanceUpdateTerminal disposeUpdateReserve observeCommandPhysical readUpdateOpening",

	leaseWaitForwardSite + "forwardCommandUpdate":      "finishCommandForward withCommandRead",
	leaseWaitForwardSite + "finishCommandForward":      "appendCommandSwitchCommit continueUpdateProgress departCommandPostgres departCommandPostgres departCommandPostgres departCommandPostgres landUpdateOperation observeCommandPhysical persistUpdateForwardSQL prepareUpdateMoveTicket readCommandForwardRoom readCommandForwardRoom readCommandForwardRoom readCommandSelection readUpdateOpening recoverUpdateForwardPG releaseCommandForwardRoom settleUpdateCustody",
	leaseWaitForwardSite + "appendCommandSwitchCommit": "continueUpdateProgress readCommandForwardRoom readUpdateOpening",
	leaseWaitForwardSite + "readCommandForwardRoom":    "inspectUpdateReserve",
	leaseWaitForwardSite + "releaseCommandForwardRoom": "readCommandForwardRoom readUpdateReserve releaseUpdateReserve shrinkUpdateReserve",
	leaseWaitForwardSite + "departCommandPostgres":     "departUpdatePostgres withUpdateForwardPG",
	leaseWaitForwardSite + "readCommandSelection":      "readUpdateTicketProgress selectCommandSwitch",

	"update_recovery_source_linux.go:(*updateCommandScope).readUpdateRecoverySource":          "withCommandRead withUpdateOperation",
	"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoverySource":    "observeUpdateStoppedProcesses readMaintenanceFence readUpdatePreparationSet readUpdateTerminal",
	"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoveryCommitted": "updateColdFenceMatches",
	"update_recovery_source_linux.go:(*updateDisposalSession).compareUpdateRecoveryWitness":   "digestUpdateLandTree readUpdateLandOldControl readUpdateLandOldControl",
	"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoveryTicket":    "digestUpdateLandTree recheckUpdateLandTrees",

	"update_barrier.go:(*Cell).readUpdateBarrierBoot":               "openRegularBy",
	"update_barrier.go:(updateColdObservation).proveUpdateBarrier":  "checkUpdateColdHolds readUpdateBarrierBoot",
	"update_log.go:(updateStore).acknowledgeUpdateMaintenance":      "checkUpdateMaintenancePreparation checkUpdateStore observeUpdateProgress observeUpdateStopped readUpdateLog readUpdateStoreBytes settleUpdateLog settleUpdateStoreRecord",
	"update_log.go:(updateStore).checkUpdateMaintenancePreparation": "checkUpdateStore readUpdateStoreBytes",
	"update_log.go:(updateStore).publishUpdateMaintenance":          "checkUpdateMaintenancePreparation readUpdateStoreBytes settleUpdateLog settleUpdateStoreRecord writeUpdateStoreRecord",
	"update_log.go:(updateStore).settleUpdateStoreRecord":           "checkUpdateStore checkUpdateStore readUpdateStoreBytes",
	"update_progress.go:(*Cell).checkUpdateDerived":                 "readUpdateDerivedIntent readUpdateStoreBytes",
	"update_progress.go:(*Cell).readUpdateDerivedIntent":            "readUpdateStoreBytes",
	"update_progress.go:(updateStore).writeUpdateDerived":           "checkUpdateStore readUpdateDerivedIntent readUpdateLog settleUpdateProgress writeUpdateStoreRecord",
	"update_terminal.go:(updateStore).advanceUpdateTerminal":        "checkUpdateMaintenancePreparation checkUpdateStore checkUpdateStore checkUpdateStore closeUpdateLog observeUpdateProgressPrefix publishUpdateMaintenance readUpdateLog readUpdateStoreBytes readUpdateStoreBytes readUpdateStoreBytes readUpdateTerminal settleUpdateLog settleUpdateStoreRecord writeUpdateStoreRecord",
	"update_terminal.go:readUpdateTerminal":                         "readUpdateProgressRecord",

	"service_systemd_adapter.go:(*systemdUserAdapter).admitStartEffect": "maintenanceFenceAllows updateLineAllows",
	"service_systemd_adapter.go:(*systemdUserAdapter).RepairEnablement": "admitStartEffect admitStartEffect admitStartEffect maintenanceFenceAllows ownedUnit serviceAdapterRepairAdmission updateLineAllows",
	// The removal drain's lease waits end with the remover's own context (LC-LEASE-2E2-F1, N9).
	"service_windows_task.go:(*windowsLogonTaskAdapter).Remove": "exitServiceHostForRemoval",
	"lifecycle.go:(*Cell).Remove":                               "exitServiceHostForRemoval",

	"service_control_exit.go:(*Cell).ExitServiceHost":              "newHostExitEnvelope retainServiceExitHost",
	"service_control_exit.go:(*Cell).controlExitHost":              "newHostExitEnvelope retainServiceExitHost",
	"service_control_exit.go:(*Cell).exitServiceHostForRemoval":    "RemovalAllows RemovalAllows newHostExitEnvelope own postmaster readJSON retainServiceExitHost serviceDescriptor serviceHostLeaseHeld serviceHostLeaseHeld setServiceDesiredStateForRemoval",
	"service_control_exit.go:(*Cell).newHostExitEnvelope":          "serviceHostExitIdentity",
	"service_control_exit.go:(*Cell).retainServiceExitHost":        "serviceDescriptor",
	"service_control_exit.go:(*Cell).serveHostExit":                "validateHostExitEnvelope",
	"service_control_exit.go:(*Cell).serviceHostExitIdentity":      "readServiceRecordJSON serviceDescriptor",
	"service_control_exit.go:(*Cell).serviceHostLeaseHeld":         "openLockFile",
	"service_control_exit.go:(*Cell).validateHostExitEnvelope":     "serviceHostExitIdentity",
	"service_control_exit.go:(*Cell).waitServiceHostExit":          "readJSON readServiceRecordJSON serviceHostLeaseHeld",
	"service_control_exit.go:(*supervisor).acceptHostExit":         "validateHostExitEnvelope",
	"service_control_exit.go:(*supervisor).finishHostExit":         "readJournal",
	"service_foreground.go:(*Cell).acquireServiceLease":            "acquireServiceLeaseWithBoot",
	"service_foreground.go:(*Cell).acquireServiceLeaseWithBoot":    "acquireServiceLeaseForPlatform",
	"service_foreground.go:(*Cell).acquireServiceLeaseForPlatform": "openLockFile",
	"service_foreground.go:(*Cell).ObserveServiceHost":             "retainServiceExitHost serviceDescriptor serviceHostExitIdentity",

	"installer_principals.go:(*Cell).prepareSelectedHealthCredential": "healthStore serviceAPICredential",
	"service_health.go:(*Cell).ServiceHealth":                         "healthPrincipal maintenanceFenceAllows own readManifest serviceAPICredential serviceDescriptor serviceLiveTree serviceLiveTree serviceStartFence",
	"service_health.go:(*Cell).healthDSN":                             "healthPrincipal",
	"service_health.go:(*Cell).healthPrincipal":                       "credentialPassword",
	"service_health.go:(*Cell).healthStore":                           "healthDSN",
	"service_health.go:(*Cell).serviceAPICredential":                  "readJSON",
	"service_health.go:(*Cell).serviceLiveTree":                       "processState verifyAll",
	// Start's account step hands verifyStartAccount, through its field, the step's own context (LC-LEASE-2E3-F1, m2),
	// and its postgres stage the binding of an already-live PostgreSQL its own formal (LC-LEASE-2E6).
	"lifecycle.go:(*Cell).Start":              "account bindServiceProcessBoot",
	"lifecycle.go:(*Cell).verifyStartAccount": "prepareSelectedHealthCredential",

	// The binding after a launch takes the launching operation's own context (LC-LEASE-2E6), the one its step
	// carries: startServicePostgres's too, which passed its plain parameter before (LC-LEASE-2E7).
	"commands.go:(*Cell).startChildPrepared":       "bindServiceProcessBoot",
	"reinstall.go:(*Cell).startRetainedPostgres":   "bindServiceProcessBoot",
	"service_boot.go:(*Cell).startServicePostgres": "bindServiceProcessBoot",

	"service_boot.go:(*Cell).reconcileServiceBoot":                     "own reconcileServiceBootLocked",
	"service_boot.go:(*Cell).reconcileServiceBootLocked":               "maintenanceFenceAllows readJSON reconcileStartBoot serviceDescriptor updateLineAllows",
	"service_boot.go:(*Cell).reconcileStartBoot":                       "postmaster readJSON reconcileOldBoot",
	"service_boot.go:(*Cell).reconcileOldBoot":                         "checkOldPostmaster postmaster readJSON",
	"service_boot.go:(*Cell).checkOldPostmaster":                       "readRegular",
	"service_boot.go:(*Cell).bindServiceProcessBoot":                   "bindServiceProcessBootWithReader",
	"service_boot.go:(*Cell).bindServiceProcessBootWithReader":         "readJSON serviceDescriptor",
	"service_control.go:(*Cell).Control":                               "readServiceControlSecret validateServiceControlEndpoint",
	"service_control.go:(*Cell).readServiceControlSecret":              "serviceControlSecretBy",
	"service_control.go:(*Cell).serveServiceControlForPlatform":        "listenRunServiceControl readServiceControlSecret removeServiceControlEndpoint",
	"service_control_exit.go:(*Cell).startHostExitRequest":             "readServiceControlSecret validateHostExitEndpoint",
	"service_descriptor.go:(*Cell).PrepareService":                     "maintenanceFenceAllows own readManifest serviceControlSecret serviceControlSecret serviceDescriptor updateLineAllows",
	"service_descriptor.go:(*Cell).RepairService":                      "RemovalAllows maintenanceFenceAllows own serviceDescriptor setServiceDesiredStateForRemoval",
	"service_descriptor.go:(*Cell).SetServiceDesiredState":             "own setServiceDesiredStateLocked",
	"service_binding.go:(*Cell).AdmitServicePreparation":               "maintenanceFenceAllows updateLineAllows",
	"service_binding.go:(*Cell).readServiceBinding":                    "openRegularBy",
	"service_foreground.go:(*heldServiceLease).admit":                  "readServiceBinding",
	"service_descriptor.go:(*Cell).commitServiceFault":                 "own serviceDescriptor",
	"service_descriptor.go:(*Cell).readServiceDescriptor":              "readServiceDescriptorForOwner",
	"service_descriptor.go:(*Cell).readServiceDescriptorForOwner":      "readManifestBy readServiceRecordJSON",
	"service_descriptor.go:(*Cell).serviceControlSecret":               "serviceControlSecretBy",
	"service_descriptor.go:(*Cell).serviceDescriptor":                  "readServiceDescriptor",
	"service_descriptor.go:(*Cell).serviceDescriptorForOwner":          "readServiceDescriptorForOwner",
	"service_descriptor.go:(*Cell).serviceStartFence":                  "serviceDescriptor",
	"service_descriptor.go:(*Cell).setServiceDesiredStateLocked":       "maintenanceFenceAllows serviceDescriptor updateLineAllows",
	"update_writer.go:(*Cell).AdmitServiceRegistration":                "maintenanceFenceAllows updateLineAllows",
	"update_writer.go:(*Cell).updateLineAllows":                        "readJournal settleUpdateJournalClosure",
	"update_writer.go:(*Cell).OrdinaryWriterAdvice":                    "readMaintenanceFence updateLineAllows",
	"update_writer.go:(*Cell).settleUpdateJournalClosure":              "openRegularWriter",
	"service_descriptor.go:(*Cell).setServiceDesiredStateForRemoval":   "RemovalAllows own setServiceDesiredStateLocked",
	"update_writer.go:(*Cell).RemovalAllows":                           "RemovalBegun maintenanceFenceAllows updateLineAllows",
	"update_writer.go:(*Cell).RemovalBegun":                            "readUpdateMark",
	"update_mark.go:(*Cell).readUpdateMark":                            "readJournal readMaintenanceFence readManifest readRegular",
	"service_descriptor.go:(*Cell).setServiceFaulted":                  "commitServiceFault",
	"service_maintenance.go:(*Cell).serviceMaintenanceObservation":     "maintenanceFenceAllows own readServiceDescriptor",
	"service_repair_linux.go:(*faultRepair).stopPrograms":              "checkOldPostmaster postmaster processState",
	"service_shutdown_supervisor.go:(*supervisor).commitShutdownFault": "commitServiceFault",
	"service_supervisor.go:(*Cell).Run":                                "acquireServiceLeaseWithBoot load serveServiceControlForPlatform serviceDescriptor",
	"service_supervisor.go:(*supervisor).command":                      "serviceDescriptor",
	"service_supervisor.go:(*supervisor).step":                         "rememberProcesses rememberProcesses serviceDescriptor serviceDescriptor",
	"service_supervisor.go:(*supervisor).load":                         "readJSON rememberProcesses",
	"service_supervisor.go:(*supervisor).rememberProcesses":            "readJSON readJSON",
	"service_task_host.go:(*Cell).validateTaskHost":                    "serviceDescriptor",

	"service_control_endpoint.go:(*Cell).completeServiceLease":                  "readServiceRecordJSON serviceListenerDescriptor",
	"service_control_endpoint.go:(*Cell).publishServiceControlEndpoint":         "publishServiceControlEndpointWithBoot",
	"service_control_endpoint.go:(*Cell).publishServiceControlEndpointWithBoot": "readServiceRecordJSON serviceDescriptor",
	"service_control_endpoint.go:(*Cell).readServiceControlEndpoint":            "readServiceControlEndpointWithBoot",
	"service_control_endpoint.go:(*Cell).readServiceControlEndpointRecord":      "readServiceControlEndpointRecordBy",
	"service_control_endpoint.go:(*Cell).readServiceControlEndpointWithBoot":    "readServiceControlEndpointRecordBy readServiceRecordJSON serviceDescriptor",
	"service_control_endpoint.go:(*Cell).removeOwnedServiceControlEndpoint":     "removeOwnedServiceControlEndpointBy",
	"service_control_endpoint.go:(*Cell).removeOwnedServiceControlEndpointBy":   "openServiceRecord",
	"service_control_endpoint.go:(*Cell).serviceListenerDescriptor":             "serviceDescriptor",
	"service_control_exit_unix.go:(*Cell).validateHostExitEndpoint":             "validateServiceControlEndpoint",
	"service_control_exit_windows.go:(*Cell).dialHostExitEndpoint":              "readHostExitEndpoint",
	"service_control_exit_windows.go:(*Cell).readHostExitEndpoint":              "readServiceControlEndpoint",
	"service_control_exit_windows.go:(*Cell).validateHostExitEndpoint":          "readHostExitEndpoint",
	"service_control_host_other.go:(*Cell).listenRunServiceControl":             "listenServiceControl",
	"service_control_unix.go:(*Cell).removeServiceControlEndpoint":              "validateServiceControlEndpoint",
	"service_control_windows.go:(*Cell).dialServiceControl":                     "readServiceControlEndpoint",
	"service_control_windows.go:(*Cell).listenRunServiceControl":                "completeServiceLease publishServiceControlEndpoint serviceListenerDescriptor",
	"service_control_windows.go:(*Cell).removeServiceControlEndpoint":           "removeOwnedServiceControlEndpoint",
	"service_control_windows.go:(*Cell).validateServiceControlEndpoint":         "readServiceControlEndpoint",

	drillProcessRecordFile + ":(*Cell).publishDrillProcessRecord": "checkCopyRecord drillCopyOpen drillCopySameName drillCopySameName drillCopySameName drillReadHeldRecord",
}

// leaseWaitPlaceholders are the non-test calls into leaseWaitOpeners that pass
// context.Background() instead of their declaration's own context, by file and
// declaration with their counts (R6); it grows until the host's slices (OQ-H).
var leaseWaitPlaceholders = map[string]int{"checkpoint_verify.go:(*Cell).verifyCheckpoint": 1, "commands.go:(*Cell).databaseCommand": 1,
	"commands.go:(*Cell).pgCommand": 1, "commands.go:(*Cell).startChildPrepared": 3, "commands.go:(*Cell).waitReady": 2, "drill_reserve.go:(*Cell).reserveDrillLocked": 2,
	"drill_root.go:(*Cell).deleteDrillLocked": 2, "drill_root.go:(*Cell).drillRootList": 1, "drill_storage.go:(*Cell).admitDrillStorageLocked": 3,
	"files.go:(*Cell).readUpdateJournal":                1,
	"installer_principals.go:(*Cell).installPrincipals": 1, "installer_principals.go:(*Cell).installerAdmin": 4,
	"installer_principals.go:(*Cell).observePrivilegedSessions": 1, "installer_principals.go:(*Cell).openMaintenance": 1,
	"installer_principals.go:(*Cell).principalOperations": 1, "installer_principals.go:(*Cell).provisionInstallerPrincipals": 2,
	"installer_principals.go:(*Cell).runPrincipalMigration": 1, "installer_principals.go:(*Cell).verifyCredentialPurposes": 1,
	"installer_principals.go:(*Cell).verifyInstallerStartupCatalog": 1, "installer_principals.go:(*Cell).verifyRuntimePrincipalStart": 1,
	"lifecycle.go:(*Cell).Install": 8, "lifecycle.go:(*Cell).Remove": 13, "lifecycle.go:(*Cell).Repair": 12,
	"lifecycle.go:(*Cell).Start": 17, "lifecycle.go:(*Cell).Status": 1,
	"lifecycle.go:(*Cell).stopSelected": 4, "lifecycle.go:(*Cell).stopSelectedLegacy": 5, "lifecycle.go:(*Cell).stopWithServiceFence": 1, "lifecycle.go:(*Cell).stopWithServiceFenceLocked": 8,
	"lock_contention.go:classifyOwnershipFailure":        1,
	"port_recovery.go:(*Cell).waitReadyWithPortRecovery": 2, "postgres_unix.go:(*Cell).startPostgres": 3, "postgres_windows.go:(*Cell).pendingPostgresWithoutPID": 1,
	"postgres_windows.go:(*Cell).pendingPostmasterPID": 1, "postgres_windows.go:(*Cell).startPostgres": 3,
	"readiness.go:(*Cell).childReadinessExit": 1, "reinstall.go:(*Cell).Reinstall": 2, "reinstall.go:(*Cell).reinstallLocked": 6,
	"service_task_host.go:(*Cell).ValidateTaskHost": 1, "service_descriptor.go:(*Cell).ServiceDescriptor": 1,
	"service_repair.go:(*Cell).readSupervisorRecord": 1, "service_repair_linux.go:(*Cell).clearServiceFault": 1,
	"service_repair_linux.go:(*Cell).holdExistingLocks": 1, "service_repair_linux.go:(*Cell).readFaultRecord": 1,
	"service_repair_linux.go:(*Cell).readRepairState": 5, "service_repair_linux.go:(*Cell).repairMaintenanceAdmission": 1,
	"service_repair_linux.go:(*faultRepair).holdStep": 1, "service_repair_linux.go:(*faultRepair).recover": 7,
	"service_repair_linux.go:(*faultRepair).settle": 1, "service_repair_linux.go:(*faultRepair).unsettled": 1,
	"service_shutdown_other.go:(*Cell).stopChildOutcome": 1, "service_shutdown_windows.go:(*Cell).stopChildOutcomeWithBudget": 1,
	"service_shutdown_windows.go:waitShutdownReady": 1, "service_supervisor.go:(*Cell).Run": 1, "service_windows_task.go:(*windowsLogonTaskAdapter).Apply": 1,
	"service_windows_task.go:(*windowsLogonTaskAdapter).Remove": 2, "service_windows_task.go:(*windowsLogonTaskAdapter).Start": 1,
	"service_windows_task.go:(*windowsLogonTaskAdapter).mutationLock": 1, "stop_windows.go:(*Cell).stopPostgres": 1, "stop_windows.go:(*Cell).windowsStopRecord": 1, "update_record.go:(*Cell).authenticateUpdateInstallation": 1,
	"update_record.go:(*Cell).readDerivedUpdateRecord": 1, "update_record.go:(*Cell).readUpdateIntent": 1}

// leaseWaitCutText: per file, each text exactly once. files.go's cut, then
// openRegularBy's and openRegularWriter's opens with the cut returned before
// any Lstat classifies it (R4); update_fence.go's fence reads return the cut,
// never the record's refusal or an active fence (LC-LEASE-2B R3); files.go's
// step returns a cut wrapped, never its bare failure (LC-LEASE-2C1 R3);
// refuseBeforeLockNames returns a cut, never defers it (LC-LEASE-2C2 R6); so do 2D's R3 readers.
var leaseWaitCutText = map[string][]string{"files.go": {"type leaseWaitCut struct{ cause error }\n\nfunc (e *leaseWaitCut) Error() string { return \"local cell lease wait ended: \" + " +
	"e.cause.Error() }\nfunc (e *leaseWaitCut) Unwrap() error { return e.cause }\n", "open error) (*os.File, error) {\n\tf, err := openReader(ctx, path)\n" +
	"\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn nil, cut\n\t}\n\tif err != nil {\n\t\tinfo, err := os.Lstat(path)\n",
	"\tf, err := openPrivateWriter(ctx, path, flags, mode)\n\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn nil, cut\n\t}\n\tif err != nil {\n\t\tif info, err := os.Lstat(path);",
	"\t\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\t\t// A wait that ctx ended crosses as the value-free cut only.\n\t\t\treturn fmt.Errorf(\"local cell %s: %s failed: %w\", operation, step, cut)\n\t\t}\n" +
		"\t\treturn fmt.Errorf(\"local cell %s: %s failed\", operation, step)\n"},
	"update_fence.go": {"\tf, err := openRegular(ctx, path, refused, refused, refused)\n\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn cut\n\t} else if err != nil {\n\t\treturn refused\n\t}\n",
		"\tif err := read(path, &fence); errors.As(err, new(*leaseWaitCut)) {\n\t\treturn nil, err\n\t} else if err != nil || !fence.valid() {\n\t\treturn nil, errMaintenanceFenceActive\n\t}\n"},
	"checkpoint.go": {"\theld, err := acquireLock(ctx, c.cfg.Root, false)\n\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn err\n\t} else if err != nil {\n\t\treturn nil\n\t}\n"},
	"installer_principal_credentials.go": {"\tf, err := openPrincipalCredentialFile(ctx, path, os.O_RDONLY, 0)\n\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn \"\", cut\n" +
		"\t} else if err != nil {\n\t\treturn \"\", ErrLocalPrincipalCredentialsRefused\n\t}\n", "\t\tvalue, err := c.credentialPassword(ctx, m, purpose)\n" +
		"\t\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\t\treturn cut\n\t\t} else if err != nil || seen[value] {\n\t\t\treturn ErrLocalPrincipalCredentialsRefused\n\t\t}\n"},
	"lifecycle.go": {"data, err := readRegular(ctx, openPostgresReader, postmasterBounded, c.path(\"pg\", \"postmaster.pid\"), unreadable, unreadable, unreadable)\n" +
		"\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn cut\n\t}\n\tif err != nil {\n\t\treturn unreadable\n\t}\n"},
	"reinstall.go": {"c.path(\"pg\", \"PG_VERSION\"),\n\t\terrReinstallState, errReinstallState, errReinstallState)\n\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n" +
		"\t\treturn cut\n\t} else if err != nil {\n\t\treturn errReinstallState\n\t}\n"}}

// LC-LEASE-2C2's lease_wait_detached: R3's mark (files.go) and the wait's reader
// (files_other.go), each exactly once; leaseWaitDetached and its key named only
// there and once in each released verb, its first statement; no declaration
// that holds a context and is reached only from the released verbs (R4) holds
// a placeholder: leaseWaitReleased, which the census also holds to its callers'
// own context (G2, G5), and with 2D leaseWaitDetachedHeld.
var leaseWaitDetachedTexts = map[string][]string{"files.go": {"type leaseWaitDetachedKey struct{}\n",
	"func leaseWaitDetached(ctx context.Context) context.Context {\n\treturn context.WithValue(ctx, leaseWaitDetachedKey{}, true)\n}\n"},
	"files_other.go": {"func leaseWaitDone(ctx context.Context) <-chan struct{} {\n\tif ctx.Value(leaseWaitDetachedKey{}) != nil {\n\t\treturn nil\n\t}\n\treturn ctx.Done()\n}\n"}}

// LC-LEASE-2E6-F1: the two step loops whose bindings end with the operation carry
// its own context into each step's, once, by these texts and these helpers.
var leaseWaitCarried = []string{"lifecycle.go:(*Cell).Start", "reinstall.go:(*Cell).reinstallLocked"}
var leaseWaitCarryTexts = map[string]string{"lifecycle.go": "defer cancel()\n\t\t\tstepCtx = withBindOperation(stepCtx, ctx)\n", "reinstall.go": "defer cancel()\n\t\t\tstepCtx = withBindOperation(stepCtx, ctx)\n",
	leaseWaitUpdateContextFile: "type updateOperationKey struct{}\n\n// WithUpdateOperation carries the update's operation context through a work or step context.\n" +
		"func WithUpdateOperation(ctx, operation context.Context) context.Context {\n\treturn context.WithValue(ctx, updateOperationKey{}, operation)\n}\n\n" +
		"func updateOperation(ctx context.Context) context.Context {\n\tif operation, ok := ctx.Value(updateOperationKey{}).(context.Context); ok {\n\t\treturn operation\n\t}\n\treturn ctx\n}\n",
	"update_dispose_linux.go": "return use(&updateDisposalSession{ctx: ctx,",
	"update_copy_linux.go":    "c := updateCopySession{ctx: ctx,",
	"service_boot.go": "type bindOperationKey struct{}\n\n// Nothing nests: a step loop run inside another's step would carry its own\n" +
		"// operation, the outer step's context, over the outer one, so its bindings\n// would end at the outer step's deadline (LC-LEASE-2E7, n3).\n" +
		"func withBindOperation(step, operation context.Context) context.Context {\n\treturn context.WithValue(step, bindOperationKey{}, operation)\n}\n\n" +
		"// bindOperation is the operation's context that ctx carries, else ctx itself.\nfunc bindOperation(ctx context.Context) context.Context {\n" +
		"\tif operation, ok := ctx.Value(bindOperationKey{}).(context.Context); ok {\n\t\treturn operation\n\t}\n\treturn ctx\n}\n"}

const leaseWaitUpdateContextFile = "update_context_linux.go"
const leaseWaitPhysicalFile = "update_physical_read_linux.go"
const leaseWaitSettlementSite = updateSettlementSourceFile + ":" + updateSettlementOwner
const leaseWaitForwardSite = updateForwardSourceFile + ":(*updateCommandScope)."
const leaseWaitSwitchPortSite = updateSwitchPortSourceFile + ":(*updateCommandScope)."
const leaseWaitPhysicalSession = "disposal := updateDisposalSession{ctx: ctx, store: *store, parent: parent, prep: prep}"
const leaseWaitPhysicalTicketReader = "(&updateCopySession{ctx: ctx, dir: parent}).readCopyMember(updateMoveTicketName, updateStoreMaxBytes, nil)"
const updatePrivatePGOriginSite = updatePrivatePGOriginFile + ":" + updatePrivatePGOriginOwner
const updateMigrationAttemptSite = updateMigrationAttemptFile + ":" + updateMigrationAttemptOwner
const updateMigrationReadSite = updateMigrationAttemptFile + ":(updateStore).checkUpdateMigrationStart"
const updateMigrationReceiveSite = "update_process_linux.go:" + updateMigrationReceiver
const updateMigrationJoinSite = updateMigrationAttemptFile + ":(updateStore).runUpdateMigration"
const updateMigrationDepartureSite = updateMigrationAttemptFile + ":(updateStore).proveUpdateMigrationDeparture"
const updateMigrationSessionsFile = "update_prole_linux.go"
const updateMigrationSessionsSite = updateMigrationSessionsFile + ":(updateStore).waitUpdateMigrationSessions"
const updateMigrationPollSite = updateMigrationSessionsFile + ":pollUpdateMigrationSessions"
const updateHealthSite = updateHealthFile + ":" + updateHealthOwner
const updateHealthExchangeSite = updateHealthFile + ":" + updateHealthExchangeOwner
const updateHealthBindingOwner = "(updateStore).readUpdateHealthBinding"
const updateHealthBindingSite = updateHealthFile + ":" + updateHealthBindingOwner
const updateHealthProgressOwner = "(updateStore).readUpdateHealthProgress"
const updateHealthProgressSite = updateHealthFile + ":" + updateHealthProgressOwner
const updateHealthEndpointSite = updateHealthFile + ":checkUpdateHealthEndpoint"
const updateHeldProgressSite = updateMigrationAttemptFile + ":(updateStore).checkHeldUpdateProgress"
const updateHeldEventSite = updateMigrationAttemptFile + ":(updateStore).appendHeldUpdateEvent"
const updateHealthDeliveryContext = "deliveryCtx, cancelDelivery := context.WithDeadline(ctx, proof.delivery)"
const updateHealthHoldContext = "holdCtx, cancelHold := context.WithDeadline(ctx, proof.hold)"
const updateHealthSQLContext = "sqlCtx, cancelSQL := context.WithTimeout(holdCtx, s.cell.cfg.Timeout)"
const updateHealthGateContext = "gateCtx, cancelGate := context.WithDeadline(updateOperation(ctx), proof.hold)"
const updateHealthExchangeContext = "exchangeCtx, cancel := context.WithTimeout(ctx, limit)"

const (
	leaseWaitBudgetFile        = "update_budget_linux.go"
	leaseWaitBudgetApproval    = leaseWaitBudgetFile + ":(*updateCommandScope).approveUpdateBudget"
	leaseWaitBudgetMeasurement = leaseWaitBudgetFile + ":(*updateCommandScope).measureUpdateBudgetWith"
	leaseWaitBudgetWork        = leaseWaitBudgetFile + ":(*updateCommandScope).checkUpdateWorkRoom"
	leaseWaitBudgetSettlement  = leaseWaitBudgetFile + ":(updateStore).readUpdateSettlementRoom"
	leaseWaitBudgetRoom        = leaseWaitBudgetFile + ":(updateStore).readUpdateBudgetRoom"
	leaseWaitBudgetForward     = leaseWaitBudgetFile + ":(updateStore).readUpdateForwardBudgetRoom"
	leaseWaitBudgetOpen        = "s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {\n\t\tif beforeAllocation {"
	leaseWaitBudgetCheck       = "\n\t\treturn err\n\t})\n\tif err != nil {\n\t\treturn updateBudgetShortage{}, err\n\t}\n\tif !s.checkUpdateStore(ctx)"
)

// List the immediate destination of every OPERATION read in source order.
var leaseWaitUpdateContextReaders = map[string]string{
	leaseWaitBudgetSettlement:                                    "s.readUpdateBudgetRoom(updateOperation(ctx))",
	"update_event_linux.go:(updateStore).continueUpdateProgress": "ctx = updateOperation(ctx)",
	updateMigrationAttemptSite:                                   "operation := updateOperation(ctx)",
	updateMigrationDepartureSite:                                 "operation := updateOperation(ctx)",
	updateHeldProgressSite:                                       "operation := updateOperation(ctx)",
	updateHealthSite:                                             "context.WithDeadline(updateOperation(ctx))",

	"update_claim.go:(updateStore).writeUpdateStageClaim":            "ctx = updateOperation(ctx)",
	"update_claim.go:(updateStore).writeUpdateStageTicket":           "ctx = updateOperation(ctx)",
	"update_claim.go:(updateStore).advanceUpdateStageTicket":         "ctx = updateOperation(ctx); ctx = updateOperation(ctx)",
	"update_claim.go:(updateStore).consumeUpdateStageClaim":          "ctx = updateOperation(ctx)",
	"update_claim.go:(updateStore).settleUpdateStageOpener":          "s.cell.settleUpdateLog(updateOperation(ctx))",
	"update_claim.go:(updateStore).settleUpdateStageTicket":          "ctx = updateOperation(ctx)",
	"update_claim.go:(updateStore).sweepUpdateStageTemporary":        "ctx = updateOperation(ctx)",
	"update_cold_linux.go:(updateColdSource).checkUpdateColdHolds":   "operation := updateOperation(ctx)",
	"update_copy_linux.go:(*updateCopySession).fill":                 "c.ctx = updateOperation(c.ctx)",
	"update_copy_linux.go:(*updateCopySession).giveBack":             "c.ctx = updateOperation(ctx)",
	"update_evidence.go:(*Cell).collectUpdateEvidence":               "hold.RevalidatePair(updateOperation(ctx)); hold.RevalidatePair(updateOperation(ctx))",
	"update_evidence.go:(*Cell).joinUpdateEvidence":                  "hold.RevalidatePair(updateOperation(ctx)); hold.RevalidatePair(updateOperation(ctx)); hold.RevalidatePair(updateOperation(ctx))",
	"update_evidence.go:(updateStore).readUpdateEvidence":            "hold.RevalidatePair(updateOperation(ctx))",
	"update_evidence.go:(*Cell).readUpdateIdleEvidence":              "hold.RevalidatePair(updateOperation(ctx)); hold.RevalidatePair(updateOperation(ctx))",
	"update_log.go:(*Cell).changeUpdateLog":                          "hold.RevalidatePair(updateOperation(ctx)); ctx = updateOperation(ctx)",
	"update_log.go:(*updateStore).openUpdateLog":                     "ctx = updateOperation(ctx)",
	"update_log.go:(updateStore).publishUpdateMaintenance":           "ctx = updateOperation(ctx)",
	"update_log.go:(updateStore).settleUpdateStoreRecord":            "ctx = updateOperation(ctx)",
	"update_owner.go:(*Cell).readUpdateStableOwner":                  "hold.RevalidatePair(updateOperation(ctx)); hold.RevalidatePair(updateOperation(ctx))",
	"update_pgdepart_linux.go:(updateStore).checkUpdatePGDeparture":  "ctx = updateOperation(ctx)",
	updatePGDepartureFile + ":(updateStore).departUpdatePostgres":    "ctx = updateOperation(ctx)",
	"update_permit.go:(updateStore).beginUpdatePermit":               "ctx = updateOperation(ctx)",
	"update_port_linux.go:(*Cell).withUpdateStore":                   "scope.checkCommandScope(updateOperation(ctx))",
	"update_port_linux.go:(*updateCommandScope).checkCommandScope":   "operation := updateOperation(ctx); operation = updateOperation(s.ctx); updateOperation(parent)",
	"update_postgres_linux.go:(updateStore).prepareUpdatePGProfile":  "dirCtx = updateOperation(ctx)",
	updatePrivatePGOriginSite:                                        "ctx = updateOperation(ctx)",
	"update_process_linux.go:updateProcessHolds":                     "op := updateOperation(ctx)",
	"update_progress.go:(*Cell).settleUpdateProgress":                "ctx = updateOperation(ctx)",
	"update_progress.go:(updateStore).appendUpdateProgress":          "ctx = updateOperation(ctx)",
	"update_reap.go:(updateStore).removeUpdateCounterPending":        "ctx = updateOperation(ctx)",
	"update_reap.go:(updateStore).removeUpdateReapMember":            "ctx = updateOperation(ctx)",
	"update_reserve_linux.go:(updateStore).createUpdateReserve":      "recordCtx := updateOperation(ctx)",
	"update_reserve_linux.go:(updateStore).shrinkUpdateReserve":      "r.syncReserveWorking(updateOperation(ctx))",
	"update_reserve_linux.go:(updateStore).useUpdateReserve":         "ctx = updateOperation(ctx)",
	"update_store.go:(*updateStore).publishUpdatePreparation":        "ctx = updateOperation(ctx)",
	"update_store.go:(*updateStore).spendUpdateGeneration":           "operation := updateOperation(ctx)",
	"update_store.go:(updateStore).checkReadUpdateStore":             "operation := updateOperation(ctx)",
	"update_store.go:(updateStore).ensureUpdateStoreRecord":          "ctx = updateOperation(ctx)",
	"update_store.go:(updateStore).observeUpdatePreparation":         "ctx = updateOperation(ctx)",
	"update_store.go:(updateStore).useUpdateSQL":                     "ctx = updateOperation(ctx)",
	"update_store.go:(updateStore).writeUpdateStoreRecord":           "ctx = updateOperation(ctx)",
	"update_terminal.go:(updateStore).advanceUpdateTerminal":         "ctx = updateOperation(ctx)",
	leaseWaitSettlementSite:                                          "ctx = updateOperation(ctx)",
	leaseWaitForwardSite + "finishCommandForward":                    "ctx = updateOperation(ctx)",
	leaseWaitForwardSite + "appendCommandSwitchCommit":               "s.store.continueUpdateProgress(updateOperation(ctx))",
	leaseWaitForwardSite + "readCommandForwardRoom":                  "ctx = updateOperation(ctx)",
	"update_witness_linux.go:(updateStore).publishUpdateCopyWitness": "c.ctx = updateOperation(c.ctx)",
}

const leaseWaitStartingHoldCheck = `{
	if h == nil || root != h.root { return lockfile.ErrUnsafe }
	return h.guard.RevalidateAt(ctx, root, ".service-host.lock")
}`

// Pin each admission beside its first effect, and preserve the work context for
// separate publications and productive steps.
var leaseWaitUpdateContextPins = map[string][]string{
	leaseWaitForwardSQL: {
		leaseWaitForwardSQLLoginContext,
		leaseWaitForwardSQLRecordContext,
	},
	leaseWaitBudgetApproval: {
		`stage, err := measure(ctx, block)`,
		`reader := updateCopySession{ctx: ctx, dir: root}
		manifest, err := reader.readCopyMember("manifest.json", updateStoreMaxBytes, &expected)`,
	},
	leaseWaitBudgetSettlement: {
		`return s.readUpdateBudgetRoom(updateOperation(ctx), key, due, false, release, nil)`,
	},
	leaseWaitBudgetRoom: {
		`s.withUpdateReserve(ctx, key, false,`,
		`tree, err := measure(r.block)`,
	},
	leaseWaitBudgetForward: {
		`, key, false, func(r *updateReserveSession, seen updateReserveState)`,
	},
	"update_custody_linux.go:(updateStore).settleUpdateCustody": {
		`c := updateCopySession{ctx: ctx,`,
	},
	"update_copy_linux.go:(*updateCopySession).makeDirectory": {
		`if err := c.giveBack(need.copyBytes, parent, nil); err != nil { return err }
		return c.effect("mkdir", parent, nil,`,
	},
	"update_claim.go:(updateStore).settleUpdateStageOpener": {
		`log, err := s.cell.readUpdateLog(ctx)
		if err != nil || log.updateID != operation || log.pending == nil || log.competing || log.tornTail || ctx.Err() != nil {
			return false
		}
		_, err = s.cell.settleUpdateLog(updateOperation(ctx),`,
	},
	"update_claim.go:(updateStore).writeUpdateStageClaim": {
		`if !s.settleUpdateStageOpener(ctx, c.Operation) { return errUpdateStageClaim }
		ctx = updateOperation(ctx)
		defer func() { s.hold.failUpdatePublication(err) }()`,
	},
	"update_claim.go:(updateStore).writeUpdateStageTicket": {
		`if !s.settleUpdateStageOpener(ctx, t.Operation) { return errUpdateStageClaim }
		ctx = updateOperation(ctx)
		dir := s.cell.path("journal", "updates", "tickets")`,
	},
	"update_claim.go:(updateStore).settleUpdateStageTicket": {
		`if err := ctx.Err(); err != nil { return update.StageMember{}, err }
		ctx = updateOperation(ctx)
		defer func() { s.hold.failUpdatePublication(err) }()
		name := "ticket-" + m.Ticket.ID`,
	},
	"update_claim.go:(updateStore).consumeUpdateStageClaim": {
		`m.Ticket != nil || ctx.Err() != nil {
			return errUpdateStageClaim
		}
		ctx = updateOperation(ctx)
		path := s.updateStageClaimPath(c)`,
	},
	"update_claim.go:(updateStore).sweepUpdateStageTemporary": {
		`step != update.StageSweep || ctx.Err() != nil {
			return errUpdateStageClaim
		}
		ctx = updateOperation(ctx)
		effect, removed := s.removeUpdateStageRecord(`,
	},
	"update_claim.go:(updateStore).advanceUpdateStageTicket": {
		`m, err := s.settleUpdateStageTicket(ctx, o.Object)
		if err != nil { return errUpdateStageClaim }
		if m.Ticket != nil {
			ctx = updateOperation(ctx)
			_, step := update.ClassifyStageClaim(m, o, false)`,
		`if len(m.Claims) != 0 || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
			return errUpdateStageClaim
		}
		ctx = updateOperation(ctx)
		if s.checkUpdateStore(ctx) && syncUpdateJournalDirectory(`,
	},
	"update_cold_linux.go:(updateColdSource).checkUpdateColdHolds": {
		`pairErr := s.hold.RevalidatePair(operation, s.cell.cfg.Root)
		hostErr := s.hostSession.RevalidateHostSession(operation, s.cell.cfg.Root)`,
	},
	"update_copy_linux.go:(*updateCopySession).giveBack": {
		`func() error {
			c.ctx = updateOperation(ctx)
			defer func() { c.ctx = ctx }()
			if err := c.checkCopyHolds(); err != nil { return err }
			return c.checkCopyTarget(parent, file)
		}`,
	},
	"update_copy_linux.go:(*updateCopySession).fill": {
		`data, _ := json.Marshal(c.inventory)
		if err := c.ctx.Err(); err != nil { return err }
		c.ctx = updateOperation(c.ctx)
		defer func() {`,
	},
	"update_log.go:(updateStore).settleUpdateStoreRecord": {
		`if !s.checkUpdateStore(ctx) || ctx.Err() != nil { return errUpdatePartialState }
		ctx = updateOperation(ctx)
		if syncUpdateJournalDirectory(filepath.Dir(path)) == nil {
			if got, err := readUpdateStoreBytes(ctx, path);`,
	},
	"update_log.go:(updateStore).publishUpdateMaintenance": {
		`s.checkUpdateMaintenancePreparation(ctx, prep) != nil || ctx.Err() != nil {
			return errUpdatePartialState
		}
		ctx = updateOperation(ctx)
		settled, err := s.cell.settleUpdateLog(ctx,`,
	},
	"update_log.go:(*Cell).changeUpdateLog": {
		`if (appendLine != "" || current.tornTail) && !check() || ctx.Err() != nil { return updateLog{}, errUpdatePartialState }
		ctx = updateOperation(ctx)
		defer func() { hold.failUpdatePublication(err) }()
		if appendLine != "" {`,
		`after, err := c.observeUpdateLog(ctx, f)`,
	},
	"update_log.go:(*updateStore).openUpdateLog": {
		`if err := ctx.Err(); err != nil { return updateLog{}, err }
		if !ready { return updateLog{}, errUpdatePartialState }
		ctx = updateOperation(ctx)
		defer func() { hold.failUpdatePublication(err) }()
		if ctx.Err() != nil || syncFile(f) != nil`,
		`!checkJournalName(settled.nameFile) || ctx.Err() != nil { return updateLog{}, errUpdatePartialState }
		if n, err := writeUpdateOpenBytes(f, line); err != nil || n != len(line)`,
	},
	"update_permit.go:(updateStore).beginUpdatePermit": {
		`!updateProcessHolds(ctx, s) || ctx.Err() != nil { return errUpdateStoreRecord }
		ctx = updateOperation(ctx)
		if err := os.Mkdir(dir, 0o700);`,
	},
	"update_hold_linux.go:(*Cell).HoldUpdateForStart": {
		`if err == nil { hold.starting = true }
		return hold, err`,
	},
	"update_hold_linux.go:(*Cell).HoldUpdate": {
		`{ return c.holdUpdate(ctx) }`,
	},
	"update_hold_linux.go:(*UpdateHold).takeUpdateMigrationTurn": {
		`{
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.migrationTurnTaken || h.unproved || h.failure != nil || h.lock == nil { return false }
		h.migrationTurnTaken = true
		return true
		}`,
	},
	updateMigrationAttemptSite: {
		`if err := ctx.Err(); err != nil { return updateMigrationAttempt{}, err }
		operation := updateOperation(ctx)`,
		`s.checkHeldUpdateProgress(operation, input.prep, input.plan, input.subject, input.progress, 11, input.start, input.postmaster)`,
		`bound, cancelBound := context.WithTimeout(ctx, w+input.wait)
		defer cancelBound()`,
		`launch, cancelLaunch := context.WithTimeout(bound, w)
		migrator, err := launchUpdateProcess(launch,`,
		`answerCtx, cancelAnswer := context.WithTimeout(bound, input.wait)
		defer cancelAnswer()
		delivery, cancelDelivery := context.WithTimeout(answerCtx, 5*time.Second)`,
		`!s.updateEventHeld(operation) || !updateSQLLive(original, inc, directory, endpoint) || !updateProcessHolds(delivery, s)`,
		`migrator.sendUpdateMigrationGrant(delivery, exchange.line, exchange.grant, exchange.order)`,
		`exchange.receiveUpdateMigrationAnswer(answerCtx)`,
		`err != nil || !s.updateEventHeld(operation) || !updateProcessHolds(ctx, s)`,
	},
	updateHeldProgressSite: {
		`operation := updateOperation(ctx)`,
		`s.readUpdateAttempts(operation, subject, seen, false)`,
		`s.updatePrivatePGOrigin(operation, subject, seen, facts, &original)`,
	},
	updateHeldEventSite: {
		`if err != nil || !s.updateEventHeld(ctx) { return errUpdateProgress }
		if err := s.appendUpdateProgress(ctx,`,
	},
	updateHealthSite: {
		updateHealthDeliveryContext,
		updateHealthHoldContext,
		updateHealthSQLContext,
		updateHealthGateContext,
		"s.checkHeldUpdateProgress(ctx, input.prep, input.plan, input.subject, input.progress, 12,",
		"s.appendHeldUpdateEvent(ctx, input.subject, &head, updateActivated, updateTxnStarted,",
		"launchUpdateProcess(deliveryCtx, s, proof.server.intent,",
		"launchUpdateProcess(deliveryCtx, s, proof.worker.intent,",
		"checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, server,",
		"checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, worker,",
		"s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateActivated, updateTxnCompleted,",
		"s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateHealthVerified, updateTxnStarted,",
		"s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, server,",
		"s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, worker,",
		"s.recordUpdateSQL(sqlCtx,",
		"s.appendHeldUpdateEvent(holdCtx, input.subject, &head, updateHealthVerified, updateTxnCompleted,",
		"s.readUpdateHealthBinding(gateCtx,",
		"probe.NewSwitchGate(gateCtx,",
	},
	updateHealthEndpointSite: {
		updateHealthExchangeContext,
		"process.checkUpdateProofEndpoint(exchangeCtx,",
	},
	updateHealthExchangeSite: {
		updateHealthExchangeContext,
		"!updateProcessHolds(exchangeCtx, s)",
		"process.sendUpdateProofGrant(exchangeCtx,",
		"role.line.ReceiveAnswer(exchangeCtx)",
	},
	updateHealthBindingSite: {
		"s.readUpdateHealthProgress(ctx, subject, 16)",
	},
	updateHealthProgressSite: {
		"s.cell.readUpdateLog(ctx)",
		"s.cell.settleUpdateProgress(ctx, s.hold,",
	},
	updateMigrationReadSite: {
		`read, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
		defer cancel()`,
		`connectUpdatePG(read, directory, config, p, filepath.Dir(endpoint), start.inventory.system, false)`,
	},
	updateMigrationReceiveSite: {
		`return l.line.ReceiveMigrationAnswer(ctx)`,
	},
	updateMigrationJoinSite: {
		`attempt, departed, err := s.proveUpdateMigrationDeparture(ctx, input)`,
		`if !s.updateEventHeld(ctx) {
			return updateMigrationProofLogin{}, errUpdateMigration
		}
		measured, reason :=`,
		`if reason != "measured_as_approved" || len(measured) == 0 || !s.updateEventHeld(ctx) {
			return updateMigrationProofLogin{}, errUpdateMigration
		}
		loginCtx, cancelLogin := context.WithTimeout(ctx, s.cell.cfg.Timeout)`,
		`password, err := s.createUpdateProofRole(loginCtx, input.start, attempt.postmaster, input.incarnation, expires)`,
		`if !s.updateEventHeld(ctx) {
			return updateMigrationProofLogin{}, errUpdateMigration
		}
		kind, body, err :=`,
		`if err != nil {
			return updateMigrationProofLogin{}, errUpdateProgress
		}
		head := input.progress.progress.head
		if err := s.appendHeldUpdateEvent(ctx,`,
	},
	updateMigrationDepartureSite: {
		`attempt, err := s.runUpdateMigrationAttempt(ctx, input)
		if err != nil { return updateMigrationAttempt{}, 0, err }`,
		`exitCtx, cancelExit := context.WithTimeout(ctx, s.cell.cfg.Timeout)
		err = attempt.migrator.waitUpdateNaturalExit(exitCtx)
		cancelExit()
		if err != nil || !s.updateEventHeld(ctx) {
			return updateMigrationAttempt{}, 0, errUpdateMigration
		}
		operation := updateOperation(ctx)`,
		`facts, err := s.readUpdateAttempts(operation, input.subject, input.progress, false)
		if err != nil || !s.updateEventHeld(ctx) {
			return updateMigrationAttempt{}, 0, errUpdateMigration
		}`,
		`if !s.observeUpdateMigrationExit(operation, attempt.migrator.intent.Scope, attempt.postmaster, attempt.migrator, facts).migrationGone || !s.updateEventHeld(ctx) {
			return updateMigrationAttempt{}, 0, errUpdateMigration
		}
		sessionCtx, cancelSession := context.WithTimeout(ctx, s.cell.cfg.Timeout)`,
		`if err := s.waitUpdateMigrationSessions(sessionCtx, input.start, attempt.postmaster, input.incarnation); err != nil || !s.updateEventHeld(sessionCtx) {
			return updateMigrationAttempt{}, 0, errUpdateMigration
		}
		return attempt, update.MigrationFirstAttemptDeparted, nil`,
	},
	updateMigrationSessionsSite: {
		`return s.withUpdateProofAdmin(ctx, start, p, inc, true,`,
		`return pollUpdateMigrationSessions(ctx, live, func(ctx context.Context) *pgconn.Result`,
		`return session.ExecParams(ctx, updateMigrationSessionsClear,`,
	},
	updateMigrationPollSite: {
		`if ctx.Err() != nil || !live() { return errUpdateProofRole }
		row := inquire(ctx)`,
		`if !live() || ctx.Err() != nil || row.Err != nil`,
		`case <-ctx.Done():`,
	},
	"update_port_linux.go:(*Cell).WithCommandUpdate": {
		`if hold == nil || hold.starting || use == nil || missingUpdateColdHold(installation) || missingUpdateColdHold(host) {
			return errUpdateStoreScope
		}`,
		`return c.withUpdateStore(ctx, hold, installation, host, "", func(scope *updateCommandScope) error {
			return use(port.Local{ Recovery: port.Recovery{
				ReadPrefix: scope.readCommandPrefix, Normalize: scope.normalizeCommandOpening, ReadPhysical: scope.readCommandPhysical, Settle: scope.settleCommandUpdate, Forward: scope.forwardCommandUpdate,
				ReadTargetVersions: scope.readCommandTargetVersions, UseTarget: scope.useCommandTarget,
				DecideAbort: scope.decideCommandAbort, BackOut: scope.backOutCommandAbort, DisposeAbortReserve: scope.releaseCommandAbort,
				ReadSwitch: scope.readCommandSwitch,
			}, ReadFinal: scope.readCommandFinal,
				ReadClaims: scope.readCommandClaims, ReadVolume: scope.readCommandVolume, ReadSource: scope.readUpdateSource,
				WriteStageClaim: scope.writeCommandStageClaim, IssueStageTicket: scope.issueCommandStageTicket, SettleStageTicket: scope.settleCommandStageTicket,
				SweepStageRecord: scope.sweepCommandStageRecord, ConsumeStageClaim: scope.consumeCommandStageClaim, AdvanceStageTicket: scope.advanceCommandStageTicket,
				StartCopy: scope.startCommandCopy, CheckCopyRoom: scope.checkCommandCopyRoom, CopyCold: scope.copyCommandCold, CheckStageRoom: scope.checkCommandStageRoom,
				CheckSweptRoom: scope.checkCommandSweptRoom, FinishCopy: scope.finishCommandCopy, CheckMigrationRoom: scope.checkCommandMigrationRoom, CheckColdSource: scope.recheckCommandSource,
				Room: scope.readCommandRoom, MeasureTarget: scope.measureCommandTarget, StartCandidate: scope.startCommandCandidate, MigrateCandidate: scope.migrateCommandCandidate,
				ProveCandidate: scope.proveCommandCandidate,
				Reap: scope.reapCommandPreparations, Prepare: scope.prepareCommandUpdate, Open: scope.openCommandUpdate, Begin: scope.beginCommandUpdate, Quiesce: scope.quiesceCommandUpdate,
				AdmitCold: func(work context.Context, registration func(context.Context) (string, string, error)) error {
					adapter, _ := NewServiceAdapter().(*systemdUserAdapter)
					return scope.admitUpdateCold(work, adapter, registration)
				},
			})
		})`,
	},
	updateStartingHoldFile + ":(*Cell).WithStartingUpdate": {
		`if c == nil || hold == nil || !hold.starting || guard == nil || expectedID == "" || use == nil {
			return errUpdateStoreScope
		}`,
		`authority := &startingUpdateHold{root: c.cfg.Root, guard: guard, pair: hold, starting: true}
		return c.withUpdateStore(ctx, hold, authority, authority, expectedID, func(scope *updateCommandScope) error {
			return use(port.Recovery{
				ReadPrefix: scope.readCommandPrefix, Normalize: scope.normalizeCommandOpening, ReadPhysical: scope.readCommandPhysical, Settle: scope.settleCommandUpdate, Forward: scope.forwardCommandUpdate,
				ReadTargetVersions: scope.readCommandTargetVersions, UseTarget: scope.useCommandTarget,
				DecideAbort: scope.decideCommandAbort, BackOut: scope.backOutCommandAbort, DisposeAbortReserve: scope.releaseCommandAbort,
				ReadSwitch: scope.readCommandSwitch,
			})
		})`,
	},
	updateStartingHoldFile + ":(*startingUpdateHold).RevalidateInstallation": {leaseWaitStartingHoldCheck},
	updateStartingHoldFile + ":(*startingUpdateHold).RevalidateHostSession":  {leaseWaitStartingHoldCheck},
	"update_port_linux.go:(*Cell).withUpdateStore": {
		`if c == nil || missingUpdateColdHold(ctx) { return errUpdateStoreScope }
		if err := ctx.Err(); err != nil { return err }`,
		`if !hold.mu.TryLock() { return errUpdateCommandUnavailable }
		if hold.commandReserved {
			hold.mu.Unlock()
			return errUpdateCommandUnavailable
		}
		hold.commandReserved = true
		hold.mu.Unlock()
		defer func() {
			hold.mu.Lock()
			hold.commandReserved = false
			hold.mu.Unlock()
		}()`,
		`if expectedID != "" && expectedID != s.scope.InstallationID { return errUpdateStoreScope }
		s.installation = installation
		s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: hold, installationID: s.scope.InstallationID, hostSession: host})`,
		`scope := &updateCommandScope{store: &s, ctx: ctx}
		if err := scope.checkCommandScope(ctx); err != nil { return err }
		defer func() {`,
		`scope.mu.Lock()
		scope.closed = true
		scope.sourceAdmission = nil
		scope.preparation = nil
		scope.quietProfile = nil
		scope.landing = nil
		reader := scope.reader
		scope.mu.Unlock()
		if reader != nil { <-reader }
		scope.closeCommandCandidate()
		if err := scope.checkCommandScope(updateOperation(ctx)); result == nil {
			result = err
			if result == nil && scope.failed { result = errUpdateStoreScope }
		}
		}()
		return use(scope)`,
	},
	"update_port_linux.go:(*updateCommandScope).checkCommandScope": {
		`if s.store.hold.PublicationUnproved() || s.store.cold == nil { return errUpdateStoreScope }
		operation := updateOperation(ctx)
		if s.store.hold.starting { operation = updateOperation(s.ctx) } else if err := s.ctx.Err(); err != nil {
			parent := &struct{ context.Context }{s.ctx}
			if updateOperation(parent) == parent { return err }
		}
		if !s.store.checkUpdateStore(operation) { return errUpdateStoreScope }
		return ctx.Err()`,
	},
	"update_port_linux.go:(*updateCommandScope).withCommandRead": {
		`if missingUpdateColdHold(ctx) { return errUpdateStoreScope }
		s.mu.Lock()
		if s.closed || s.failed || s.reader != nil {
			s.mu.Unlock()
			return errUpdateCommandUnavailable
		}
		reader := make(chan struct{})
		s.reader = reader
		s.mu.Unlock()
		checked := false
		defer func() {
			s.mu.Lock()
			s.failed = !checked
			if s.closed && result == nil { result = errUpdateCommandUnavailable }
			s.reader = nil
			close(reader)
			s.mu.Unlock()
		}()`,
		`if err := s.checkCommandScope(ctx); err != nil {
			checked = err != errUpdateStoreScope
			return err
		}
		defer func() {
			if err := s.checkCommandScope(ctx); err != nil {
				checked = err != errUpdateStoreScope
				result = err
				return
			}
			checked = true
		}()
		return read()`,
	},
	"update_postgres_linux.go:(updateStore).runUpdatePostgres": {
		`recovering := gone != nil
		limit := s.cell.cfg.Timeout
		if recovering { limit = updatePGRecoveryReadyLimit }
		startCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()`,
	},
	"update_postgres_linux.go:(updateStore).prepareUpdatePGProfile": {
		`dirCtx := ctx
		if !recovering {
			if err := ctx.Err(); err != nil { return err }
			dirCtx = updateOperation(ctx)
			if err := os.Mkdir(name, 0o700);`,
		`if !updateProcessHolds(dirCtx, s) { return errUpdateStoreScope }
		if syncUpdateJournalDirectory(filepath.Dir(name))`,
	},
	"update_postgres_linux.go:(updateStore).waitUpdatePG": {
		`if started != 0 {
			connectCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
			id, sqlStart, err := connectUpdatePG(connectCtx, socket, config, process, filepath.Join(filepath.Dir(filepath.Dir(dir)), updatePGConfigDir), system, recovering)
			cancel()
			if err == nil {`,
	},
	"update_postgres_linux.go:dialUpdatePG": {
		`dialer := net.Dialer{}
		if err := ctx.Err(); err != nil { return nil, id, err }
		conn, err := dialer.DialContext(ctx,`,
	},
	"update_postgres_linux.go:withUpdatePGSession": {
		`if used.Swap(true) || ctx.Err() != nil { return nil, errUpdatePGLogin }
		return conn, nil`,
	},
	"update_pgdepart_linux.go:(updateStore).checkUpdatePGDeparture": {
		`if err := ctx.Err(); err != nil { return updatePGDeparture{}, err }
		ctx = updateOperation(ctx)`,
		`d := updatePGDeparture{store: s, operation: ctx,`,
		`s.withUpdateOperation(ctx, in.subject.key,`,
		`view, err := d.readUpdatePGDeparture(ctx, parent, prep)`,
		`check := func() bool {
			seen, err := d.readUpdatePGDeparture(ctx, parent, prep)
			return err == nil && seen == view
		}`,
		`s.syncUpdateDisposalRecord(ctx, parent, updateAbortName, view.abort, check)`,
	},
	"update_pgdepart_linux.go:(updatePGDeparture).recheckUpdatePGDeparture": {
		`if err := ctx.Err(); err != nil { return err }`,
		`ctx = d.operation`,
		`d.store.withUpdateOperation(ctx, d.input.subject.key,`,
		`d.readUpdatePGDeparture(ctx, parent, prep)`,
	},
	"update_pgdepart_linux.go:(updatePGDeparture).readUpdatePGDeparture": {
		`d.readUpdatePGDepartureProgress(ctx, parent, prep)`,
		`in.readSelection(ctx)`,
		`s.readUpdateDisposalRecords(ctx, parent, prep)`,
		`readUpdatePermits(ctx, s.scope.Root, d.scope)`,
		`d.updatePGDepartureHeld(ctx)`,
	},
	"update_pgdepart_linux.go:(updatePGDeparture).readUpdatePGDepartureProgress": {
		`d.updatePGDepartureHeld(ctx)`,
		`s.readUpdatePreparationSet(ctx, dir)`,
		`readUpdateStoreBytes(ctx, s.cell.path("journal", "maintenance.json"))`,
		`s.cell.readUpdateLog(ctx)`,
		`s.cell.observeUpdateProgress(ctx, log, in.subject)`,
	},
	"update_pgdepart_linux.go:(updatePGDeparture).updatePGDepartureHeld": {
		`updateProcessHolds(ctx, s) && !s.hold.PublicationUnproved()`,
	},
	updatePGDepartureFile + ":(updateStore).departUpdatePostgres": {
		`if err := ctx.Err(); err != nil { return result, err }
		ctx = updateOperation(ctx)`,
		`s.checkUpdatePGDeparture(ctx, in)`,
		`s.proveUpdateRestrictedExit(ctx, d.scope, d.reason, d.expected)`,
		`facts, err := d.readUpdatePGDepartureAttempts(ctx)`,
		`if d.reason == updateExitCommit {
			final = func(ctx context.Context, intent updatePermitIntent, binding updatePermitBinding) bool {
				return d.checkUpdatePGDepartureFinal(ctx, facts, retained, incarnation, intent, binding)
			}
		}`,
		`result.stopped = s.stopUpdatePostgres(ctx, d.scope, d.reason, d.expected, final)
		if result.stopped.restrictedGone`,
		`case d.reason == updateExitCommit && result.stopped.state == updateExitNeedsFinalEvidence:
			seen, err := d.readUpdatePGDepartureAttempts(ctx)`,
		`result.stopped = s.stopUpdatePostgres(ctx, d.scope, d.reason, d.expected, final)
		case d.reason == updateExitAbort`,
		`case d.reason == updateExitAbort && result.stopped.state == updateExitStillThere:
			seen, err := d.readUpdatePGDepartureAttempts(ctx)`,
		`s.hardAbortUpdatePostgres(ctx, d.scope, d.expected)`,
		`d.finishUpdatePGDeparture(ctx, result, facts)`,
	},
	updatePGDepartureFile + ":(updatePGDeparture).readUpdatePGDepartureAttempts": {
		`d.recheckUpdatePGDeparture(ctx)`,
		`d.store.readUpdateAttempts(ctx, d.input.subject, d.input.progress, d.reason == updateExitCommit)`,
		`d.updatePGDepartureHeld(ctx)`,
	},
	updatePGDepartureFile + ":" + updatePGDepartureFinal: {
		`d.recheckUpdatePGDeparture(ctx)`,
		`origin, permitted := s.updatePrivatePGOrigin(ctx, in.subject, in.progress, facts, retained)
		if permitted != last || origin != update.NextExact && origin != update.NextAbsent`,
		`d.readUpdatePGDepartureFinal(ctx, last)`,
		`if origin == update.NextAbsent { return true }`,
		`s.checkUpdateSQLShutdown(ctx, d.scope, *retained, *incarnation) == nil && d.updatePGDepartureHeld(ctx)`,
	},
	updatePGDepartureFile + ":(updatePGDeparture).readUpdatePGDepartureFinal": {
		`d.store.readUpdateFinalSQL(ctx, d.input.subject.key, last.Intent.Attempt)`,
		`d.updatePGDepartureHeld(ctx)`,
	},
	updatePGDepartureFile + ":(updatePGDeparture).finishUpdatePGDeparture": {
		`!maps.Equal(gone.permits, facts.attempts) || !d.updatePGDepartureHeld(ctx)`,
		`d.recheckUpdatePGDeparture(ctx)`,
		`d.readUpdatePGDepartureFinal(ctx, last)`,
		`readUpdatePermits(ctx, d.store.scope.Root, d.scope)`,
		`!maps.Equal(permits, gone.permits) || !d.updatePGDepartureHeld(ctx)`,
	},
	"update_process_linux.go:updateProcessHolds": {
		`return s.checkUpdateStore(op) && s.hold.RevalidatePair(op, s.cell.cfg.Root) == nil && ctx.Err() == nil`,
	},
	updatePrivatePGOriginSite: {
		`if ctx.Err() != nil { return 0, none }
		ctx = updateOperation(ctx)
		if s.cold == nil || s.cold.cell != s.cell || s.cold.hold != s.hold || s.cold.installationID != s.scope.InstallationID || !updateProcessHolds(ctx, s)`,
		`err := s.withUpdateOperation(ctx, subject.key,`,
		`!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) { return errUpdateStoreScope }`,
		`current, err := readUpdatePermits(ctx, s.scope.Root, scope)`,
		`seen, parent, err := survey.look(ctx, facts.full.PID)`,
		`s.hold.mu.Lock()
		stamp = s.hold.privatePGPermission
		s.hold.mu.Unlock()`,
		`if !s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) || !updateProcessHolds(ctx, s) { return errUpdateStoreScope }`,
	},
	"update_process_linux.go:launchUpdateProcess": {
		`launchCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
		defer cancel()`,
		`cmd.SysProcAttr = &syscall.SysProcAttr{PidFD: &pidfd, Setpgid: true}`,
		`binding, err := s.writeUpdatePermit(launchCtx, intent, updatePermitBinding{`,
		`step("bound")
		if !updateProcessHolds(launchCtx, s) { return p, errUpdateStoreScope }
		step("rechecked")
		if launchCtx.Err() != nil { return p, errUpdateProcessUnverified }
		grant.Permission, err = s.writeUpdatePermit(launchCtx,`,
		`grant.Permission, err = s.writeUpdatePermit(launchCtx, intent, updatePermitPermission{Binding: binding})
		if err != nil { return p, errUpdateProcessUnverified }
		if isUpdatePGPermitRole(intent.Role) {
			s.hold.mu.Lock()
			s.hold.privatePGPermission = grant.Permission
			s.hold.mu.Unlock()
		}
		step("permitted")`,
		`step("permitted")
		packet, _ = json.Marshal(grant)
		if !updateProcessHolds(launchCtx, s) { return p, errUpdateStoreScope }
		if n, err := permit.Write(packet);`,
	},
	"update_process_linux.go:(updateLaunchedProcess).waitUpdateNaturalExit": {
		`waitCtx, cancel := context.WithTimeout(ctx, p.timeout)
		defer cancel()`,
	},
	"update_evidence.go:(updateStore).readUpdateEvidence": {
		`return c.settleUpdateProgress(ctx, hold, log, subject, &s)`,
	},
	"update_progress.go:(*Cell).observeUpdateProgressPrefix": {
		`raw, err := readUpdateStoreBytes(ctx, c.path("journal", "maintenance.json"))`,
	},
	"update_progress.go:(*Cell).settleUpdateProgress": {
		`if store == nil || store.cell != c || hold == nil || store.hold != hold ||
		hold.PublicationUnproved() || !store.checkUpdateStore(ctx) {
			return updateProgressObservation{}, updateLog{}, errUpdatePartialState
		}
		if log.pending == nil && log.updateComplete && subject == (updateTxnSubject{}) {
			settled, err := c.settleUpdateLog(ctx, hold, log, updateLogSuffix{}, store)`,
		`observed, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal || closed)`,
		`if err := ctx.Err(); err != nil { return updateProgressObservation{}, updateLog{}, err }
		ctx = updateOperation(ctx)
		log, err := c.settleUpdateLog(ctx, hold, log, suffix, store)`,
		`seen, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal)
		if !store.checkUpdateStore(ctx) { return updateProgressObservation{}, updateLog{}, errUpdatePartialState }`,
	},
	"update_store.go:(updateStore).readUpdateDisposalProgress": {
		`seen, err := s.cell.observeUpdateProgressPrefix(ctx, log, subject, true)`,
	},
	"update_progress.go:(updateStore).appendUpdateProgress": {
		`if err := ctx.Err(); err != nil { return err }
		ctx = updateOperation(ctx)
		defer func() { s.hold.failUpdatePublication(err) }()
		log, err = s.cell.settleUpdateLog(ctx,`,
		`final, err := s.cell.observeUpdateProgress(ctx, log, subject)`,
	},
	"update_event_linux.go:(updateStore).continueUpdateProgress": {
		`if err := ctx.Err(); err != nil { return err }
		ctx = updateOperation(ctx)`,
		`reader.revision(ctx)`,
	},
	"update_event_linux.go:(updateStore).readUpdateEventLanding": {
		`return l.check(ctx)`,
	},
	"update_reap.go:(updateStore).removeUpdateCounterPending": {
		`!sameUpdateLogFile(view.pendingFile, named) || !s.checkUpdateStore(ctx) || ctx.Err() != nil { return false }
		ctx = updateOperation(ctx)
		if removeUpdateReap(path) != nil || !s.syncUpdateReapDirectory(ctx, parent, view.parent)`,
	},
	"update_reap.go:(updateStore).removeUpdateReapMember": {
		`if !s.checkUpdateStore(ctx) || ctx.Err() != nil { return false }
		ctx = updateOperation(ctx)
		dir, info := filepath.Dir(path), want.dir`,
		`removeUpdateReap(path) != nil || !s.syncUpdateReapDirectory(ctx, dir, info)`,
	},
	"update_reserve_linux.go:(updateStore).useUpdateReserve": {
		`prep, plan, err := s.readUpdatePreparationSet(ctx, dir)
		if err != nil || !reflect.DeepEqual(prep, pinned) || plan.ReserveBlockSize != r.block ||
			!s.checkUpdateStore(ctx) || !r.reserveNamed(parent, dir) { return errUpdateReserveInvalid }`,
		`if settle {
			if err := ctx.Err(); err != nil { return err }
			ctx = updateOperation(ctx)
			r.reserveEffect(ctx, "observe-sync", parent.Sync)`,
	},
	"update_reserve_linux.go:(updateStore).withUpdateReserve": {
		`s.withUpdateOperation(ctx, key, func(parent *os.File, pinned updatePreparation) error {
			return s.useUpdateReserve(ctx, key, parent, pinned, settle, use)
		})`,
	},
	"update_reserve_linux.go:(*updateReserveSession).pinReserveFile": {
		`f, err := openUpdateCapacityEntry(r.dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_NOATIME)`,
	},
	"update_reserve_linux.go:(updateStore).createUpdateReserve": {
		`if err := ctx.Err(); err != nil { return err }
		recordCtx := updateOperation(ctx)
		effect := func(stage string, fn func() error) { r.reserveEffect(recordCtx, stage, fn) }`,
		`got, err := readUpdateStoreBytes(recordCtx, filepath.Join(r.path, updateReserveRecordName))`,
		`for i, name := range updateReserveNames() {
			if r.err != nil { return r.err }
			if err := ctx.Err(); err != nil { return err }
			r.allocateReserveFile(`,
	},
	"update_reserve_linux.go:(updateStore).shrinkUpdateReserve": {
		`if err := ctx.Err(); err != nil { return err }
		return r.syncReserveWorking(updateOperation(ctx), size, want)`,
	},
	"update_reserve_linux.go:(updateStore).inspectUpdateReserve": {
		`, key, false, func(_ *updateReserveSession, observed updateReserveState)`,
	},
	"update_store.go:(updateStore).checkReadUpdateStore": {
		`if s.cell == nil || s.hold == nil || !s.checkStartingHold() { return false }`,
		`if !missingUpdateColdHold(s.installation) && s.installation.RevalidateInstallation(operation, s.scope.Root) != nil {
			s.hold.failUpdatePublication(errUpdateStoreScope)
			return false
		}`,
		`current, err := newUpdateStore(operation, s.cell, s.hold)`,
		`if err != nil || current.scope != s.scope || current.owner != s.owner || privateDir(s.cell.path("journal"), false) != nil { return false }`,
		`if s.cold != nil && s.cold.checkUpdateColdHolds(operation) != nil { s.hold.failUpdatePublication(errUpdateColdHold)
			return false
		}`,
	},
	"update_store.go:(updateStore).underUpdateColdSource": {
		`s.cold = &source
		if !s.checkStartingHold() { return updateStore{}, errUpdateStoreScope }
		return s, nil`,
	},
	"update_store.go:(updateStore).checkStartingHold": {
		`var host updateColdHostSession
		if s.cold != nil { host = s.cold.hostSession }
		installation, startingInstallation := s.installation.(*startingUpdateHold)
		session, startingSession := host.(*startingUpdateHold)
		if !s.hold.starting { return !startingInstallation && !startingSession }
		return installation != nil && installation == session && installation.starting && installation.pair == s.hold && s.cold.cell == s.cell && s.cold.hold == s.hold && s.cold.installationID == s.scope.InstallationID`,
	},
	"update_store.go:(*updateStore).spendUpdateGeneration": {
		`if err := ctx.Err(); err != nil { return 0, err }
		operation := updateOperation(ctx)
		if !s.checkUpdateStore(operation) || privateDir(dir, true)`,
		`s.writeUpdateStoreRecord(operation, path, nil, prior)`,
		`s.writeUpdateStoreRecord(ctx, path, prior, next)`,
	},
	"update_store.go:(updateStore).writeUpdateStoreRecord": {
		`if len(next) > updateStoreMaxBytes || check() != nil || checkPrior() != nil || ctx.Err() != nil { return errUpdateStoreRecord }
		ctx = updateOperation(ctx)
		if writeAtomicRecord(path, next, checkPrior, check, policy) != nil { return errUpdateStoreRecord }
		if got, err := readUpdateStoreBytes(ctx, path);`,
	},
	"update_store.go:(updateStore).ensureUpdateStoreRecord": {
		`!s.checkUpdateStore(ctx) || ctx.Err() != nil { return errUpdateStoreRecord }
		ctx = updateOperation(ctx)
		defer func() { s.hold.failUpdatePublication(err) }()
		if syncUpdateJournalDirectory(dir)`,
	},
	"update_store.go:(updateStore).useUpdateSQL": {
		`!s.checkUpdateSQLRecord(ctx, dir, prep, e) || !check() || ctx.Err() != nil { return errUpdateStoreRecord }
		ctx = updateOperation(ctx)
		if errors.Is(readErr, os.ErrNotExist) {
			if final {
				if _, err := s.readUpdateSQL(ctx,`,
	},
	"update_store.go:(updateStore).observeUpdatePreparation": {
		`if !sameUpdateReapDir(dir, info) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
			return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
		}
		ctx = updateOperation(ctx)
		if syncUpdateJournalDirectory(dir)`,
		`prep, _, err := s.readUpdatePreparationSet(ctx, dir)`,
	},
	"update_store.go:(*updateStore).publishUpdatePreparation": {
		`if !sameUpdateReapDir(parent, parentInfo) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
			return errUpdateStoreRecord
		}
		ctx = updateOperation(ctx)
		if os.Mkdir(dir, 0o700)`,
		`stored, _, err := s.readUpdatePreparationSet(ctx, dir)`,
	},
	leaseWaitSettlementSite: {
		`if err := ctx.Err(); err != nil { return port.Settlement{}, err }
		ctx = updateOperation(ctx)
		if settlement.Step == update.NextDisposeReserve {`,
	},
	leaseWaitForwardSite + "finishCommandForward": {
		`if forwarded.Shortage != (port.Shortage{}) { return forwarded, nil }
		}
		opening, err := s.store.cell.readUpdateOpening(`,
		`if err := ctx.Err(); err != nil { return port.Forwarded{}, err }
		ctx = updateOperation(ctx)
		key := opening.subject.key`,
	},
	leaseWaitForwardSite + "appendCommandSwitchCommit": {
		"if err := ctx.Err(); err != nil",
	},
	"update_terminal.go:(updateStore).advanceUpdateTerminal": {
		`if ctx.Err() != nil || !absent && (fenceErr != nil || !bytes.Equal(fence, expected)) ||`,
		`suffix = closing
		}
		ctx = updateOperation(ctx)
		defer func() {`,
	},
	"update_witness_linux.go:(updateStore).publishUpdateCopyWitness": {
		`if err := c.ctx.Err(); err != nil { return err }
		c.ctx = updateOperation(c.ctx)
		defer func() { c.store.hold.failUpdatePublication(err) }()
		if err := c.writeUpdateCopyWitness(canonical);`,
	},
}

func leaseWaitUpdateContextReads(fn *ast.FuncDecl) string {
	var seen []string
	ast.PreorderStack(fn.Body, nil, func(node ast.Node, stack []ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok || id.Name != "updateOperation" {
			return true
		}
		call, _ := stack[len(stack)-1].(*ast.CallExpr)
		if call == nil || id != call.Fun || len(call.Args) != 1 {
			seen = append(seen, "updateOperation value")
			return true
		}
		argument := call.Args[0]
		own := leaseWaitOwnContext(fn, argument) || leaseWaitUpdateFieldContext(fn, stack, argument)
		if id, ok := argument.(*ast.Ident); fn.Name.Name == "giveBack" && ok && id.Obj != nil {
			if assign, ok := id.Obj.Decl.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
				own = leaseWaitUpdateFieldContext(fn, stack, assign.Rhs[0])
			}
		}
		if id, ok := argument.(*ast.Ident); fn.Name.Name == "checkCommandScope" && ok && id.Obj != nil {
			if assign, ok := id.Obj.Decl.(*ast.AssignStmt); ok {
				own = own || leaseWaitPrint(token.NewFileSet(), assign) == "parent := &struct{ context.Context }{s.ctx}"
			}
		}
		if !own {
			seen = append(seen, "foreign context")
			return true
		}
		text := types.ExprString(call)
		switch outer := stack[len(stack)-2].(type) {
		case *ast.CallExpr:
			if len(outer.Args) == 0 || outer.Args[0] != call {
				text = "unexpected argument: " + text
			}
			text = types.ExprString(outer.Fun) + "(" + text + ")"
		case *ast.AssignStmt:
			text = types.ExprString(outer.Lhs[0]) + " " + outer.Tok.String() + " " + text
		case *ast.ReturnStmt:
			text = "return " + text
		case *ast.SelectorExpr:
			text += "." + outer.Sel.Name
		}
		seen = append(seen, text)
		return true
	})
	return strings.Join(seen, "; ")
}

func leaseWaitUpdateFieldContext(fn *ast.FuncDecl, stack []ast.Node, argument ast.Expr) bool {
	field, _ := argument.(*ast.SelectorExpr)
	if field == nil || field.Sel.Name != "ctx" {
		return false
	}
	receiver, _ := field.X.(*ast.Ident)
	if receiver == nil || receiver.Obj == nil {
		return false
	}
	if fn.Recv != nil && len(fn.Recv.List[0].Names) == 1 && receiver.Obj == fn.Recv.List[0].Names[0].Obj {
		return true
	}
	for _, parent := range stack {
		if literal, ok := parent.(*ast.FuncLit); ok {
			for _, parameter := range literal.Type.Params.List {
				if types.ExprString(parameter.Type) == "*updateCopySession" && len(parameter.Names) == 1 && receiver.Obj == parameter.Names[0].Obj {
					return true
				}
			}
		}
	}
	return false
}

func leaseWaitCheckUpdateContext(fset *token.FileSet, name string, file *ast.File, failures map[string]bool) {
	keyUses := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && id.Name == "updateOperationKey" {
			keyUses++
		}
		return true
	})
	failures["lease_wait_update_key:"+name] = keyUses != map[bool]int{true: 3}[name == leaseWaitUpdateContextFile]
	if name == "update_postgres_linux.go" {
		pinned := slices.ContainsFunc(file.Decls, func(node ast.Decl) bool {
			decl, ok := node.(*ast.GenDecl)
			return ok && decl.Tok == token.CONST && slices.ContainsFunc(decl.Specs, func(spec ast.Spec) bool {
				return leaseWaitPrint(fset, spec) == "updatePGRecoveryReadyLimit = 5 * time.Minute"
			})
		})
		failures["lease_wait_update_recovery_limit"] = !pinned
	}
	for _, decl := range file.Decls {
		referencesDeclarations(decl, func(owner string, node ast.Node) {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				return
			}
			site := name + ":" + owner
			want := leaseWaitUpdateContextReaders[site]
			if reads := leaseWaitUpdateContextReads(fn); reads != "" || want != "" {
				failures["lease_wait_update_context:"+site] = reads != want
			}
			if pins := leaseWaitUpdateContextPins[site]; len(pins) != 0 {
				body := strings.Join(strings.Fields(leaseWaitPrint(fset, fn.Body)), " ")
				for _, pin := range pins {
					failures["lease_wait_update_context:"+site] = failures["lease_wait_update_context:"+site] ||
						strings.Count(body, strings.Join(strings.Fields(pin), " ")) != 1
				}
			}
		})
	}
}

// The boot bindings and the two dark drill entries each read the carried
// operation once with bindOperation of their own context.
var leaseWaitCarryReaders = []string{"commands.go:(*Cell).startChildPrepared", "lifecycle.go:(*Cell).Start", "reinstall.go:(*Cell).startRetainedPostgres",
	"service_boot.go:(*Cell).startServicePostgres", drillSequenceFile + ":(*Cell).reserveAndCopyDrillLocked", drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked",
	drillPublishFile + ":(*Cell).prepareDrillStartupWithSource"}
var leaseWaitDetachedNames = map[string]int{"files.go:leaseWaitDetachedKey": 1, "files.go:leaseWaitDetached": 2, "files_other.go:leaseWaitDone": 1,
	"checkpoint.go:(*Cell).Checkpoint": 1, "checkpoint.go:(*Cell).DeleteCheckpoint": 1, "lifecycle.go:(*Cell).Inspect": 1}
var leaseWaitReleased = []string{"checkpoint.go:(*Cell).Checkpoint", "checkpoint.go:(*Cell).DeleteCheckpoint", "lifecycle.go:(*Cell).Inspect",
	"checkpoint.go:(*Cell).admitCheckpoint", "checkpoint.go:(*Cell).admitCheckpointDry", "checkpoint.go:(*Cell).checkpointLocked", "checkpoint.go:(*Cell).copyCheckpoint",
	"checkpoint.go:(*Cell).deleteCheckpointLocked", "checkpoint.go:(*Cell).inventoryCheckpoint", "checkpoint.go:(*Cell).witnessCheckpoint"}

// leaseWaitDetachedHeld are the rest of 2C2's R1 twenty and checkpointOps, whose
// ops.open binds its own context (2D): openers the opener census decides (a
// placeholder handed to one is counted, an own context is live); checkpointOps is
// shared with the dark drill, whose calls pass the placeholder (2C2's report).
var leaseWaitDetachedHeld = []string{"checkpoint_unix.go:(*Cell).openCheckpointSource", "checkpoint_windows.go:(*Cell).openCheckpointSource",
	"checkpoint_other.go:(*Cell).openCheckpointSource", "checkpoint.go:checkpointComplete", "checkpoint.go:(*Cell).refuseBeforeLockNames",
	"checkpoint.go:(*Cell).admitDeleteCheckpoint", "checkpoint.go:(*Cell).checkpointCold", "checkpoint.go:(*Cell).checkpointSummaries",
	"checkpoint.go:(*Cell).closeCheckpointFailure", "checkpoint.go:(*Cell).closeCheckpointLeftover", "checkpoint.go:(*Cell).listCheckpoints",
	"checkpoint.go:(*Cell).openCheckpointEntry", "checkpoint.go:(*Cell).checkpointOps"}

// leaseWaitValueUses are the non-test uses of an opener other than as a callee
// (G5), including openers handed to an admission reader or readRegular, by
// file and declaration with their counts; leaseWaitReleasedCallers are the
// non-test calls into leaseWaitReleased from outside it (G2, G5).
var leaseWaitValueUses = map[string]int{
	"update_port_linux.go:(*Cell).WithCommandUpdate":                 39,
	leaseWaitForwardSite + "forwardCommandUpdate":                    2,
	leaseWaitSwitchPortSite + "completeCommandSwitchRound":           1,
	updateDiscardFile + ":(*updateCommandScope).decideCommandAbort":  1,
	updateDiscardFile + ":(*updateCommandScope).backOutCommandAbort": 1,
	updateDiscardFile + ":(*updateCommandScope).releaseCommandAbort": 1,
	updateStartingHoldFile + ":(*Cell).WithStartingUpdate":           11,
	leaseWaitUpdateAdmissionSource:                                   1,
	"update_owner.go:openUpdateOwnerRecord":                          1,
	"update_store.go:readUpdateStoreFileLimited":                     1,
	"update_cold_linux.go:readUpdateColdRecord":                      1,
	"update_barrier.go:(*Cell).readUpdateBarrierBoot":                1,
	"update_copy_linux.go:planUpdateCopy":                            1,
	"update_cold_linux.go:(updateColdSource).admitUpdateSource":      1,
	"update_mark.go:(*Cell).readUpdateMark":                          1,
	// The census asks for the holds between its passes.
	"update_barrier.go:(updateColdObservation).proveUpdateBarrier": 1,
	"service_foreground.go:(*heldServiceLease).admit":              1,
	"service_boot.go:(*Cell).checkOldPostmaster":                   1,
	// LC-LEASE-2E3-F1 (m2): principalStartOperations, the account field's key and the method value c.verifyStartAccount.
	"service_supervisor.go:newSupervisor": 2, "service_supervisor.go:(*Cell).Run": 1, "lifecycle.go:(*Cell).principalStartOperations": 2,
	"files.go:readManifest": 1, "service_control.go:(*Cell).readServiceControlSecret": 1,
	"service_control_endpoint.go:(*Cell).readServiceControlEndpointRecord": 1, "service_control_endpoint.go:(*Cell).readServiceControlEndpointWithBoot": 1,
	"service_descriptor.go:(*Cell).readServiceDescriptorForOwner": 1, "service_descriptor.go:(*Cell).serviceControlSecret": 1,
	"checkpoint.go:(*Cell).admitCheckpoint": 1, "commands.go:(*Cell).password": 1, "files.go:openRegular": 1,
	"lifecycle.go:(*Cell).observePostmaster": 1, "lifecycle.go:(*Cell).recoverPostgresRecord": 1, "reinstall.go:(*Cell).reinstallAvailable": 1, "removal_hold.go:(*Cell).StopInterruptedInstall": 1, "service_descriptor.go:openServiceRecord": 1}
var leaseWaitReleasedCallers = map[string]int{"lifecycle.go:(*Cell).Status": 1}

// leaseWaitCall is one use of an opener or a released declaration: its site
// and file offset.
type leaseWaitCall struct {
	site   string
	offset int
	target string
}

// Each world's lock protects its last successful check of retained files.
// A system that sees no edit reuses the entire result. A body-only edit
// can reuse calls outside its file, including their original byte offsets.
var leaseWaitChecks [len(referencesSystems)]leaseWaitCheck

type leaseWaitCheck struct {
	files, declarations []*ast.File
	text                map[string]string
	calls               map[leaseWaitCall]string
	resolved            map[string]bool
}

// Keep the bodies of functions reachable from package initializers. Editing
// one could introduce an initialization cycle through another file. Include
// method values and transitive references, not just direct calls.
func leaseWaitDeclarations(files []*ast.File, info *types.Info) []*ast.File {
	bodies := map[*types.Func]*ast.FuncDecl{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				bodies[info.Defs[fn.Name].(*types.Func)] = fn
			}
		}
	}
	var keep func(ast.Node)
	keep = func(node ast.Node) {
		for n := range ast.Preorder(node) {
			id, _ := n.(*ast.Ident)
			fn, ok := info.Uses[id].(*types.Func)
			if !ok {
				continue
			}
			if decl := bodies[fn.Origin()]; decl != nil {
				delete(bodies, fn.Origin())
				keep(decl)
			}
		}
	}
	for _, init := range info.InitOrder {
		keep(init.Rhs)
	}
	decls := make([]*ast.File, len(files))
	for i, file := range files {
		copyFile := *file
		copyFile.Decls = slices.Clone(file.Decls)
		for j, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "init" {
				continue
			}
			// Leave generic instantiation checks intact across files.
			obj := info.Defs[fn.Name].(*types.Func)
			if bodies[obj] == nil || obj.Signature().TypeParams().Len() != 0 || obj.Signature().RecvTypeParams().Len() != 0 {
				continue
			}
			header := *fn
			header.Body = nil
			copyFile.Decls[j] = &header
		}
		decls[i] = &copyFile
	}
	return decls
}

// Accept exactly one changed file, with identical bytes on both sides of
// one omitted body. Compare the actual parsed boundaries on both trees so
// a change that closes the function early cannot add a declaration.
func (clean *leaseWaitCheck) bodyEdit(files []*ast.File, sources map[string]string) int {
	if len(files) != len(clean.files) {
		return -1
	}
	edit := -1
	for i, file := range files {
		if file != clean.files[i] {
			if edit >= 0 {
				return -1
			}
			edit = i
		}
	}
	if edit < 0 {
		return -1
	}
	old, file := clean.files[edit], files[edit]
	name := sourceFileSet.PositionFor(file.Package, false).Filename
	if name != sourceFileSet.PositionFor(old.Package, false).Filename || len(old.Decls) != len(file.Decls) {
		return -1
	}
	before, after := clean.text[name], sources[name]
	for i, decl := range old.Decls {
		if decl == clean.declarations[edit].Decls[i] {
			continue
		}
		fn, ok := file.Decls[i].(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		body := decl.(*ast.FuncDecl).Body
		if before[:body.Lbrace-old.FileStart] == after[:fn.Body.Lbrace-file.FileStart] &&
			before[body.Rbrace-old.FileStart:] == after[fn.Body.Rbrace-file.FileStart:] {
			return edit
		}
	}
	return -1
}

// Recheck the entire edited file against the clean declarations. Omitted
// bodies can hide import uses in other files, so require positive evidence
// of each non-blank import in this file. Dot imports, unused imports and
// type errors all return to a full check, including its partial results.
func (clean *leaseWaitCheck) recheck(config types.Config, path string, file *ast.File, edit, size int) (*types.Package, *types.Info) {
	input := slices.Clone(clean.declarations)
	input[edit] = file
	config.DisableUnusedImportCheck = true
	info := &types.Info{
		Uses:      make(map[*ast.Ident]types.Object, size/80),
		Defs:      make(map[*ast.Ident]types.Object, size/160),
		Implicits: map[ast.Node]types.Object{},
	}
	self, err := config.Check(path, sourceFileSet, input, info)
	if err != nil {
		return nil, nil
	}
	used := map[types.Object]bool{}
	for _, obj := range info.Uses {
		if _, ok := obj.(*types.PkgName); ok {
			used[obj] = true
		}
	}
	for _, spec := range file.Imports {
		if spec.Name != nil && spec.Name.Name == "_" {
			continue
		}
		if !used[info.PkgNameOf(spec)] {
			return nil, nil
		}
	}
	return self, info
}

// leaseWaitTyped type-checks the sources system builds through the package
// reference contract's world and returns by kind each call into
// leaseWaitOpeners, a callee resolved by type (a method by its receiver type,
// an interface method of a listed method's name and signature, or 2D's seam by
// its variable): "live" with its declaration's own context parameter first (a
// package-level seam literal's own included), "placeholder" with a call of
// package context's Background (by object), else "other"; each other use of an
// opener ("value"); each call into leaseWaitReleased ("released" with its own
// context, else "released_other"); and any banned SQL history selector
// ("sql_selector"). It also returns the openers it resolves and whether the
// world or check failed.
func leaseWaitTyped(index int, sources map[string]string, row *sourceParses) (calls map[leaseWaitCall]string, resolved map[string]bool, failed bool) {
	world, system, clean := &referencesWorlds[index], referencesSystems[index], &leaseWaitChecks[index]
	world.Lock()
	defer world.Unlock()
	if world.listed == nil {
		world.load(system)
	}
	if calls, resolved = map[leaseWaitCall]string{}, map[string]bool{}; world.failed {
		return calls, resolved, true
	}
	matcher, fset, files := world.context, sourceFileSet, []*ast.File(nil)
	retained, size := true, 0
	matcher.OpenFile = func(path string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(sources[path])), nil }
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		// Only files selected by this system's successful full check
		// appear in clean.text. Re-evaluate every new or changed input.
		if text, ok := clean.text[name]; !ok || text != sources[name] {
			if match, err := matcher.MatchFile(".", name); err != nil || !match {
				continue
			}
		}
		parsed := row.entry(name, sources[name], parser.SkipObjectResolution)
		if parsed.err != nil {
			failed = true
		} else {
			files = append(files, parsed.file)
			retained = retained && parsed.retained
			size += len(sources[name])
		}
	}
	if !failed && clean.calls != nil && slices.Equal(files, clean.files) {
		return clean.calls, clean.resolved, false
	}
	config := types.Config{Importer: world.importer(world.listed[world.self].ImportMap, world.listed[world.self].Dir), Sizes: types.SizesFor("gc", "amd64")}
	var self *types.Package
	var info *types.Info
	if edit := clean.bodyEdit(files, sources); !failed && !retained && edit >= 0 {
		self, info = clean.recheck(config, world.self, files[edit], edit, size)
		if self != nil {
			name := fset.PositionFor(files[edit].Package, false).Filename
			for call, kind := range clean.calls {
				if file, _, _ := strings.Cut(call.site, ":"); file != name {
					calls[call] = kind
				}
			}
			files = files[edit : edit+1]
		}
	}
	if self == nil {
		info = &types.Info{Uses: make(map[*ast.Ident]types.Object, size/16), Defs: make(map[*ast.Ident]types.Object, size/80)}
		config.Error = func(error) { failed = true }
		self, _ = config.Check(world.self, fset, files, info)
	}
	targets, released, methods := map[types.Object]bool{}, map[types.Object]bool{}, map[string]types.Type{}
	for _, name := range leaseWaitOpeners {
		if object := world.resolve(self, name); object != nil {
			targets[object], resolved[name], methods[object.Name()] = true, true, object.Type()
		}
	}
	// LC-LEASE-2E3-F1 (m2): Start's account step reaches verifyStartAccount through this field.
	if operations, ok := self.Scope().Lookup("installerStartOperations").(*types.TypeName); ok {
		if field, _, _ := types.LookupFieldOrMethod(operations.Type(), false, self, "account"); field != nil {
			targets[field] = true
		}
	}
	for _, site := range leaseWaitReleased {
		if _, name, _ := strings.Cut(site, ":"); world.resolve(self, name) != nil {
			released[world.resolve(self, name)] = true
		}
	}
	for _, file := range files {
		name := fset.PositionFor(file.Package, false).Filename
		for _, declaration := range file.Decls {
			function, _ := declaration.(*ast.FuncDecl)
			referencesDeclarations(declaration, func(owner string, node ast.Node) {
				called, holder := map[*ast.Ident]bool{}, leaseWaitHolder(function, node)
				ast.Inspect(node, func(node ast.Node) bool {
					if identifier, ok := node.(*ast.Ident); ok && !called[identifier] {
						if object := leaseWaitOrigin(info.Uses[identifier]); object != nil && targets[object] {
							calls[leaseWaitCall{name + ":" + owner, fset.PositionFor(identifier.Pos(), false).Offset, identifier.Name}] = "value"
						}
					}
					// LC-LEASE-2E7-F1 (n5): each use of bindOperation, called or not, is a read of the carried operation in its
					// declaration; a binding's own context argument is the read recorded with it below, so any other is one more.
					if identifier, ok := node.(*ast.Ident); ok {
						if helper, _ := info.Uses[identifier].(*types.Func); helper != nil && helper.Pkg() == self && helper.Name() == "bindOperation" {
							calls[leaseWaitCall{name + ":" + owner, fset.PositionFor(identifier.Pos(), false).Offset, helper.Name()}] = "carry_read"
						}
					}
					call, _ := node.(*ast.CallExpr)
					callee, seam := (*types.Func)(nil), false
					if call != nil {
						called[referencesIdentifier(call.Fun)] = true
						callee, _ = referencesNamed(info, call.Fun).(*types.Func)
						seam = callee == nil && targets[leaseWaitOrigin(referencesNamed(info, call.Fun))] // LC-LEASE-2D: the seam by its variable
					}
					if callee == nil && !seam {
						return true
					}
					// LC-LEASE-2E6-F1: a step carries its declaration's own context (carry), and a binding's
					// bindOperation(ctx) is judged by ctx; the helpers' bodies are pinned (lease_wait_carry).
					args := call.Args
					if callee != nil && callee.Pkg() == self && callee.Name() == "withBindOperation" {
						calls[leaseWaitCall{name + ":" + owner, fset.PositionFor(call.Pos(), false).Offset, callee.Name()}] = map[bool]string{true: "carry", false: "carry_other"}[len(args) == 2 &&
							leaseWaitOwnTyped(info, holder, args[1:]) && leaseWaitCarriedInto(info, holder, call)]
						return true
					} else if inner, ok := slices.Concat(args, []ast.Expr{nil})[0].(*ast.CallExpr); ok && callee != nil && len(inner.Args) == 1 &&
						(callee.Name() == "bindServiceProcessBoot" || callee.Name() == "reserveAndCopyDrillOperation" && types.ExprString(call.Fun) == "c.reserveAndCopyDrillOperation") {
						if helper, _ := referencesNamed(info, inner.Fun).(*types.Func); helper != nil && helper.Pkg() == self && helper.Name() == "bindOperation" {
							args = inner.Args
							calls[leaseWaitCall{name + ":" + owner, fset.PositionFor(inner.Pos(), false).Offset, helper.Name()}] = "carry_read"
						}
					}
					use, own, receiver := leaseWaitCall{name + ":" + owner, fset.PositionFor(call.Pos(), false).Offset, referencesIdentifier(call.Fun).Name}, leaseWaitOwnTyped(info, holder, args), (*types.Var)(nil)
					if !seam {
						receiver = callee.Signature().Recv()
						processRead := use.site == drillProcessAdmissionFile+":(*Cell).admitDrillProcess" && callee.Pkg() == self &&
							(callee.Name() == "checkDrillCopyBindings" || callee.Name() == "drillProfileBytesMatch")
						if !processRead && !targets[callee.Origin()] && !released[callee.Origin()] && (receiver == nil || !types.IsInterface(receiver.Type()) || !types.Identical(callee.Type(), methods[callee.Name()])) {
							return true
						}
					}
					if use.target == "useUpdateSQL" && !leaseWaitSQLHistorySelector(info, holder, use.site, args) {
						calls[leaseWaitCall{use.site, use.offset, "sql_selector"}] = "sql_selector"
					}
					if use.site == "service_health.go:(*Cell).ServiceHealth" {
						own = leaseWaitBoundContext(info, holder, call, "ctx, cancel := c.deadline(parent)")
					}
					if use.site == drillProcessAdmissionFile+":(*Cell).admitDrillProcess" {
						own = leaseWaitBoundContext(info, holder, call, "ctx := h.ctx")
					}
					if use.site == "update_postgres_linux.go:(updateStore).runUpdatePostgres" {
						own = own || leaseWaitBoundContext(info, holder, call, "startCtx, cancel := context.WithTimeout(ctx, limit)")
					}
					switch use.site + "/" + use.target {
					case drillPublishFile + ":(*Cell).prepareDrillStartupWithSource/allocateDrillPort",
						drillPublishFile + ":(*Cell).prepareDrillStartupWithSource/publishDrillConfig",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/admitDrillTree",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/checkCopyRecord",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/drillReadStartup",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/drillSourceCold",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/drillSourceIntent",
						drillStartupAdmissionFile + ":(*Cell).admitDrillLaunchLocked/verifyClone":
						own = leaseWaitBoundContext(info, holder, call, "ctx := bindOperation(stepCtx)")
					case "service_control_exit.go:(*Cell).serveHostExit/validateHostExitEnvelope":
						own = leaseWaitBoundContext(info, holder, call, "admissionCtx, admissionCancel := context.WithTimeout(ctx, serviceHostExitPhaseBudget(ctx, budgets.admission))")
					case "service_control_exit.go:(*supervisor).finishHostExit/readJournal":
						own = leaseWaitBoundContext(info, holder, call, "drainCtx, cancel := s.hooks.shutdownContext(ctx, serviceHostExitPhaseBudget(ctx, ServiceShutdownTimeout))")
					case "update_hold_linux.go:(*Cell).HoldUpdateForStart/holdUpdate":
						own = leaseWaitUpdateCallbackContext(info, self, holder, call, "retryServiceContention", 2)
					case "update_process_linux.go:launchUpdateProcess/updateProcessHolds",
						"update_process_linux.go:launchUpdateProcess/observeUpdateProcess",
						"update_process_linux.go:launchUpdateProcess/writeUpdatePermit":
						own = own || leaseWaitBoundContext(info, holder, call, "launchCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case "update_postgres_linux.go:(updateStore).waitUpdatePG/connectUpdatePG":
						own = leaseWaitUpdateBoundContext(info, holder, call, "connectCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case leaseWaitForwardSQL + "/removeUpdateProofRole":
						own = leaseWaitUpdateBoundContext(info, holder, call, leaseWaitForwardSQLLoginContext)
					case leaseWaitForwardSQL + "/recordUpdateSQL":
						own = leaseWaitUpdateBoundContext(info, holder, call, leaseWaitForwardSQLRecordContext)
					case updateMigrationAttemptSite + "/checkHeldUpdateProgress", updateMigrationAttemptSite + "/updateEventHeld",
						updateHeldProgressSite + "/readUpdateAttempts", updateHeldProgressSite + "/updatePrivatePGOrigin":
						own = leaseWaitBoundContext(info, holder, call, "operation := updateOperation(ctx)")
					case updateMigrationAttemptSite + "/launchUpdateProcess":
						own = leaseWaitBoundContext(info, holder, call, "launch, cancelLaunch := context.WithTimeout(bound, w)")
					case updateMigrationAttemptSite + "/sendUpdateMigrationGrant":
						own = leaseWaitBoundContext(info, holder, call, "delivery, cancelDelivery := context.WithTimeout(answerCtx, 5*time.Second)")
					case updateMigrationAttemptSite + "/receiveUpdateMigrationAnswer":
						own = leaseWaitBoundContext(info, holder, call, "answerCtx, cancelAnswer := context.WithTimeout(bound, input.wait)")
					case updateMigrationAttemptSite + "/updateProcessHolds":
						own = own || leaseWaitBoundContext(info, holder, call, "delivery, cancelDelivery := context.WithTimeout(answerCtx, 5*time.Second)")
					case updateMigrationReadSite + "/connectUpdatePG", updateMigrationReadSite + "/updateProcessHolds":
						own = leaseWaitBoundContext(info, holder, call, "read, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case updateMigrationJoinSite + "/createUpdateProofRole":
						own = leaseWaitBoundContext(info, holder, call, "loginCtx, cancelLogin := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case updateMigrationDepartureSite + "/waitUpdateNaturalExit":
						own = leaseWaitBoundContext(info, holder, call, "exitCtx, cancelExit := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case updateMigrationDepartureSite + "/readUpdateAttempts", updateMigrationDepartureSite + "/observeUpdateMigrationExit":
						own = leaseWaitBoundContext(info, holder, call, "operation := updateOperation(ctx)")
					case updateMigrationDepartureSite + "/waitUpdateMigrationSessions", updateMigrationDepartureSite + "/updateEventHeld":
						own = own || leaseWaitBoundContext(info, holder, call, "sessionCtx, cancelSession := context.WithTimeout(ctx, s.cell.cfg.Timeout)")
					case updateHealthSite + "/appendHeldUpdateEvent":
						own = own || leaseWaitBoundContext(info, holder, call, updateHealthDeliveryContext) ||
							leaseWaitBoundContext(info, holder, call, updateHealthHoldContext)
					case updateHealthSite + "/launchUpdateProcess", updateHealthSite + "/checkUpdateHealthEndpoint", updateHealthSite + "/exchangeUpdateHealth":
						own = leaseWaitBoundContext(info, holder, call, updateHealthDeliveryContext)
					case updateHealthSite + "/recordUpdateSQL":
						own = leaseWaitBoundContext(info, holder, call, updateHealthSQLContext)
					case updateHealthSite + "/readUpdateHealthBinding":
						own = leaseWaitBoundContext(info, holder, call, updateHealthGateContext)
					case updateHealthEndpointSite + "/checkUpdateProofEndpoint", updateHealthExchangeSite + "/updateProcessHolds",
						updateHealthExchangeSite + "/sendUpdateProofGrant":
						own = leaseWaitBoundContext(info, holder, call, updateHealthExchangeContext)
					case "update_postgres_linux.go:(updateStore).prepareUpdatePGProfile/updateProcessHolds":
						own = own || leaseWaitUpdateSelectedContext(info, holder, call, "dirCtx := ctx", "dirCtx = updateOperation(ctx)")
					case "update_port_linux.go:(*Cell).withUpdateStore/checkCommandScope",
						leaseWaitBudgetSettlement + "/readUpdateBudgetRoom",
						leaseWaitForwardSite + "appendCommandSwitchCommit/continueUpdateProgress",
						"update_reserve_linux.go:(updateStore).shrinkUpdateReserve/syncReserveWorking",
						"update_claim.go:(updateStore).settleUpdateStageOpener/settleUpdateLog":
						inner, _ := call.Args[0].(*ast.CallExpr)
						if inner != nil {
							helper, _ := referencesNamed(info, inner.Fun).(*types.Func)
							own = helper != nil && helper.Pkg() == self && helper.Name() == "updateOperation" && leaseWaitOwnTyped(info, holder, inner.Args)
						}
					case "update_port_linux.go:(*updateCommandScope).checkCommandScope/checkUpdateStore":
						own = leaseWaitUpdateSelectedContext(info, holder, call, "operation := updateOperation(ctx)", "operation = updateOperation(s.ctx)")
					case "update_port_linux.go:(*Cell).WithCommandUpdate/admitUpdateCold", leaseWaitForwardSite + "finishCommandForward/readCommandSelection",
						leaseWaitSwitchPortSite + "proveCommandCandidate/permitCommandSwitchRelease",
						leaseWaitSwitchPortSite + "completeCommandSwitchRound/checkCommandSwitchSource",
						leaseWaitSwitchPortSite + "completeCommandSwitchRound/appendCommandSwitchCommit":
						own = false
						for node := range ast.Preorder(holder.Body) {
							if literal, ok := node.(*ast.FuncLit); ok && literal.Pos() < call.Pos() && call.End() < literal.End() {
								own = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: literal.Type}, args) && !leaseWaitExposed(info, literal, args)
							}
						}
					case leaseWaitForwardSite + "finishCommandForward/readCommandForwardRoom":
						for node := range ast.Preorder(holder.Body) {
							if literal, ok := node.(*ast.FuncLit); ok && literal.Pos() < call.Pos() && call.End() < literal.End() {
								own = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: literal.Type}, args) && !leaseWaitExposed(info, literal, args)
							}
						}
					case leaseWaitUpdateAdmissionCold + "/readUpdateServiceArtifacts":
						own = leaseWaitUpdateCallbackContext(info, self, holder, call, "admitCommandCold", 3)
					case leaseWaitUpdateRoom + "/readUpdateStageClaims":
						own = leaseWaitUpdateCallbackContext(info, self, holder, call, "approveUpdateBudget", 5)
					case "update_store.go:(updateStore).checkReadUpdateStore/RevalidateInstallation",
						"update_store.go:(updateStore).checkReadUpdateStore/newUpdateStore",
						"update_store.go:(updateStore).checkReadUpdateStore/checkUpdateColdHolds",
						"update_cold_linux.go:(updateColdSource).checkUpdateColdHolds/RevalidateHostSession":
						own = leaseWaitBoundContext(info, holder, call, "operation := updateOperation(ctx)")
					case "update_process_linux.go:updateProcessHolds/checkUpdateStore":
						own = leaseWaitBoundContext(info, holder, call, "op := updateOperation(ctx)")
					case "update_store.go:(*updateStore).spendUpdateGeneration/checkUpdateStore",
						"update_store.go:(*updateStore).spendUpdateGeneration/writeUpdateStoreRecord":
						own = own || leaseWaitUpdateBoundContext(info, holder, call, "operation := updateOperation(ctx)")
					case "update_reserve_linux.go:(updateStore).createUpdateReserve/readUpdateStoreBytes",
						"update_reserve_linux.go:(updateStore).createUpdateReserve/reserveEffect":
						own = leaseWaitUpdateBoundContext(info, holder, call, "recordCtx := updateOperation(ctx)")
					case "update_owner.go:(*Cell).loadUpdateStableOwner/openUpdateOwnerRecord":
						own = own || leaseWaitUpdateCallbackContext(info, self, holder, call, "readManifestBy", 3)
					case "update_copy_linux.go:(*updateCopySession).checkCopyHolds/checkUpdateStore",
						"update_copy_linux.go:(*updateCopySession).checkCopyHolds/checkUpdateColdHolds",
						"update_copy_linux.go:(*updateCopySession).checkCopyHolds/readUpdateColdRecord",
						"update_copy_linux.go:(*updateCopySession).giveBack/shrinkUpdateReserve",
						"update_copy_linux.go:(*updateCopySession).verifySource/checkUpdateColdAfterCopy":
						own = leaseWaitBoundContext(info, holder, call, "ctx := c.ctx")
					case "update_dispose_linux.go:(*updateDisposalSession).disposalHeld/updateProcessHolds",
						"update_dispose_linux.go:(*updateDisposalSession).syncDisposalRecord/syncUpdateDisposalRecord",
						"update_dispose_linux.go:(*updateDisposalSession).projectUpdateDisposal/readUpdateDisposalRecords",
						"update_dispose_linux.go:(*updateDisposalSession).readUpdateDisposal/syncUpdateDisposalRecord",
						"update_dispose_linux.go:(*updateDisposalSession).proveDisposalSource/observeUpdateDisposalSource",
						"update_dispose_linux.go:(*updateDisposalSession).recheckDisposalSource/observeUpdateDisposalSource",
						"update_dispose_linux.go:(*updateDisposalSession).disposalSourceInPlace/updateColdFenceMatches",
						"update_dispose_linux.go:(*updateDisposalSession).publishUpdateDisposal/readUpdateDisposalRecords",
						"update_dispose_linux.go:(*updateDisposalSession).publishUpdateDisposal/readUpdatePreparationSet",
						"update_dispose_linux.go:(*updateDisposalSession).publishUpdateDisposal/writeUpdateDisposalRecord",
						"update_dispose_linux.go:(*updateDisposalSession).settleUpdateDisposal/readUpdateDisposalRecords",
						"update_dispose_linux.go:(*updateDisposalSession).settleUpdateDisposal/writeUpdateDisposalRecord",
						leaseWaitRemainderSite + "/reapUpdatePGStopEntries",
						leaseWaitAbortDepartureSite + "/settleUpdateAbortFacts",
						leaseWaitAbortDepartureSite + "/readUpdateAttempts",
						leaseWaitAbortDepartureSite + "/readUpdateLog":
						own = leaseWaitDisposalContext(info, holder.Recv, call)
					case leaseWaitBackOutSite + "/departUpdatePostgres",
						leaseWaitAbortReserveSite + "/checkUpdatePGDeparture",
						leaseWaitAbortReserveSite + "/disposeUpdateReserve":
						own = leaseWaitUpdateCallbackContext(info, self, holder, call, "withUpdateDisposal", 3)
					case "update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoverySource/observeUpdateStoppedProcesses",
						"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoverySource/readMaintenanceFence",
						"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoverySource/readUpdatePreparationSet",
						"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoverySource/readUpdateTerminal",
						"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoveryTicket/digestUpdateLandTree",
						"update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoveryTicket/recheckUpdateLandTrees":
						own = leaseWaitBoundContext(info, holder, call, "ctx, s, p := d.ctx, d.store, d.prep")
					case "update_recovery_source_linux.go:(*updateDisposalSession).observeUpdateRecoveryCommitted/updateColdFenceMatches":
						own = leaseWaitBoundContext(info, holder, call, "ctx, s := d.ctx, d.store")
					case "update_recovery_source_linux.go:(*updateDisposalSession).compareUpdateRecoveryWitness/digestUpdateLandTree",
						"update_recovery_source_linux.go:(*updateDisposalSession).compareUpdateRecoveryWitness/readUpdateLandOldControl":
						own = leaseWaitBoundContext(info, holder, call, "ctx, p := d.ctx, d.prep")
					case "update_manifest_linux.go:updateManifestBytes/readManifestBy":
						// This validator reads supplied bytes and ignores both read
						// parameters. A different reader must carry a live context.
						const validation = `readManifestBy(context.Background(), "", func(_ context.Context, _ string, dst any) error {
							if jsonv2.Unmarshal(original, dst, jsonv2.RejectUnknownMembers(true), json.FormatDurationAsNano(true)) != nil {
								return errUpdateManifestMember
							}
							return nil
						})`
						own = strings.Join(strings.Fields(leaseWaitPrint(fset, call)), " ") == strings.Join(strings.Fields(validation), " ")
					case "update_store.go:(updateStore).updateLandingScope/checkUpdateStore",
						"update_store.go:(updateStore).updateLandingScope/readMaintenanceFence",
						"update_store.go:(updateStore).updateLandingScope/readUpdateStoreBytes",
						"update_reference.go:(updateStore).publishUpdateReference/readUpdateStoreBytes",
						"update_manifest_linux.go:(updateStore).withUpdateLandingNames/readUpdateLandOldControl",
						"update_land_linux.go:(updateLanding).finishUpdateLanding/recheckUpdateLandTrees":
						own = own && use.target == "recheckUpdateLandTrees"
						ast.Inspect(holder.Body, func(node ast.Node) bool {
							literal, ok := node.(*ast.FuncLit)
							if ok && literal.Pos() < call.Pos() && call.End() < literal.End() {
								own = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: literal.Type}, call.Args) && !leaseWaitExposed(info, literal, call.Args)
							}
							return true
						})
					case "service_supervisor.go:(*Cell).Run/acquireServiceLeaseWithBoot", "lifecycle.go:(*Cell).Start/account":
						// Run's exact closure and its dispatch with Run's own ctx are also pinned in maintenanceHostSupervisorPins;
						// Start's account step passes the step's own context, its innermost literal's.
						own = false
						ast.Inspect(holder.Body, func(node ast.Node) bool {
							lit, ok := node.(*ast.FuncLit)
							if ok && lit.Pos() < call.Pos() && call.End() < lit.End() {
								own = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: lit.Type}, call.Args) && !leaseWaitExposed(info, lit, call.Args)
							}
							return true
						})
					case "lifecycle.go:(*Cell).Start/bindServiceProcessBoot":
						// LC-LEASE-2E6: the already-live binding passes the formal of its innermost literal, and that
						// literal is the postgres stage's own initializer, never one nested in it or another stage.
						own = false
						var inner *ast.FuncLit
						ast.Inspect(holder.Body, func(node ast.Node) bool {
							if lit, ok := node.(*ast.FuncLit); ok && lit.Pos() < call.Pos() && call.End() < lit.End() {
								inner = lit
							}
							return true
						})
						ast.Inspect(holder.Body, func(node ast.Node) bool {
							if stage, ok := node.(*ast.CompositeLit); ok && inner != nil && len(stage.Elts) == 2 && types.ExprString(stage.Elts[0]) == `"postgres"` && stage.Elts[1] == inner {
								own = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: inner.Type}, args) && !leaseWaitExposed(info, inner, args)
							}
							return true
						})
					}
					// Listener retirement is owed even when Run has already stopped.
					if use.site == "service_control.go:(*Cell).serveServiceControlForPlatform" && use.target == "removeServiceControlEndpoint" && len(call.Args) == 1 {
						detach, ok := call.Args[0].(*ast.CallExpr)
						own = false
						if ok && len(detach.Args) == 1 && leaseWaitOwnTyped(info, holder, detach.Args) {
							f, _ := referencesNamed(info, detach.Fun).(*types.Func)
							own = f != nil && f.FullName() == "context.WithoutCancel"
						}
					}
					switch background := (*types.Func)(nil); {
					case !seam && released[callee.Origin()]:
						calls[use] = map[bool]string{true: "released", false: "released_other"}[own]
					case own:
						calls[use] = "live"
					default: // a placeholder by its text and by its object (G2)
						if argument, ok := slices.Concat(call.Args, []ast.Expr{nil})[0].(*ast.CallExpr); ok && types.ExprString(argument) == "context.Background()" {
							background, _ = referencesNamed(info, argument.Fun).(*types.Func)
						}
						calls[use] = map[bool]string{true: "placeholder", false: "other"}[background != nil && background.FullName() == "context.Background"]
					}
					return true
				})
			})
		}
	}
	if retained && !failed {
		clean.files, clean.calls, clean.resolved = files, calls, resolved
		clean.declarations, clean.text = leaseWaitDeclarations(files, info), map[string]string{}
		for _, file := range files {
			name := fset.PositionFor(file.Package, false).Filename
			clean.text[name] = sources[name]
		}
	}
	return calls, resolved, failed
}

// Only the history reader supplies its attempt parameter in the historical
// selector position. Reading or writing with a measured start leaves it empty.
func leaseWaitSQLHistorySelector(info *types.Info, holder *ast.FuncDecl, site string, args []ast.Expr) bool {
	if len(args) != 7 {
		return false
	}
	selector := args[6]
	if site != "update_sql_history_linux.go:(updateStore).readUpdateFinalSQL" {
		return types.ExprString(selector) == `""`
	}
	params := holder.Type.Params.List
	return len(params) == 3 && len(params[2].Names) == 1 &&
		info.Defs[params[2].Names[0]] != nil && referencesNamed(info, selector) == info.Defs[params[2].Names[0]]
}

// The reviewed helper receives its caller's context directly. Its final
// argument is the callback, which hands through its own context or the context
// held by its disposal session.
func leaseWaitUpdateCallbackContext(info *types.Info, self *types.Package, holder *ast.FuncDecl, nested *ast.CallExpr, name string, arity int) bool {
	valid := false
	ast.Inspect(holder.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != arity || !leaseWaitOwnTyped(info, holder, call.Args) {
			return true
		}
		helper, _ := referencesNamed(info, call.Fun).(*types.Func)
		callback, _ := call.Args[arity-1].(*ast.FuncLit)
		if helper != nil && helper.Pkg() == self && helper.Name() == name &&
			callback != nil && callback.Pos() < nested.Pos() && nested.End() < callback.End() {
			if name == "withUpdateDisposal" {
				valid = leaseWaitDisposalContext(info, callback.Type.Params, nested)
			} else {
				valid = leaseWaitOwnTyped(info, &ast.FuncDecl{Type: callback.Type}, nested.Args) && !leaseWaitExposed(info, callback, nested.Args)
			}
		}
		return true
	})
	return valid
}

// The exit reads use one reviewed top-level timeout binding. Its context object
// must reach the call directly, without reassignment or exposure by address.
func leaseWaitBoundContext(info *types.Info, function *ast.FuncDecl, call *ast.CallExpr, definition string) bool {
	if function == nil || function.Body == nil || len(call.Args) == 0 {
		return false
	}
	arg, ok := call.Args[0].(*ast.Ident)
	if !ok || info.Uses[arg] == nil {
		return false
	}
	bound, overwritten := false, false
	for _, stmt := range function.Body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if ok && leaseWaitPrint(token.NewFileSet(), assign) == definition {
			id, ok := assign.Lhs[0].(*ast.Ident)
			bound = bound || ok && info.Defs[id] == info.Uses[arg]
		}
	}
	ast.Inspect(function.Body, func(node ast.Node) bool {
		var targets []ast.Expr
		switch n := node.(type) {
		case *ast.AssignStmt:
			targets = n.Lhs
		case *ast.RangeStmt:
			targets = []ast.Expr{n.Key, n.Value}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				targets = []ast.Expr{n.X}
			}
		}
		for _, target := range targets {
			if id, ok := ast.Unparen(target).(*ast.Ident); ok && info.Uses[id] == info.Uses[arg] {
				overwritten = true
			}
		}
		return !overwritten
	})
	return bound && !overwritten
}

func leaseWaitUpdateBoundContext(info *types.Info, function *ast.FuncDecl, call *ast.CallExpr, definition string) bool {
	for block := range ast.Preorder(function.Body) {
		if body, ok := block.(*ast.BlockStmt); ok && body.Pos() < call.Pos() && call.End() < body.End() &&
			leaseWaitBoundContext(info, &ast.FuncDecl{Body: body}, call, definition) {
			return true
		}
	}
	return false
}

func leaseWaitUpdateSelectedContext(info *types.Info, function *ast.FuncDecl, call *ast.CallExpr, initial, selected string) bool {
	arg, _ := call.Args[0].(*ast.Ident)
	if arg == nil || info.Uses[arg] == nil {
		return false
	}
	uses, bound, admitted := 0, false, false
	for node := range ast.Preorder(function.Body) {
		switch node := node.(type) {
		case *ast.AssignStmt:
			id, _ := node.Lhs[0].(*ast.Ident)
			bound = bound || info.Defs[id] == info.Uses[arg] && leaseWaitPrint(token.NewFileSet(), node) == initial
			admitted = admitted || info.Uses[id] == info.Uses[arg] && leaseWaitPrint(token.NewFileSet(), node) == selected
		case *ast.Ident:
			if info.Uses[node] == info.Uses[arg] {
				uses++
			}
		}
	}
	return bound && admitted && uses == 2
}

// leaseWaitCarriedInto (LC-LEASE-2E7, n4; F1, m1): carry is the whole right side
// of an assignment to one variable in the literal around it, which assigns that
// variable nowhere else (its definition apart), never takes its address or
// ranges into it, and names step.run once: as the callee of a call that follows
// carry, is neither go nor defer nor inside a nested literal, and is handed
// that variable itself.
func leaseWaitCarriedInto(info *types.Info, holder *ast.FuncDecl, carry *ast.CallExpr) bool {
	var lit *ast.FuncLit
	var carried types.Object
	if holder == nil || holder.Body == nil {
		return false
	}
	ast.Inspect(holder.Body, func(node ast.Node) bool {
		if inner, ok := node.(*ast.FuncLit); ok && inner.Pos() < carry.Pos() && carry.End() < inner.End() {
			lit = inner
		} else if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 && assign.Rhs[0] == carry {
			if id, ok := assign.Lhs[0].(*ast.Ident); ok {
				carried = info.Uses[id]
			}
		}
		return true
	})
	runs, clean, called := 0, lit != nil && carried != nil, map[ast.Expr]bool{}
	if !clean {
		return false
	}
	ast.Inspect(lit.Body, func(node ast.Node) bool {
		var targets []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Rhs) != 1 || node.Rhs[0] != carry {
				targets = node.Lhs
			}
		case *ast.UnaryExpr:
			targets = []ast.Expr{map[bool]ast.Expr{true: node.X}[node.Op == token.AND]}
		case *ast.RangeStmt:
			targets = []ast.Expr{node.Key, node.Value}
		case *ast.CallExpr:
			if types.ExprString(node.Fun) == "step.run" {
				id, ok := slices.Concat(node.Args, []ast.Expr{nil})[0].(*ast.Ident)
				clean, called[node.Fun] = clean && ok && len(node.Args) == 1 && info.Uses[id] == carried && carry.End() < node.Pos(), true
			}
		case *ast.FuncLit: // inside a nested literal step.run may never run, or run apart from the step
			ast.Inspect(node.Body, func(inner ast.Node) bool {
				selector, ok := inner.(*ast.SelectorExpr)
				clean = clean && (!ok || types.ExprString(selector) != "step.run")
				return true
			})
		case *ast.GoStmt:
			clean = clean && types.ExprString(node.Call.Fun) != "step.run"
		case *ast.DeferStmt:
			clean = clean && types.ExprString(node.Call.Fun) != "step.run"
		case *ast.SelectorExpr: // every step.run counts, called or not (a method value is not called)
			if types.ExprString(node) == "step.run" {
				runs, clean = runs+1, clean && called[node]
			}
		}
		for _, target := range targets {
			id, ok := ast.Unparen(target).(*ast.Ident)
			clean = clean && (!ok || info.Uses[id] != carried)
		}
		return true
	})
	return clean && runs == 1
}

// leaseWaitHolder is the declaration whose context parameters are a call's
// own: function, or for a package-level seam (a value specification of one
// function literal, LC-LEASE-2D) the literal's type.
func leaseWaitHolder(function *ast.FuncDecl, node ast.Node) *ast.FuncDecl {
	if value, ok := node.(*ast.ValueSpec); ok && len(value.Values) == 1 {
		if literal, ok := value.Values[0].(*ast.FuncLit); ok {
			return &ast.FuncDecl{Type: literal.Type}
		}
	}
	return function
}

// leaseWaitOrigin is the generic origin of a function or a variable (the
// seam), or the object itself.
func leaseWaitOrigin(object types.Object) types.Object {
	switch named := object.(type) {
	case *types.Func:
		return named.Origin()
	case *types.Var:
		return named.Origin()
	}
	return object
}

// leaseWaitOwnTyped: the first argument is, by its object, a context.Context
// parameter of function itself.
func leaseWaitOwnTyped(info *types.Info, function *ast.FuncDecl, arguments []ast.Expr) bool {
	if function == nil || len(arguments) == 0 {
		return false
	}
	identifier, ok := arguments[0].(*ast.Ident)
	for _, field := range function.Type.Params.List {
		for _, name := range field.Names {
			if ok && info.Uses[identifier] != nil && info.Uses[identifier] == info.Defs[name] && types.ExprString(field.Type) == "context.Context" {
				return true
			}
		}
	}
	return false
}

func leaseWaitDisposalContext(info *types.Info, owner *ast.FieldList, call *ast.CallExpr) bool {
	if owner == nil || len(owner.List) != 1 || len(owner.List[0].Names) != 1 ||
		types.ExprString(owner.List[0].Type) != "*updateDisposalSession" || len(call.Args) == 0 {
		return false
	}
	field, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "ctx" {
		return false
	}
	receiver, ok := ast.Unparen(field.X).(*ast.Ident)
	return ok && info.Uses[receiver] != nil && info.Uses[receiver] == info.Defs[owner.List[0].Names[0]]
}

// leaseWaitExposed: lit assigns to the object of the first argument or takes its
// address (LC-LEASE-2E6-F1, m1: a stage's or a step's formal reassigned).
func leaseWaitExposed(info *types.Info, lit *ast.FuncLit, arguments []ast.Expr) (exposed bool) {
	identifier, _ := arguments[0].(*ast.Ident)
	ast.Inspect(lit.Body, func(node ast.Node) bool {
		var targets []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			targets = node.Lhs
		case *ast.UnaryExpr:
			targets = []ast.Expr{map[bool]ast.Expr{true: node.X}[node.Op == token.AND]}
		case *ast.RangeStmt:
			targets = []ast.Expr{node.Key, node.Value}
		}
		for _, target := range targets {
			id, ok := ast.Unparen(target).(*ast.Ident)
			exposed = exposed || ok && identifier != nil && info.Uses[id] != nil && info.Uses[id] == info.Uses[identifier]
		}
		return true
	})
	return exposed
}

// retainSource has already normalized the disk bytes once and built
// CRLF from that result. Reuse only exact inputs to the same operation.
// In particular, never assume a text labeled LF needs no normalization:
// replacing a doubled CR before a newline can leave another CRLF.
func leaseWaitEnding(sources map[string]string, ending string) map[string]string {
	out := make(map[string]string, len(sources))
	for name, source := range sources {
		sourceCache.Lock()
		original, known := sourceCache.originals[name]
		sourceCache.Unlock()
		if known && (source == original.original || source == original.crlf) {
			switch ending {
			case "\n":
				out[name] = original.lf
				continue
			case "\r\n":
				out[name] = original.crlf
				continue
			}
		}
		out[name] = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\n", ending)
	}
	return out
}

func leaseWaitNormalize(sources map[string]string) map[string]string {
	return leaseWaitEnding(sources, "\n")
}

// leaseWaitAnalyze checks the sorted raw filenames against the normalized text.
// It returns every failed R6 key. LC-LEASE-2A adds
// lease_wait_placeholder and lease_wait_cut, LC-LEASE-2B resolves the first by
// type on every references system (a call counted once) and reports the
// second per file too.
func leaseWaitAnalyze(names []string, lf map[string]string) (result []string) {
	var row sourceParses
	defer row.close()
	failures, counts, found := map[string]bool{}, map[string]int{}, map[string]bool{}
	placeholders, typed, group := map[string]int{}, [len(referencesSystems)]map[leaseWaitCall]string{}, sync.WaitGroup{}
	resolved, failed := [len(referencesSystems)]map[string]bool{}, [len(referencesSystems)]bool{}
	detached, entries := map[string]int{}, map[string]bool{} // LC-LEASE-2C2's lease_wait_detached
	values, released, reassigned, carried, read := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for index := range referencesSystems {
		group.Go(func() {
			typed[index], resolved[index], failed[index] = leaseWaitTyped(index, lf, &row)
		})
	}
	group.Wait()
	calls := map[leaseWaitCall]string{}
	for index, system := range referencesSystems {
		failures["lease_wait_types:"+system] = failed[index]
		for call, kind := range typed[index] {
			if seen, ok := calls[call]; ok && seen != kind {
				kind = "other" // systems that disagree on a use
			}
			calls[call] = kind
		}
	}
	serviceCalls := map[string][]string{}
	for call, kind := range calls {
		switch _, owner, _ := strings.Cut(call.site, ":"); kind {
		case "live":
			if _, service := leaseWaitServiceCalls[call.site]; service || slices.Contains(leaseWaitServiceOpeners, "(*Cell)."+call.target) {
				serviceCalls[call.site] = append(serviceCalls[call.site], call.target)
				continue
			}
			failures["lease_wait_live:"+call.site] = failures["lease_wait_live:"+call.site] || !slices.Contains(leaseWaitOpeners, owner) && !slices.Contains(leaseWaitReleased, call.site)
		case "value":
			values[call.site]++
		case "carry", "carry_other":
			carried[call.site] += map[string]int{"carry": 1, "carry_other": 2}[kind]
		case "carry_read":
			read[call.site]++
		case "released", "released_other":
			released[call.site]++
			failures["lease_wait_released:"+call.site] = failures["lease_wait_released:"+call.site] || kind != "released"
		case "sql_selector":
			failures["lease_wait_sql_selector:"+call.site] = true
		default:
			placeholders[call.site]++
			failures["lease_wait_placeholder:"+call.site] = failures["lease_wait_placeholder:"+call.site] || kind != "placeholder"
		}
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(serviceCalls)), slices.Collect(maps.Keys(leaseWaitServiceCalls))) {
		slices.Sort(serviceCalls[site])
		failures["lease_wait_live:"+site] = strings.Join(serviceCalls[site], " ") != leaseWaitServiceCalls[site]
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(values)), slices.Collect(maps.Keys(leaseWaitValueUses))) {
		failures["lease_wait_value:"+site] = values[site] != leaseWaitValueUses[site]
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(carried)), leaseWaitCarried) {
		failures["lease_wait_carry:"+site] = carried[site] != map[bool]int{true: 1}[slices.Contains(leaseWaitCarried, site)]
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(read)), leaseWaitCarryReaders) {
		failures["lease_wait_carry:"+site] = failures["lease_wait_carry:"+site] || read[site] != map[bool]int{true: 1}[slices.Contains(leaseWaitCarryReaders, site)]
	}
	for file, text := range leaseWaitCarryTexts {
		failures["lease_wait_carry"] = failures["lease_wait_carry"] || strings.Count(lf[file], text) != 1
	}
	// Callbacks and session-bound readers use the same context as the call sites
	// checked above. These bindings are not first arguments to named readers.
	for site, text := range map[string]string{
		"update_admit_cold_linux.go:readUpdateAdmissionPG:reader":                 "reader := updateCopySession{ctx: ctx, dir: root}",
		"update_admit_cold_linux.go:readUpdateAdmissionDescriptor:reader":         "reader := updateCopySession{ctx: ctx}",
		"update_admit_cold_linux.go:readUpdateAdmissionService:artifacts":         "service(ctx, s.scope)",
		"update_admit_cold_linux.go:readUpdateAdmissionService:manager":           "artifacts.inspect(ctx, d)",
		updateAdmissionSourceFile + ":admitUpdateCold:volume":                     ", s.store.scope.InstallationID, nil)",
		updateAdmissionSourceFile + ":admitUpdateCold:earlier_boot":               ", true, func(work context.Context, _ updateStoreScope)",
		updateAdmissionSourceFile + ":readUpdateServiceArtifacts:registration":    "registration(ctx)",
		updateAdmissionSourceFile + ":readUpdateServiceArtifacts:manager":         "inspect: adapter.Inspect",
		"update_copy_port_linux.go:checkCommandRoom:measure":                      "measure(ctx, plan.ReserveBlockSize, beforeAllocation)",
		"update_copy_port_linux.go:checkCommandSweptRoom:measure":                 "measure(ctx, unit)",
		updatePreparationSourceFile + ":readCommandRoom:measure":                  "measure(ctx, block, claims)",
		updateCandidateSourceFile + ":readCommandMigrationCopy:copied":            "copied := updateCopySession{ctx: ctx, key: key, prep: prep,",
		updateCandidateSourceFile + ":startCommandCandidate:start":                "s.store.startUpdatePostgres(ctx, start)",
		"update_witness_linux.go:publishUpdateCopyWitness":                        "c.compareAdmittedCopyMembers(inv)",
		"update_witness_linux.go:compareAdmittedCopyMembers":                      "c.compareCopyMember(root, e.Path, st, e)",
		"update_witness_linux.go:withCopyMember":                                  "read(io.LimitReader(checkpointContextReader{c.ctx, f}, before.Size+1))",
		"update_target_linux.go:withUpdateTargetPostgres:reader":                  "checkpointContextReader{ctx: ctx, reader: f}",
		updateDiscardFile + ":withCommandAbortStep:step":                          leaseWaitCommandAbortStepCall,
		updateForwardSourceFile + ":finishCommandForward:read":                    "return read(ctx)",
		updateForwardSourceFile + ":readCommandForwardRoom:measure":               "missing, err := read(ctx, key, work)",
		updateStatusSourceFile + ":readUpdateStatusRecords:judge":                 "judge(ctx, shown)",
		updateStatusSourceFile + ":readUpdateStatusRecords:ask":                   "ask(ctx, prep.Initial.Counter, input, progress)",
		updateStatusSourceFile + ":readUpdateStatusRecords:revision":              "revision(ctx)",
		"update_recovery_source_linux.go:readUpdateRecoverySource:held":           "d := updateDisposalSession{ctx: ctx, store: *s.store, parent: parent, prep: prep}",
		leaseWaitPhysicalFile + ":observeCommandPhysical:held":                    leaseWaitPhysicalSession,
		"update_ticket_linux.go:readPhysicalUpdateMoveTicket:reader":              leaseWaitPhysicalTicketReader,
		"update_recovery_source_linux.go:observeUpdateRecoveryCommitted:ticket":   "c := updateCopySession{ctx: d.ctx, dir: d.parent}",
		"update_recovery_source_linux.go:compareUpdateRecoveryWitness:reader":     "c := updateCopySession{ctx: ctx, store: d.store, dir: copyDir, key: updateTxnKey{operation: p.OperationID}}",
		"update_recovery_source_linux.go:compareUpdateRecoveryWitness:comparison": "c.compareCopyTree(inventory, true)",
		"update_recovery_source_linux.go:observeUpdateRecoveryTicket:layout":      "l.observeUpdateLand(ctx, 0)",
		"update_recovery_source_linux.go:observeUpdateRecoveryTicket:hold":        "check: s.updateLandingScope(ticket, true)",
		updateLandStepFile + ":landUpdateOperation:reader":                        leaseWaitLandStepReader,
		leaseWaitPhysicalFile + ":readUpdatePhysicalNames:reader":                 leaseWaitLandStepReader,
		leaseWaitForwardPGScope: leaseWaitForwardPGReader,
	} {
		file, _, _ := strings.Cut(site, ":")
		failures["lease_wait_scope:"+site] = strings.Count(lf[file], text) != 1
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(released)), slices.Collect(maps.Keys(leaseWaitReleasedCallers))) {
		failures["lease_wait_released:"+site] = failures["lease_wait_released:"+site] || !slices.Contains(leaseWaitReleased, site) && released[site] != leaseWaitReleasedCallers[site]
	}
	for _, name := range leaseWaitOpeners {
		failures["lease_wait_unknown:"+name] = !slices.ContainsFunc(resolved[:], func(names map[string]bool) bool { return names[name] })
	}
	for _, name := range names {
		parsed := row.entry(name, lf[name], parser.ParseComments)
		if failures["parse:"+name] = parsed.err != nil; parsed.err != nil {
			continue
		}
		facts := leaseWaitWalk(parsed, name, lf[name])
		for key, bad := range facts.failures {
			failures[key] = failures[key] || bad
		}
		for key, count := range facts.counts {
			counts[key] += count
		}
		// These maps are all keyed by filename and declaration.
		maps.Copy(found, facts.found)
		maps.Copy(entries, facts.entries)
		maps.Copy(detached, facts.detached)
		maps.Copy(reassigned, facts.reassigned)
	}
	for _, site := range leaseWaitSites {
		failures["lease_wait_caller:"+site] = failures["lease_wait_caller:"+site] || !found[site+":open"]
	}
	failures["lease_wait_body"] = failures["lease_wait_body"] || counts["waitOutLease"] != 1
	failures["lease_wait_values"] = failures["lease_wait_values"] || counts["leaseWait"] != 1
	failures["lease_wait_lock"] = failures["lease_wait_lock"] || counts["openLockFile"] != 1
	for _, site := range slices.Concat(slices.Collect(maps.Keys(placeholders)), slices.Collect(maps.Keys(leaseWaitPlaceholders))) {
		failures["lease_wait_placeholder:"+site] = failures["lease_wait_placeholder:"+site] || placeholders[site] != leaseWaitPlaceholders[site]
	}
	for file, texts := range leaseWaitDetachedTexts {
		for _, text := range texts {
			failures["lease_wait_detached"] = failures["lease_wait_detached"] || strings.Count(lf[file], text) != 1
		}
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(detached)), slices.Collect(maps.Keys(leaseWaitDetachedNames))) {
		failures["lease_wait_detached"] = failures["lease_wait_detached"] || detached[site] != leaseWaitDetachedNames[site] ||
			strings.Contains(site, ":(*Cell).") && !entries[site]
	}
	for _, site := range slices.Concat(leaseWaitReleased, leaseWaitDetachedHeld) {
		failures["lease_wait_detached"] = failures["lease_wait_detached"] || placeholders[site] != 0
	}
	for _, site := range slices.Concat(slices.Collect(maps.Keys(reassigned)), leaseWaitReleased[:3]) {
		want := map[bool]int{true: 1}[slices.Contains(leaseWaitReleased[:3], site)]
		for read := range strings.SplitSeq(leaseWaitUpdateContextReaders[site], "; ") {
			if read == "ctx = updateOperation(ctx)" {
				want++
			}
		}
		if site == "service_control_exit.go:(*Cell).ExitServiceHost" || site == "lifecycle.go:(*Cell).Remove" {
			want = 1 // the transaction or shutdown deadline derives from the caller
		}
		if site == "update_pgdepart_linux.go:(updatePGDeparture).recheckUpdatePGDeparture" {
			want = 1 // the lease context pin requires the saved operation
		}
		if site == "service_supervisor.go:(*supervisor).command" {
			// The whole command body is pinned in maintenanceHostSupervisorPins:
			// its optional health timeout and command marker both derive from ctx.
			want = 2
		}
		failures["lease_wait_reassigned:"+site] = reassigned[site] != want
	}
	for file, texts := range leaseWaitCutText {
		for _, text := range texts {
			cut := strings.Count(lf[file], text) != 1
			failures["lease_wait_cut:"+file] = failures["lease_wait_cut:"+file] || cut
			failures["lease_wait_cut"] = failures["lease_wait_cut"] || cut // 2A's key, kept
		}
	}
	for key, failed := range failures {
		if failed {
			result = append(result, key)
		}
	}
	slices.Sort(result)
	return result
}

type leaseWaitFileFacts struct {
	failures, found, entries     map[string]bool
	counts, detached, reassigned map[string]int
}

// Only syntax and pins enter these walks. Keep the package-wide counts,
// comparisons with typed calls and completeness checks in leaseWaitAnalyze.
func leaseWaitWalk(parsed *sourceParse, name, source string) *leaseWaitFileFacts {
	parsed.leaseOnce.Do(func() {
		file, fset := parsed.file, sourceFileSet
		failures, found, entries := map[string]bool{}, map[string]bool{}, map[string]bool{}
		counts, detached, reassigned := map[string]int{}, map[string]int{}, map[string]int{}
		leaseWaitCheckUpdateContext(fset, name, file, failures)
		windows := strings.HasSuffix(name, "_windows.go") // or a build line only Windows meets
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if expression, err := constraint.Parse(comment.Text); err == nil && comment.Pos() < file.Package {
					windows = windows || expression.Eval(func(tag string) bool { return tag == "windows" }) && !expression.Eval(func(tag string) bool { return tag == "linux" || tag == "unix" })
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			var targets []ast.Expr // what node assigns or exposes to assignment
			switch node := node.(type) {
			case *ast.Ident:
				failures["lease_wait_windows"] = failures["lease_wait_windows"] || windows && (node.Name == "waitOutLease" || node.Name == "leaseWait")
				// A local or non-function declaration of the name is a shadow (G1).
				failures["lease_wait_shadow:"+name] = failures["lease_wait_shadow:"+name] || node.Name == "waitOutLease" && node.Obj != nil && node.Obj.Kind != ast.Fun
			case *ast.AssignStmt:
				targets = node.Lhs
			case *ast.IncDecStmt:
				targets = []ast.Expr{node.X}
			case *ast.UnaryExpr:
				targets = []ast.Expr{map[bool]ast.Expr{true: node.X}[node.Op == token.AND]}
			case *ast.RangeStmt:
				targets = []ast.Expr{node.Key, node.Value}
			case *ast.ValueSpec:
				for index, identifier := range node.Names {
					if identifier.Name == "leaseWait" {
						counts["leaseWait"]++
						failures["lease_wait_values"] = failures["lease_wait_values"] || name != "files_other.go" || len(node.Values) != len(node.Names) || node.Type != nil ||
							leaseWaitPrint(fset, node.Values[index]) != leaseWaitValues
					}
				}
			}
			for _, target := range targets {
				if target == nil {
					continue
				}
				text := strings.TrimLeft(types.ExprString(target), "(")
				failures["lease_wait_values"] = failures["lease_wait_values"] || text == "leaseWait" || strings.HasPrefix(text, "leaseWait.") || strings.HasPrefix(text, "leaseWait)")
			}
			return true
		})
		for _, declaration := range file.Decls {
			referencesDeclarations(declaration, func(owner string, node ast.Node) {
				function, _ := node.(*ast.FuncDecl) // G1: a layer declaration that assigns or exposes its own context
				function = leaseWaitHolder(function, node)
				// A method-value count alone cannot tell whether repair and reconcile traded hooks.
				if name == "service_supervisor.go" && owner == "newSupervisor" {
					failures["lease_wait_value:"+name+":"+owner] = failures["lease_wait_value:"+name+":"+owner] ||
						function == nil || function.Body == nil || len(function.Body.List) == 0 ||
						!strings.Contains(leaseWaitPrint(fset, function.Body.List[0]), "health: c.ServiceHealth,") ||
						!strings.Contains(leaseWaitPrint(fset, function.Body.List[0]), "reconcile: c.reconcileServiceBoot,")
				}
				_, service := leaseWaitServiceCalls[name+":"+owner]
				layer := function != nil && (service || slices.Contains(leaseWaitOpeners, owner) || slices.Contains(leaseWaitReleased, name+":"+owner))
				ast.Inspect(node, func(node ast.Node) bool {
					var targets []ast.Expr
					switch node := node.(type) {
					case *ast.Ident:
						if node.Name == "leaseWaitDetached" || node.Name == "leaseWaitDetachedKey" {
							detached[name+":"+owner]++
						}
					case *ast.AssignStmt:
						targets = node.Lhs
					case *ast.UnaryExpr:
						targets = []ast.Expr{map[bool]ast.Expr{true: node.X}[node.Op == token.AND]}
					case *ast.RangeStmt:
						targets = []ast.Expr{node.Key, node.Value}
					}
					for _, target := range targets {
						reassigned[name+":"+owner] += map[bool]int{true: 1}[layer && leaseWaitOwnContext(function, target)]
					}
					return true
				})
				if function != nil && function.Body != nil && len(function.Body.List) > 0 && strings.HasPrefix(owner, "(*Cell).") {
					first, _ := function.Body.List[0].(*ast.AssignStmt) // ctx = leaseWaitDetached(ctx), ctx its own
					entries[name+":"+owner] = first != nil && leaseWaitPrint(fset, first) == "ctx = leaseWaitDetached(ctx)" && leaseWaitOwnContext(function, first.Rhs[0].(*ast.CallExpr).Args[0])
				}
			})
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			if bare := *function; function.Name.Name == "waitOutLease" {
				bare.Doc, counts["waitOutLease"] = nil, counts["waitOutLease"]+1
				failures["lease_wait_body"] = failures["lease_wait_body"] || name != "files_other.go" || leaseWaitPrint(fset, &bare) != leaseWaitBody
			} else if function.Name.Name == "openLockFile" && name == "lock_unix.go" {
				bare.Doc, counts["openLockFile"] = nil, counts["openLockFile"]+1
				failures["lease_wait_lock"] = failures["lease_wait_lock"] || leaseWaitPrint(fset, &bare) != leaseWaitLock
			}
			site, nonblocking, calls := name+":"+function.Name.Name, false, []*ast.CallExpr(nil)
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					calls = append(calls, call)
				} else if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "O_NONBLOCK" {
					nonblocking = true
				}
				return true
			})
			// Every open in a file that holds a site is examined, not only where
			// O_NONBLOCK is named (G1); the plain open stays exactly a pass-through.
			holds := slices.ContainsFunc(leaseWaitSites, func(held string) bool { return strings.HasPrefix(held, name+":") })
			if site == leaseWaitPlain {
				failures["lease_wait_caller:"+site] = writerOneReturn(function.Body) != "return os.OpenFile(path, flags, mode)"
				continue
			} else if found[site] = !windows && site != leaseWaitExcluded && (nonblocking || holds || slices.Contains(leaseWaitSites, site)); !found[site] {
				continue
			}
			copyWaits := 0
			for _, call := range calls {
				if site == leaseWaitDrillCopySite && types.ExprString(call.Fun) == "waitOutLease" {
					copyWaits++
					start, end := fset.PositionFor(call.Pos(), false).Offset, fset.PositionFor(call.End(), false).Offset
					found[site+":open"] = copyWaits == 1 && len(call.Args) == 4 &&
						leaseWaitOwnContext(function, call.Args[0]) && source[start:end] == leaseWaitDrillCopyOpen
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && (slices.Contains([]string{"os.Open", "os.OpenFile", "syscall.Open", "unix.Open"}, types.ExprString(selector)) || selector.Sel.Name == "OpenFile") {
					failures["lease_wait_caller:"+site] = failures["lease_wait_caller:"+site] || !leaseWaitThrough(function, calls, call)
					found[site+":open"] = true
				} else if types.ExprString(call.Fun) == "privateBeneathOpen" {
					failures["lease_wait_caller:"+site] = failures["lease_wait_caller:"+site] || !leaseWaitBeneath(function, calls, call)
					found[site+":open"] = true
				}
			}
		}
		parsed.lease = &leaseWaitFileFacts{failures, found, entries, counts, detached, reassigned}
	})
	return parsed.lease
}

// leaseWaitCutStub declares the cut files.go declares, so that files_other.go
// type-checks alone.
const leaseWaitCutStub = "\ntype leaseWaitCut struct{ cause error }\n\nfunc (e *leaseWaitCut) Error() string { return e.cause.Error() }\n"

// leaseWaitGate type-checks files_other.go alone as goos builds it, standard
// packages from source, and returns the constant value of the gate that comes
// before the EWOULDBLOCK test: true returns the first open's result (P4).
func leaseWaitGate(row *sourceParses, goos, source string) (first, ok bool) {
	target, fset, packages := build.Default, token.NewFileSet(), map[string]*types.Package{"unsafe": types.Unsafe}
	target.GOOS, target.GOARCH, target.CgoEnabled = goos, "arm64", false
	var importer readers4Importer
	importer = func(path string) (*types.Package, error) {
		if packages[path] != nil {
			return packages[path], nil
		}
		found, err := target.Import(path, "", 0)
		files := []*ast.File(nil)
		for index := 0; err == nil && index < len(found.GoFiles); index++ {
			var file *ast.File
			file, err = parser.ParseFile(fset, filepath.Join(found.Dir, found.GoFiles[index]), nil, parser.SkipObjectResolution)
			files = append(files, file)
		}
		if err != nil {
			return nil, err
		}
		packages[path], _ = (&types.Config{Importer: importer, Error: func(error) {}}).Check(path, fset, files, nil)
		return packages[path], nil
	}
	matcher := target
	matcher.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(source)), nil }
	match, err := matcher.MatchFile(".", "files_other.go")
	file, parseErr := row.parse("files_other.go", source, 0)
	var wait *ast.FuncDecl
	for index := 0; err == nil && parseErr == nil && index < len(file.Decls); index++ {
		if function, isFunction := file.Decls[index].(*ast.FuncDecl); isFunction && function.Name.Name == "waitOutLease" {
			wait = function
		}
	}
	if !match || wait == nil {
		return false, false
	}
	// Add the shared file before the private arm64 imports, keeping their
	// positions disjoint from the gate's range as in the original check.
	fset.AddExistingFiles(sourceFileSet.File(wait.Pos()))
	info, value, seen := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}, constant.Value(nil), false
	ok = true
	_, _ = (&types.Config{Importer: importer, Error: func(err error) {
		ok = ok && (err.(types.Error).Pos < wait.Pos() || err.(types.Error).Pos >= wait.End())
	}}).Check("localcell", fset, []*ast.File{file}, info)
	ast.Inspect(wait.Body, func(node ast.Node) bool {
		if branch, isIf := node.(*ast.IfStmt); isIf && !seen {
			if or, isOr := branch.Cond.(*ast.BinaryExpr); isOr && or.Op == token.LOR {
				value = info.Types[or.X].Value
			}
			seen = true
		}
		return !seen
	})
	ok = ok && value != nil && value.Kind() == constant.Bool
	return ok && constant.BoolVal(value), ok
}

// leaseWaitPair checks a row with its own ending builder and the real contract.
func leaseWaitPair(sources map[string]string, ended func(map[string]string, string) map[string]string, check func([]string)) {
	leaseWaitPairWith(sources, ended, leaseWaitNormalize, leaseWaitAnalyze, check)
}

func leaseWaitPairWith(sources map[string]string, ended func(map[string]string, string) map[string]string,
	normalize func(map[string]string) map[string]string, analyze func([]string, map[string]string) []string, check func([]string)) {
	rawLF, rawCRLF := ended(sources, "\n"), ended(sources, "\r\n")
	lfNames, crlfNames := slices.Sorted(maps.Keys(rawLF)), slices.Sorted(maps.Keys(rawCRLF))
	lf, crlf := normalize(rawLF), normalize(rawCRLF)
	shared := slices.Equal(lfNames, crlfNames) && maps.Equal(lf, crlf)
	keys := analyze(lfNames, lf)
	check(keys)
	if !shared {
		keys = analyze(crlfNames, crlf)
	}
	check(keys)
}

func TestLeaseWaitRetainedEndings(t *testing.T) {
	const name, original = "lease_endings.go", "a\r\r\nb\nc\r\n"
	retainSource(name, original)
	lf := strings.ReplaceAll(original, "\r\n", "\n")
	for _, text := range []string{original, lf, strings.ReplaceAll(lf, "\n", "\r\n"), original + "edit"} {
		input := map[string]string{name: text}
		for _, ending := range []string{"\n", "\r\n"} {
			if !maps.Equal(leaseWaitEnding(input, ending), referencesEnding(input, ending)) {
				t.Fatalf("cached ending %q changed the bytes of %q", ending, text)
			}
		}
	}
}

func TestLeaseWaitBodyEdit(t *testing.T) {
	const file = "lease_body.go"
	const text = `package fixture
import "unsafe"
func size() uintptr { return unsafe.Sizeof(1) }
func read() int { return 1 }
type box[T any] struct{}
func (box[T]) get() int { return 2 }
`
	const other = "package fixture\nvar x = indirect()\nfunc indirect() int { return read() }\n"
	var row sourceParses
	defer row.close()
	parse := func(name, source string) *ast.File {
		f, err := row.parse(name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	config := types.Config{Importer: readers4Importer(func(string) (*types.Package, error) { return types.Unsafe, nil })}
	for _, ending := range []string{"\n", "\r\n"} {
		sources := referencesEnding(map[string]string{file: text, "other.go": other}, ending)
		files := []*ast.File{parse(file, sources[file]), parse("other.go", sources["other.go"])}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		if _, err := config.Check("fixture", sourceFileSet, files, info); err != nil {
			t.Fatal(err)
		}
		clean := leaseWaitCheck{files: files, text: sources, declarations: leaseWaitDeclarations(files, info)}
		for _, test := range []struct {
			name, before, after string
			body, usable        bool
		}{
			{"body", "Sizeof(1)", "Sizeof(100)", true, true},
			{"unused import", "unsafe.Sizeof(1)", "1", true, false},
			{"type error", "Sizeof(1)", "Sizeof(missing)", true, false},
			{"initialization cycle", "return 1", "return x", false, false},
			{"generic receiver", "return 2", "return 3", false, false},
			{"signature", "size()", "size(n int)", false, false},
			{"extra declaration", "Sizeof(1)", "Sizeof(1) }; func added() {", false, false},
		} {
			edited := maps.Clone(sources)
			edited[file] = strings.Replace(sources[file], test.before, test.after, 1)
			changed := parse(file, edited[file])
			edit := clean.bodyEdit([]*ast.File{changed, files[1]}, edited)
			if (edit == 0) != test.body {
				t.Fatalf("%s with %q: unexpected body edit index %d", test.name, ending, edit)
			}
			if edit == 0 {
				pkg, _ := clean.recheck(config, "fixture", changed, edit, len(text)+len(other))
				if (pkg != nil) != test.usable {
					t.Fatalf("%s with %q: unexpected recheck result", test.name, ending)
				}
			}
		}
	}
}

func TestLeaseWaitContractPair(t *testing.T) {
	lf := map[string]string{"p.go": "x\n"}
	crlf := map[string]string{"p.go": "x\r\n"}
	dropQ := func(sources map[string]string) map[string]string {
		normalized := leaseWaitNormalize(sources)
		if strings.Contains(sources["p.go"], "\r\n") {
			delete(normalized, "q.go")
		}
		return normalized
	}
	verdictLF := []string{"p.go=x\n"}
	for _, row := range []struct {
		name             string
		rawLF, rawCRLF   map[string]string
		normalize        func(map[string]string) map[string]string
		calls            int
		wantLF, wantCRLF []string
		countFail        string
	}{
		{"equal", lf, crlf, leaseWaitNormalize, 1, verdictLF, verdictLF, "equal normalized sources did not share one analysis"},
		{"broken_normalizer", lf, crlf, maps.Clone[map[string]string], 2, verdictLF, []string{"p.go=x\r\n"}, "distinct raw endings did not receive separate analyses"},
		{"one_byte", lf, map[string]string{"p.go": "y\r\n"}, leaseWaitNormalize, 2, verdictLF, []string{"p.go=y\n"}, "a changed byte did not trigger a second analysis"},
		{"missing_file", lf, map[string]string{}, leaseWaitNormalize, 2, verdictLF, nil, "a missing file did not trigger a second analysis"},
		{"added_file", lf, map[string]string{"p.go": "x\r\n", "q.go": ""}, leaseWaitNormalize, 2, verdictLF, []string{"p.go=x\n", "q.go="}, "an added file did not trigger a second analysis"},
		{"renamed_file", lf, map[string]string{"q.go": "x\r\n"}, leaseWaitNormalize, 2, verdictLF, []string{"q.go=x\n"}, "a renamed file did not trigger a second analysis"},
		{"dropped_file", lf, map[string]string{"p.go": "x\r\n", "q.go": "y\r\n"}, dropQ, 2, verdictLF, []string{"p.go=x\n", "q.go="}, "a dropped raw name did not trigger a second analysis"},
		{"lf_needs_normalization", crlf, map[string]string{"p.go": "y\r\n"}, leaseWaitNormalize, 2, verdictLF, []string{"p.go=y\n"}, "different normalized endings shared one analysis"},
		{"swapped_contents", map[string]string{"p.go": "x", "q.go": "y"}, map[string]string{"p.go": "y", "q.go": "x"}, leaseWaitNormalize, 2,
			[]string{"p.go=x", "q.go=y"}, []string{"p.go=y", "q.go=x"}, "swapped file contents did not trigger a second analysis"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ended := func(sources map[string]string, ending string) map[string]string {
				if ending == "\n" {
					return sources
				}
				return row.rawCRLF
			}
			calls := 0
			analyze := func(names []string, sources map[string]string) []string {
				calls++
				var keys []string
				for _, name := range names {
					keys = append(keys, name+"="+sources[name])
				}
				clear(sources) // Sharing must be decided before analysis.
				return keys
			}
			var verdicts [][]string
			leaseWaitPairWith(row.rawLF, ended, row.normalize, analyze, func(keys []string) { verdicts = append(verdicts, keys) })
			if calls != row.calls {
				t.Fatal(row.countFail)
			}
			if len(verdicts) != 2 {
				t.Fatal("the pair did not check both endings")
			}
			if !slices.Equal(verdicts[0], row.wantLF) {
				t.Fatal("the LF check did not receive its own verdict")
			}
			if !slices.Equal(verdicts[1], row.wantCRLF) {
				t.Fatal("the CRLF check did not receive its own verdict")
			}
		})
	}
	t.Run("lf_check_first", func(t *testing.T) {
		calls, checks := 0, 0
		defer func() {
			if recover() != "second analysis" {
				t.Fatal("the second analysis did not panic")
			}
			if checks != 1 {
				t.Fatal("the LF verdict was not checked before the second analysis")
			}
		}()
		leaseWaitPairWith(lf, referencesEnding, maps.Clone[map[string]string], func(_ []string, _ map[string]string) []string {
			calls++
			if calls == 2 {
				panic("second analysis")
			}
			return nil
		}, func([]string) { checks++ })
	})
	t.Run("missing_normalized_source", func(t *testing.T) {
		if !slices.Contains(leaseWaitAnalyze([]string{"lost.go"}, nil), "parse:lost.go") {
			t.Fatal("the analysis lost the parse key for a missing normalized source")
		}
	})
	t.Run("normalize_once", func(t *testing.T) {
		sources := map[string]string{"checkpoint.go": "package localcell\n/*\n" + strings.Join(leaseWaitCutText["checkpoint.go"], "\n") + "*/\n"}
		ended := func(input map[string]string, ending string) map[string]string {
			return referencesEnding(input, strings.ReplaceAll(ending, "\r", "\r\r"))
		}
		var cut []bool
		leaseWaitPair(sources, ended, func(keys []string) { cut = append(cut, slices.Contains(keys, "lease_wait_cut:checkpoint.go")) })
		if len(cut) != 2 {
			t.Fatal("the bound contract did not check both endings")
		}
		if cut[0] {
			t.Fatal("the LF verdict lost the checkpoint text")
		}
		if !cut[1] {
			t.Fatal("the CRLF verdict accepted checkpoint text normalized twice")
		}
	})
}

// Find the WORK question just before each local OPERATION admission.
// Stop at a nested block so that its own preceding statement defines its boundary.
func leaseWaitUpdateAdmissionQuestions(fn ast.Node) []*ast.CallExpr {
	var questions []*ast.CallExpr
	for node := range ast.Preorder(fn) {
		block, ok := node.(*ast.BlockStmt)
		if !ok {
			continue
		}
		for index := 1; index < len(block.List); index++ {
			prior, ok := block.List[index-1].(*ast.IfStmt)
			if !ok {
				continue
			}
			var admits bool
			ast.Inspect(block.List[index], func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && types.ExprString(call.Fun) == "updateOperation" {
					admits = true
				}
				_, nested := node.(*ast.BlockStmt)
				return !nested
			})
			if admits {
				ast.Inspect(prior, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						switch types.ExprString(call.Fun) {
						case "ctx.Err", "c.ctx.Err":
							questions = append(questions, call)
						}
					}
					_, nested := node.(*ast.BlockStmt)
					return !nested
				})
			}
		}
	}
	return questions
}

// contractRowName makes a subtest name of a declaration's name. CI's checker of
// test streams refuses a name that holds a bracket or a star.
func contractRowName(declaration string) string {
	return strings.NewReplacer("(", "", ")", "", "*", "").Replace(declaration)
}

// Exercise the source checks on a fresh in-memory copy of each edited file.
// Every transformation preserves Go syntax and the types of the changed expressions.
func TestLeaseWaitUpdateContextRows(t *testing.T) {
	const privatePGContext = "lease_wait_update_context:" + updatePrivatePGOriginSite
	sources := leaseWaitNormalize(admissionReadSources(t))
	var originals sourceParses
	defer originals.close()
	check := func(t *testing.T, name, edited string, want ...string) {
		t.Helper()
		var row sourceParses
		defer row.close()
		for _, ending := range []string{"\n", "\r\n"} {
			raw := strings.ReplaceAll(edited, "\n", ending)
			fset := sourceFileSet
			file, err := row.parse(name, strings.ReplaceAll(raw, "\r\n", "\n"), parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			failed := map[string]bool{}
			leaseWaitCheckUpdateContext(fset, name, file, failed)
			if name == leaseWaitUpdateContextFile {
				failed["lease_wait_carry"] = strings.Count(strings.ReplaceAll(raw, "\r\n", "\n"), leaseWaitCarryTexts[name]) != 1
			}
			var keys []string
			for _, key := range slices.Sorted(maps.Keys(failed)) {
				if failed[key] {
					keys = append(keys, key)
				}
			}
			if !slices.Equal(keys, want) {
				t.Fatalf("line ending %q reported %v, want %v", ending, keys, want)
			}
		}
	}
	t.Run("checked_in_pins", func(t *testing.T) {
		files := map[string]bool{}
		for site := range leaseWaitUpdateContextPins {
			name, _, _ := strings.Cut(site, ":")
			files[name] = true
		}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			t.Run(name, func(t *testing.T) { check(t, name, sources[name]) })
		}
	})
	for _, row := range []struct{ name, pin string }{
		{"forward_sql_login_timeout", leaseWaitForwardSQLLoginContext},
		{"forward_sql_record_timeout", leaseWaitForwardSQLRecordContext},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := sources[leaseWaitForwardPGFile]
			if strings.Count(source, row.pin) != 1 {
				t.Fatal("forward SQL timeout must be bound once")
			}
			mutation := strings.Replace(row.pin, "context.WithTimeout(ctx, s.cell.cfg.Timeout)", "context.WithCancel(ctx)", 1)
			check(t, leaseWaitForwardPGFile, strings.Replace(source, row.pin, mutation, 1), "lease_wait_update_context:"+leaseWaitForwardSQL)
		})
	}
	t.Run("pg_departure_detached_calls", func(t *testing.T) {
		source := sources[updatePGDepartureFile]
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, updatePGDepartureFile, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !slices.Contains([]string{"departUpdatePostgres", "readUpdatePGDepartureAttempts",
				"checkUpdatePGDepartureFinal", "readUpdatePGDepartureFinal", "finishUpdatePGDeparture"}, fn.Name.Name) {
				continue
			}
			counts := map[string]int{}
			for node := range ast.Preorder(fn.Body) {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 || types.ExprString(call.Args[0]) != "ctx" {
					continue
				}
				callee := types.ExprString(call.Fun)
				if callee == "updateOperation" {
					continue // The OPERATION admission rows exercise this read.
				}
				counts[callee]++
				t.Run(fn.Name.Name+"/"+callee+"/"+strconv.Itoa(counts[callee]), func(t *testing.T) {
					arg := call.Args[0]
					start, end := fset.Position(arg.Pos()).Offset, fset.Position(arg.End()).Offset
					owner := "(" + updateReceiverName(fn) + ")." + fn.Name.Name
					check(t, updatePGDepartureFile, source[:start]+"context.WithoutCancel(ctx)"+source[end:],
						"lease_wait_update_context:"+updatePGDepartureFile+":"+owner)
				})
			}
		}
	})
	for _, row := range []struct{ name, owner, anchor, argument string }{
		{"admission", updateHealthOwner, "s.checkHeldUpdateProgress(ctx,", "ctx"},
		{"event_13", updateHealthOwner, "s.appendHeldUpdateEvent(ctx, input.subject, &head, updateActivated,", "ctx"},
		{"delivery_bound", updateHealthOwner, "context.WithDeadline(ctx, proof.delivery)", "ctx"},
		{"server_launch", updateHealthOwner, "launchUpdateProcess(deliveryCtx, s, proof.server.intent,", "deliveryCtx"},
		{"worker_launch", updateHealthOwner, "launchUpdateProcess(deliveryCtx, s, proof.worker.intent,", "deliveryCtx"},
		{"server_endpoint", updateHealthOwner, "checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, server,", "deliveryCtx"},
		{"worker_endpoint", updateHealthOwner, "checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, worker,", "deliveryCtx"},
		{"endpoint_limit", "checkUpdateHealthEndpoint", "role updateHealthRole) error {\n\texchangeCtx, cancel := context.WithTimeout(ctx, limit)", "ctx"},
		{"endpoint_exchange", "checkUpdateHealthEndpoint", "process.checkUpdateProofEndpoint(exchangeCtx,", "exchangeCtx"},
		{"event_14", updateHealthOwner, "s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateActivated,", "deliveryCtx"},
		{"event_15", updateHealthOwner, "s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateHealthVerified,", "deliveryCtx"},
		{"server_exchange", updateHealthOwner, "s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, server,", "deliveryCtx"},
		{"worker_exchange", updateHealthOwner, "s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, worker,", "deliveryCtx"},
		{"grant_limit", updateHealthExchangeOwner, "role.intent.Role + \"_grant\")\n\texchangeCtx, cancel := context.WithTimeout(ctx, limit)", "ctx"},
		{"grant_hold", updateHealthExchangeOwner, "updateProcessHolds(exchangeCtx, s)", "exchangeCtx"},
		{"grant_send", updateHealthExchangeOwner, "process.sendUpdateProofGrant(exchangeCtx,", "exchangeCtx"},
		{"grant_answer", updateHealthExchangeOwner, "role.line.ReceiveAnswer(exchangeCtx)", "exchangeCtx"},
		{"hold_bound", updateHealthOwner, "context.WithDeadline(ctx, proof.hold)", "ctx"},
		{"sql_bound", updateHealthOwner, "context.WithTimeout(holdCtx, s.cell.cfg.Timeout)", "holdCtx"},
		{"sql_record", updateHealthOwner, "s.recordUpdateSQL(sqlCtx,", "sqlCtx"},
		{"event_16", updateHealthOwner, "s.appendHeldUpdateEvent(holdCtx, input.subject, &head, updateHealthVerified,", "holdCtx"},
		{"operation_bound", updateHealthOwner, "context.WithDeadline(updateOperation(ctx), proof.hold)", "updateOperation(ctx)"},
		{"binding", updateHealthOwner, "s.readUpdateHealthBinding(gateCtx,", "gateCtx"},
		{"binding_progress", updateHealthBindingOwner, "s.readUpdateHealthProgress(ctx, subject, 16)", "ctx"},
		{"binding_log", updateHealthProgressOwner, "s.cell.readUpdateLog(ctx)", "ctx"},
		{"binding_settlement", updateHealthProgressOwner, "s.cell.settleUpdateProgress(ctx,", "ctx"},
		{"gate", updateHealthOwner, "probe.NewSwitchGate(gateCtx,", "gateCtx"},
	} {
		t.Run("health_"+row.name+"_detached", func(t *testing.T) {
			source := sources[updateHealthFile]
			if strings.Count(source, row.anchor) != 1 {
				t.Fatal("health mutation anchor must match once")
			}
			mutation := strings.Replace(row.anchor, row.argument, "context.WithoutCancel("+row.argument+")", 1)
			check(t, updateHealthFile, strings.Replace(source, row.anchor, mutation, 1), "lease_wait_update_context:"+updateHealthFile+":"+row.owner)
		})
	}

	for _, site := range slices.Sorted(maps.Keys(leaseWaitUpdateContextReaders)) {
		name, owner, _ := strings.Cut(site, ":")
		fset := sourceFileSet
		source := sources[name]
		file, err := originals.parse(name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		num := 0
		for _, declaration := range file.Decls {
			referencesDeclarations(declaration, func(declared string, node ast.Node) {
				if declared != owner {
					return
				}
				for index, question := range leaseWaitUpdateAdmissionQuestions(node) {
					t.Run(contractRowName(site)+"/admission/"+strconv.Itoa(index+1), func(t *testing.T) {
						start, end := fset.Position(question.Pos()).Offset, fset.Position(question.End()).Offset
						ctx := strings.TrimSuffix(types.ExprString(question.Fun), ".Err")
						edited := source[:start] + "context.WithoutCancel(" + ctx + ").Err()" + source[end:]
						check(t, name, edited, "lease_wait_update_context:"+site)
					})
				}
				for child := range ast.Preorder(node) {
					call, _ := child.(*ast.CallExpr)
					if call == nil || types.ExprString(call.Fun) != "updateOperation" {
						continue
					}
					num++
					t.Run(contractRowName(site)+"/"+strconv.Itoa(num), func(t *testing.T) {
						start, end := fset.Position(call.Pos()).Offset, fset.Position(call.End()).Offset
						edited := source[:start] + types.ExprString(call.Args[0]) + source[end:]
						check(t, name, edited, "lease_wait_update_context:"+site)
					})
				}
			})
		}
		if num == 0 {
			t.Errorf("no OPERATION reads at %s", site)
		}
	}

	// Detach each departure call separately, including the settlement closure's reread.
	const pgDeparture = "update_pgdepart_linux.go"
	pgSource := sources[pgDeparture]
	fset := sourceFileSet
	pgFile, err := originals.parse(pgDeparture, pgSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range pgFile.Decls {
		referencesDeclarations(declaration, func(owner string, node ast.Node) {
			index := 0
			for node := range ast.Preorder(node) {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 || types.ExprString(call.Args[0]) != "ctx" || types.ExprString(call.Fun) == "updateOperation" {
					continue
				}
				index++
				t.Run("pg_departure_detached/"+contractRowName(owner)+"/"+types.ExprString(call.Fun)+"/"+strconv.Itoa(index), func(t *testing.T) {
					start, end := fset.Position(call.Args[0].Pos()).Offset, fset.Position(call.Args[0].End()).Offset
					edited := pgSource[:start] + "context.WithoutCancel(ctx)" + pgSource[end:]
					check(t, pgDeparture, edited, "lease_wait_update_context:"+pgDeparture+":"+owner)
				})
			}
		})
	}

	for _, row := range []struct {
		name, file, before, after string
		want                      []string
	}{
		{"second_key_reader", "update_owner.go", "", "\nvar _ = context.Background().Value(updateOperationKey{})\n",
			[]string{"lease_wait_update_key:update_owner.go"}},
		{"setter_carries_work", leaseWaitUpdateContextFile, "context.WithValue(ctx, updateOperationKey{}, operation)", "context.WithValue(ctx, updateOperationKey{}, ctx)",
			[]string{"lease_wait_carry"}},
		{"getter_returns_work", leaseWaitUpdateContextFile, "return operation", "_ = operation\n\t\treturn ctx",
			[]string{"lease_wait_carry"}},
		{"helper_as_value", "update_owner.go", "if hold == nil || hold.RevalidatePair(updateOperation(ctx)", "if carried := updateOperation; hold == nil || hold.RevalidatePair(carried(ctx)",
			[]string{"lease_wait_update_context:update_owner.go:(*Cell).readUpdateStableOwner"}},
		{"detached_hold", "update_owner.go", "if hold == nil || hold.RevalidatePair(updateOperation(ctx)", "if hold == nil || hold.RevalidatePair(updateOperation(context.Background())",
			[]string{"lease_wait_update_context:update_owner.go:(*Cell).readUpdateStableOwner"}},
		{"shadowed_hold", "update_owner.go", "if hold == nil || hold.RevalidatePair(updateOperation(ctx)", "if ctx := context.WithoutCancel(ctx); hold == nil || hold.RevalidatePair(updateOperation(ctx)",
			[]string{"lease_wait_update_context:update_owner.go:(*Cell).readUpdateStableOwner"}},
		{"update_evidence_settlement_detached", "update_evidence.go", "return c.settleUpdateProgress(ctx, hold, log, subject, &s)", "return c.settleUpdateProgress(context.WithoutCancel(ctx), hold, log, subject, &s)",
			[]string{"lease_wait_update_context:update_evidence.go:(updateStore).readUpdateEvidence"}},
		{"update_evidence_settlement_store_lost", "update_evidence.go", "return c.settleUpdateProgress(ctx, hold, log, subject, &s)", "return c.settleUpdateProgress(ctx, hold, log, subject, nil)",
			[]string{"lease_wait_update_context:update_evidence.go:(updateStore).readUpdateEvidence"}},
		{"update_progress_replay_fence_detached", "update_progress.go", `raw, err := readUpdateStoreBytes(ctx, c.path("journal", "maintenance.json"))
		if !errors.Is(err, os.ErrNotExist)`, `raw, err := readUpdateStoreBytes(context.WithoutCancel(ctx), c.path("journal", "maintenance.json"))
		if !errors.Is(err, os.ErrNotExist)`, []string{"lease_wait_update_context:update_progress.go:(*Cell).observeUpdateProgressPrefix"}},
		{"update_progress_admission_check_detached", "update_progress.go", "hold.PublicationUnproved() || !store.checkUpdateStore(ctx)", "hold.PublicationUnproved() || !store.checkUpdateStore(context.WithoutCancel(ctx))",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_store_check_dropped", "update_progress.go", "hold.PublicationUnproved() || !store.checkUpdateStore(ctx)", "hold.PublicationUnproved()",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_closed_sync_detached", "update_progress.go", "settled, err := c.settleUpdateLog(ctx, hold, log, updateLogSuffix{}, store)", "settled, err := c.settleUpdateLog(context.WithoutCancel(ctx), hold, log, updateLogSuffix{}, store)",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_prefix_detached", "update_progress.go", "observed, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal || closed)", "observed, err := c.observeUpdateProgressPrefix(context.WithoutCancel(ctx), prefix, subject, terminal || closed)",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_sync_detached", "update_progress.go", "log, err := c.settleUpdateLog(ctx, hold, log, suffix, store)", "log, err := c.settleUpdateLog(context.WithoutCancel(ctx), hold, log, suffix, store)",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_reread_detached", "update_progress.go", "seen, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal)", "seen, err := c.observeUpdateProgressPrefix(context.WithoutCancel(ctx), prefix, subject, terminal)",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_progress_reread_check_detached", "update_progress.go", "if !store.checkUpdateStore(ctx) {", "if !store.checkUpdateStore(context.WithoutCancel(ctx)) {",
			[]string{"lease_wait_update_context:update_progress.go:(*Cell).settleUpdateProgress"}},
		{"update_disposal_progress_detached", "update_store.go", "seen, err := s.cell.observeUpdateProgressPrefix(ctx, log, subject, true)", "seen, err := s.cell.observeUpdateProgressPrefix(context.WithoutCancel(ctx), log, subject, true)",
			[]string{"lease_wait_update_context:update_store.go:(updateStore).readUpdateDisposalProgress"}},
		{"update_disposal_progress_includes_proposal", "update_store.go", "seen, err := s.cell.observeUpdateProgressPrefix(ctx, log, subject, true)", "seen, err := s.cell.observeUpdateProgressPrefix(ctx, log, subject, false)",
			[]string{"lease_wait_update_context:update_store.go:(updateStore).readUpdateDisposalProgress"}},
		{"productive_operation", "update_evidence.go", "log, err := c.readUpdateLog(ctx)", "log, err := c.readUpdateLog(updateOperation(ctx))",
			[]string{"lease_wait_update_context:update_evidence.go:(*Cell).collectUpdateEvidence"}},
		{"reserve_preparation_detached", "update_reserve_linux.go", "s.readUpdatePreparationSet(ctx, dir)", "s.readUpdatePreparationSet(context.WithoutCancel(ctx), dir)",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).useUpdateReserve"}},
		{"reserve_preparation_hold_detached", "update_reserve_linux.go", "!s.checkUpdateStore(ctx)", "!s.checkUpdateStore(context.WithoutCancel(ctx))",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).useUpdateReserve"}},
		{"reserve_operation_detached", "update_reserve_linux.go", "s.withUpdateOperation(ctx, key,", "s.withUpdateOperation(context.WithoutCancel(ctx), key,",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).withUpdateReserve"}},
		{"reserve_use_detached", "update_reserve_linux.go", "s.useUpdateReserve(ctx, key,", "s.useUpdateReserve(context.WithoutCancel(ctx), key,",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).withUpdateReserve"}},
		{"budget_stage_measurement_detached", leaseWaitBudgetFile, "measure(ctx, block)", "measure(context.Background(), block)",
			[]string{"lease_wait_update_context:" + leaseWaitBudgetApproval}},
		{"budget_manifest_read_detached", leaseWaitBudgetFile, "reader := updateCopySession{ctx: ctx, dir: root}", "reader := updateCopySession{ctx: context.Background(), dir: root}",
			[]string{"lease_wait_update_context:" + leaseWaitBudgetApproval}},
		{"budget_settlement_uses_work", leaseWaitBudgetFile, "s.readUpdateBudgetRoom(updateOperation(ctx),", "s.readUpdateBudgetRoom(ctx,",
			[]string{"lease_wait_update_context:" + leaseWaitBudgetSettlement}},
		{"budget_reserve_reader_syncs", leaseWaitBudgetFile, leaseWaitBudgetOpen, strings.Replace(leaseWaitBudgetOpen, "false", "true", 1),
			[]string{"lease_wait_update_context:" + leaseWaitBudgetRoom}},
		{"forward_reserve_observer_syncs", "update_reserve_linux.go", "s.withUpdateReserve(ctx, key, false, func(_ *updateReserveSession, observed updateReserveState)", "s.withUpdateReserve(ctx, key, true, func(_ *updateReserveSession, observed updateReserveState)",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).inspectUpdateReserve"}},
		{"budget_stage_uses_unproved_unit", leaseWaitBudgetFile, "tree, err := measure(r.block)", "tree, err := measure(1)",
			[]string{"lease_wait_update_context:" + leaseWaitBudgetRoom}},
		{"budget_reserve_working_opens_writable", "update_reserve_linux.go", "openUpdateCapacityEntry(r.dir, name, unix.O_RDONLY|", "openUpdateCapacityEntry(r.dir, name, unix.O_RDWR|",
			[]string{"lease_wait_update_context:update_reserve_linux.go:(*updateReserveSession).pinReserveFile"}},
		{"command_operation_too_early", "update_port_linux.go", "if err := scope.checkCommandScope(ctx); err != nil", "if err := scope.checkCommandScope(updateOperation(ctx)); err != nil",
			[]string{"lease_wait_update_context:update_port_linux.go:(*Cell).withUpdateStore"}},
		{"command_cold_uses_outer_context", "update_port_linux.go", "scope.admitUpdateCold(work,", "scope.admitUpdateCold(ctx,",
			[]string{"lease_wait_update_context:update_port_linux.go:(*Cell).WithCommandUpdate"}},
		{"command_candidate_proof_omitted", "update_port_linux.go", "ProveCandidate:     scope.proveCommandCandidate,", "",
			[]string{"lease_wait_update_context:update_port_linux.go:(*Cell).WithCommandUpdate"}},
		{"command_scope_retains_source", "update_port_linux.go", "\t\tscope.sourceAdmission = nil\n", "",
			[]string{"lease_wait_update_context:update_port_linux.go:(*Cell).withUpdateStore"}},
		{"launch_group", "update_process_linux.go", ", Setpgid: true", "",
			[]string{"lease_wait_update_context:update_process_linux.go:launchUpdateProcess"}},
		{"migration_turn_unlocked", "update_hold_linux.go", "h.mu.Lock()\n\tdefer h.mu.Unlock()\n\tif h.migrationTurnTaken",
			"if h.migrationTurnTaken", []string{"lease_wait_update_context:update_hold_linux.go:(*UpdateHold).takeUpdateMigrationTurn"}},
		{"migration_turn_reopens", "update_hold_linux.go", "if h.migrationTurnTaken || h.unproved", "if h.unproved",
			[]string{"lease_wait_update_context:update_hold_linux.go:(*UpdateHold).takeUpdateMigrationTurn"}},
		{"migration_operation_detached", updateMigrationAttemptFile,
			"operation := updateOperation(ctx)\n\tfacts, err := s.checkHeldUpdateProgress", "operation := updateOperation(context.WithoutCancel(ctx))\n\tfacts, err := s.checkHeldUpdateProgress",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_guard_uses_work", updateMigrationAttemptFile, "s.checkHeldUpdateProgress(operation,", "s.checkHeldUpdateProgress(ctx,",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"held_attempts_use_work", updateMigrationAttemptFile,
			"s.readUpdateAttempts(operation, subject, seen, false)", "s.readUpdateAttempts(ctx, subject, seen, false)",
			[]string{"lease_wait_update_context:" + updateHeldProgressSite}},
		{"held_origin_uses_work", updateMigrationAttemptFile, "s.updatePrivatePGOrigin(operation,", "s.updatePrivatePGOrigin(ctx,",
			[]string{"lease_wait_update_context:" + updateHeldProgressSite}},
		{"held_event_admission_detached", updateMigrationAttemptFile, "err != nil || !s.updateEventHeld(ctx) {\n\t\treturn errUpdateProgress", "err != nil || !s.updateEventHeld(context.WithoutCancel(ctx)) {\n\t\treturn errUpdateProgress",
			[]string{"lease_wait_update_context:" + updateHeldEventSite}},
		{"migration_bound_detached", updateMigrationAttemptFile, "context.WithTimeout(ctx, w+input.wait)", "context.WithTimeout(context.WithoutCancel(ctx), w+input.wait)",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_launch_detached", updateMigrationAttemptFile, "context.WithTimeout(bound, w)", "context.WithTimeout(context.WithoutCancel(bound), w)",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_answer_detached", updateMigrationAttemptFile, "context.WithTimeout(bound, input.wait)", "context.WithTimeout(context.WithoutCancel(bound), input.wait)",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_delivery_detached", updateMigrationAttemptFile, "context.WithTimeout(answerCtx, 5*time.Second)", "context.WithTimeout(context.WithoutCancel(answerCtx), 5*time.Second)",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_send_context_detached", updateMigrationAttemptFile, "migrator.sendUpdateMigrationGrant(delivery,", "migrator.sendUpdateMigrationGrant(context.WithoutCancel(delivery),",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_receive_context_detached", updateMigrationAttemptFile, "exchange.receiveUpdateMigrationAnswer(answerCtx)", "exchange.receiveUpdateMigrationAnswer(context.WithoutCancel(answerCtx))",
			[]string{"lease_wait_update_context:" + updateMigrationAttemptSite}},
		{"migration_sql_bound_detached", updateMigrationAttemptFile, "read, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)", "read, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cell.cfg.Timeout)",
			[]string{"lease_wait_update_context:" + updateMigrationReadSite}},
		{"migration_link_receive_context_detached", "update_process_linux.go", "return l.line.ReceiveMigrationAnswer(ctx)", "return l.line.ReceiveMigrationAnswer(context.WithoutCancel(ctx))",
			[]string{"lease_wait_update_context:" + updateMigrationReceiveSite}},
		{"migration_join_attempt_detached", updateMigrationAttemptFile, "s.runUpdateMigrationAttempt(ctx, input)", "s.runUpdateMigrationAttempt(context.WithoutCancel(ctx), input)",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_departure_detached", updateMigrationAttemptFile, "s.proveUpdateMigrationDeparture(ctx, input)", "s.proveUpdateMigrationDeparture(context.WithoutCancel(ctx), input)",
			[]string{"lease_wait_update_context:" + updateMigrationJoinSite}},
		{"migration_exit_bound_detached", updateMigrationAttemptFile, "exitCtx, cancelExit := context.WithTimeout(ctx,", "exitCtx, cancelExit := context.WithTimeout(context.WithoutCancel(ctx),",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_exit_detached", updateMigrationAttemptFile, "attempt.migrator.waitUpdateNaturalExit(exitCtx)", "attempt.migrator.waitUpdateNaturalExit(context.WithoutCancel(exitCtx))",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_exit_error_ignored", updateMigrationAttemptFile, "cancelExit()\n\tif err != nil ||", "cancelExit()\n\tif (err != nil && false) ||",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_departure_attempts_use_work", updateMigrationAttemptFile,
			"s.readUpdateAttempts(operation, input.subject, input.progress, false)\n\tif err != nil ||", "s.readUpdateAttempts(ctx, input.subject, input.progress, false)\n\tif err != nil ||",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_departure_observation_uses_work", updateMigrationAttemptFile, "s.observeUpdateMigrationExit(operation,", "s.observeUpdateMigrationExit(ctx,",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_departure_observation_ignored", updateMigrationAttemptFile, ").migrationGone ||", ").migrationGone && false ||",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_session_bound_detached", updateMigrationAttemptFile, "sessionCtx, cancelSession := context.WithTimeout(ctx,", "sessionCtx, cancelSession := context.WithTimeout(context.WithoutCancel(ctx),",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_session_detached", updateMigrationAttemptFile, "s.waitUpdateMigrationSessions(sessionCtx,", "s.waitUpdateMigrationSessions(context.WithoutCancel(sessionCtx),",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_session_error_ignored", updateMigrationAttemptFile,
			"); err != nil || !s.updateEventHeld(sessionCtx)", "); (err != nil && false) || !s.updateEventHeld(sessionCtx)",
			[]string{"lease_wait_update_context:" + updateMigrationDepartureSite}},
		{"migration_session_admin_detached", updateMigrationSessionsFile, "return s.withUpdateProofAdmin(ctx, start, p, inc, true,", "return s.withUpdateProofAdmin(context.WithoutCancel(ctx), start, p, inc, true,",
			[]string{"lease_wait_update_context:" + updateMigrationSessionsSite}},
		{"migration_session_poll_detached", updateMigrationSessionsFile, "return pollUpdateMigrationSessions(ctx,", "return pollUpdateMigrationSessions(context.WithoutCancel(ctx),",
			[]string{"lease_wait_update_context:" + updateMigrationSessionsSite}},
		{"migration_session_sql_detached", updateMigrationSessionsFile, "session.ExecParams(ctx, updateMigrationSessionsClear,", "session.ExecParams(context.WithoutCancel(ctx), updateMigrationSessionsClear,",
			[]string{"lease_wait_update_context:" + updateMigrationSessionsSite}},
		{"migration_session_inquiry_detached", updateMigrationSessionsFile, "row := inquire(ctx)", "row := inquire(context.WithoutCancel(ctx))",
			[]string{"lease_wait_update_context:" + updateMigrationPollSite}},
		{"migration_measurement_refusal_ignored", updateMigrationAttemptFile, `reason != "measured_as_approved" ||`, `(reason != "measured_as_approved" && false) ||`,
			[]string{"lease_wait_update_context:" + updateMigrationJoinSite}},
		{"migration_login_bound_detached", updateMigrationAttemptFile, "loginCtx, cancelLogin := context.WithTimeout(ctx,", "loginCtx, cancelLogin := context.WithTimeout(context.WithoutCancel(ctx),",
			[]string{"lease_wait_update_context:" + updateMigrationJoinSite}},
		{"migration_login_detached", updateMigrationAttemptFile, "s.createUpdateProofRole(loginCtx,", "s.createUpdateProofRole(context.WithoutCancel(loginCtx),",
			[]string{"lease_wait_update_context:" + updateMigrationJoinSite}},
		{"migration_writer_detached", updateMigrationAttemptFile, "s.appendHeldUpdateEvent(ctx,", "s.appendHeldUpdateEvent(context.WithoutCancel(ctx),",
			[]string{"lease_wait_update_context:" + updateMigrationJoinSite}},
		{"launch_work_detached", "update_process_linux.go",
			"launchCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)",
			"launchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cell.cfg.Timeout)",
			[]string{"lease_wait_update_context:update_process_linux.go:launchUpdateProcess"}},
		{"natural_exit_wait_detached", "update_process_linux.go",
			"waitCtx, cancel := context.WithTimeout(ctx, p.timeout)",
			"waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.timeout)",
			[]string{"lease_wait_update_context:update_process_linux.go:(updateLaunchedProcess).waitUpdateNaturalExit"}},
		{"pre_permission", "update_process_linux.go", "if launchCtx.Err() != nil {\n\t\treturn p, errUpdateProcessUnverified\n\t}\n\tgrant.Permission",
			"grant.Permission", []string{"lease_wait_update_context:update_process_linux.go:launchUpdateProcess"}},
		{"pre_grant", "update_process_linux.go", "if !updateProcessHolds(launchCtx, s) {\n\t\treturn p, errUpdateStoreScope\n\t}\n\tif n, err := permit.Write(packet)",
			"if n, err := permit.Write(packet)", []string{"lease_wait_update_context:update_process_linux.go:launchUpdateProcess"}},
		{"private_pg_admission_detached", updatePrivatePGOriginFile, "if ctx.Err() != nil", "if context.WithoutCancel(ctx).Err() != nil",
			[]string{privatePGContext}},
		{"private_pg_entry_hold_detached", updatePrivatePGOriginFile, "\n\t\t!updateProcessHolds(ctx, s)",
			"\n\t\t!updateProcessHolds(context.WithoutCancel(ctx), s)", []string{privatePGContext}},
		{"private_pg_operation_detached", updatePrivatePGOriginFile, "s.withUpdateOperation(ctx, subject.key,",
			"s.withUpdateOperation(context.WithoutCancel(ctx), subject.key,", []string{privatePGContext}},
		{"private_pg_first_scope_detached", updatePrivatePGOriginFile, "!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) {",
			"!s.checkUpdateAttemptPreparation(context.WithoutCancel(ctx), dir, info, prep, subject) {", []string{privatePGContext}},
		{"private_pg_permits_detached", updatePrivatePGOriginFile, "readUpdatePermits(ctx, s.scope.Root, scope)",
			"readUpdatePermits(context.WithoutCancel(ctx), s.scope.Root, scope)", []string{privatePGContext}},
		{"private_pg_process_detached", updatePrivatePGOriginFile, "survey.look(ctx, facts.full.PID)",
			"survey.look(context.WithoutCancel(ctx), facts.full.PID)", []string{privatePGContext}},
		{"private_pg_final_scope_detached", updatePrivatePGOriginFile, "!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) ||",
			"!s.checkUpdateAttemptPreparation(context.WithoutCancel(ctx), dir, info, prep, subject) ||", []string{privatePGContext}},
		{"private_pg_final_hold_detached", updatePrivatePGOriginFile, "|| !updateProcessHolds(ctx, s)",
			"|| !updateProcessHolds(context.WithoutCancel(ctx), s)", []string{privatePGContext}},
		{"private_pg_stamp_read_unlocked", updatePrivatePGOriginFile, "s.hold.mu.Lock()\n\t\tstamp = s.hold.privatePGPermission\n\t\ts.hold.mu.Unlock()",
			"stamp = s.hold.privatePGPermission", []string{privatePGContext}},
		{"private_pg_stamp_write_unlocked", "update_process_linux.go", "s.hold.mu.Lock()\n\t\ts.hold.privatePGPermission = grant.Permission\n\t\ts.hold.mu.Unlock()",
			"s.hold.privatePGPermission = grant.Permission", []string{"lease_wait_update_context:update_process_linux.go:launchUpdateProcess"}},
		{"pre_dial", "update_postgres_linux.go", "if err := ctx.Err(); err != nil {\n\t\treturn nil, id, err\n\t}\n\tconn, err := dialer",
			"conn, err := dialer", []string{"lease_wait_update_context:update_postgres_linux.go:dialUpdatePG"}},
		{"pre_handoff", "update_postgres_linux.go", "used.Swap(true) || ctx.Err() != nil", "used.Swap(true)",
			[]string{"lease_wait_update_context:update_postgres_linux.go:withUpdatePGSession"}},
		{"recovery_timeout", "update_postgres_linux.go", "startCtx, cancel := context.WithTimeout(ctx, limit)", "_ = limit\n\tstartCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)",
			[]string{"lease_wait_update_context:update_postgres_linux.go:(updateStore).runUpdatePostgres"}},
		{"recovery_limit", "update_postgres_linux.go", "updatePGRecoveryReadyLimit = 5 * time.Minute", "updatePGRecoveryReadyLimit = time.Minute",
			[]string{"lease_wait_update_recovery_limit"}},
		{"connection_timeout", "update_postgres_linux.go", "connectUpdatePG(connectCtx, socket", "connectUpdatePG(func(_ context.Context) context.Context { return ctx }(connectCtx), socket",
			[]string{"lease_wait_update_context:update_postgres_linux.go:(updateStore).waitUpdatePG"}},
		{"permit_admission", "update_permit.go", "!updateProcessHolds(ctx, s) || ctx.Err() != nil", "!updateProcessHolds(ctx, s)",
			[]string{"lease_wait_update_context:update_permit.go:(updateStore).beginUpdatePermit"}},
		{"pg_departure_unbound_settlement", pgDeparture, "view.abort, check)", "view.abort, func() bool { return check != nil })",
			[]string{"lease_wait_update_context:" + pgDeparture + ":(updateStore).checkUpdatePGDeparture"}},
		{"pg_departure_unbound_final", pgDeparture, "return d.checkUpdatePGDepartureFinal(ctx, facts, retained, incarnation, intent, binding)", "return ctx.Err() == nil",
			[]string{"lease_wait_update_context:" + pgDeparture + ":(updateStore).departUpdatePostgres"}},
		{"pg_departure_detached_saved_operation", pgDeparture, "operation: ctx, input: in", "operation: context.WithoutCancel(ctx), input: in",
			[]string{"lease_wait_update_context:" + pgDeparture + ":(updateStore).checkUpdatePGDeparture"}},
		{"pg_departure_detached_recheck_operation", pgDeparture, "ctx = d.operation", "ctx = context.WithoutCancel(d.operation)",
			[]string{"lease_wait_update_context:" + pgDeparture + ":(updatePGDeparture).recheckUpdatePGDeparture"}},
		{"pg_departure_detached_recheck_admission", pgDeparture,
			"recheckUpdatePGDeparture(ctx context.Context) error {\n\tif err := ctx.Err()",
			"recheckUpdatePGDeparture(ctx context.Context) error {\n\tif err := context.WithoutCancel(ctx).Err()",
			[]string{"lease_wait_update_context:" + pgDeparture + ":(updatePGDeparture).recheckUpdatePGDeparture"}},
		{"log_admission_order", "update_log.go", "\tif appendLine != \"\" {\n\t\tif current.tornTail", "\tctx = updateOperation(ctx)\n\tif appendLine != \"\" {\n\t\tif current.tornTail",
			[]string{"lease_wait_update_context:update_log.go:(*Cell).changeUpdateLog"}},
		{"open_log_first_sync_removed", "update_log.go", "if ctx.Err() != nil || syncFile(f) != nil || ", "if ctx.Err() != nil || ",
			[]string{"lease_wait_update_context:update_log.go:(*updateStore).openUpdateLog"}},
		{"open_log_admission_detached", "update_log.go", "if err := ctx.Err(); err != nil {\n\t\treturn updateLog{}, err\n\t}\n\tif !ready",
			"if err := context.WithoutCancel(ctx).Err(); err != nil {\n\t\treturn updateLog{}, err\n\t}\n\tif !ready",
			[]string{"lease_wait_update_context:update_log.go:(*updateStore).openUpdateLog"}},
		{"open_log_before_write_cut", "update_log.go", "!checkJournalName(settled.nameFile) || ctx.Err() != nil", "!checkJournalName(settled.nameFile)",
			[]string{"lease_wait_update_context:update_log.go:(*updateStore).openUpdateLog"}},
		{"reserve_admission_between_files", "update_reserve_linux.go", "if err := ctx.Err(); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tr.allocateReserveFile",
			"r.allocateReserveFile", []string{"lease_wait_update_context:update_reserve_linux.go:(updateStore).createUpdateReserve"}},
		{"update_continuation_revision_detached", "update_event_linux.go", "reader.revision(ctx)", "reader.revision(context.Background())",
			[]string{"lease_wait_update_context:update_event_linux.go:(updateStore).continueUpdateProgress"}},
		{"update_continuation_landing_check_detached", "update_event_linux.go", "return l.check(ctx)", "return l.check(context.Background())",
			[]string{"lease_wait_update_context:update_event_linux.go:(updateStore).readUpdateEventLanding"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := sources[row.file]
			edited := source + row.after
			if row.before != "" {
				if strings.Count(source, row.before) != 1 {
					t.Fatal("mutation anchor does not match once")
				}
				edited = strings.Replace(source, row.before, row.after, 1)
			}
			if row.name == "log_admission_order" {
				const oldAdmission = "\tctx = updateOperation(ctx)\n\tdefer func() { hold.failUpdatePublication(err) }()\n\tif appendLine != \"\" {"
				if strings.Count(edited, oldAdmission) != 1 {
					t.Fatal("old log admission must occur exactly once")
				}
				edited = strings.Replace(edited, oldAdmission, strings.TrimPrefix(oldAdmission, "\tctx = updateOperation(ctx)\n"), 1)
			}
			if row.name == "command_operation_too_early" {
				edited = strings.Replace(edited, "scope.checkCommandScope(updateOperation(ctx)); result == nil", "scope.checkCommandScope(ctx); result == nil", 1)
			}
			check(t, row.file, edited, row.want...)
		})
	}
}

// The every-platform contract of the lease wait (R6), with LF and CRLF endings;
// each row's mutation reports its key with both.
func TestLeaseWaitSourceContract(t *testing.T) {
	sources, ended := admissionReadSources(t), leaseWaitEnding
	leaseWaitPair(sources, ended, func(failures []string) {
		if slices.Contains(failures, "lease_wait_live:lifecycle.go:(*Cell).postmaster") {
			t.Fatal("postmaster must call only observePostmaster with its own context once")
		}
		if len(failures) != 0 {
			t.Fatalf("lease wait source contract failed with keys %v", failures)
		}
	})
	sources = ended(sources, "\n")
	checkDetached := func(t *testing.T, name string) {
		t.Helper()
		source := sources[name]
		var row sourceParses
		defer row.close()
		fset := sourceFileSet
		file, err := row.parse(name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			referencesDeclarations(decl, func(owner string, node ast.Node) {
				site := name + ":" + owner
				wantCalls := strings.Fields(leaseWaitServiceCalls[site])
				if len(wantCalls) == 0 {
					return
				}
				var calls []string
				counts := map[string]int{}
				for child := range ast.Preorder(node) {
					call, ok := child.(*ast.CallExpr)
					if !ok || len(call.Args) == 0 {
						continue
					}
					callee := referencesIdentifier(call.Fun)
					if callee == nil || !slices.Contains(wantCalls, callee.Name) {
						continue
					}
					arg := call.Args[0]
					if types.ExprString(arg) != "ctx" {
						t.Fatalf("%s must carry the operation context into %s", site, callee.Name)
					}
					calls = append(calls, callee.Name)
					counts[callee.Name]++
					t.Run(contractRowName(owner)+"/"+callee.Name+"/"+strconv.Itoa(counts[callee.Name]), func(t *testing.T) {
						mutated := maps.Clone(sources)
						start, end := fset.Position(arg.Pos()).Offset, fset.Position(arg.End()).Offset
						mutated[name] = source[:start] + "context.Background()" + source[end:]
						leaseWaitPair(mutated, ended, func(failures []string) {
							want := []string{"lease_wait_live:" + site, "lease_wait_placeholder:" + site}
							if !slices.Equal(failures, want) {
								t.Fatalf("detached context reported %v, want %v", failures, want)
							}
						})
					})
				}
				slices.Sort(calls)
				if !slices.Equal(calls, wantCalls) {
					t.Fatalf("%s calls %v, want %v", site, calls, wantCalls)
				}
			})
		}
	}
	t.Run("update_continuation", func(t *testing.T) { checkDetached(t, "update_event_linux.go") })
	t.Run("update_abort", func(t *testing.T) { checkDetached(t, "update_abort_linux.go") })
	t.Run("update_opening", func(t *testing.T) { checkDetached(t, updatePrefixFile) })
	t.Run("update_command_switch", func(t *testing.T) { checkDetached(t, updateDiscardFile) })
	t.Run("update_status", func(t *testing.T) { checkDetached(t, updateStatusSourceFile) })
	t.Run("update_command_final", func(t *testing.T) { checkDetached(t, updateFinalFile) })
	t.Run("update_command_preparation", func(t *testing.T) { checkDetached(t, updatePreparationSourceFile) })
	t.Run("update_command_quiesce", func(t *testing.T) { checkDetached(t, updateQuiesceSourceFile) })
	t.Run("update_command_copy", func(t *testing.T) { checkDetached(t, "update_copy_port_linux.go") })
	t.Run("update_command_candidate", func(t *testing.T) { checkDetached(t, updateCandidateSourceFile) })
	t.Run("update_physical", func(t *testing.T) { checkDetached(t, leaseWaitPhysicalFile) })
	const reader, writer = "os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)", "os.OpenFile(path, flags|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, mode)"
	const tree = "\treturn waitOutLease(ctx, label, func(string) (fs.FileInfo, error) { return privateBeneathLstat(t.recovery, t.name(name), t.want) },\n" +
		"\t\tfunc() (*os.File, error) { return privateBeneathOpen(t.recovery, t.name(name), t.want, label) })"
	waited := func(open string) string {
		return "return waitOutLease(ctx, path, os.Lstat, func() (*os.File, error) {\n\t\treturn " + open + "\n\t})"
	}
	const checkpoint, start = "func (c *Cell) Checkpoint(ctx context.Context, options CheckpointOptions) error {\n", "func (c *Cell) Start(ctx context.Context) error {\n"
	const source, ops = "\topen, release, err := c.openCheckpointSource(", "\t\tops.open = func(path string) (*os.File, error) { return openPrivateReader(ctx, path) }\n"
	const begin, inspect, witness = "\tif err := c.begin(context.Background(), \"start\"); err != nil {\n", "\tinspection, err := c.Inspect(ctx)\n", source + "ctx)\n\tif err != nil {\n\t\treturn errCheckpointWitness\n"
	const recoveryFile = "update_recovery_source_linux.go"
	const recoveryEntry = "lease_wait_live:" + recoveryFile + ":(*updateCommandScope).readUpdateRecoverySource"
	const recoveryObserve = "lease_wait_live:" + recoveryFile + ":(*updateDisposalSession).observeUpdateRecoverySource"
	const recoveryCompared = "lease_wait_live:" + recoveryFile + ":(*updateDisposalSession).compareUpdateRecoveryWitness"
	const recoveryTicket = "lease_wait_live:" + recoveryFile + ":(*updateDisposalSession).observeUpdateRecoveryTicket"
	const recoveryScope = "lease_wait_scope:" + recoveryFile + ":"
	const landStepLive = "lease_wait_live:" + leaseWaitLandStepSite
	const forwardPGEntryLive = "lease_wait_live:" + leaseWaitForwardPGEntry
	const forwardPGRecoveryLive = "lease_wait_live:" + leaseWaitForwardPGRecovery
	const forwardSQLLive = "lease_wait_live:" + leaseWaitForwardSQL
	// WU (LC-LEASE-2E7, n4): a step loop runs its step on an alias of the step context taken before the carry.
	alias := func(file, from, run string) (string, string) {
		_, rest, _ := strings.Cut(sources[file], from)
		body, _, _ := strings.Cut(rest, run)
		return from + body + run, strings.Replace(from+body, "\t\t\tdefer cancel()\n", "\t\t\tplain := stepCtx\n\t\t\tdefer cancel()\n", 1) + strings.Replace(run, "stepCtx", "plain", 1)
	}
	startRun, startAlias := alias("lifecycle.go", "\t\t\tstepCtx, cancel := context.WithTimeout(ctx, timeout)\n", "return step.run(stepCtx)")
	reinstallRun, reinstallAlias := alias("reinstall.go", "\t\t\tstepCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)\n", "runErr := step.run(stepCtx)")
	const carry, overwrite = "\t\t\tstepCtx = withBindOperation(stepCtx, ctx)\n", "\t\t\tstepCtx = context.WithValue(stepCtx, bindOperationKey{}, stepCtx)\n"
	const journal, removal = "\tprogress, err := c.readJournal(ctx)\n\tif err != nil {\n\t\treturn result, err\n\t}\n", "func (c *Cell) finishRemoval(ctx context.Context, m *Manifest, purge bool) error {\n"
	// LC-LEASE-2E7-F1 (m1): Start's carry moved after its step's run, and WU through a method value beside a run of the carry.
	moved := strings.Replace(strings.Replace(startRun, "\t\t\tdefer cancel()\n"+carry, "", 1), "return step.run(stepCtx)", "runErr := step.run(stepCtx)\n\t\t\tdefer cancel()\n"+carry+"\t\t\treturn runErr", 1)
	method := strings.Replace(startAlias, "return step.run(plain)", "run := step.run\n\t\t\tif plain == nil {\n\t\t\t\treturn step.run(stepCtx)\n\t\t\t}\n\t\t\treturn run(plain)", 1)
	for _, row := range []struct{ name, file, before, after, want string }{
		{"exit_admission_transaction", "service_control_exit.go", "c.validateHostExitEnvelope(admissionCtx, envelope, listener)", "c.validateHostExitEnvelope(ctx, envelope, listener)", "lease_wait_live:service_control_exit.go:(*Cell).serveHostExit"},
		{"exit_drain_reassigned", "service_control_exit.go", "defer cancel()\n\terr := retryServiceContention(drainCtx", "defer cancel()\n\tdrainCtx = ctx\n\terr := retryServiceContention(drainCtx", "lease_wait_live:service_control_exit.go:(*supervisor).finishHostExit"},
		{"health_first_tree_detached", "service_health.go", "live, err := c.serviceLiveTree(ctx)", "live, err := c.serviceLiveTree(context.Background())", "lease_wait_placeholder:service_health.go:(*Cell).ServiceHealth"},
		{"health_last_tree_parent", "service_health.go", "last, err := c.serviceLiveTree(ctx)", "last, err := c.serviceLiveTree(parent)", "lease_wait_placeholder:service_health.go:(*Cell).ServiceHealth"},
		{"health_timeout_detached", "service_health.go", "ctx, cancel := c.deadline(parent)", "ctx, cancel := c.deadline(context.Background())", "lease_wait_live:service_health.go:(*Cell).ServiceHealth"},
		{"boot_closure_detached", "service_supervisor.go", "c.acquireServiceLeaseWithBoot(ctx, d, s.hooks.boot)", "c.acquireServiceLeaseWithBoot(context.Background(), d, s.hooks.boot)", "lease_wait_live:service_supervisor.go:(*Cell).Run"},
		{"admission_lock", "service_adapter_admission.go", "lock, err = cell.own(ctx, false)", "lock, err = cell.own(context.Background(), false)", "lease_wait_placeholder:service_adapter_admission.go:serviceAdapterAdmissionForStep"},
		{"update_hold_detached", "update_hold_linux.go", "acquireLock(ctx, c.cfg.Root, false)", "acquireLock(context.Background(), c.cfg.Root, false)", "lease_wait_live:update_hold_linux.go:(*Cell).holdUpdate"},
		{"budget_scope_detached", leaseWaitBudgetFile, "err := s.withCommandRead(ctx, func() error {\n\t\thold :=", "err := s.withCommandRead(context.Background(), func() error {\n\t\thold :=", "lease_wait_live:" + leaseWaitBudgetMeasurement},
		{"budget_volume_detached", leaseWaitBudgetFile, "measureUpdateBudgetVolume(ctx, root)", "measureUpdateBudgetVolume(context.Background(), root)", "lease_wait_live:" + leaseWaitBudgetMeasurement},
		{"budget_source_detached", leaseWaitBudgetFile, "w.measureUpdatePGSource(ctx)", "w.measureUpdatePGSource(context.Background())", "lease_wait_live:" + leaseWaitBudgetMeasurement},
		{"budget_copy_detached", leaseWaitBudgetFile, "measureUpdateCopy(ctx, root,", "measureUpdateCopy(context.Background(), root,", "lease_wait_live:" + leaseWaitBudgetMeasurement},
		{"budget_gate_detached", leaseWaitBudgetFile, "s.measureUpdateBudgetWith(ctx, installation, admission, nil)", "s.measureUpdateBudgetWith(context.Background(), installation, admission, nil)", "lease_wait_live:update_budget_linux.go:(*updateCommandScope).measureUpdateBudget"},
		{"budget_approval_detached", leaseWaitBudgetFile, "s.measureUpdateBudgetWith(ctx, installation, admission, func(", "s.measureUpdateBudgetWith(context.Background(), installation, admission, func(", "lease_wait_live:" + leaseWaitBudgetApproval},
		{"budget_work_scope_detached", leaseWaitBudgetFile, "return s.withCommandRead(ctx,", "return s.withCommandRead(context.Background(),", "lease_wait_live:" + leaseWaitBudgetWork},
		{"budget_work_reader_detached", leaseWaitBudgetFile, "s.store.readUpdateBudgetRoom(ctx,", "s.store.readUpdateBudgetRoom(context.Background(),", "lease_wait_live:" + leaseWaitBudgetWork},
		{"budget_reserve_read_detached", leaseWaitBudgetFile, leaseWaitBudgetOpen, strings.Replace(leaseWaitBudgetOpen, "(ctx,", "(context.Background(),", 1), "lease_wait_live:" + leaseWaitBudgetRoom},
		{"budget_reserve_hold_detached", leaseWaitBudgetFile, "readUpdateBudgetVolumeRoom(r, due, seen, release)" + leaseWaitBudgetCheck, "readUpdateBudgetVolumeRoom(r, due, seen, release)" + strings.Replace(leaseWaitBudgetCheck, "(ctx)", "(context.Background())", 1), "lease_wait_live:" + leaseWaitBudgetRoom},
		{"budget_installation_tree_detached", "update_budget_linux.go", "measureUpdateCapacityTree(ctx, root,", "measureUpdateCapacityTree(context.Background(), root,", "lease_wait_live:update_budget_linux.go:measureUpdateBudgetVolume"},
		{"budget_private_tree_detached", "update_copy_linux.go", "measureUpdateCapacityTree(ctx, root,", "measureUpdateCapacityTree(context.Background(), root,", "lease_wait_live:update_copy_linux.go:measureUpdateCopy"},
		{"capacity_first_walk_detached", "update_capacity.go", "walkUpdateCapacityTree(ctx, root, name, name, blockSize, policy, 0, before,", "walkUpdateCapacityTree(context.Background(), root, name, name, blockSize, policy, 0, before,", "lease_wait_live:update_capacity.go:measureUpdateCapacityTree"},
		{"capacity_second_walk_detached", "update_capacity.go", "walkUpdateCapacityTree(ctx, root, name, name, blockSize, policy, 0, after,", "walkUpdateCapacityTree(context.Background(), root, name, name, blockSize, policy, 0, after,", "lease_wait_live:update_capacity.go:measureUpdateCapacityTree"},
		{"capacity_descendant_walk_detached", "update_capacity.go", "walkUpdateCapacityTree(ctx, dir, child,", "walkUpdateCapacityTree(context.Background(), dir, child,", "lease_wait_live:update_capacity.go:walkUpdateCapacityTree"},
		{"command_prefix_detached", "update_port_linux.go", "readUpdateLog(ctx)", "readUpdateLog(context.Background())", "lease_wait_live:update_port_linux.go:(*updateCommandScope).readCommandPrefix"},
		{"update_source_admission_scope_detached", updateAdmissionSourceFile,
			"withCommandRead(ctx, func() error {\n\t\tstore := s.store", "withCommandRead(context.Background(), func() error {\n\t\tstore := s.store", "lease_wait_live:" + leaseWaitUpdateAdmissionSource},
		{"update_source_admission_manifest_detached", updateAdmissionSourceFile, "readManifestBy(ctx,", "readManifestBy(context.Background(),", "lease_wait_live:" + leaseWaitUpdateAdmissionSource},
		{"update_source_admission_log_detached", updateAdmissionSourceFile, "readUpdateLog(ctx)", "readUpdateLog(context.Background())", "lease_wait_live:" + leaseWaitUpdateAdmissionSource},
		{"update_source_admission_reference_detached", updateAdmissionSourceFile, "currentUpdateReference(ctx,", "currentUpdateReference(context.Background(),", "lease_wait_live:" + leaseWaitUpdateAdmissionSource},
		{"update_source_admission_inventory_detached", updateAdmissionSourceFile, "readUpdateReapInventory(ctx)", "readUpdateReapInventory(context.Background())", "lease_wait_live:" + leaseWaitUpdateAdmissionSource},
		{"update_admission_reap_detached", updateAdmissionSourceFile, "s.store.reapUpdatePreparations(ctx)", "s.store.reapUpdatePreparations(context.Background())", "lease_wait_live:" + leaseWaitUpdateAdmissionReap},
		{"command_stage_claim_detached", "update_stage_port_linux.go", "writeUpdateStageClaim(ctx,", "writeUpdateStageClaim(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).writeCommandStageClaim"},
		{"command_stage_issue_detached", "update_stage_port_linux.go", "writeUpdateStageTicket(ctx,", "writeUpdateStageTicket(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).issueCommandStageTicket"},
		{"command_stage_settle_detached", "update_stage_port_linux.go", "settleUpdateStageTicket(ctx,", "settleUpdateStageTicket(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).settleCommandStageTicket"},
		{"command_stage_sweep_detached", "update_stage_port_linux.go", "sweepUpdateStageTemporary(ctx,", "sweepUpdateStageTemporary(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).sweepCommandStageRecord"},
		{"command_stage_consume_detached", "update_stage_port_linux.go", "consumeUpdateStageClaim(ctx,", "consumeUpdateStageClaim(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).consumeCommandStageClaim"},
		{"command_stage_advance_detached", "update_stage_port_linux.go", "advanceUpdateStageTicket(ctx,", "advanceUpdateStageTicket(context.Background(),", "lease_wait_live:update_stage_port_linux.go:(*updateCommandScope).advanceCommandStageTicket"},
		{"command_copy_measure_detached", "update_copy_port_linux.go", "measure(ctx, plan.ReserveBlockSize, beforeAllocation)", "measure(context.Background(), plan.ReserveBlockSize, beforeAllocation)", "lease_wait_scope:update_copy_port_linux.go:checkCommandRoom:measure"},
		{"command_swept_measure_detached", "update_copy_port_linux.go", "measure(ctx, unit)", "measure(context.Background(), unit)", "lease_wait_scope:update_copy_port_linux.go:checkCommandSweptRoom:measure"},
		{"command_room_measure_detached", updatePreparationSourceFile, "measure(ctx, block, claims)", "measure(context.Background(), block, claims)", "lease_wait_scope:" + updatePreparationSourceFile + ":readCommandRoom:measure"},
		{"command_finish_copy_detached", "update_copy_port_linux.go", "appendUpdateProgress(ctx, event, line, kind, body,", "appendUpdateProgress(context.Background(), event, line, kind, body,", "lease_wait_live:update_copy_port_linux.go:(*updateCommandScope).finishCommandCopy"},
		{"command_cold_source_detached", "update_copy_port_linux.go", "checkUpdateColdBeforeActivation(ctx, prep.Fence)", "checkUpdateColdBeforeActivation(context.Background(), prep.Fence)", "lease_wait_live:update_copy_port_linux.go:(*updateCommandScope).recheckCommandSource"},
		{"command_migration_copy_detached", updateCandidateSourceFile, "updateCopySession{ctx: ctx, key: key,", "updateCopySession{ctx: context.Background(), key: key,", "lease_wait_scope:" + updateCandidateSourceFile + ":readCommandMigrationCopy:copied"},
		{"command_candidate_start_detached", updateCandidateSourceFile, "startUpdatePostgres(ctx, start)", "startUpdatePostgres(context.Background(), start)", "lease_wait_scope:" + updateCandidateSourceFile + ":startCommandCandidate:start"},
		{"update_command_cold_budget_detached", updateAdmissionSourceFile, "measureUpdateBudget(ctx,", "measureUpdateBudget(context.Background(),", "lease_wait_live:" + leaseWaitUpdateAdmissionCold},
		{"update_command_cold_read_detached", updateAdmissionSourceFile, "admitCommandCold(ctx,", "admitCommandCold(context.Background(),", "lease_wait_live:" + leaseWaitUpdateAdmissionCold},
		{"update_command_cold_service_detached", updateAdmissionSourceFile, "readUpdateServiceArtifacts(work,", "readUpdateServiceArtifacts(context.Background(),", "lease_wait_live:" + leaseWaitUpdateAdmissionCold},
		{"update_command_cold_descriptor_detached", updateAdmissionSourceFile, "readUpdateAdmissionDescriptor(ctx,", "readUpdateAdmissionDescriptor(context.Background(),", "lease_wait_live:" + leaseWaitUpdateServiceArtifacts},
		{"update_command_cold_unit_detached", updateAdmissionSourceFile, "ownedUnit(ctx,", "ownedUnit(context.Background(),", "lease_wait_live:" + leaseWaitUpdateServiceArtifacts},
		{"update_command_cold_registration_detached", updateAdmissionSourceFile, "registration(ctx)", "registration(context.Background())", "lease_wait_scope:" + updateAdmissionSourceFile + ":readUpdateServiceArtifacts:registration"},
		{"update_command_cold_manager_omitted", updateAdmissionSourceFile, "inspect: adapter.Inspect", "inspect: nil", "lease_wait_scope:" + updateAdmissionSourceFile + ":readUpdateServiceArtifacts:manager"},
		{"update_command_cold_volume_reads_copy", updateAdmissionSourceFile, ", s.store.scope.InstallationID, nil)", ", s.store.scope.InstallationID, &updateColdAdmission{})", "lease_wait_scope:" + updateAdmissionSourceFile + ":admitUpdateCold:volume"},
		{"update_command_cold_earlier_boot_disabled", updateAdmissionSourceFile, ", true, func(work context.Context, _ updateStoreScope)", ", false, func(work context.Context, _ updateStoreScope)", "lease_wait_scope:" + updateAdmissionSourceFile + ":admitUpdateCold:earlier_boot"},
		{"pg_departure_reassigned_again", "update_pgdepart_linux.go", "\tctx = d.operation\n", "\tctx = d.operation\n\tctx = context.WithoutCancel(ctx)\n",
			"lease_wait_reassigned:update_pgdepart_linux.go:(updatePGDeparture).recheckUpdatePGDeparture"},
		{"update_open_log_settlement_detached", "update_log.go", "settled, err := c.observeUpdateLog(ctx, f)", "settled, err := c.observeUpdateLog(context.WithoutCancel(ctx), f)", "lease_wait_live:update_log.go:(*updateStore).openUpdateLog"},
		{"update_fresh_scope_detached", "update_admit_cold_linux.go", "var admission updateColdAdmission\n\terr := s.withCommandRead(ctx,", "var admission updateColdAdmission\n\terr := s.withCommandRead(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold"},
		{"update_fresh_recheck_scope_detached", "update_admit_cold_linux.go", "var current updateColdAdmission\n\terr := s.withCommandRead(ctx,", "var current updateColdAdmission\n\terr := s.withCommandRead(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).recheckCommandCold"},
		{"update_fresh_observation_detached", "update_admit_cold_linux.go", "source.observeUpdateCold(ctx,", "source.observeUpdateCold(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold"},
		{"update_fresh_sync_detached", "update_admit_cold_linux.go", "initial.syncUpdateCold(ctx,", "initial.syncUpdateCold(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold"},
		{"update_fresh_service_detached", "update_admit_cold_linux.go", "s.store.readUpdateAdmissionService(ctx,", "s.store.readUpdateAdmissionService(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold"},
		{"update_fresh_measure_initial_detached", "update_admit_cold_linux.go", "witness.readUpdateAdmissionPG(ctx,", "witness.readUpdateAdmissionPG(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).admitCommandCold"},
		{"update_fresh_measure_again_detached", "update_admit_cold_linux.go", "w.readUpdateAdmissionPG(ctx,", "w.readUpdateAdmissionPG(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).recheckCommandCold"},
		{"update_fresh_recheck_detached", "update_admit_cold_linux.go", "w.initial.recheckUpdateCold(ctx,", "w.initial.recheckUpdateCold(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(*updateCommandScope).recheckCommandCold"},
		{"update_fresh_postgres_measure_detached", "update_admit_cold_linux.go", "w.measureUpdatePGSource(ctx)", "w.measureUpdatePGSource(context.Background())", "lease_wait_live:update_admit_cold_linux.go:(updateColdWitness).readUpdateAdmissionPG"},
		{"update_fresh_password_detached", "update_admit_cold_linux.go", "c.password(ctx)", "c.password(context.Background())", "lease_wait_live:update_admit_cold_linux.go:(updateColdWitness).readUpdateAdmissionPG"},
		{"update_fresh_credentials_detached", "update_admit_cold_linux.go", "c.validatePrincipalPasswords(ctx,", "c.validatePrincipalPasswords(context.Background(),", "lease_wait_live:update_admit_cold_linux.go:(updateColdWitness).readUpdateAdmissionPG"},
		{"update_fresh_descriptor_detached", "update_admit_cold_linux.go", "readUpdateAdmissionDescriptor(ctx, root, s.scope)", "readUpdateAdmissionDescriptor(context.Background(), root, s.scope)", "lease_wait_live:update_admit_cold_linux.go:(updateStore).readUpdateAdmissionService"},
		{"update_fresh_manifest_reader_detached", "update_admit_cold_linux.go", "reader := updateCopySession{ctx: ctx, dir: root}", "reader := updateCopySession{ctx: context.Background(), dir: root}", "lease_wait_scope:update_admit_cold_linux.go:readUpdateAdmissionPG:reader"},
		{"update_fresh_descriptor_reader_detached", "update_admit_cold_linux.go", "reader := updateCopySession{ctx: ctx}", "reader := updateCopySession{ctx: context.Background()}", "lease_wait_scope:update_admit_cold_linux.go:readUpdateAdmissionDescriptor:reader"},
		{"update_fresh_artifacts_detached", "update_admit_cold_linux.go", "service(ctx, s.scope)", "service(context.Background(), s.scope)", "lease_wait_scope:update_admit_cold_linux.go:readUpdateAdmissionService:artifacts"},
		{"update_fresh_manager_detached", "update_admit_cold_linux.go", "artifacts.inspect(ctx, d)", "artifacts.inspect(context.Background(), d)", "lease_wait_scope:update_admit_cold_linux.go:readUpdateAdmissionService:manager"},
		{"update_barrier_boot_detached", "update_barrier.go", "openRegularBy(ctx, openUpdateColdReader,", "openRegularBy(context.Background(), openUpdateColdReader,", "lease_wait_live:update_barrier.go:(*Cell).readUpdateBarrierBoot"},
		{"update_process_intent_detached", "update_process_linux.go", "s.beginUpdatePermit(ctx, intent)", "s.beginUpdatePermit(context.Background(), intent)", "lease_wait_live:update_process_linux.go:launchUpdateProcess"},
		{"update_process_helper_detached", "update_helper_entry_linux.go", "runUpdateProcessHelper(ctx,", "runUpdateProcessHelper(context.Background(),", "lease_wait_live:update_helper_entry_linux.go:DispatchUpdateProcessHelper"},
		{"update_process_start_detached", "update_process_linux.go", "if !updateProcessHolds(launchCtx, s) {\n\t\tcloseLog()", "if !updateProcessHolds(context.Background(), s) {\n\t\tcloseLog()", "lease_wait_live:update_process_linux.go:launchUpdateProcess"},
		{"update_process_observe_detached", "update_process_linux.go", "observeUpdateProcess(launchCtx, p, child)", "observeUpdateProcess(context.Background(), p, child)", "lease_wait_live:update_process_linux.go:launchUpdateProcess"},
		{"update_postgres_ready_detached", "update_postgres_linux.go", "s.waitUpdatePG(startCtx,", "s.waitUpdatePG(context.Background(),", "lease_wait_live:update_postgres_linux.go:(updateStore).runUpdatePostgres"},
		{"update_postgres_copy_walk_detached", "update_postgres_linux.go", "walkUpdateColdPG(ctx, filepath.Dir(dir),", "walkUpdateColdPG(context.Background(), filepath.Dir(dir),", "lease_wait_live:update_postgres_linux.go:(updateStore).checkUpdatePGCopy"},
		{"update_postgres_session_detached", "update_postgres_linux.go", "withUpdatePGSession(ctx, dir, config, process,", "withUpdatePGSession(context.Background(), dir, config, process,", "lease_wait_live:update_postgres_linux.go:connectUpdatePG"},
		{"update_postgres_dial_detached", "update_postgres_linux.go", "dialUpdatePG(ctx, dir, process)", "dialUpdatePG(context.Background(), dir, process)", "lease_wait_live:update_postgres_linux.go:withUpdatePGSession"},
		{"update_proof_session_detached", "update_prole_linux.go", "withUpdatePGSession(ctx, socket, config, p,", "withUpdatePGSession(context.Background(), socket, config, p,", "lease_wait_live:update_prole_linux.go:(updateStore).withUpdateProofAdmin"},
		{"update_sql_plan_detached", "update_store.go", "readUpdateStoreBytes(ctx, filepath.Join(dir, updatePlanName))", "readUpdateStoreBytes(context.Background(), filepath.Join(dir, updatePlanName))", "lease_wait_live:update_store.go:(updateStore).checkUpdateSQLRecord"},
		{"update_sql_store_read_detached", "update_store.go", "s.useUpdateSQL(ctx, key, start, final, nil, nil,", "s.useUpdateSQL(context.Background(), key, start, final, nil, nil,", "lease_wait_live:update_store.go:(updateStore).readUpdateSQL"},
		{"update_sql_history_read_detached", "update_sql_history_linux.go", "s.useUpdateSQL(ctx, key, update.SQLStart{},", "s.useUpdateSQL(context.Background(), key, update.SQLStart{},", "lease_wait_live:update_sql_history_linux.go:(updateStore).readUpdateFinalSQL"},
		{"update_sql_ordinary_uses_history_selector", "update_store.go", `s.useUpdateSQL(ctx, key, start, final, nil, nil, "")`, "s.useUpdateSQL(ctx, key, start, final, nil, nil, start.Attempt)", "lease_wait_sql_selector:update_store.go:(updateStore).readUpdateSQL"},
		{"update_sql_store_publish_detached", "update_store.go", "s.useUpdateSQL(ctx, key, evidence.Start, evidence.Final,", "s.useUpdateSQL(context.Background(), key, evidence.Start, evidence.Final,", "lease_wait_live:update_store.go:(updateStore).publishUpdateSQL"},
		{"update_sql_store_hold_detached", "update_store.go", "!s.checkUpdateSQLRecord(ctx, dir, prep, e)", "!s.checkUpdateSQLRecord(context.Background(), dir, prep, e)", "lease_wait_live:update_store.go:(updateStore).useUpdateSQL"},
		{"update_sql_observation_detached", "update_sql_linux.go", "observeUpdateSQL(ctx, session, oldProof)", "observeUpdateSQL(context.Background(), session, oldProof)", "lease_wait_live:update_sql_linux.go:(updateStore).recordUpdateSQL"},
		{"update_sql_catalog_detached", "update_sql_linux.go", "verifyUpdateSQLCatalog(ctx, session)", "verifyUpdateSQLCatalog(context.Background(), session)", "lease_wait_live:update_sql_linux.go:observeUpdateSQL"},
		{"update_sql_catalog_query_detached", "update_sql_linux.go", "updateProofBool(ctx, session, query, params.ParamValues...)", "updateProofBool(context.Background(), session, query, params.ParamValues...)", "lease_wait_live:update_sql_linux.go:verifyUpdateSQLCatalog"},
		{"update_sql_resume_detached", "update_sql_linux.go", "s.readUpdateSQL(ctx, key, identity, final)", "s.readUpdateSQL(context.Background(), key, identity, final)", "lease_wait_live:update_sql_linux.go:(updateStore).recordUpdateSQL"},
		{"update_sql_versions_detached", "update_sql_linux.go", "s.readUpdateSQL(ctx, updateTxnKey{", "s.readUpdateSQL(context.Background(), updateTxnKey{", "lease_wait_live:update_sql_linux.go:(updateStore).updateSQLVersions"},
		{"update_evidence_log_detached", "update_evidence.go", "log, err := c.readUpdateLog(ctx)", "log, err := c.readUpdateLog(context.Background())", "lease_wait_live:update_evidence.go:(*Cell).collectUpdateEvidence"},
		{"update_evidence_settlement_detached", "update_evidence.go", "return c.settleUpdateProgress(ctx, hold, log, subject, &s)", "return c.settleUpdateProgress(context.Background(), hold, log, subject, &s)", "lease_wait_live:update_evidence.go:(updateStore).readUpdateEvidence"},
		{"update_sql_shutdown_detached", "update_sql_linux.go", "s.updateSQLVersions(ctx, scope, start)", "s.updateSQLVersions(context.Background(), scope, start)", "lease_wait_live:update_sql_linux.go:(updateStore).checkUpdateSQLShutdown"},
		{"update_permit_scope_detached", "update_permit.go", `readUpdateStoreBytes(ctx, filepath.Join(operation, "preparation.json"))`, `readUpdateStoreBytes(context.Background(), filepath.Join(operation, "preparation.json"))`, "lease_wait_live:update_permit.go:(updateStore).checkUpdatePermitScope"},
		{"update_attempt_reader_detached", "update_attempts_linux.go", "s.readUpdateAttemptsWith(ctx,", "s.readUpdateAttemptsWith(context.Background(),", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttempts"},
		{"update_attempt_holds_initial_detached", "update_attempts_linux.go", "s.cold == nil || !updateProcessHolds(ctx, s)", "s.cold == nil || !updateProcessHolds(context.Background(), s)", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_operation_detached", "update_attempts_linux.go", "s.withUpdateOperation(ctx, subject.key,", "s.withUpdateOperation(context.Background(), subject.key,", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_preparation_initial_detached", "update_attempts_linux.go", "!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) {", "!s.checkUpdateAttemptPreparation(context.Background(), dir, info, prep, subject) {", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_permits_detached", "update_attempts_linux.go", "readUpdatePermits(ctx,", "readUpdatePermits(context.Background(),", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_processes_detached", "update_attempts_linux.go", "s.observeUpdateAttempts(ctx,", "s.observeUpdateAttempts(context.Background(),", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_preparation_final_detached", "update_attempts_linux.go", "!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) ||", "!s.checkUpdateAttemptPreparation(context.Background(), dir, info, prep, subject) ||", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_holds_final_detached", "update_attempts_linux.go", "!updateProcessHolds(ctx, s) || ctx.Err() != nil", "!updateProcessHolds(context.Background(), s) || ctx.Err() != nil", "lease_wait_live:update_attempts_linux.go:(updateStore).readUpdateAttemptsWith"},
		{"update_attempt_preparation_set_detached", "update_attempts_linux.go", "s.readUpdatePreparationSet(ctx, dir)", "s.readUpdatePreparationSet(context.Background(), dir)", "lease_wait_live:update_attempts_linux.go:(updateStore).checkUpdateAttemptPreparation"},
		{"update_attempt_fence_detached", "update_attempts_linux.go", "readUpdateStoreBytes(ctx, s.cell.path", "readUpdateStoreBytes(context.Background(), s.cell.path", "lease_wait_live:update_attempts_linux.go:(updateStore).checkUpdateAttemptPreparation"},
		{"update_attempt_restricted_survey_detached", "update_attempts_linux.go", "restricted.runUpdatePass(ctx)", "restricted.runUpdatePass(context.Background())", "lease_wait_live:update_attempts_linux.go:(updateStore).observeUpdateAttempts"},
		{"update_attempt_full_survey_detached", "update_attempts_linux.go", "survey.runUpdatePass(ctx)", "survey.runUpdatePass(context.Background())", "lease_wait_live:update_attempts_linux.go:(updateStore).observeUpdateAttempts"},
		{"update_attempt_pg_explanation_detached", "update_attempts_linux.go", "restricted.look(ctx, facts.full.PID)", "restricted.look(context.Background(), facts.full.PID)", "lease_wait_live:update_attempts_linux.go:(updateStore).observeUpdateAttempts"},
		{"update_exit_permits_detached", "update_exit_linux.go", `readUpdatePermits(ctx, root, scope)`, `readUpdatePermits(context.Background(), root, scope)`, "lease_wait_live:update_exit_linux.go:(updateStore).proveUpdateExitWithMode"},
		{"update_migration_observation_detached", "update_exit_linux.go",
			"s.proveUpdateExitWithMode(ctx, scope, updateExitMigration,", "s.proveUpdateExitWithMode(context.Background(), scope, updateExitMigration,",
			"lease_wait_live:update_exit_linux.go:(updateStore).observeUpdateMigrationExit"},
		{"update_migration_stage_detached", "update_exit_linux.go",
			"s.proveUpdateExitStage(ctx, attempts[:firstPG],", "s.proveUpdateExitStage(context.Background(), attempts[:firstPG],",
			"lease_wait_live:update_exit_linux.go:(updateStore).proveUpdateExitWithMode"},
		{"update_pg_stop_detached", "update_pgstop_linux.go", `s.proveUpdateExit(ctx, scope, reason, expected, final)`, `s.proveUpdateExit(context.Background(), scope, reason, expected, final)`, "lease_wait_live:update_pgstop_linux.go:(updateStore).stopUpdatePostgres"},
		{"update_pg_hard_abort_detached", "update_pgstop_linux.go", `s.proveUpdateDeparture(ctx, scope, updateExitAbort,`, `s.proveUpdateDeparture(context.Background(), scope, updateExitAbort,`, "lease_wait_live:update_pgstop_linux.go:(updateStore).hardAbortUpdatePostgres"},
		{"update_pg_settings_read_detached", "update_postgres_linux.go", `readUpdateStoreFileLimited(ctx, "/proc/self/fd/"`, `readUpdateStoreFileLimited(context.Background(), "/proc/self/fd/"`, "lease_wait_live:update_postgres_linux.go:removeUpdatePGProfile"},
		{"update_stage_ticket_read_detached", "update_claim.go", `readUpdateProgressRecord(ctx, path, &t)`, `readUpdateProgressRecord(context.Background(), path, &t)`, "lease_wait_live:update_claim.go:(updateStore).readUpdateStageTickets"},
		{"update_temporary_read_detached", "update_claim.go", "\traw, err := readUpdateStoreBytes(ctx, path)\n\tif err != nil {\n\t\treturn errUpdateStageClaim\n\t}\n\tmembers", "\traw, err := readUpdateStoreBytes(context.Background(), path)\n\tif err != nil {\n\t\treturn errUpdateStageClaim\n\t}\n\tmembers", "lease_wait_live:update_claim.go:(updateStore).sweepUpdateStageTemporary"},
		{"update_temporary_view_detached", "update_claim.go", "s.updateStageWriteView(ctx)\n\tm, found := members[path]", "s.updateStageWriteView(context.Background())\n\tm, found := members[path]", "lease_wait_live:update_claim.go:(updateStore).sweepUpdateStageTemporary"},
		{"update_temporary_unlink_detached", "update_claim.go", "effect, removed := s.removeUpdateStageRecord(ctx, path, raw)", "effect, removed := s.removeUpdateStageRecord(context.Background(), path, raw)", "lease_wait_live:update_claim.go:(updateStore).sweepUpdateStageTemporary"},
		{"update_reap_history_detached", "update_reap.go", `readUpdateHistoryNames(ctx, parent, view.parent)`, `readUpdateHistoryNames(context.Background(), parent, view.parent)`, "lease_wait_live:update_reap.go:(updateStore).readUpdateReapInventory"},
		{"update_installation_hold_detached", "update_store.go", `s.installation.RevalidateInstallation(operation, s.scope.Root)`, `s.installation.RevalidateInstallation(context.Background(), s.scope.Root)`, "lease_wait_live:update_store.go:(updateStore).checkReadUpdateStore"},
		{"update_preparation_set_read_detached", "update_store.go", "raw[i], err = readUpdateStoreBytes(ctx,", "raw[i], err = readUpdateStoreBytes(context.Background(),",
			"lease_wait_live:update_store.go:(updateStore).readUpdatePreparationSet"},
		{"update_preparation_pending_read_detached", "update_store.go", "readUpdateStoreFileLimited(ctx, filepath.Join(dir, pending),", "readUpdateStoreFileLimited(context.Background(), filepath.Join(dir, pending),",
			"lease_wait_live:update_store.go:(updateStore).observeUpdatePreparation"},
		{"update_cold_stat_reader_detached", "update_cold_linux.go", "return c.readUpdateColdPGWithStat(ctx,", "return c.readUpdateColdPGWithStat(context.Background(),", "lease_wait_placeholder:update_cold_linux.go:(*Cell).readUpdateColdPG"},
		{"update_cold_profile_reader_detached", "update_cold_linux.go", "source.cell.readUpdateColdPGTree(ctx, syscall.Fstat, true, nil)", "source.cell.readUpdateColdPGTree(context.Background(), syscall.Fstat, true, nil)", "lease_wait_live:update_cold_linux.go:(updateColdWitness).measureUpdatePGSource"},
		{"update_switch_plan_detached", "update_cold_linux.go", "s.readUpdatePreparationSet(ctx,", "s.readUpdatePreparationSet(context.Background(),", "lease_wait_live:update_cold_linux.go:(updateStore).checkUpdateColdBeforeSwitch"},
		{"update_witness_admitted_comparison_bypassed", "update_witness_linux.go", "c.compareAdmittedCopyMembers(inv)", "c.compareCopyTree(inv, true)", "lease_wait_scope:update_witness_linux.go:publishUpdateCopyWitness"},
		{"update_witness_member_comparison_bypassed", "update_witness_linux.go", "c.compareCopyMember(root, e.Path, st, e) != nil", "root == nil || st.Size != *e.Size", "lease_wait_scope:update_witness_linux.go:compareAdmittedCopyMembers"},
		{"update_witness_member_reader_detached", "update_witness_linux.go", "checkpointContextReader{c.ctx, f}", "checkpointContextReader{context.Background(), f}", "lease_wait_scope:update_witness_linux.go:withCopyMember"},
		{"update_retry_detached", "update_hold_linux.go", "retryServiceContention(ctx,", "retryServiceContention(context.Background(),", "lease_wait_live:update_hold_linux.go:(*Cell).HoldUpdateForStart"},
		{"update_retry_callback_detached", "update_hold_linux.go", "hold, err = c.holdUpdate(ctx)", "hold, err = c.holdUpdate(context.Background())", "lease_wait_live:update_hold_linux.go:(*Cell).HoldUpdateForStart"},
		{"update_reap_recheck_detached", "update_reap.go", "now, err := s.readUpdateReapInventory(ctx)\n\tif err != nil || !view.sameUpdateReapInventory(now) {",
			"now, err := s.readUpdateReapInventory(context.Background())\n\tif err != nil || !view.sameUpdateReapInventory(now) {", "lease_wait_live:update_reap.go:(updateStore).removeUpdateReapMember"},
		{"update_operation_scope_detached", "update_store.go", "key.installation != s.scope.InstallationID || !s.checkUpdateStore(ctx)", "key.installation != s.scope.InstallationID || !s.checkUpdateStore(context.Background())", "lease_wait_placeholder:update_store.go:(updateStore).withUpdateOperation"},
		{"update_abort_writer_detached", "update_store.go", "s.writeUpdateDisposalRecord(ctx, parent, updateAbortName", "s.writeUpdateDisposalRecord(context.Background(), parent, updateAbortName", "lease_wait_live:update_store.go:(updateStore).recordUpdateAbort"},
		{"update_disposal_records_detached", "update_store.go", "readUpdateDisposalRecord(ctx, filepath.Join(pinned,", "readUpdateDisposalRecord(context.Background(), filepath.Join(pinned,", "lease_wait_live:update_store.go:(updateStore).readUpdateDisposalRecords"},
		{"update_disposal_context_detached", "update_dispose_linux.go", "updateDisposalSession{ctx: ctx,", "updateDisposalSession{ctx: context.Background(),", "lease_wait_carry"},
		{"update_physical_session_detached", leaseWaitPhysicalFile, leaseWaitPhysicalSession, strings.Replace(leaseWaitPhysicalSession, "ctx: ctx", "ctx: context.Background()", 1), "lease_wait_scope:" + leaseWaitPhysicalFile + ":observeCommandPhysical:held"},
		{"update_physical_original_detached", leaseWaitPhysicalFile, leaseWaitLandStepReader, "&updateCopySession{ctx: context.Background(), dir: copyDir}", "lease_wait_scope:" + leaseWaitPhysicalFile + ":readUpdatePhysicalNames:reader"},
		{"update_physical_ticket_reader_detached", "update_ticket_linux.go", leaseWaitPhysicalTicketReader, strings.Replace(leaseWaitPhysicalTicketReader, "ctx: ctx", "ctx: context.Background()", 1), "lease_wait_scope:update_ticket_linux.go:readPhysicalUpdateMoveTicket:reader"},
		{"update_settle_entrance_detached", updateSettlementSourceFile, "s.withCommandRead(ctx,", "s.withCommandRead(context.Background(),", "lease_wait_live:" + updateSettlementSourceFile + ":(*updateCommandScope).settleCommandUpdate"},
		{"update_settle_step_detached", updateSettlementSourceFile, "s.finishCommandUpdate(ctx,", "s.finishCommandUpdate(context.Background(),", "lease_wait_live:" + updateSettlementSourceFile + ":(*updateCommandScope).settleCommandUpdate"},
		{"update_settle_reading_detached", updateSettlementSourceFile, "s.observeCommandPhysical(ctx,", "s.observeCommandPhysical(context.Background(),", "lease_wait_live:" + leaseWaitSettlementSite},
		{"update_settle_opening_detached", updateSettlementSourceFile, "readUpdateOpening(ctx,", "readUpdateOpening(context.Background(),", "lease_wait_live:" + leaseWaitSettlementSite},
		{"update_settle_reserve_detached", updateSettlementSourceFile, "disposeUpdateReserve(ctx,", "disposeUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitSettlementSite},
		{"update_settle_terminal_detached", updateSettlementSourceFile, "advanceUpdateTerminal(ctx,", "advanceUpdateTerminal(context.Background(),", "lease_wait_live:" + leaseWaitSettlementSite},
		{"update_forward_step_entrance_detached", updateForwardSourceFile, "s.withCommandRead(ctx,", "s.withCommandRead(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "forwardCommandUpdate"},
		{"update_forward_step_step_detached", updateForwardSourceFile, "s.finishCommandForward(ctx,", "s.finishCommandForward(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "forwardCommandUpdate"},
		{"update_forward_step_reading_detached", updateForwardSourceFile, "s.observeCommandPhysical(ctx,", "s.observeCommandPhysical(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_opening_detached", updateForwardSourceFile, "readUpdateOpening(ctx, s.store, s.opening)\n\tif err != nil {\n\t\treturn port.Forwarded{}, err", "readUpdateOpening(context.Background(), s.store, s.opening)\n\tif err != nil {\n\t\treturn port.Forwarded{}, err", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_commit_detached", updateForwardSourceFile, "s.store.continueUpdateProgress(updateOperation(ctx), opening.subject.key, 17,", "s.store.continueUpdateProgress(context.Background(), opening.subject.key, 17,", "lease_wait_live:" + leaseWaitForwardSite + "appendCommandSwitchCommit"},
		{"update_candidate_switch_source_detached", updateSwitchPortSourceFile, "s.store.checkUpdateColdBeforeSwitch(ctx,", "s.store.checkUpdateColdBeforeSwitch(context.Background(),", "lease_wait_live:" + leaseWaitSwitchPortSite + "checkCommandSwitchSource"},
		{"update_candidate_switch_append_detached", updateSwitchPortSourceFile, "s.appendCommandSwitchCommit(ctx,", "s.appendCommandSwitchCommit(context.Background(),", "lease_wait_live:" + leaseWaitSwitchPortSite + "completeCommandSwitchRound"},
		{"update_candidate_switch_progress_detached", updateSwitchPortSourceFile, "s.store.readUpdateHealthProgress(ctx,", "s.store.readUpdateHealthProgress(context.Background(),", "lease_wait_live:" + leaseWaitSwitchPortSite + "permitCommandSwitchRelease"},
		{"update_forward_step_landing_detached", updateForwardSourceFile, "s.store.continueUpdateProgress(ctx, key, 18,", "s.store.continueUpdateProgress(context.Background(), key, 18,", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_programs_detached", updateForwardSourceFile, "_, err = s.departCommandPostgres(ctx,", "_, err = s.departCommandPostgres(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_sql_detached", updateForwardSourceFile, "s.store.persistUpdateForwardSQL(ctx,", "s.store.persistUpdateForwardSQL(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_recover_detached", updateForwardSourceFile, "s.store.recoverUpdateForwardPG(ctx,", "s.store.recoverUpdateForwardPG(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_custody_proof_detached", updateForwardSourceFile, "if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {\n\t\t\terr = s", "if stopped, err = s.departCommandPostgres(context.Background(), key, read, false); err == nil {\n\t\t\terr = s", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_custody_detached", updateForwardSourceFile, "s.store.settleUpdateCustody(ctx,", "s.store.settleUpdateCustody(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_ticket_proof_detached", updateForwardSourceFile, "if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {\n\t\t\tpostgresql", "if stopped, err = s.departCommandPostgres(context.Background(), key, read, false); err == nil {\n\t\t\tpostgresql", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_ticket_detached", updateForwardSourceFile, "s.store.prepareUpdateMoveTicket(ctx,", "s.store.prepareUpdateMoveTicket(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_moves_detached", updateForwardSourceFile, "s.store.landUpdateOperation(ctx,", "s.store.landUpdateOperation(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_moves_judge_detached", updateForwardSourceFile, "return read(ctx)", "return read(context.Background())", "lease_wait_scope:" + updateForwardSourceFile + ":finishCommandForward:read"},
		{"update_forward_step_judge_detached", updateForwardSourceFile, "s.readCommandSelection(ctx,", "s.readCommandSelection(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_step_departure_entry_detached", updateForwardSourceFile, "s.store.withUpdateForwardPG(ctx,", "s.store.withUpdateForwardPG(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "departCommandPostgres"},
		{"update_forward_step_departure_detached", updateForwardSourceFile, "s.store.departUpdatePostgres(ctx,", "s.store.departUpdatePostgres(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "departCommandPostgres"},
		{"update_forward_step_selection_progress_detached", updateForwardSourceFile, "s.store.readUpdateTicketProgress(ctx,", "s.store.readUpdateTicketProgress(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "readCommandSelection"},
		{"update_forward_step_selection_detached", updateForwardSourceFile, "s.store.selectCommandSwitch(ctx,", "s.store.selectCommandSwitch(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "readCommandSelection"},
		{"update_forward_room_preflight_detached", updateForwardSourceFile, "\n\t\tforwarded.Shortage, err = s.readCommandForwardRoom(ctx, key, work, readings.shortage)", "\n\t\tforwarded.Shortage, err = s.readCommandForwardRoom(context.Background(), key, work, readings.shortage)", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_room_ticket_detached", updateForwardSourceFile, "s.readCommandForwardRoom(ctx, key, work, readings.ticket)", "s.readCommandForwardRoom(context.Background(), key, work, readings.ticket)", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_room_ticket_shortage_detached", updateForwardSourceFile, "\n\t\t\tforwarded.Shortage, err = s.readCommandForwardRoom(ctx, key, work, readings.shortage)", "\n\t\t\tforwarded.Shortage, err = s.readCommandForwardRoom(context.Background(), key, work, readings.shortage)", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_room_release_detached", updateForwardSourceFile, "s.releaseCommandForwardRoom(ctx,", "s.releaseCommandForwardRoom(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "finishCommandForward"},
		{"update_forward_room_inspect_detached", updateForwardSourceFile, "s.store.inspectUpdateReserve(ctx,", "s.store.inspectUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "readCommandForwardRoom"},
		{"update_forward_room_measure_detached", updateForwardSourceFile, "missing, err := read(ctx, key, work)", "missing, err := read(context.Background(), key, work)", "lease_wait_scope:" + updateForwardSourceFile + ":readCommandForwardRoom:measure"},
		{"update_forward_room_reserve_detached", updateForwardSourceFile, "s.store.readUpdateReserve(ctx,", "s.store.readUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "releaseCommandForwardRoom"},
		{"update_forward_room_shrink_detached", updateForwardSourceFile, "s.store.shrinkUpdateReserve(ctx,", "s.store.shrinkUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "releaseCommandForwardRoom"},
		{"update_forward_room_remeasure_detached", updateForwardSourceFile, "s.readCommandForwardRoom(ctx, key, work, read)", "s.readCommandForwardRoom(context.Background(), key, work, read)", "lease_wait_live:" + leaseWaitForwardSite + "releaseCommandForwardRoom"},
		{"update_forward_room_pieces_detached", updateForwardSourceFile, "s.store.releaseUpdateReserve(ctx,", "s.store.releaseUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitForwardSite + "releaseCommandForwardRoom"},
		{"update_forward_room_observe_detached", "update_reserve_linux.go", "s.withUpdateReserve(ctx, key, false, func(_ *updateReserveSession, observed updateReserveState)", "s.withUpdateReserve(context.Background(), key, false, func(_ *updateReserveSession, observed updateReserveState)", "lease_wait_live:update_reserve_linux.go:(updateStore).inspectUpdateReserve"},
		{"update_forward_room_budget_reserve_detached", leaseWaitBudgetFile,
			"work updateForwardRoomWork) (updateBudgetShortage, error) {\n\tvar short updateBudgetShortage\n\terr := s.withUpdateReserve(ctx,",
			"work updateForwardRoomWork) (updateBudgetShortage, error) {\n\tvar short updateBudgetShortage\n\terr := s.withUpdateReserve(context.Background(),", "lease_wait_live:" + leaseWaitBudgetForward},
		{"update_forward_room_budget_store_detached", leaseWaitBudgetFile,
			"readUpdateBudgetVolumeRoom(r, due, seen, false)" + leaseWaitBudgetCheck,
			"readUpdateBudgetVolumeRoom(r, due, seen, false)" + strings.Replace(leaseWaitBudgetCheck, "(ctx)", "(context.Background())", 1), "lease_wait_live:" + leaseWaitBudgetForward},
		{"update_command_selection_detached", updateDiscardFile, "store.selectCommandSwitch(ctx,", "store.selectCommandSwitch(context.Background(),", "lease_wait_live:" + leaseWaitCommandAbortStep},
		{"update_command_selection_preparation_detached", updateDiscardFile, "s.readCommandSwitchPreparation(ctx, s.cell", "s.readCommandSwitchPreparation(context.Background(), s.cell", "lease_wait_live:" + updateDiscardFile + ":(updateStore).selectCommandSwitch"},
		{"update_command_switch_scope_detached", updateDiscardFile, "err := s.withCommandRead(ctx,", "err := s.withCommandRead(context.Background(),", "lease_wait_live:" + updateDiscardFile + ":(*updateCommandScope).readCommandSwitch"},
		{"update_command_switch_opening_detached", updateDiscardFile, "c.readUpdateOpening(ctx, s.store, s.opening)", "c.readUpdateOpening(context.Background(), s.store, s.opening)", "lease_wait_live:" + updateDiscardFile + ":(*updateCommandScope).readCommandSwitch"},
		{"update_command_switch_preparation_detached", updateDiscardFile, "s.store.readCommandSwitchPreparation(ctx, dir)", "s.store.readCommandSwitchPreparation(context.Background(), dir)", "lease_wait_live:" + updateDiscardFile + ":(*updateCommandScope).readCommandSwitch"},
		{"update_command_switch_prefix_detached", updateDiscardFile, "c.observeUpdateProgressPrefix(ctx, prefix,", "c.observeUpdateProgressPrefix(context.Background(), prefix,", "lease_wait_live:" + updateDiscardFile + ":(*updateCommandScope).readCommandSwitch"},
		{"update_disposal_source_detached", "update_dispose_linux.go", "observeUpdateDisposalSource(d.ctx, &d.prep.Fence, updateColdPG{})", "observeUpdateDisposalSource(context.Background(), &d.prep.Fence, updateColdPG{})", "lease_wait_live:update_dispose_linux.go:(*updateDisposalSession).proveDisposalSource"},
		{"update_disposal_ticket_source_detached", "update_dispose_linux.go", "observeUpdateDisposalSource(d.ctx, &d.prep.Fence, updateColdPG{control: source.control})", "observeUpdateDisposalSource(context.Background(), &d.prep.Fence, updateColdPG{control: source.control})", "lease_wait_live:update_dispose_linux.go:(*updateDisposalSession).recheckDisposalSource"},
		{"update_remainder_socket_detached", leaseWaitRemainderFile, "reapUpdatePGStopEntries(d.ctx,", "reapUpdatePGStopEntries(nil,", "lease_wait_live:" + leaseWaitRemainderSite},
		{"update_backout_session_detached", leaseWaitRemainderFile, "return s.withUpdateDisposal(ctx, key, func(d *updateDisposalSession) error {\n\t\tinput, err := d.readUpdateAbortDeparture(read)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tresult, err := s.departUpdatePostgres", "return s.withUpdateDisposal(nil, key, func(d *updateDisposalSession) error {\n\t\tinput, err := d.readUpdateAbortDeparture(read)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tresult, err := s.departUpdatePostgres", "lease_wait_live:" + leaseWaitBackOutSite},
		{"update_command_abort_step_detached", updateDiscardFile, leaseWaitCommandAbortStepCall, strings.Replace(leaseWaitCommandAbortStepCall, ", ctx,", ", context.Background(),", 1), "lease_wait_scope:" + updateDiscardFile + ":withCommandAbortStep:step"},
		{"update_status_judge_detached", updateStatusSourceFile, "judge(ctx, shown)", "judge(context.Background(), shown)", "lease_wait_scope:" + updateStatusSourceFile + ":readUpdateStatusRecords:judge"},
		{"update_status_ask_detached", updateStatusSourceFile, "ask(ctx, prep.Initial.Counter, input, progress)", "ask(context.Background(), prep.Initial.Counter, input, progress)", "lease_wait_scope:" + updateStatusSourceFile + ":readUpdateStatusRecords:ask"},
		{"update_status_revision_detached", updateStatusSourceFile, "revision(ctx)", "revision(context.Background())", "lease_wait_scope:" + updateStatusSourceFile + ":readUpdateStatusRecords:revision"},
		{"update_backout_departure_detached", leaseWaitRemainderFile, "s.departUpdatePostgres(d.ctx,", "s.departUpdatePostgres(nil,", "lease_wait_live:" + leaseWaitBackOutSite},
		{"update_abort_reserve_session_detached", leaseWaitRemainderFile, "return s.withUpdateDisposal(ctx, key, func(d *updateDisposalSession) error {\n\t\tinput, err := d.readUpdateAbortDeparture(read)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif _, err := s.checkUpdatePGDeparture", "return s.withUpdateDisposal(nil, key, func(d *updateDisposalSession) error {\n\t\tinput, err := d.readUpdateAbortDeparture(read)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif _, err := s.checkUpdatePGDeparture", "lease_wait_live:" + leaseWaitAbortReserveSite},
		{"update_abort_reserve_direction_detached", leaseWaitRemainderFile, "s.checkUpdatePGDeparture(d.ctx,", "s.checkUpdatePGDeparture(nil,", "lease_wait_live:" + leaseWaitAbortReserveSite},
		{"update_abort_reserve_disposal_detached", leaseWaitRemainderFile, "s.disposeUpdateReserve(d.ctx,", "s.disposeUpdateReserve(nil,", "lease_wait_live:" + leaseWaitAbortReserveSite},
		{"update_abort_departure_facts_detached", leaseWaitRemainderFile, "d.store.settleUpdateAbortFacts(d.ctx,", "d.store.settleUpdateAbortFacts(nil,", "lease_wait_live:" + leaseWaitAbortDepartureSite},
		{"update_abort_departure_attempts_detached", leaseWaitRemainderFile, "d.store.readUpdateAttempts(d.ctx,", "d.store.readUpdateAttempts(nil,", "lease_wait_live:" + leaseWaitAbortDepartureSite},
		{"update_abort_departure_log_detached", leaseWaitRemainderFile, "d.store.cell.readUpdateLog(d.ctx)", "d.store.cell.readUpdateLog(nil)", "lease_wait_live:" + leaseWaitAbortDepartureSite},
		{"update_recovery_command_detached", recoveryFile, "s.withCommandRead(ctx,", "s.withCommandRead(context.Background(),", recoveryEntry},
		{"update_recovery_operation_detached", recoveryFile, "withUpdateOperation(ctx, op.intent.key", "withUpdateOperation(context.Background(), op.intent.key", recoveryEntry},
		{"update_recovery_session_detached", recoveryFile, "updateDisposalSession{ctx: ctx,", "updateDisposalSession{ctx: context.Background(),", recoveryScope + "readUpdateRecoverySource:held"},
		{"update_recovery_preparation_detached", recoveryFile, "readUpdatePreparationSet(ctx, dir)", "readUpdatePreparationSet(context.Background(), dir)", recoveryObserve},
		{"update_recovery_fence_detached", recoveryFile, "readMaintenanceFence(ctx)", "readMaintenanceFence(context.Background())", recoveryObserve},
		{"update_recovery_terminal_detached", recoveryFile, "readUpdateTerminal(ctx,", "readUpdateTerminal(context.Background(),", recoveryObserve},
		{"update_recovery_stopped_detached", recoveryFile, "observeUpdateStoppedProcesses(ctx,", "observeUpdateStoppedProcesses(context.Background(),", recoveryObserve},
		{"update_recovery_fence_recheck_detached", recoveryFile, "updateColdFenceMatches(ctx,", "updateColdFenceMatches(context.WithoutCancel(ctx),",
			"lease_wait_live:" + recoveryFile + ":(*updateDisposalSession).observeUpdateRecoveryCommitted"},
		{"update_recovery_ticket_reader_detached", recoveryFile, "updateCopySession{ctx: d.ctx, dir: d.parent}", "updateCopySession{ctx: context.Background(), dir: d.parent}",
			recoveryScope + "observeUpdateRecoveryCommitted:ticket"},
		{"update_recovery_witness_reader_detached", recoveryFile, "updateCopySession{ctx: ctx, store: d.store", "updateCopySession{ctx: context.Background(), store: d.store",
			recoveryScope + "compareUpdateRecoveryWitness:reader"},
		{"update_recovery_comparison_wrong_tree", recoveryFile, "c.compareCopyTree(inventory, true)", "c.compareCopyTree(inventory, false)",
			recoveryScope + "compareUpdateRecoveryWitness:comparison"},
		{"update_recovery_control_detached", recoveryFile, "if _, err := readUpdateLandOldControl(ctx, old,", "if _, err := readUpdateLandOldControl(context.Background(), old,", recoveryCompared},
		{"update_recovery_control_recheck_detached", recoveryFile, "_, err = readUpdateLandOldControl(ctx, old,", "_, err = readUpdateLandOldControl(context.Background(), old,", recoveryCompared},
		{"update_recovery_old_digest_detached", recoveryFile, "digestUpdateLandTree(ctx, old)", "digestUpdateLandTree(context.Background(), old)", recoveryCompared},
		{"update_recovery_ticket_digest_detached", recoveryFile, "digestUpdateLandTree(ctx, f)", "digestUpdateLandTree(context.Background(), f)", recoveryTicket},
		{"update_recovery_landing_observation_detached", recoveryFile, "l.observeUpdateLand(ctx, 0)", "l.observeUpdateLand(context.Background(), 0)", recoveryScope + "observeUpdateRecoveryTicket:layout"},
		{"update_recovery_landing_trees_detached", recoveryFile, "l.recheckUpdateLandTrees(ctx, view)", "l.recheckUpdateLandTrees(context.Background(), view)", recoveryTicket},
		{"update_recovery_landing_hold_detached", recoveryFile, "check: s.updateLandingScope(ticket, true)", "check: s.updateLandingScope(ticket, false)", recoveryScope + "observeUpdateRecoveryTicket:hold"},
		{"update_copy_session_detached", "update_copy_linux.go", "c := updateCopySession{ctx: ctx,", "c := updateCopySession{ctx: context.Background(),", "lease_wait_carry"},
		{"update_copy_fence_detached", "update_copy_linux.go", "return readUpdateColdRecord(ctx, name, dst)", "return readUpdateColdRecord(context.Background(), name, dst)", "lease_wait_placeholder:update_copy_linux.go:(*updateCopySession).checkCopyHolds"},
		{"update_reserve_pin_detached", "update_reserve_linux.go", "r.pinReserveFile(ctx, name, settle)", "r.pinReserveFile(context.Background(), name, settle)", "lease_wait_placeholder:update_reserve_linux.go:(*updateReserveSession).observeReserve"},
		{"update_landing_ticket_detached", "update_store.go", `readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", ticket.OperationID, updateMoveTicketName))`,
			`readUpdateStoreBytes(context.Background(), s.cell.path("journal", "updates", ticket.OperationID, updateMoveTicketName))`, "lease_wait_live:update_store.go:(updateStore).updateLandingScope"},
		{"update_landing_preparation_detached", "update_store.go", `readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", ticket.OperationID, updatePreparationName))`,
			`readUpdateStoreBytes(context.Background(), s.cell.path("journal", "updates", ticket.OperationID, updatePreparationName))`, "lease_wait_live:update_store.go:(updateStore).updateLandingScope"},
		{"update_landing_control_detached", "update_land_linux.go", "readUpdateLandOldControl(ctx, view.old,", "readUpdateLandOldControl(context.Background(), view.old,",
			"lease_wait_live:update_land_linux.go:(updateLanding).recheckUpdateLandTrees"},
		{"update_publication_control_detached", "update_manifest_linux.go", "readUpdateLandOldControl(ctx, trees[landSource],", "readUpdateLandOldControl(context.Background(), trees[landSource],",
			"lease_wait_live:update_manifest_linux.go:(updateStore).withUpdateLandingNames"},
		{"update_landing_digest_detached", "update_land_linux.go", "walkUpdateTree(ctx, dir,", "walkUpdateTree(context.Background(), dir,", "lease_wait_live:update_land_linux.go:digestUpdateLandTree"},
		{"update_land_step_operation_detached", updateLandStepFile, "s.withUpdateOperation(ctx,", "s.withUpdateOperation(context.Background(),", landStepLive},
		{"update_land_step_mark_detached", updateLandStepFile, updateLandStepMark, "s.cell.readUpdateMark(context.Background())", landStepLive},
		{"update_land_step_progress_detached", updateLandStepFile, "s.readUpdateTicketProgress(ctx,", "s.readUpdateTicketProgress(context.Background(),", landStepLive},
		{"update_land_step_ticket_detached", updateLandStepFile, "s.prepareUpdateMoveTicketAt(ctx,", "s.prepareUpdateMoveTicketAt(context.Background(),", landStepLive},
		{"update_land_step_original_detached", updateLandStepFile, leaseWaitLandStepReader, "&updateCopySession{ctx: context.Background(), dir: copyDir}", "lease_wait_scope:" + updateLandStepFile + ":landUpdateOperation:reader"},
		{"update_land_step_installed_detached", updateLandStepFile, "readUpdateStoreBytes(ctx,", "readUpdateStoreBytes(context.Background(),", landStepLive},
		{"update_land_step_binding_detached", updateLandStepFile, "s.updateLandingReference(ctx,", "s.updateLandingReference(context.Background(),", landStepLive},
		{"update_land_step_move_detached", updateLandStepFile, "s.landUpdateData(ctx,", "s.landUpdateData(context.Background(),", landStepLive},
		{"update_land_step_digest_detached", updateLandStepFile, "digestUpdateLandTree(ctx,", "digestUpdateLandTree(context.Background(),", landStepLive},
		{"update_land_step_manifest_detached", updateLandStepFile, "s.publishUpdateManifest(ctx,", "s.publishUpdateManifest(context.Background(),", landStepLive},
		{"update_land_step_reference_detached", updateLandStepFile, "s.publishUpdateReference(ctx,", "s.publishUpdateReference(context.Background(),", landStepLive},
		{"update_ticket_evidence_detached", "update_ticket_linux.go", "s.readUpdateFinalSQL(ctx, key, gone.lastPG.Intent.Attempt)", "s.readUpdateFinalSQL(context.Background(), key, gone.lastPG.Intent.Attempt)", "lease_wait_live:update_ticket_linux.go:(updateStore).proveUpdateTicket"},
		{"update_ticket_target_detached", "update_ticket_linux.go", "s.readUpdateSQL(ctx, key, update.SQLStart{}, false)", "s.readUpdateSQL(context.Background(), key, update.SQLStart{}, false)", "lease_wait_live:update_ticket_linux.go:(updateStore).proveUpdateTicket"},
		{"update_ticket_progress_detached", "update_ticket_linux.go", "plan, seen, err := s.readUpdateTicketProgress(ctx, prep)", "plan, seen, err := s.readUpdateTicketProgress(context.Background(), prep)", "lease_wait_live:update_ticket_linux.go:(updateStore).proveUpdateTicket"},
		{"update_ticket_existing_detached", "update_ticket_linux.go", "s.checkExistingUpdateMoveTicket(ctx, prep, ticket, raw)", "s.checkExistingUpdateMoveTicket(context.Background(), prep, ticket, raw)", "lease_wait_live:update_ticket_linux.go:(updateStore).prepareUpdateMoveTicketAt"},
		{"update_ticket_existing_progress_detached", "update_ticket_linux.go", "_, seen, err := s.readUpdateTicketProgress(ctx, prep)", "_, seen, err := s.readUpdateTicketProgress(context.Background(), prep)", "lease_wait_live:update_ticket_linux.go:(updateStore).checkExistingUpdateMoveTicket"},
		{"update_ticket_settlement_detached", "update_ticket_linux.go", "s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)", "s.cell.settleUpdateProgress(context.Background(), s.hold, log, subject, &s)", "lease_wait_live:update_ticket_linux.go:(updateStore).readUpdateTicketProgress"},
		{"update_target_versions_progress_detached", "update_versions_linux.go", "s.readUpdateTicketProgress(ctx, prep)", "s.readUpdateTicketProgress(context.Background(), prep)", "lease_wait_live:update_versions_linux.go:(updateStore).readUpdateTargetVersions"},
		{"update_ticket_custody_final_sql_detached", "update_custody_linux.go", "s.readUpdateFinalSQL(ctx, key,", "s.readUpdateFinalSQL(context.Background(), key,", "lease_wait_live:update_custody_linux.go:(updateStore).settleUpdateCustody"},
		{"update_ticket_custody_settlement_detached", "update_custody_linux.go", "s.readUpdateTicketProgress(ctx, prep)", "s.readUpdateTicketProgress(context.Background(), prep)", "lease_wait_live:update_custody_linux.go:(updateStore).settleUpdateCustody"},
		{"update_target_start_detached", "update_postgres_linux.go", "s.withUpdateTargetPostgres(ctx, start.intent", "s.withUpdateTargetPostgres(context.Background(), start.intent", "lease_wait_live:update_postgres_linux.go:(updateStore).checkUpdatePGCopy"},
		{"update_target_stop_state_detached", "update_pgstop_linux.go", "s.readUpdatePostgresStopState(ctx, permits[", "s.readUpdatePostgresStopState(context.Background(), permits[", "lease_wait_live:update_pgstop_linux.go:(updateStore).readStoppedUpdatePostgres"},
		{"update_target_stop_detached", "update_pgstop_linux.go", "s.withUpdateTargetPostgres(ctx, intent, false,", "s.withUpdateTargetPostgres(context.Background(), intent, false,", "lease_wait_live:update_pgstop_linux.go:(updateStore).readUpdatePostgresStopState"},
		{"update_target_stop_control_detached", "update_pgstop_linux.go", "target.readUpdatePGControl(ctx,", "target.readUpdatePGControl(context.Background(),", "lease_wait_live:update_pgstop_linux.go:(updateStore).readUpdatePostgresStopState"},
		{"update_target_stop_hold_detached", "update_pgstop_linux.go", "!sameUpdatePGDir(data, dataPath) || !updateProcessHolds(ctx, s)", "!sameUpdatePGDir(data, dataPath) || !updateProcessHolds(context.Background(), s)", "lease_wait_live:update_pgstop_linux.go:(updateStore).readUpdatePostgresStopState"},
		{"update_target_ticket_detached", "update_ticket_linux.go", "s.withUpdateTargetPostgres(ctx, intent", "s.withUpdateTargetPostgres(context.Background(), intent", "lease_wait_live:update_ticket_linux.go:(updateStore).proveUpdateTicketData"},
		{"update_target_digest_detached", "update_target_linux.go", "checkpointContextReader{ctx: ctx, reader: f}", "checkpointContextReader{ctx: context.Background(), reader: f}", "lease_wait_scope:update_target_linux.go:withUpdateTargetPostgres:reader"},
		{"update_target_command_detached", "update_target_linux.go", "s.withCommandRead(ctx,", "s.withCommandRead(context.Background(),", "lease_wait_live:update_target_linux.go:(*updateCommandScope).useCommandTarget"},
		{"update_forward_pg_operation_detached", leaseWaitForwardPGFile, "s.withUpdateOperation(ctx, ", "s.withUpdateOperation(context.Background(), ", forwardPGEntryLive},
		{"update_forward_pg_progress_detached", leaseWaitForwardPGFile, "s.readUpdateTicketProgress(ctx, ", "s.readUpdateTicketProgress(context.Background(), ", forwardPGEntryLive},
		{"update_forward_pg_log_detached", leaseWaitForwardPGFile, "s.cell.readUpdateLog(ctx)", "s.cell.readUpdateLog(context.Background())", forwardPGEntryLive},
		{"update_forward_pg_target_detached", leaseWaitForwardPGFile, "s.readUpdateSQL(ctx, ", "s.readUpdateSQL(context.Background(), ", forwardPGEntryLive},
		{"update_forward_pg_attempts_detached", leaseWaitForwardPGFile, "attempts, err := s.readUpdateAttempts(ctx, ", "attempts, err := s.readUpdateAttempts(context.Background(), ", forwardPGEntryLive},
		{"update_forward_pg_direction_detached", leaseWaitForwardPGFile, "s.checkUpdatePGDeparture(ctx, ", "s.checkUpdatePGDeparture(context.Background(), ", forwardPGEntryLive},
		{"update_forward_pg_entry_detached", leaseWaitForwardPGFile, "err = s.withUpdateForwardPG(ctx, ", "err = s.withUpdateForwardPG(context.Background(), ", forwardPGRecoveryLive},
		{"update_forward_pg_final_detached", leaseWaitForwardPGFile, "s.readUpdateFinalSQL(ctx, ", "s.readUpdateFinalSQL(context.Background(), ", forwardPGRecoveryLive},
		{"update_forward_pg_password_detached", leaseWaitForwardPGFile, "s.readUpdateForwardPassword(ctx, ", "s.readUpdateForwardPassword(context.Background(), ", forwardPGRecoveryLive},
		{"update_forward_pg_recovery_detached", leaseWaitForwardPGFile, "s.recoverUpdatePostgres(ctx, ", "s.recoverUpdatePostgres(context.Background(), ", forwardPGRecoveryLive},
		{"update_forward_pg_reader_detached", leaseWaitForwardPGFile, leaseWaitForwardPGReader, strings.Replace(leaseWaitForwardPGReader, "ctx: ctx", "ctx: context.Background()", 1), "lease_wait_scope:" + leaseWaitForwardPGScope},
		{"update_forward_sql_entry_detached", leaseWaitForwardPGFile, "return s.withUpdateForwardPG(ctx, ", "return s.withUpdateForwardPG(context.Background(), ", forwardSQLLive},
		{"update_forward_sql_origin_detached", leaseWaitForwardPGFile, "s.updatePrivatePGLaunchedHere(ctx, ", "s.updatePrivatePGLaunchedHere(context.Background(), ", forwardSQLLive},
		{"update_forward_sql_attempts_detached", leaseWaitForwardPGFile, "current, err := s.readUpdateAttempts(ctx, ", "current, err := s.readUpdateAttempts(context.Background(), ", forwardSQLLive},
		{"update_forward_sql_login_detached", leaseWaitForwardPGFile, "err := s.removeUpdateProofRole(loginCtx, ", "_ = loginCtx\n\t\t\terr := s.removeUpdateProofRole(context.Background(), ", forwardSQLLive},
		{"update_forward_sql_record_detached", leaseWaitForwardPGFile, "_, err := s.recordUpdateSQL(recordCtx, ", "_ = recordCtx\n\t\t_, err := s.recordUpdateSQL(context.Background(), ", forwardSQLLive},
		{"update_forward_sql_origin_read_detached", updatePrivatePGOriginFile, "s.updatePrivatePGOrigin(ctx, ", "s.updatePrivatePGOrigin(context.Background(), ", "lease_wait_live:" + leaseWaitPrivatePGLaunchedHere},
		{"update_manifest_readback_detached", "update_manifest_linux.go", "readManifest(ctx, s.scope.Root)",
			"readManifest(context.Background(), s.scope.Root)", "lease_wait_live:update_manifest_linux.go:(updateStore).publishUpdateManifest"},
		{"update_reference_readback_detached", "update_reference.go", "got, err := s.updateLandingReference(ctx,",
			"got, err := s.updateLandingReference(context.Background(),", "lease_wait_live:update_reference.go:(updateStore).publishUpdateReference"},
		{"update_reference_history_detached", "update_reference.go", "log, err := s.cell.readUpdateLog(ctx)",
			"log, err := s.cell.readUpdateLog(context.Background())", "lease_wait_live:update_reference.go:(updateStore).currentUpdateReference"},
		{"update_reference_inventory_detached", "update_reference.go", "view, err := s.readUpdateReapInventory(ctx)",
			"view, err := s.readUpdateReapInventory(context.Background())", "lease_wait_live:update_reference.go:(updateStore).currentUpdateReference"},
		{"update_reference_virgin_hold_detached", "update_reference.go",
			"view, err := s.readUpdateReapInventory(ctx)\n\t\tif err == errUpdateStoreScope || !s.checkReadUpdateStore(ctx)",
			"view, err := s.readUpdateReapInventory(ctx)\n\t\tif err == errUpdateStoreScope || !s.checkReadUpdateStore(context.Background())", "lease_wait_live:update_reference.go:(updateStore).currentUpdateReference"},
		{"endpoint_cleanup_attached", "service_control.go", "c.removeServiceControlEndpoint(context.WithoutCancel(ctx))", "c.removeServiceControlEndpoint(ctx)", "lease_wait_live:service_control.go:(*Cell).serveServiceControlForPlatform"},
		{"wait_any_error", "files_other.go", "!errors.Is(err, syscall.EWOULDBLOCK)", "false", "lease_wait_body"},
		{"wait_no_lstat", "files_other.go", "info, statErr := lstat(path); statErr != nil || !info.Mode().IsRegular() || ", "", "lease_wait_body"},
		{"wait_blocking_retry", "files_other.go", "result, err := open()", "result, err := open(); _, _ = os.Open(path)", "lease_wait_body"},
		{"wait_ceiling", "files_other.go", "60 * time.Second", "600 * time.Second", "lease_wait_values"},
		{"reader_direct", "files_other.go", waited(reader), "return " + reader, "lease_wait_caller:files_other.go:openPrivateReader"},
		{"writer_direct", "files_other.go", waited(writer), "return " + writer, "lease_wait_caller:files_other.go:openPrivateWriter"},
		{"checkpoint_direct", "checkpoint_unix.go", "waitOutLease(ctx, name, root.Lstat, func() (*os.File, error) { return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0) })",
			"root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)", "lease_wait_caller:checkpoint_unix.go:openCheckpointSource"},
		{"checkpoint_other_lstat", "checkpoint_unix.go", "waitOutLease(ctx, name, root.Lstat,", "waitOutLease(ctx, name, os.Lstat,", "lease_wait_caller:checkpoint_unix.go:openCheckpointSource"},
		{"lock_direct", "lock_unix.go", "waitOutLease(ctx, path, os.Lstat, func() (int, error) { return syscall.Open(path, flags, 0o600) })", "syscall.Open(path, flags, 0o600)",
			"lease_wait_caller:lock_unix.go:openLockFile"},
		{"copy_wait_context", "drill_copy_linux.go", "waitOutLease(ctx, last,", "waitOutLease(context.Background(), last,", "lease_wait_caller:" + leaseWaitDrillCopySite},
		{"copy_wait_stat", "drill_copy_linux.go", "return anchor.Stat()", "return os.Lstat(last)", "lease_wait_caller:" + leaseWaitDrillCopySite},
		{"copy_wait_operation_check", "drill_copy_linux.go", leaseWaitDrillCopyOpen, strings.Replace(leaseWaitDrillCopyOpen, "\t\t\tif err := ctx.Err(); err != nil {\n\t\t\t\treturn -1, err\n\t\t\t}\n", "", 1), "lease_wait_caller:" + leaseWaitDrillCopySite},
		{"tree_open_direct", "checkpoint_tree_unix.go", tree, "\t_ = ctx\n\treturn privateBeneathOpen(t.recovery, t.name(name), t.want, label)", "lease_wait_caller:checkpoint_tree_unix.go:open"},
		{"new_never_waiting_open", "files.go", "func regularFile(", "func readLeased(path string) (*os.File, error) { return os.OpenFile(path, syscall.O_NONBLOCK, 0) }\nfunc regularFile(",
			"lease_wait_caller:files.go:readLeased"},
		{"windows_wait", "files_windows.go", "\treturn openPrivateFile(path, os.O_RDONLY, 0)\n",
			"\treturn waitOutLease(context.Background(), path, os.Lstat, func() (*os.File, error) { return openPrivateFile(path, os.O_RDONLY, 0) })\n", "lease_wait_windows"},
		{"values_assigned", "files.go", "func regularFile(", "func leaseLonger() { leaseWait.ceiling *= 10 }\nfunc regularFile(", "lease_wait_values"},
		{"parse_error", "files_other.go", "func waitOutLease[T any](", "func waitOutLease[T any]((", "parse:files_other.go"},
		{"wait_not_gated", "files_other.go", `runtime.GOOS != "linux" || `, "", "lease_wait_body"},
		{"wait_gate_inverted", "files_other.go", `runtime.GOOS != "linux"`, `runtime.GOOS == "linux"`, "lease_wait_body"},
		{"lock_flags_blocking", "lock_unix.go", "syscall.O_NOFOLLOW | syscall.O_NONBLOCK\n", "syscall.O_NOFOLLOW\n", "lease_wait_lock"},
		{"lock_flags_cleared", "lock_unix.go", "syscall.Open(path, flags, 0o600)", "syscall.Open(path, lockFlagsOnce(&flags), 0o600)", "lease_wait_lock"},
		{"lock_local_shadow", "lock_unix.go", "\tfd, err := waitOutLease(", "\twaitOutLease := func(_ string, _ func(string) (os.FileInfo, error), open func() (int, error)) (int, error) { return open() }\n\tfd, err := waitOutLease(", "lease_wait_shadow:lock_unix.go"},
		{"lock_probe_helper", "lock_unix.go", "func unlockFile(", "func lockProbe(path string) {\n\tif fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0); err == nil {\n\t\t_ = syscall.Close(fd)\n\t}\n}\n\nfunc unlockFile(", "lease_wait_caller:lock_unix.go:lockProbe"},
		{"plain_open_changed", "files_other.go", "return os.OpenFile(path, flags, mode)", "return os.OpenFile(path, flags|syscall.O_NONBLOCK, mode)", "lease_wait_caller:files_other.go:openPrivateFile"},
		// LC-LEASE-2C2: the detach, the released placeholder and the lockless cut.
		{"detach_dropped", "checkpoint.go", checkpoint + "\tctx = leaseWaitDetached(ctx)\n", checkpoint, "lease_wait_detached"},
		{"detach_elsewhere", "lifecycle.go", start, start + "\tctx = leaseWaitDetached(ctx)\n", "lease_wait_detached"},
		{"released_placeholder", "checkpoint.go", source + "ctx)\n\tif err != nil {\n\t\treturn fail(", source + "context.Background())\n\tif err != nil {\n\t\treturn fail(", "lease_wait_detached"},
		{"released_placeholder_site", "checkpoint.go", source + "ctx)\n\tif err != nil {\n\t\treturn fail(", source + "context.Background())\n\tif err != nil {\n\t\treturn fail(",
			"lease_wait_placeholder:checkpoint.go:(*Cell).copyCheckpoint"},
		{"wait_ignores_detach", "files_other.go", "\t\tcase <-leaseWaitDone(ctx):\n", "\t\tcase <-ctx.Done():\n", "lease_wait_body"},
		{"refuse_cut_deferred", "checkpoint.go", "\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn err\n\t} else if err != nil {\n", "\tif err != nil {\n", "lease_wait_cut:checkpoint.go"},
		// LC-LEASE-2C2-F1: the independent review's survivors behind G1, G2 and G5, each by its own text.
		{"inspect_context_reassigned", "lifecycle.go", journal, "\tctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)\n\tdefer cancel()\n" + journal, "lease_wait_reassigned:lifecycle.go:(*Cell).Inspect"},
		{"witness_context_reassigned", "checkpoint.go", witness, "\tctx, sourceCancel := context.WithTimeout(context.Background(), c.cfg.Timeout)\n\tdefer sourceCancel()\n" + witness,
			"lease_wait_reassigned:checkpoint.go:(*Cell).witnessCheckpoint"},
		{"removal_context_reassigned", "lifecycle.go", removal, removal + "\tctx = context.WithoutCancel(ctx)\n", "lease_wait_reassigned:lifecycle.go:(*Cell).finishRemoval"},
		{"live_call_added", "lifecycle.go", begin, "\tif _, err := c.readJournal(ctx); err != nil {\n\t\treturn err\n\t}\n" + begin, "lease_wait_live:lifecycle.go:(*Cell).Start"},
		{"live_closure_added", "lifecycle.go", begin, "\tprobe := func() error { _, err := c.readJournal(ctx); return err }\n\tif err := probe(); err != nil {\n\t\treturn err\n\t}\n" + begin,
			"lease_wait_live:lifecycle.go:(*Cell).Start"},
		{"live_status_added", "lifecycle.go", inspect, inspect + "\t_, _ = c.postmaster(ctx)\n", "lease_wait_live:lifecycle.go:(*Cell).Status"},
		{"placeholder_spoofed", "lifecycle.go", begin + "\t\treturn err\n\t}\n", "\tif err := func() error {\n\t\tcontext := struct{ Background func() context.Context }{func() context.Context { return ctx }}\n" +
			"\t\treturn c.begin(context.Background(), \"start\")\n\t}(); err != nil {\n\t\treturn err\n\t}\n", "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"released_live_added", "lifecycle.go", "\treturn c.finish(context.Background(), m, \"start\")\n}\n", "\t_, _ = c.Inspect(ctx)\n\treturn c.finish(context.Background(), m, \"start\")\n}\n",
			"lease_wait_released:lifecycle.go:(*Cell).Start"},
		{"value_in_field", "lifecycle.go", begin, "\treader := struct{ read func(context.Context, ...*journalUpdateEvidence) (journalProgress, error) }{c.readJournal}\n\tif _, err := reader.read(context.Background()); err != nil {\n\t\treturn err\n\t}\n" + begin,
			"lease_wait_value:lifecycle.go:(*Cell).Start"},
		{"interface_method_call", "lifecycle.go", begin, "\tif _, err := (interface {\n\t\treadJournal(context.Context, ...*journalUpdateEvidence) (journalProgress, error)\n\t})(c).readJournal(context.Background()); err != nil {\n\t\treturn err\n\t}\n" + begin,
			"lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"function_value", "lifecycle.go", begin, "\tread := c.readJournal\n\tif _, err := read(context.Background()); err != nil {\n\t\treturn err\n\t}\n" + begin, "lease_wait_value:lifecycle.go:(*Cell).Start"},
		{"released_placeholder_caller", "lifecycle.go", inspect, "\tinspection, err := c.Inspect(context.Background())\n", "lease_wait_released:lifecycle.go:(*Cell).Status"},
		{"released_callee_added", "lifecycle.go", begin, "\tif _, err := c.Inspect(context.Background()); err != nil {\n\t\treturn err\n\t}\n" + begin, "lease_wait_released:lifecycle.go:(*Cell).Start"},
		// LC-LEASE-2D: the readers' cuts, the released ops.open and the seam's context; the seam by its variable,
		// called with a placeholder or its own context and used as a value, and its literal's context reassigned.
		{"credential_cut_refused", "installer_principal_credentials.go", "\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn \"\", cut\n\t} else if err != nil {\n", "\tif err != nil {\n",
			"lease_wait_cut:installer_principal_credentials.go"},
		{"reinstall_cut_unsupported", "reinstall.go", "\tif cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {\n\t\treturn cut\n\t} else if err != nil {\n", "\tif err != nil {\n", "lease_wait_cut:reinstall.go"},
		{"released_ops_placeholder", "checkpoint.go", ops, strings.Replace(ops, "(ctx,", "(context.Background(),", 1), "lease_wait_detached"},
		{"copy_writer_context", drillTransferFile, "writer, err := drillCopyOpenRetry(ctx, s.clone,", "writer, err := drillCopyOpenRetry(context.Background(), s.clone,", "lease_wait_live:drill_copy.go:(*drillCopyState).copyFile"},
		{"copy_record_context", drillCopyRecordFile, "published, reopenErr := drillCopyOpen(ctx, s.drill,", "published, reopenErr := drillCopyOpen(context.Background(), s.drill,", "lease_wait_live:drill_copy_record.go:(*Cell).publishDrillCopyRecord"},
		{"copy_held_reader_context", drillAdmissionFile, "checkpointVerifyRead(ctx, budget, ops, name, consume)", "checkpointVerifyRead(context.Background(), budget, ops, name, consume)", "lease_wait_live:drill_copy_admission.go:drillCopyNamedReader"},
		{"process_opener_outside", "lifecycle.go", "func (c *Cell) begin(", "func (c *Cell) drillProcessOutsideCall() {\n\t_, _ = c.admitDrillProcess(nil, nil, drillStartEvidence{})\n}\n\nfunc (c *Cell) begin(",
			"lease_wait_placeholder:lifecycle.go:(*Cell).drillProcessOutsideCall"},
		{"released_ops_placeholder_site", "checkpoint.go", ops, strings.Replace(ops, "(ctx,", "(context.Background(),", 1), "lease_wait_placeholder:checkpoint.go:(*Cell).checkpointOps"},
		{"seam_context_dropped", "installer_principal_credentials.go", "\treturn openPrivateReader(ctx, path)\n}\n", "\treturn openPrivateReader(context.Background(), path)\n}\n",
			"lease_wait_placeholder:installer_principal_credentials.go:openPrincipalCredentialFile"},
		{"seam_placeholder_added", "lifecycle.go", begin, "\tif f, err := openPrincipalCredentialFile(context.Background(), c.cfg.Root, os.O_RDONLY, 0); err == nil {\n\t\t_ = f.Close()\n\t}\n" + begin,
			"lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"seam_live_added", "lifecycle.go", begin, "\tif f, err := openPrincipalCredentialFile(ctx, c.cfg.Root, os.O_RDONLY, 0); err == nil {\n\t\t_ = f.Close()\n\t}\n" + begin,
			"lease_wait_live:lifecycle.go:(*Cell).Start"},
		{"reconcile_value_swapped", "service_supervisor.go", "repair: c.Repair, health: c.ServiceHealth,\n\t\treconcile: c.reconcileServiceBoot,",
			"repair: c.reconcileServiceBoot, health: c.ServiceHealth,\n\t\treconcile: c.Repair,", "lease_wait_value:service_supervisor.go:newSupervisor"},
		{"seam_value", "lifecycle.go", begin, "\topen := openPrincipalCredentialFile\n\tif f, err := open(context.Background(), c.cfg.Root, os.O_RDONLY, 0); err == nil {\n\t\t_ = f.Close()\n\t}\n" + begin,
			"lease_wait_value:lifecycle.go:(*Cell).Start"},
		{"seam_context_reassigned", "installer_principal_credentials.go", "\treturn openPrivateReader(ctx, path)\n}\n", "\tctx = context.WithoutCancel(ctx)\n\treturn openPrivateReader(ctx, path)\n}\n",
			"lease_wait_reassigned:installer_principal_credentials.go:openPrincipalCredentialFile"},
		// LC-LEASE-2E2-F1 (N9): every remover hands the removal drain its own context.
		{"drain_systemd_detached", "service_systemd_adapter.go", "cell.exitServiceHostForRemoval(ctx)", "cell.exitServiceHostForRemoval(context.Background())", "lease_wait_placeholder:service_systemd_adapter.go:(*systemdUserAdapter).Remove"},
		{"drain_launchd_detached", "service_launchd.go", "cell.exitServiceHostForRemoval(ctx)", "cell.exitServiceHostForRemoval(context.WithoutCancel(ctx))", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).Remove"},
		{"drain_task_detached", "service_windows_task.go", "cell.exitServiceHostForRemoval(ctx)", "cell.exitServiceHostForRemoval(context.Background())", "lease_wait_placeholder:service_windows_task.go:(*windowsLogonTaskAdapter).Remove"},
		{"drain_remove_detached", "lifecycle.go", "c.exitServiceHostForRemoval(ctx)", "c.exitServiceHostForRemoval(context.WithoutCancel(ctx))", "lease_wait_placeholder:lifecycle.go:(*Cell).Remove"},
		// LC-LEASE-2E5: launchd's plist reads, and the cleanup that reads it again, take the operation's own context.
		{"plist_open_detached", "service_launchd.go", "openPlainReader(ctx, path)", "openPlainReader(context.Background(), path)", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).ownedPlist"},
		{"plist_inspect_detached", "service_launchd.go", "file, err := a.ownedPlist(ctx, d, want)", "file, err := a.ownedPlist(context.Background(), d, want)", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).Inspect"},
		{"plist_identity_detached", "service_launchd.go", "current, err := a.ownedPlist(ctx, d, want)", "current, err := a.ownedPlist(context.Background(), d, want)", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).Apply"},
		{"plist_remove_detached", "service_launchd.go", "a.ownedPlist(ctx, d, want)\n\tif cut", "a.ownedPlist(context.Background(), d, want)\n\tif cut", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).Remove"},
		{"plist_cleanup_detached", "service_launchd.go", "a.cleanupPartial(ctx, d, created)", "a.cleanupPartial(context.Background(), d, created)", "lease_wait_placeholder:service_launchd.go:(*launchdAgentAdapter).Apply"},
		// LC-LEASE-2E3-F1 (m2): the review's R17 and R18, and the step's context swapped for Start's own.
		{"account_credential_detached", "lifecycle.go", "c.prepareSelectedHealthCredential(ctx, m)", "c.prepareSelectedHealthCredential(context.Background(), m)", "lease_wait_placeholder:lifecycle.go:(*Cell).verifyStartAccount"},
		{"account_step_detached", "lifecycle.go", "return ops.account(ctx, m)", "return ops.account(context.Background(), m)", "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"account_step_outer", "lifecycle.go", "func(ctx context.Context) error { return ops.account(ctx, m) }", "func(context.Context) error { return ops.account(ctx, m) }", "lease_wait_live:lifecycle.go:(*Cell).Start"},
		{"account_value_wrapped", "lifecycle.go", "account: c.verifyStartAccount,", "account: func(_ context.Context, m *Manifest) error { return c.verifyStartAccount(context.Background(), m) },",
			"lease_wait_value:lifecycle.go:(*Cell).principalStartOperations"},
		// LC-LEASE-2E4: Run's record load, its reads and the step's two refreshes each keep the operation's own context.
		{"load_call_detached", "service_supervisor.go", "s.load(ctx, d)", "s.load(context.Background(), d)", "lease_wait_placeholder:service_supervisor.go:(*Cell).Run"},
		{"load_record_detached", "service_supervisor.go", "readJSON(ctx, s.cell.path(\"service\", \"supervisor.json\")", "readJSON(context.Background(), s.cell.path(\"service\", \"supervisor.json\")", "lease_wait_placeholder:service_supervisor.go:(*supervisor).load"},
		{"load_snapshot_detached", "service_supervisor.go", "if err := s.rememberProcesses(ctx, d);", "if err := s.rememberProcesses(context.Background(), d);", "lease_wait_placeholder:service_supervisor.go:(*supervisor).load"},
		{"remember_component_detached", "service_supervisor.go", "readJSON(ctx, s.cell.path(\"run\", component+\".json\")", "readJSON(context.Background(), s.cell.path(\"run\", component+\".json\")", "lease_wait_placeholder:service_supervisor.go:(*supervisor).rememberProcesses"},
		{"remember_host_detached", "service_supervisor.go", "readJSON(ctx, s.cell.path(\"service\", \"lease.json\")", "readJSON(context.Background(), s.cell.path(\"service\", \"lease.json\")", "lease_wait_placeholder:service_supervisor.go:(*supervisor).rememberProcesses"},
		{"refresh_busy_detached", "service_supervisor.go", "_ = s.rememberProcesses(ctx, d) }()\n\t\t\treturn s.busy()", "_ = s.rememberProcesses(context.Background(), d) }()\n\t\t\treturn s.busy()", "lease_wait_placeholder:service_supervisor.go:(*supervisor).step"},
		{"refresh_step_detached", "service_supervisor.go", "snapshot.\n\tdefer func() { _ = s.rememberProcesses(ctx, d) }()", "snapshot.\n\tdefer func() { _ = s.rememberProcesses(context.Background(), d) }()", "lease_wait_placeholder:service_supervisor.go:(*supervisor).step"},
		// LC-LEASE-2E6: each binding after a child started takes the operation's own context.
		{"boot_live_detached", "lifecycle.go", `return c.bindServiceProcessBoot(bindOperation(ctx), "postgres")`, `return c.bindServiceProcessBoot(context.Background(), "postgres")`, "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"boot_live_nested", "lifecycle.go", `return c.bindServiceProcessBoot(bindOperation(ctx), "postgres")`, `return func(ctx context.Context) error { return c.bindServiceProcessBoot(bindOperation(ctx), "postgres") }(context.Background())`,
			"lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"boot_launch_detached", "commands.go", "c.bindServiceProcessBoot(bindOperation(ctx), component)", "c.bindServiceProcessBoot(context.Background(), component)", "lease_wait_placeholder:commands.go:(*Cell).startChildPrepared"},
		{"boot_retained_detached", "reinstall.go", `c.bindServiceProcessBoot(bindOperation(ctx), "postgres")`, `c.bindServiceProcessBoot(bindOperation(context.WithoutCancel(ctx)), "postgres")`, "lease_wait_placeholder:reinstall.go:(*Cell).startRetainedPostgres"},
		// LC-LEASE-2E6-F1: the helper detached at a site, the stage's or the account step's formal reassigned or exposed
		// (m1: WA, WF), the helper returning the step's context or a detached one, a step loop that does not carry.
		{"boot_live_helper_detached", "lifecycle.go", `bindOperation(ctx), "postgres"`, `bindOperation(context.Background()), "postgres"`, "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"boot_launch_helper_detached", "commands.go", "bindOperation(ctx), component", "bindOperation(context.Background()), component", "lease_wait_placeholder:commands.go:(*Cell).startChildPrepared"},
		{"boot_live_reassigned", "lifecycle.go", "\t\t\t\treturn c.bindServiceProcessBoot(", "\t\t\t\tctx = context.Background()\n\t\t\t\treturn c.bindServiceProcessBoot(", "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"boot_live_exposed", "lifecycle.go", "\t\t\t\treturn c.bindServiceProcessBoot(", "\t\t\t\tp := &ctx\n\t\t\t\t*p = context.Background()\n\t\t\t\treturn c.bindServiceProcessBoot(", "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"account_reassigned", "lifecycle.go", "error { return ops.account(ctx, m) }", "error { ctx = context.Background(); return ops.account(ctx, m) }", "lease_wait_placeholder:lifecycle.go:(*Cell).Start"},
		{"helper_returns_step", "service_boot.go", "if operation, ok := ctx.Value(bindOperationKey{}).(context.Context); ok {\n\t\treturn operation\n", "if _, ok := ctx.Value(bindOperationKey{}).(context.Context); ok {\n\t\treturn ctx\n", "lease_wait_carry"},
		{"helper_returns_background", "service_boot.go", "ok {\n\t\treturn operation\n", "ok && operation != nil {\n\t\treturn context.Background()\n", "lease_wait_carry"},
		{"carry_dropped_start", "lifecycle.go", "\t\t\tstepCtx = withBindOperation(stepCtx, ctx)\n", "", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_dropped_reinstall", "reinstall.go", "\t\t\tstepCtx = withBindOperation(stepCtx, ctx)\n", "", "lease_wait_carry:reinstall.go:(*Cell).reinstallLocked"},
		{"carry_shadowed", "lifecycle.go", "\t\t\tstepCtx, cancel := context.WithTimeout(ctx, timeout)\n", "\t\t\tctx := context.WithoutCancel(ctx)\n\t\t\tstepCtx, cancel := context.WithTimeout(ctx, timeout)\n", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		// LC-LEASE-2E7: startServicePostgres's binding reads the carried operation (its plain parameter, a detached
		// context or a detached helper each fail), and each step loop hands step.run the carried variable itself (n4: WT, WU).
		{"boot_postgres_plain", "service_boot.go", `c.bindServiceProcessBoot(bindOperation(ctx), "postgres")`, `c.bindServiceProcessBoot(ctx, "postgres")`, "lease_wait_carry:service_boot.go:(*Cell).startServicePostgres"},
		{"boot_postgres_detached", "service_boot.go", `c.bindServiceProcessBoot(bindOperation(ctx), "postgres")`, `c.bindServiceProcessBoot(context.Background(), "postgres")`, "lease_wait_placeholder:service_boot.go:(*Cell).startServicePostgres"},
		{"boot_postgres_helper_detached", "service_boot.go", `bindOperation(ctx), "postgres"`, `bindOperation(context.WithoutCancel(ctx)), "postgres"`, "lease_wait_placeholder:service_boot.go:(*Cell).startServicePostgres"},
		{"copy_sequence_step_context", drillSequenceFile, drillSequenceOwner, strings.Replace(drillSequenceOwner, "bindOperation(ctx)", "ctx", 1),
			"lease_wait_carry:" + drillSequenceFile + ":(*Cell).reserveAndCopyDrillLocked"},
		{"copy_sequence_background", drillSequenceFile, drillSequenceOwner, strings.Replace(drillSequenceOwner, "bindOperation(ctx)", "context.Background()", 1),
			"lease_wait_placeholder:" + drillSequenceFile + ":(*Cell).reserveAndCopyDrillLocked"},
		{"carry_overwritten_start", "lifecycle.go", carry, carry + overwrite, "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_overwritten_reinstall", "reinstall.go", carry, carry + overwrite, "lease_wait_carry:reinstall.go:(*Cell).reinstallLocked"},
		{"carry_aliased_start", "lifecycle.go", startRun, startAlias, "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_aliased_reinstall", "reinstall.go", reinstallRun, reinstallAlias, "lease_wait_carry:reinstall.go:(*Cell).reinstallLocked"},
		// LC-LEASE-2E7-F1: the carry after the call, a method value, go and defer (m1); the address, two runs and a range
		// (m2); the helper outside a binding, called or as a value (n5).
		{"carry_after_call_start", "lifecycle.go", startRun, moved, "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_after_call_reinstall", "reinstall.go", "\t\t\tdefer cancel()\n" + carry + "\t\t\trunErr := step.run(stepCtx)\n", "\t\t\trunErr := step.run(stepCtx)\n\t\t\tdefer cancel()\n" + carry,
			"lease_wait_carry:reinstall.go:(*Cell).reinstallLocked"},
		{"carry_method_value_start", "lifecycle.go", startRun, method, "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_method_value_only_start", "lifecycle.go", "return step.run(stepCtx)", "run := step.run\n\t\t\treturn run(stepCtx)", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_go_start", "lifecycle.go", "return step.run(stepCtx)", "go step.run(stepCtx)\n\t\t\treturn nil", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_defer_start", "lifecycle.go", "return step.run(stepCtx)", "defer step.run(stepCtx)\n\t\t\treturn nil", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_address_start", "lifecycle.go", carry, carry + "\t\t\tp := &stepCtx\n\t\t\t*p = ctx\n", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_two_runs_start", "lifecycle.go", "return step.run(stepCtx)", "if err := step.run(stepCtx); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\treturn step.run(stepCtx)",
			"lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_range_start", "lifecycle.go", carry, carry + "\t\t\tfor _, stepCtx = range []context.Context{ctx} {\n\t\t\t}\n", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"carry_nested_literal_start", "lifecycle.go", "return step.run(stepCtx)", "go func() { _ = step.run(stepCtx) }()\n\t\t\treturn nil", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"helper_outside_stage", "lifecycle.go", "return ops.postgres(ctx, m)", "return ops.postgres(bindOperation(ctx), m)", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
		{"helper_outside_postgres", "service_boot.go", "c.startPostgres(ctx, m)", "c.startPostgres(bindOperation(ctx), m)", "lease_wait_carry:service_boot.go:(*Cell).startServicePostgres"},
		{"helper_value_stage", "lifecycle.go", "\t\t\treturn ops.postgres(ctx, m)\n", "\t\t\tread := bindOperation\n\t\t\treturn ops.postgres(read(ctx), m)\n", "lease_wait_carry:lifecycle.go:(*Cell).Start"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(sources[row.file], row.before) != 1 {
				t.Fatal("lease wait contract mutation anchor is not unique")
			}
			mutated := maps.Clone(sources)
			mutated[row.file] = strings.Replace(sources[row.file], row.before, row.after, 1)
			leaseWaitPair(mutated, ended, func(failures []string) {
				if !slices.Contains(failures, row.want) {
					t.Fatalf("lease wait source contract reported keys %v without the row key %s", failures, row.want)
				}
				if row.name == "update_sql_ordinary_uses_history_selector" && !slices.Equal(failures, []string{row.want}) {
					t.Fatalf("SQL history selector reported keys %v, want only %s", failures, row.want)
				}
				if row.name == "pg_departure_reassigned_again" || row.name == "command_prefix_detached" || row.name == "command_copy_measure_detached" || row.name == "update_switch_plan_detached" ||
					row.name == "command_swept_measure_detached" || row.name == "command_finish_copy_detached" || row.name == "command_cold_source_detached" || row.name == "command_migration_copy_detached" || row.name == "command_candidate_start_detached" ||
					strings.HasPrefix(row.name, "update_source_admission_") || strings.HasPrefix(row.name, "update_command_cold_") || row.name == "update_admission_reap_detached" || row.name == "update_command_abort_step_detached" ||
					strings.HasPrefix(row.name, "update_status_") ||
					strings.HasPrefix(row.name, "update_candidate_switch_") ||
					strings.HasPrefix(row.name, "update_settle_") || strings.HasPrefix(row.name, "update_forward_step_") || strings.HasPrefix(row.name, "update_forward_room_") || strings.HasPrefix(row.name, "update_command_selection_") || strings.HasPrefix(row.name, "update_fresh_") || strings.HasPrefix(row.name, "update_witness_") ||
					strings.HasPrefix(row.name, "update_temporary_") || strings.HasPrefix(row.name, "update_recovery_") ||
					strings.HasPrefix(row.name, "update_attempt_") || strings.HasPrefix(row.name, "update_ticket_") ||
					strings.HasPrefix(row.name, "update_forward_pg_") || row.name == "update_remainder_socket_detached" || strings.HasPrefix(row.name, "update_forward_sql_") ||
					strings.HasPrefix(row.name, "update_migration_") || row.name == "update_process_observe_detached" ||
					strings.HasPrefix(row.name, "update_land_step_") || strings.HasPrefix(row.name, "update_target_") ||
					row.name == "update_sql_history_read_detached" || strings.HasPrefix(row.name, "budget_") && row.name != "budget_private_tree_detached" {
					want := []string{row.want}
					if site, live := strings.CutPrefix(row.want, "lease_wait_live:"); live {
						want = append(want, "lease_wait_placeholder:"+site)
					}
					if row.name == "budget_reserve_read_detached" {
						want = append(want, "lease_wait_update_context:"+leaseWaitBudgetRoom)
					}
					if row.name == "update_forward_step_commit_detached" {
						want = append(want, "lease_wait_update_context:"+leaseWaitForwardSite+"appendCommandSwitchCommit")
					}
					if !slices.Equal(failures, want) {
						t.Fatalf("reversed context boundary reported keys %v, want %v", failures, want)
					}
				}
			})
		})
	}
	// P4 by type, on every platform: as darwin builds it the gate is the constant
	// true, so the first open's result returns; as linux builds it, false.
	var gates sourceParses
	defer gates.close()
	for goos, first := range map[string]bool{"darwin": true, "linux": false} {
		t.Run("gate_"+goos, func(t *testing.T) {
			if got, ok := leaseWaitGate(&gates, goos, sources["files_other.go"]+leaseWaitCutStub); !ok || got != first {
				t.Fatal("waitOutLease does not return its first result exactly where the target is not Linux")
			}
		})
	}
}

// leaseHolderRules are readers6_linux_test.go's holder as gofmt prints it, comments aside
// (FLAKE-64): take hands hold the kind, the opener's first pause and the time the lease was taken; a
// retaking holder polls by nanosleep about every first/50 with a 1 µs timer slack on a thread locked
// for good, and lets go only within first/2 of last seeing its lease unbroken, then takes it again by
// raw fcntl calls, a refused re-take retried for at most first/4.
var leaseHolderRules = map[string]string{"take": "\tgo l.hold(f, l.retake, leaseWait.first, time.Now())\n", "hold": `func (l *writerLease) hold(f *os.File, retaking bool, first time.Duration, fresh time.Time) {
	defer l.holders.Done()
	nap, lost := func() { time.Sleep(100 * time.Microsecond) }, false
	if retaking {
		runtime.LockOSThread()
		_ = unix.Prctl(unix.PR_SET_TIMERSLACK, uintptr(time.Microsecond), 0, 0, 0)
		pause := unix.NsecToTimespec(int64(first / 50))
		nap = func() { _ = unix.Nanosleep(&pause, nil) }
	}
	for open := true; open; l.mu.Unlock() {
		nap()
		l.mu.Lock()
		polled := time.Now()
		if held, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0); l.file == f && err == nil && held != l.lease {
			l.saw = true
			if l.letGo {
				_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
			}
			if l.retake {
				fresh, lost = l.retaken(f.Fd(), fresh, lost, first)
			}
		} else if err == nil {
			fresh = polled
		}
		open = l.file == f
	}
}`, "retaken": `func (l *writerLease) retaken(fd uintptr, fresh time.Time, lost bool, first time.Duration) (time.Time, bool) {
	if !lost && time.Since(fresh) > first/2 {
		return fresh, false
	}
	_, _, _ = unix.RawSyscall(unix.SYS_FCNTL, fd, unix.F_SETLEASE, unix.F_UNLCK)
	_, _, errno := unix.RawSyscall(unix.SYS_FCNTL, fd, unix.F_SETLEASE, uintptr(l.lease))
	for end := time.Now().Add(first / 4); errno == unix.EAGAIN && time.Now().Before(end); {
		_, _, errno = unix.RawSyscall(unix.SYS_FCNTL, fd, unix.F_SETLEASE, uintptr(l.lease))
	}
	return time.Now(), errno != 0
}`}

// leaseHolderOld is the holder before FLAKE-64 from take's go statement to do: its time.Sleep lasted
// about the opener's first pause, and it let go and took the lease again through the scheduler.
const leaseHolderOld = `go l.hold(f)
	} else {
		_ = f.Close()
	}
}

func (l *writerLease) hold(f *os.File) {
	for open := true; open; l.mu.Unlock() {
		time.Sleep(100 * time.Microsecond)
		l.mu.Lock()
		if held, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0); l.file == f && err == nil && held != l.lease {
			l.saw = true
			if l.letGo || l.retake {
				_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
			}
			if l.retake {
				_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, l.lease)
			}
		}
		open = l.file == f
	}
}

`

// leaseHolderContract returns the key of each holder rule source breaks.
func leaseHolderContract(parses *sourceParses, source string) (failures []string) {
	fset, printed := sourceFileSet, map[string]string{}
	file, err := parses.parse("readers6_linux_test.go", strings.ReplaceAll(source, "\r\n", "\n"), parser.SkipObjectResolution)
	if err != nil {
		return []string{"parse:readers6_linux_test.go"}
	}
	for _, decl := range file.Decls {
		if function, ok := decl.(*ast.FuncDecl); ok && function.Recv != nil {
			printed[function.Name.Name] = leaseWaitPrint(fset, function)
		}
	}
	for name, rule := range leaseHolderRules {
		if !strings.Contains(printed[name], rule) {
			failures = append(failures, "lease_holder:"+name)
		}
	}
	slices.Sort(failures)
	return failures
}

// The lease holder's rules (FLAKE-64), with LF and CRLF endings: the source keeps them, and each
// mutation, the old holder among them, reports its rule's key.
func TestLeaseHolderSourceContract(t *testing.T) {
	data, err := os.ReadFile("readers6_linux_test.go")
	source := strings.ReplaceAll(string(data), "\r\n", "\n")
	from, to := strings.Index(source, "go l.hold(f, l.retake"), strings.Index(source, "func (l *writerLease) do(")
	if err != nil || from < 0 || to < from {
		t.Fatal("cannot read the lease holder from its source")
	}
	retainSource("readers6_linux_test.go", source)
	once := func(before, after string) string {
		if strings.Count(source, before) != 1 {
			return ""
		}
		return strings.Replace(source, before, after, 1)
	}
	for _, row := range []struct{ name, mutated, want string }{
		{"result", source, ""},
		{"old_holder", once(source[from:to], leaseHolderOld), "lease_holder:hold"},
		{"old_poll", once("nap = func() { _ = unix.Nanosleep(&pause, nil) }", "nap = func() { _ = pause; time.Sleep(100 * time.Microsecond) }"), "lease_holder:hold"},
		{"scheduler_retake", once("_, _, _ = unix.RawSyscall(unix.SYS_FCNTL, fd, unix.F_SETLEASE, unix.F_UNLCK)", "_, _ = unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_UNLCK)"), "lease_holder:retaken"},
		{"retry_removed", once("errno == unix.EAGAIN && time.Now().Before(end)", "errno == unix.EAGAIN && end.IsZero()"), "lease_holder:retaken"},
		{"late_release", once("!lost && time.Since(fresh) > first/2", "false"), "lease_holder:retaken"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var parses sourceParses
			defer parses.close()
			for _, ending := range []string{"\n", "\r\n"} {
				failures := leaseHolderContract(&parses, strings.ReplaceAll(row.mutated, "\n", ending))
				if row.mutated == "" || row.want == "" && len(failures) != 0 || row.want != "" && !slices.Contains(failures, row.want) {
					t.Fatalf("lease holder source contract reported keys %v, the row wants %q", failures, row.want)
				}
			}
		})
	}
}
