//go:build linux

package localcell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func TestBackOutUpdateNativePostgres(t *testing.T) {
	updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "postgres", "pg_controldata", "initdb", "pg_ctl", "psql")
	for _, name := range []string{"living", "killed_dirty", "cut_after_copy_pg_removal"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DSH_HOME", t.TempDir())
			f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap})
			cell, ctx := f.store.cell, f.ctx
			subject := f.progress.events[0].subject
			f.selectDeparture(t, update.HandoffOwnStaged)
			reader := updateEventTestReader(t, cell, false, nil)
			read := func(seen updateProgressObservation) (updateTxnSelection, error) {
				image := reader.selection(ctx, 0, updatePreparationInput{}, seen)
				selection, ok := updateTxnAdmitSelection(f.plan.updatePlanIntent(f.progress.preparation).handoff, image)
				if !ok {
					return updateTxnSelection{}, errUpdateRecoverySelection
				}
				return selection, nil
			}
			updateHoldCheck(t, f.store.decideUpdateAbort(ctx, subject.key, read))
			assertUpdatePGNativeLiving(t, f.process)
			before := snapshotUpdateCopyNative(ctx, t, cell)
			requireExit := func(message string) {
				events := []unix.PollFd{{Fd: int32(f.process.Handle.Fd()), Events: unix.POLLIN}}
				_, err := pollUpdateNow(events)
				updateHoldCheck(t, err)
				if events[0].Revents&unix.POLLIN == 0 {
					t.Fatal(message)
				}
			}
			prior := afterUpdateDisposalRecordEffect
			t.Cleanup(func() { afterUpdateDisposalRecordEffect = prior })
			afterUpdateDisposalRecordEffect = func(record, site string) error {
				if record == updateDisposalName && site == "record-create" {
					requireExit("the disposal ticket began with its private postmaster still alive")
				}
				return nil
			}
			if name == "killed_dirty" {
				updateHoldCheck(t, unix.PidfdSendSignal(int(f.process.Handle.Fd()), unix.SIGKILL, nil, 0))
				waitUpdateSQLNativeBackend(ctx, t, f.process.PID)
				waitBackOutNativeChildren(t, f)
				control, _, err := cell.readUpdatePGControl(ctx, f.copyDir)
				updateHoldCheck(t, err)
				if classifyUpdatePGStop(control.State, false) != updatePGStopDirty {
					t.Fatal("the killed private postmaster did not leave a dirty candidate")
				}
			}
			if name == "cut_after_copy_pg_removal" {
				cut := false
				noteRemainderEffects(t, func(site string) error {
					if _, err := os.Lstat(f.copyDir); site == "unlink" && errors.Is(err, os.ErrNotExist) {
						cut = true
						return errUpdateDisposalEffect
					}
					return nil
				})
				if err := f.store.backOutUpdate(ctx, subject.key, read); !cut || !errors.Is(err, errUpdateDisposalEffect) {
					t.Fatalf("cut after removing the candidate database returned %v", err)
				}
				if _, err := os.Lstat(filepath.Dir(f.copyDir)); err != nil {
					t.Fatal("the copy directory did not survive the selected inner cut")
				}
				afterUpdateDisposalEffect = nil
				f.reacquire(t)
			}
			updateHoldCheck(t, f.store.backOutUpdate(ctx, subject.key, read))
			requireExit("backout left its private postmaster alive")
			seen, _ := f.settledDepartureProgress(t)
			attempts, err := f.store.readUpdateAttempts(ctx, subject, seen, false)
			updateHoldCheck(t, err)
			if attempts.state != updateAttemptDeparted || attempts.full.Answer != censusEmpty {
				t.Fatal("a process of the operation survived backout")
			}
			for _, path := range []string{filepath.Dir(f.copyDir), f.profileDir, filepath.Join(f.progress.dir, updateProcessLogName)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("a disposable member survived backout")
				}
			}
			updateHoldCheck(t, f.store.withUpdateDisposal(ctx, subject.key, func(d *updateDisposalSession) error {
				if proof, state := d.readUpdateDisposal(); proof != update.NextExact || state != update.NextDisposalComplete {
					t.Fatal("completed native backout failed disposal readback")
				}
				return nil
			}))
			if !maps.Equal(before, snapshotUpdateCopyNative(ctx, t, cell)) {
				t.Fatal("native backout changed the ordinary database")
			}
			readBackOutNativeSource(t, f)
		})
	}
}

func waitBackOutNativeChildren(t *testing.T, f updatePGNativeFixture) {
	t.Helper()
	survey := f.store.cell.processSurvey(processCensusProc{})
	survey.root = f.progress.dir
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		seen, err := survey.runUpdatePass(f.ctx)
		updateHoldCheck(t, err)
		if seen.Answer == censusEmpty {
			return
		}
		select {
		case <-f.ctx.Done():
			t.Fatal("the killed private postmaster left surviving children")
		case <-tick.C:
		}
	}
}

func readBackOutNativeSource(t *testing.T, f updatePGNativeFixture) {
	t.Helper()
	cell, ctx := f.store.cell, f.ctx
	socket, err := os.MkdirTemp("/tmp", "ub-")
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(socket)) })
	updateHoldCheck(t, os.Mkdir(cell.path("logs"), 0o700))
	stop := startUpdateCopyNative(ctx, t, cell, cell.path("pg"), socket, "backout-source")
	defer stop()
	cmd := exec.CommandContext(ctx, filepath.Join(cell.cfg.Binaries.PostgresDir, "psql"), "-X", "-w", "-Atq", "-v", "ON_ERROR_STOP=1",
		"-h", socket, "-p", "15432", "-U", "localcell", "-d", "postgres", "-c", "SELECT datname FROM pg_database WHERE datname = 'witself'")
	cmd.Env = []string{"LC_ALL=C", "LANG=C"}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "witself" {
		t.Fatal("the restarted ordinary database did not return its fixture row")
	}
}

type updatePGDirectionCommitBody struct {
	Version         int    `json:"version"`
	JournalRevision uint64 `json:"journal_revision"`
	Binding         string `json:"binding"`
	Receipt         string `json:"receipt"`
}

type updatePGDirectionFixture struct {
	*updateTicketFixture
	input     updatePGDepartureInput
	selection updateTxnSelection
	original  updateExitChild
	server    updateExitChild
	proc      *censusFake
	extra     string
	signals   string
}

func newUpdatePGDirectionFixture(t *testing.T, meaning update.HandoffMeaning, count int, edit func(*updatePGDirectionCommitBody)) *updatePGDirectionFixture {
	t.Helper()
	return newUpdatePGDirectionFixtureWith(t, meaning, count, edit, updatePGDepartureFixtureOptions{})
}

type updatePGDepartureFixtureOptions struct {
	originalEarlierBoot, ignoreSignals bool
}

