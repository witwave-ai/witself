//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// updateStatusFixture plays the second half: it is the judge and the revision.
type updateStatusFixture struct {
	updateEvidenceFixture
	t        *testing.T
	removal  updateTerminalRemoval
	progress updateProgressObservation // The last one that the fixture itself could read.

	meaning      update.HandoffMeaning
	unread       *string        // The name of the unreadable record, possibly empty.
	absent       bool           // No image in the trust records.
	during       func(call int) // Another process at work while judge runs.
	revise       func(call int, now uint64) (uint64, bool)
	calls, asked int
	shown        port.Switch
	now          uint64

	before map[string]updateHoldTreeEntry
	quiet  func()
}

func newUpdateStatusFixture(t *testing.T, prestaged, bound bool, count int) *updateStatusFixture {
	t.Helper()
	f := &updateStatusFixture{updateEvidenceFixture: openUpdateEvidenceFixture(t, prestaged, bound), t: t, meaning: update.HandoffOld}
	updateHoldCheck(t, os.Mkdir(f.cell.path("pg"), 0o700))
	f.write("pg/PG_VERSION", "16\n")
	f.reach(count)
	return f
}

func (f *updateStatusFixture) write(name, data string) {
	f.t.Helper()
	path := f.cell.path(filepath.FromSlash(name))
	updateHoldCheck(f.t, os.MkdirAll(filepath.Dir(path), 0o700))
	updateHoldCheck(f.t, os.WriteFile(path, []byte(data), 0o600))
}

func (f *updateStatusFixture) remove(name string) {
	f.t.Helper()
	path := f.cell.path(filepath.FromSlash(name))
	_, err := os.Lstat(path)
	updateHoldCheck(f.t, err)
	updateHoldCheck(f.t, os.RemoveAll(path))
}

func (f *updateStatusFixture) folder() string { return "journal/updates/" + f.preparation.OperationID }

func (f *updateStatusFixture) reach(count int) {
	f.t.Helper()
	for number := len(updateLogObserve(f.t, f.cell).lines) + 1; number <= count; number++ {
		if number == updateTxnEventLimit {
			f.landReference(f.t, f.landedBinding(f.t))
		}
		f.appendEvent(f.t, number)
	}
	var err error
	f.progress, err = f.observe(f.t)
	updateHoldCheck(f.t, err)
}

// settle walks the real writer to one of its steps.
func (f *updateStatusFixture) settle(direction string, until updateTerminalStep) {
	f.t.Helper()
	for step := updateTerminalStep(0); step != until; {
		var err error
		step, err = f.advanceUpdateTerminal(f.t.Context(), f.preparation, f.events[0].subject,
			updateSettled{operationID: f.preparation.OperationID}, direction, &f.removal)
		updateHoldCheck(f.t, err)
	}
}

// closing is the line that belongs to the terminal record, or to another time.
func (f *updateStatusFixture) closing(shift time.Duration) string {
	f.t.Helper()
	var record updateTerminalRecord
	_, err := readUpdateProgressRecord(f.t.Context(), filepath.Join(f.dir, "terminal.json"), &record)
	updateHoldCheck(f.t, err)
	return updateTerminalLine(record.At.Add(shift))
}

func (f *updateStatusFixture) appendLog(text string) {
	f.t.Helper()
	repairSeed(f.t, f.cell, updateLogContents(f.t, f.cell.path(repairLog))+text)
}

func (f *updateStatusFixture) fence(shift time.Duration) {
	f.t.Helper()
	fence := f.preparation.Fence
	fence.Since = fence.Since.Add(shift)
	f.write("journal/maintenance.json", string(updateMaintenanceBytes(fence)))
}

// reinstalled gives the cell another owner evidence, as ordinary work may.
func (f *updateStatusFixture) reinstalled() {
	f.t.Helper()
	var manifest Manifest
	updateHoldCheck(f.t, json.Unmarshal(readUpdateEvidenceTestFile(f.t, f.cell.path("manifest.json")), &manifest))
	manifest.CreatedAt = manifest.CreatedAt.Add(time.Hour)
	f.write("manifest.json", string(updateEvidenceTestJSON(f.t, manifest)))
}

// firstMove leaves the folders between the two renames of the landing.
func (f *updateStatusFixture) firstMove() {
	f.t.Helper()
	f.remove("pg")
	f.write(f.folder()+"/source/pg/PG_VERSION", "16\n")
	f.write(f.folder()+"/copy/pg/PG_VERSION", "16\n")
	mark := markFixture{f.t, f.cell, &Manifest{InstallationID: f.scope.InstallationID}}
	mark.moveTicket(func(ticket *update.MoveTicket) {
		ticket.OperationID, ticket.Generation = f.preparation.OperationID, f.preparation.Fence.Generation
	})
	updateHoldCheck(f.t, os.Rename(mark.path(markOperationDir+"/move.json"), filepath.Join(f.dir, "move.json")))
	mark.remove(markOperationDir)
}

// work is another process between two steps of the reading. Its own syncs and
// changes are not the reading's.
func (f *updateStatusFixture) work(action func()) {
	f.t.Helper()
	asked := f.progress
	f.quiet()
	action()
	f.progress = asked
	f.before, f.quiet = updateHoldTree(f.t, f.cell), updateReferenceReadEffects(f.t)
}

