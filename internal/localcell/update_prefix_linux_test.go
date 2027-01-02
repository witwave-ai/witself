//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func normalizeTestScope(t *testing.T, s updateStore) *updateCommandScope {
	t.Helper()
	if s.cold == nil {
		s = bindStoppedUpdateStore(t, s)
	}
	return &updateCommandScope{store: &s, ctx: t.Context()}
}

func normalizeTestPG(t *testing.T, c *Cell) {
	t.Helper()
	updateHoldCheck(t, os.Mkdir(c.path("pg"), 0o700))
	updateHoldCheck(t, os.WriteFile(c.path("pg", "PG_VERSION"), []byte("16\n"), 0o600))
}

type normalizeSyncCounts struct{ file, journal, store int }

func normalizeTestSyncs(t *testing.T) *normalizeSyncCounts {
	t.Helper()
	counts := new(normalizeSyncCounts)
	file, journal, store := syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory
	t.Cleanup(func() { syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory = file, journal, store })
	syncFile = func(f *os.File) error {
		counts.file++
		return file(f)
	}
	syncUpdateJournalDirectory = func(path string) error {
		counts.journal++
		return journal(path)
	}
	syncUpdateStoreDirectory = func(path string) error {
		counts.store++
		return store(path)
	}
	return counts
}

func normalizeTestRead(t *testing.T, s *updateCommandScope) port.Opening {
	t.Helper()
	got, err := s.normalizeCommandOpening(t.Context(), port.Subject{})
	updateHoldCheck(t, err)
	return got
}

func normalizeTestEffect(t *testing.T, s *updateCommandScope, subject port.Subject) {
	t.Helper()
	got, err := s.normalizeCommandOpening(t.Context(), subject)
	updateHoldCheck(t, err)
	if got != (port.Opening{Subject: subject, Changed: true}) {
		t.Fatalf("effect returned %+v, want only the subject and change", got)
	}
}

func normalizeTestQuiet(t *testing.T, s *updateCommandScope, want port.Opening) {
	t.Helper()
	got, err := s.normalizeCommandOpening(t.Context(), want.Subject)
	updateHoldCheck(t, err)
	if got != want {
		t.Fatalf("quiet reading returned %+v, want %+v", got, want)
	}
}

func TestNormalizeOpeningRemovalReceipt(t *testing.T) {
	for _, row := range []string{"own", "other_hold", "other_cold_source", "other_record"} {
		t.Run(row, func(t *testing.T) {
			events := 5
			if row == "other_hold" {
				// Neither store may have a cold source for this comparison.
				events = 0
			}
			f := newUpdateTerminalFixture(t, updateTerminalAborted, events)
			normalizeTestPG(t, f.cell)
			unbound := f.updateStore
			if events != 0 {
				f.bindStopped(t)
			}
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			f.step(t, updateTerminalFenceRemoved)
			receipt := f.removal
			switch row {
			case "other_hold":
				f.successor(t)
				got, err := f.cell.readUpdateOpening(t.Context(), &f.updateStore, updateOpeningReceipts{removal: receipt})
				updateHoldCheck(t, err)
				if got.Fence != update.NextFenceAbsent {
					t.Fatal("a removal receipt from a different hold was accepted")
				}
				return
			case "other_cold_source":
				f.updateStore = bindStoppedUpdateStore(t, unbound)
			case "other_record":
				receipt.record.At = receipt.record.At.Add(time.Second)
			}
			s := normalizeTestScope(t, f.updateStore)
			s.opening.removal = receipt
			syncs := normalizeTestSyncs(t)
			first := normalizeTestRead(t, s)
			wantFence := update.NextFenceAbsent
			if row == "own" {
				wantFence = update.NextUnlinked
			}
			if first.Fence != wantFence {
				t.Fatalf("removal receipt classified fence as %q, want %q", first.Fence, wantFence)
			}
			normalizeTestEffect(t, s, first.Subject)
			first.Prefix = update.NextExact
			if row != "own" {
				normalizeTestEffect(t, s, first.Subject)
				first.Fence = update.NextFenceExact
			}
			normalizeTestQuiet(t, s, first)
			f.assertFence(t, row != "own")
			if updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
				t.Fatal("receipt handling changed the open journal")
			}
			want := normalizeSyncCounts{file: 1, journal: 1}
			if row != "own" {
				want = normalizeSyncCounts{file: 3, journal: 2, store: 1}
			}
			if *syncs != want {
				t.Fatalf("receipt handling synced %+v, want %+v", *syncs, want)
			}
		})
	}
}