func newUpdatePGDirectionFixtureWith(t *testing.T, meaning update.HandoffMeaning, count int, edit func(*updatePGDirectionCommitBody), options updatePGDepartureFixtureOptions) *updatePGDirectionFixture {
	t.Helper()
	const version = 160010
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	ticket := newUpdateTicketFixture(t, cell, updateCopyTestWorking, version)
	f := &updatePGDirectionFixture{updateTicketFixture: ticket, proc: newCensusFake(), signals: filepath.Join(t.TempDir(), "signals")}
	p := f.progressFixture(t)
	proc := f.proc
	if self := os.Getpid(); self != censusFakeSelf {
		proc.processesByID[self] = proc.processesByID[censusFakeSelf]
		delete(proc.processesByID, censusFakeSelf)
	}
	proc.namespace, proc.namespacePIDs = updateTicketTestNamespace(t), strconv.Itoa(os.Getpid())
	for pid, process := range proc.processesByID {
		if pid != 1 {
			process.real, process.effective = os.Geteuid(), os.Geteuid()
		}
	}

	f.progress(t, 11)
	original := updateExitChild{pid: 51, birth: updateExitOldBoot + ":12"}
	if !options.originalEarlierBoot {
		f.original = keepUpdatePGDirectionChild(t, p.dir, f.signals, options.ignoreSignals)
		original = f.original
		proc.processesByID[f.original.pid] = updatePGDirectionCensusChild(p.dir, f.original.birth)
	}
	f.seedSQL(t, update.SQLStart{
		Attempt: updateAttemptFixtureExpected[0].attempt, Birth: original.birth, PID: original.pid,
		Started: 1700000001000000,
	}, original.pid+1, version)
	attempts := updateAttemptFixture{updateProgressFixture: *p, t: t, proc: proc,
		intent: updatePermitFixtureIntent(), permits: filepath.Join(p.dir, "permits")}
	attempts.intent.Scope = f.permitScope()
	attempts.intent.Boot, attempts.intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	attempts.write(attempts.record(updateAttemptFixtureExpected[1]), updatePermitPermitted)
	f.progress(t, 13)
	for _, required := range updateAttemptFixtureExpected[2:] {
		i := attempts.record(required)
		if meaning == update.HandoffActivating && required.role == "server" {
			f.server = keepUpdatePGDirectionChild(t, p.dir, f.signals, options.ignoreSignals)
			proc.processesByID[f.server.pid] = updatePGDirectionCensusChild(p.dir, f.server.birth)
			i.Boot, i.Namespace = linuxRecordBoot(f.server.birth), proc.namespace
			i.ParentPID = os.Getpid()
			var err error
			i.ParentIdentity, _, err = processIdentity(i.ParentPID)
			updateHoldCheck(t, err)
			permitUpdateExitChild(t, f.store, i, f.server)
		} else {
			attempts.write(i, updatePermitPermitted)
		}
	}
	f.extra = attempts.write(attempts.record(updateExitExpectation{"attempt_eeeeeeeeeeeeeeee", "helper", updatePermitPermitted}), updatePermitPermitted)
	f.progress(t, 16)

	seen := attempts.settle()
	evidence := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}
	image := evidence.selection(meaning, false, seen)
	if meaning == update.HandoffCommitted {
		receipt := update.Digest([]byte("independently measured commit receipt"))
		image.Current.Target.Receipt, image.Receipt = receipt, receipt
	}
	if count == 17 {
		body := updatePGDirectionCommitBody{1, image.Revision, image.Current.Target.Binding, image.Receipt}
		if edit != nil {
			edit(&body)
		}
		event := p.events[16]
		updateHoldCheck(t, f.store.appendUpdateProgress(t.Context(), event, progressTestLine(event),
			"commit-verified", updateEvidenceTestJSON(t, body), updateFenceAcknowledgment{}))
	}
	updateHoldCheck(t, os.Remove(f.finalPath()))
	f.input = updatePGDepartureInput{
		prep: f.preparation, plan: f.plan, subject: p.events[0].subject,
		observer: updateTxnFresh{}, source: updateRecoverySource{location: updateRecoveryAtRoot},
		readSelection: func(context.Context) (updateTxnSelection, error) { return f.selection, nil },
	}
	if meaning == update.HandoffCommitted {
		f.input.source.candidate = updateRecoveryAtCopy
		f.input.target = updatePGDepartureTarget{key: f.key, candidate: f.preparation.Data, digest: f.targetDigest}
	}
	f.settle(t)
	image.Count = f.input.progress.progress.head.revision
	var admitted bool
	f.selection, admitted = updateTxnAdmitSelection(f.plan.updatePlanIntent(f.preparation).handoff, image)
	if !admitted {
		t.Fatal("fixture selection failed structural admission")
	}
	scanned, ok := updateTxnScan(f.input.subject, f.input.progress.progress)
	want := updateTxnSourceSelected
	switch meaning {
	case update.HandoffCommitted:
		want = updateTxnCommitSelected
	case update.HandoffActivating:
		want = updateTxnSwitchPending
	}
	if !ok || updateTxnSelect(f.plan.updatePlanIntent(f.preparation), scanned, f.selection, f.input.observer) != want {
		t.Fatal("fixture selection did not establish the intended image")
	}
	var err error
	f.input.attempts, err = f.store.readUpdateAttemptsWith(t.Context(), f.input.subject, f.input.progress, meaning == update.HandoffCommitted, proc)
	updateHoldCheck(t, err)
	wantState := updateAttemptPostgresLive
	wantOriginal := updateExitStillThere
	if options.originalEarlierBoot {
		wantState, wantOriginal = updateAttemptDeparted, updateExitDeparted
	} else if meaning == update.HandoffActivating {
		wantState = updateAttemptRestrictedLive
	}
	if f.input.attempts.state != wantState || f.input.attempts.processes[f.target.Start.Attempt] != wantOriginal {
		t.Fatal("passive fixture did not observe the expected processes")
	}
	return f
}

func TestUpdatePGDepartureSignalChild(t *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "--" {
		return
	}
	mode, path := os.Args[3], os.Args[4]
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGINT, unix.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(done)
	}()
	_, err := io.WriteString(os.Stdout, "ready\n")
	updateHoldCheck(t, err)
	for {
		select {
		case <-done:
			return
		case received := <-signals:
			file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			updateHoldCheck(t, err)
			_, err = io.WriteString(file, strconv.Itoa(os.Getpid())+" "+received.String()+"\n")
			updateHoldCheck(t, err)
			updateHoldCheck(t, file.Close())
			if mode == "ordinary" {
				return
			}
		}
	}
}

func keepUpdatePGDirectionChild(t *testing.T, dir, path string, ignoreSignals bool) updateExitChild {
	t.Helper()
	mode := "ordinary"
	if ignoreSignals {
		mode = "ignore"
	}
	self, err := os.Executable()
	updateHoldCheck(t, err)
	fd := -1
	cmd := exec.Command(self, "-test.run=^TestUpdatePGDepartureSignalChild$", "--", mode, path)
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(), "GORACE=atexit_sleep_ms=0"}
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{PidFD: &fd}
	stdin, err := cmd.StdinPipe()
	updateHoldCheck(t, err)
	stdout, err := cmd.StdoutPipe()
	updateHoldCheck(t, err)
	updateHoldCheck(t, cmd.Start())
	t.Cleanup(func() { _ = stdin.Close() })
	if fd < 0 {
		_ = stdin.Close()
		_ = cmd.Wait()
		t.Fatal("fixture process has no pidfd")
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	ready, done := make(chan string, 1), make(chan struct{})
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line
		_ = cmd.Wait()
		close(done)
	}()
	child := updateExitChild{pid: cmd.Process.Pid, fd: fd, done: done}
	t.Cleanup(func() { child.end(t) })
	select {
	case line := <-ready:
		if line != "ready\n" {
			t.Fatal("fixture process did not enter its signal wait")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixture process timed out entering its signal wait")
	}
	birth, alive, err := processIdentity(cmd.Process.Pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("fixture process did not stay alive")
	}
	child.birth = birth
	return child
}

func updatePGDirectionCensusChild(dir, birth string) *censusFakeProcess {
	p := censusFakeOwn(dir, "/bin/cat", "cat")
	p.start, p.real, p.effective = birth, os.Geteuid(), os.Geteuid()
	return p
}

func (f *updatePGDirectionFixture) settle(t *testing.T) {
	t.Helper()
	var err error
	f.input.progress, f.input.log, err = f.store.cell.settleUpdateProgress(t.Context(), f.store.hold,
		updateLogObserve(t, f.store.cell), f.input.subject, &f.store)
	updateHoldCheck(t, err)
}

func (f *updatePGDirectionFixture) abort(reason updateAbortReason) updateAbortDecision {
	return updateAbortDecision{Operation: f.preparation.OperationID, Generation: f.preparation.Fence.Generation,
		Selected: f.plan.SourceGeneration, Revision: f.selection.journal.revision,
		Events: f.input.progress.progress.head.revision, Reason: reason}
}

func (f *updatePGDirectionFixture) writeAbort(t *testing.T, name string, a updateAbortDecision) {
	t.Helper()
	path := filepath.Join(filepath.Dir(f.copyDir), name)
	updateHoldCheck(t, os.WriteFile(path, updateDisposalRecordBytes(a), 0o600))
	dir, err := os.Open(filepath.Dir(path))
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	updateHoldCheck(t, dir.Sync())
}

type updatePGDirectionEffects struct {
	settlements, other int
}

func watchUpdatePGDirectionEffects(t *testing.T, after func() error) *updatePGDirectionEffects {
	t.Helper()
	got := new(updatePGDirectionEffects)
	prior := afterUpdateDisposalRecordEffect
	afterUpdateDisposalRecordEffect = func(name, site string) error {
		if name == updateAbortName && site == "directory-sync" {
			got.settlements++
			if after != nil {
				return after()
			}
		} else {
			got.other++
		}
		return nil
	}
	t.Cleanup(func() { afterUpdateDisposalRecordEffect = prior })
	return got
}

func (f *updatePGDirectionFixture) heldDirection(t *testing.T, want updateExitReason) updatePGDeparture {
	t.Helper()
	d, err := f.store.checkUpdatePGDeparture(t.Context(), f.input)
	updateHoldCheck(t, err)
	if d.reason != want || d.scope != f.permitScope() {
		t.Fatal("admitted direction did not retain the reason and scope")
	}
	for _, required := range updateAttemptFixtureExpected {
		if !slices.Contains(d.expected, required) {
			t.Fatal("admitted direction omitted a complete-event minimum")
		}
	}
	if !slices.Contains(d.expected, updateExitExpectation{"attempt_eeeeeeeeeeeeeeee", "helper", updatePermitPermitted}) {
		t.Fatal("admitted direction omitted a surviving permitted attempt")
	}
	f.requireLives(t)
	return d
}

func (f *updatePGDirectionFixture) refuse(t *testing.T, assertion string) error {
	t.Helper()
	result, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
	if err == nil || result != (updatePGDepartureResult{}) {
		t.Fatal(assertion)
	}
	f.requireSignals(t)
	f.requireLives(t)
	return err
}