func (f *updateStatusFixture) judge(_ context.Context, shown port.Switch) (update.HandoffSelection, *string) {
	f.calls++
	f.shown = shown
	if seen, err := f.observe(f.t); err == nil {
		f.progress = seen
	}
	selection := f.selection(f.meaning, false, f.progress)
	f.now = selection.Revision
	if f.during != nil {
		f.work(func() { f.during(f.calls) })
	}
	if f.absent {
		selection = update.HandoffSelection{}
	}
	// An answer beside a failed read is not to be used, so it stays a whole one.
	return selection, f.unread
}

func (f *updateStatusFixture) revision(context.Context) (uint64, bool) {
	f.asked++
	if f.revise != nil {
		return f.revise(f.asked, f.now)
	}
	return f.now, true
}

func (f *updateStatusFixture) look(t *testing.T) update.StatusReading {
	t.Helper()
	f.calls, f.asked, f.shown = 0, 0, port.Switch{}
	f.before, f.quiet = updateHoldTree(t, f.cell), updateReferenceReadEffects(t)
	seen, err := f.cell.ReadUpdateStatus(t.Context(), f.judge, f.revision)
	f.quiet()
	updateHoldCheck(t, err)
	updateHoldUnchanged(t, f.cell, f.before)
	return seen
}

type updateStatusWant struct {
	phase  update.StatusPhase
	closed bool
	record string // "@" stands for the folder of the operation.
	known  string // What the reading must still say: nothing, the "id", or "all" of step f.
	calls  int
	server bool
}

func (f *updateStatusFixture) expect(t *testing.T, want updateStatusWant) {
	t.Helper()
	seen := f.look(t)
	record := strings.Replace(want.record, "@", f.folder(), 1)
	if seen.Phase != want.phase || seen.Closed != want.closed || seen.Record != record || seen.Server != want.server {
		t.Errorf("status = phase %d, closed %t, record %q, server %t; want %d, %t, %q, %t",
			seen.Phase, seen.Closed, seen.Record, seen.Server, want.phase, want.closed, record, want.server)
	}
	known := update.StatusReading{Phase: seen.Phase, Closed: seen.Closed, Record: seen.Record, Server: seen.Server}
	if want.known != "" {
		known.Operation.ID = f.preparation.OperationID
	}
	if want.known == "all" {
		known.Installation, known.Operation.Generation = "store-installation", f.preparation.Initial.Counter
		known.Installed, known.Release = "v1", "v2"
		known.Source, known.Target = "stable-1-bbbbbbbbbbbbbbbb", "stable-2-aaaaaaaaaaaaaaaa"
		known.Member = update.HostMember{Path: "bin/host", Role: "service_host", Size: 3, Digest: strings.Repeat("e", 64)}
	}
	if seen != known {
		t.Errorf("status names operation %q (%d), releases %q and %q, generations %q and %q; want %q of this fixture",
			seen.Operation.ID, seen.Operation.Generation, seen.Installed, seen.Release, seen.Source, seen.Target, want.known)
	}
	if f.calls != want.calls {
		t.Errorf("judge was asked %d times, want %d", f.calls, want.calls)
	}
	if f.calls != 0 {
		f.expectSwitch(t)
	}
}

// The switch handed to judge is the one that a command gets under its hold.
func (f *updateStatusFixture) expectSwitch(t *testing.T) {
	t.Helper()
	p, prep := f.plan, f.preparation
	want := port.Switch{
		Subject: port.Subject{ID: prep.OperationID, Generation: prep.Initial.Counter},
		Before:  string(readUpdateEvidenceTestFile(t, filepath.Join(f.dir, updateOldJournalName))),
		Source:  p.SourceGeneration, Target: prep.Generation, Member: p.TargetMember,
		Document: p.TargetAnchor.Document, Installed: p.TargetAnchor.Installed,
		Limit: p.RevisionLimit, Count: f.progress.progress.head.revision,
	}
	for _, name := range []string{updateProgressName("event", 17), updateProgressName("proof", 17), "terminal.json", "abort.json", "dispose.json", "disposed.json"} {
		if _, err := os.Lstat(filepath.Join(f.dir, name)); err == nil {
			want.Later = true
		}
	}
	if want.Count >= 16 {
		want.Binding = f.referenceBinding(f.progress.progress.entries[15])
	}
	if f.shown != want {
		t.Error("judge was asked about another switch than the one of the preparation and the progress")
	}
}

