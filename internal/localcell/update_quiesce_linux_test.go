//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// commandQuietFixture is a real command scope behind its own opening line.
type commandQuietFixture struct {
	*updateCommandScope
	cell        *Cell
	input       updatePreparationInput
	dir, opened string
}

func withCommandQuiet(t *testing.T, use func(commandQuietFixture)) {
	t.Helper()
	withOpenedCommandUpdate(t, func(c *Cell, scope *updateCommandScope) {
		use(commandQuietFixture{
			updateCommandScope: scope, cell: c, input: *scope.preparation,
			dir:    c.path("journal", "updates", scope.preparation.OperationID),
			opened: updateLogContents(t, c.path(repairLog)),
		})
	})
}

func (f commandQuietFixture) fence() string { return f.cell.path("journal", "maintenance.json") }

func (f commandQuietFixture) lines(t *testing.T) []string {
	t.Helper()
	added, ok := strings.CutPrefix(updateLogContents(t, f.cell.path(repairLog)), f.opened)
	if !ok || added != "" && !strings.HasSuffix(added, "\n") {
		t.Fatal("the log lost its opening line or ends inside a line")
	}
	if added == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(added, "\n"), "\n")
}

// assertLines compares the log with what an independent reading accepts.
func (f commandQuietFixture) assertLines(t *testing.T, want int) {
	t.Helper()
	if got := len(f.lines(t)); got != want {
		t.Fatalf("log holds %d event lines, want %d", got, want)
	}
	subject := updateTxnSubject{
		intent: f.input.plan.IntentID,
		key:    updateTxnKey{coldAdmissionInstallation, f.input.OperationID, 2},
		owner:  f.input.updateTxnOwner(),
	}
	seen, err := f.cell.observeUpdateProgress(t.Context(), updateLogObserve(t, f.cell), subject)
	if err != nil {
		t.Fatalf("a later reading refused the surviving progress: %v", err)
	}
	if seen.progress.head.revision != uint64(want) || seen.cache != "" {
		t.Fatalf("a later reading counts %d events, want %d and no derived file", seen.progress.head.revision, want)
	}
	assertUpdateOpenNoDerived(t, f.cell)
}

func (f commandQuietFixture) assertRecords(t *testing.T, want int) {
	t.Helper()
	var names []string
	for _, kind := range []string{"event", "proof"} {
		for number := 1; number <= want; number++ {
			names = append(names, fmt.Sprintf("%s-%02d.json", kind, number))
		}
	}
	names = append(names, updatePreparationNames[:]...)
	slices.Sort(names)
	if got := commandPreparationNames(t, f.dir); !slices.Equal(got, names) {
		t.Fatalf("operation folder holds %v, want the records of %d events", got, want)
	}
}

func (f commandQuietFixture) assertFence(t *testing.T, want bool) {
	t.Helper()
	if !want {
		updateReapAbsent(t, f.fence())
		return
	}
	raw, err := os.ReadFile(f.fence())
	updateHoldCheck(t, err)
	if string(raw) != string(updateMaintenanceBytes(f.input.Fence)) {
		t.Fatal("fence differs from the prepared bytes")
	}
}

// atSync calls then once, after the real sync of the chosen write. A proof or
// event record is named by its number, a line by the count that it completes.
func (f commandQuietFixture) atSync(t *testing.T, kind string, number int, then func() error) *bool {
	t.Helper()
	reached := new(bool)
	fire := func(hit bool, err error) error {
		if !hit || *reached || err != nil {
			return err
		}
		*reached = true
		return then()
	}
	oldFile, oldDirectory := syncFile, syncUpdateStoreDirectory
	t.Cleanup(func() { syncFile, syncUpdateStoreDirectory = oldFile, oldDirectory })
	records := 0
	syncUpdateStoreDirectory = func(dir string) error {
		err := oldDirectory(dir)
		if dir == f.dir {
			records++
		}
		switch kind {
		case "proof":
			return fire(dir == f.dir && records == 2*number-1, err)
		case "event":
			return fire(dir == f.dir && records == 2*number, err)
		case "fence":
			return fire(dir == f.cell.path("journal"), err)
		}
		return err
	}
	syncFile = func(file *os.File) error {
		err := oldFile(file)
		return fire(kind == "line" && file.Name() == f.cell.path(repairLog) && len(f.lines(t)) == number, err)
	}
	return reached
}