func TestNormalizeOpeningSettlementReceipts(t *testing.T) {
	f := newUpdateProgressFixture(t)
	normalizeTestPG(t, f.cell)
	updateHoldCheck(t, f.append(t, f.events[0], progressTestLine(f.events[0])))
	s := normalizeTestScope(t, f.updateStore)
	first := normalizeTestRead(t, s)
	normalizeTestEffect(t, s, first.Subject)
	normalizeTestEffect(t, s, first.Subject)
	first.Prefix, first.Fence = update.NextExact, update.NextFenceExact
	normalizeTestQuiet(t, s, first)

	event := f.events[1]
	kind, body := progressTestBody(event.link.revision)
	updateHoldCheck(t, s.store.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, updateFenceAcknowledgment{}))
	syncs := normalizeTestSyncs(t)
	if got := normalizeTestRead(t, s); got.Prefix != update.NextPending || got.Fence != update.NextFenceExact || got.Events != 3 {
		t.Fatal("the old log receipt survived an append")
	}
	normalizeTestEffect(t, s, first.Subject)
	first.Events = 3
	normalizeTestQuiet(t, s, first)
	if *syncs != (normalizeSyncCounts{file: 1, journal: 1}) {
		t.Fatalf("new prefix synced %+v, want one log file and folder sync", *syncs)
	}

	path := f.cell.path("journal", "maintenance.json")
	replacement := f.cell.path("journal", "replacement")
	updateHoldCheck(t, os.WriteFile(replacement, updateMaintenanceBytes(f.preparation.Fence), 0o600))
	updateHoldCheck(t, os.Rename(replacement, path))
	*syncs = normalizeSyncCounts{}
	if got := normalizeTestRead(t, s); got.Prefix != update.NextExact || got.Fence != update.NextFenceUnsynced {
		t.Fatal("the old fence receipt survived a replacement with equal bytes")
	}
	normalizeTestEffect(t, s, first.Subject)
	normalizeTestQuiet(t, s, first)
	if *syncs != (normalizeSyncCounts{file: 1, journal: 2}) {
		t.Fatalf("new fence synced %+v, want log sync and fence folder sync", *syncs)
	}
}

func TestNormalizeOpeningForeignFence(t *testing.T) {
	for _, row := range []string{"different_time", "different_spelling", "different_operation", "unreadable"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			updateHoldCheck(t, f.append(t, f.events[0], progressTestLine(f.events[0])))
			fence := f.preparation.Fence
			switch row {
			case "different_time":
				fence.Since = fence.Since.Add(time.Second)
			case "different_operation":
				fence.OperationID = "update_aaaaaaaaaaaaaaaa"
			}
			fenceBytes := updateMaintenanceBytes(fence)
			if row == "different_spelling" {
				var indented bytes.Buffer
				updateHoldCheck(t, json.Indent(&indented, fenceBytes, "", "  "))
				fenceBytes = indented.Bytes()
			}
			path := f.cell.path("journal", "maintenance.json")
			updateHoldCheck(t, os.WriteFile(path, fenceBytes, 0o600))
			s := normalizeTestScope(t, f.updateStore)
			syncs := normalizeTestSyncs(t)
			before := updateHoldTree(t, f.cell)
			if row == "unreadable" {
				updateHoldCheck(t, os.Chmod(path, 0o200))
				got, err := s.normalizeCommandOpening(t.Context(), port.Subject{})
				updateHoldCheck(t, os.Chmod(path, 0o600))
				if err == nil || got != (port.Opening{}) || *syncs != (normalizeSyncCounts{}) {
					t.Fatal("a pure reading silently interpreted an unreadable fence")
				}
				updateHoldUnchanged(t, f.cell, before)
				return
			}
			first := normalizeTestRead(t, s)
			if first.Fence != update.NextFenceForeign || first.Prefix != update.NextPending || first.Events != 2 {
				t.Fatalf("foreign fence produced %+v", first)
			}
			normalizeTestEffect(t, s, first.Subject)
			first.Prefix = update.NextExact
			normalizeTestQuiet(t, s, first)
			if *syncs != (normalizeSyncCounts{file: 1, journal: 1}) || s.store.hold.PublicationUnproved() {
				t.Fatal("the foreign fence caused a write, an extra sync, or a failed hold")
			}
			updateHoldUnchanged(t, f.cell, before)
		})
	}
}