func (f *updatePGDirectionFixture) requireLives(t *testing.T) {
	t.Helper()
	for _, process := range []updateExitChild{f.original, f.server} {
		if process.pid == 0 {
			continue
		}
		birth, alive, err := processIdentity(process.pid)
		updateHoldCheck(t, err)
		if !alive || birth != process.birth {
			t.Fatal("direction or settlement changed a living process")
		}
	}
}

func TestUpdatePGDirectionAbortSettlement(t *testing.T) {
	for _, name := range []string{"missing", "pending_only", "failed_sync", "settled", "settled_missing_candidate", "disposal_ticket", "disposal_complete", "record_changed_during_sync", "selection_changed_during_sync", "unproved_during_sync"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, update.HandoffOwnStaged, 16, nil)
			a := f.abort(updateAbortFailedStep)
			switch name {
			case "pending_only":
				f.writeAbort(t, ".pending-"+updateAbortName, a)
			case "missing":
			default:
				f.writeAbort(t, updateAbortName, a)
			}
			if name == "settled_missing_candidate" {
				updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-moved"))
			}
			if strings.HasPrefix(name, "disposal_") {
				updateHoldCheck(t, os.RemoveAll(f.copyDir))
				ticket := updateDisposalTicket{Operation: f.preparation.OperationID, Generation: f.preparation.Fence.Generation,
					Data: f.preparation.Data, Custody: f.plan.Custody, Copy: updateDisposalIdentity{Device: 1, Inode: 2},
					PG: updateDisposalIdentity{Device: 1, Inode: 3}, Control: [5]string{2: f.preparation.SourceSystem, 3: "shut down"}}
				records := map[string]any{updateDisposalName: ticket}
				if name == "disposal_complete" {
					records[updateDisposedName] = updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}
				}
				for file, record := range records {
					updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(f.copyDir), file), updateDisposalRecordBytes(record), 0o600))
				}
			}
			cut := func() error {
				switch name {
				case "failed_sync":
					return errUpdateStoreRecord
				case "record_changed_during_sync":
					changed := a
					changed.Reason = updateAbortDiscardConsent
					f.writeAbort(t, updateAbortName, changed)
				case "selection_changed_during_sync":
					f.selection.bridge = nil
				case "unproved_during_sync":
					f.store.hold.MarkPublicationUnproved()
				}
				return nil
			}
			effects := watchUpdatePGDirectionEffects(t, cut)
			wantSync := 0
			switch name {
			case "settled", "settled_missing_candidate", "disposal_ticket", "disposal_complete":
				d := f.heldDirection(t, updateExitAbort)
				updateHoldCheck(t, d.recheckUpdatePGDeparture(t.Context()))
				wantSync = 1
			case "failed_sync":
				err := f.refuse(t, "failed abort settlement admitted a departure")
				if !errors.Is(err, errUpdateStoreRecord) {
					t.Fatal("admission lost the directory-sync error")
				}
				wantSync = 1
			case "record_changed_during_sync", "selection_changed_during_sync", "unproved_during_sync":
				if err := f.refuse(t, "authority lost during abort settlement admitted a departure"); !errors.Is(err, errUpdateStoreRecord) {
					t.Fatal("admission lost the guarded settlement refusal")
				}
				wantSync = 1
			default:
				if err := f.refuse(t, "absence of a visible abort admitted a departure"); !errors.Is(err, errUpdateRecoverySelection) {
					t.Fatal("a missing durable abort was refused after selection")
				}
			}
			if effects.settlements != wantSync || effects.other != 0 {
				t.Fatalf("abort effects = %+v, want %d directory settlements", effects, wantSync)
			}
			if name == "pending_only" || name == "missing" {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), updateAbortName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("the direction check published an abort")
				}
			}
		})
	}
}

func TestUpdatePGDirectionExactAbort(t *testing.T) {
	for _, image := range []struct {
		name    string
		meaning update.HandoffMeaning
		reason  updateAbortReason
		other   updateAbortReason
		delta   int64
	}{
		{"staged", update.HandoffOwnStaged, updateAbortFailedStep, updateAbortDiscardConsent, 2},
		{"faulted", update.HandoffFaulted, updateAbortDiscardConsent, updateAbortFailedStep, -2},
	} {
		t.Run(image.name, func(t *testing.T) {
			for _, name := range []string{"revision", "reason", "operation", "source", "generation", "count", "valid"} {
				t.Run(name, func(t *testing.T) {
					f := newUpdatePGDirectionFixture(t, image.meaning, 16, nil)
					a := f.abort(image.reason)
					switch name {
					case "revision":
						a.Revision = uint64(int64(a.Revision) + image.delta)
					case "reason":
						a.Reason = image.other
					case "operation":
						a.Operation = "different-update"
					case "source":
						a.Selected = "different-source"
					case "generation":
						a.Generation++
					case "count":
						a.Events--
					}
					wantStructural := name == "revision" || name == "reason" || name == "valid"
					if a.matchesUpdateAbort(f.preparation, f.plan, 16) != wantStructural {
						t.Fatal("canonical record did not isolate the structural comparison")
					}
					f.writeAbort(t, updateAbortName, a)
					effects := watchUpdatePGDirectionEffects(t, nil)
					if name == "valid" {
						f.heldDirection(t, updateExitAbort)
						if effects.settlements != 1 || effects.other != 0 {
							t.Fatal("exact visible abort was not settled once")
						}
						return
					}
					err := f.refuse(t, "abort with a substituted member admitted a departure")
					want := errUpdateStoreRecord
					if wantStructural {
						want = errUpdateRecoverySelection
					}
					if !errors.Is(err, want) {
						t.Fatal("admission lost the abort reader or exact comparison refusal")
					}
					if *effects != (updatePGDirectionEffects{}) {
						t.Fatal("mismatching abort reached settlement")
					}
				})
			}
		})
	}
}

func TestUpdatePGDirectionUnsettledSelection(t *testing.T) {
	for _, name := range []string{"activating", "reader_error", "unconfirmed", "wrong_observer"} {
		t.Run(name, func(t *testing.T) {
			meaning := update.HandoffOwnStaged
			if name == "activating" {
				meaning = update.HandoffActivating
			}
			f := newUpdatePGDirectionFixture(t, meaning, 16, nil)
			abort := f.abort(updateAbortFailedStep)
			if name == "activating" {
				abort.Revision--
			}
			f.writeAbort(t, updateAbortName, abort)
			want := error(errUpdateRecoverySelection)
			switch name {
			case "reader_error":
				want = errors.New("selection read interrupted")
				f.input.readSelection = func(context.Context) (updateTxnSelection, error) {
					return f.selection, want
				}
			case "unconfirmed":
				f.selection.bridge = nil
			case "wrong_observer":
				f.input.observer = updateTxnContinuous{previous: f.selection.bridge.previous}
			}
			effects := watchUpdatePGDirectionEffects(t, nil)
			if err := f.refuse(t, "an uncertain or activating selection admitted a departure"); !errors.Is(err, want) {
				t.Fatal("admission lost the selection refusal")
			}
			if *effects != (updatePGDirectionEffects{}) {
				t.Fatal("an uncertain or activating selection reached abort settlement")
			}
		})
	}
}

func TestUpdatePGDirectionOpenPrefix(t *testing.T) {
	for _, image := range []struct {
		name    string
		meaning update.HandoffMeaning
		reason  updateAbortReason
	}{
		{"staged", update.HandoffOwnStaged, updateAbortFailedStep},
		{"faulted", update.HandoffFaulted, updateAbortDiscardConsent},
	} {
		t.Run(image.name, func(t *testing.T) {
			for _, name := range []string{"orphan", "proposed", "complete_only", "closed", "terminal"} {
				t.Run(name, func(t *testing.T) {
					f := newUpdatePGDirectionFixture(t, image.meaning, 16, nil)
					f.writeAbort(t, updateAbortName, f.abort(image.reason))
					p := f.progressFixture(t)
					switch name {
					case "orphan", "proposed", "complete_only":
						event := p.events[16]
						p.seed(t, event, progressTestLine(event), name != "orphan")
						f.settle(t)
						if name == "orphan" && f.input.progress.replay.number != 17 ||
							name != "orphan" && f.input.progress.proposed.link != event.link {
							t.Fatal("fixture lost the next event evidence")
						}
						if name == "complete_only" {
							var err error
							f.input.progress, err = f.store.cell.observeUpdateProgressPrefix(t.Context(), f.input.log, f.input.subject, true)
							updateHoldCheck(t, err)
							f.input.progress.progress.tail = updateTxnCleanTail
						}
					case "closed":
						path := f.store.cell.path(repairLog)
						repairSeed(t, f.store.cell, updateLogContents(t, path)+updateTerminalLine(time.Now().UTC()))
						f.input.log = updateLogObserve(t, f.store.cell)
						if !f.input.log.updateComplete || f.input.log.pending != nil {
							t.Fatal("fixture did not close the operation")
						}
					case "terminal":
						f.writeTerminal(t)
						_, raw, err := readUpdateTerminal(t.Context(), filepath.Join(p.dir, "terminal.json"),
							f.preparation, f.input.progress.progress.head, updateTerminalAborted)
						if err != nil || raw == nil {
							t.Fatal("fixture did not publish a valid aborted terminal record")
						}
					}
					effects := watchUpdatePGDirectionEffects(t, nil)
					err := f.refuse(t, "a closed, terminal, or inconsistent prefix admitted departure")
					if name == "closed" && !errors.Is(err, errUpdatePartialState) {
						t.Fatal("a closed operation was refused after the open-log check")
					}
					if *effects != (updatePGDirectionEffects{}) {
						t.Fatal("a closed, terminal, or inconsistent prefix reached settlement")
					}
				})
			}
		})
	}
}