// atEntry calls then once, at the first hold check of a later entry into the scope.
func (f commandQuietFixture) atEntry(t *testing.T, number int, then func()) *bool {
	t.Helper()
	reached := new(bool)
	cold := f.store.cold
	original := cold.hostSession
	t.Cleanup(func() { cold.hostSession = original })
	var current chan struct{}
	entry := 0
	cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
		f.mu.Lock()
		reader := f.reader
		f.mu.Unlock()
		if reader != nil && reader != current {
			current = reader
			if entry++; entry == number {
				*reached = true
				then()
			}
		}
		return original.RevalidateHostSession(ctx, root)
	})
	return reached
}

// inRecheck calls then once, at the first hold check inside the recheck. Only
// the recheck asks the source that the kept admission carries.
func (f commandQuietFixture) inRecheck(then func()) *bool {
	reached := new(bool)
	source := &f.sourceAdmission.cold.witness.initial.source
	original := source.hostSession
	source.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
		if !*reached {
			*reached = true
			then()
		}
		return original.RevalidateHostSession(ctx, root)
	})
	return reached
}

func assertCommandQuietFailure(t *testing.T, err error, cause error) {
	t.Helper()
	assertCommandPreparationRefusal(t, err, update.ResultNotUpdated, update.ReasonStepFailed)
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("failed step has the cause %v, want %v", errors.Unwrap(err), cause)
	}
}

func TestCommandQuiesceEvents(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		f.assertLines(t, 1)
		f.assertRecords(t, 1)
		f.assertFence(t, true)
		if f.quietProfile != nil {
			t.Fatal("Begin kept a profile")
		}
		updateHoldCheck(t, f.quiesceCommandUpdate(t.Context()))
		f.assertLines(t, 8)
		f.assertRecords(t, 8)
		f.assertFence(t, true)
		if f.quietProfile == nil || !reflect.DeepEqual(*f.quietProfile, f.sourceAdmission.cold.profile) {
			t.Fatal("Quiesce did not keep the profile of the stopped cell")
		}
		checkColdAdmissionHBA(t, *f.quietProfile)

		evaluator, err := currentUpdateEvaluator()
		updateHoldCheck(t, err)
		want := [8][3]string{
			{"prepared", "started", "prepare"}, {"prepared", "done", "prepared"},
			{"maintenance_requested", "started", "maintenance-request"}, {"maintenance_requested", "done", "maintenance-requested"},
			{"acknowledged", "started", "absence-check"}, {"acknowledged", "done", "host-absence"},
			{"quiesced", "started", "source-check"}, {"quiesced", "done", "source-quiet"},
		}
		previous := updateProgressLink{ID: f.input.plan.IntentID}
		identities := map[string]bool{previous.ID: true}
		for i, line := range f.lines(t) {
			number := i + 1
			entry, canonical := canonicalUpdateLogLine(line + "\n")
			if !canonical || entry.Step != want[i][0] || entry.State != want[i][1] {
				t.Fatalf("line %d has the wrong step or state", number)
			}
			var record updateProgressRecord
			_, err := readUpdateProgressRecord(t.Context(), filepath.Join(f.dir, updateProgressName("event", number)), &record)
			updateHoldCheck(t, err)
			if record.Line != line+"\n" || record.Previous != previous || record.Link.Revision != uint64(number) ||
				record.Intent != f.input.plan.IntentID || record.Generation != 2 || record.Fence != f.input.Fence {
				t.Fatalf("event %d is not bound to its line, its predecessor and its preparation", number)
			}
			assertCommandPreparationID(t, record.Link.ID, "event")
			if identities[record.Link.ID] {
				t.Fatalf("event %d repeats an identity", number)
			}
			identities[record.Link.ID] = true
			var proof updateProgressProof
			_, err = readUpdateProgressRecord(t.Context(), filepath.Join(f.dir, updateProgressName("proof", number)), &proof)
			updateHoldCheck(t, err)
			if proof.Kind != want[i][2] || proof.Event != record.Link.ID {
				t.Fatalf("proof %d has the wrong kind or event", number)
			}
			if number == 6 {
				var ack updateFenceAcknowledgment
				updateHoldCheck(t, json.Unmarshal(proof.Body, &ack))
				if ack != (updateFenceAcknowledgment{InstallationID: coldAdmissionInstallation, Fence: f.input.Fence,
					Evaluator: evaluator, JournalRevision: commandPreparationRevision, Previous: previous}) {
					t.Fatal("event 6 does not carry the acknowledgment of this hold")
				}
			} else if proof.Body != nil {
				t.Fatalf("proof %d has a body", number)
			}
			previous = record.Link
		}
	})
}

