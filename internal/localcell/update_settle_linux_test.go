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
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// settleTestFixture stands where everything of one direction is done and only
// the reserve, the terminal record, the fence and the closing line are left.
type settleTestFixture struct {
	copy    *updateCopyTestFixture
	renew   func(*testing.T)
	forward bool
	events  uint64
	census  *censusFake
	arm     func() // Prepares the census before each reading.
	given   update.NextFacts
	s       *updateCommandScope
	subject port.Subject
}

func settleTestReference(prep *updatePreparationInput) {
	prep.Initial.Lineage, prep.Initial.Data = update.FirstReference(prep.Initial.Scope.InstallationID, prep.plan.SourceGeneration, prep.plan.SourceReceipt)
}

func newSettleAbortFixture(t *testing.T, events int, working uint64) *settleTestFixture {
	t.Helper()
	requireStartingUpdateReserveVolume(t, t.TempDir())
	d := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, working, settleTestReference))
	if events == 0 {
		d.runToTerminal(t, false)
	} else {
		read := backOutFixtureRead(t, d, events, false)
		if events < 9 { // Nothing is staged before the candidate is.
			read = func(seen updateProgressObservation) (updateTxnSelection, error) {
				selection, err := d.read()
				selection.bridge.count = seen.progress.head.revision
				return selection, err
			}
		}
		updateHoldCheck(t, d.store.decideUpdateAbort(t.Context(), d.key, read))
		updateHoldCheck(t, d.store.backOutUpdate(t.Context(), d.key, read))
	}
	f := &settleTestFixture{copy: &d.updateCopyTestFixture, renew: d.renew, events: uint64(events), census: newUpdateAttemptCensus(t)}
	f.given = update.NextFacts{Selection: update.NextUntouched, Admission: update.NextExact, Entry: update.NextOriginal, Binding: update.NextNotApplicable}
	// The copy fixture spells the fence in another way than the product.
	updateHoldCheck(t, os.Remove(f.path("journal", "maintenance.json")))
	return f
}

func newSettleForwardFixture(t *testing.T) *settleTestFixture {
	t.Helper()
	requireStartingUpdateReserveVolume(t, t.TempDir())
	l := newPhysicalLandedFixture(t, updateLandingStepOptions{})
	f := &settleTestFixture{copy: &l.updateCopyTestFixture, renew: l.nextHold, forward: true, events: updateTxnEventLimit, census: newUpdateAttemptCensus(t)}
	f.given = update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact, Entry: update.NextResult, Binding: update.NextResult}
	updateHoldCheck(t, os.Remove(f.path("journal", "maintenance.json")))
	return f
}

func (f *settleTestFixture) data(t *testing.T) string {
	t.Helper()
	prep, _, err := f.copy.store.readUpdatePreparationSet(t.Context(), f.record(""))
	updateHoldCheck(t, err)
	return prep.Data
}

func newSettleTestFixture(t *testing.T, forward bool) *settleTestFixture {
	t.Helper()
	if forward {
		return newSettleForwardFixture(t)
	}
	return newSettleAbortFixture(t, 0, 0)
}

func settleTestDirections(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	for name, forward := range map[string]bool{updateTerminalAborted: false, updateTerminalCommitted: true} {
		t.Run(name, func(t *testing.T) { run(t, forward) })
	}
}

func (f *settleTestFixture) path(names ...string) string { return f.copy.store.cell.path(names...) }

func (f *settleTestFixture) record(name string) string {
	return f.path("journal", "updates", f.copy.key.operation, name)
}

// take gives the fixture's holds to one asker and settles the opening there. A
// host really has the starting pair.
func (f *settleTestFixture) take(t *testing.T, asker update.NextAsker) {
	t.Helper()
	if asker == update.NextHost {
		startingUpdateTestCopy(t, f.copy)
	}
	f.given.Asker = asker
	f.s = normalizeTestScope(t, f.copy.store)
	f.subject = physicalTestQuiet(t, f.s)
}

// next drops the holds and goes on with a new holder.
func (f *settleTestFixture) next(t *testing.T, asker update.NextAsker) {
	t.Helper()
	f.renew(t)
	f.take(t, asker)
}

func (f *settleTestFixture) settle() (port.Settlement, error) {
	var got port.Settlement
	if f.arm != nil {
		f.arm()
	}
	err := f.s.withCommandRead(f.s.ctx, func() error {
		var err error
		got, err = f.s.finishCommandUpdate(f.s.ctx, f.subject, f.given, f.census)
		return err
	})
	return got, err
}

func (f *settleTestFixture) expect(t *testing.T, want port.Settlement) {
	t.Helper()
	got, err := f.settle()
	updateHoldCheck(t, err)
	if got != want {
		t.Fatalf("settlement = %+v, want %+v", got, want)
	}
}