func (f *updatePGDirectionFixture) writeTerminal(t *testing.T) {
	t.Helper()
	head := f.input.progress.progress.head
	r := updateTerminalRecord{Version: 1, Operation: f.preparation.OperationID, Direction: updateTerminalAborted,
		Events: head.revision, Last: head.id, Generation: f.preparation.Fence.Generation, Data: f.preparation.Initial.Data,
		Writer: f.preparation.Witness, At: time.Now().UTC()}
	updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(f.copyDir), "terminal.json"), updateEvidenceTestJSON(t, r), 0o600))
}

func TestUpdatePGDirectionCommitEvent(t *testing.T) {
	for _, row := range []struct {
		name  string
		count int
		edit  func(*updatePGDirectionCommitBody)
	}{
		{"incomplete", 16, nil},
		{"revision", 17, func(b *updatePGDirectionCommitBody) { b.JournalRevision++ }},
		{"binding", 17, func(b *updatePGDirectionCommitBody) { b.Binding = update.Digest([]byte("another binding")) }},
		{"receipt", 17, func(b *updatePGDirectionCommitBody) { b.Receipt = update.Digest([]byte("another receipt")) }},
		{"valid", 17, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, update.HandoffCommitted, row.count, row.edit)
			effects := watchUpdatePGDirectionEffects(t, nil)
			if row.name == "valid" {
				d := f.heldDirection(t, updateExitCommit)
				updateHoldCheck(t, d.recheckUpdatePGDeparture(t.Context()))
			} else {
				err := f.refuse(t, "missing or mismatching commit event admitted a departure")
				if row.name == "incomplete" && !errors.Is(err, errUpdateRecoverySelection) {
					t.Fatal("an incomplete commit was refused after the complete-event check")
				}
			}
			if *effects != (updatePGDirectionEffects{}) {
				t.Fatal("committed selection reached abort settlement")
			}
		})
	}
}

func TestUpdatePGDirectionCommitEvidence(t *testing.T) {
	for _, name := range []string{"no_relation", "digest", "target_operation", "target_candidate", "no_decoded_commit", "no_decoded_health", "no_private_location", "moved_candidate", "abort_conflict", "terminal_conflict", "move_ticket", "landing_orphan", "landing_proposed"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, update.HandoffCommitted, 17, nil)
			if _, err := os.Lstat(f.finalPath()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture has a final SQL record")
			}
			switch name {
			case "no_relation":
				f.input.target = updatePGDepartureTarget{}
			case "digest":
				f.input.target.digest = update.Digest([]byte("different SQL target"))
			case "target_operation":
				f.input.target.key.operation = "different-update"
			case "target_candidate":
				f.input.target.candidate = "different-candidate"
			case "no_decoded_commit":
				f.input.progress.evidence[16].Commit = nil
			case "no_decoded_health":
				f.input.progress.evidence[15].Health = nil
			case "no_private_location":
				f.input.source.candidate = 0
			case "moved_candidate":
				updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-moved"))
			case "abort_conflict":
				a := f.abort(updateAbortFailedStep)
				a.Events = 16
				a.Revision -= 2
				f.writeAbort(t, updateAbortName, a)
			case "terminal_conflict":
				f.writeTerminal(t)
			case "move_ticket":
				f.writeMoveTicket(t)
			case "landing_orphan", "landing_proposed":
				p := f.progressFixture(t)
				event := p.events[17]
				p.seed(t, event, progressTestLine(event), name == "landing_proposed")
				f.settle(t)
				if name == "landing_orphan" && f.input.progress.replay.number != 18 ||
					name == "landing_proposed" && f.input.progress.proposed.link != event.link {
					t.Fatal("fixture did not retain the uncompleted landing evidence")
				}
			}
			effects := watchUpdatePGDirectionEffects(t, nil)
			_ = f.refuse(t, "commit with unavailable or conflicting departure evidence was admitted")
			if *effects != (updatePGDirectionEffects{}) {
				t.Fatal("committed refusal reached abort settlement")
			}
		})
	}
}

func TestUpdatePGDirectionOperationContext(t *testing.T) {
	f := newUpdatePGDirectionFixture(t, update.HandoffOwnStaged, 16, nil)
	f.writeAbort(t, updateAbortName, f.abort(updateAbortFailedStep))
	bridge := f.selection.bridge
	bridge.continuous = true
	f.input.observer = updateTxnContinuous{previous: bridge.previous, settlement: updateTxnNoSettlement}
	operation, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	step, stop := context.WithCancel(WithUpdateOperation(t.Context(), operation))
	t.Cleanup(stop)
	reads := 0
	f.input.readSelection = func(ctx context.Context) (updateTxnSelection, error) {
		if ctx != operation {
			t.Fatal("selection reader lost the retained operation context")
		}
		reads++
		stop()
		return f.selection, nil
	}
	effects := watchUpdatePGDirectionEffects(t, nil)
	d, err := f.store.checkUpdatePGDeparture(step, f.input)
	updateHoldCheck(t, err)
	if d.reason != updateExitAbort || effects.settlements != 1 || effects.other != 0 || reads != 3 {
		t.Fatal("a cancelled step displaced the held abort settlement")
	}
	if err := d.recheckUpdatePGDeparture(step); !errors.Is(err, context.Canceled) || reads != 3 {
		t.Fatal("repeat admission used a cancelled incoming step")
	}
	updateHoldCheck(t, d.recheckUpdatePGDeparture(t.Context()))
	if reads != 4 || effects.settlements != 1 {
		t.Fatal("repeat admission changed the held effect boundary")
	}
	cancel()
	if err := d.recheckUpdatePGDeparture(t.Context()); err == nil || reads != 4 {
		t.Fatal("repeat admission replaced the cancelled operation context")
	}
	f.requireLives(t)
}

func (f *updatePGDirectionFixture) writeMoveTicket(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "base", "100"), []byte("candidate has worked"), 0o600))
	old, err := os.Open(f.source())
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, old.Close()) }()
	candidate, err := os.Open(f.candidate())
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, candidate.Close()) }()
	oldInventory, err := digestUpdateLandTree(t.Context(), old)
	updateHoldCheck(t, err)
	newInventory, err := digestUpdateLandTree(t.Context(), candidate)
	updateHoldCheck(t, err)
	control, err := os.ReadFile(filepath.Join(f.source(), "global", "pg_control"))
	updateHoldCheck(t, err)
	ticket := update.MoveTicket{Version: 1, Generation: f.key.generation, InstallationID: f.key.installation,
		OperationID: f.key.operation, Root: f.store.scope.Root, Lineage: f.preparation.Initial.Lineage,
		OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
		OldData: f.preparation.Initial.Data, NewData: f.preparation.Data, OldControl: update.Digest(control),
		OldState: update.MoveSourceDiffers, NewInventory: newInventory,
		Target: update.ManifestTuple{PostgreSQLVersion: updateTicketVersions[0], ServerVersion: updateTicketVersions[1],
			WorkerVersion: updateTicketVersions[2], LastVerifiedSchemaVersion: f.plan.SchemaTo.Core},
		Witness: update.Digest([]byte("witness record")), Final: struct{ Attempt, Digest string }{"attempt_aaaaaaaaaaaaaaaa", update.Digest([]byte("final SQL record"))}}
	if oldInventory != newInventory {
		ticket.OldState, ticket.OldInventory = update.MoveSourceExact, oldInventory
	}
	raw, err := ticket.Canonical()
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
	recoverySourceSyncDirectories(t, filepath.Dir(f.ticketPath()))
}

