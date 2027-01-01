//go:build linux

package localcell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateForwardPGFixture struct {
	*updateTicketFixture
	selection, besideIntent updateTxnSelection
	permits, log, settings  string
}

func newUpdateForwardPGFixture(t *testing.T, committed bool) *updateForwardPGFixture {
	t.Helper()
	f := newUnsettledUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	op := filepath.Dir(f.copyDir)
	forward := &updateForwardPGFixture{
		updateTicketFixture: f, permits: filepath.Join(op, "permits"),
		log: filepath.Join(op, "postgres.log"), settings: filepath.Join(op, updatePGConfigDir),
	}
	for i, want := range updateAttemptFixtureExpected[1:] {
		intent := f.permitIntent(t, f.target.Start, 1)
		intent.Attempt, intent.Role, intent.Number = want.attempt, want.role, 0
		child := updateExitChild{pid: 60 + i, birth: fmt.Sprintf("%s:%d", updateExitOldBoot, 20+i)}
		permitUpdateExitChild(t, f.store, intent, child)
	}
	f.depart(t)
	f.progress(t, 16)
	p := f.progressFixture(t)
	subject := p.events[0].subject
	seen, _, err := f.store.cell.settleUpdateProgress(t.Context(), f.store.hold, updateLogObserve(t, f.store.cell), subject, &f.store)
	updateHoldCheck(t, err)
	evidence := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}
	intent := f.plan.updatePlanIntent(f.preparation)
	if committed {
		image := evidence.selection(update.HandoffCommitted, false, seen)
		receipt := update.Digest([]byte("independently measured commit receipt"))
		image.Current.Target.Receipt, image.Receipt = receipt, receipt
		body := updatePGDirectionCommitBody{1, image.Revision, image.Current.Target.Binding, receipt}
		event := p.events[16]
		updateHoldCheck(t, f.store.appendUpdateProgress(t.Context(), event, progressTestLine(event),
			"commit-verified", updateEvidenceTestJSON(t, body), updateFenceAcknowledgment{}))
		image.Count = 17
		var admitted bool
		forward.selection, admitted = updateTxnAdmitSelection(intent.handoff, image)
		if !admitted {
			t.Fatal("fixture commit selection failed structural admission")
		}
	}
	meaning := update.HandoffOwnStaged
	if committed {
		meaning = update.HandoffActivating
	}
	image := evidence.selection(meaning, false, seen)
	if committed {
		image.Count = 17
	}
	var admitted bool
	forward.besideIntent, admitted = updateTxnAdmitSelection(intent.handoff, image)
	if !admitted {
		t.Fatal("fixture intent selection failed structural admission")
	}
	if !committed {
		forward.selection = forward.besideIntent
	}
	profile, err := renderUpdatePGConfig(updatePGSettings{100, 8, 10, 0, 64}, []updatePGRole{updatePGBootstrap, updatePGProof})
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.store.prepareUpdatePGProfile(t.Context(), forward.settings,
		filepath.Join(forward.settings, updatePGSocketDir), profile, false))
	forward.control(t, "shut down", 100, false)
	return forward
}

func (f *updateForwardPGFixture) control(t *testing.T, state string, connections int, differentSource bool) {
	t.Helper()
	const report = "printf '%%s\\n' " +
		"'pg_control version number: 1300' " +
		"'Catalog version number: 202307071' " +
		"\"Database system identifier: $system\" " +
		"'Database cluster state: %s' " +
		"'Latest checkpoint location: 0/12000' " +
		"\"max_connections setting: $connections\" " +
		"'max_worker_processes setting: 8' " +
		"'max_wal_senders setting: 10' " +
		"'max_prepared_xacts setting: 0' " +
		"'max_locks_per_xact setting: 64'\n"
	body := fmt.Sprintf(report, state)
	script := fmt.Sprintf("#!/bin/sh\nsystem=%s\nconnections=%d\n", f.target.Reading.System, connections)
	// The target's tool reads the candidate and the installed one the source.
	writeUpdateTargetControl(t, &f.store, updateTicketFixtureProgram, []byte(script+body))
	f.controlDigest = f.store.targetControlDigest
	if differentSource {
		script += "system=9876\nconnections=101\n"
	}
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata"), []byte(script+body), 0o700))
}

