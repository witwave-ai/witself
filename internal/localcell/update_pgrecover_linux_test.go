package localcell

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const updatePGNativeRecoveryAttempt = "attempt_eeeeeeeeeeeeeeee"

func TestUpdatePostgresNativeRecoverySignals(t *testing.T) {
	ran := false
	for _, row := range []struct {
		name   string
		signal unix.Signal
		state  updateExitState
	}{
		{"SIGKILL", unix.SIGKILL, updatePGStopDirty},
		{"SIGTERM", unix.SIGTERM, updatePGStopClean},
		{"SIGINT", unix.SIGINT, updatePGStopClean},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGProof})
			ran = true
			ctx, start := f.ctx, f.start
			target, digest := f.prepareDepartureHealth(t)
			f.selectDeparture(t, update.HandoffCommitted)

			// Interrupt the selected postmaster before it records its final.
			updateHoldCheck(t, unix.PidfdSendSignal(int(f.process.Handle.Fd()), row.signal, nil, 0))
			waitUpdateSQLNativeBackend(ctx, t, f.process.PID)
			f.reacquire(t)
			input := f.departureInput(t, digest)
			stopped, err := f.store.departUpdatePostgres(ctx, input, nil, nil)
			updateHoldCheck(t, err)
			if stopped.stopped.state != row.state || stopped.stopped.allGone == nil ||
				stopped.stopped.allGone.reason != updateExitCommit || !stopped.needsRecovery ||
				stopped.last.Intent.Attempt != target.Start.Attempt || stopped.final != (update.SQLEvidence{}) {
				t.Fatal("interrupted committed start did not retain its departure and prove recovery was needed")
			}

			recovery := start
			recovery.intent.Attempt = updatePGNativeRecoveryAttempt
			recovery.roles = []updatePGRole{updatePGBootstrap}
			process, inc, err := f.store.recoverUpdatePostgres(ctx, recovery, stopped.stopped.allGone)
			f.register(process)
			updateHoldCheck(t, err)
			input = f.departureInput(t, digest)
			if input.attempts.lastPG.Intent.Number != 2 || input.attempts.lastPG.Intent.Attempt != process.Attempt {
				t.Fatal("the live recovery start was not the second permitted PostgreSQL")
			}
			refused, err := f.store.departUpdatePostgres(ctx, input, &process, &inc)
			if err == nil || refused.stopped.state != updateExitNeedsFinalEvidence || refused.stopped.allGone != nil {
				t.Fatal("the recovery launcher could stop its living server without its own final")
			}
			assertUpdatePGNativeLiving(t, process)

			var final update.SQLEvidence
			if row.signal != unix.SIGINT {
				final = f.recordDepartureFinal(t, recovery, process, inc)
				if final.Start == target.Start || !final.Follows(target) || final.Reading.ProofOID != 0 {
					t.Fatal("recovery's final did not follow the exact committed target")
				}
			}
			retained, incarnation := &process, &inc
			if row.signal != unix.SIGKILL {
				f.reacquire(t)
				retained, incarnation = nil, nil
			}
			input = f.departureInput(t, digest)
			finished, err := f.store.departUpdatePostgres(ctx, input, retained, incarnation)
			updateHoldCheck(t, err)
			if finished.stopped.state != updatePGStopClean || finished.stopped.allGone == nil || finished.final != final ||
				finished.last.Intent.Attempt != process.Attempt || finished.needsRecovery != (row.signal == unix.SIGINT) {
				t.Fatal("clean departure of the numbered recovery lost its own final disposition")
			}
		})
	}
	if !ran {
		t.Skip("no native recovery signal row could run")
	}
}

