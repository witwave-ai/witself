//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"golang.org/x/sys/unix"
)

// forwardTestFixture stands at complete event 16 beside a definitive commit.
type forwardTestFixture struct {
	*updateLandingStepFixture
	s       *updateCommandScope
	subject port.Subject
	given   update.NextFacts
	use     port.Target             // What UseTarget hands in.
	image   update.HandoffSelection // What the independent journal selects.
	images  []port.Switch           // Every image that a step gave to the judge.
	judge   func(port.Switch) (update.HandoffSelection, error)
	census  processCensusReader // Nil asks the real one through the entrance.
}

func newForwardTestFixture(t *testing.T, options updateLandingStepOptions) *forwardTestFixture {
	t.Helper()
	f := newForwardTestFixtureWithWorkingReserve(t, options)
	forwardTestReturnWorking(t, f.store, f.key)
	return f
}

// forwardTestReturnWorking gives the whole working space back, as the copy and
// the migration have done before event 16. A step that needs room asks for that
// first.
func forwardTestReturnWorking(t *testing.T, store updateStore, key updateTxnKey) {
	t.Helper()
	reserve, err := store.readUpdateReserve(t.Context(), key)
	updateHoldCheck(t, err)
	if reserve.files[updateReserveWorkingName] != 0 {
		updateHoldCheck(t, store.shrinkUpdateReserve(t.Context(), key, reserve.record.WorkingBytes))
	}
}

func newForwardTestFixtureWithWorkingReserve(t *testing.T, options updateLandingStepOptions) *forwardTestFixture {
	t.Helper()
	requireStartingUpdateReserveVolume(t, t.TempDir())
	l := newPhysicalLandingFixture(t, options)
	physicalTestAtHealth(t, l)
	newPhysicalControlFixture(t, l.updateTicketFixture)
	p := l.progressFixture(t)
	seen, err := p.observe(t)
	updateHoldCheck(t, err)
	f := &forwardTestFixture{updateLandingStepFixture: l}
	f.image = updateEvidenceFixture{updateProgressFixture: *p, plan: l.plan}.selection(update.HandoffCommitted, false, seen)
	f.image.Receipt = update.Digest([]byte(f.image.Receipt))
	f.image.Current.Target.Receipt = f.image.Receipt
	f.judge = f.committed
	f.use = port.Target{Control: l.controlDigest, PostgreSQL: updateTicketVersions[0], Server: updateTicketVersions[1], Worker: updateTicketVersions[2]}
	f.given = update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact, Entry: update.NextOriginal, Binding: update.NextOriginal}
	// The copy fixture spells the fence in another way than the product.
	updateHoldCheck(t, os.Remove(l.store.cell.path("journal", "maintenance.json")))
	return f
}

func (f *forwardTestFixture) committed(image port.Switch) (update.HandoffSelection, error) {
	f.images = append(f.images, image)
	selection := f.image
	selection.Count = image.Count
	return selection, nil
}

// custody brings back what the last private server and the copy left behind.
func (f *forwardTestFixture) custody(t *testing.T) {
	t.Helper()
	for _, dir := range []string{"run", "run/credentials"} {
		updateHoldCheck(t, os.Mkdir(filepath.Join(f.copyDir, dir), 0o700))
	}
	members, err := os.ReadDir(f.store.cell.path("run", "credentials"))
	updateHoldCheck(t, err)
	names := []string{"run/postgres.password"}
	for _, member := range members {
		names = append(names, "run/credentials/"+member.Name())
	}
	for _, name := range names {
		raw, err := os.ReadFile(f.store.cell.path(name))
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, name), raw, 0o600))
	}
	addUpdateCustodyArtifacts(t, f.updateTicketFixture)
}

// take gives the fixture's holds to one asker. A host really has the starting
// pair.
func (f *forwardTestFixture) take(t *testing.T, asker update.NextAsker) {
	t.Helper()
	if asker == update.NextHost {
		startingUpdateTestCopy(t, &f.updateCopyTestFixture)
	}
	f.takeWithoutTarget(t, asker)
	updateHoldCheck(t, f.s.useCommandTarget(f.s.ctx, f.use))
}

func (f *forwardTestFixture) takeWithoutTarget(t *testing.T, asker update.NextAsker) {
	t.Helper()
	store := f.store
	store.targetControlDigest = ""
	f.s = normalizeTestScope(t, store)
	f.given.Asker = asker
}

// next drops the holds and goes on with a new holder.
func (f *forwardTestFixture) next(t *testing.T, asker update.NextAsker) {
	t.Helper()
	f.nextHold(t)
	f.take(t, asker)
}

// forward normalizes first, because each event makes its own receipt old.
func (f *forwardTestFixture) forward(t *testing.T) (port.Forwarded, error) {
	t.Helper()
	f.subject = physicalTestQuiet(t, f.s)
	if f.census != nil {
		return f.step(f.s.ctx, port.Shortage{})
	}
	return f.s.forwardCommandUpdate(f.s.ctx, f.subject, f.given, port.Shortage{}, f.judge)
}

// step calls the step itself and keeps its own error.
func (f *forwardTestFixture) step(ctx context.Context, shortage port.Shortage) (port.Forwarded, error) {
	return f.stepWithReadings(ctx, shortage, updateForwardReadings{})
}

func (f *forwardTestFixture) stepWithReadings(ctx context.Context, shortage port.Shortage, readings updateForwardReadings) (got port.Forwarded, err error) {
	readings.census = f.census
	if readings.census == nil {
		readings.census = processCensusProc{}
	}
	if readings.ticket == nil {
		readings.ticket = forwardTestEnoughRoom
	}
	if readings.shortage == nil {
		readings.shortage = forwardTestEnoughRoom
	}
	scopeErr := f.s.withCommandRead(f.s.ctx, func() error {
		got, err = f.s.finishCommandForward(ctx, f.subject, f.given, shortage, f.judge, readings)
		return nil
	})
	if err == nil {
		err = scopeErr
	}
	return got, err
}

func forwardTestEnoughRoom(context.Context, updateTxnKey, updateForwardRoomWork) (updateBudgetShortage, error) {
	return updateBudgetShortage{}, nil
}

func (f *forwardTestFixture) expectRoom(t *testing.T, readings updateForwardReadings, shortage port.Shortage, want port.Forwarded) {
	t.Helper()
	got, err := f.stepWithReadings(f.s.ctx, shortage, readings)
	if err != nil || got != want {
		t.Fatalf("forward room step = %+v (%v), want %+v without an error", got, err, want)
	}
}

func (f *forwardTestFixture) expect(t *testing.T, want port.Forwarded) {
	t.Helper()
	got, err := f.forward(t)
	updateHoldCheck(t, err)
	if got != want {
		t.Fatalf("forward step = %+v, want %+v", got, want)
	}
}

var forwardTestReasons = map[update.NextStep]update.NextReason{
	update.NextAppendCommit: "progress events", update.NextRestoreSettings: "private settings", update.NextPublishTicket: "move ticket",
	update.NextMoveSource: "data placement", update.NextSyncSource: "data placement", update.NextSyncCandidate: "data placement",
	update.NextAppendLanding: "progress events", update.NextReleaseReserve: "settlement reserve",
}

// walk requires exactly these steps, each of them taken.
func (f *forwardTestFixture) walk(t *testing.T, steps ...update.NextStep) {
	t.Helper()
	for _, step := range steps {
		f.expect(t, port.Forwarded{Step: step, Reason: forwardTestReasons[step], Changed: true})
	}
}

// unchanged requires one answer without an effect and without a question to the
// judge of the journal. Its cause is the one of the reading.
func (f *forwardTestFixture) unchanged(t *testing.T, step update.NextStep, reason update.NextReason) {
	t.Helper()
	f.subject = physicalTestQuiet(t, f.s)
	census := f.census
	if census == nil {
		census = processCensusProc{}
	}
	physical, err := physicalTestObserve(t, f.s, f.subject, f.given.Selection, port.Shortage{}, census)
	updateHoldCheck(t, err)
	before, images := updateHoldTree(t, f.store.cell), len(f.images)
	f.expect(t, port.Forwarded{Step: step, Reason: reason, Cause: physical.Cause})
	updateHoldUnchanged(t, f.store.cell, before)
	if len(f.images) != images {
		t.Fatal("an answer without an effect asked for the selection")
	}
}

