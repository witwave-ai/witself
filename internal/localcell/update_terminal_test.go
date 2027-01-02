//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type updateTerminalFixture struct {
	updateProgressFixture
	removal             updateTerminalRemoval
	direction           string
	prefix, path, fence string
}

func newUpdateTerminalFixture(t *testing.T, direction string, events int) *updateTerminalFixture {
	t.Helper()
	progress := newUpdateProgressFixture(t)
	f := &updateTerminalFixture{updateProgressFixture: progress, direction: direction, prefix: progress.open,
		path: filepath.Join(progress.dir, "terminal.json"), fence: progress.cell.path("journal", "maintenance.json")}
	for _, event := range f.events[:events] {
		line := progressTestLine(event)
		updateHoldCheck(t, f.append(t, event, line))
		f.prefix += line
	}
	if events >= 2 {
		// Terminal recovery starts from the surviving prefix with a lost fence.
		updateHoldCheck(t, os.Remove(f.fence))
	}
	return f
}

func (f *updateTerminalFixture) advance(t *testing.T) (updateTerminalStep, error) {
	t.Helper()
	return f.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
		updateSettled{operationID: f.preparation.OperationID}, f.direction, &f.removal)
}

func (f *updateTerminalFixture) step(t *testing.T, want updateTerminalStep) {
	t.Helper()
	got, err := f.advance(t)
	if got != want || err != nil {
		t.Fatalf("terminal step = %d, %v; want %d", got, err, want)
	}
}

func (f *updateTerminalFixture) refuse(t *testing.T, assertion string) {
	t.Helper()
	if step, err := f.advance(t); err == nil || step != 0 {
		t.Fatal(assertion)
	}
}

func (f *updateTerminalFixture) successor(t *testing.T) {
	t.Helper()
	bound := f.cold != nil
	updateHoldCheck(t, f.hold.Close())
	f.updateStore = openUpdateStoreFixture(t, f.cell)
	if bound {
		f.bindStopped(t)
	}
}

func (f *updateTerminalFixture) terminal(t *testing.T) (updateTerminalRecord, []byte) {
	t.Helper()
	var record updateTerminalRecord
	raw, err := readUpdateProgressRecord(t.Context(), f.path, &record)
	updateHoldCheck(t, err)
	return record, raw
}

func (f *updateTerminalFixture) assertFence(t *testing.T, present bool) {
	t.Helper()
	fence, err := f.cell.readMaintenanceFence(t.Context())
	updateHoldCheck(t, err)
	if present && (fence == nil || *fence != f.preparation.Fence) || !present && fence != nil {
		t.Fatal("released maintenance reader disagreed with the required fence")
	}
}

const updateTerminalTestEnd = `"step":"operation","state":"done"`

func (f *updateTerminalFixture) assertEnd(t *testing.T, record updateTerminalRecord) {
	t.Helper()
	log, err := f.cell.readUpdateJournal()
	updateHoldCheck(t, err)
	got := updateLogContents(t, f.cell.path(repairLog))
	if !log.updateComplete || log.pending != nil || log.tornTail || log.updateID != f.preparation.OperationID ||
		strings.Count(got, updateTerminalTestEnd) != 1 || got != f.prefix+updateTerminalLine(record.At) {
		t.Fatal("released journal reader did not accept a single exact end after the original prefix")
	}
}

