package localcell

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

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
			ctx, store, start := f.ctx, f.store, f.start
			scope := start.intent.Scope
			key := updateTxnKey{scope.Installation, scope.Operation, scope.Generation}
			setupUpdateProofNativeSchema(t, f)
			bootstrap := updateSQLNativeBootstrap(ctx, t, start, f.process, f.socketDir)
			t.Cleanup(func() { _ = bootstrap.Close(ctx) })
			updateSQLNativeExec(ctx, t, bootstrap, updateSQLNativeCatalog)
			closeUpdateSQLNativeBootstrap(ctx, t, bootstrap)
			target, err := store.recordUpdateSQL(ctx, start, f.process, f.inc, false, nil)
			updateHoldCheck(t, err)
			waitUpdateSQLNativeBackend(ctx, t, target.Reading.Backend)

			// The fixture supplies the coordinator's commit decision. The signal
			// interrupts the selected postmaster before it records its final.
			updateHoldCheck(t, unix.PidfdSendSignal(int(f.process.Handle.Fd()), row.signal, nil, 0))
			firstPermit := updateExitExpectation{f.process.Attempt, updatePGPermitRole(false), updatePermitPermitted}
			stopped := stopUpdatePGNative(t, f, row.state, []updateExitExpectation{firstPermit}, nil)
			if _, err := store.readUpdateSQL(ctx, key, target.Start, true); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("interrupted start did not leave exact absence of final SQL evidence")
			}
			if got := nextUpdatePGNativeStep(stopped, update.NextAbsent); got != update.NextRecoverCandidate {
				t.Fatalf("interrupted private copy without final evidence = %v, want recovery", got)
			}

			recovery := start
			recovery.intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
			recovery.roles = []updatePGRole{updatePGBootstrap}
			process, inc, err := store.recoverUpdatePostgres(ctx, recovery, stopped.allGone)
			f.register(process)
			updateHoldCheck(t, err)
			restrictedGone := func() bool {
				return store.proveUpdateRestrictedExit(ctx, scope, updateExitCommit, nil).restrictedGone
			}
			updateHoldCheck(t, store.removeUpdateProofRole(ctx, recovery, process, inc, restrictedGone))
			final, err := store.recordUpdateSQL(ctx, recovery, process, inc, true, restrictedGone)
			updateHoldCheck(t, err)
			if final.Start == target.Start || !final.Follows(target) || final.Reading.ProofOID != 0 {
				t.Fatal("recovered postmaster did not record its own final evidence for the committed target")
			}
			waitUpdateSQLNativeBackend(ctx, t, final.Reading.Backend)
			permit := updateExitExpectation{process.Attempt, updatePGPermitRole(true), updatePermitPermitted}
			finished := stopUpdatePGNative(t, f, updatePGStopClean, []updateExitExpectation{firstPermit, permit},
				updatePGNativeFinalCheck(f, process, inc))
			retained, err := store.readUpdateSQL(ctx, key, final.Start, true)
			if err != nil || retained != final {
				t.Fatal("stopping recovery did not retain its exact final evidence")
			}
			if got := nextUpdatePGNativeStep(finished, update.NextExact); got != update.NextRestoreSettings {
				t.Fatalf("finished private copy with exact final evidence = %v, want settings restoration", got)
			}
		})
	}
	if !ran {
		t.Skip("no native recovery signal row could run")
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
