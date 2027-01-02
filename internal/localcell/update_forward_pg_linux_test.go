//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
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

// A cut can leave the lock files of the private server empty. The real stop must
// then give the recovery an answer that it accepts.
func TestUpdateForwardPGAfterShortLockFiles(t *testing.T) {
	f := newUpdateForwardPGFixture(t, true)
	updateHoldCheck(t, os.Remove(f.finalPath()))
	f.control(t, "in production", 100, false)
	left := []string{filepath.Join(f.candidate(), "postmaster.pid"), filepath.Join(f.settings, updatePGSocketDir, updatePGSocketName+".lock")}
	for _, path := range left {
		updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
	}
	prior := f.gone.lastPG.Intent
	stop := f.store.finishUpdatePGStop(t.Context(), f.permitScope(), updateExitResult{allGone: f.gone}, false)
	if stop.state != updatePGStopDirty || stop.allGone != f.gone {
		t.Fatalf("the stop beside short lock files answered %v, want dirty", stop.state)
	}
	for _, path := range left {
		updateReapAbsent(t, path)
	}
	f.starts(t, stop.state, 2, prior.Program, prior.ProgramDigest)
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

type updateForwardPGNativeFixture struct {
	updatePGNativeFixture
	target update.SQLEvidence
	digest string
}

type updateForwardPGNativeLaunch struct {
	start   updatePGStart
	process updateLaunchedProcess
	inc     updatePGIncarnation
}

func newUpdateForwardPGNativeFixture(t *testing.T) *updateForwardPGNativeFixture {
	t.Helper()
	f := newUpdatePGNativeFixtureWithCopy(t, []updatePGRole{updatePGBootstrap, updatePGProof}, func(*updatePlan) {}, true)
	f.ctx = WithUpdateOperation(f.ctx, f.ctx)
	target, digest := f.prepareDepartureHealth(t)
	f.selectDeparture(t, update.HandoffCommitted)
	return &updateForwardPGNativeFixture{updatePGNativeFixture: f, target: target, digest: digest}
}

func (f *updateForwardPGNativeFixture) key() updateTxnKey {
	return f.progress.events[0].subject.key
}

func (f *updateForwardPGNativeFixture) selection(t *testing.T) func(context.Context) (updateTxnSelection, error) {
	t.Helper()
	progress, _ := f.settledDepartureProgress(t)
	return f.departureSelection(t, progress)
}

func (f *updateForwardPGNativeFixture) finalPath(attempt string) string {
	return filepath.Join(f.progress.dir, "sql-final-"+attempt+".json")
}

func (f *updateForwardPGNativeFixture) original() updateForwardPGNativeLaunch {
	return updateForwardPGNativeLaunch{f.start, f.process, f.inc}
}

func (f *updateForwardPGNativeFixture) persist(ctx context.Context, t *testing.T) error {
	t.Helper()
	return f.persistLaunch(ctx, t, f.original())
}

func (f *updateForwardPGNativeFixture) persistLaunch(ctx context.Context, t *testing.T, launch updateForwardPGNativeLaunch) error {
	t.Helper()
	return f.store.persistUpdateForwardSQL(ctx, f.key(), f.selection(t), launch.start, launch.process, launch.inc)
}

func (f *updateForwardPGNativeFixture) depart(t *testing.T, retained *updateForwardPGNativeLaunch, wantState updateExitState, wantRecovery bool) updatePGDepartureResult {
	t.Helper()
	var process *updateLaunchedProcess
	var incarnation *updatePGIncarnation
	if retained != nil {
		process, incarnation = &retained.process, &retained.inc
	}
	result, err := f.store.departUpdatePostgres(f.ctx, f.departureInput(t, f.digest), process, incarnation)
	if err != nil {
		t.Fatalf("committed PostgreSQL could not depart after the final SQL step: %v", err)
	}
	if result.stopped.state != wantState || result.stopped.allGone == nil || result.needsRecovery != wantRecovery {
		t.Fatal("PostgreSQL departure did not prove the expected stop and recovery disposition")
	}
	return result
}

func (f *updateForwardPGNativeFixture) recover(t *testing.T, stopped updatePGStopResult) updateForwardPGNativeLaunch {
	t.Helper()
	start, process, inc, err := f.store.recoverUpdateForwardPG(f.ctx, f.key(), f.selection(t), stopped)
	f.register(process)
	updateHoldCheck(t, err)
	return updateForwardPGNativeLaunch{start, process, inc}
}

func (f *updateForwardPGNativeFixture) kill(t *testing.T, launch updateForwardPGNativeLaunch) {
	t.Helper()
	updateHoldCheck(t, unix.PidfdSendSignal(int(launch.process.Handle.Fd()), unix.SIGKILL, nil, 0))
	waitUpdateSQLNativeBackend(f.ctx, t, launch.process.PID)
}

func (f *updateForwardPGNativeFixture) requireFinal(t *testing.T, launch updateForwardPGNativeLaunch) []byte {
	t.Helper()
	final, err := f.store.readUpdateFinalSQL(f.ctx, f.key(), launch.process.Attempt)
	want := update.SQLStart{Attempt: launch.process.Attempt, Birth: launch.inc.Birth, PID: launch.inc.PID, Started: launch.inc.Started}
	if err != nil || final.Start != want || !final.Final || !final.Follows(f.target) {
		t.Fatal("the final SQL record did not follow the target for this exact start")
	}
	waitUpdateSQLNativeBackend(f.ctx, t, final.Reading.Backend)
	raw, err := os.ReadFile(f.finalPath(launch.process.Attempt))
	updateHoldCheck(t, err)
	return raw
}

func (f *updateForwardPGNativeFixture) finish(t *testing.T, result updatePGDepartureResult, last updateForwardPGNativeLaunch, count int, ticket bool) {
	t.Helper()
	gone := result.stopped.allGone
	if len(gone.postgres) != count || len(gone.permits) != count+len(updateAttemptFixtureExpected)-1 ||
		result.last.Intent.Number != count || result.last.Intent.Attempt != last.process.Attempt {
		t.Fatal("settlement did not retain the exact number and order of PostgreSQL launches")
	}
	raw := f.requireFinal(t, last)
	if _, process, _, err := f.store.recoverUpdateForwardPG(f.ctx, f.key(), f.selection(t), result.stopped); err != errUpdateForwardPG || process.Handle != nil {
		f.register(process)
		t.Fatal("clean departure with exact final SQL admitted another recovery")
	}
	updateHoldCheck(t, f.store.settleUpdateCustody(f.ctx, f.key(), result.stopped))
	for _, path := range []string{f.profileDir, filepath.Join(f.progress.dir, "postgres.log"), filepath.Join(filepath.Dir(f.copyDir), "run"), filepath.Join(f.copyDir, "postmaster.opts")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("custody settlement left a private PostgreSQL artifact")
		}
	}
	if !ticket {
		return
	}
	versions := updateTicketVersions
	versions[0] = "postgres (PostgreSQL) " + f.plan.TargetPostgreSQL
	move, err := f.store.prepareUpdateMoveTicket(f.ctx, f.key(), gone, versions, func(context.Context) error { return nil })
	updateHoldCheck(t, err)
	durable, err := os.ReadFile(filepath.Join(f.progress.dir, updateMoveTicketName))
	updateHoldCheck(t, err)
	read, err := update.ReadMoveTicket(durable)
	if err != nil || read != move || move.Final.Attempt != last.process.Attempt || move.Final.Digest != update.Digest(raw) {
		t.Fatal("the durable ticket did not bind the exact last SQL record")
	}
}