func TestUpdateTerminalSteps(t *testing.T) {
	for _, row := range []struct {
		name      string
		direction string
		events    int
	}{
		{"empty_abort", updateTerminalAborted, 0},
		{"abort_with_open_pair", updateTerminalAborted, 3},
		{"commit", updateTerminalCommitted, updateTxnEventLimit},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, row.direction, row.events)
			f.step(t, updateTerminalFenceReplayed)
			f.assertFence(t, true)
			f.step(t, updateTerminalWritten)
			f.assertFence(t, true)
			record, raw := f.terminal(t)
			writer, err := currentUpdateEvaluator()
			updateHoldCheck(t, err)
			last, data := f.events[0].subject.intent, f.preparation.Initial.Data
			if row.events != 0 {
				last = f.events[row.events-1].link.id
			}
			if row.direction == updateTerminalCommitted {
				data = f.preparation.Data
			}
			if record.Version != 1 || record.Operation != f.preparation.OperationID || record.Direction != row.direction ||
				record.Events != uint64(row.events) || record.Last != last || record.Generation != f.preparation.Fence.Generation ||
				record.Data != data || record.Writer.PID != writer.PID || record.Writer.BootID != writer.BootID ||
				record.Writer.StartIdentity != writer.StartIdentity || record.At.IsZero() {
				t.Fatal("terminal record lost the exact direction, progress, data, fence or writer")
			}
			original, err := os.Open(f.path)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, original.Close()) })
			info, err := original.Stat()
			updateHoldCheck(t, err)
			f.successor(t)
			f.step(t, updateTerminalFenceRemoved)
			f.assertFence(t, false)
			if updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
				t.Fatal("fence removal wrote an outer line")
			}
			f.step(t, updateTerminalClosed)
			f.assertEnd(t, record)
			f.step(t, updateTerminalClosed)
			f.assertEnd(t, record)
			_, final := f.terminal(t)
			finalInfo, err := os.Stat(f.path)
			updateHoldCheck(t, err)
			if !bytes.Equal(raw, final) || !os.SameFile(info, finalInfo) {
				t.Fatal("terminal replay replaced the original record")
			}
		})
	}
}

func TestUpdateTerminalRequiresStoppedStore(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 5)
	f.refuse(t, "terminal accepted an OP-only store after event five")
	f.assertFence(t, false)
	if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unbound store created a terminal file")
	}
	f.bindStopped(t)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
}

func TestUpdateTerminalReceiptRequiresSameStoppedHold(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 5)
	unbound := f.updateStore
	f.bindStopped(t)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	f.updateStore = unbound
	f.bindStopped(t)
	f.step(t, updateTerminalFenceReplayed)
	f.assertFence(t, true)
	if updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
		t.Fatal("another stopped hold trusted the previous removal receipt")
	}
}

func TestUpdateTerminalChecksHoldAfterFenceRemoval(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 5)
	f.bindStopped(t)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.successor(t)
	lost, syncs := false, 0
	f.cold.hostSession = updateColdTestHost(func(context.Context, string) error {
		if _, err := os.Lstat(f.fence); errors.Is(err, os.ErrNotExist) {
			lost = true
			return errUpdateColdHold
		}
		return nil
	})
	sync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = sync })
	syncUpdateJournalDirectory = func(path string) error {
		if path == f.cell.path("journal") {
			syncs++
		}
		return sync(path)
	}
	f.refuse(t, "terminal returned the removal receipt after host custody ended")
	f.assertFence(t, false)
	if !lost || syncs != 1 || f.removal != (updateTerminalRemoval{}) {
		t.Fatal("terminal synced an unheld removal or supplied a receipt")
	}
}