func (f *forwardTestFixture) operation(names ...string) string {
	return filepath.Join(append([]string{filepath.Dir(f.copyDir)}, names...)...)
}

// ticket requires the durable ticket, built by hand but for the two tree digests.
func (f *forwardTestFixture) ticket(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(f.ticketPath())
	updateHoldCheck(t, err)
	got, err := update.ReadMoveTicket(raw)
	updateHoldCheck(t, err)
	old := f.source()
	if _, err := os.Lstat(f.retained()); err == nil {
		old = f.retained()
	}
	control, err := os.ReadFile(filepath.Join(old, "global", "pg_control"))
	updateHoldCheck(t, err)
	final, err := os.ReadFile(f.finalPath())
	updateHoldCheck(t, err)
	want := update.MoveTicket{
		Version: 1, Generation: f.key.generation, InstallationID: f.key.installation, OperationID: f.key.operation,
		Root: f.store.cell.cfg.Root, Lineage: f.preparation.Initial.Lineage,
		OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
		OldData: f.preparation.Initial.Data, NewData: f.preparation.Data, OldControl: update.Digest(control), OldState: update.MoveSourceExact,
		OldInventory: got.OldInventory, NewInventory: got.NewInventory, Witness: f.witnessDigest, Target: updateLandingStepTarget,
	}
	want.Final.Attempt, want.Final.Digest = f.target.Start.Attempt, update.Digest(final)
	if got != want {
		t.Fatalf("move ticket = %+v, want %+v", got, want)
	}
	return update.Digest(raw)
}

// events requires the journal and the files of the events 17 to last, each of
// them built by hand but for the new identifiers and the times.
func (f *forwardTestFixture) events(t *testing.T, last int) {
	t.Helper()
	p := f.progressFixture(t)
	log, err := os.ReadFile(f.store.cell.path(repairLog))
	updateHoldCheck(t, err)
	rest, ok := strings.CutPrefix(string(log), string(f.head16))
	if !ok {
		t.Fatal("the journal up to complete event 16 changed")
	}
	lines := strings.SplitAfter(rest, "\n")
	if len(lines) != last-16+1 || lines[last-16] != "" {
		t.Fatalf("the journal has %d lines behind event 16, want %d", len(lines)-1, last-16)
	}
	previous := p.events[15].link
	for number := 17; number <= last; number++ {
		raw, err := os.ReadFile(p.path("proof", number))
		updateHoldCheck(t, err)
		var proof updateProgressProof
		updateHoldCheck(t, json.Unmarshal(raw, &proof))
		event := updateTxnEvent{version: 1, subject: p.events[0].subject, previous: previous, link: updateTxnLink{id: proof.Event, revision: uint64(number)},
			state: updateCommitted, kind: updateTxnStarted, proof: update.Digest(raw)}
		kind, state := "commit-verified", "started"
		body := fmt.Sprintf(`{"version":1,"journal_revision":%d,"binding":%q,"receipt":%q}`, f.image.Revision, f.image.Current.Target.Binding, f.image.Receipt)
		if number == 18 {
			event.kind, kind, state = updateTxnCompleted, "data-landed", "done"
			body = fmt.Sprintf(`{"version":1,"ticket":%q}`, f.ticket(t))
		}
		want := updateProgressProof{Version: 1, Event: proof.Event, Kind: kind, Body: []byte(body), Subject: update.Digest(fmt.Appendf(nil,
			"update-progress-proof-v1 %q %q %d %q %d %q %d", f.key.installation, f.key.operation, f.key.generation, f.plan.IntentID, number, previous.id, previous.revision))}
		if string(raw) != string(updateManifestTestJSON(t, want)) || !strings.HasPrefix(proof.Event, "event_") {
			t.Fatalf("proof of event %d = %+v, want %+v", number, proof, want)
		}
		line := lines[number-17]
		var entry updateJournalEntry
		updateHoldCheck(t, json.Unmarshal([]byte(line), &entry))
		if entry.At.IsZero() || entry != (updateJournalEntry{Operation: "update", Step: string(updateCommitted), State: state, At: entry.At}) {
			t.Fatalf("journal line of event %d = %+v", number, entry)
		}
		updateLandingStepBytes(t, p.path("event", number), updateManifestTestJSON(t, newUpdateProgressRecord(event, line)))
		previous = event.link
	}
	if _, err := os.Lstat(p.path("proof", last+1)); !os.IsNotExist(err) {
		t.Fatalf("something of event %d stands: %v", last+1, err)
	}
}

// landed requires the end of the way at complete event 18.
func (f *forwardTestFixture) landed(t *testing.T) {
	t.Helper()
	f.assertArrangement(t, 2)
	updateLandingStepBytes(t, f.store.cell.path("manifest.json"), f.manifest)
	updateLandingStepBytes(t, f.referencePath(), f.reference)
	f.events(t, 18)
}

// seen requires the counts of the complete events in the judged images.
func (f *forwardTestFixture) seen(t *testing.T, want ...uint64) {
	t.Helper()
	p := f.progressFixture(t)
	now, err := p.observe(t)
	updateHoldCheck(t, err)
	binding := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}.referenceBinding(now.progress.entries[15])
	var counts []uint64
	for _, image := range f.images {
		if image.Subject != f.subject || image.Binding != binding || image.Later {
			t.Fatalf("judged image = %+v, want the settled journal of this operation", image)
		}
		counts = append(counts, image.Count)
	}
	if got := slices.Compact(counts); !slices.Equal(got, want) {
		t.Fatalf("judged images count %v complete events, want %v", got, want)
	}
}

func TestForwardUpdateWholeWay(t *testing.T) {
	for _, asker := range []update.NextAsker{update.NextCommand, update.NextHost} {
		t.Run(string(asker), func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.custody(t)
			f.take(t, asker)
			f.walk(t, update.NextAppendCommit)
			f.seen(t, 16)
			f.events(t, 17)
			f.walk(t, update.NextRestoreSettings)
			for _, name := range []string{f.operation(updatePGConfigDir), f.operation("postgres.log"), filepath.Join(f.copyDir, "run")} {
				updateReapAbsent(t, name)
			}
			f.missing(t)
			f.walk(t, update.NextPublishTicket)
			f.ticket(t)
			f.assertArrangement(t, 0)
			f.walk(t, update.NextMoveSource)
			f.assertArrangement(t, 2)
			f.events(t, 17)
			f.seen(t, 16, 17)
			f.walk(t, update.NextAppendLanding)
			f.landed(t)
			if asker == update.NextHost {
				f.unchanged(t, update.NextDisposeReserve, "settlement reserve")
			} else {
				f.unchanged(t, update.NextWriteEntry, "service entry")
			}
		})
	}
}