func TestNormalizeOpeningClosed(t *testing.T) {
	for _, row := range []string{"fence_absent", "fence_present"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
			normalizeTestPG(t, f.cell)
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			f.step(t, updateTerminalFenceRemoved)
			f.step(t, updateTerminalClosed)
			want := port.Opening{Subject: port.Subject{ID: f.preparation.OperationID}, Mark: update.NextAbsent,
				Prefix: update.NextPending, Fence: update.NextFenceAbsent, Closed: true}
			if row == "fence_present" {
				updateHoldCheck(t, os.WriteFile(f.fence, updateMaintenanceBytes(f.preparation.Fence), 0o600))
				want.Fence = update.NextFenceForeign
			}
			s := normalizeTestScope(t, f.updateStore)
			syncs := normalizeTestSyncs(t)
			before := updateHoldTree(t, f.cell)
			wantSyncs := normalizeSyncCounts{}
			if row == "fence_absent" {
				normalizeTestEffect(t, s, want.Subject)
				want.Prefix = update.NextExact
				wantSyncs = normalizeSyncCounts{file: 1, journal: 1}
			}
			normalizeTestQuiet(t, s, want)
			if *syncs != wantSyncs {
				t.Fatalf("closed prefix synced %+v, want %+v", *syncs, wantSyncs)
			}
			updateHoldUnchanged(t, f.cell, before)
		})
	}
}

func TestNormalizeOpeningSubject(t *testing.T) {
	for _, row := range []string{"other_id", "other_generation"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			line := progressTestLine(f.events[0])
			f.seed(t, f.events[0], line, true)
			repairSeed(t, f.cell, f.open+line[:len(line)-1])
			s := normalizeTestScope(t, f.updateStore)
			good := normalizeTestRead(t, s).Subject
			wrong := good
			if row == "other_id" {
				wrong.ID += "a"
			} else {
				wrong.Generation++
			}
			before := updateHoldTree(t, f.cell)
			syncs := normalizeTestSyncs(t)
			got, err := s.normalizeCommandOpening(t.Context(), wrong)
			if err == nil || got != (port.Opening{}) || *syncs != (normalizeSyncCounts{}) {
				t.Fatal("a mismatched subject reached a normalization effect")
			}
			updateHoldUnchanged(t, f.cell, before)
			normalizeTestEffect(t, s, good)
			if *syncs != (normalizeSyncCounts{file: 1, journal: 1}) || updateLogContents(t, f.cell.path(repairLog)) != f.open {
				t.Fatal("the authenticated subject could not trim the prefix after a refusal")
			}
		})
	}
}