func TestUpdateTerminalRefusals(t *testing.T) {
	for _, name := range []string{"missing_direction", "other_direction", "ahead", "last_link", "foreign_operation", "foreign_data",
		"foreign_generation", "foreign_fence", "foreign_suffix", "foreign_protected_suffix", "foreign_end", "noncanonical", "invalid_writer", "missing_time",
		"unproved_settlement", "incomplete_commit", "committed_prefix_abort"} {
		t.Run(name, func(t *testing.T) {
			direction, events := updateTerminalAborted, 0
			if name == "committed_prefix_abort" {
				direction, events = updateTerminalCommitted, updateTxnEventLimit
			}
			f := newUpdateTerminalFixture(t, direction, events)
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			record, raw := f.terminal(t)
			switch name {
			case "missing_direction":
				f.direction = ""
			case "other_direction":
				record.Direction = updateTerminalCommitted
			case "ahead":
				record.Events++
			case "last_link":
				record.Last = "other-link"
			case "foreign_operation":
				record.Operation = "other-operation"
			case "foreign_data":
				record.Data = "other-data"
			case "foreign_generation":
				record.Generation++
			case "foreign_fence":
				other := f.preparation.Fence
				other.Generation++
				updateHoldCheck(t, os.WriteFile(f.fence, updateMaintenanceBytes(other), 0o600))
			case "foreign_suffix":
				repairSeed(t, f.cell, f.prefix+`{"operation":"start"`)
			case "foreign_protected_suffix":
				line := progressTestLine(f.events[0])
				f.seed(t, f.events[0], line, true)
				repairSeed(t, f.cell, f.prefix+line[:len(line)/2])
			case "foreign_end":
				f.step(t, updateTerminalFenceRemoved)
				repairSeed(t, f.cell, f.prefix+updateTerminalLine(record.At.Add(time.Second)))
				f.refuse(t, "an outer end with other bytes was accepted")
				return
			case "invalid_writer":
				record.Writer.PID = 0
			case "missing_time":
				record.At = time.Time{}
			case "incomplete_commit":
				f.direction, record.Direction = updateTerminalCommitted, updateTerminalCommitted
				record.Data = f.preparation.Data
			case "committed_prefix_abort":
				f.direction, record.Direction = updateTerminalAborted, updateTerminalAborted
				record.Data = f.preparation.Initial.Data
			case "unproved_settlement":
				if step, err := f.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
					updateSettled{}, f.direction, &f.removal); step != 0 || err == nil {
					t.Fatal("an unproved settlement advanced terminal state")
				}
				return
			}
			if name == "noncanonical" {
				raw = append(raw, '\n')
			} else {
				var err error
				raw, err = json.Marshal(record)
				updateHoldCheck(t, err)
			}
			updateHoldCheck(t, os.WriteFile(f.path, raw, 0o600))
			before := updateLogContents(t, f.cell.path(repairLog))
			f.refuse(t, "invalid terminal state was admitted")
			if updateLogContents(t, f.cell.path(repairLog)) != before || f.cell.updateFenceAbsent() {
				t.Fatal("terminal refusal changed the journal or removed the maintenance fence")
			}
		})
	}
}

func TestUpdateTerminalSuccessorReplaysFence(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	record, _ := f.terminal(t)
	for range 2 {
		f.step(t, updateTerminalFenceRemoved)
		f.assertFence(t, false)
		f.successor(t) // The old receipt intentionally remains in the caller.
		f.step(t, updateTerminalFenceReplayed)
		f.assertFence(t, true)
		if updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
			t.Fatal("successor closed before replay and a fresh removal")
		}
	}
	f.step(t, updateTerminalFenceRemoved)
	f.step(t, updateTerminalClosed)
	f.assertEnd(t, record)
}

func TestUpdateTerminalClosingLineEveryByteCut(t *testing.T) {
	for _, row := range []struct {
		direction string
		events    int
	}{
		{updateTerminalAborted, 0},
		{updateTerminalCommitted, updateTxnEventLimit},
	} {
		t.Run(row.direction, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, row.direction, row.events)
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			f.step(t, updateTerminalFenceRemoved)
			f.step(t, updateTerminalClosed)
			journal := f.cell.path(repairLog)
			full := updateLogContents(t, journal)
			line, found := strings.CutPrefix(full, f.prefix)
			record, protected := f.terminal(t)
			if !found || line != updateTerminalLine(record.At) {
				t.Fatal("terminal did not publish the protected closing line")
			}
			updateHoldCheck(t, f.hold.Close())

			for cut := 0; cut <= len(line); cut++ {
				t.Run(fmt.Sprintf("byte_%03d", cut), func(t *testing.T) {
					repairSeed(t, f.cell, f.prefix+line[:cut])
					f.updateStore = openUpdateStoreFixture(t, f.cell)
					if row.direction == updateTerminalCommitted {
						f.bindStopped(t)
					}
					subject := f.events[0].subject
					log := updateLogObserve(t, f.cell)
					seen, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, log, subject, &f.updateStore)
					if err != nil || seen.progress.tail != updateTxnCleanTail || seen.progress.head.revision != uint64(row.events) {
						t.Fatal("first recovery read did not settle the closing cut")
					}
					if cut == len(line) {
						f.step(t, updateTerminalClosed)
					} else {
						assertFileBytes(t, journal, []byte(f.prefix), "first recovery read did not remove exactly the torn close")
						f.step(t, updateTerminalFenceReplayed)
						f.step(t, updateTerminalFenceRemoved)
						f.step(t, updateTerminalClosed)
					}
					f.assertFence(t, false)
					assertFileBytes(t, journal, []byte(full), "successor did not recover the exact closing line")
					assertFileBytes(t, f.path, protected, "successor rewrote the protected terminal record")
				})
			}
		})
	}
}