func TestUpdateForwardPGNativeSQLSettlement(t *testing.T) {
	f := newUpdateForwardPGNativeFixture(t)
	first := f.original()
	if err := f.persist(f.ctx, t); err != nil {
		t.Fatalf("the launching acquisition could not remove the proof login and persist final SQL: %v", err)
	}
	requireUpdateForwardPGNativeProofLogin(t, f, false)
	result := f.depart(t, &first, updatePGStopClean, false)
	f.finish(t, result, first, 1, true)
}

func TestUpdateForwardPGNativeSQLCuts(t *testing.T) {
	ran := false
	for _, row := range []struct {
		name, firstCut, recoveryCut string
		firstStop                   updateExitState
		starts                      int
	}{
		{"after_login", "login", "", updatePGStopClean, 2},
		{"record_write", "write", "", updatePGStopClean, 2},
		{"after_record", "final", "", updatePGStopClean, 1},
		{"killed_after_record", "final", "", updatePGStopDirty, 2},
		{"recovery_killed_before_record", "final", "before", updatePGStopDirty, 3},
		{"recovery_killed_after_record", "final", "after", updatePGStopDirty, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateForwardPGNativeFixture(t)
			ran = true
			first := f.original()
			earlier := make(map[string][]byte)
			switch row.firstCut {
			case "login":
				updateHoldCheck(t, f.store.removeUpdateProofRole(f.ctx, f.start, f.process, f.inc, func() bool { return true }))
				requireUpdateForwardPGNativeProofLogin(t, f, false)
				requireUpdateForwardPGNativeNoFinal(t, f)
			case "write":
				pending := filepath.Join(f.progress.dir, ".pending-"+filepath.Base(f.finalPath(f.process.Attempt)))
				earlier[pending] = f.cutFinalWrite(t, pending)
			case "final":
				updateHoldCheck(t, f.persist(f.ctx, t))
				earlier[f.finalPath(first.process.Attempt)] = f.requireFinal(t, first)
			}
			if row.firstStop == updatePGStopDirty {
				f.kill(t, first)
			}
			f.reacquire(t)
			result := f.depart(t, nil, row.firstStop, row.starts > 1)
			last := first
			if row.starts > 1 {
				last = f.recover(t, result.stopped)
				if row.recoveryCut != "" {
					if row.recoveryCut == "after" {
						updateHoldCheck(t, f.persistLaunch(f.ctx, t, last))
						earlier[f.finalPath(last.process.Attempt)] = f.requireFinal(t, last)
					} else {
						path := f.finalPath(last.process.Attempt)
						if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("the first recovery already had final SQL before its cut")
						}
						earlier[path] = nil
					}
					f.kill(t, last)
					f.reacquire(t)
					result = f.depart(t, nil, updatePGStopDirty, true)
					last = f.recover(t, result.stopped)
				}
				if err := f.persistLaunch(f.ctx, t, last); err != nil {
					t.Fatalf("the returned recovery start could not persist its own final SQL: %v", err)
				}
				result = f.depart(t, &last, updatePGStopClean, false)
			}
			f.finish(t, result, last, row.starts, false)
			for path, before := range earlier {
				after, err := os.ReadFile(path)
				if before == nil && !errors.Is(err, os.ErrNotExist) || before != nil && (err != nil || !bytes.Equal(before, after)) {
					t.Fatal("recovery changed previously written SQL evidence")
				}
			}
			if row.firstCut != "final" {
				requireUpdateForwardPGNativeNoFinal(t, f)
			}
		})
	}
	if !ran {
		t.Skip("no native final SQL cut row could run")
	}
}