// unchanged requires one answer without an effect: no byte, no new name and no
// sync beyond those of the reading itself.
func (f *settleTestFixture) unchanged(t *testing.T, step update.NextStep, reason update.NextReason) {
	t.Helper()
	before := updateHoldTree(t, f.copy.store.cell)
	counts, effects := physicalTestSyncs(t)
	if f.arm != nil {
		f.arm()
	}
	physical, err := physicalTestObserve(t, f.s, f.subject, f.given.Selection, port.Shortage{}, f.census)
	updateHoldCheck(t, err)
	reading := *counts
	*counts = normalizeSyncCounts{}
	reserve := 0
	updateReserveTestHook(t, func(string) error { reserve++; return nil })
	f.expect(t, port.Settlement{Step: step, Reason: reason, Cause: physical.Cause})
	if *counts != reading || *effects != 0 || reserve != 0 {
		t.Fatalf("an answer without an effect synced %+v with %d record and %d reserve effects, want %+v and none", *counts, *effects, reserve, reading)
	}
	updateHoldUnchanged(t, f.copy.store.cell, before)
}

// end goes on with the standing holder until nothing is left to do.
func (f *settleTestFixture) end(t *testing.T) {
	t.Helper()
	for range 4 {
		got, err := f.settle()
		updateHoldCheck(t, err)
		if got.Closed || got.Step == update.NextDone {
			return
		}
		if !got.Changed {
			t.Fatalf("the next holder stops at %+v", got)
		}
	}
	t.Fatal("the next holder did not reach the end")
}

func settleTestStep(step update.NextStep) port.Settlement {
	switch step {
	case update.NextDisposeReserve:
		return port.Settlement{Step: step, Reason: "settlement reserve", Changed: true}
	case update.NextPublishForwardTerminal, update.NextPublishAbortTerminal:
		return port.Settlement{Step: step, Reason: "terminal record", Changed: true}
	default:
		return port.Settlement{Step: update.NextRemoveFence, Reason: "maintenance fence", Changed: true, Closed: true}
	}
}

func (f *settleTestFixture) publish() update.NextStep {
	if f.forward {
		return update.NextPublishForwardTerminal
	}
	return update.NextPublishAbortTerminal
}

// atTerminal stops where the terminal record is due, atFence where it stands.
func (f *settleTestFixture) atTerminal(t *testing.T, asker update.NextAsker) {
	t.Helper()
	f.take(t, asker)
	if _, err := os.Lstat(f.record("reserve")); err == nil {
		f.expect(t, settleTestStep(update.NextDisposeReserve))
	}
}

func (f *settleTestFixture) atFence(t *testing.T, asker update.NextAsker) {
	t.Helper()
	f.atTerminal(t, asker)
	f.expect(t, settleTestStep(f.publish()))
}

type settleTestState struct {
	journal, fence, terminal string
	reserve                  bool
}

func (f *settleTestFixture) state(t *testing.T) settleTestState {
	t.Helper()
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
		}
		return string(raw)
	}
	_, err := os.Lstat(f.record("reserve"))
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	return settleTestState{read(f.path(repairLog)), read(f.path("journal", "maintenance.json")), read(f.record("terminal.json")), err == nil}
}

func (f *settleTestFixture) assertState(t *testing.T, want settleTestState) {
	t.Helper()
	if got := f.state(t); got != want {
		t.Fatalf("state after the step = %+v, want %+v", got, want)
	}
}

// published reads the new terminal record and requires what it says.
func (f *settleTestFixture) published(t *testing.T) (string, updateTerminalRecord) {
	t.Helper()
	raw, err := os.ReadFile(f.record("terminal.json"))
	updateHoldCheck(t, err)
	var got updateTerminalRecord
	updateHoldCheck(t, json.Unmarshal(raw, &got))
	prep, plan, err := f.copy.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copy.copyDir))
	updateHoldCheck(t, err)
	want := updateTerminalRecord{Version: 1, Operation: prep.OperationID, Direction: updateTerminalAborted, Events: f.events,
		Last: plan.IntentID, Generation: prep.Fence.Generation, Data: prep.Initial.Data, Writer: got.Writer, At: got.At}
	if f.events != 0 {
		want.Last = updateTxnFixture(updateTxnEventLimit).progress.entries[f.events-1].link.id
	}
	if f.forward {
		want.Direction, want.Data = updateTerminalCommitted, prep.Data
	}
	if got != want || !got.Writer.Valid() || got.At.IsZero() {
		t.Fatalf("terminal record = %+v, want %+v", got, want)
	}
	return string(raw), got
}

// done requires the exact end: the one closing line of the record, no fence, no
// reserve, and the answer for a closed update.
func (f *settleTestFixture) done(t *testing.T, journal, terminal string) {
	t.Helper()
	raw, record := f.published(t)
	if raw != terminal {
		t.Fatal("the terminal record was written again")
	}
	f.assertState(t, settleTestState{journal: journal + updateTerminalLine(record.At), terminal: terminal})
	f.subject = physicalTestQuiet(t, f.s)
	if f.subject != (port.Subject{ID: f.copy.key.operation}) {
		t.Fatalf("closed subject = %+v, want only the operation", f.subject)
	}
	f.unchanged(t, update.NextDone, "settlement complete")
}