// Every constant of the judge has a decision here. A new one fails.
var forwardTestArms = []struct {
	name      string
	step, arm update.NextStep
}{
	{"NextUnfinished", update.NextUnfinished, update.NextUnfinished},
	{"NextHold", update.NextHold, update.NextUnfinished},
	{"NextNotOurs", update.NextNotOurs, update.NextUnfinished},
	{"NextDone", update.NextDone, update.NextUnfinished},
	{"NextSyncPrefix", update.NextSyncPrefix, update.NextUnfinished},
	{"NextTrimSuffix", update.NextTrimSuffix, update.NextUnfinished},
	{"NextReplayFence", update.NextReplayFence, update.NextUnfinished},
	{"NextSyncFence", update.NextSyncFence, update.NextUnfinished},
	{"NextReleaseReserve", update.NextReleaseReserve, update.NextReleaseReserve},
	{"NextDisposeReserve", update.NextDisposeReserve, update.NextUnfinished},
	{"NextRecordAbort", update.NextRecordAbort, update.NextUnfinished},
	{"NextEndRestricted", update.NextEndRestricted, update.NextEndRestricted},
	{"NextEndPrivatePG", update.NextEndPrivatePG, update.NextEndPrivatePG},
	{"NextPersistSQL", update.NextPersistSQL, update.NextPersistSQL},
	{"NextRecoverCandidate", update.NextRecoverCandidate, update.NextRecoverCandidate},
	{"NextRestoreSettings", update.NextRestoreSettings, update.NextRestoreSettings},
	{"NextPublishTicket", update.NextPublishTicket, update.NextPublishTicket},
	{"NextMoveSource", update.NextMoveSource, update.NextMoveSource},
	{"NextSyncSource", update.NextSyncSource, update.NextMoveSource},
	{"NextMoveCandidate", update.NextMoveCandidate, update.NextMoveSource},
	{"NextSyncCandidate", update.NextSyncCandidate, update.NextMoveSource},
	{"NextPublishManifest", update.NextPublishManifest, update.NextMoveSource},
	{"NextAdvanceReference", update.NextAdvanceReference, update.NextMoveSource},
	{"NextSyncReference", update.NextSyncReference, update.NextMoveSource},
	{"NextAppendCommit", update.NextAppendCommit, update.NextAppendCommit},
	{"NextAppendLanding", update.NextAppendLanding, update.NextAppendLanding},
	{"NextPublishDisposal", update.NextPublishDisposal, update.NextUnfinished},
	{"NextRemoveCandidate", update.NextRemoveCandidate, update.NextUnfinished},
	{"NextSyncDisposal", update.NextSyncDisposal, update.NextUnfinished},
	{"NextCompleteDisposal", update.NextCompleteDisposal, update.NextUnfinished},
	{"NextSettleRemainder", update.NextSettleRemainder, update.NextUnfinished},
	{"NextWriteEntry", update.NextWriteEntry, update.NextUnfinished},
	{"NextWriteBinding", update.NextWriteBinding, update.NextUnfinished},
	{"NextPublishAbortTerminal", update.NextPublishAbortTerminal, update.NextUnfinished},
	{"NextPublishForwardTerminal", update.NextPublishForwardTerminal, update.NextUnfinished},
	{"NextRemoveFence", update.NextRemoveFence, update.NextUnfinished},
	{"NextSyncFenceRemoval", update.NextSyncFenceRemoval, update.NextUnfinished},
	{"NextCloseOperation", update.NextCloseOperation, update.NextUnfinished},
}

func TestForwardUpdateArms(t *testing.T) {
	t.Run("constants", func(t *testing.T) {
		var parses sourceParses
		defer parses.close()
		file, err := parses.parseDisk("update/next.go", parser.SkipObjectResolution)
		updateHoldCheck(t, err)
		var declared, decided []string
		for _, declaration := range file.Decls {
			block, ok := declaration.(*ast.GenDecl)
			if !ok || len(block.Specs) == 0 {
				continue
			}
			first, ok := block.Specs[0].(*ast.ValueSpec)
			if !ok || first.Type == nil || types.ExprString(first.Type) != "NextStep" {
				continue
			}
			for _, spec := range block.Specs {
				declared = append(declared, spec.(*ast.ValueSpec).Names[0].Name)
			}
		}
		for number, row := range forwardTestArms {
			if row.step != update.NextStep(number) {
				t.Fatalf("%s is the number %d, want %d", row.name, row.step, number)
			}
			decided = append(decided, row.name)
		}
		if !slices.Equal(declared, decided) {
			t.Fatalf("the judge declares the steps %v, and this table decides %v", declared, decided)
		}
	})
	for _, selection := range []update.NextSelection{update.NextCommit, update.NextUntouched, update.NextDiscarded, update.NextIntent} {
		for _, row := range forwardTestArms {
			t.Run(strings.ReplaceAll(string(selection), " ", "_")+"/"+row.name, func(t *testing.T) {
				want := update.NextUnfinished
				if selection == update.NextCommit {
					want = row.arm
				}
				if got := updateForwardArm(row.step, selection); got != want {
					t.Fatalf("arm = %d, want %d", got, want)
				}
			})
		}
	}
}

// A first holder is cut inside the landing step. The next one reads what stands
// and lands again, whatever is done already.
func TestForwardUpdateLandingCuts(t *testing.T) {
	for _, row := range []struct {
		name  string
		after int
		step  update.NextStep
		twice bool
	}{
		{"after_03", 3, update.NextSyncSource, false}, {"after_05", 5, update.NextSyncSource, false}, {"after_06", 6, update.NextSyncCandidate, false},
		{"after_08", 8, update.NextSyncCandidate, false}, {"after_12", 12, update.NextSyncCandidate, false}, {"after_17", 17, update.NextSyncCandidate, false},
		{"after_05_and_before_event_18", 5, update.NextSyncSource, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, update.NextCommand)
			f.walk(t, update.NextAppendCommit, update.NextPublishTicket)
			f.cut(t, row.after)
			f.next(t, update.NextCommand)
			f.walk(t, row.step)
			if row.twice {
				f.next(t, update.NextCommand)
				f.walk(t, update.NextSyncCandidate)
			}
			f.walk(t, update.NextAppendLanding)
			f.landed(t)
		})
	}
}

func TestForwardUpdateEqualManifest(t *testing.T) {
	f := newForwardTestFixture(t, updateLandingStepOptions{editManifest: physicalTestEqualImages})
	path := f.store.cell.path("manifest.json")
	updateLandingStepBytes(t, path, f.manifest)
	manifest := updateLandingStepStat(t, path)
	f.custody(t)
	f.take(t, update.NextCommand)
	f.walk(t, update.NextAppendCommit, update.NextRestoreSettings, update.NextPublishTicket, update.NextMoveSource, update.NextAppendLanding)
	updateLandingStepSameFile(t, path, manifest)
	f.landed(t)
}

// The commit stands beside complete event 16. Nothing hands the next holder a
// proof of health, and an orphan file of the first one keeps its bytes.
func TestForwardUpdateCommitWithoutProof(t *testing.T) {
	for _, cut := range []string{"", "proof", "event"} {
		t.Run("orphan_"+cut, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, update.NextCommand)
			f.subject = physicalTestQuiet(t, f.s)
			p := f.progressFixture(t)
			orphans := map[string][]byte{}
			if cut != "" {
				updateEventTestCut(t, f.store, f.key, 17, updateEvidenceReader{
					selection: func(_ context.Context, _ int, _ updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
						selection := f.image
						selection.Count = seen.progress.head.revision
						return selection
					},
					revision: func(context.Context) (uint64, bool) { return f.image.Revision, true },
				}, nil, cut)
				f.nextHold(t)
				f.take(t, update.NextCommand)
			}
			for _, kind := range []string{"proof", "event"} {
				raw, err := os.ReadFile(p.path(kind, 17))
				if !errors.Is(err, os.ErrNotExist) {
					updateHoldCheck(t, err)
					orphans[kind] = raw
				}
			}
			if want := map[string]int{"": 0, "proof": 1, "event": 2}[cut]; len(orphans) != want {
				t.Fatalf("the cut left %d files of event 17, want %d", len(orphans), want)
			}
			f.walk(t, update.NextAppendCommit)
			for kind, raw := range orphans {
				updateLandingStepBytes(t, p.path(kind, 17), raw)
			}
			f.events(t, 17)
			f.seen(t, 16)
		})
	}
}