func TestCommandBeginOrder(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		old, synced := syncFile, false
		t.Cleanup(func() { syncFile = old })
		syncFile = func(file *os.File) error {
			if !synced && filepath.Dir(file.Name()) == f.dir {
				synced = true
				f.assertFence(t, false)
			}
			return old(file)
		}
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		if !synced {
			t.Fatal("Begin synced no record in the operation folder")
		}
		f.assertFence(t, true)
	})
}

func TestCommandBeginFailedEventWritesNoFence(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, os.WriteFile(f.cell.updateRecordPath(f.input.OperationID), []byte("{}"), 0o600))
		before := updateHoldTree(t, f.cell)
		err := f.beginCommandUpdate(t.Context())
		f.assertFence(t, false)
		assertCommandQuietFailure(t, err, errUpdateProgress)
		updateHoldUnchanged(t, f.cell, before)
		if _, err := f.readCommandPrefix(t.Context()); err != nil {
			t.Fatal("a refused event ended the good scope")
		}
	})
}

func TestCommandQuiesceExchangedPreparation(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		other := f.input
		other.plan.Account = "acc_bbbbbbbbbbbbbbbb"
		raw, err := other.plan.updatePlanBytes(other.journal)
		updateHoldCheck(t, err)
		other.BindingPlan = update.Digest(raw)
		records, err := f.store.updatePreparationRecords(other.updatePreparation, other.plan, other.journal)
		updateHoldCheck(t, err)
		for i, name := range updatePreparationNames {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, name), records[i], 0o600))
		}
		_, plan, err := f.store.readUpdatePreparationSet(t.Context(), f.dir)
		if err != nil || plan.Account == f.input.plan.Account {
			t.Fatal("fixture did not write another set that fits itself")
		}
		err = f.quiesceCommandUpdate(t.Context())
		f.assertLines(t, 1)
		f.assertRecords(t, 1)
		assertCommandQuietFailure(t, err, errUpdateStoreRecord)
	})
}

func TestCommandQuiesceAfterAbort(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		evidence := updateEvidenceFixture{plan: f.input.plan}
		evidence.preparation = f.input.updatePreparation
		subject := port.Subject{ID: f.input.OperationID, Generation: f.input.Fence.Generation}
		abort := func() error {
			return f.decideCommandAbort(t.Context(), subject, func(image port.Switch) (update.HandoffSelection, error) {
				var seen updateProgressObservation
				seen.progress.head.revision = image.Count
				return evidence.selection(update.HandoffPreStaged, false, seen), nil
			})
		}
		updateHoldCheck(t, abort())
		before := updateHoldTree(t, f.cell)
		assertCommandQuietFailure(t, f.quiesceCommandUpdate(t.Context()), errUpdateProgress)
		updateHoldUnchanged(t, f.cell, before)
		f.assertLines(t, 1)
		if f.store.hold.PublicationUnproved() {
			t.Fatal("a quiesce refused by the abort marked the hold unproved")
		}
		if err := abort(); err != nil {
			t.Fatalf("the same holder cannot repeat its exact abort: %v", err)
		}
	})
}