func TestSettleUpdateWholeEnd(t *testing.T) {
	settleTestDirections(t, func(t *testing.T, forward bool) {
		for _, asker := range []update.NextAsker{update.NextCommand, update.NextHost, update.NextDirect} {
			for _, lagging := range []bool{false, true} {
				name := string(asker) + "/right_names"
				if lagging {
					name = string(asker) + "/explained_names"
				}
				t.Run(name, func(t *testing.T) {
					f := newSettleTestFixture(t, forward)
					f.take(t, asker)
					right := f.given
					if lagging {
						f.given.Entry, f.given.Binding = update.NextResult, update.NextResult
						if forward {
							f.given.Entry, f.given.Binding = update.NextOriginal, update.NextOriginal
						}
					}
					if lagging && asker == update.NextCommand {
						f.unchanged(t, update.NextWriteEntry, "service entry")
						f.given.Entry = right.Entry
						f.unchanged(t, update.NextWriteBinding, "service binding")
						f.given = right
					}
					want := f.state(t)
					if want.terminal != "" || want.fence == "" || want.reserve != forward {
						t.Fatalf("fixture does not stand before the end: %+v", want)
					}
					if forward {
						f.expect(t, settleTestStep(update.NextDisposeReserve))
						want.reserve = false
						f.assertState(t, want)
					}
					f.expect(t, settleTestStep(f.publish()))
					want.terminal, _ = f.published(t)
					f.assertState(t, want)
					f.expect(t, settleTestStep(update.NextRemoveFence))
					f.given = right
					f.done(t, want.journal, want.terminal)
				})
			}
		}
	})
}

func TestSettleUpdateNoForgedClosure(t *testing.T) {
	settleTestDirections(t, func(t *testing.T, forward bool) {
		f := newSettleTestFixture(t, forward)
		f.atFence(t, update.NextCommand)
		want := f.state(t)
		updateHoldCheck(t, os.Remove(f.path("journal", "maintenance.json")))
		f.unchanged(t, update.NextReplayFence, "maintenance fence")
		f.subject = physicalTestQuiet(t, f.s)
		f.assertState(t, want)
		f.expect(t, settleTestStep(update.NextRemoveFence))
		f.done(t, want.journal, want.terminal)
	})
}

type settleTestProof struct {
	name   string
	file   string // The one path that the row changes, or none.
	change func(*testing.T, *settleTestFixture)
	// The answer where the terminal record is due, and where the fence is.
	step, closing update.NextStep
	reason        update.NextReason
}

func settleTestGiven(name string, step update.NextStep, reason update.NextReason, change func(*update.NextFacts)) settleTestProof {
	return settleTestProof{name, "", func(_ *testing.T, f *settleTestFixture) { change(&f.given) }, step, step, reason}
}

func settleTestDamage(t *testing.T, f *settleTestFixture, name string) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(f.record(name), []byte("damaged"), 0o600))
}

// keep returns what puts the one changed file back, so that the next row starts
// from the same complete state.
func (f *settleTestFixture) keep(t *testing.T, path string) func() {
	t.Helper()
	raw, err := os.ReadFile(path)
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	given, census := f.given, f.census
	return func() {
		f.given, f.census, f.arm = given, census, nil
		if err != nil {
			updateHoldCheck(t, os.RemoveAll(path))
		} else {
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
		}
		f.subject = physicalTestQuiet(t, f.s)
	}
}