// The command's server still has its proof login and no final record when the
// host takes over. The host ends it, starts its own and does both effects.
func TestUpdateForwardPGNativeSQLStartingHost(t *testing.T) {
	f := newUpdateForwardPGNativeFixture(t)
	operation := f.key().operation
	requireUpdateForwardPGNativeProofLogin(t, f, true)
	requireUpdateForwardPGNativeNoFinal(t, f)
	seedStartingUpdateStage(t, f.store.cell, operation)

	f.holds.starting = true
	f.reacquire(t)
	stage := startingUpdateNativeStage(t, f.store.cell, operation)
	result := f.depart(t, nil, updatePGStopClean, true)
	last := f.recover(t, result.stopped)
	if err := f.persistLaunch(f.ctx, t, last); err != nil {
		t.Fatalf("the starting host could not remove the proof login and persist its final SQL: %v", err)
	}
	f.requireFinal(t, last)
	recovered := *f
	recovered.start, recovered.process, recovered.inc = last.start, last.process, last.inc
	requireUpdateForwardPGNativeProofLogin(t, &recovered, false)
	result = f.depart(t, &last, updatePGStopClean, false)
	f.finish(t, result, last, 2, false)
	requireUpdateForwardPGNativeNoFinal(t, f)
	endStartingUpdateNative(t, f.store, operation, stage)
}