func TestNormalizeOpeningSyncFailure(t *testing.T) {
	for _, row := range []string{"prefix_file", "journal_folder", "new_fence_folder", "visible_fence_folder"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			fencePath := f.cell.path("journal", "maintenance.json")
			if row == "visible_fence_folder" {
				updateHoldCheck(t, os.WriteFile(fencePath, updateMaintenanceBytes(f.preparation.Fence), 0o600))
			}
			s := normalizeTestScope(t, f.updateStore)
			subject := normalizeTestRead(t, s).Subject
			if row == "new_fence_folder" || row == "visible_fence_folder" {
				normalizeTestEffect(t, s, subject)
			}
			syncs := normalizeTestSyncs(t)
			cut := errors.New("normalization sync interrupted")
			file, journal, store := syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory
			syncFile = func(f *os.File) error {
				if row == "prefix_file" {
					syncs.file++
					return cut
				}
				return file(f)
			}
			syncUpdateJournalDirectory = func(path string) error {
				if row == "journal_folder" || row == "visible_fence_folder" && syncs.journal == 1 {
					syncs.journal++
					return cut
				}
				return journal(path)
			}
			syncUpdateStoreDirectory = func(path string) error {
				if row != "new_fence_folder" {
					return store(path)
				}
				got, err := os.ReadFile(fencePath)
				updateHoldCheck(t, err)
				if !bytes.Equal(got, updateMaintenanceBytes(f.preparation.Fence)) {
					t.Fatal("fence folder sync did not follow the exact rename")
				}
				syncs.store++
				return cut
			}
			got, err := s.normalizeCommandOpening(t.Context(), subject)
			if err == nil || got != (port.Opening{}) || s.store.hold.RevalidatePair(t.Context(), f.cell.cfg.Root) == nil {
				t.Fatal("a failed sync reported a settlement or left the hold writable")
			}
			wantCounts := map[string]normalizeSyncCounts{
				"prefix_file": {file: 1}, "journal_folder": {file: 1, journal: 1},
				"new_fence_folder": {file: 2, journal: 1, store: 1}, "visible_fence_folder": {file: 1, journal: 2},
			}
			if *syncs != wantCounts[row] {
				t.Fatalf("failure synced %+v, want %+v", *syncs, wantCounts[row])
			}
			before := updateHoldTree(t, f.cell)
			got, err = s.normalizeCommandOpening(t.Context(), subject)
			if err == nil || got != (port.Opening{}) || *syncs != wantCounts[row] {
				t.Fatal("a failed hold attempted another normalization effect")
			}
			updateHoldUnchanged(t, f.cell, before)
			if row == "new_fence_folder" {
				syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory = file, journal, store
				updateHoldCheck(t, f.hold.Close())
				successor := normalizeTestScope(t, openUpdateStoreFixture(t, f.cell))
				first := normalizeTestRead(t, successor)
				if first.Fence != update.NextFenceUnsynced || first.Prefix != update.NextPending {
					t.Fatal("a newly held visible fence was mistaken for a settled one")
				}
				normalizeTestEffect(t, successor, subject)
				normalizeTestEffect(t, successor, subject)
				first.Prefix, first.Fence = update.NextExact, update.NextFenceExact
				normalizeTestQuiet(t, successor, first)
			}
		})
	}
}

func normalizeTestOpenWant(p updatePreparation, events int, fence update.NextFence) port.Opening {
	return port.Opening{
		Subject: port.Subject{ID: p.OperationID, Generation: p.Fence.Generation},
		Mark:    update.NextAbsent, Prefix: update.NextPending, Suffix: update.NextAbsent,
		Operation: update.NextOpen, Fence: fence, Events: update.NextCount(events + 1),
	}
}

func normalizeTestPutFence(t *testing.T, f updateProgressFixture, fence maintenanceFence) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
}

func normalizeTestAppend(t *testing.T, f *updateProgressFixture, n int) string {
	t.Helper()
	prefix := f.open
	for _, event := range f.events[:n] {
		line := progressTestLine(event)
		updateHoldCheck(t, f.append(t, event, line))
		prefix += line
	}
	return prefix
}

func normalizeTestReadUnchanged(t *testing.T, s *updateCommandScope, want port.Opening) {
	t.Helper()
	cell := s.store.cell
	before := updateHoldTree(t, cell)
	syncs := normalizeTestSyncs(t)
	if got := normalizeTestRead(t, s); got != want {
		t.Fatalf("opening = %+v, want %+v", got, want)
	}
	if *syncs != (normalizeSyncCounts{}) {
		t.Fatal("reading synced the update")
	}
	updateHoldUnchanged(t, cell, before)
}