func TestForwardUpdateImageJudge(t *testing.T) {
	refused := errors.New("journal refused")
	t.Run("error_at_event_17", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.judge = func(image port.Switch) (update.HandoffSelection, error) {
			selection, _ := f.committed(image)
			if len(f.images) == 1 {
				return selection, refused
			}
			return selection, nil
		}
		got, err := f.forward(t)
		if err != errUpdateProgress || got != (port.Forwarded{}) {
			t.Fatalf("forward step = %+v (%v), want the refused event", got, err)
		}
		f.events(t, 16)
		f.assertArrangement(t, 0)
	})
	t.Run("error_at_the_landing", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit, update.NextPublishTicket)
		f.judge = func(image port.Switch) (update.HandoffSelection, error) {
			selection, _ := f.committed(image)
			return selection, refused
		}
		got, err := f.forward(t)
		f.assertArrangement(t, 0)
		if err != refused || got != (port.Forwarded{}) {
			t.Fatalf("forward step = %+v (%v), want the judge's own error", got, err)
		}
		f.events(t, 17)
		f.judge = f.committed
		f.walk(t, update.NextMoveSource, update.NextAppendLanding)
		f.landed(t)
	})
	t.Run("another_revision_before_the_writing", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.judge = func(image port.Switch) (update.HandoffSelection, error) {
			selection, err := f.committed(image)
			if len(f.images) > 1 {
				selection.Revision++
			}
			return selection, err
		}
		got, err := f.forward(t)
		if err != errUpdateProgress || got != (port.Forwarded{}) || len(f.images) != 2 {
			t.Fatalf("forward step = %+v (%v) after %d judgments, want the refused event after two", got, err, len(f.images))
		}
		f.events(t, 16)
	})
	t.Run("another_source_entry", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit)
		f.subject = physicalTestQuiet(t, f.s)
		read := func() (updateTxnSelection, error) {
			return f.s.readCommandSelection(f.s.ctx, f.subject, f.preparation, f.judge)
		}
		selection, err := read()
		updateHoldCheck(t, err)
		if selection == (updateTxnSelection{}) {
			t.Fatal("the landing reads no selection from a good image")
		}
		f.image.Old.Source.Entry = "/another/entry"
		selection, err = read()
		if err != errUpdateRecoverySelection || selection != (updateTxnSelection{}) {
			t.Fatalf("selection = %+v (%v), want the refusal of another source", selection, err)
		}
	})
}

// The work ends after the copied credentials are gone and before the settings
// step is done.
func TestForwardUpdateWorkContextEnds(t *testing.T) {
	prepare := func(t *testing.T) (*forwardTestFixture, context.Context, *[]string) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.custody(t)
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit)
		f.subject = physicalTestQuiet(t, f.s)
		work, _, _, endWork, _ := updateCancellationContexts(t)
		sites := new([]string)
		withUpdateCustodyTestEffect(t, func(site string, effect func() error) error {
			*sites = append(*sites, site)
			err := effect()
			if site == "credentials-rmdir" {
				endWork()
			}
			return err
		})
		return f, work, sites
	}
	gone := func(t *testing.T, f *forwardTestFixture, work context.Context, sites []string) {
		t.Helper()
		if work.Err() == nil || len(sites) == 0 || sites[len(sites)-1] != "operation-sync" {
			t.Fatalf("the settings step ended at %v (%v), want its last sync after the end of the work", sites, work.Err())
		}
		for _, name := range []string{f.operation(updatePGConfigDir), f.operation("postgres.log"), filepath.Join(f.copyDir, "run")} {
			updateReapAbsent(t, name)
		}
	}
	t.Run("step", func(t *testing.T) {
		f, work, sites := prepare(t)
		got, err := f.step(work, port.Shortage{})
		updateHoldCheck(t, err)
		if got != (port.Forwarded{Step: update.NextRestoreSettings, Reason: "private settings", Changed: true}) {
			t.Fatalf("forward step after the end of the work = %+v, want the settled custody", got)
		}
		gone(t, f, work, *sites)
	})
	t.Run("entrance", func(t *testing.T) {
		f, work, sites := prepare(t)
		got, err := f.s.forwardCommandUpdate(work, f.subject, f.given, port.Shortage{}, f.judge)
		if !errors.Is(err, context.Canceled) || got != (port.Forwarded{}) {
			t.Fatalf("forward step = %+v (%v), want the ended work without an answer", got, err)
		}
		gone(t, f, work, *sites)
	})
}

// What the whole reserve does not cover holds the step. The handed shortage
// comes back, and nothing is released.
func TestForwardUpdateShortage(t *testing.T) {
	for _, row := range []struct {
		name    string
		reserve bool
	}{
		{"more_than_the_reserve", true},
		{"no_reserve", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, update.NextCommand)
			f.walk(t, update.NextAppendCommit)
			shortage := port.Shortage{Inodes: 1}
			if row.reserve {
				reserve, err := f.store.readUpdateReserve(t.Context(), f.key)
				updateHoldCheck(t, err)
				shortage.Bytes = reserve.record.SettlementBytes + f.block
			} else {
				updateHoldCheck(t, os.RemoveAll(f.operation("reserve")))
			}
			f.subject = physicalTestQuiet(t, f.s)
			before := updateHoldTree(t, f.store.cell)
			var roomCalls, reserveEffects int
			updateReserveTestHook(t, func(string) error {
				reserveEffects++
				return nil
			})
			room := func(context.Context, updateTxnKey, updateForwardRoomWork) (updateBudgetShortage, error) {
				roomCalls++
				return updateBudgetShortage{}, nil
			}
			f.expectRoom(t, updateForwardReadings{ticket: room, shortage: room}, shortage, port.Forwarded{
				Step: update.NextPublishTicket, Reason: "move ticket", Shortage: shortage, Held: true,
			})
			if roomCalls != 0 || reserveEffects != 0 {
				t.Fatalf("uncovered shortage made %d room questions and %d reserve effects", roomCalls, reserveEffects)
			}
			updateHoldUnchanged(t, f.store.cell, before)
			f.missing(t)
			f.events(t, 17)
		})
	}
}

func (f *forwardTestFixture) checkRoomReserve(t *testing.T, released int, working uint64) {
	t.Helper()
	seen, err := f.store.readUpdateReserve(t.Context(), f.key)
	updateHoldCheck(t, err)
	if len(seen.files) != update.ReservePieces+1-released || seen.files[updateReserveWorkingName] != working {
		t.Fatalf("reserve holds %d files with a working size of %d, want %d files and working size %d",
			len(seen.files), seen.files[updateReserveWorkingName], update.ReservePieces+1-released, working)
	}
	piece := seen.record.SettlementBytes / update.ReservePieces
	for i := 1; i <= update.ReservePieces; i++ {
		n, exists := seen.files[fmt.Sprintf("settlement-%d", i)]
		if exists != (i > released) || exists && n != piece {
			t.Fatalf("settlement piece %d = %d (exists %t), want size %d if it remains after release of %d pieces", i, n, exists, piece, released)
		}
	}
}

func TestForwardUpdateTicketRoom(t *testing.T) {
	f := newForwardTestFixture(t, updateLandingStepOptions{})
	f.take(t, update.NextCommand)
	f.walk(t, update.NextAppendCommit)
	f.subject = physicalTestQuiet(t, f.s)
	before := updateHoldTree(t, f.store.cell)
	var ticketEffects int
	restore := afterUpdateTicketTestEffect(t, func(string) error {
		ticketEffects++
		return nil
	})
	var ticketReads int
	var shortageSteps []update.NextStep
	readings := updateForwardReadings{
		ticket: func(_ context.Context, key updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
			ticketReads++
			if key != f.key || work.step != update.NextPublishTicket {
				t.Fatal("the ticket room reading did not get the held ticket step")
			}
			return updateBudgetShortage{}, errUpdateTicketRoom
		},
		shortage: func(_ context.Context, key updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
			shortageSteps = append(shortageSteps, work.step)
			if key != f.key {
				t.Fatal("the shortage reading did not get the held operation")
			}
			return updateBudgetShortage{Inodes: 2}, nil
		},
	}
	need := port.Shortage{Inodes: 2}
	f.expectRoom(t, readings, port.Shortage{}, port.Forwarded{
		Step: update.NextPublishTicket, Reason: "move ticket", Cause: errUpdateTicketRoom, Shortage: need,
	})
	if ticketEffects != 0 || ticketReads != 1 || !slices.Equal(shortageSteps, []update.NextStep{update.NextPublishTicket}) {
		t.Fatalf("short ticket attempt made %d effects, %d ticket readings, and shortage questions for %v", ticketEffects, ticketReads, shortageSteps)
	}
	f.missing(t)
	updateHoldUnchanged(t, f.store.cell, before)
	f.checkRoomReserve(t, 0, 0)
	f.subject = physicalTestQuiet(t, f.s)
	f.expectRoom(t, readings, need, port.Forwarded{Step: update.NextReleaseReserve, Reason: "settlement reserve", Changed: true})
	if ticketReads != 1 || !slices.Equal(shortageSteps, []update.NextStep{update.NextPublishTicket, update.NextPublishTicket}) || ticketEffects != 0 {
		t.Fatalf("reserve step made %d ticket readings, shortage questions for %v, and %d ticket effects across both calls", ticketReads, shortageSteps, ticketEffects)
	}
	f.missing(t)
	f.checkRoomReserve(t, 2, 0)
	restore()
	f.walk(t, update.NextPublishTicket)
	f.ticket(t)
}