func (f *updateForwardPGNativeFixture) cutFinalWrite(t *testing.T, pending string) []byte {
	t.Helper()
	previous := afterUpdateSQLEffect
	defer func() { afterUpdateSQLEffect = previous }()
	cut := false
	afterUpdateSQLEffect = func(site string) error {
		if site == "record-write" {
			cut = true
			return errUpdateStoreRecord
		}
		return nil
	}
	if err := f.persist(f.ctx, t); err != errUpdateSQL || !cut {
		t.Fatal("the final SQL fixture did not cut after the pending record write")
	}
	requireUpdateForwardPGNativeNoFinal(t, f)
	raw, err := os.ReadFile(pending)
	updateHoldCheck(t, err)
	if len(raw) == 0 {
		t.Fatal("the final SQL cut did not leave the pending write")
	}
	return raw
}

func requireUpdateForwardPGNativeNoFinal(t *testing.T, f *updateForwardPGNativeFixture) {
	t.Helper()
	if _, err := os.Lstat(f.finalPath(f.process.Attempt)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the original PostgreSQL had an unexpected final SQL record")
	}
}

func requireUpdateForwardPGNativeProofLogin(t *testing.T, f *updateForwardPGNativeFixture, present bool) {
	t.Helper()
	session := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
	defer closeUpdateSQLNativeBootstrap(f.ctx, t, session)
	const reading = `SELECT COALESCE((SELECT rolcanlogin::text FROM pg_catalog.pg_roles WHERE rolname='witself_update_proof'),'absent')`
	if got := updateProofNativeValue(f.ctx, t, session, reading); present && got != "true" || !present && got != "absent" {
		t.Fatal("the proof login did not have the expected state")
	}
	if present && updateProofNativeOID(f.ctx, t, session) != f.target.Reading.ProofOID {
		t.Fatal("the original proof login OID changed after refusal")
	}
}

func TestUpdateForwardPGNativeSQLAdmission(t *testing.T) {
	ran := false
	t.Run("foreign_acquisition", func(t *testing.T) {
		f := newUpdateForwardPGNativeFixture(t)
		ran = true
		f.reacquire(t)
		if err := f.persist(f.ctx, t); err != errUpdateForwardPG {
			t.Fatal("a retained launch from another acquisition was admitted")
		}
		requireUpdateForwardPGNativeNoFinal(t, f)
		requireUpdateForwardPGNativeProofLogin(t, f, true)
	})
	t.Run("different_target", func(t *testing.T) {
		f := newUpdateForwardPGNativeFixture(t)
		ran = true
		target := f.target
		target.Reading.Backend++
		writeUpdateTicketEvidence(t, filepath.Join(f.progress.dir, updateSQLTargetName), target)
		got, err := f.store.readUpdateSQL(f.ctx, f.key(), update.SQLStart{}, false)
		if err != nil || got != target {
			t.Fatal("the replacement target must pass the SQL record reader")
		}
		if err := f.persist(f.ctx, t); err != errUpdateProgress {
			t.Fatal("the final SQL step accepted a target different from complete event 16")
		}
		requireUpdateForwardPGNativeNoFinal(t, f)
		requireUpdateForwardPGNativeProofLogin(t, f, true)
	})
	if !ran {
		t.Skip("no native SQL admission row could run")
	}
}