func TestSettleUpdateMissingProof(t *testing.T) {
	both := []settleTestProof{
		settleTestGiven("admission_unread", update.NextUnfinished, "recovery admission", func(f *update.NextFacts) { f.Admission = 0 }),
		settleTestGiven("admission_other", update.NextHold, "recovery admission", func(f *update.NextFacts) { f.Admission = update.NextOther }),
		settleTestGiven("entry_unread", update.NextUnfinished, "service entry", func(f *update.NextFacts) { f.Entry = "" }),
		settleTestGiven("entry_missing", update.NextHold, "service entry", func(f *update.NextFacts) { f.Entry, f.Asker = update.NextMissingVersion, update.NextHost }),
		settleTestGiven("entry_foreign", update.NextHold, "service entry", func(f *update.NextFacts) { f.Entry = update.NextOtherVersion }),
		settleTestGiven("binding_unread", update.NextUnfinished, "service entry", func(f *update.NextFacts) { f.Binding = "" }),
		settleTestGiven("binding_foreign", update.NextHold, "service binding", func(f *update.NextFacts) { f.Binding = update.NextOtherVersion }),
		settleTestGiven("asker_empty", update.NextUnfinished, "recovery carrier", func(f *update.NextFacts) { f.Asker = "" }),
		settleTestGiven("asker_unknown", update.NextHold, "recovery carrier", func(f *update.NextFacts) { f.Asker = "somebody" }),
		{"fence_spelling", "fence", func(t *testing.T, f *settleTestFixture) {
			updateHoldCheck(t, os.WriteFile(f.path("journal", "maintenance.json"), []byte(f.state(t).fence+"\n"), 0o600))
		}, update.NextHold, update.NextHold, "maintenance fence"},
	}
	rows := map[bool][]settleTestProof{
		// Forward a wrong selection would already make the direction an abort,
		// which the terminal reader refuses beside 18 events.
		false: {
			settleTestGiven("selection_empty", update.NextUnfinished, "handoff selection", func(f *update.NextFacts) { f.Selection = "" }),
			settleTestGiven("selection_other", update.NextHold, "handoff selection", func(f *update.NextFacts) { f.Selection = update.NextOtherSelection }),
			settleTestGiven("selection_intent", update.NextHold, "progress events", func(f *update.NextFacts) { f.Selection = update.NextIntent }),
			{"disposal_unfinished", updateDisposedName, func(t *testing.T, f *settleTestFixture) {
				updateHoldCheck(t, os.Remove(f.record(updateDisposedName)))
			}, update.NextSyncDisposal, update.NextHold, "candidate disposal"},
			{"private_folder_left", updatePGConfigDir, func(t *testing.T, f *settleTestFixture) {
				updateHoldCheck(t, os.Mkdir(f.record(updatePGConfigDir), 0o700))
			}, update.NextSettleRemainder, update.NextHold, "candidate disposal"},
			{"abort_damaged", updateAbortName, func(t *testing.T, f *settleTestFixture) {
				settleTestDamage(t, f, updateAbortName)
			}, update.NextHold, update.NextHold, "settlement direction"},
		},
		true: {
			{"abort_beside_commit", updateAbortName, func(t *testing.T, f *settleTestFixture) {
				physicalTestWriteAbort(t, *f.s.store, f.record(""), 16)
			}, update.NextHold, update.NextHold, "settlement direction"},
			{"ticket_damaged", "move.json", func(t *testing.T, f *settleTestFixture) {
				settleTestDamage(t, f, "move.json")
			}, update.NextHold, update.NextHold, "data placement"},
			{"departure_unproved", "", func(t *testing.T, f *settleTestFixture) {
				f.arm = func() {
					f.census = newUpdateAttemptCensus(t)
					attemptProcessLateSurvivor(f.census, f.record(""))
				}
			}, update.NextUnfinished, update.NextUnfinished, "permitted programs"},
		},
	}
	settleTestDirections(t, func(t *testing.T, forward bool) {
		var f *settleTestFixture
		if forward {
			f = newSettleForwardFixture(t)
		} else {
			// At zero lines the opening's reader already refuses a foreign fence.
			f = newSettleAbortFixture(t, 5, 0)
		}
		f.atTerminal(t, update.NextCommand)
		for _, due := range []string{"terminal_due", "fence_due"} {
			if due == "fence_due" {
				f.expect(t, settleTestStep(f.publish()))
			}
			for _, row := range append(both[:len(both):len(both)], rows[forward]...) {
				t.Run(due+"/"+row.name, func(t *testing.T) {
					path := f.record(row.file)
					if row.file == "fence" {
						path = f.path("journal", "maintenance.json")
					}
					if row.file == "" {
						path = f.record("absent")
					}
					defer f.keep(t, path)()
					want := f.state(t)
					row.change(t, f)
					want.fence = f.state(t).fence
					step := row.step
					if due == "fence_due" {
						step = row.closing
					}
					f.unchanged(t, step, row.reason)
					f.assertState(t, want)
				})
				if t.Failed() {
					return
				}
			}
		}
		f.expect(t, settleTestStep(update.NextRemoveFence))
	})
}

// A program that lives after the disposal was finished holds the end as well.
func TestSettleUpdateLivingProgram(t *testing.T) {
	for _, due := range []string{"terminal_due", "fence_due"} {
		t.Run(due, func(t *testing.T) {
			f := newSettleAbortFixture(t, 11, 0)
			f.given.Selection = update.NextStaged
			f.atTerminal(t, update.NextCommand)
			step := update.NextEndRestricted
			if due == "fence_due" {
				f.expect(t, settleTestStep(f.publish()))
				step = update.NextHold
			}
			child := startUpdateExitChild(t, "ordinary")
			intent := updatePermitFixtureIntent()
			intent.Attempt, intent.Role = "attempt_eeeeeeeeeeeeeeee", "helper"
			intent.Scope = updatePermitScope{f.copy.key.installation, f.copy.key.operation, f.copy.key.generation, f.data(t)}
			intent.ParentPID, intent.ParentIdentity = child.pid, child.birth
			intent.Namespace = f.census.namespace
			var err error
			intent.Boot, err = serviceBootID()
			updateHoldCheck(t, err)
			attemptProcessAdd(f.census, child.pid, child.birth, "/", "/usr/bin/launcher")
			updateHoldCheck(t, f.copy.store.beginUpdatePermit(t.Context(), intent))
			f.unchanged(t, step, "permitted programs")
		})
	}
}

// The landing stands, but nobody has recorded it yet.
func TestSettleUpdateSeventeenEvents(t *testing.T) {
	requireStartingUpdateReserveVolume(t, t.TempDir())
	l := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	l.ready(t)
	receipt := physicalTestLand(t, l)
	f := &settleTestFixture{copy: &l.updateCopyTestFixture, renew: l.nextHold, forward: true, events: 17, census: newUpdateAttemptCensus(t),
		given: update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact, Entry: update.NextResult, Binding: update.NextResult}}
	updateHoldCheck(t, os.Remove(f.path("journal", "maintenance.json")))
	f.take(t, update.NextCommand)
	f.unchanged(t, update.NextSyncCandidate, "data placement")
	f.s.landing = receipt
	f.unchanged(t, update.NextAppendLanding, "progress events")
}