func TestForwardUpdateWorkingRoomFirst(t *testing.T) {
	for _, row := range []struct {
		name          string
		returnWorking bool
		need          port.Shortage
		released      int
		held          bool
	}{
		{"enough_after_return", true, port.Shortage{}, 0, false},
		{"one_name_still_missing", true, port.Shortage{Inodes: 1}, 1, false},
		{"pieces_cannot_cover_need", true, port.Shortage{Inodes: update.ReservePieces + 1}, 0, true},
		{"space_already_available", false, port.Shortage{}, 0, false},
		{"new_need_exceeds_pieces", false, port.Shortage{Inodes: update.ReservePieces + 1}, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixtureWithWorkingReserve(t, updateLandingStepOptions{})
			reserve, err := f.store.readUpdateReserve(t.Context(), f.key)
			updateHoldCheck(t, err)
			var remaining uint64
			if row.returnWorking {
				remaining = f.block
			}
			updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, reserve.record.WorkingBytes-remaining))
			f.take(t, update.NextCommand)
			f.subject = physicalTestQuiet(t, f.s)
			f.checkRoomReserve(t, 0, remaining)
			roomReads := 0
			readings := updateForwardReadings{shortage: func(_ context.Context, key updateTxnKey, _ updateForwardRoomWork) (updateBudgetShortage, error) {
				roomReads++
				if key != f.key {
					t.Fatal("the shortage reading did not get the held operation")
				}
				if info := updateLandingStepStat(t, f.operation("reserve", updateReserveWorkingName)); info.Size() != 0 {
					t.Fatal("the shortage was remeasured before returning all working space")
				}
				return updateBudgetShortage(row.need), nil
			}}
			want := port.Forwarded{Step: update.NextReleaseReserve, Reason: "settlement reserve", Changed: row.returnWorking, Held: row.held}
			if row.held {
				want.Shortage = row.need
			}
			f.expectRoom(t, readings, port.Shortage{Bytes: f.block}, want)
			if roomReads != 1 {
				t.Fatalf("reserve step remeasured room %d times, want once", roomReads)
			}
			f.checkRoomReserve(t, row.released, 0)
			f.events(t, 16)
		})
	}
}

func TestForwardUpdateRoomBeforeSteps(t *testing.T) {
	for _, row := range []struct {
		name                         string
		after                        []update.NextStep
		step                         update.NextStep
		events, arrangement, queries int
	}{
		{"event_17", nil, update.NextAppendCommit, 16, 0, 1},
		{"settings", []update.NextStep{update.NextAppendCommit}, update.NextRestoreSettings, 17, 0, 0},
		{"landing", []update.NextStep{update.NextAppendCommit, update.NextPublishTicket}, update.NextMoveSource, 17, 0, 1},
		{"event_18", []update.NextStep{update.NextAppendCommit, update.NextPublishTicket, update.NextMoveSource}, update.NextAppendLanding, 17, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			if row.queries == 0 {
				f.custody(t)
			}
			f.take(t, update.NextCommand)
			f.walk(t, row.after...)
			f.subject = physicalTestQuiet(t, f.s)
			before := updateHoldTree(t, f.store.cell)
			need := port.Shortage{Bytes: f.block, Inodes: 3}
			var calls []update.NextStep
			readings := updateForwardReadings{shortage: func(_ context.Context, key updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
				calls = append(calls, work.step)
				if key != f.key || work.step != row.step {
					t.Fatal("the shortage reading did not get the held step")
				}
				return updateBudgetShortage(need), nil
			}}
			want := port.Forwarded{Step: row.step, Reason: forwardTestReasons[row.step]}
			if row.queries == 0 {
				want.Changed = true
			} else {
				want.Shortage = need
			}
			f.expectRoom(t, readings, port.Shortage{}, want)
			if len(calls) != row.queries {
				t.Fatalf("forward step made %d room questions, want %d", len(calls), row.queries)
			}
			if row.queries != 0 {
				updateHoldUnchanged(t, f.store.cell, before)
			} else {
				updateReapAbsent(t, f.operation(updatePGConfigDir))
			}
			f.events(t, row.events)
			f.assertArrangement(t, row.arrangement)
		})
	}
	t.Run("working_size_before_event_17", func(t *testing.T) {
		f := newForwardTestFixtureWithWorkingReserve(t, updateLandingStepOptions{})
		seen, err := f.store.readUpdateReserve(t.Context(), f.key)
		updateHoldCheck(t, err)
		working := seen.files[updateReserveWorkingName]
		if working == 0 {
			t.Fatal("the fixture already returned the working reserve")
		}
		f.take(t, update.NextCommand)
		f.subject = physicalTestQuiet(t, f.s)
		before := updateHoldTree(t, f.store.cell)
		readings := updateForwardReadings{shortage: func(context.Context, updateTxnKey, updateForwardRoomWork) (updateBudgetShortage, error) {
			t.Fatal("the room reading ran before the working space was returned")
			return updateBudgetShortage{}, nil
		}}
		f.expectRoom(t, readings, port.Shortage{}, port.Forwarded{
			Step: update.NextAppendCommit, Reason: "progress events", Shortage: port.Shortage{Bytes: working},
		})
		updateHoldUnchanged(t, f.store.cell, before)
		f.events(t, 16)
	})
}

func TestForwardUpdatePostgresRoomQuestion(t *testing.T) {
	for _, row := range []struct {
		name string
		step update.NextStep
	}{
		{"last_SQL", update.NextPersistSQL},
		{"recovery_start", update.NextRecoverCandidate},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, update.NextCommand)
			work, _, held, endWork, _ := updateCancellationContexts(t)
			endWork()
			before := updateHoldTree(t, f.store.cell)
			want := port.Shortage{Bytes: f.block, Inodes: 1}
			var got port.Shortage
			reads := 0
			err := f.s.withCommandRead(f.s.ctx, func() error {
				var err error
				got, err = f.s.readCommandForwardRoom(work, f.key, updateForwardRoomWork{step: row.step}, func(ctx context.Context, key updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
					reads++
					if ctx != held || key != f.key || work.step != row.step {
						t.Fatal("the PostgreSQL room question lost the operation context, key, or step")
					}
					return updateBudgetShortage(want), nil
				})
				return err
			})
			if err != nil || got != want || reads != 1 {
				t.Fatalf("the PostgreSQL room question returned %+v (%v) after %d reads, want %+v after one read", got, err, reads, want)
			}
			updateHoldUnchanged(t, f.store.cell, before)
		})
	}
}