func TestCommandQuiesceChangedBeforeRecheck(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		updateHoldCheck(t, f.cell.makePassword())
		err := f.quiesceCommandUpdate(t.Context())
		f.assertLines(t, 7)
		f.assertRecords(t, 7)
		if f.quietProfile != nil {
			t.Fatal("a changed cell left a kept profile")
		}
		assertCommandQuietFailure(t, err, errUpdateColdChanged)
	})
}

func TestCommandQuiesceLiveProcess(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
		pid := os.Getpid()
		birth, live, err := updateColdProcessIdentity(pid)
		updateHoldCheck(t, err)
		if !live {
			t.Fatal("test process has no live identity")
		}
		updateHoldCheck(t, writeAtomic(f.cell.path("run", "postgres.json"), ProcessRecord{
			Root: f.cell.cfg.Root, Component: "postgres", InstallationID: coldAdmissionInstallation, PID: pid, StartTime: birth,
		}, nil))
		err = f.quiesceCommandUpdate(t.Context())
		f.assertLines(t, 5)
		f.assertRecords(t, 5)
		assertCommandQuietFailure(t, err, errUpdateProcessAlive)
	})
}

func TestCommandQuiesceWorkEnds(t *testing.T) {
	type row struct {
		name  string
		event int
		lines int
		// The first member answers for the fence, the second for event 8.
		begun, quiet bool
	}
	rows := []row{{name: "before_begin"}, {name: "event_1", event: 1, lines: 1}, {name: "fence", lines: 1, begun: true}, {name: "before_quiesce", lines: 1, begun: true}}
	for event := 2; event <= 8; event++ {
		rows = append(rows, row{fmt.Sprintf("event_%d", event), event, event, true, event == 8})
	}
	rows = append(rows, row{name: "recheck", lines: 7, begun: true})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			withCommandQuiet(t, func(f commandQuietFixture) {
				work, operation, _, endWork, _ := updateCancellationContexts(t)
				end := func() error { endWork(); return nil }
				reached := new(bool)
				switch {
				case row.event != 0:
					reached = f.atSync(t, "proof", row.event, end)
				case row.name == "fence":
					reached = f.atSync(t, "fence", 0, end)
				case row.name == "recheck":
					reached = f.inRecheck(endWork)
				default:
					*reached = true
				}
				if row.name == "before_begin" {
					endWork()
				}
				before := updateHoldTree(t, f.cell)
				err := f.beginCommandUpdate(work)
				if row.begun {
					updateHoldCheck(t, err)
					if row.name == "before_quiesce" {
						endWork()
					}
					before = updateHoldTree(t, f.cell)
					err = f.quiesceCommandUpdate(work)
				}
				if !*reached || work.Err() != context.Canceled {
					t.Fatal("fixture did not end WORK at the chosen site")
				}
				if row.quiet {
					updateHoldCheck(t, err)
				} else {
					assertCommandPreparationRefusal(t, err, update.ResultNotUpdated, update.ReasonStopped)
					if !errors.Is(err, context.Canceled) {
						t.Fatal("stopped answer lost the canceled WORK cause")
					}
				}
				if row.event == 0 && row.name != "recheck" {
					updateHoldUnchanged(t, f.cell, before)
				}
				f.assertLines(t, row.lines)
				f.assertRecords(t, row.lines)
				f.assertFence(t, row.begun)
				if (f.quietProfile != nil) != row.quiet {
					t.Fatal("the kept profile does not follow event 8")
				}
				seen, err := f.readCommandPrefix(operation)
				if err != nil || len(seen.Lines) != row.lines {
					t.Fatalf("live OPERATION could not read the finished steps: %v", err)
				}
			})
		})
	}
}