func TestSettleUpdateReserve(t *testing.T) {
	for _, name := range []string{"whole", "partly_released", "absent", "foreign"} {
		t.Run("committed/"+name, func(t *testing.T) {
			f := newSettleForwardFixture(t)
			reserve := f.record("reserve")
			f.take(t, update.NextCommand)
			switch name {
			case "partly_released":
				updateHoldCheck(t, f.copy.store.shrinkUpdateReserve(t.Context(), f.copy.key, updateCopyTestWorking))
				updateHoldCheck(t, f.copy.store.releaseUpdateReserve(t.Context(), f.copy.key, updateReserveForward, f.copy.block, 1))
			case "absent":
				updateHoldCheck(t, os.RemoveAll(reserve))
			case "foreign":
				updateHoldCheck(t, os.RemoveAll(reserve))
				updateHoldCheck(t, os.WriteFile(reserve, []byte("foreign"), 0o600))
				f.unchanged(t, update.NextHold, "settlement reserve")
				return
			}
			if name != "absent" {
				f.expect(t, settleTestStep(update.NextDisposeReserve))
			}
			f.expect(t, settleTestStep(update.NextPublishForwardTerminal))
			if f.state(t).reserve {
				t.Fatal("the terminal record stands beside a reserve")
			}
		})
	}
	// The reserve of an abort belongs to the abort's own step.
	t.Run("aborted", func(t *testing.T) {
		f := newSettleAbortFixture(t, 0, updateCopyTestWorking)
		f.take(t, update.NextCommand)
		f.unchanged(t, update.NextDisposeReserve, "settlement reserve")
		if !f.state(t).reserve {
			t.Fatal("the closing step disposed of an abort's reserve")
		}
	})
}

func TestSettleUpdateReadsFiveGivenFacts(t *testing.T) {
	given := []string{"Selection", "Admission", "Entry", "Binding", "Asker"}
	settleTestDirections(t, func(t *testing.T, forward bool) {
		f := newSettleTestFixture(t, forward)
		f.atTerminal(t, update.NextCommand)
		physical, err := physicalTestObserve(t, f.s, f.subject, f.given.Selection, port.Shortage{}, f.census)
		updateHoldCheck(t, err)
		right, disk := f.given, reflect.ValueOf(physical.Facts)
		for _, name := range given {
			t.Run("without_"+name, func(t *testing.T) {
				f.given = right
				reflect.ValueOf(&f.given).Elem().FieldByName(name).SetZero()
				got, err := f.settle()
				updateHoldCheck(t, err)
				if got.Step != update.NextUnfinished || got.Changed || got.Closed || f.state(t).terminal != "" {
					t.Fatalf("settlement without %s = %+v, want unfinished", name, got)
				}
			})
		}
		f.given = right
		all := reflect.ValueOf(&f.given).Elem()
		for i := range all.NumField() {
			name, field := all.Type().Field(i).Name, all.Field(i)
			if slices.Contains(given, name) {
				continue
			}
			if field.Kind() == reflect.String {
				field.SetString("given by the caller")
			} else {
				field.SetUint(99)
			}
			if field.IsZero() || field.Equal(disk.Field(i)) {
				t.Fatalf("fixture does not change %s", name)
			}
		}
		f.expect(t, settleTestStep(f.publish()))
		f.expect(t, settleTestStep(update.NextRemoveFence))
	})
}

// Who wrote the terminal record plays no part: the next holder of another kind
// closes by the same one.
func TestSettleUpdateOtherHolderCloses(t *testing.T) {
	settleTestDirections(t, func(t *testing.T, forward bool) {
		for _, first := range []update.NextAsker{update.NextHost, update.NextCommand} {
			t.Run(string(first)+"_first", func(t *testing.T) {
				f := newSettleTestFixture(t, forward)
				right := f.given
				f.given.Entry, f.given.Binding = update.NextResult, update.NextResult
				if forward {
					f.given.Entry, f.given.Binding = update.NextOriginal, update.NextOriginal
				}
				lagging, second := f.given, update.NextCommand
				if first == update.NextCommand {
					f.given, second = right, update.NextHost
				}
				f.atFence(t, first)
				want := f.state(t)
				before, err := os.Lstat(f.record("terminal.json"))
				updateHoldCheck(t, err)
				f.given = lagging
				f.next(t, second)
				if second == update.NextCommand {
					f.unchanged(t, update.NextWriteEntry, "service entry")
					f.given.Entry = right.Entry
					f.unchanged(t, update.NextWriteBinding, "service binding")
					f.given.Binding = right.Binding
				}
				f.expect(t, settleTestStep(update.NextRemoveFence))
				f.given = right
				f.given.Asker = second
				f.done(t, want.journal, want.terminal)
				after, err := os.Lstat(f.record("terminal.json"))
				updateHoldCheck(t, err)
				if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("the second holder replaced the terminal record")
				}
			})
		}
	})
}

var errSettleTestCut = errors.New("test settlement interruption")