func TestNormalizeOpeningReadOnly(t *testing.T) {
	for _, row := range []string{
		"idle", "torn_opener", "absent_journal", "competing", "closed", "closed_after_ordinary_work",
		"bare_fence_idle", "bare_fence_closed",
		"no_complete_line", "no_complete_line_with_fence", "torn_line_1", "torn_line_3",
		"terminal_without_fence", "torn_close", "foreign_fence",
	} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			want := port.Opening{Mark: update.NextAbsent, Fence: update.NextFenceAbsent}
			switch row {
			case "idle", "bare_fence_idle":
				seedUpdateReapIdleJournal(t, f.updateStore)
				want.Operation = update.NextNoOperation
			case "torn_opener":
				repairSeed(t, f.cell, f.open[:len(f.open)-1])
				want.Operation = update.NextTornOpener
			case "absent_journal":
				updateHoldCheck(t, os.Remove(f.cell.path(repairLog)))
				want.Fence = ""
			case "competing":
				repairSeed(t, f.cell, repairRecord(t, "stop", "operation", "started"))
				want.Operation = update.NextForeign
			case "closed", "closed_after_ordinary_work", "bare_fence_closed":
				log := f.open + journalUpdateTestStep("operation", "done")
				if row == "closed_after_ordinary_work" {
					log += repairRecord(t, "stop", "operation", "started") + repairRecord(t, "stop", "operation", "done")
				}
				repairSeed(t, f.cell, log)
				want.Subject = port.Subject{ID: f.preparation.OperationID}
				want.Closed, want.Prefix = true, update.NextPending
			case "no_complete_line":
				want = normalizeTestOpenWant(f.preparation, 0, update.NextFenceAbsent)
			case "no_complete_line_with_fence":
				normalizeTestPutFence(t, f, f.preparation.Fence)
				want = normalizeTestOpenWant(f.preparation, 0, update.NextFenceUnsynced)
			case "torn_line_1", "torn_line_3":
				events, fence := 0, update.NextFenceAbsent
				if row == "torn_line_3" {
					events, fence = 2, update.NextFenceUnsynced
				}
				prefix := normalizeTestAppend(t, &f, events)
				event := f.events[events]
				line := progressTestLine(event)
				f.seed(t, event, line, true)
				repairSeed(t, f.cell, prefix+line[:len(line)-1])
				want = normalizeTestOpenWant(f.preparation, events, fence)
				want.Suffix = update.NextExact
			case "terminal_without_fence", "torn_close":
				terminal := normalizeTestRemovedFence(t, updateTerminalAborted, 3)
				f = terminal.updateProgressFixture
				normalizeTestPG(t, f.cell)
				want = normalizeTestOpenWant(f.preparation, 3, update.NextFenceAbsent)
				if row == "torn_close" {
					record, _ := terminal.terminal(t)
					repairSeed(t, f.cell, terminal.prefix+strings.TrimSuffix(record.logSuffix().line, "\n"))
					want.Suffix = update.NextExact
				}
			case "foreign_fence":
				normalizeTestAppend(t, &f, 1)
				fence := f.preparation.Fence
				fence.Since = fence.Since.Add(time.Second)
				normalizeTestPutFence(t, f, fence)
				want = normalizeTestOpenWant(f.preparation, 1, update.NextFenceForeign)
			}
			if row == "bare_fence_idle" || row == "bare_fence_closed" {
				normalizeTestPutFence(t, f, f.preparation.Fence)
				want.Fence = update.NextFenceForeign
			}
			normalizeTestReadUnchanged(t, normalizeTestScope(t, f.updateStore), want)
		})
	}
}

func TestNormalizeOpeningRemovalMark(t *testing.T) {
	for _, row := range []struct {
		name      string
		directory bool
		mark      update.NextProof
	}{
		{"begun", false, update.NextExact},
		{"other", true, update.NextOther},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			updateHoldCheck(t, os.Mkdir(f.cell.path("pg"), 0o700))
			if row.directory {
				updateHoldCheck(t, os.Mkdir(f.cell.path("pg", "PG_VERSION"), 0o700))
			}
			normalizeTestReadUnchanged(t, normalizeTestScope(t, f.updateStore), port.Opening{Mark: row.mark})
		})
	}
}

func normalizeTestRemovedFence(t *testing.T, direction string, events int) *updateTerminalFixture {
	t.Helper()
	f := newUpdateTerminalFixture(t, direction, events)
	if events >= 5 && f.cold == nil {
		f.bindStopped(t)
	}
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	return f
}

func normalizeTestRefuseUnchanged(t *testing.T, s *updateCommandScope, subject port.Subject) {
	t.Helper()
	cell := s.store.cell
	before := updateHoldTree(t, cell)
	syncs := normalizeTestSyncs(t)
	got, err := s.normalizeCommandOpening(t.Context(), subject)
	if *syncs != (normalizeSyncCounts{}) {
		t.Fatal("unproved opening was synced before it was refused")
	}
	if err == nil || got != (port.Opening{}) {
		t.Fatal("unproved opening did not return an error and zero facts")
	}
	updateHoldUnchanged(t, cell, before)
}