func TestReadUpdateStatusWithoutUpdate(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	torn := journalUpdateTestOpen(journalUpdateTestID)
	damaged := journalUpdateTestLine("nonsense", "operation", "started", "")
	for _, row := range []struct {
		name    string
		prepare func(*testing.T) *Cell
		want    update.StatusReading
	}{
		{"no_folder", func(t *testing.T) *Cell { return updateHoldCell(t) }, update.StatusReading{Phase: update.StatusNone}},
		{"empty_cell", func(t *testing.T) *Cell { return updateHoldCell(t, ".") }, update.StatusReading{Phase: update.StatusNone}},
		{"cell_without_pg", func(t *testing.T) *Cell { return newUpdateStoreFixture(t).cell }, update.StatusReading{Phase: update.StatusNone}},
		{"prepared_without_line", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), updateStorePreparationFixture(t, &s)))
			return s.cell
		}, update.StatusReading{Phase: update.StatusNone}},
		{"torn_opening_line", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, torn[:len(torn)-1])
			return s.cell
		}, update.StatusReading{Phase: update.StatusNone}},
		{"fence_alone", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			markFixture{t, s.cell, nil}.fence(journalUpdateTestID)
			return s.cell
		}, update.StatusReading{Phase: update.StatusUnclear}},
		{"damaged_log_alone", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, damaged)
			return s.cell
		}, update.StatusReading{Phase: update.StatusNone}},
		{"damaged_log_and_fence", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, damaged)
			markFixture{t, s.cell, nil}.fence(journalUpdateTestID)
			return s.cell
		}, update.StatusReading{Record: "journal/operations.jsonl"}},
		{"damaged_log_and_folder", func(t *testing.T) *Cell {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, damaged)
			updateHoldCheck(t, os.Mkdir(s.cell.path("journal", "updates"), 0o700))
			return s.cell
		}, update.StatusReading{Record: "journal/operations.jsonl"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := row.prepare(t)
			before, quiet := updateHoldTree(t, cell), updateReferenceReadEffects(t)
			seen, err := cell.ReadUpdateStatus(t.Context(), func(context.Context, port.Switch) (update.HandoffSelection, *string) {
				t.Error("judge was asked without an update")
				return update.HandoffSelection{}, nil
			}, func(context.Context) (uint64, bool) {
				t.Error("the journal was read without an update")
				return 0, true
			})
			quiet()
			updateHoldCheck(t, err)
			updateHoldUnchanged(t, cell, before)
			if seen != row.want {
				t.Errorf("status = phase %d, record %q, operation %q; want phase %d, record %q",
					seen.Phase, seen.Record, seen.Operation.ID, row.want.Phase, row.want.Record)
			}
		})
	}
}

// One fixture walks through all eighteen lines.
func TestReadUpdateStatusOpenWay(t *testing.T) {
	type image struct {
		name        string
		meaning     update.HandoffMeaning
		first, last int
		want        update.StatusPhase
	}
	switched := []image{
		{"activating", update.HandoffActivating, 16, 16, update.StatusHeld},
		{"faulted", update.HandoffFaulted, 16, 16, update.StatusDiscarded},
		{"committed", update.HandoffCommitted, 16, 18, update.StatusCommitted},
	}
	for _, row := range []struct {
		name      string
		prestaged bool
		images    []image
	}{
		{"new_target", false, append([]image{
			{"old", update.HandoffOld, 1, 9, update.StatusStopped},
			{"own_staged", update.HandoffOwnStaged, 9, 16, update.StatusStopped},
		}, switched...)},
		{"staged_target", true, append([]image{
			{"pre_staged", update.HandoffPreStaged, 1, 16, update.StatusStopped},
		}, switched...)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateStatusFixture(t, row.prestaged, false, 0)
			for count := 1; count <= updateTxnEventLimit; count++ {
				f.reach(count)
				for _, image := range row.images {
					if count < image.first || count > image.last {
						continue
					}
					t.Run(fmt.Sprintf("%02d/%s", count, image.name), func(t *testing.T) {
						f.meaning = image.meaning
						f.expect(t, updateStatusWant{phase: image.want, known: "all", calls: 1})
						if f.asked != 1 || f.shown.Count != uint64(count) {
							t.Errorf("the journal was read %d more times beside %d lines", f.asked, f.shown.Count)
						}
					})
				}
			}
		})
	}
}