func TestForwardUpdateLandingReplayRoom(t *testing.T) {
	const block, recordBlocks = 4096, (1 << 20) / 4096
	for _, row := range []struct {
		name                string
		manifest, reference update.NextVersion
		records             uint64
	}{
		{"both_standing", update.NextResult, update.NextResult, 0},
		{"manifest_equal", update.NextEqual, update.NextResult, 0},
		{"reference_due", update.NextResult, update.NextOriginal, 1},
		{"both_due", update.NextOriginal, update.NextOriginal, 2},
	} {
		work := updateForwardRoomWork{
			step: update.NextSyncCandidate, layout: update.NextSecondMove, manifest: row.manifest, reference: row.reference,
		}
		want := updateRecordBudgetUse{blocks: row.records * recordBlocks, names: row.records}
		if got := updateForwardRoomDemand(work, block, 0); got != want {
			t.Fatalf("landing demand for %s = %+v, want %+v", row.name, got, want)
		}
	}
}

func TestForwardUpdateLandingReplayRoomFacts(t *testing.T) {
	f := newForwardTestFixture(t, updateLandingStepOptions{})
	f.take(t, update.NextCommand)
	f.walk(t, update.NextAppendCommit, update.NextPublishTicket, update.NextMoveSource)
	f.next(t, update.NextCommand)
	f.subject = physicalTestQuiet(t, f.s)
	var questions []updateForwardRoomWork
	readings := updateForwardReadings{shortage: func(_ context.Context, _ updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
		questions = append(questions, work)
		return updateBudgetShortage{}, nil
	}}
	f.expectRoom(t, readings, port.Shortage{}, port.Forwarded{Step: update.NextSyncCandidate, Reason: "data placement", Changed: true})
	want := updateForwardRoomWork{step: update.NextSyncCandidate, layout: update.NextSecondMove, manifest: update.NextResult, reference: update.NextResult}
	if !slices.Equal(questions, []updateForwardRoomWork{want}) {
		t.Fatalf("landing replay room read %+v, want the observed durable layout and publications %+v", questions, want)
	}
	f.walk(t, update.NextAppendLanding)
	f.landed(t)
}

// survivor is a living server of an earlier acquisition, with its final record
// or without.
func (f *forwardTestFixture) survivor(t *testing.T, signals string, final bool) updateExitChild {
	t.Helper()
	child := keepUpdatePGDirectionChild(t, filepath.Dir(f.copyDir), signals, false)
	start := update.SQLStart{Attempt: "attempt_2222222222222222", Birth: child.birth, PID: child.pid, Started: f.target.Start.Started + 100}
	f.permit(t, start, 2)
	if final {
		evidence := updateSQLStoreFinal(t, f.target)
		evidence.Start, evidence.Reading.Backend = start, start.PID+1
		writeUpdateTicketEvidence(t, f.operation("sql-final-"+start.Attempt+".json"), evidence)
	}
	return child
}

func (f *forwardTestFixture) alive(t *testing.T, child updateExitChild, want bool) {
	t.Helper()
	if !want {
		select {
		case <-child.done:
		case <-time.After(5 * time.Second):
			t.Fatal("the step left a program alive that it had to end")
		}
		return
	}
	birth, alive, err := processIdentity(child.pid)
	updateHoldCheck(t, err)
	if !alive || birth != child.birth {
		t.Fatal("the step ended a program that is not its own")
	}
}

func TestForwardUpdateStages(t *testing.T) {
	prepare := func(t *testing.T) *forwardTestFixture {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit)
		return f
	}
	t.Run("restricted_beside_a_server", func(t *testing.T) {
		f := prepare(t)
		signals := filepath.Join(t.TempDir(), "signals")
		server := f.survivor(t, signals, false)
		worker := keepUpdatePGDirectionChild(t, filepath.Dir(f.copyDir), signals, false)
		intent := f.permitIntent(t, update.SQLStart{Attempt: updateAttemptFixtureExpected[3].attempt, Birth: worker.birth, PID: worker.pid}, 0)
		intent.Role = updateAttemptFixtureExpected[3].role
		updateHoldCheck(t, os.RemoveAll(f.operation("permits", intent.Attempt)))
		permitUpdateExitChild(t, f.store, intent, worker)
		f.expect(t, port.Forwarded{Step: update.NextEndRestricted, Reason: "permitted programs", Changed: true})
		f.alive(t, worker, false)
		f.alive(t, server, true)
	})
	t.Run("server_of_another_acquisition", func(t *testing.T) {
		f := prepare(t)
		server := f.survivor(t, filepath.Join(t.TempDir(), "signals"), true)
		f.next(t, update.NextCommand)
		f.expect(t, port.Forwarded{Step: update.NextEndPrivatePG, Reason: "permitted programs", Changed: true})
		f.alive(t, server, false)
	})
}

// Each holder proves the departure for itself: the judge of the journal is
// asked as often by the ticket step as by the settings step before it.
func TestForwardUpdateOwnDeparture(t *testing.T) {
	f := newForwardTestFixture(t, updateLandingStepOptions{})
	f.custody(t)
	f.take(t, update.NextCommand)
	f.walk(t, update.NextAppendCommit)
	var asked []int
	for _, step := range []update.NextStep{update.NextRestoreSettings, update.NextPublishTicket} {
		f.next(t, update.NextCommand)
		f.images = nil
		f.walk(t, step)
		asked = append(asked, len(f.images))
	}
	if asked[0] == 0 || asked[0] != asked[1] {
		t.Fatalf("the departures asked %v times for the selection, want one whole proof in each step", asked)
	}
	f.walk(t, update.NextMoveSource, update.NextAppendLanding)
	f.landed(t)
}

func forwardPGTestStep(t *testing.T, s *updateCommandScope, image update.HandoffSelection) (port.Forwarded, error) {
	t.Helper()
	subject := physicalTestQuiet(t, s)
	return s.forwardCommandUpdate(s.ctx, subject, forwardPGTestFacts(), port.Shortage{}, func(sw port.Switch) (update.HandoffSelection, error) {
		image.Count = sw.Count
		return image, nil
	})
}

func forwardPGTestFacts() update.NextFacts {
	return update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact, Asker: update.NextCommand,
		Entry: update.NextOriginal, Binding: update.NextOriginal}
}

func forwardPGTestUnrecorded(t *testing.T) (*updateForwardPGFixture, update.HandoffSelection) {
	t.Helper()
	f := newUpdateForwardPGFixture(t, true)
	updateHoldCheck(t, os.Remove(f.finalPath()))
	p := f.progressFixture(t)
	seen, err := p.observe(t)
	updateHoldCheck(t, err)
	image := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}.selection(update.HandoffCommitted, false, seen)
	image.Receipt, image.Current.Target.Receipt = f.selection.receipt, f.selection.receipt
	forwardTestReturnWorking(t, f.store, p.events[0].subject.key)
	return f, image
}

func TestForwardUpdatePGOneStartAfterFailedLaunch(t *testing.T) {
	f, image := forwardPGTestUnrecorded(t)
	// The process helper exits before binding a permit when its executable is absent.
	updateHoldCheck(t, os.Remove(f.store.cell.path(updateTicketFixtureProgram)))
	s := normalizeTestScope(t, f.store)
	defer s.closeCommandCandidate()
	before := updatePermitTree(t, f.permits)
	if _, err := forwardPGTestStep(t, s, image); err != errUpdateProcess {
		t.Fatalf("recovery did not reach the missing executable: %v", err)
	}
	kept := s.candidate
	if kept.process.Handle == nil || kept.start.intent.Attempt != kept.process.Attempt || kept.incarnation != (updatePGIncarnation{}) {
		t.Fatal("failed recovery did not retain its start and process handle with no incarnation")
	}
	permit := readUpdatePermit(t.Context(), s.store.scope.Root, f.permitScope(), kept.process.Attempt)
	if permit.State != updatePermitIntentOnly || permit.Intent.Role != updatePGPermitRole(true) || permit.Intent.Number != 2 {
		t.Fatal("failed recovery did not leave the numbered launch intent")
	}
	after := updatePermitTree(t, f.permits)
	if len(after) != len(before)+2 {
		t.Fatal("failed recovery did not leave exactly one additional intent")
	}
	if !updateProcessHolds(s.ctx, *s.store) {
		t.Fatal("the failed launch ended the hold")
	}
	for _, shortage := range []port.Shortage{{}, {Bytes: 1 << 60, Inodes: 3}} {
		subject := physicalTestQuiet(t, s)
		got, err := s.forwardCommandUpdate(s.ctx, subject, forwardPGTestFacts(), shortage, func(port.Switch) (update.HandoffSelection, error) {
			t.Fatal("the same holder reached departure for a second recovery start")
			return update.HandoffSelection{}, nil
		})
		if err != nil || got.Step != update.NextRecoverCandidate || got.Changed || got.Held || got.Shortage != (port.Shortage{}) {
			t.Fatalf("the same holder did not leave its recovery answer unchanged: %+v, %v", got, err)
		}
	}
	if !reflect.DeepEqual(after, updatePermitTree(t, f.permits)) {
		t.Fatal("the same holder changed the permits again")
	}
}