func TestUpdatePGDirectionRecheck(t *testing.T) {
	for _, committed := range []bool{false, true} {
		way := "abort"
		if committed {
			way = "commit"
		}
		t.Run(way, func(t *testing.T) {
			for _, name := range []string{"plain", "attempted", "unproved_before", "unproved_between", "operation_hold", "host_hold", "installation_hold", "fence_time", "operation", "replace_source", "remove_extra", "lower_extra"} {
				t.Run(name, func(t *testing.T) {
					meaning, count, reason := update.HandoffOwnStaged, 16, updateExitAbort
					if committed {
						meaning, count, reason = update.HandoffCommitted, 17, updateExitCommit
					}
					f := newUpdatePGDirectionFixture(t, meaning, count, nil)
					if !committed {
						f.writeAbort(t, updateAbortName, f.abort(updateAbortFailedStep))
					}
					effects := watchUpdatePGDirectionEffects(t, nil)
					if name == "unproved_before" {
						f.store.hold.MarkPublicationUnproved()
						updateHoldCheck(t, f.store.hold.RevalidatePair(t.Context(), f.store.scope.Root))
						updateHoldCheck(t, f.host.RevalidateAt(t.Context(), f.store.scope.Root, updateHoldHostFile))
						_ = f.refuse(t, "publication uncertainty admitted initial departure")
						if *effects != (updatePGDirectionEffects{}) {
							t.Fatal("unproved publication reached abort settlement")
						}
						return
					}
					if name == "attempted" {
						f.store.hold.MarkPublicationAttempted()
					}
					authorized := true
					if name == "installation_hold" {
						f.store.installation = updateStoreTestInstallation(func(context.Context, string) error {
							if !authorized {
								return errUpdateStoreScope
							}
							return nil
						})
					}
					d := f.heldDirection(t, reason)
					switch name {
					case "unproved_between":
						f.store.hold.MarkPublicationUnproved()
					case "operation_hold":
						updateHoldCheck(t, f.store.hold.Close())
					case "host_hold":
						updateHoldCheck(t, f.host.Close())
					case "installation_hold":
						authorized = false
					case "fence_time":
						fence := f.preparation.Fence
						fence.Since = fence.Since.Add(time.Second)
						updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
					case "operation":
						path := f.store.cell.path(repairLog)
						original := updateLogContents(t, path)
						old, replacement := journalUpdateTestOpen(f.preparation.OperationID), journalUpdateTestOpen("different-update")
						changed := bytes.Replace([]byte(original), []byte(old), []byte(replacement), 1)
						if bytes.Equal(changed, []byte(original)) {
							t.Fatal("fixture did not change the opened operation")
						}
						repairSeed(t, f.store.cell, string(changed))
					case "replace_source":
						updateHoldCheck(t, os.Rename(f.source(), f.source()+"-moved"))
						updateHoldCheck(t, os.Mkdir(f.source(), 0o700))
					case "remove_extra":
						updateHoldCheck(t, os.RemoveAll(f.extra))
					case "lower_extra":
						updateHoldCheck(t, os.Remove(filepath.Join(f.extra, updatePermitFiles[2])))
					}
					err := d.recheckUpdatePGDeparture(t.Context())
					if name == "plain" || name == "attempted" {
						updateHoldCheck(t, err)
					} else if err == nil {
						t.Fatal("repeat direction check admitted changed held evidence")
					}
					wantSync := 1
					if committed {
						wantSync = 0
					}
					if effects.settlements != wantSync || effects.other != 0 {
						t.Fatal("repeat direction check changed disposal records")
					}
					f.requireLives(t)
				})
			}
		})
	}
}

func (f *updatePGDirectionFixture) finalFor(t *testing.T, start update.SQLStart) update.SQLEvidence {
	t.Helper()
	final := updateSQLStoreFinal(t, f.target)
	final.Start = start
	final.Reading.Backend = start.PID + 1
	return final
}

func (f *updatePGDirectionFixture) finalForPath(attempt string) string {
	return filepath.Join(filepath.Dir(f.copyDir), "sql-final-"+attempt+".json")
}

func (f *updatePGDirectionFixture) rereadAttempts(t *testing.T, committed bool) {
	t.Helper()
	var err error
	f.input.attempts, err = f.store.readUpdateAttemptsWith(t.Context(), f.input.subject, f.input.progress, committed, f.proc)
	updateHoldCheck(t, err)
}

func (f *updatePGDirectionFixture) retain(t *testing.T, child updateExitChild, start update.SQLStart) (updateLaunchedProcess, updatePGIncarnation) {
	t.Helper()
	last := f.input.attempts.lastPG
	if child.pid != last.Binding.PID || child.birth != last.Binding.Identity || start.Attempt != last.Intent.Attempt {
		t.Fatal("fixture retained a process outside the last permission")
	}
	f.store.hold.mu.Lock()
	f.store.hold.privatePGPermission = last.PermissionDigest
	f.store.hold.mu.Unlock()
	return updatePGDepartureRetained(t, child, start)
}

func updatePGDepartureRetained(t *testing.T, child updateExitChild, start update.SQLStart) (updateLaunchedProcess, updatePGIncarnation) {
	t.Helper()
	fd, err := unix.Dup(child.fd)
	updateHoldCheck(t, err)
	handle := os.NewFile(uintptr(fd), "fixture retained PostgreSQL pidfd")
	t.Cleanup(func() { updateHoldCheck(t, handle.Close()) })
	return updateLaunchedProcess{Handle: handle, PID: start.PID, Identity: start.Birth, Attempt: start.Attempt},
		updatePGIncarnation{PID: start.PID, Birth: start.Birth, Started: start.Started}
}

func (f *updatePGDirectionFixture) recovery(t *testing.T, ignoreSignals bool) (updateExitChild, update.SQLStart) {
	t.Helper()
	child := keepUpdatePGDirectionChild(t, filepath.Dir(f.copyDir), f.signals, ignoreSignals)
	start := update.SQLStart{Attempt: "attempt_2222222222222222", Birth: child.birth, PID: child.pid, Started: f.target.Start.Started + 100}
	f.permit(t, start, 2)
	f.proc.processesByID[child.pid] = updatePGDirectionCensusChild(filepath.Dir(f.copyDir), child.birth)
	f.rereadAttempts(t, true)
	if f.input.attempts.state != updateAttemptPostgresLive || f.input.attempts.lastPG.Intent.Attempt != start.Attempt {
		t.Fatal("fixture failed to observe the living numbered recovery")
	}
	return child, start
}

func watchUpdatePGDepartureOpen(t *testing.T, file string) func() bool {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	_, err = unix.InotifyAddWatch(fd, file, unix.IN_OPEN)
	updateHoldCheck(t, err)
	return func() bool {
		t.Helper()
		var event [4096]byte
		n, err := unix.Read(fd, event[:])
		if errors.Is(err, unix.EAGAIN) {
			return false
		}
		updateHoldCheck(t, err)
		return n > 0
	}
}

func TestUpdatePGDepartureCallbackArguments(t *testing.T) {
	f := newUpdatePGDirectionFixture(t, update.HandoffCommitted, 17, nil)
	d := f.heldDirection(t, updateExitCommit)
	facts := f.input.attempts
	last := facts.lastPG
	if !d.checkUpdatePGDepartureFinal(t.Context(), facts, nil, nil, last.Intent, last.Binding) {
		t.Fatal("exact inherited callback refused proved absence")
	}
	for _, row := range []struct {
		name string
		edit func(*updatePermitIntent, *updatePermitBinding)
	}{
		{"program", func(i *updatePermitIntent, _ *updatePermitBinding) { i.Program = "different/postgres" }},
		{"attempt", func(i *updatePermitIntent, _ *updatePermitBinding) { i.Attempt = "attempt_zyxwvutsrqponmlk" }},
		{"scope", func(i *updatePermitIntent, _ *updatePermitBinding) { i.Scope.Operation = "different-operation" }},
		{"role", func(i *updatePermitIntent, _ *updatePermitBinding) { i.Role = updatePGPermitRole(true) }},
		{"number", func(i *updatePermitIntent, _ *updatePermitBinding) { i.Number++ }},
		{"binding", func(_ *updatePermitIntent, b *updatePermitBinding) {
			b.Intent = update.Digest([]byte("changed intent link"))
		}},
		{"pid", func(_ *updatePermitIntent, b *updatePermitBinding) { b.PID++ }},
		{"birth", func(_ *updatePermitIntent, b *updatePermitBinding) { b.Identity += "0" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			intent, binding := last.Intent, last.Binding
			row.edit(&intent, &binding)
			if d.checkUpdatePGDepartureFinal(t.Context(), facts, nil, nil, intent, binding) {
				t.Fatal("substituted callback argument authorized departure")
			}
			f.requireLives(t)
		})
	}
	t.Run("reread_relinked_chain", func(t *testing.T) {
		changed := last.Intent
		changed.Program = "different/postgres"
		intent := updatePermitTestJSON(t, changed)
		binding := last.Binding
		binding.Intent = update.Digest(intent)
		bound := updatePermitTestJSON(t, binding)
		permission := updatePermitTestJSON(t, updatePermitPermission{update.Digest(bound)})
		files := [3][]byte{intent, bound, permission}
		dir := filepath.Join(filepath.Dir(f.copyDir), "permits", changed.Attempt)
		for index, file := range updatePermitFiles {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, file), files[index], 0o600))
		}
		permits, err := readUpdatePermits(t.Context(), f.store.scope.Root, last.Intent.Scope)
		updateHoldCheck(t, err)
		if current := permits[changed.Attempt]; current.State != updatePermitPermitted || current.Intent != changed || current.Binding != binding {
			t.Fatal("fixture failed to exchange the permit for a valid relinked chain")
		}
		if d.checkUpdatePGDepartureFinal(t.Context(), facts, nil, nil, last.Intent, last.Binding) {
			t.Fatal("callback reused the passive permission instead of reading the permit chain again")
		}
		f.requireLives(t)
	})
}