// The first column names the rows of the cut book. Rows 49a, 49b and 49e, 49f
// concern the data and the processes: this reading opens no database, so there
// it gives the answer of the journal and does not say that the data is well.
func TestReadUpdateStatusCutRows(t *testing.T) {
	const (
		old, staged, held  = update.HandoffOld, update.HandoffOwnStaged, update.HandoffActivating
		faulted, committed = update.HandoffFaulted, update.HandoffCommitted
		abort, commit      = updateTerminalAborted, updateTerminalCommitted
		fenceRecord        = "journal/maintenance.json"
		logRecord          = "journal/operations.jsonl"
	)
	type fixture = *updateStatusFixture
	unread := func(record, known string) updateStatusWant {
		return updateStatusWant{record: record, known: known}
	}
	unreadClosed := func(record string) updateStatusWant { // The line closes it, whatever is lost behind it.
		return updateStatusWant{record: record, known: "all", closed: true}
	}
	answer := func(phase update.StatusPhase, closed bool) updateStatusWant {
		return updateStatusWant{phase: phase, closed: closed, known: "all", calls: 1}
	}
	unseen := func(phase update.StatusPhase) updateStatusWant { // Before the records of the operation.
		return updateStatusWant{phase: phase, known: "id"}
	}
	record := func(direction string) func(fixture) {
		return func(f fixture) { f.settle(direction, updateTerminalWritten) }
	}
	unfenced := func(direction string) func(fixture) {
		return func(f fixture) { f.settle(direction, updateTerminalFenceRemoved) }
	}
	closed := func(direction string) func(fixture) {
		return func(f fixture) { f.settle(direction, updateTerminalClosed) }
	}
	cut := func(direction string, length func(int) int) func(fixture) {
		return func(f fixture) {
			f.settle(direction, updateTerminalFenceRemoved)
			line := f.closing(0)
			f.appendLog(line[:length(len(line))])
		}
	}
	first, middle, last := func(int) int { return 1 }, func(n int) int { return n / 2 }, func(n int) int { return n - 1 }
	then := func(steps ...func(fixture)) func(fixture) {
		return func(f fixture) {
			for _, step := range steps {
				step(f)
			}
		}
	}
	remove := func(name string) func(fixture) {
		return func(f fixture) { f.remove(strings.Replace(name, "@", f.folder(), 1)) }
	}
	write := func(name, data string) func(fixture) {
		return func(f fixture) { f.write(strings.Replace(name, "@", f.folder(), 1), data) }
	}
	appendLog := func(text string) func(fixture) { return func(f fixture) { f.appendLog(text) } }
	progressLine := func(f fixture) string { return progressTestLine(f.events[f.progress.progress.head.revision]) }
	start := journalUpdateTestLine("start", "operation", "started", "")
	opener := journalUpdateTestOpen("update_zzzzzzzzzzzzzzzz")

	for _, row := range []struct {
		cuts, name string
		count      int
		meaning    update.HandoffMeaning
		arrange    func(fixture)
		want       updateStatusWant
	}{
		// Rows 00 to 05 without any update stand in TestReadUpdateStatusWithoutUpdate.
		{"00 to 05", "torn_opener_behind_closed", 3, old, then(closed(abort), appendLog(opener[:len(opener)-1])), answer(update.StatusStopped, true)},

		{"05a, 06", "no_fence_yet", 0, old, nil, unread(fenceRecord, "all")},
		{"48", "fence_lost_at_1", 1, old, remove(fenceRecord), unread(fenceRecord, "all")},
		{"48", "fence_lost_at_16", 16, held, remove(fenceRecord), unread(fenceRecord, "all")},
		{"48a", "fence_damaged", 3, old, write(fenceRecord, "{"), unread(fenceRecord, "id")},
		{"48a", "fence_of_another_time", 3, old, func(f fixture) { f.fence(time.Second) }, unread(fenceRecord, "all")},
		{"48b", "fence_back_at_1", 1, old, then(remove(fenceRecord), func(f fixture) { f.fence(0) }), answer(update.StatusStopped, false)},
		{"48b", "fence_back_at_16", 16, held, then(remove(fenceRecord), func(f fixture) { f.fence(0) }), answer(update.StatusHeld, false)},

		// Rows 08 to 24c stand line by line in TestReadUpdateStatusOpenWay.
		{"07", "no_line_yet", 0, old, func(f fixture) { f.fence(0) }, answer(update.StatusStopped, false)},
		{"24", "switched", 16, held, nil, answer(update.StatusHeld, false)},
		{"24", "discard_recorded", 16, held, write("@/abort.json", "1"), answer(update.StatusUnclear, false)},
		{"24", "disposal_recorded", 16, held, write("@/dispose.json", "1"), answer(update.StatusUnclear, false)},
		{"24", "disposal_done", 16, held, write("@/disposed.json", "1"), answer(update.StatusUnclear, false)},
		{"24", "later_proof", 16, held, func(f fixture) {
			f.seedProof(f.t, f.events[16], progressLine(f), false, progressTestProof(f.events[16]))
		}, answer(update.StatusUnclear, false)},
		{"25, 25a", "discarded", 16, faulted, nil, answer(update.StatusDiscarded, false)},

		{"26a", "event_17_proposed", 16, committed, func(f fixture) { f.seed(f.t, f.events[16], progressLine(f), true) }, answer(update.StatusCommitted, false)},
		{"30", "between_the_two_moves", 17, committed, fixture.firstMove, answer(update.StatusCommitted, false)},
		{"30", "move_ticket_unreadable", 17, committed, then(fixture.firstMove, func(f fixture) {
			updateHoldCheck(f.t, os.Chmod(filepath.Join(f.dir, "move.json"), 0o644))
		}), unread("", "id")},
		{"36 to 36c", "committed_record", 18, committed, record(commit), answer(update.StatusCommitted, false)},
		{"37 to 37b", "committed_unfenced", 18, committed, unfenced(commit), answer(update.StatusCommitted, false)},
		{"38, 38a", "committed_closed", 18, committed, closed(commit), answer(update.StatusCommitted, true)},
		{"38b", "committed_end_lost", 18, committed, then(closed(commit), func(f fixture) {
			log := updateLogContents(f.t, f.cell.path(repairLog))
			repairSeed(f.t, f.cell, strings.TrimSuffix(log, f.closing(0)))
		}), answer(update.StatusCommitted, false)},
		{"38c", "version_file_gone", 18, committed, then(closed(commit), remove("pg/PG_VERSION")), unseen(update.StatusRemoval)},
		{"38c", "entry_still_there", 18, committed, then(closed(commit), remove("pg/PG_VERSION"), write(updateMarkEntry, "1")), unseen(update.StatusUnclear)},
		{"38d", "data_gone", 18, committed, then(closed(commit), remove("pg")), unseen(update.StatusRemoval)},
		// The removal deletes journal/ before the manifest. With it goes the name of the update.
		{"38e", "journal_gone", 18, committed, then(closed(commit), remove("pg"), remove("journal")), updateStatusWant{phase: update.StatusNone}},
		{"38f", "manifest_gone", 18, committed, then(closed(commit), remove("pg"), remove("journal"), remove("manifest.json")), updateStatusWant{phase: update.StatusNone}},

		{"39 to 43a", "abort_recorded", 3, old, write("@/abort.json", "1"), answer(update.StatusStopped, false)},
		{"44 to 44c", "aborted_record", 3, old, record(abort), answer(update.StatusStopped, false)},
		{"44 to 44c", "discarded_record", 16, faulted, record(abort), answer(update.StatusDiscarded, false)},
		{"45 to 45b", "aborted_unfenced", 3, old, unfenced(abort), answer(update.StatusStopped, false)},
		{"45 to 45b", "discarded_unfenced", 16, faulted, unfenced(abort), answer(update.StatusDiscarded, false)},
		{"46, 46a", "aborted_closed", 3, old, closed(abort), answer(update.StatusStopped, true)},
		{"46, 46a", "aborted_staged_closed", 16, staged, closed(abort), answer(update.StatusStopped, true)},
		{"46, 46a", "discarded_closed", 16, faulted, closed(abort), answer(update.StatusDiscarded, true)},

		{"47, 47a", "torn_progress_line", 3, old, func(f fixture) {
			f.seed(f.t, f.events[3], progressLine(f), true)
			line := progressLine(f)
			f.appendLog(line[:len(line)-1])
		}, answer(update.StatusStopped, false)},
		{"47", "foreign_end", 3, old, appendLog(updateTerminalLine(time.Unix(1, 0).UTC())[:40]), unread("@", "all")},
		{"47c", "committed_cut_first", 18, committed, cut(commit, first), answer(update.StatusCommitted, false)},
		{"47c", "committed_cut_middle", 18, committed, cut(commit, middle), answer(update.StatusCommitted, false)},
		{"47c", "committed_cut_last", 18, committed, cut(commit, last), answer(update.StatusCommitted, false)},
		{"47c", "aborted_cut_first", 3, old, cut(abort, first), answer(update.StatusStopped, false)},
		{"47c", "aborted_cut_middle", 3, old, cut(abort, middle), answer(update.StatusStopped, false)},
		{"47c", "aborted_cut_last", 3, old, cut(abort, last), answer(update.StatusStopped, false)},
		{"47c", "discarded_cut_first", 16, faulted, cut(abort, first), answer(update.StatusDiscarded, false)},
		{"47c", "discarded_cut_middle", 16, faulted, cut(abort, middle), answer(update.StatusDiscarded, false)},
		{"47c", "discarded_cut_last", 16, faulted, cut(abort, last), answer(update.StatusDiscarded, false)},
		{"47c", "foreign_end_beside_record", 3, old, then(unfenced(abort), func(f fixture) {
			line := f.closing(time.Hour)
			f.appendLog(line[:len(line)-1])
		}), unread(logRecord, "all")},
		{"47c", "torn_end_beside_fence", 3, old, then(record(abort), func(f fixture) {
			line := f.closing(0)
			f.appendLog(line[:len(line)-1])
		}), unread(logRecord, "all")},

		{"49", "preparation_missing", 3, old, remove("@/preparation.json"), unread("@", "id")},
		{"49", "preparation_damaged", 3, old, write("@/preparation.json", "{"), unread("@", "id")},
		{"49", "plan_missing", 3, old, remove("@/plan.json"), unread("@", "id")},
		{"49", "plan_damaged", 3, old, write("@/plan.json", "{"), unread("@", "id")},
		{"49", "saved_journal_missing", 3, old, remove("@/journal-before.json"), unread("@", "id")},
		{"49", "saved_journal_damaged", 3, old, write("@/journal-before.json", "{"), unread("@", "id")},
		{"49", "event_missing", 3, old, remove("@/" + updateProgressName("event", 2)), unread("@", "all")},
		{"49", "event_damaged", 3, old, write("@/"+updateProgressName("event", 2), "{"), unread("@", "all")},
		{"49", "proof_missing", 3, old, remove("@/" + updateProgressName("proof", 2)), unread("@", "all")},
		{"49", "proof_damaged", 3, old, write("@/"+updateProgressName("proof", 2), "{"), unread("@", "all")},
		{"49", "closed_event_missing", 3, old, then(closed(abort), remove("@/"+updateProgressName("event", 2))), unreadClosed("@")},
		{"49", "closed_proof_damaged", 3, old, then(closed(abort), write("@/"+updateProgressName("proof", 2), "{")), unreadClosed("@")},
		{"49", "closed_record_missing", 3, old, then(closed(abort), remove("@/terminal.json")), unreadClosed("@/terminal.json")},
		{"49", "closed_record_damaged", 3, old, then(closed(abort), write("@/terminal.json", "{")), unreadClosed("@/terminal.json")},
		{"49", "open_record_damaged", 3, old, write("@/terminal.json", "{"), unread("@/terminal.json", "all")},
		{"49", "marker_missing", 3, old, remove(updateHoldMarker), unread(updateHoldMarker, "id")},
		{"49", "marker_damaged", 3, old, write(updateHoldMarker, "{"), unread(updateHoldMarker, "id")},
		{"49", "log_damaged", 3, old, appendLog("{}\n"), unread(logRecord, "id")},
		{"49", "closed_log_damaged", 3, old, then(closed(abort), appendLog("{}\n")), unread(logRecord, "id")},
		// A log that is missing is no error to its reader. Nothing names the update then.
		{"49", "log_missing", 3, old, remove(logRecord), updateStatusWant{phase: update.StatusUnclear}},
		{"49", "manifest_damaged", 3, old, write("manifest.json", "{"), unread("manifest.json", "id")},
		{"49", "closed_manifest_damaged", 3, old, then(closed(abort), write("manifest.json", "{")), unread("manifest.json", "id")},
		{"49", "manifest_of_another_time", 3, old, fixture.reinstalled, unread("manifest.json", "all")},
		{"49", "closed_then_reinstalled", 3, old, then(closed(abort), fixture.reinstalled), answer(update.StatusStopped, true)},
		{"49", "closing_line_of_another_time", 3, old, then(unfenced(abort), func(f fixture) { f.appendLog(f.closing(time.Hour)) }), unreadClosed("@/terminal.json")},
		{"49", "fence_of_another_time_beside_record", 3, old, then(record(abort), func(f fixture) { f.fence(time.Second) }), unread(fenceRecord, "all")},
		{"49d", "two_folders_without_version", 17, committed, then(remove("pg/PG_VERSION"), write("@/copy/pg/PG_VERSION", "16\n")), unseen(update.StatusUnclear)},
		{"49d", "database_lost", 17, committed, remove("pg"), unseen(update.StatusRemoval)},

		{"50", "exact_fence_beside_closed", 3, old, then(closed(abort), func(f fixture) { f.fence(0) }), unseen(update.StatusUnclear)},
		{"51", "landed_beside_old", 18, old, nil, answer(update.StatusUnclear, false)},
		{"51", "committed_beside_old", 18, old, record(commit), answer(update.StatusUnclear, false)},
		{"51", "aborted_beside_activating", 16, held, record(abort), answer(update.StatusUnclear, false)},
		{"51", "aborted_beside_committed", 16, committed, record(abort), answer(update.StatusUnclear, false)},
		{"51", "closed_aborted_beside_committed", 16, committed, closed(abort), answer(update.StatusUnclear, true)},
		{"51", "open_without_image", 3, old, func(f fixture) { f.absent = true }, answer(update.StatusUnclear, false)},
		{"51", "closed_without_image", 3, old, then(closed(abort), func(f fixture) { f.absent = true }), answer(update.StatusUnclear, true)},
		{"51", "open_trust_unread", 3, old, func(f fixture) { f.unread = new("trust/trust-state.json") },
			updateStatusWant{record: "trust/trust-state.json", known: "all", calls: 2}},
		{"51", "closed_trust_unread", 3, old, then(closed(abort), func(f fixture) { f.unread = new("payload/stable-1-bbbbbbbbbbbbbbbb/generation.json") }),
			updateStatusWant{record: "payload/stable-1-bbbbbbbbbbbbbbbb/generation.json", known: "all", calls: 2, closed: true}},
		{"51", "unknown_record_unread", 3, old, func(f fixture) { f.unread = new("") }, updateStatusWant{known: "all", calls: 2}},

		// Ordinary work behind a closed update leaves it the last one.
		{"38, 46", "ordinary_work_done", 3, old, then(closed(abort), appendLog(start+journalUpdateTestLine("start", "operation", "done", ""))), answer(update.StatusStopped, true)},
		{"38, 46", "ordinary_work_pending", 3, old, then(closed(abort), appendLog(start)), answer(update.StatusStopped, true)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateStatusFixture(t, false, false, row.count)
			f.meaning = row.meaning
			if row.arrange != nil {
				row.arrange(f)
			}
			f.expect(t, row.want)
			if t.Failed() {
				t.Logf("cut book: %s", row.cuts)
			}
		})
	}
}