func TestForwardUpdatePGStartsExhausted(t *testing.T) {
	f, image := forwardPGTestUnrecorded(t)
	writeUpdatePermitBudgetFixture(t, f.permits, f.gone.lastPG.Intent, "recovery", updateRecoveryPermitLimit)
	s := normalizeTestScope(t, f.store)
	before := updatePermitTree(t, f.permits)
	got, err := forwardPGTestStep(t, s, image)
	if err != nil || got.Step != update.NextRecoverCandidate || got.Changed || !got.Held || got.Cause != errUpdateForwardStarts {
		t.Fatalf("exhausted recovery = %+v, %v, want held with the starts cause", got, err)
	}
	if !reflect.DeepEqual(before, updatePermitTree(t, f.permits)) || !updateProcessHolds(t.Context(), f.store) {
		t.Fatal("exhausted recovery changed the permits or ended the hold")
	}
}

func TestForwardUpdatePGShortage(t *testing.T) {
	for _, row := range []struct {
		name string
		step update.NextStep
	}{
		{"recover", update.NextRecoverCandidate},
		{"record", update.NextPersistSQL},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, _ := forwardPGTestUnrecorded(t)
			s := normalizeTestScope(t, f.store)
			if row.step == update.NextPersistSQL {
				child := keepUpdatePGDirectionChild(t, filepath.Dir(f.copyDir), filepath.Join(t.TempDir(), "signals"), false)
				start := update.SQLStart{Attempt: "attempt_2222222222222222", Birth: child.birth, PID: child.pid}
				f.permit(t, start, 2)
				permit := readUpdatePermit(t.Context(), f.store.scope.Root, f.permitScope(), start.Attempt)
				fd, err := unix.PidfdOpen(child.pid, 0)
				updateHoldCheck(t, err)
				s.candidate.process = updateLaunchedProcess{Handle: os.NewFile(uintptr(fd), "private-postgres"), PID: child.pid,
					Identity: child.birth, Attempt: start.Attempt}
				t.Cleanup(s.closeCommandCandidate)
				s.store.hold.mu.Lock()
				s.store.hold.privatePGPermission = permit.PermissionDigest
				s.store.hold.mu.Unlock()
			}
			before := updatePermitTree(t, f.permits)
			short := port.Shortage{Bytes: 1 << 60, Inodes: 3}
			subject := physicalTestQuiet(t, s)
			got, err := s.forwardCommandUpdate(s.ctx, subject, forwardPGTestFacts(), short, func(port.Switch) (update.HandoffSelection, error) {
				t.Fatal("uncovered PostgreSQL step entered a write before releasing room")
				return update.HandoffSelection{}, nil
			})
			if err != nil || got.Step != row.step || got.Changed || !got.Held || got.Shortage != short {
				t.Fatalf("uncovered PostgreSQL step = %+v, %v, want a held shortage of %+v", got, err, short)
			}
			// Without a carried shortage the step asks for its room itself, and
			// the answer stops it at the same place.
			questions := 0
			err = s.withCommandRead(s.ctx, func() error {
				var err error
				got, err = s.finishCommandForward(s.ctx, subject, forwardPGTestFacts(), port.Shortage{}, func(port.Switch) (update.HandoffSelection, error) {
					t.Fatal("PostgreSQL step without room entered a write")
					return update.HandoffSelection{}, nil
				}, updateForwardReadings{census: processCensusProc{}, shortage: func(_ context.Context, _ updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
					questions++
					if work.step != row.step {
						t.Fatalf("the room question names step %d, want %d", work.step, row.step)
					}
					return updateBudgetShortage(short), nil
				}})
				return err
			})
			if err != nil || questions != 1 || got.Step != row.step || got.Changed || got.Held || got.Shortage != short {
				t.Fatalf("PostgreSQL step without room = %+v, %v after %d questions, want the shortage %+v after one", got, err, questions, short)
			}
			if !reflect.DeepEqual(before, updatePermitTree(t, f.permits)) || s.recoveryStarted {
				t.Fatal("uncovered PostgreSQL step used a recovery allowance or changed the permits")
			}
		})
	}
}

func forwardPGTestNativeScope(t *testing.T, f *updateForwardPGNativeFixture) (*updateCommandScope, update.HandoffSelection) {
	t.Helper()
	s := &updateCommandScope{store: &f.store, ctx: f.ctx}
	t.Cleanup(s.closeCommandCandidate)
	forwardTestReturnWorking(t, f.store, f.key())
	journal := updateEventTestReadHandoff(t, f.store.cell)
	return s, update.HandoffSelection{Current: journal.Current, Previous: journal.Previous, Old: journal.Old,
		Meaning: journal.Meaning, Revision: journal.Current.Revision, Receipt: journal.Current.Target.Receipt}
}

func forwardPGTestRequireStep(t *testing.T, s *updateCommandScope, image update.HandoffSelection, want update.NextStep) {
	t.Helper()
	got, err := forwardPGTestStep(t, s, image)
	if err != nil || got.Step != want || !got.Changed || got.Held {
		t.Fatalf("PostgreSQL forward step = %+v, %v, want changed step %d", got, err, want)
	}
}

func forwardPGTestNativeStart(t *testing.T, f *updateForwardPGNativeFixture, s *updateCommandScope, image update.HandoffSelection) updateForwardPGNativeLaunch {
	t.Helper()
	got, err := forwardPGTestStep(t, s, image)
	kept := s.candidate
	if kept.process.Handle != nil {
		// The fixture owns a separate handle for failure cleanup.
		cleanup := kept.process
		fd, dupErr := unix.FcntlInt(cleanup.Handle.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		updateHoldCheck(t, dupErr)
		cleanup.Handle = os.NewFile(uintptr(fd), "private-postgres-cleanup")
		f.register(cleanup)
	}
	if err != nil || got.Step != update.NextRecoverCandidate || !got.Changed || got.Held {
		t.Fatalf("native recovery = %+v, %v, want a changed recovery step", got, err)
	}
	return updateForwardPGNativeLaunch{kept.start, kept.process, kept.incarnation}
}

func TestForwardUpdatePGNativeRecordAndDepart(t *testing.T) {
	f := newUpdateForwardPGNativeFixture(t)
	f.reacquire(t)
	f.depart(t, nil, updatePGStopClean, true)
	s, image := forwardPGTestNativeScope(t, f)
	last := forwardPGTestNativeStart(t, f, s, image)
	forwardPGTestRequireStep(t, s, image, update.NextPersistSQL)
	f.requireFinal(t, last)
	forwardPGTestRequireStep(t, s, image, update.NextEndPrivatePG)
	if _, alive, err := processIdentity(last.process.PID); err != nil || alive {
		t.Fatal("the launching holder did not end its own private server")
	}
	forwardPGTestRequireStep(t, s, image, update.NextRestoreSettings)
	updateReapAbsent(t, f.profileDir)
}

func TestForwardUpdatePGNativeOneStart(t *testing.T) {
	f := newUpdateForwardPGNativeFixture(t)
	f.reacquire(t)
	f.depart(t, nil, updatePGStopClean, true)
	s, image := forwardPGTestNativeScope(t, f)
	last := forwardPGTestNativeStart(t, f, s, image)
	f.kill(t, last)
	permits := filepath.Join(f.progress.dir, "permits")
	before := updatePermitTree(t, permits)
	got, err := forwardPGTestStep(t, s, image)
	if err != nil || got.Step != update.NextRecoverCandidate || got.Changed || got.Held {
		t.Fatalf("same holder after recovery died = %+v, %v, want unchanged recovery", got, err)
	}
	if !reflect.DeepEqual(before, updatePermitTree(t, permits)) {
		t.Fatal("the same holder used another recovery permit")
	}
	s.closeCommandCandidate()
	f.reacquire(t)
	s, image = forwardPGTestNativeScope(t, f)
	next := forwardPGTestNativeStart(t, f, s, image)
	if next.process.Attempt == last.process.Attempt || !update.ValidAttemptIdentifier(next.process.Attempt) {
		t.Fatal("a new holder did not get a fresh private recovery attempt")
	}
}

func TestForwardUpdateTarget(t *testing.T) {
	t.Run("without", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.takeWithoutTarget(t, update.NextCommand)
		f.unchanged(t, update.NextUnfinished, "candidate data")
		f.events(t, 16)
	})
	t.Run("found_ticket_and_other_lines", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit, update.NextPublishTicket)
		ticket := f.ticket(t)
		f.use.PostgreSQL, f.use.Server, f.use.Worker = "postgres (PostgreSQL) 16.11", "witself-server v3", "witself-worker v3"
		f.next(t, update.NextCommand)
		f.walk(t, update.NextMoveSource, update.NextAppendLanding)
		if f.ticket(t) != ticket {
			t.Fatal("other lines changed a found ticket")
		}
		f.landed(t)
	})
}