func (f *updateForwardPGFixture) recovery(t *testing.T, number int, program string) update.SQLStart {
	t.Helper()
	start := update.SQLStart{Attempt: "attempt_qqqqqqqqqqqqqqqq", Birth: updateExitOldBoot + ":90", PID: 72,
		Started: f.target.Start.Started + 100}
	if program == "" {
		f.permit(t, start, number)
	} else {
		control, err := os.ReadFile(f.store.cell.path(filepath.Dir(updateTicketFixtureProgram), "pg_controldata"))
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.Mkdir(f.store.cell.path(filepath.Dir(program)), 0o700))
		writeUpdateTargetControl(t, &f.store, program, control)
		intent := f.permitIntent(t, start, number)
		intent.Program, intent.ProgramDigest = program, update.Digest([]byte("second fixture program"))
		permitUpdateExitChild(t, f.store, intent, updateExitChild{pid: start.PID, birth: start.Birth})
	}
	f.depart(t)
	return start
}

func (f *updateForwardPGFixture) final(t *testing.T, start update.SQLStart) {
	t.Helper()
	final := updateSQLStoreFinal(t, f.target)
	final.Start, final.Reading.Backend = start, start.PID+1
	updateHoldCheck(t, f.store.publishUpdateSQL(t.Context(), f.key, final, func() bool { return true }))
}

func (f *updateForwardPGFixture) stop(state updateExitState) updatePGStopResult {
	return updatePGStopResult{updateExitResult: updateExitResult{state: state, allGone: f.gone}}
}

func (f *updateForwardPGFixture) recover(t *testing.T, stop updatePGStopResult) (updatePGStart, updateLaunchedProcess, updatePGIncarnation, error) {
	t.Helper()
	ctx := WithUpdateOperation(t.Context(), t.Context())
	readSelection := func(context.Context) (updateTxnSelection, error) { return f.selection, nil }
	start, process, incarnation, err := f.store.recoverUpdateForwardPG(ctx, f.key, readSelection, stop)
	if process.Handle != nil {
		t.Cleanup(func() { updateHoldCheck(t, process.Handle.Close()) })
	}
	return start, process, incarnation, err
}

func (f *updateForwardPGFixture) refuse(t *testing.T, stop updatePGStopResult, want error) {
	t.Helper()
	f.refuseWithoutCheckingHold(t, stop, want)
	if !updateProcessHolds(t.Context(), f.store) || f.store.hold.PublicationUnproved() {
		t.Fatal("refusal ended or damaged the hold")
	}
}

func (f *updateForwardPGFixture) refuseWithoutCheckingHold(t *testing.T, stop updatePGStopResult, want error) {
	t.Helper()
	before := updatePermitTree(t, f.permits)
	_, process, incarnation, err := f.recover(t, stop)
	if err != want {
		t.Fatalf("recovery refusal was %v, want %v", err, want)
	}
	if process.Handle != nil || incarnation != (updatePGIncarnation{}) {
		t.Fatal("refusal returned a launched PostgreSQL process")
	}
	if !reflect.DeepEqual(before, updatePermitTree(t, f.permits)) {
		t.Fatal("refusal changed the permit tree")
	}
	updateReapAbsent(t, f.log)
}

func (f *updateForwardPGFixture) starts(t *testing.T, state updateExitState, number int, program, digest string) {
	t.Helper()
	// Without its program the launch ends right after the intent.
	updateHoldCheck(t, os.RemoveAll(f.store.cell.path(program)))
	before := updatePermitTree(t, f.permits)
	start, process, incarnation, err := f.recover(t, f.stop(state))
	if err != errUpdateProcess {
		t.Fatalf("recovery did not reach the missing fixture executable: %v", err)
	}
	if process.Handle == nil {
		t.Fatal("failed launch did not return its handle")
	}
	if incarnation != (updatePGIncarnation{}) {
		t.Fatal("failed launch returned a ready incarnation")
	}
	if start.inventory.system != f.target.Reading.System || start.inventory.settings != (updatePGSettings{100, 8, 10, 0, 64}) {
		t.Fatal("recovery start did not retain the target system and settings")
	}
	if !slices.Equal(start.roles, []updatePGRole{updatePGBootstrap}) || len(start.password) != 43 {
		t.Fatal("recovery start did not retain the bootstrap role and password")
	}
	attempt := process.Attempt
	if !update.ValidAttemptIdentifier(attempt) || start.intent.Attempt != attempt {
		t.Fatal("recovery did not retain a fresh attempt name")
	}
	permit := readUpdatePermit(t.Context(), f.store.scope.Root, f.permitScope(), attempt)
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	if permit.State != updatePermitIntentOnly || permit.Intent.Role != updatePGPermitRole(true) || permit.Intent.Number != number ||
		permit.Intent.Boot != boot || permit.Intent.Program != program || permit.Intent.ProgramDigest != digest {
		t.Fatal("recovery intent did not describe the next launch of the last permitted program")
	}
	dir := filepath.Join(f.permits, attempt)
	if _, exists := before[dir+"/"]; exists {
		t.Fatal("recovery reused a prior attempt name")
	}
	after := updatePermitTree(t, f.permits)
	delete(after, dir+"/")
	delete(after, filepath.Join(dir, updatePermitFiles[0]))
	if !reflect.DeepEqual(before, after) {
		t.Fatal("recovery wrote more than one new intent")
	}
}