// The source of a bound update also needs the counter and the reference.
func TestReadUpdateStatusReferenceRecords(t *testing.T) {
	for _, name := range []string{"high-water.json", updateReferenceName} {
		for _, damage := range []string{"missing", "damaged"} {
			t.Run(name+"/"+damage, func(t *testing.T) {
				f := newUpdateStatusFixture(t, false, true, 3)
				f.expect(t, updateStatusWant{phase: update.StatusStopped, known: "all", calls: 1})
				if damage == "missing" {
					f.remove("journal/updates/" + name)
				} else {
					f.write("journal/updates/"+name, "{")
				}
				f.expect(t, updateStatusWant{record: "journal/updates", known: "all"})
			})
		}
	}
}

// The mark test's own tree is not this fixture's operation, so only its folders count.
func TestReadUpdateStatusFirstMoveIsNoRemoval(t *testing.T) {
	f := newMarkFixture(t)
	f.firstMove()
	seen, err := f.cell.ReadUpdateStatus(t.Context(), nil, nil)
	updateHoldCheck(t, err)
	if seen.Phase != update.StatusUnread || seen.Record != updateHoldMarker || seen.Operation.ID != journalUpdateTestID {
		t.Fatalf("status = phase %d, record %q; want the unread marker behind a harmless mark", seen.Phase, seen.Record)
	}
}