func TestUpdateTerminalFirstReadRefusesInvalidClosingCut(t *testing.T) {
	for _, row := range []string{"missing_terminal", "foreign_terminal", "different_bytes", "fence_present"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			record, _ := f.terminal(t)
			if row != "fence_present" {
				f.step(t, updateTerminalFenceRemoved)
			}
			line := updateTerminalLine(record.At)
			suffix := line[:len(line)-2]
			switch row {
			case "missing_terminal":
				updateHoldCheck(t, os.Remove(f.path))
			case "foreign_terminal":
				record.Operation = "another-operation"
				raw, err := json.Marshal(record)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.path, raw, 0o600))
			case "different_bytes":
				suffix = line[:len(line)-3] + "1"
			}
			journal := f.cell.path(repairLog)
			before := f.prefix + suffix
			repairSeed(t, f.cell, before)
			log := updateLogObserve(t, f.cell)
			if got, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, log, f.events[0].subject, &f.updateStore); err == nil || got != (updateProgressObservation{}) {
				t.Fatal("first recovery read accepted an unauthenticated closing cut")
			}
			assertFileBytes(t, journal, []byte(before), "refusal changed the closing cut")
		})
	}
}

func TestUpdateTerminalCuts(t *testing.T) {
	for _, cut := range []string{
		"private_write", "private_file_sync", "terminal_directory_sync", "terminal_sync_reread",
		"terminal_fence_reread", "maintenance_removal", "maintenance_absence_reread", "outer_write", "outer_file_sync", "outer_directory_sync",
	} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
			f.step(t, updateTerminalFenceReplayed)
			fileSync, directorySync := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = fileSync, directorySync })
			interrupted := errors.New("test terminal interruption")
			journal := f.cell.path(repairLog)
			base := f.cell.path("journal")
			fence, err := os.ReadFile(f.fence)
			updateHoldCheck(t, err)
			terminalPublished := cut != "private_write" && cut != "private_file_sync"
			var raw []byte
			orphan := filepath.Join(f.dir, ".pending-1234")
			if terminalPublished {
				f.step(t, updateTerminalWritten)
				_, raw = f.terminal(t)
			} else {
				// A process cut before rename may leave a prefix in the private name.
				updateHoldCheck(t, os.WriteFile(orphan, []byte(`{"version":1`), 0o600))
			}
			outer := strings.HasPrefix(cut, "outer_")
			if outer {
				f.step(t, updateTerminalFenceRemoved)
			} else {
				f.successor(t)
			}
			for attempt := range 2 {
				injected := false
				var pending []byte
				outerVisible := func() bool { return strings.Contains(updateLogContents(t, journal), updateTerminalTestEnd) }
				syncFile = func(file *os.File) error {
					switch {
					case !terminalPublished && filepath.Dir(file.Name()) == f.dir && strings.HasPrefix(filepath.Base(file.Name()), ".pending-"):
						injected = true
						if cut == "private_file_sync" {
							updateHoldCheck(t, fileSync(file))
							var err error
							pending, err = os.ReadFile(file.Name())
							updateHoldCheck(t, err)
						}
						return interrupted
					case cut == "outer_write" && file.Name() == journal:
						if attempt == 0 && outerVisible() {
							injected = true
							// A torn append contains only a prefix of the proposed line.
							updateHoldCheck(t, file.Truncate(int64(len(f.prefix)+8)))
							return interrupted
						}
						if attempt == 1 && updateLogContents(t, journal) == f.prefix {
							injected = true
							return interrupted // Cut recovery while the truncation is unsynced.
						}
					case cut == "outer_file_sync" && file.Name() == journal && outerVisible():
						injected = true
						return interrupted
					}
					return fileSync(file)
				}
				syncUpdateJournalDirectory = func(path string) error {
					switch {
					case cut == "terminal_directory_sync" && path == f.dir:
						injected = true
						return interrupted
					case cut == "terminal_sync_reread" && path == f.dir:
						updateHoldCheck(t, directorySync(path))
						injected = true
						return os.WriteFile(f.path, append(bytes.Clone(raw), '\n'), 0o600)
					case cut == "terminal_fence_reread" && path == f.dir:
						updateHoldCheck(t, directorySync(path))
						injected = true
						return os.WriteFile(f.fence, append(bytes.Clone(fence), '\n'), 0o600)
					case cut == "maintenance_removal" && path == base && f.cell.updateFenceAbsent() ||
						cut == "outer_directory_sync" && path == base && outerVisible():
						injected = true
						return interrupted
					case cut == "maintenance_absence_reread" && path == base && f.cell.updateFenceAbsent():
						updateHoldCheck(t, directorySync(path))
						injected = true
						return os.WriteFile(f.fence, fence, 0o600)
					}
					return directorySync(path)
				}
				f.refuse(t, "terminal reported a completed effect across the cut")
				syncFile, syncUpdateJournalDirectory = fileSync, directorySync
				if !injected {
					t.Fatal("test never reached the intended cut")
				}
				if cut == "terminal_sync_reread" {
					updateHoldCheck(t, os.WriteFile(f.path, raw, 0o600))
				}
				if cut == "terminal_fence_reread" {
					updateHoldCheck(t, os.WriteFile(f.fence, fence, 0o600))
				}
				if pending != nil {
					// Successful sync and close can leave the full private name before rename.
					updateHoldCheck(t, os.WriteFile(orphan, pending, 0o600))
				}
				f.refuse(t, "publishing hold resolved its own inconclusive terminal effect")
				f.successor(t)
				if cut == "maintenance_removal" || cut == "outer_write" && attempt == 1 {
					f.step(t, updateTerminalFenceReplayed)
				}
			}
			switch {
			case !terminalPublished:
				f.step(t, updateTerminalWritten)
				f.step(t, updateTerminalFenceRemoved)
			case !outer || cut == "outer_write":
				f.step(t, updateTerminalFenceRemoved)
			}
			record, _ := f.terminal(t)
			f.step(t, updateTerminalClosed)
			f.assertFence(t, false)
			f.assertEnd(t, record)
		})
	}
}