func TestUpdatePGDepartureCallbackOwnFinal(t *testing.T) {
	for _, row := range []string{"exact", "missing_retained", "missing_incarnation", "no_final", "pending_final", "wrong_stamp", "wrong_started"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, update.HandoffCommitted, 17, nil)
			last := f.input.attempts.lastPG
			launch, incarnation := f.retain(t, f.original, f.target.Start)
			retained, inc := &launch, &incarnation
			if row == "pending_final" {
				pending := filepath.Join(filepath.Dir(f.finalPath()), ".pending-"+filepath.Base(f.finalPath()))
				writeUpdateTicketEvidence(t, pending, f.finalFor(t, f.target.Start))
			} else if row != "no_final" {
				final := f.finalFor(t, f.target.Start)
				writeUpdateTicketEvidence(t, f.finalPath(), final)
				if read, err := f.store.readUpdateFinalSQL(t.Context(), f.key, last.Intent.Attempt); err != nil || read != final {
					t.Fatal("fixture did not give the historical reader exact final evidence")
				}
			}
			switch row {
			case "missing_retained":
				retained = nil
			case "missing_incarnation":
				inc = nil
			case "wrong_stamp":
				f.store.hold.mu.Lock()
				f.store.hold.privatePGPermission = update.Digest([]byte("a different private launch"))
				f.store.hold.mu.Unlock()
			case "wrong_started":
				inc.Started++
			}
			d := f.heldDirection(t, updateExitCommit)
			want := row == "exact"
			if got := d.checkUpdatePGDepartureFinal(t.Context(), f.input.attempts, retained, inc, last.Intent, last.Binding); got != want {
				t.Fatalf("own-launch callback permission = %t, want %t", got, want)
			}
			f.requireLives(t)
		})
	}
}

func TestUpdatePGDepartureCallbackInheritedDoesNotUseProfile(t *testing.T) {
	f := newUpdatePGDirectionFixture(t, update.HandoffCommitted, 17, nil)
	old := f.store.hold
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
	f.rereadAttempts(t, true)
	if f.store.hold == old || f.input.attempts.state != updateAttemptPostgresLive {
		t.Fatal("fixture did not reacquire around a surviving original postmaster")
	}
	dir := filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir, updatePGSocketDir)
	updateHoldCheck(t, os.MkdirAll(dir, 0o700))
	socket, err := os.Open(dir)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, socket.Close()) })
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: updatePGSocketPath(socket), Net: "unix"})
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, listener.Close()) })
	profile := filepath.Join(filepath.Dir(dir), updatePGRecoveryHBA)
	updateHoldCheck(t, os.WriteFile(profile, []byte("fixture profile"), 0o600))
	profileOpened := watchUpdatePGDepartureOpen(t, profile)
	d := f.heldDirection(t, updateExitCommit)
	last := f.input.attempts.lastPG
	for _, exact := range []bool{false, true} {
		if exact {
			writeUpdateTicketEvidence(t, f.finalPath(), f.finalFor(t, f.target.Start))
		}
		if !d.checkUpdatePGDepartureFinal(t.Context(), f.input.attempts, nil, nil, last.Intent, last.Binding) {
			t.Fatal("inherited server without a retained profile was refused")
		}
	}
	updateHoldCheck(t, listener.SetDeadline(time.Now().Add(20*time.Millisecond)))
	session, err := listener.AcceptUnix()
	if session != nil {
		_ = session.Close()
		t.Fatal("inherited callback opened a live PostgreSQL connection")
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("fixture did not observe the uncontacted PostgreSQL socket")
	}
	if profileOpened() {
		t.Fatal("inherited callback opened the server's profile")
	}
	f.requireSignals(t)
	f.requireLives(t)
}

func TestUpdatePGDepartureCallbackNumbered(t *testing.T) {
	for _, row := range []string{"other_exact", "other_absent", "own", "earlier_launch", "bound_helper", "higher_departed", "higher_parent", "last_damaged", "earlier_damaged", "exchanged_target"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdatePGDirectionFixtureWith(t, update.HandoffCommitted, 17, nil, updatePGDepartureFixtureOptions{originalEarlierBoot: row != "earlier_launch"})
			if row == "earlier_launch" {
				f.original.end(t)
				delete(f.proc.processesByID, f.original.pid)
			}
			child, start := f.recovery(t, false)
			last := f.input.attempts.lastPG
			if row != "other_absent" {
				writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), f.finalFor(t, start))
			}
			writeUpdateTicketEvidence(t, f.finalPath(), f.finalFor(t, f.target.Start))
			var retained *updateLaunchedProcess
			var inc *updatePGIncarnation
			intent, binding := last.Intent, last.Binding
			switch row {
			case "own":
				p, i := f.retain(t, child, start)
				retained, inc = &p, &i
			case "earlier_launch":
				f.store.hold.mu.Lock()
				f.store.hold.privatePGPermission = last.PermissionDigest
				f.store.hold.mu.Unlock()
				p, i := updatePGDepartureRetained(t, f.original, f.target.Start)
				retained, inc = &p, &i
			case "bound_helper":
				p := f.progressFixture(t)
				attempts := updateAttemptFixture{updateProgressFixture: *p, t: t, permits: filepath.Join(p.dir, "permits")}
				helper := last.Intent
				helper.Number++
				helper.Attempt = "attempt_gggggggggggggggg"
				helper.Boot, helper.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
				attempts.write(helper, updatePermitBound)
				f.rereadAttempts(t, true)
				observed := f.input.attempts.attempts[helper.Attempt]
				if observed.State != updatePermitBound || f.input.attempts.lastPG != last {
					t.Fatal("fixture did not leave a merely bound helper")
				}
				intent, binding = observed.Intent, observed.Binding
			case "higher_departed", "higher_parent":
				higher := last.Intent
				higher.Number++
				higher.Attempt = "attempt_gggggggggggggggg"
				if row == "higher_departed" {
					higher.Boot, higher.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
				} else {
					higher.ParentPID, higher.ParentIdentity = child.pid, child.birth
				}
				updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), higher))
				f.rereadAttempts(t, true)
				if f.input.attempts.lastPG != last || f.input.attempts.attempts[higher.Attempt].State != updatePermitIntentOnly {
					t.Fatal("fixture did not leave a higher attempt without permission")
				}
			case "last_damaged":
				updateHoldCheck(t, os.WriteFile(f.finalForPath(start.Attempt), []byte("{}"), 0o600))
			case "earlier_damaged":
				updateHoldCheck(t, os.WriteFile(f.finalPath(), []byte("{}"), 0o600))
			case "exchanged_target":
				target := f.target
				target.Reading.Backend += 200
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				final := updateSQLStoreFinal(t, target)
				final.Start, final.Reading.Backend = start, start.PID+1
				writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), final)
				if got, err := f.store.readUpdateFinalSQL(t.Context(), f.key, start.Attempt); err != nil || got != final || got.Previous == f.targetDigest {
					t.Fatal("fixture did not exchange the SQL pair for a valid pair with another target")
				}
			}
			d, err := f.store.checkUpdatePGDeparture(t.Context(), f.input)
			updateHoldCheck(t, err)
			openedEarlier := watchUpdatePGDepartureOpen(t, f.finalPath())
			want := slices.Contains([]string{"other_exact", "other_absent", "own", "higher_departed", "earlier_damaged"}, row)
			if got := d.checkUpdatePGDepartureFinal(t.Context(), f.input.attempts, retained, inc, intent, binding); got != want {
				t.Fatalf("numbered callback permission = %t, want %t", got, want)
			}
			if openedEarlier() {
				t.Fatal("callback opened the earlier attempt's final record")
			}
			if row == "higher_departed" || row == "higher_parent" {
				f.stoppedControl(t, "shut down")
				got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
				if row == "higher_parent" {
					if err == nil || got.restricted.restrictedGone || got.restricted.state != updateExitStillThere || got.stopped != (updatePGStopResult{}) {
						t.Fatal("private departure passed a live launcher with no permit")
					}
					f.requireSignals(t)
				} else {
					updateHoldCheck(t, err)
					if got.last != last || !got.final.Final || got.final.Start.Attempt != start.Attempt || got.stopped.allGone == nil {
						t.Fatal("departed later launcher displaced the last usable permission")
					}
					f.requireSignals(t, strconv.Itoa(child.pid)+" interrupt")
				}
			}
		})
	}
}

func (f *updatePGDirectionFixture) requireSignals(t *testing.T, want ...string) {
	t.Helper()
	raw, err := os.ReadFile(f.signals)
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	if got := strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' }); !slices.Equal(got, want) {
		t.Fatalf("received signal sequence = %v, want %v", got, want)
	}
}

func (f *updatePGDirectionFixture) stoppedControl(t *testing.T, state string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata"))
	updateHoldCheck(t, err)
	text := strings.Replace(string(raw), "Database cluster state: shut down", "Database cluster state: "+state, 1)
	text += "printf '%s\\n' 'max_connections setting: 100' 'max_worker_processes setting: 8' 'max_wal_senders setting: 10' 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64'\n"
	writeUpdateTargetControl(t, &f.store, updateTicketFixtureProgram, []byte(text))
	f.controlDigest = f.store.targetControlDigest
}