func TestReadUpdateStatusMovement(t *testing.T) {
	ordinary := [2]string{journalUpdateTestLine("start", "operation", "started", ""), journalUpdateTestLine("start", "operation", "done", "")}
	for _, way := range []struct {
		name   string
		closed bool
		next   func(f *updateStatusFixture, call int)
	}{
		{"open", false, func(f *updateStatusFixture, call int) { f.reach(3 + call) }},
		{"closed", true, func(f *updateStatusFixture, call int) { f.appendLog(ordinary[call-1]) }},
	} {
		stands := updateStatusWant{phase: update.StatusStopped, closed: way.closed, known: "all", calls: 2}
		moving := updateStatusWant{phase: update.StatusMoving, known: "all", calls: 2}
		// A revision that moves is no change of the log, so the line stays closed.
		revised := updateStatusWant{phase: update.StatusMoving, closed: way.closed, known: "all", calls: 2}
		for _, row := range []struct {
			name    string
			prepare func(f *updateStatusFixture)
			want    updateStatusWant
		}{
			{"line_once", func(f *updateStatusFixture) {
				f.during = func(call int) {
					if call == 1 {
						way.next(f, call)
					}
				}
			}, stands},
			{"line_twice", func(f *updateStatusFixture) { f.during = func(call int) { way.next(f, call) } }, moving},
			// Nobody reads the log behind the revision but the end of the look.
			{"line_behind_revision", func(f *updateStatusFixture) {
				f.revise = func(call int, now uint64) (uint64, bool) {
					f.work(func() { way.next(f, call) })
					return now, true
				}
			}, moving},
			// The name of a record belongs to the look that did not stand.
			{"line_beside_unread", func(f *updateStatusFixture) {
				f.unread = new("")
				f.during = func(call int) { way.next(f, call) }
			}, moving},
			{"revision_once", func(f *updateStatusFixture) {
				f.revise = func(call int, now uint64) (uint64, bool) {
					if call == 1 {
						now++
					}
					return now, true
				}
			}, stands},
			{"revision_twice", func(f *updateStatusFixture) {
				f.revise = func(_ int, now uint64) (uint64, bool) { return now + 1, true }
			}, revised},
			{"revision_unread", func(f *updateStatusFixture) {
				f.revise = func(_ int, now uint64) (uint64, bool) { return now, false }
			}, revised},
		} {
			t.Run(way.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateStatusFixture(t, false, false, 3)
				if way.closed {
					f.settle(updateTerminalAborted, updateTerminalClosed)
				}
				row.prepare(f)
				f.expect(t, row.want)
			})
		}
	}
}