func TestUpdatePostgresNativeHeldDeparture(t *testing.T) {
	ran := false
	t.Run("activating_then_durable_discard", func(t *testing.T) {
		f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGProof})
		ran = true
		_, digest := f.prepareDepartureHealth(t)
		f.selectDeparture(t, update.HandoffActivating)
		f.reacquire(t)
		input := f.departureInput(t, digest)
		refused, err := f.store.departUpdatePostgres(f.ctx, input, nil, nil)
		if err == nil || refused.restricted.restrictedGone || refused.stopped.allGone != nil {
			t.Fatal("the native activating image admitted an active departure")
		}
		assertUpdatePGNativeLiving(t, f.process)

		selection := f.selectDeparture(t, update.HandoffFaulted)
		input = f.departureInput(t, digest)
		key := input.subject.key
		decision := updateAbortDecision{
			Operation: key.operation, Generation: key.generation, Events: input.progress.progress.head.revision,
			Selected: f.plan.SourceGeneration, Revision: selection.Revision, Reason: updateAbortDiscardConsent,
		}
		updateHoldCheck(t, f.store.withUpdateOperation(f.ctx, key, func(parent *os.File, _ updatePreparation) error {
			return f.store.writeUpdateDisposalRecord(f.ctx, parent, updateAbortName, decision, func() bool { return true })
		}))
		finished, err := f.store.departUpdatePostgres(f.ctx, input, nil, nil)
		updateHoldCheck(t, err)
		if finished.stopped.allGone == nil || finished.stopped.allGone.reason != updateExitAbort || finished.needsRecovery {
			t.Fatal("durable discard did not prove complete native departure")
		}
	})

	for _, row := range []struct {
		name  string
		final bool
	}{{"inherited_original_with_final", true}, {"inherited_original_without_final", false}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGProof})
			ran = true
			_, digest := f.prepareDepartureHealth(t)
			f.selectDeparture(t, update.HandoffCommitted)
			var final update.SQLEvidence
			if row.final {
				final = f.recordDepartureFinal(t, f.start, f.process, f.inc)
			}
			f.reacquire(t)
			input := f.departureInput(t, digest)
			finished, err := f.store.departUpdatePostgres(f.ctx, input, nil, nil)
			updateHoldCheck(t, err)
			if finished.stopped.state != updatePGStopClean || finished.stopped.allGone == nil ||
				finished.stopped.allGone.reason != updateExitCommit || finished.final != final ||
				finished.last.Intent.Attempt != f.process.Attempt || finished.needsRecovery == row.final {
				t.Fatal("committed survivor did not preserve the original attempt and its final disposition")
			}
		})
	}
	if !ran {
		t.Skip("no native held departure row could run")
	}
}

func (f *updatePGNativeFixture) prepareDepartureHealth(t *testing.T) (update.SQLEvidence, string) {
	t.Helper()
	setupUpdateProofNativeSchema(t, *f)
	bootstrap := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
	defer func() { _ = bootstrap.Close(f.ctx) }()
	updateSQLNativeExec(f.ctx, t, bootstrap, updateSQLNativeCatalog)
	closeUpdateSQLNativeBootstrap(f.ctx, t, bootstrap)
	permit := func(which int) {
		want := updateAttemptFixtureExpected[which]
		intent := updatePermitFixtureIntent()
		intent.Attempt, intent.Role, intent.Scope = want.attempt, want.role, f.start.intent.Scope
		intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
		permitUpdateExitChild(t, f.store, intent, updateExitChild{pid: 701 + which, birth: updateExitOldBoot + ":11"})
	}
	fixed := func(number int) {
		kind, body := progressTestBody(uint64(number))
		f.appendProgress(t, number, kind, body)
	}
	permit(1)
	fixed(12)
	fixed(13)
	permit(2)
	permit(3)
	fixed(14)
	fixed(15)
	target, err := f.store.recordUpdateSQL(f.ctx, f.start, f.process, f.inc, false, nil)
	updateHoldCheck(t, err)
	waitUpdateSQLNativeBackend(f.ctx, t, target.Reading.Backend)
	raw, err := readUpdateStoreBytes(f.ctx, filepath.Join(f.progress.dir, updateSQLTargetName))
	updateHoldCheck(t, err)
	digest := update.Digest(raw)
	kind, body := updateTicketProgressBody(16, digest)
	f.appendProgress(t, 16, kind, body)
	return target, digest
}