func TestUpdatePGDepartureEntranceRefusals(t *testing.T) {
	for _, row := range []struct {
		name    string
		meaning update.HandoffMeaning
		count   int
	}{
		{"staged_missing_abort", update.HandoffOwnStaged, 16},
		{"staged_pending_abort", update.HandoffOwnStaged, 16},
		{"faulted_wrong_reason", update.HandoffFaulted, 16},
		{"abort_failed_sync", update.HandoffOwnStaged, 16},
		{"activation_pending", update.HandoffActivating, 16},
		{"uncertain", update.HandoffOwnStaged, 16},
		{"orphan_commit", update.HandoffOwnStaged, 16},
		{"proposed_commit", update.HandoffFaulted, 16},
		{"commit_without_17", update.HandoffCommitted, 16},
		{"commit_without_target", update.HandoffCommitted, 17},
		{"commit_with_ticket", update.HandoffCommitted, 17},
		{"unproved_abort", update.HandoffOwnStaged, 16},
		{"unproved_commit", update.HandoffCommitted, 17},
		{"missing_surviving_attempt", update.HandoffOwnStaged, 16},
		{"lowered_surviving_phase", update.HandoffCommitted, 17},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, row.meaning, row.count, nil)
			if row.meaning != update.HandoffCommitted && row.name != "staged_missing_abort" {
				abort := f.abort(updateAbortFailedStep)
				name := updateAbortName
				if row.meaning == update.HandoffActivating {
					abort.Revision--
				}
				if row.name == "staged_pending_abort" {
					name = ".pending-" + name
				}
				if row.name == "proposed_commit" {
					abort.Reason = updateAbortDiscardConsent
				}
				f.writeAbort(t, name, abort)
			}
			switch row.name {
			case "uncertain":
				f.selection.bridge = nil
			case "orphan_commit", "proposed_commit":
				p := f.progressFixture(t)
				p.seed(t, p.events[16], progressTestLine(p.events[16]), row.name == "proposed_commit")
				f.settle(t)
			case "commit_without_target":
				f.input.target = updatePGDepartureTarget{}
			case "commit_with_ticket":
				f.writeMoveTicket(t)
			case "unproved_abort", "unproved_commit":
				f.store.hold.MarkPublicationUnproved()
			case "missing_surviving_attempt":
				updateHoldCheck(t, os.RemoveAll(f.extra))
			case "lowered_surviving_phase":
				updateHoldCheck(t, os.Remove(filepath.Join(f.extra, updatePermitFiles[2])))
			}
			effects := watchUpdatePGDirectionEffects(t, func() error { return errUpdateStoreRecord })
			result, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
			if err == nil || result != (updatePGDepartureResult{}) {
				t.Fatal("unproved direction reached an active departure stage")
			}
			settlements := 0
			if row.name == "abort_failed_sync" {
				settlements = 1
			}
			if *effects != (updatePGDirectionEffects{settlements: settlements}) {
				t.Fatal("refusal used the wrong abort settlement boundary")
			}
			f.requireSignals(t)
			f.requireLives(t)
		})
	}
}

func TestUpdatePGDepartureAbortEscalation(t *testing.T) {
	for _, row := range []string{"valid", "attempted", "reason_after_fast", "unproved_after_fast", "reason_before_private", "fence_before_private", "operation_before_private", "H_before_private", "OP_before_private", "installation_before_private"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdatePGDirectionFixtureWith(t, update.HandoffOwnStaged, 16, nil, updatePGDepartureFixtureOptions{ignoreSignals: true})
			f.writeAbort(t, updateAbortName, f.abort(updateAbortFailedStep))
			f.store.cell.cfg.Timeout = 200 * time.Millisecond
			f.stoppedControl(t, "in production")
			authorized := true
			if row == "installation_before_private" {
				f.store.installation = updateStoreTestInstallation(func(context.Context, string) error {
					if !authorized {
						return errUpdateStoreScope
					}
					return nil
				})
			}
			if row == "attempted" {
				f.store.hold.MarkPublicationAttempted()
			}
			reads := 0
			f.input.readSelection = func(context.Context) (updateTxnSelection, error) {
				reads++
				if reads == 4 {
					switch row {
					case "reason_before_private":
						f.writeAbort(t, updateAbortName, f.abort(updateAbortDiscardConsent))
					case "fence_before_private":
						fence := f.preparation.Fence
						fence.Since = fence.Since.Add(time.Second)
						updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
					case "operation_before_private":
						path := f.store.cell.path(repairLog)
						before := updateLogContents(t, path)
						after := strings.Replace(before, journalUpdateTestOpen(f.preparation.OperationID), journalUpdateTestOpen("different-update"), 1)
						if before == after {
							t.Fatal("fixture did not exchange the open operation")
						}
						repairSeed(t, f.store.cell, after)
					case "H_before_private":
						updateHoldCheck(t, f.host.Close())
					case "OP_before_private":
						updateHoldCheck(t, f.store.hold.Close())
					case "installation_before_private":
						authorized = false
					}
				}
				if reads == 5 {
					switch row {
					case "reason_after_fast":
						f.writeAbort(t, updateAbortName, f.abort(updateAbortDiscardConsent))
					case "unproved_after_fast":
						f.store.hold.MarkPublicationUnproved()
					}
				}
				return f.selection, nil
			}
			effects := watchUpdatePGDirectionEffects(t, nil)
			got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
			if !got.restricted.restrictedGone || effects.settlements != 1 || effects.other != 0 {
				t.Fatal("valid initial abort did not settle and prove restricted departure")
			}
			interrupt := strconv.Itoa(f.original.pid) + " interrupt"
			switch row {
			case "valid", "attempted":
				updateHoldCheck(t, err)
				if got.stopped.allGone == nil || !got.stopped.mayBeDirty || got.stopped.allGone.reason != updateExitAbort ||
					got.stopped.allGone.hold != f.store.hold || got.stopped.allGone.scope != f.permitScope() {
					t.Fatal("hard abort did not return its actual complete departure")
				}
				f.requireSignals(t, interrupt, interrupt)
			case "reason_after_fast", "unproved_after_fast":
				if err == nil || got.stopped.allGone != nil || got.stopped.mayBeDirty || got.stopped.state != updateExitStillThere || reads != 5 {
					t.Fatal("changed authority after fast abort reached hard escalation")
				}
				f.requireSignals(t, interrupt)
				f.requireLives(t)
			default:
				if err == nil || got.stopped != (updatePGStopResult{}) {
					t.Fatal("changed authority after restricted departure reached the private stage")
				}
				f.requireSignals(t)
				f.requireLives(t)
			}
		})
	}
}

func TestUpdatePGDepartureAbortMissingCandidate(t *testing.T) {
	f := newUpdatePGDirectionFixtureWith(t, update.HandoffFaulted, 16, nil, updatePGDepartureFixtureOptions{originalEarlierBoot: true})
	f.writeAbort(t, updateAbortName, f.abort(updateAbortDiscardConsent))
	updateHoldCheck(t, os.RemoveAll(f.candidate()))
	got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
	updateHoldCheck(t, err)
	gone := got.stopped.allGone
	if !got.restricted.restrictedGone || gone == nil || gone.hold != f.store.hold || gone.reason != updateExitAbort ||
		gone.scope != f.permitScope() || len(gone.attempts) != len(f.input.attempts.attempts) {
		t.Fatal("interrupted disposal without a candidate lost the complete abort departure")
	}
	f.requireSignals(t)
}

func TestUpdatePGDepartureCommitReobservation(t *testing.T) {
	for _, row := range []string{"gone_during_callback", "child_left", "live_refusal", "live_after_fast"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdatePGDirectionFixtureWith(t, update.HandoffCommitted, 17, nil, updatePGDepartureFixtureOptions{ignoreSignals: true})
			f.store.cell.cfg.Timeout = 200 * time.Millisecond
			f.stoppedControl(t, "shut down")
			var launch *updateLaunchedProcess
			var inc *updatePGIncarnation
			if row == "live_refusal" {
				p, i := f.retain(t, f.original, f.target.Start)
				launch, inc = &p, &i
			}
			reads := 0
			f.input.readSelection = func(context.Context) (updateTxnSelection, error) {
				reads++
				if reads == 3 && (row == "gone_during_callback" || row == "child_left") {
					f.original.end(t)
					if row == "child_left" {
						_ = keepUpdatePGDirectionChild(t, filepath.Dir(f.copyDir), f.signals, true)
					}
				}
				return f.selection, nil
			}
			got, err := f.store.departUpdatePostgres(t.Context(), f.input, launch, inc)
			if !got.restricted.restrictedGone {
				t.Fatalf("fixture did not reach the private stage (selection reads = %d)", reads)
			}
			switch row {
			case "gone_during_callback":
				updateHoldCheck(t, err)
				if reads != 5 || got.stopped.allGone == nil || got.stopped.state != updatePGStopClean ||
					got.last != f.input.attempts.lastPG || got.final.Final || !got.needsRecovery {
					t.Fatal("callback loss did not use one fresh full departure and preserve stopped evidence")
				}
				f.requireSignals(t)
			case "child_left", "live_refusal":
				if err == nil || reads != 4 || got.stopped.state != updateExitNeedsFinalEvidence || got.stopped.allGone != nil {
					t.Fatal("callback refusal was accepted or repeatedly retried without complete evidence")
				}
				f.requireSignals(t)
				if row == "live_refusal" {
					f.requireLives(t)
				}
			case "live_after_fast":
				if err == nil || reads != 3 || got.stopped.state != updateExitStillThere || got.stopped.allGone != nil || got.stopped.mayBeDirty {
					t.Fatal("commit departure escalated a surviving process to a hard stop")
				}
				f.requireSignals(t, strconv.Itoa(f.original.pid)+" interrupt")
				f.requireLives(t)
			}
		})
	}
}