func TestReadUpdateStatusBesidePeers(t *testing.T) {
	f := newUpdateStatusFixture(t, false, false, 5) // The fixture holds the operation pair.
	root := f.cell.cfg.Root
	marker, err := trust.HoldInstallation(t.Context(), root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })
	f.write(updateHoldHostFile, "")
	host, err := lockfile.AcquireExisting(t.Context(), root, updateHoldHostFile)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, host.Close()) })

	f.expect(t, updateStatusWant{phase: update.StatusStopped, known: "all", calls: 1})
	if err := errors.Join(marker.RevalidateInstallation(t.Context(), root), f.hold.RevalidatePair(updateOperation(t.Context()), root),
		host.RevalidateAt(t.Context(), root, updateHoldHostFile)); err != nil {
		t.Fatalf("the reading disturbed a holder: %v", err)
	}
}

func TestReadUpdateStatusServer(t *testing.T) {
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	birth, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive {
		t.Fatal("the test process has no birth")
	}
	type launch struct {
		intent  updatePermitIntent
		binding updatePermitBinding
		records int
	}
	put := func(t *testing.T, f *updateStatusFixture, change func(*launch)) {
		t.Helper()
		l := launch{updatePermitFixtureIntent(), updatePermitBinding{PID: os.Getpid(), Identity: birth}, 3}
		l.intent.Scope = updatePermitScope{f.scope.InstallationID, f.preparation.OperationID, f.preparation.Initial.Counter, f.preparation.Data}
		l.intent.Role, l.intent.Number = "postmaster", 1
		l.intent.Boot, l.intent.ParentIdentity = boot, boot+":63"
		change(&l)
		raw := [3][]byte{updatePermitTestJSON(t, l.intent)}
		l.binding.Intent = updateProgressDigest(raw[0])
		raw[1] = updatePermitTestJSON(t, l.binding)
		raw[2] = updatePermitTestJSON(t, updatePermitPermission{updateProgressDigest(raw[1])})
		state := updatePermitPermitted
		switch l.records {
		case 2:
			raw[2], state = nil, updatePermitBound
		case -1:
			raw[0], state = raw[0][1:], updatePermitInvalid
		}
		scope := l.intent.Scope
		if got := classifyUpdatePermit(scope, l.intent.Attempt, raw); got.State != state {
			t.Fatalf("the launch record of this row is in state %d, want %d", got.State, state)
		}
		updateAttemptFixture{t: t, permits: filepath.Join(f.dir, "permits")}.writeRaw(l.intent.Attempt, raw)
	}
	f := newUpdateStatusFixture(t, false, false, 15)
	for _, row := range []struct {
		name   string
		count  int
		change func(*launch)
		want   bool
	}{
		// The records would name a server here too. Only the phase keeps them out.
		{"stopped", 15, func(*launch) {}, false},
		{"living", 16, func(*launch) {}, true},
		{"only_bound", 16, func(l *launch) { l.records = 2 }, false},
		{"another_role", 16, func(l *launch) { l.intent.Role, l.intent.Number = "server", 0 }, false},
		{"another_boot", 16, func(l *launch) {
			l.intent.Boot = updateExitOldBoot
			l.intent.ParentIdentity = updateExitOldBoot + ":63"
			l.binding.Identity = updateExitOldBoot + strings.TrimPrefix(birth, boot)
		}, false},
		{"another_birth", 16, func(l *launch) { l.binding.Identity += "0" }, false},
		// Linux gives out no process number above 1<<22.
		{"dead_process", 16, func(l *launch) { l.binding.PID = 1<<22 + 1 }, false},
		{"damaged", 16, func(l *launch) { l.records = -1 }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.t = t
			f.reach(row.count)
			phase := update.StatusStopped
			f.meaning = update.HandoffOwnStaged
			if row.count == 16 {
				f.meaning, phase = update.HandoffActivating, update.StatusHeld
			}
			put(t, f, row.change)
			f.expect(t, updateStatusWant{phase: phase, known: "all", calls: 1, server: row.want})
		})
	}
	t.Run("moved", func(t *testing.T) {
		f := newUpdateStatusFixture(t, false, false, 16)
		f.meaning = update.HandoffActivating
		put(t, f, func(*launch) {})
		f.expect(t, updateStatusWant{phase: update.StatusHeld, known: "all", calls: 1, server: true})
		line := progressTestLine(f.events[16])
		seen := f.cell.readUpdateStatusOnce(t.Context(), f.judge, func(context.Context) (uint64, bool) {
			f.seed(t, f.events[16], line, true)
			f.appendLog(line)
			return f.now, true
		})
		if seen.Phase != update.StatusMoving || seen.Server {
			t.Fatalf("a look that did not stand gave phase %d, server %t", seen.Phase, seen.Server)
		}
	})
}

