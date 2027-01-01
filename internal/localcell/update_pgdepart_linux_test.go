//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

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
	extra     string
}

func newUpdatePGDirectionFixture(t *testing.T, meaning update.HandoffMeaning, count int, edit func(*updatePGDirectionCommitBody)) *updatePGDirectionFixture {
	t.Helper()
	const version = 160010
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	ticket := newUpdateTicketFixture(t, cell, updateCopyTestWorking, version)
	f := &updatePGDirectionFixture{updateTicketFixture: ticket, original: keepUpdatePGDirectionChild(t)}
	p := f.progressFixture(t)
	proc := newCensusFake()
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
	f.seedSQL(t, update.SQLStart{
		Attempt: updateAttemptFixtureExpected[0].attempt, Birth: f.original.birth, PID: f.original.pid,
		Started: 1700000001000000,
	}, f.original.pid+1, version)
	proc.processesByID[f.original.pid] = updatePGDirectionCensusChild(p.dir, f.original.birth)
	attempts := updateAttemptFixture{updateProgressFixture: *p, t: t, proc: proc,
		intent: updatePermitFixtureIntent(), permits: filepath.Join(p.dir, "permits")}
	attempts.intent.Scope = f.permitScope()
	attempts.intent.Boot, attempts.intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	attempts.write(attempts.record(updateAttemptFixtureExpected[1]), updatePermitPermitted)
	f.progress(t, 13)
	for _, required := range updateAttemptFixtureExpected[2:] {
		i := attempts.record(required)
		if meaning == update.HandoffActivating && required.role == "server" {
			f.server = keepUpdatePGDirectionChild(t)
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
	if meaning == update.HandoffActivating {
		wantState = updateAttemptRestrictedLive
	}
	if f.input.attempts.state != wantState || f.input.attempts.processes[f.target.Start.Attempt] != updateExitStillThere {
		t.Fatal("passive fixture did not observe the living processes")
	}
	return f
}

func keepUpdatePGDirectionChild(t *testing.T) updateExitChild {
	t.Helper()
	cmd := exec.Command("/bin/cat")
	stdin, err := cmd.StdinPipe()
	updateHoldCheck(t, err)
	updateHoldCheck(t, cmd.Start())
	t.Cleanup(func() {
		updateHoldCheck(t, stdin.Close())
		updateHoldCheck(t, cmd.Wait())
	})
	birth, alive, err := processIdentity(cmd.Process.Pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("fixture process did not stay alive")
	}
	return updateExitChild{pid: cmd.Process.Pid, birth: birth}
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
	d, err := f.store.checkUpdatePGDeparture(t.Context(), f.input)
	if err == nil || d.reason != 0 {
		t.Fatal(assertion)
	}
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
					changed.Reason = updateAbortLostCandidate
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
		delta   int64
	}{
		{"staged", update.HandoffOwnStaged, updateAbortFailedStep, 2},
		{"faulted", update.HandoffFaulted, updateAbortDiscardConsent, -2},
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
						a.Reason = updateAbortPersonRequested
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