// settleTestSeams lets one test replace the seams and put them back before the
// next holder starts.
func settleTestSeams(t *testing.T) func() {
	t.Helper()
	file, journal, store, reserve := syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory, beforeUpdateReserveEffect
	restore := func() {
		syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory, beforeUpdateReserveEffect = file, journal, store, reserve
	}
	t.Cleanup(restore)
	return restore
}

func (f *settleTestFixture) cutReserve(*testing.T) {
	beforeUpdateReserveEffect = func(stage string) error {
		if stage == "rmdir" {
			return errSettleTestCut
		}
		return nil
	}
}

func (f *settleTestFixture) cutTerminal(*testing.T) {
	path, store := f.record("terminal.json"), syncUpdateStoreDirectory
	syncUpdateStoreDirectory = func(dir string) error {
		if _, err := os.Lstat(path); err == nil {
			return errSettleTestCut
		}
		return store(dir)
	}
}

// cutRemoval stops after the unlink of the fence, before or after the sync of
// its folder.
func (f *settleTestFixture) cutRemoval(synced bool) {
	path, journal := f.path("journal", "maintenance.json"), syncUpdateJournalDirectory
	syncUpdateJournalDirectory = func(dir string) error {
		if _, err := os.Lstat(path); err == nil {
			return journal(dir)
		}
		if synced {
			if err := journal(dir); err != nil {
				return err
			}
		}
		return errSettleTestCut
	}
}

func (f *settleTestFixture) cutLine(t *testing.T) {
	path, file := f.path(repairLog), syncFile
	before := updateLogContents(t, path)
	syncFile = func(opened *os.File) error {
		if opened.Name() == path && updateLogContents(t, path) != before {
			return errSettleTestCut
		}
		return file(opened)
	}
}

// refused requires an error, no answer and no later effect of the same scope.
func (f *settleTestFixture) refused(t *testing.T, want settleTestState) {
	t.Helper()
	before := updateHoldTree(t, f.copy.store.cell)
	counts, effects := physicalTestSyncs(t)
	got, err := f.settle()
	if err == nil || got != (port.Settlement{}) {
		t.Fatalf("settlement = %+v (%v), want a refusal without an answer", got, err)
	}
	if *counts != (normalizeSyncCounts{}) || *effects != 0 {
		t.Fatalf("the refused settlement synced %+v with %d record effects", *counts, *effects)
	}
	updateHoldUnchanged(t, f.copy.store.cell, before)
	f.assertState(t, want)
}

func TestSettleUpdateCuts(t *testing.T) {
	for _, row := range []struct {
		name string
		due  update.NextStep                      // Zero is the terminal record of the direction.
		cut  func(*testing.T, *settleTestFixture) // Nil drops the hold after the whole effect.
		// The state where the next holder starts.
		stands func(before, now settleTestState, line string) bool
	}{
		{"inside_reserve", update.NextDisposeReserve, func(t *testing.T, f *settleTestFixture) { f.cutReserve(t) },
			func(before, now settleTestState, _ string) bool { return now == before }},
		{"after_reserve", update.NextDisposeReserve, nil,
			func(before, now settleTestState, _ string) bool { before.reserve = false; return now == before }},
		{"terminal_unsynced", 0, func(t *testing.T, f *settleTestFixture) { f.cutTerminal(t) },
			func(before, now settleTestState, _ string) bool {
				before.terminal = now.terminal
				return now == before && now.terminal != ""
			}},
		{"after_terminal", 0, nil,
			func(before, now settleTestState, _ string) bool {
				before.terminal = now.terminal
				return now == before && now.terminal != ""
			}},
		{"removal_unsynced", update.NextRemoveFence, func(_ *testing.T, f *settleTestFixture) { f.cutRemoval(false) },
			func(before, now settleTestState, _ string) bool { before.fence = ""; return now == before }},
		{"removal_synced", update.NextRemoveFence, func(_ *testing.T, f *settleTestFixture) { f.cutRemoval(true) },
			func(before, now settleTestState, _ string) bool { before.fence = ""; return now == before }},
		{"inside_line", update.NextRemoveFence, func(t *testing.T, f *settleTestFixture) { f.cutLine(t) },
			func(before, now settleTestState, line string) bool {
				before.fence, before.journal = "", before.journal+line[:len(line)/2]
				return now == before
			}},
		{"line_unsynced", update.NextRemoveFence, func(t *testing.T, f *settleTestFixture) { f.cutLine(t) },
			func(before, now settleTestState, line string) bool {
				before.fence, before.journal = "", before.journal+line
				return now == before
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := func(t *testing.T, forward bool) {
				f := newSettleTestFixture(t, forward)
				due := row.due
				switch due {
				case update.NextDisposeReserve:
					f.take(t, update.NextCommand)
				case update.NextRemoveFence:
					f.atFence(t, update.NextCommand)
				default:
					due = f.publish()
					f.atTerminal(t, update.NextCommand)
				}
				before := f.state(t)
				if row.cut == nil {
					f.expect(t, settleTestStep(due))
				} else {
					restore := settleTestSeams(t)
					row.cut(t, f)
					got, err := f.settle()
					restore()
					if err == nil || got != (port.Settlement{}) {
						t.Fatalf("settlement = %+v (%v), want an error without an answer", got, err)
					}
					if due != update.NextDisposeReserve {
						f.refused(t, f.state(t))
					}
				}
				line := ""
				if due == update.NextRemoveFence {
					_, record := f.published(t)
					line = updateTerminalLine(record.At)
				}
				if row.name == "inside_line" { // No seam stops inside the write.
					repairSeed(t, f.copy.store.cell, before.journal+line[:len(line)/2])
				}
				now := f.state(t)
				if !row.stands(before, now, line) {
					t.Fatalf("the cut left %+v from %+v", now, before)
				}
				f.next(t, update.NextDirect)
				f.end(t)
				terminal := now.terminal
				if terminal == "" {
					terminal, _ = f.published(t)
				}
				f.done(t, before.journal, terminal)
			}
			if row.due == update.NextDisposeReserve { // The reserve of an abort is not this step's.
				run(t, true)
				return
			}
			settleTestDirections(t, run)
		})
	}
}