func TestUpdateForwardPGStartEvidence(t *testing.T) {
	for _, row := range []struct {
		name         string
		state        updateExitState
		final, start bool
	}{
		{"clean_without_record", updatePGStopClean, false, true},
		{"clean_with_record", updatePGStopClean, true, false},
		{"dirty_without_record", updatePGStopDirty, false, true},
		{"dirty_with_record", updatePGStopDirty, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, true)
			if !row.final {
				updateHoldCheck(t, os.Remove(f.finalPath()))
			}
			if row.state == updatePGStopDirty {
				f.control(t, "in production", 100, false)
			}
			if row.start {
				prior := f.gone.lastPG.Intent
				f.starts(t, row.state, 2, prior.Program, prior.ProgramDigest)
			} else {
				f.refuse(t, f.stop(row.state), errUpdateForwardPG)
			}
		})
	}
}

func TestUpdateForwardPGLatestPermit(t *testing.T) {
	for _, row := range []string{"program", "damaged_last", "earlier_damaged", "unpermitted_higher"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, true)
			const program = "second/postgres"
			last := f.recovery(t, 2, program)
			lastPath := filepath.Join(filepath.Dir(f.copyDir), "sql-final-"+last.Attempt+".json")
			digest := update.Digest([]byte("second fixture program"))
			switch row {
			case "damaged_last":
				f.final(t, last)
				updateHoldCheck(t, os.WriteFile(lastPath, []byte("damaged final"), 0o600))
				f.refuse(t, f.stop(updatePGStopClean), errUpdateForwardPG)
			case "earlier_damaged":
				updateHoldCheck(t, os.WriteFile(f.finalPath(), []byte("damaged earlier final"), 0o600))
				f.starts(t, updatePGStopClean, 3, program, digest)
			case "unpermitted_higher":
				higher := f.permitIntent(t, last, 3)
				higher.Attempt, higher.Program = "attempt_rrrrrrrrrrrrrrrr", "third/postgres"
				writeUpdatePermitTestIntent(t, f.permits, higher)
				f.depart(t)
				f.starts(t, updatePGStopClean, 4, program, digest)
			case "program":
				updateHoldCheck(t, os.Remove(f.finalPath()))
				f.starts(t, updatePGStopClean, 3, program, digest)
			}
		})
	}
}

func TestUpdateForwardPGBudget(t *testing.T) {
	for _, row := range []string{"start_256", "no_start_257", "last_record_finishes"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, true)
			prior := f.gone.lastPG.Intent
			count := 255
			if row == "no_start_257" {
				count = 256
			}
			writeUpdatePermitBudgetFixture(t, f.permits, prior, "recovery", count)
			if row == "last_record_finishes" {
				f.final(t, f.recovery(t, 257, ""))
				stop := f.stop(updatePGStopClean)
				f.refuseWithoutCheckingHold(t, stop, errUpdateForwardPG)
				addUpdateCustodyArtifacts(t, f.updateTicketFixture)
				updateHoldCheck(t, f.store.settleUpdateCustody(t.Context(), f.key, stop))
				f.ready(t)
				return
			}
			updateHoldCheck(t, os.Remove(f.finalPath()))
			f.depart(t)
			if row == "start_256" {
				f.starts(t, updatePGStopClean, 257, prior.Program, prior.ProgramDigest)
			} else {
				f.refuse(t, f.stop(updatePGStopClean), errUpdateForwardStarts)
			}
		})
	}
}