func TestUpdateForwardPGNativeSQLDepartureDuringPublication(t *testing.T) {
	f := newUpdateForwardPGNativeFixture(t)
	previous := afterUpdateSQLEffect
	defer func() { afterUpdateSQLEffect = previous }()
	var child updateExitChild
	afterUpdateSQLEffect = func(site string) error {
		if site == "record-create" {
			child = startUpdateExitChild(t, "ordinary")
			intent := f.process.intent
			intent.Attempt, intent.Role, intent.Number = "attempt_ffffffffffffffff", "server", 0
			permitUpdateExitChild(t, f.store, intent, child)
		}
		return nil
	}
	err := f.persist(f.ctx, t)
	if child.pid == 0 {
		t.Fatal("the fixture did not reach final SQL publication")
	}
	if birth, alive, err := processIdentity(child.pid); err != nil || !alive || birth != child.birth {
		t.Fatal("the final SQL step acted on the restricted child")
	}
	if err != errUpdateSQL {
		t.Fatal("publication kept a stale proof that the restricted programs were gone")
	}
	requireUpdateForwardPGNativeNoFinal(t, f)
}

func TestUpdateForwardPGNativeSQLLimits(t *testing.T) {
	ran := false
	for _, row := range []struct {
		name, lockTable string
		want            error
	}{
		{"login", "pg_catalog.pg_authid", errUpdateProofRole},
		{"record", "public.accounts", errUpdateSQL},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateForwardPGNativeFixture(t)
			ran = true
			ctx := WithUpdateOperation(f.ctx, f.ctx)
			if row.want == errUpdateSQL {
				updateHoldCheck(t, f.store.removeUpdateProofRole(ctx, f.start, f.process, f.inc, func() bool { return true }))
			}
			blocker := updateSQLNativeBootstrap(ctx, t, f.start, f.process, f.socketDir)
			defer func() { _ = blocker.Close(ctx) }()
			updateSQLNativeExec(ctx, t, blocker, "BEGIN; LOCK TABLE "+row.lockTable+" IN ACCESS EXCLUSIVE MODE")

			timeout := f.store.cell.cfg.Timeout
			stepLimit := timeout / 10
			f.store.cell.cfg.Timeout = stepLimit
			defer func() { f.store.cell.cfg.Timeout = timeout }()
			key := f.key()
			selected, err := f.selection(t)(ctx)
			updateHoldCheck(t, err)
			selection := func(context.Context) (updateTxnSelection, error) { return selected, nil }
			work, cancel := context.WithTimeout(ctx, 6*stepLimit)
			done := make(chan error, 1)
			go func() {
				defer close(done)
				done <- f.store.persistUpdateForwardSQL(work, key, selection, f.start, f.process, f.inc)
			}()
			defer func() {
				cancel()
				<-done
			}()

			// Observe that the attempt is blocked by this session before
			// checking its deadline, so an early refusal cannot pass the row.
			blocked := "SELECT EXISTS(SELECT FROM pg_catalog.pg_locks WHERE NOT granted AND relation='" +
				row.lockTable + "'::regclass AND pg_backend_pid()=ANY(pg_catalog.pg_blocking_pids(pid)))"
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for !updateProofBool(work, blocker, blocked) {
				select {
				case <-done:
					t.Fatal("the SQL effect returned before reaching its fixture lock")
				case <-work.Done():
					t.Fatal("the fixture did not observe the waiting SQL effect")
				case <-tick.C:
				}
			}
			if err := <-done; work.Err() != nil || err != row.want {
				t.Fatal("the SQL effect did not stop at its own limit")
			}
			requireUpdateForwardPGNativeNoFinal(t, f)
			if !updateProcessHolds(work, f.store) {
				t.Fatal("the SQL limit ended the operation hold")
			}
			f.store.cell.cfg.Timeout = timeout
			updateSQLNativeExec(ctx, t, blocker, "ROLLBACK")
			closeUpdateSQLNativeBootstrap(ctx, t, blocker)

			// Closing the client cannot cancel a PostgreSQL connection
			// waiting on the lock. It can still be present briefly here.
			// The two effects have one limit each, so this try outlasts both.
			again, stop := context.WithTimeout(ctx, 3*timeout)
			defer stop()
			for f.persist(again, t) != nil {
				select {
				case <-again.Done():
					t.Fatal("the same hold could not finish after the fixture lock was released")
				case <-tick.C:
				}
			}
		})
	}
	if !ran {
		t.Skip("no native SQL limit row could run")
	}
}