// The fence that a second holder put back is removed like the first one.
func TestSettleUpdateCutTwice(t *testing.T) {
	settleTestDirections(t, func(t *testing.T, forward bool) {
		f := newSettleTestFixture(t, forward)
		f.atFence(t, update.NextHost)
		want := f.state(t)
		cut := func() {
			t.Helper()
			restore := settleTestSeams(t)
			f.cutRemoval(true)
			_, err := f.settle()
			restore()
			if err == nil {
				t.Fatal("the cut removal was accepted")
			}
			gone := want
			gone.fence = ""
			f.assertState(t, gone)
		}
		cut()
		f.next(t, update.NextCommand) // Replays the fence.
		f.assertState(t, want)
		f.next(t, update.NextDirect)
		f.end(t)
		f.done(t, want.journal, want.terminal)
	})
}

// The work ends between the removal of the fence and the closing line.
func TestSettleUpdateWorkContextEnds(t *testing.T) {
	endAtRemoval := func(t *testing.T, f *settleTestFixture) (context.Context, func()) {
		work, _, _, endWork, _ := updateCancellationContexts(t)
		path := f.path("journal", "maintenance.json")
		restore, journal := settleTestSeams(t), syncUpdateJournalDirectory
		syncUpdateJournalDirectory = func(dir string) error {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				endWork()
			}
			return journal(dir)
		}
		return work, restore
	}
	settleTestDirections(t, func(t *testing.T, forward bool) {
		t.Run("step", func(t *testing.T) {
			f := newSettleTestFixture(t, forward)
			f.atFence(t, update.NextCommand)
			want := f.state(t)
			work, restore := endAtRemoval(t, f)
			var got port.Settlement
			err := f.s.withCommandRead(f.s.ctx, func() error {
				var err error
				got, err = f.s.finishCommandUpdate(work, f.subject, f.given, f.census)
				return err
			})
			restore()
			updateHoldCheck(t, err)
			if got != settleTestStep(update.NextRemoveFence) || work.Err() == nil {
				t.Fatalf("settlement after the end of the work = %+v, want the closed update", got)
			}
			f.done(t, want.journal, want.terminal)
		})
		t.Run("entrance", func(t *testing.T) {
			f := newSettleTestFixture(t, forward)
			f.atFence(t, update.NextCommand)
			want := f.state(t)
			work, restore := endAtRemoval(t, f)
			got, err := f.s.settleCommandUpdate(work, f.subject, f.given)
			restore()
			if !errors.Is(err, context.Canceled) || got != (port.Settlement{}) {
				t.Fatalf("settlement = %+v (%v), want the ended work without an answer", got, err)
			}
			f.done(t, want.journal, want.terminal)
		})
	})
	t.Run("reserve", func(t *testing.T) {
		f := newSettleForwardFixture(t)
		f.take(t, update.NextCommand)
		want := f.state(t)
		work, _, _, endWork, _ := updateCancellationContexts(t)
		var stages []string
		updateReserveTestHook(t, func(stage string) error {
			stages = append(stages, stage)
			if stage == "rmdir" {
				endWork()
			}
			return nil
		})
		var got port.Settlement
		updateHoldCheck(t, f.s.withCommandRead(f.s.ctx, func() error {
			var err error
			got, err = f.s.finishCommandUpdate(work, f.subject, f.given, f.census)
			return err
		}))
		if got != settleTestStep(update.NextDisposeReserve) || work.Err() == nil {
			t.Fatalf("settlement after the end of the work = %+v, want the disposed reserve", got)
		}
		if len(stages) < 2 || !slices.Equal(stages[len(stages)-2:], []string{"rmdir", "parent-sync"}) {
			t.Fatalf("the disposal ended at %v", stages)
		}
		want.reserve = false
		f.assertState(t, want)
	})
}