func (f *updatePGNativeFixture) settledDepartureProgress(t *testing.T) (updateProgressObservation, updateLog) {
	t.Helper()
	log := updateLogObserve(t, f.store.cell)
	seen, settled, err := f.store.cell.settleUpdateProgress(f.ctx, f.store.hold, log, f.progress.events[0].subject, &f.store)
	updateHoldCheck(t, err)
	return seen, settled
}

func (f *updatePGNativeFixture) selectDeparture(t *testing.T, meaning update.HandoffMeaning) update.HandoffSelection {
	t.Helper()
	seen, _ := f.settledDepartureProgress(t)
	fixture := updateEvidenceFixture{updateProgressFixture: f.progress, plan: f.plan}
	image := fixture.selection(meaning, false, seen)
	if meaning == update.HandoffCommitted {
		// The test author supplies the handoff image and independent receipt;
		// the departure path only observes them.
		member, generation := f.plan.TargetMember, f.progress.preparation.Generation
		host := f.store.cell.path("payload", generation, member.Role, member.Path)
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(host), 0o700))
		updateHoldCheck(t, os.WriteFile(host, []byte(updatePGNativeHostImage), 0o700))
		var stat unix.Stat_t
		updateHoldCheck(t, unix.Stat(host, &stat))
		raw := &trust.ActivationReceipt{
			Version: 1, Generation: generation, Host: host,
			Identity:    trust.HostIdentity{Device: uint64(stat.Dev), Inode: stat.Ino, Size: stat.Size, Digest: update.Digest([]byte(updatePGNativeHostImage))},
			ActivatedAt: time.Unix(1700000002, 0).UTC(),
		}
		if !trust.HandoffReceiptMatches(f.store.scope.Root, raw, trust.HandoffHostMember{
			Generation: generation, Path: member.Path, Role: member.Role, Size: member.Size, Digest: member.Digest,
		}) {
			t.Fatal("native receipt did not identify the declared target host")
		}
		receipt := trust.HandoffReceiptIdentity(raw)
		image.Current.Target.Receipt, image.Receipt = receipt, receipt
	}
	fixture.writeHandoff(t, image)
	if meaning == update.HandoffCommitted {
		kind, body, err := update.CommitProgress(image.Revision, image.Current.Target.Binding, image.Receipt)
		updateHoldCheck(t, err)
		f.appendProgress(t, 17, kind, body)
	}
	return image
}

func (f *updatePGNativeFixture) departureSelection(t *testing.T, seen updateProgressObservation) func(context.Context) (updateTxnSelection, error) {
	t.Helper()
	prep := f.progress.preparation
	reader := updateEventTestReader(t, f.store.cell, false, nil)
	return func(ctx context.Context) (updateTxnSelection, error) {
		image := reader.selection(ctx, 0, updatePreparationInput{}, seen)
		selection, ok := updateTxnAdmitSelection(f.plan.updatePlanIntent(prep).handoff, image)
		if !ok {
			return updateTxnSelection{}, errUpdateRecoverySelection
		}
		return selection, nil
	}
}

func (f *updatePGNativeFixture) departureInput(t *testing.T, digest string) updatePGDepartureInput {
	t.Helper()
	seen, log := f.settledDepartureProgress(t)
	subject := f.progress.events[0].subject
	committed := seen.progress.head.revision == 17
	attempts, err := f.store.readUpdateAttempts(f.ctx, subject, seen, committed)
	updateHoldCheck(t, err)
	in := updatePGDepartureInput{
		prep: f.progress.preparation, plan: f.plan, subject: subject, progress: seen, log: log,
		readSelection: f.departureSelection(t, seen), observer: updateTxnFresh{}, attempts: attempts,
	}
	updateHoldCheck(t, f.store.withUpdateOperation(f.ctx, subject.key, func(parent *os.File, prep updatePreparation) error {
		session := updateDisposalSession{ctx: f.ctx, store: f.store, parent: parent, prep: prep}
		var err error
		if committed {
			in.source, err = session.observeUpdateRecoveryCommitted(f.plan.Custody, "", "", false)
			in.target = updatePGDepartureTarget{key: subject.key, candidate: prep.Data, digest: digest}
		} else {
			in.source, err = session.observeUpdateRecoveryBeforeCommit()
		}
		return err
	}))
	return in
}