func TestCommandQuiesceUnprovedWrites(t *testing.T) {
	type row struct {
		kind         string
		event, lines int
	}
	rows := []row{{"fence", 0, 1}}
	for event := 1; event <= 8; event++ {
		rows = append(rows, row{"proof", event, event - 1}, row{"event", event, event - 1}, row{"line", event, event})
	}
	for _, row := range rows {
		t.Run(fmt.Sprintf("%s_%d", row.kind, row.event), func(t *testing.T) {
			withCommandQuiet(t, func(f commandQuietFixture) {
				reached := f.atSync(t, row.kind, row.event, func() error { return errors.New("injected sync failure") })
				err := f.beginCommandUpdate(t.Context())
				if row.event > 1 {
					updateHoldCheck(t, err)
					err = f.quiesceCommandUpdate(t.Context())
				}
				if !*reached {
					t.Fatal("fixture did not reach the chosen sync")
				}
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				if f.quietProfile != nil {
					t.Fatal("an unproved write left a kept profile")
				}
				before := updateHoldTree(t, f.cell)
				assertCommandPreparationRefusal(t, f.beginCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
				assertCommandPreparationRefusal(t, f.quiesceCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
				updateHoldUnchanged(t, f.cell, before)

				updateReapResume(t, *f.store)
				f.assertLines(t, row.lines)
				f.assertFence(t, row.event != 1)
			})
		})
	}
}

func TestCommandQuiesceFreshHolder(t *testing.T) {
	withCommandQuiet(t, func(f commandQuietFixture) {
		ctx := t.Context()
		store, err := newUpdateStore(ctx, f.cell, f.store.hold)
		updateHoldCheck(t, err)
		store.installation = f.store.installation
		store, err = store.underUpdateColdSource(*f.store.cold)
		updateHoldCheck(t, err)
		fresh := &updateCommandScope{store: &store, ctx: ctx}

		before := updateHoldTree(t, f.cell)
		assertCommandPreparationRefusal(t, fresh.beginCommandUpdate(ctx), update.ResultUnfinished, update.ReasonStateUnclear)
		updateHoldUnchanged(t, f.cell, before)
		f.assertLines(t, 0)

		updateHoldCheck(t, f.beginCommandUpdate(ctx))
		before = updateHoldTree(t, f.cell)
		assertCommandPreparationRefusal(t, fresh.quiesceCommandUpdate(ctx), update.ResultUnfinished, update.ReasonStateUnclear)
		updateHoldUnchanged(t, f.cell, before)
		f.assertLines(t, 1)
		f.assertFence(t, true)
	})
}

func TestCommandQuiesceLostHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(*testing.T, commandQuietFixture)
	}{
		{"installation", func(t *testing.T, f commandQuietFixture) {
			updateHoldCheck(t, f.store.installation.(*trust.InstallationHold).Close())
		}},
		{"operation_pair", func(t *testing.T, f commandQuietFixture) {
			updateHoldCheck(t, f.store.hold.Close())
		}},
		{"host_session", func(t *testing.T, f commandQuietFixture) {
			updateHoldCheck(t, os.Rename(f.cell.path(updateHoldHostFile), f.cell.path("former-host-lock")))
			checkpointWrite(t, f.cell, updateHoldHostFile, "")
		}},
	} {
		for _, when := range []string{"before_begin", "before_quiesce", "before_recheck"} {
			t.Run(row.name+"/"+when, func(t *testing.T) {
				withCommandQuiet(t, func(f commandQuietFixture) {
					member, lines := f.beginCommandUpdate, 0
					if when != "before_begin" {
						updateHoldCheck(t, f.beginCommandUpdate(t.Context()))
						member, lines = f.quiesceCommandUpdate, 1
					}
					lost := new(bool)
					if when == "before_recheck" {
						lines = 7
						lost = f.atEntry(t, 2, func() { row.lose(t, f) })
					} else {
						*lost = true
						row.lose(t, f)
					}
					before := updateHoldTree(t, f.cell)
					err := member(t.Context())
					if !*lost {
						t.Fatal("fixture kept the holds")
					}
					assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonLockLost)
					if when != "before_recheck" {
						updateHoldUnchanged(t, f.cell, before)
					}
					if got := len(f.lines(t)); got != lines || f.quietProfile != nil {
						t.Fatalf("lost holds left %d event lines, want %d and no profile", got, lines)
					}
				})
			})
		}
	}
}