// A proposed event without its line is not counted, and when the terminal
// record stands nobody reads it any more.
func TestSettleUpdateSurvivingProposal(t *testing.T) {
	for _, events := range []int{0, 5} {
		t.Run(fmt.Sprintf("%d_events", events), func(t *testing.T) {
			f := newSettleAbortFixture(t, events, 0)
			f.take(t, update.NextCommand)
			proposal := f.propose(t, events+1)
			f.subject = physicalTestQuiet(t, f.s)
			counted := func(closed bool) {
				t.Helper()
				physical, err := physicalTestObserve(t, f.s, f.subject, f.given.Selection, port.Shortage{}, f.census)
				updateHoldCheck(t, err)
				want := update.NextCount(events + 1)
				if closed {
					want = 0
				}
				if physical.Facts.Events != want {
					t.Fatalf("the reading counts %d, want %d", physical.Facts.Events, want)
				}
				var abort updateAbortDecision
				present, err := readUpdateDisposalRecord(t.Context(), f.record(updateAbortName), &abort)
				updateHoldCheck(t, err)
				if !present || abort.Events != uint64(events) {
					t.Fatalf("the abort counts %d events, want %d", abort.Events, events)
				}
			}
			counted(false)
			if events != 0 { // At zero lines nobody reads event 1 beside the fence.
				restore := f.keep(t, proposal)
				updateHoldCheck(t, os.WriteFile(proposal, []byte("damaged"), 0o600))
				f.refused(t, f.state(t))
				restore()
			}
			f.expect(t, settleTestStep(update.NextPublishAbortTerminal))
			want := f.state(t)
			f.published(t) // Counts the complete lines too.
			counted(false)
			updateHoldCheck(t, os.WriteFile(proposal, []byte("damaged"), 0o600))
			counted(false)
			restore := settleTestSeams(t)
			f.cutRemoval(true)
			_, err := f.settle()
			restore()
			if err == nil {
				t.Fatal("the cut removal was accepted")
			}
			f.renew(t)
			f.s = normalizeTestScope(t, f.copy.store)
			f.subject = normalizeTestRead(t, f.s).Subject
			opening, err := f.s.normalizeCommandOpening(f.s.ctx, f.subject) // Settles the lines and leaves the fence absent.
			updateHoldCheck(t, err)
			if !opening.Changed || f.state(t).fence != "" {
				t.Fatal("the fixture does not stand between the removal and the replay")
			}
			counted(false)
			f.take(t, update.NextDirect)
			f.expect(t, settleTestStep(update.NextRemoveFence))
			f.done(t, want.journal, want.terminal)
			counted(true)
			if raw, err := os.ReadFile(proposal); err != nil || string(raw) != "damaged" {
				t.Fatalf("the end touched the proposal: %v", err)
			}
		})
	}
}

// propose leaves the good files of the next event, as a cut before its line does.
func (f *settleTestFixture) propose(t *testing.T, number int) string {
	t.Helper()
	prep, plan, err := f.copy.store.readUpdatePreparationSet(t.Context(), f.record(""))
	updateHoldCheck(t, err)
	progress := updateProgressFixture{updateStore: f.copy.store, dir: f.record(""), preparation: prep,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries}
	event := progress.events[number-1]
	event.subject, event.proof = updateTxnSubject{plan.IntentID, f.copy.key, prep.updateTxnOwner()}, ""
	if number == 1 {
		event.previous.id = plan.IntentID
	}
	progress.seed(t, event, progressTestLine(event), true)
	return progress.path("event", number)
}

// The data of a closed update belongs to ordinary work. Only its names, a fence
// and a begun removal are still asked.
func TestSettleUpdateClosed(t *testing.T) {
	settleTestDirections(t, func(t *testing.T, forward bool) {
		f := newSettleTestFixture(t, forward)
		f.atFence(t, update.NextCommand)
		standing := f.state(t).fence
		f.expect(t, settleTestStep(update.NextRemoveFence))
		f.subject = physicalTestQuiet(t, f.s)
		right := f.given
		other := update.NextOriginal
		if !forward {
			other = update.NextResult
		}
		answers := func() {
			t.Helper()
			for _, asker := range []update.NextAsker{update.NextCommand, update.NextHost} {
				f.given = right
				f.given.Asker = asker
				f.unchanged(t, update.NextDone, "settlement complete")
				f.given.Entry, f.given.Binding = other, other
				f.unchanged(t, update.NextWriteEntry, "service entry")
				f.given.Entry = right.Entry
				f.unchanged(t, update.NextWriteBinding, "service binding")
			}
			f.given = right
			fence := f.path("journal", "maintenance.json")
			updateHoldCheck(t, os.WriteFile(fence, []byte(standing), 0o600))
			f.unchanged(t, update.NextUnfinished, "operation prefix")
			updateHoldCheck(t, os.Remove(fence))
			data := f.path("pg", "PG_VERSION")
			raw, err := os.ReadFile(data)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.Remove(data))
			f.unchanged(t, update.NextNotOurs, "removal mark")
			updateHoldCheck(t, os.WriteFile(data, raw, 0o600))
		}
		answers()
		updateHoldCheck(t, os.WriteFile(f.record("reserve"), []byte("foreign"), 0o600))
		updateHoldCheck(t, os.WriteFile(f.record(updateAbortName), []byte("damaged"), 0o600))
		answers()
	})
}