func (f *updateForwardPGFixture) durableTicket(t *testing.T) {
	t.Helper()
	// Park exact recovery inputs while issuing the ticket, then restore them
	// so a missing ticket check would leave recovery otherwise launchable.
	for _, dir := range []string{f.settings, filepath.Join(f.copyDir, "run")} {
		parked := filepath.Join(filepath.Dir(f.copyDir), "test-parked-"+filepath.Base(dir))
		updateHoldCheck(t, os.Rename(dir, parked))
		defer func() { updateHoldCheck(t, os.Rename(parked, dir)) }()
	}
	f.ready(t)
}

func TestUpdateForwardPGEntry(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"different_target", errUpdateProgress},
		{"beside_intent", errUpdateRecoverySelection},
		{"durable_ticket", errUpdateTicketUnreadable},
		{"before_commit", errUpdateForwardPG},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, row.name != "before_commit")
			effects := watchUpdatePGDirectionEffects(t, nil)
			if row.name == "durable_ticket" {
				f.durableTicket(t)
			}
			updateHoldCheck(t, os.Remove(f.finalPath()))
			switch row.name {
			case "different_target":
				target := f.target
				target.Reading.Backend++
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				read, err := f.store.readUpdateSQL(t.Context(), f.key, update.SQLStart{}, false)
				if err != nil || read != target {
					t.Fatal("fixture target was rejected by the SQL reader")
				}
			case "beside_intent":
				f.selection = f.besideIntent
			case "before_commit":
				abort := updateAbortDecision{Operation: f.preparation.OperationID, Generation: f.preparation.Fence.Generation,
					Selected: f.plan.SourceGeneration, Revision: f.selection.journal.revision,
					Events: 16, Reason: updateAbortFailedStep}
				path := filepath.Join(filepath.Dir(f.copyDir), updateAbortName)
				updateHoldCheck(t, writeAtomicBytes(path, updateDisposalRecordBytes(abort), nil))
			}
			f.refuse(t, f.stop(updatePGStopClean), row.want)
			if *effects != (updatePGDirectionEffects{}) {
				t.Fatal("forward admission reached an abort effect")
			}
		})
	}
}

func TestUpdateForwardPGStop(t *testing.T) {
	for _, row := range []string{"unknown", "not_started", "nil_proof"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, true)
			updateHoldCheck(t, os.Remove(f.finalPath()))
			stop := f.stop(updateExitUnknown)
			switch row {
			case "not_started":
				stop.state = updatePGStopNotStarted
			case "nil_proof":
				stop.state, stop.allGone = updatePGStopClean, nil
			}
			f.refuse(t, stop, errUpdateForwardPG)
		})
	}
}

func TestUpdateForwardPGInputs(t *testing.T) {
	for _, row := range []string{"old_database_changed", "copy_setting_changed", "copied_password_changed", "source_password_absent", "copy_link"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateForwardPGFixture(t, true)
			updateHoldCheck(t, os.Remove(f.finalPath()))
			prior := f.gone.lastPG.Intent
			stop := f.stop(updatePGStopClean)
			switch row {
			case "old_database_changed":
				f.control(t, "shut down", 100, true)
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.source(), "base", "100"), []byte("old relation changed"), 0o600))
				f.starts(t, updatePGStopClean, 2, prior.Program, prior.ProgramDigest)
			case "copy_setting_changed":
				f.control(t, "shut down", 101, false)
				profile, err := renderUpdatePGConfig(updatePGSettings{101, 8, 10, 0, 64}, []updatePGRole{updatePGBootstrap, updatePGProof})
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.settings, updatePGMain), profile.main, 0o600))
				f.refuse(t, stop, errUpdatePGSystem)
			case "copied_password_changed":
				password, err := os.OpenFile(filepath.Join(f.copyDir, "run", "postgres.password"), os.O_WRONLY, 0)
				updateHoldCheck(t, err)
				// Replace the generated newline without reading the value.
				_, err = password.WriteAt([]byte("A"), 43)
				updateHoldCheck(t, errors.Join(err, password.Close()))
				f.refuse(t, stop, errUpdateForwardPG)
			case "source_password_absent":
				updateHoldCheck(t, os.Remove(f.store.cell.path("run", "postgres.password")))
				f.starts(t, updatePGStopClean, 2, prior.Program, prior.ProgramDigest)
			case "copy_link":
				updateHoldCheck(t, os.Symlink("PG_VERSION", filepath.Join(f.candidate(), "link")))
				f.refuse(t, stop, errUpdatePGRecoveryLayout)
			}
		})
	}
}