func TestNormalizeOpeningAuthenticatesBeforeSync(t *testing.T) {
	for _, leaf := range []string{updateOldJournalName, updatePlanName, updatePreparationName, "event-01.json", "terminal.json"} {
		t.Run(leaf, func(t *testing.T) {
			var f updateProgressFixture
			if leaf == "terminal.json" {
				f = normalizeTestRemovedFence(t, updateTerminalAborted, 1).updateProgressFixture
			} else {
				f = newUpdateProgressFixture(t)
				normalizeTestAppend(t, &f, 1)
			}
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			subject := normalizeTestRead(t, s).Subject
			path := filepath.Join(f.dir, leaf)
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			raw[0] ^= 1
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			normalizeTestRefuseUnchanged(t, s, subject)
		})
	}
}

func TestNormalizeOpeningChecksOwnerBeforeSync(t *testing.T) {
	f := newUpdateProgressFixture(t)
	normalizeTestAppend(t, &f, 1)
	normalizeTestPG(t, f.cell)
	subject := normalizeTestRead(t, normalizeTestScope(t, f.updateStore)).Subject
	updateHoldCheck(t, f.hold.Close())
	manifest, err := readManifest(t.Context(), f.cell.cfg.Root)
	updateHoldCheck(t, err)
	manifest.CreatedAt = manifest.CreatedAt.Add(time.Second)
	raw, err := json.Marshal(manifest)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.cell.path("manifest.json"), raw, 0o600))
	reopened := openUpdateStoreFixture(t, f.cell)
	if _, _, err := reopened.readUpdatePreparationSet(t.Context(), f.dir); err != nil || f.preparation.Owner.Evidence() == reopened.owner {
		t.Fatal("fixture did not isolate the change in stable owner evidence")
	}
	normalizeTestRefuseUnchanged(t, normalizeTestScope(t, reopened), subject)
}

func normalizeTestFinish(t *testing.T, s *updateCommandScope, want port.Opening, syncs *normalizeSyncCounts) {
	t.Helper()
	before, calls := updateHoldTree(t, s.store.cell), *syncs
	normalizeTestQuiet(t, s, want)
	if *syncs != calls {
		t.Fatal("quiet call synced the update")
	}
	updateHoldUnchanged(t, s.store.cell, before)
}

func normalizeTestReplay(t *testing.T, s *updateCommandScope, p updatePreparation, events int, prefix string) {
	t.Helper()
	cell := s.store.cell
	want := normalizeTestOpenWant(p, events, update.NextFenceAbsent)
	if got := normalizeTestRead(t, s); got != want {
		t.Fatalf("opening before replay = %+v, want %+v", got, want)
	}
	before := updateHoldTree(t, cell)
	syncs := normalizeTestSyncs(t)
	normalizeTestEffect(t, s, want.Subject)
	if *syncs != (normalizeSyncCounts{file: 1, journal: 1}) {
		t.Fatalf("first effect did not only sync the prefix: %+v", *syncs)
	}
	updateHoldUnchanged(t, cell, before)
	want.Prefix = update.NextExact
	if got := normalizeTestRead(t, s); got != want {
		t.Fatalf("opening after prefix sync = %+v, want %+v", got, want)
	}
	normalizeTestEffect(t, s, want.Subject)
	if *syncs != (normalizeSyncCounts{file: 3, journal: 2, store: 1}) {
		t.Fatalf("second effect did not publish and sync the fence: %+v", *syncs)
	}
	if got := updateLogContents(t, cell.path("journal", "maintenance.json")); got != string(updateMaintenanceBytes(p.Fence)) {
		t.Fatal("replayed fence did not retain the prepared bytes and time")
	}
	if got := updateLogContents(t, cell.path(repairLog)); got != prefix {
		t.Fatal("fence replay changed the authoritative prefix")
	}
	want.Fence = update.NextFenceExact
	normalizeTestFinish(t, s, want, syncs)
}