// The names of a command that lag behind stop nothing before event 18.
func TestForwardUpdateAskers(t *testing.T) {
	for _, askers := range [][2]update.NextAsker{{update.NextCommand, update.NextHost}, {update.NextHost, update.NextCommand}} {
		t.Run(string(askers[0])+"_then_"+string(askers[1]), func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, askers[0])
			f.walk(t, update.NextAppendCommit, update.NextPublishTicket)
			f.next(t, askers[1])
			f.walk(t, update.NextMoveSource, update.NextAppendLanding)
			f.landed(t)
			f.next(t, update.NextCommand)
			f.unchanged(t, update.NextWriteEntry, "service entry")
			f.next(t, update.NextHost)
			f.unchanged(t, update.NextDisposeReserve, "settlement reserve")
		})
	}
}

func TestForwardUpdateReadsFiveGivenFacts(t *testing.T) {
	given := []string{"Selection", "Admission", "Entry", "Binding", "Asker"}
	f := newForwardTestFixture(t, updateLandingStepOptions{})
	f.take(t, update.NextCommand)
	f.subject = physicalTestQuiet(t, f.s)
	physical, err := physicalTestObserve(t, f.s, f.subject, f.given.Selection, port.Shortage{}, processCensusProc{})
	updateHoldCheck(t, err)
	right, disk := f.given, reflect.ValueOf(physical.Facts)
	for _, name := range given[:4] {
		t.Run("without_"+name, func(t *testing.T) {
			f.given = right
			reflect.ValueOf(&f.given).Elem().FieldByName(name).SetZero()
			got, err := f.forward(t)
			updateHoldCheck(t, err)
			if got.Step != update.NextUnfinished || got.Changed {
				t.Fatalf("forward step without %s = %+v, want unfinished", name, got)
			}
			f.events(t, 16)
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
	f.walk(t, update.NextAppendCommit, update.NextPublishTicket, update.NextMoveSource, update.NextAppendLanding)
	f.landed(t)
	f.unchanged(t, update.NextWriteEntry, "service entry")
	f.given.Asker = ""
	f.unchanged(t, update.NextUnfinished, "recovery carrier")
}

func TestForwardUpdateHolds(t *testing.T) {
	for _, row := range []struct {
		name   string
		ticket bool
		change func(*testing.T, *forwardTestFixture)
		step   update.NextStep
		reason update.NextReason
	}{
		{"selected_database_lost", false, func(t *testing.T, f *forwardTestFixture) {
			updateHoldCheck(t, os.RemoveAll(f.candidate()))
		}, update.NextHold, "data placement"},
		{"fourth_arrangement", true, func(t *testing.T, f *forwardTestFixture) {
			updateHoldCheck(t, os.MkdirAll(f.retained(), 0o700))
		}, update.NextHold, "data placement"},
		{"other_selection", false, func(_ *testing.T, f *forwardTestFixture) {
			f.given.Selection = update.NextOtherSelection
		}, update.NextHold, "handoff selection"},
		{"departure_unproved", false, func(t *testing.T, f *forwardTestFixture) {
			census := newUpdateAttemptCensus(t)
			attemptProcessLateSurvivor(census, filepath.Dir(f.copyDir))
			f.census = census
		}, update.NextUnfinished, "permitted programs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			f.take(t, update.NextCommand)
			f.walk(t, update.NextAppendCommit)
			if row.ticket {
				f.walk(t, update.NextPublishTicket)
			}
			row.change(t, f)
			f.unchanged(t, row.step, row.reason)
			f.events(t, 17)
		})
	}
	t.Run("old_database_changed_after_the_ticket", func(t *testing.T) {
		f := newForwardTestFixture(t, updateLandingStepOptions{})
		f.take(t, update.NextCommand)
		f.walk(t, update.NextAppendCommit, update.NextPublishTicket)
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.source(), "base", "100"), []byte("the old release wrote again"), 0o600))
		f.walk(t, update.NextMoveSource, update.NextAppendLanding)
		f.landed(t)
	})
}

// A failed effect ends the hold, and then nothing in this scope goes on.
func TestForwardUpdateFailedEffect(t *testing.T) {
	failed := errors.New("no space left")
	for _, row := range []struct {
		name string
		fail func(*testing.T)
		step update.NextStep
		own  error
	}{
		{"settings", func(t *testing.T) {
			withUpdateCustodyTestEffect(t, func(site string, effect func() error) error {
				if site == "settings" {
					return failed
				}
				return effect()
			})
		}, update.NextRestoreSettings, errUpdateCustody},
		{"record-rename", func(t *testing.T) {
			prior := updateTicketEffect
			t.Cleanup(func() { updateTicketEffect = prior })
			updateTicketEffect = func(site string, effect func() error) error {
				if site == "record-rename" {
					return failed
				}
				return prior(site, effect)
			}
		}, update.NextPublishTicket, errUpdateTicketUnreadable},
	} {
		prepare := func(t *testing.T) *forwardTestFixture {
			f := newForwardTestFixture(t, updateLandingStepOptions{})
			if row.step == update.NextRestoreSettings {
				f.custody(t)
			}
			f.take(t, update.NextCommand)
			f.walk(t, update.NextAppendCommit)
			f.subject = physicalTestQuiet(t, f.s)
			row.fail(t)
			return f
		}
		t.Run(row.name+"/entrance", func(t *testing.T) {
			f := prepare(t)
			call := func() (port.Forwarded, error) {
				return f.s.forwardCommandUpdate(f.s.ctx, f.subject, f.given, port.Shortage{}, f.judge)
			}
			got, err := call()
			if err != errUpdateStoreScope || got != (port.Forwarded{}) {
				t.Fatalf("forward step = %+v (%v), want the ended hold", got, err)
			}
			before := updateHoldTree(t, f.store.cell)
			got, err = call()
			if err != errUpdateCommandUnavailable || got != (port.Forwarded{}) {
				t.Fatalf("second forward step = %+v (%v), want the closed scope", got, err)
			}
			updateHoldUnchanged(t, f.store.cell, before)
			f.missing(t)
		})
		t.Run(row.name+"/step", func(t *testing.T) {
			f := prepare(t)
			got, err := f.step(f.s.ctx, port.Shortage{})
			if err != row.own || got != (port.Forwarded{}) {
				t.Fatalf("forward step = %+v (%v), want %v", got, err, row.own)
			}
		})
	}
}