func TestUpdateTerminalSettlesProposedProgressBeforePublication(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
	event := f.events[0]
	line := progressTestLine(event)
	f.seed(t, event, line, true)
	repairSeed(t, f.cell, f.prefix+line[:len(line)/2])
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	record, _ := f.terminal(t)
	f.step(t, updateTerminalFenceRemoved)
	f.step(t, updateTerminalClosed)
	f.assertEnd(t, record)
	if record.Events != 0 {
		t.Fatal("a protected proposal advanced the complete prefix")
	}
}

func TestUpdateTerminalClosesWithSurvivingOrphanProof(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 1)
	f.step(t, updateTerminalFenceReplayed)
	event := f.events[1]
	f.seed(t, event, progressTestLine(event), false)
	if seen, err := f.observe(t); err != nil || seen.replay.number != 2 {
		t.Fatal("fixture did not create an admissible orphan proof before abort")
	}
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	record, _ := f.terminal(t)
	line := updateTerminalLine(record.At)
	repairSeed(t, f.cell, f.prefix+line[:len(line)/2])
	seen, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, updateLogObserve(t, f.cell), event.subject, &f.updateStore)
	if err != nil || seen.progress.head != f.events[0].link || seen.replay.number != 0 {
		t.Fatal("first recovery read did not settle the close independently of the orphan proof")
	}
	f.step(t, updateTerminalClosed)
	f.assertEnd(t, record)
}