func TestNormalizeOpeningReplaysAbsentFence(t *testing.T) {
	t.Run("opening_line_only", func(t *testing.T) {
		s, p, idle := newUpdateOpenFixture(t)
		normalizeTestPG(t, s.cell)
		_, err := s.openUpdateLog(t.Context(), p, idle)
		updateHoldCheck(t, err)
		prefix := updateLogContents(t, s.cell.path(repairLog))
		closeUpdateOpenFixture(t, s)
		reopened := reopenUpdateOpenFixture(t, s.cell)
		normalizeTestReplay(t, normalizeTestScope(t, reopened), p.updatePreparation, 0, prefix)
	})
	t.Run("complete_line_1", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		normalizeTestPG(t, f.cell)
		prefix := normalizeTestAppend(t, &f, 1)
		f.updateStore = updateReapResume(t, f.updateStore)
		normalizeTestReplay(t, normalizeTestScope(t, f.updateStore), f.preparation, 1, prefix)
	})
	for _, row := range []struct {
		direction string
		events    int
	}{
		{updateTerminalAborted, 3},
		{updateTerminalCommitted, updateTxnEventLimit},
	} {
		t.Run(row.direction, func(t *testing.T) {
			f := normalizeTestRemovedFence(t, row.direction, row.events)
			normalizeTestPG(t, f.cell)
			terminal := updateLogContents(t, f.path)
			f.successor(t)
			normalizeTestReplay(t, normalizeTestScope(t, f.updateStore), f.preparation, row.events, f.prefix)
			if got := updateLogContents(t, f.path); got != terminal {
				t.Fatal("fence replay changed the protected terminal bytes")
			}
		})
	}
}

func normalizeTestTrim(t *testing.T, f updateProgressFixture, prefix, tail string, events int, fence update.NextFence) {
	t.Helper()
	path := f.cell.path(repairLog)
	repairSeed(t, f.cell, prefix+tail)
	s := normalizeTestScope(t, f.updateStore)
	want := normalizeTestOpenWant(f.preparation, events, fence)
	want.Suffix = update.NextExact
	if got := normalizeTestRead(t, s); got != want {
		t.Fatalf("observed torn opening = %+v, want %+v", got, want)
	}
	syncs := normalizeTestSyncs(t)
	normalizeTestEffect(t, s, want.Subject)
	if *syncs != (normalizeSyncCounts{file: 1, journal: 1}) || updateLogContents(t, path) != prefix {
		t.Fatal("first effect did not shorten and sync the journal exactly once")
	}
	want.Prefix, want.Suffix = update.NextExact, update.NextAbsent
	if got := normalizeTestRead(t, s); got != want {
		t.Fatalf("trimmed opening = %+v, want %+v", got, want)
	}
	normalizeTestEffect(t, s, want.Subject)
	total := normalizeSyncCounts{file: 3, journal: 2, store: 1}
	if fence == update.NextFenceUnsynced {
		total = normalizeSyncCounts{file: 2, journal: 3}
	}
	if *syncs != total || updateLogContents(t, path) != prefix {
		t.Fatal("second effect changed the corrected journal or skipped the fence sync")
	}
	want.Fence = update.NextFenceExact
	normalizeTestFinish(t, s, want, syncs)
}

func TestNormalizeOpeningTrimsTornEnd(t *testing.T) {
	for _, cut := range []struct {
		name string
		n    func(string) int
	}{
		{"first_byte", func(string) int { return 1 }},
		{"middle", func(line string) int { return len(line) / 2 }},
		{"before_lf", func(line string) int { return len(line) - 1 }},
	} {
		t.Run("line_1/"+cut.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			event := f.events[0]
			line := progressTestLine(event)
			f.seed(t, event, line, true)
			proposal := updateLogContents(t, f.path("event", 1))
			proof := updateLogContents(t, f.path("proof", 1))
			normalizeTestTrim(t, f, f.open, line[:cut.n(line)], 0, update.NextFenceAbsent)
			if updateLogContents(t, f.path("event", 1)) != proposal || updateLogContents(t, f.path("proof", 1)) != proof {
				t.Fatal("trimming changed the protected event or proof")
			}
		})
	}
	t.Run("line_3_with_fence", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		normalizeTestPG(t, f.cell)
		prefix := normalizeTestAppend(t, &f, 2)
		event := f.events[2]
		line := progressTestLine(event)
		f.seed(t, event, line, true)
		normalizeTestTrim(t, f, prefix, strings.TrimSuffix(line, "\n"), 2, update.NextFenceUnsynced)
	})
	t.Run("closing_line", func(t *testing.T) {
		f := normalizeTestRemovedFence(t, updateTerminalAborted, 3)
		normalizeTestPG(t, f.cell)
		record, raw := f.terminal(t)
		normalizeTestTrim(t, f.updateProgressFixture, f.prefix, strings.TrimSuffix(record.logSuffix().line, "\n"), 3, update.NextFenceAbsent)
		if updateLogContents(t, f.path) != string(raw) {
			t.Fatal("trimming changed the protected terminal record")
		}
	})
}