func TestUpdatePGDepartureCommittedResult(t *testing.T) {
	for _, row := range []struct {
		name, control string
		finalAfter    string
		wantStop      updateExitState
		recovery      bool
		refuse        bool
	}{
		{"clean_exact", "shut down", "exact", updatePGStopClean, false, false},
		{"clean_absent", "shut down", "absent", updatePGStopClean, true, false},
		{"clean_final_vanished", "shut down", "vanished", updatePGStopClean, true, false},
		{"dirty_exact", "in production", "exact", updatePGStopDirty, true, false},
		{"dirty_absent", "in production", "absent", updatePGStopDirty, true, false},
		{"clean_damaged", "shut down", "damaged", updatePGStopClean, false, true},
		{"dirty_damaged", "in production", "damaged", updatePGStopDirty, false, true},
		{"exchanged_target", "shut down", "exchanged_target", updatePGStopClean, false, true},
		{"exchanged_candidate", "shut down", "exchanged_candidate", updatePGStopClean, false, true},
		{"removed_last_permission", "shut down", "removed_last_permission", updatePGStopClean, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGDirectionFixtureWith(t, update.HandoffCommitted, 17, nil, updatePGDepartureFixtureOptions{originalEarlierBoot: true})
			child, start := f.recovery(t, false)
			last := f.input.attempts.lastPG
			if row.finalAfter != "absent" {
				writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), f.finalFor(t, start))
			}
			writeUpdateTicketEvidence(t, f.finalPath(), f.finalFor(t, f.target.Start))
			f.stoppedControl(t, row.control)
			// Reacquire OP before H while the old acquisition's recovery lives.
			prior := f.store.hold
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			f.rereadAttempts(t, true)
			if f.store.hold == prior || f.input.attempts.lastPG != last || f.input.attempts.state != updateAttemptPostgresLive {
				t.Fatal("fixture did not reacquire around the original living recovery")
			}
			reads := 0
			f.input.readSelection = func(context.Context) (updateTxnSelection, error) {
				reads++
				if reads == 4 {
					select {
					case <-child.done:
					case <-time.After(5 * time.Second):
						t.Fatal("fixture cut ran before stopping PostgreSQL")
					}
					switch row.finalAfter {
					case "damaged":
						updateHoldCheck(t, os.WriteFile(f.finalForPath(start.Attempt), []byte("{}"), 0o600))
					case "vanished":
						updateHoldCheck(t, os.Remove(f.finalForPath(start.Attempt)))
					case "exchanged_target":
						target := f.target
						target.Reading.Backend += 200
						writeUpdateTicketEvidence(t, f.targetPath(), target)
						final := updateSQLStoreFinal(t, target)
						final.Start, final.Reading.Backend = start, start.PID+1
						writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), final)
						if read, err := f.store.readUpdateFinalSQL(t.Context(), f.key, start.Attempt); err != nil || read != final || read.Previous == f.targetDigest {
							t.Fatal("post-stop cut did not exchange a valid SQL pair")
						}
					case "exchanged_candidate":
						updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-moved"))
						updateHoldCheck(t, os.Mkdir(f.candidate(), 0o700))
					case "removed_last_permission":
						permit := filepath.Join(filepath.Dir(f.copyDir), "permits", start.Attempt)
						updateHoldCheck(t, os.Remove(filepath.Join(permit, updatePermitFiles[2])))
					}
				}
				return f.selection, nil
			}
			openedEarlier := watchUpdatePGDepartureOpen(t, f.finalPath())
			got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
			if !got.restricted.restrictedGone || got.stopped.allGone == nil || got.stopped.state != row.wantStop ||
				got.stopped.allGone.reason != updateExitCommit || got.stopped.allGone.hold != f.store.hold || got.stopped.allGone.scope != f.permitScope() {
				t.Fatalf("stopped proof discarded or changed its evidence (selection reads = %d; state = %d; err = %v)", reads, got.stopped.state, err)
			}
			if row.refuse {
				if err == nil || got.last != (updatePermitObservation{}) || got.final.Final || got.needsRecovery {
					t.Fatal("unproved final, candidate or permission supplied a recovery result")
				}
			} else {
				updateHoldCheck(t, err)
				if got.last != last || got.final.Final != (row.finalAfter == "exact") || got.needsRecovery != row.recovery {
					t.Fatal("committed outcome lost the last permit or misclassified the need for recovery")
				}
			}
			if openedEarlier() {
				t.Fatal("committed outcome consulted an earlier final instead of the last permission")
			}
			f.requireSignals(t, strconv.Itoa(child.pid)+" interrupt")
		})
	}
}

func TestUpdatePGDepartureRecoveryExhaustion(t *testing.T) {
	f := newUpdatePGDirectionFixtureWith(t, update.HandoffCommitted, 17, nil, updatePGDepartureFixtureOptions{originalEarlierBoot: true})
	p := f.progressFixture(t)
	attempt := updateAttemptFixture{updateProgressFixture: *p, t: t, proc: f.proc, permits: filepath.Join(p.dir, "permits")}
	intent := f.input.attempts.lastPG.Intent
	intent.Role = updatePGPermitRole(true)
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	for n := 2; n <= updateRecoveryPermitLimit+1; n++ {
		intent.Attempt = "attempt_pgexhaustzzzzz" + string(alphabet[n/32]) + string(alphabet[n%32])
		intent.Number = n
		attempt.write(intent, updatePermitPermitted)
	}
	f.rereadAttempts(t, true)
	last := f.input.attempts.lastPG
	if f.input.attempts.recoveryLeft != 0 || last.Intent != intent || f.input.attempts.state != updateAttemptDeparted {
		t.Fatal("fixture did not exhaust recovery allowance with a last permitted start")
	}
	f.stoppedControl(t, "shut down")
	for _, withFinal := range []bool{false, true} {
		if withFinal {
			start := update.SQLStart{Attempt: last.Intent.Attempt, Birth: last.Binding.Identity, PID: last.Binding.PID, Started: f.target.Start.Started + 100}
			if start.PID == f.target.Start.PID && start.Birth == f.target.Start.Birth {
				t.Fatal("recovery fixture reused the original recorded process")
			}
			writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), f.finalFor(t, start))
		}
		got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
		updateHoldCheck(t, err)
		if got.stopped.allGone == nil || got.stopped.state != updatePGStopClean || got.last != last ||
			got.final.Final != withFinal || got.needsRecovery == withFinal {
			t.Fatal("zero allowance discarded a usable last attempt or changed the recovery disposition")
		}
	}
	f.requireSignals(t)
}

func TestUpdatePGDepartureAbortBeforePermits(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	f := &updatePGDirectionFixture{updateTicketFixture: newUpdateTicketFixture(t, cell, updateCopyTestWorking, 160010)}
	f.progress(t, 11)
	p := f.progressFixture(t)
	f.input = updatePGDepartureInput{
		prep: f.preparation, plan: f.plan, subject: p.events[0].subject,
		observer: updateTxnFresh{}, source: updateRecoverySource{location: updateRecoveryAtRoot},
		readSelection: func(context.Context) (updateTxnSelection, error) { return f.selection, nil },
	}
	f.settle(t)
	evidence := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}
	image := evidence.selection(update.HandoffOwnStaged, false, f.input.progress)
	var ok bool
	f.selection, ok = updateTxnAdmitSelection(f.plan.updatePlanIntent(f.preparation).handoff, image)
	if !ok {
		t.Fatal("pre-launch fixture selection was not admitted")
	}
	f.writeAbort(t, updateAbortName, f.abort(updateAbortFailedStep))
	var err error
	f.input.attempts, err = f.store.readUpdateAttempts(t.Context(), f.input.subject, f.input.progress, false)
	updateHoldCheck(t, err)
	if f.input.attempts.attempts != nil || f.input.attempts.processes == nil || f.input.attempts.state != updateAttemptNeverLaunched {
		t.Fatal("fixture did not prove absence of every launch")
	}
	got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
	updateHoldCheck(t, err)
	if !got.restricted.restrictedGone || got.stopped.allGone == nil || got.stopped.state != updatePGStopNotStarted ||
		len(got.stopped.allGone.attempts) != 0 {
		t.Fatal("proved empty pre-launch permit inventory lost the abort departure")
	}
}