// Every cell of the table, written by hand. Later matters only beside I without a record.
func TestReadUpdateStatusPhaseTable(t *testing.T) {
	const s, d, h, c, u = update.StatusStopped, update.StatusDiscarded, update.StatusHeld, update.StatusCommitted, update.StatusUnclear
	meanings := []update.HandoffMeaning{update.HandoffOld, update.HandoffPreStaged, update.HandoffOwnStaged,
		update.HandoffFaulted, update.HandoffActivating, update.HandoffCommitted, 0}
	for _, row := range []struct {
		direction string
		later     bool
		want      []update.StatusPhase
	}{
		{"", false, []update.StatusPhase{s, s, s, d, h, c, u}},
		{"", true, []update.StatusPhase{s, s, s, d, u, c, u}},
		{updateTerminalAborted, true, []update.StatusPhase{s, s, s, d, u, u, u}},
		{updateTerminalCommitted, true, []update.StatusPhase{u, u, u, u, u, c, u}},
	} {
		for i, meaning := range meanings {
			t.Run(fmt.Sprintf("record=%s/later=%t/meaning=%d", row.direction, row.later, meaning), func(t *testing.T) {
				if got := updateStatusPhase(row.direction, meaning, row.later); got != row.want[i] {
					t.Errorf("phase = %d, want %d", got, row.want[i])
				}
			})
		}
	}
}

func TestReadUpdateStatusEndedContext(t *testing.T) {
	for _, row := range []string{"before", "inside_judge"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateStatusFixture(t, false, false, 3)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row == "before" {
				cancel()
			}
			seen, err := f.cell.ReadUpdateStatus(ctx, func(ctx context.Context, shown port.Switch) (update.HandoffSelection, *string) {
				cancel()
				return f.judge(ctx, shown)
			}, f.revision)
			if !errors.Is(err, context.Canceled) || seen != (update.StatusReading{}) {
				t.Fatalf("an ended context gave phase %d and %v", seen.Phase, err)
			}
			if want := map[string]int{"before": 0, "inside_judge": 1}[row]; f.calls != want {
				t.Fatalf("judge was asked %d times after the end, want %d", f.calls, want)
			}
		})
	}
}