func TestNormalizeOpeningRejectsUnprovedTornClose(t *testing.T) {
	for _, row := range []string{"different_time", "standing_fence"} {
		t.Run(row, func(t *testing.T) {
			f := normalizeTestRemovedFence(t, updateTerminalAborted, 3)
			normalizeTestPG(t, f.cell)
			record, _ := f.terminal(t)
			repairSeed(t, f.cell, f.prefix+strings.TrimSuffix(record.logSuffix().line, "\n"))
			if row == "different_time" {
				record.At = record.At.Add(time.Second)
				raw := updateEvidenceTestJSON(t, record)
				updateHoldCheck(t, os.WriteFile(f.path, raw, 0o600))
				seen, _, err := readUpdateTerminal(t.Context(), f.path, f.preparation, f.events[2].link, "")
				if err != nil || seen != record {
					t.Fatal("the changed terminal record must be valid on its own")
				}
			} else {
				normalizeTestPutFence(t, f.updateProgressFixture, f.preparation.Fence)
			}
			normalizeTestRefuseUnchanged(t, normalizeTestScope(t, f.updateStore), port.Subject{})
		})
	}
}

func TestNormalizeOpeningLeavesUncountedFiles(t *testing.T) {
	t.Run("foreign_fence_with_zero_complete_lines", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		normalizeTestPG(t, f.cell)
		fence := f.preparation.Fence
		fence.Since = fence.Since.Add(time.Second)
		normalizeTestPutFence(t, f, fence)
		normalizeTestRefuseUnchanged(t, normalizeTestScope(t, f.updateStore), port.Subject{})
	})
	t.Run("damaged_event_1_before_fence", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		normalizeTestPG(t, f.cell)
		f.seed(t, f.events[0], progressTestLine(f.events[0]), true)
		path := f.path("event", 1)
		updateHoldCheck(t, os.WriteFile(path, []byte("damaged event"), 0o600))
		proof := updateLogContents(t, f.path("proof", 1))
		normalizeTestReplay(t, normalizeTestScope(t, f.updateStore), f.preparation, 0, f.open)
		if updateLogContents(t, path) != "damaged event" || updateLogContents(t, f.path("proof", 1)) != proof {
			t.Fatal("first event or proof changed during the fence replay")
		}
	})
	t.Run("orphan_proof_3_before_fence", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		normalizeTestPG(t, f.cell)
		prefix := normalizeTestAppend(t, &f, 2)
		f.seed(t, f.events[2], progressTestLine(f.events[2]), false)
		updateHoldCheck(t, os.Remove(f.cell.path("journal", "maintenance.json")))
		proof := updateLogContents(t, f.path("proof", 3))
		normalizeTestReplay(t, normalizeTestScope(t, f.updateStore), f.preparation, 2, prefix)
		if updateLogContents(t, f.path("proof", 3)) != proof {
			t.Fatal("orphan proof changed during the fence replay")
		}
	})
	t.Run("damaged_event_6_with_terminal", func(t *testing.T) {
		f := normalizeTestRemovedFence(t, updateTerminalAborted, 5)
		normalizeTestPG(t, f.cell)
		normalizeTestPutFence(t, f.updateProgressFixture, f.preparation.Fence)
		updateHoldCheck(t, os.WriteFile(f.updateProgressFixture.path("event", 6), []byte("damaged event"), 0o600))
		want := normalizeTestOpenWant(f.preparation, 5, update.NextFenceUnsynced)
		normalizeTestReadUnchanged(t, normalizeTestScope(t, f.updateStore), want)
	})
	for _, row := range []struct {
		name     string
		proposal bool
	}{
		{"orphan_proof_17", false},
		{"proposal_17", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			normalizeTestPG(t, f.cell)
			normalizeTestAppend(t, &f, 16)
			f.seed(t, f.events[16], progressTestLine(f.events[16]), row.proposal)
			want := normalizeTestOpenWant(f.preparation, 16, update.NextFenceUnsynced)
			normalizeTestReadUnchanged(t, normalizeTestScope(t, f.updateStore), want)
		})
	}
}