func (f *updatePGNativeFixture) recordDepartureFinal(t *testing.T, start updatePGStart, process updateLaunchedProcess, inc updatePGIncarnation) update.SQLEvidence {
	t.Helper()
	restrictedGone := func() bool {
		return f.store.proveUpdateRestrictedExit(f.ctx, start.intent.Scope, updateExitCommit, updateAttemptFixtureExpected[:]).restrictedGone
	}
	updateHoldCheck(t, f.store.removeUpdateProofRole(f.ctx, start, process, inc, restrictedGone))
	final, err := f.store.recordUpdateSQL(f.ctx, start, process, inc, true, restrictedGone)
	updateHoldCheck(t, err)
	waitUpdateSQLNativeBackend(f.ctx, t, final.Reading.Backend)
	return final
}

func assertUpdatePGNativeLiving(t *testing.T, process updateLaunchedProcess) {
	t.Helper()
	birth, alive, err := processIdentity(process.PID)
	updateHoldCheck(t, err)
	if !alive || birth != process.Identity {
		t.Fatal("the selected native PostgreSQL did not remain alive after refusal")
	}
}

func stopUpdatePGNative(t *testing.T, f updatePGNativeFixture, want updateExitState, expected []updateExitExpectation, final updateExitFinalCheck) updatePGStopResult {
	t.Helper()
	for {
		result := f.store.stopUpdatePostgres(f.ctx, f.start.intent.Scope, updateExitCommit, expected, final)
		if result.allGone != nil {
			if result.state != want || result.allGone.reason != updateExitCommit {
				t.Fatalf("private database disposition = %v, want %v with committed departure", result.state, want)
			}
			return result
		}
		if result.state == updateExitMissingPermit || final != nil && result.state == updateExitNeedsFinalEvidence {
			t.Fatalf("private database stop was refused with disposition %v", result.state)
		}
		select {
		case <-f.ctx.Done():
			t.Fatal("could not prove the private database stopped")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func updatePGNativeFinalCheck(f updatePGNativeFixture, process updateLaunchedProcess, inc updatePGIncarnation) updateExitFinalCheck {
	return func(ctx context.Context, intent updatePermitIntent, binding updatePermitBinding) bool {
		return intent.Attempt == process.Attempt && binding.PID == inc.PID && binding.Identity == inc.Birth &&
			f.store.checkUpdateSQLShutdown(ctx, intent.Scope, process, inc) == nil
	}
}

func nextUpdatePGNativeStep(stopped updatePGStopResult, evidence update.NextProof) update.NextStep {
	facts := update.NextFacts{
		Mark: update.NextAbsent, Operation: update.NextOpen, Prefix: update.NextExact, Suffix: update.NextAbsent,
		Fence: update.NextFenceExact, Selection: update.NextCommit, Events: 18,
		Admission: update.NextExact, Reserve: update.NextExact, Abort: update.NextAbsent,
		TerminalAbort: update.NextAbsent, TerminalForward: update.NextAbsent, Disposal: update.NextNoDisposal,
		Entry: update.NextOriginal, Binding: update.NextOriginal, Layout: update.NextSourceLayout,
		SQL: evidence, Settings: update.NextPending,
	}
	if stopped.allGone != nil {
		facts.Programs = update.NextDeparted
	}
	switch stopped.state {
	case updatePGStopDirty:
		facts.Candidate = update.NextDirty
	case updatePGStopClean:
		facts.Candidate = update.NextClean
	}
	step, _ := update.NextUpdateStep(facts)
	return step
}
