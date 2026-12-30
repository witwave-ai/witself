//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func updateReapAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("expected the reaped name to be absent")
	}
}

func updateReapFileUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	if !bytes.Equal(got, want) {
		t.Fatal("reap changed retained file content")
	}
}

func updateReapPublishedFixture(t *testing.T, s *updateStore) (updatePreparation, string, []byte) {
	t.Helper()
	p := updateStorePreparationFixture(t, s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	dir := s.cell.path("journal", "updates", p.OperationID)
	raw, err := os.ReadFile(filepath.Join(dir, "preparation.json"))
	updateHoldCheck(t, err)
	return p, dir, raw
}

func updateReapResume(t *testing.T, s updateStore) updateStore {
	t.Helper()
	updateHoldCheck(t, s.hold.Close())
	return openUpdateStoreFixture(t, s.cell)
}

func TestUpdateReapWriterCuts(t *testing.T) {
	for cut, step := range []string{
		"counter_spent", "mkdir", "updates_sync", "temp_create", "partial_write",
		"full_write", "temp_sync", "temp_close", "preparation_rename", "operation_sync",
	} {
		t.Run(step, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p := updateStorePreparationFixture(t, &s)
			raw, err := s.updatePreparationBytes(p)
			updateHoldCheck(t, err)
			dir := s.cell.path("journal", "updates", p.OperationID)
			// Recreate the observable images of process death. The actual writer
			// removes its pending file on an ordinary error return.
			if cut >= 1 {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			}
			if cut >= 2 {
				updateHoldCheck(t, syncDirectory(filepath.Dir(dir)))
			}
			if cut >= 3 {
				pending, err := createPrivateTemp(dir)
				updateHoldCheck(t, err)
				if cut >= 4 {
					if cut == 4 {
						raw = raw[:len(raw)/2]
					}
					_, err = pending.Write(raw)
					updateHoldCheck(t, err)
				}
				if cut >= 6 {
					updateHoldCheck(t, pending.Sync())
				}
				// Death of the writer closes an open file descriptor, too.
				updateHoldCheck(t, pending.Close())
				if cut >= 8 {
					updateHoldCheck(t, publishPrivateFile(pending.Name(), filepath.Join(dir, "preparation.json")))
				}
				if cut >= 9 {
					updateHoldCheck(t, syncDirectory(dir))
				}
			}
			fresh := updateReapResume(t, s)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
			next, err := fresh.spendUpdateGeneration(t.Context(), p.Initial.Counter)
			updateHoldCheck(t, err)
			if next != p.Initial.Counter+1 {
				t.Fatal("reap reused the abandoned preparation's spent counter")
			}
		})
	}
}

func TestUpdateReapCounterWriterCuts(t *testing.T) {
	pendingCuts := []string{"temp_create", "full_write", "temp_sync", "temp_close"}
	publishedCuts := []string{"rename", "directory_sync", "readback"}
	for _, image := range []string{"first", "later"} {
		var cuts []string
		if image == "first" {
			cuts = []string{"updates_mkdir", "journal_sync"}
		}
		cuts = append(append(cuts, pendingCuts...), publishedCuts...)
		for _, cut := range cuts {
			t.Run(image+"/"+cut, func(t *testing.T) {
				s := newUpdateStoreFixture(t)
				wantRetained := 0
				if image == "later" {
					spent, err := s.spendUpdateGeneration(t.Context(), 0)
					updateHoldCheck(t, err)
					if spent != 2 {
						t.Fatal("fixture did not spend the first generation")
					}
					wantRetained = 2
				}
				updateHoldCheck(t, s.hold.Close())
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateReapCounterCutHelper$", "--", "update-reap-counter-cut", image, cut, s.cell.cfg.Root)
				cmd.Env = []string{"GORACE=atexit_sleep_ms=0", "TMPDIR=" + t.TempDir()}
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 73 {
					t.Fatalf("counter writer did not stop at the selected cut: %v\n%s", err, out)
				}

				dir := s.cell.path("journal", "updates")
				entries, err := os.ReadDir(dir)
				updateHoldCheck(t, err)
				var pending string
				for _, entry := range entries {
					if entry.Name() == "high-water.json" {
						continue
					}
					if pending != "" || !privateTempName(entry.Name()) {
						t.Fatal("counter writer left an unexpected private artifact")
					}
					pending = filepath.Join(dir, entry.Name())
				}
				if (pending != "") != slices.Contains(pendingCuts, cut) {
					t.Fatal("counter writer left the wrong pending image for the cut")
				}
				if slices.Contains(publishedCuts, cut) {
					wantRetained++
				}

				fresh := openUpdateStoreFixture(t, s.cell)
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				if pending != "" {
					updateReapAbsent(t, pending)
				}
				if wantRetained == 0 {
					updateReapAbsent(t, filepath.Join(dir, "high-water.json"))
				} else {
					assertUpdateStoreGeneration(t, fresh, wantRetained)
				}
				fresh = updateReapResume(t, fresh)
				next, err := fresh.spendUpdateGeneration(t.Context(), wantRetained)
				updateHoldCheck(t, err)
				if next != max(2, wantRetained+1) {
					t.Fatal("counter reap reused a spent value or skipped an unspent value")
				}
				assertUpdateStoreGeneration(t, fresh, next)
			})
		}
	}
}

func TestUpdateReapCounterCutHelper(t *testing.T) {
	args := os.Args
	if len(args) < 6 || args[len(args)-5] != "--" || args[len(args)-4] != "update-reap-counter-cut" {
		return
	}
	image, cut, root := args[len(args)-3], args[len(args)-2], args[len(args)-1]
	t.Setenv("WITSELF_HOME", t.TempDir())
	cell, err := New(Config{Root: root})
	updateHoldCheck(t, err)
	s := openUpdateStoreFixture(t, cell)
	old := syncFile
	t.Cleanup(func() { syncFile = old })
	synced := false
	syncFile = func(f *os.File) error {
		err := old(f)
		synced = err == nil
		if synced && cut == "temp_sync" {
			os.Exit(73)
		}
		return err
	}
	next := 1
	if image == "later" {
		next = 3
	}
	empty, published := 0, 0
	guard := func(context.Context, string) error {
		entries, err := os.ReadDir(cell.path("journal", "updates"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		updateHoldCheck(t, err)
		if len(entries) == 0 {
			empty++
			if cut == "updates_mkdir" && empty == 1 || cut == "journal_sync" && empty == 2 {
				os.Exit(73)
			}
			return nil
		}
		for _, entry := range entries {
			if !privateTempName(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			updateHoldCheck(t, err)
			if cut == "temp_create" && info.Size() == 0 ||
				cut == "full_write" && info.Size() > 0 && !synced ||
				cut == "temp_close" && synced {
				os.Exit(73)
			}
			return nil
		}
		raw, err := os.ReadFile(cell.path("journal", "updates", "high-water.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		updateHoldCheck(t, err)
		var retained updateCounter
		updateHoldCheck(t, json.Unmarshal(raw, &retained))
		if retained.Value == next {
			// The first guard precedes the directory sync, the next is the
			// cleanup guard and the last follows independent readback.
			published++
			if cut == "rename" && published == 1 || cut == "directory_sync" && published == 2 || cut == "readback" && published == 3 {
				os.Exit(73)
			}
		}
		return nil
	}
	s, err = s.underUpdateColdSource(updateColdSource{cell: cell, hold: s.hold, installationID: s.scope.InstallationID, hostSession: updateColdTestHost(guard)})
	updateHoldCheck(t, err)
	_, err = s.spendUpdateGeneration(t.Context(), 0)
	updateHoldCheck(t, err)
	t.Fatal("counter writer passed the selected cut")
}

func TestUpdateReapCounterPendingRefusesAmbiguity(t *testing.T) {
	for _, name := range []string{
		"second_pending", "foreign_name", "noncanonical_name", "out_of_range_name",
		"public_file", "symlink", "hard_link", "directory",
		"no_counter_extra", "no_counter_closed_update", "no_counter_standalone_intent",
		"open_update", "torn_journal", "competing_operation",
	} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			dir := s.cell.path("journal", "updates")
			withoutCounter := strings.HasPrefix(name, "no_counter_")
			if withoutCounter {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			} else {
				seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
			}
			path := filepath.Join(dir, ".pending-1234")
			switch name {
			case "foreign_name":
				path = filepath.Join(dir, ".pending-other")
			case "noncanonical_name":
				path = filepath.Join(dir, ".pending-01234")
			case "out_of_range_name":
				path = filepath.Join(dir, ".pending-4294967296")
			case "symlink":
				target := s.cell.path("journal", "source")
				updateHoldCheck(t, os.WriteFile(target, nil, 0o600))
				updateHoldCheck(t, os.Symlink(target, path))
			case "directory":
				updateHoldCheck(t, os.Mkdir(path, 0o700))
			}
			if name != "symlink" && name != "directory" {
				updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			}
			switch name {
			case "second_pending":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-4321"), nil, 0o600))
			case "public_file":
				updateHoldCheck(t, os.Chmod(path, 0o644))
			case "hard_link":
				updateHoldCheck(t, os.Link(path, s.cell.path("journal", "link")))
			case "no_counter_extra":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "current.json"), nil, 0o600))
			case "no_counter_closed_update":
				repairSeed(t, s.cell, journalUpdateTestClosed())
			case "no_counter_standalone_intent":
				updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "update-earlier.intent.json"), nil, 0o600))
			case "open_update":
				repairSeed(t, s.cell, journalUpdateTestOpen(journalUpdateTestID))
			case "torn_journal":
				repairSeed(t, s.cell, `{"operation":"update"`)
			case "competing_operation":
				repairSeed(t, s.cell, journalUpdateTestLine("stop", "operation", "started", ""))
			}
			fresh := updateReapResume(t, s)
			preserveUpdateReapHooks(t)
			removeUpdateReap = func(string) error {
				t.Fatal("ambiguous counter residue reached removal")
				return nil
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted ambiguous counter residue")
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("reap removed ambiguous counter residue")
			}
			if withoutCounter {
				if _, err := fresh.spendUpdateGeneration(t.Context(), 0); err != errUpdateHistoryMissing {
					t.Fatal("counter initialization accepted ambiguous residue")
				}
				updateReapAbsent(t, filepath.Join(dir, "high-water.json"))
			} else {
				assertUpdateStoreGeneration(t, fresh, 2)
			}
		})
	}
}

type updateReapForeignFileInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (info updateReapForeignFileInfo) Sys() any { return &info.stat }

func TestUpdateReapCounterPendingRejectsForeignUID(t *testing.T) {
	pending, err := createPrivateTemp(t.TempDir())
	updateHoldCheck(t, err)
	info, err := pending.Stat()
	updateHoldCheck(t, err)
	updateHoldCheck(t, pending.Close())
	if !privateUpdateLockFile(info) {
		t.Fatal("private pending file was not admitted for its owner")
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid ^= 1
	if privateUpdateLockFile(updateReapForeignFileInfo{info, stat}) {
		t.Fatal("counter pending file with a foreign UID was admitted")
	}
}

func TestUpdateReapCounterPendingRechecksBeforeRemoval(t *testing.T) {
	for _, name := range []string{"file_exchange", "lost_hold", "lost_hold_after_remove"} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
			path := s.cell.path("journal", "updates", ".pending-1234")
			raw := []byte("{")
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			old := s.cell.path("journal", "saved-pending")
			lock := s.cell.path(updateHoldOwnerFile)
			savedLock := s.cell.path("journal", "saved-lock")
			beforeUpdateReapRemove = func(string) {
				switch name {
				case "file_exchange":
					updateHoldCheck(t, os.Rename(path, old))
					updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
				case "lost_hold":
					updateHoldCheck(t, os.Rename(lock, savedLock))
				}
			}
			removeUpdateReap = func(path string) error {
				if name != "lost_hold_after_remove" {
					t.Fatal("changed counter residue or lost hold reached removal")
				}
				updateHoldCheck(t, os.Remove(path))
				updateHoldCheck(t, os.Rename(lock, savedLock))
				return nil
			}
			syncUpdateReap = func(string) error {
				t.Fatal("lost hold reached a counter removal sync")
				return nil
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted changed counter residue or a lost hold")
			}
			restore()
			if name == "file_exchange" {
				updateReapFileUnchanged(t, old, raw)
				updateReapFileUnchanged(t, path, raw)
			} else {
				updateHoldCheck(t, os.Rename(savedLock, lock))
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, path)
			assertUpdateStoreGeneration(t, fresh, 2)
		})
	}
}

func TestUpdateReapCounterPendingSettlesAbsence(t *testing.T) {
	for _, step := range []string{"removal_cut", "sync_cut", "reappearance", "different_pending"} {
		t.Run(step, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			dir := s.cell.path("journal", "updates")
			path := filepath.Join(dir, ".pending-1234")
			wantNext := 2
			if step == "reappearance" {
				updateReapPublishedFixture(t, &s)
				wantNext = 3
			} else {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			}
			updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			cut := errors.New("interrupted counter reap")
			removed, synced := false, false
			removeUpdateReap = func(got string) error {
				if got != path {
					t.Fatal("reap began another removal before proving counter residue was absent")
				}
				updateHoldCheck(t, os.Remove(got))
				removed = true
				if step == "removal_cut" {
					return cut
				}
				return nil
			}
			syncUpdateReap = func(path string) error {
				if path != dir || !removed {
					t.Fatal("counter reap synced the wrong parent or synced before removal")
				}
				updateHoldCheck(t, syncDirectory(path))
				synced = true
				if step == "sync_cut" {
					return cut
				}
				if step == "different_pending" {
					return os.WriteFile(filepath.Join(dir, ".pending-4321"), nil, 0o600)
				}
				return os.WriteFile(filepath.Join(dir, ".pending-1234"), nil, 0o600)
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !removed || synced != (step != "removal_cut") {
				t.Fatal("counter reap did not stop at the interrupted absence")
			}
			restore()
			fresh = updateReapResume(t, fresh)
			resynced := false
			syncUpdateReap = func(path string) error {
				resynced = path == dir
				return syncDirectory(path)
			}
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			if !resynced {
				t.Fatal("fresh holder did not sync the surviving counter directory")
			}
			updateReapAbsent(t, path)
			updateReapAbsent(t, filepath.Join(dir, ".pending-4321"))
			want, err := fresh.spendUpdateGeneration(t.Context(), 0)
			updateHoldCheck(t, err)
			if want != wantNext {
				t.Fatal("interrupted counter reap changed the next counter")
			}
		})
	}
}

func TestUpdateReapPreservesClosedHistory(t *testing.T) {
	s := newUpdateStoreFixture(t)
	closed, keep, contents := updateReapPublishedFixture(t, &s)
	later, laterDir, _ := updateReapPublishedFixture(t, &s)
	_, remove, _ := updateReapPublishedFixture(t, &s)
	end := journalUpdateTestStep("operation", "done")
	journal := journalUpdateTestOpen(closed.OperationID) + end +
		journalUpdateTestOpen(later.OperationID) + end +
		journalUpdateTestLine("stop", "operation", "started", "") +
		journalUpdateTestLine("stop", "operation", "done", "")
	repairSeed(t, s.cell, journal)
	pending := s.cell.path("journal", "updates", ".pending-1234")
	updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
	event := filepath.Join(laterDir, "events.jsonl")
	updateHoldCheck(t, os.WriteFile(event, []byte("retained"), 0o600))
	root := s.cell.path("reap-sentinel")
	updateHoldCheck(t, os.Mkdir(root, 0o700))
	outside := filepath.Join(root, "retained")
	updateHoldCheck(t, os.WriteFile(outside, []byte("retained"), 0o600))

	fresh := updateReapResume(t, s)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	if _, err := os.Lstat(keep); err != nil {
		t.Fatal("reap removed the preparation of an earlier closed operation")
	}
	updateReapFileUnchanged(t, filepath.Join(keep, "preparation.json"), contents)
	updateReapFileUnchanged(t, event, []byte("retained"))
	updateReapFileUnchanged(t, s.cell.path(repairLog), []byte(journal))
	updateReapFileUnchanged(t, outside, []byte("retained"))
	updateReapAbsent(t, remove)
	updateReapAbsent(t, pending)
	assertUpdateStoreGeneration(t, fresh, closed.Initial.Counter+2)
}

func TestUpdateReapStopsOnUnsettledLog(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p, dir, raw := updateReapPublishedFixture(t, &s)
	log := journalUpdateTestOpen("earlier-update") + journalUpdateTestStep("operation", "done")
	repairSeed(t, s.cell, log)
	fresh := updateReapResume(t, s)
	original := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = original })
	reached := false
	syncUpdateJournalDirectory = func(string) error {
		reached = true
		return errors.New("interrupted log settlement")
	}
	if err := fresh.reapUpdatePreparations(t.Context()); !reached || err == nil {
		t.Fatal("reap authorized removal without settling the complete journal")
	}
	updateReapFileUnchanged(t, filepath.Join(dir, "preparation.json"), raw)
	updateReapFileUnchanged(t, s.cell.path(repairLog), []byte(log))
	syncUpdateJournalDirectory = original
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapJournalRefusals(t *testing.T) {
	for _, row := range []struct {
		name    string
		journal func(string) string
	}{
		{"pending_update", journalUpdateTestOpen},
		{"pending_other_update", func(string) string { return journalUpdateTestOpen("other-update") }},
		{"competing_operation", func(string) string { return journalUpdateTestLine("stop", "operation", "started", "") }},
		{"torn_opener", func(id string) string { return strings.TrimSuffix(journalUpdateTestOpen(id), "\n") }},
		{"unreadable_history", func(string) string { return "{,}\n" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			repairSeed(t, s.cell, row.journal(p.OperationID))
			fresh := updateReapResume(t, s)
			view, err := fresh.readUpdateReapInventory(t.Context())
			if row.name == "pending_update" {
				if err != nil || len(view.folders) != 1 || !view.folders[0].opened {
					t.Fatal("inventory did not recognize the pending operation's opener")
				}
			} else if err == nil {
				t.Fatal("inventory classified an unopened folder without an idle, complete journal")
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap authorized a counter advance without an idle, complete journal")
			}
			updateReapFileUnchanged(t, filepath.Join(dir, "preparation.json"), raw)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapUnknownRefusesAll(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updatePreparation, string)
	}{
		{"foreign_name", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, "preparation.json")))
			updateHoldCheck(t, os.Rename(dir, dir+".foreign"))
		}},
		{"extra_event", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0o600))
		}},
		{"extra_proof", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "proof.json"), nil, 0o600))
		}},
		{"extra_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), nil, 0o600))
		}},
		{"only_event", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, "events.jsonl")))
		}},
		{"foreign_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, ".pending-foreign")))
		}},
		{"foreign_scope", func(t *testing.T, p updatePreparation, dir string) {
			p.Initial.Scope.InstallationID = "foreign-installation"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"foreign_owner", func(t *testing.T, p updatePreparation, dir string) {
			p.Owner.InstallationID = "foreign-installation"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"foreign_id", func(t *testing.T, p updatePreparation, dir string) {
			p.OperationID, p.Fence.OperationID = "update_aaaaaaaaaaaaaaaa", "update_aaaaaaaaaaaaaaaa"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"unspent_counter", func(t *testing.T, p updatePreparation, dir string) {
			p.Initial.Counter++
			p.Fence.Generation++
			writeUpdateReapFixture(t, dir, p)
		}},
		{"unreadable_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "preparation.json"), []byte("{,"), 0o600))
		}},
		{"noncanonical_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			path := filepath.Join(dir, "preparation.json")
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, append(raw, '\n'), 0o600))
		}},
		{"public_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Chmod(filepath.Join(dir, "preparation.json"), 0o644))
		}},
		{"public_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, ".pending-1")))
			updateHoldCheck(t, os.Chmod(filepath.Join(dir, ".pending-1"), 0o644))
		}},
		{"linked_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			from := filepath.Join(dir, "preparation.json")
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Rename(from, to))
			updateHoldCheck(t, os.Symlink(to, from))
		}},
		{"hard_linked_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			from := filepath.Join(dir, "preparation.json")
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Link(from, to))
		}},
		{"linked_directory", func(t *testing.T, _ updatePreparation, dir string) {
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Rename(dir, to))
			updateHoldCheck(t, os.Symlink(to, dir))
		}},
		{"public_directory", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Chmod(dir, 0o755))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			known := updateStorePreparationFixture(t, &s)
			// Ensure the unopened folder sorts before the unknown folder.
			known.OperationID = "update_2222222222222222"
			known.Fence.OperationID, s.operation = known.OperationID, known.OperationID
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), known))
			untouched := s.cell.path("journal", "updates", known.OperationID, "preparation.json")
			raw, err := os.ReadFile(untouched)
			updateHoldCheck(t, err)
			p := updateStorePreparationFixture(t, &s)
			p.OperationID = "update_zzzzzzzzzzzzzzzz"
			p.Fence.OperationID, s.operation = p.OperationID, p.OperationID
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
			dir := s.cell.path("journal", "updates", p.OperationID)
			row.change(t, p, dir)
			if row.name == "foreign_name" {
				dir += ".foreign"
			}
			fresh := updateReapResume(t, s)
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted an unknown artifact")
			}
			updateReapFileUnchanged(t, untouched, raw)
			if _, err := os.Lstat(dir); err != nil {
				t.Fatal("reap removed an unknown artifact")
			}
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func writeUpdateReapFixture(t *testing.T, dir string, p updatePreparation) {
	t.Helper()
	raw, err := json.Marshal(p)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "preparation.json"), raw, 0o600))
}

func TestUpdateReapMissingCounterDoesNotBecomeVirgin(t *testing.T) {
	for _, name := range []string{"empty", "pending", "preparation"} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			_, dir, _ := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			switch name {
			case "empty":
				updateHoldCheck(t, os.Remove(file))
			case "pending":
				updateHoldCheck(t, os.Rename(file, filepath.Join(dir, ".pending-1")))
			}
			counter := s.cell.path("journal", "updates", "high-water.json")
			updateHoldCheck(t, os.Remove(counter))
			fresh := updateReapResume(t, s)
			if fresh.canInitializeUpdateCounter(t.Context(), 0) {
				t.Fatal("counter initializer accepted a residue beside a missing counter")
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap authorized a counter advance with missing history")
			}
			if fresh.canInitializeUpdateCounter(t.Context(), 0) {
				t.Fatal("reap converted missing counter history to a virgin store")
			}
			if _, err := fresh.spendUpdateGeneration(t.Context(), 0); err != errUpdateHistoryMissing {
				t.Fatalf("missing counter after reap returned %v", err)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatal("reap removed proof of the missing counter's history")
			}
			updateReapAbsent(t, counter)
		})
	}
}

func TestUpdateReapCounterFloorCannotOwnFolder(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: 1})
	dir := s.cell.path("journal", "updates", "update_aaaaaaaaaaaaaaaa")
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	fresh := updateReapResume(t, s)
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
		t.Fatal("reap recognized an operation before the first counter spend")
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatal("reap removed a folder despite the unspent counter")
	}
	assertUpdateStoreGeneration(t, fresh, 1)
}

func preserveUpdateReapHooks(t *testing.T) func() {
	t.Helper()
	remove, sync, before := removeUpdateReap, syncUpdateReap, beforeUpdateReapRemove
	restore := func() {
		removeUpdateReap, syncUpdateReap, beforeUpdateReapRemove = remove, sync, before
	}
	t.Cleanup(restore)
	return restore
}

func TestUpdateReapSettlesEachFolder(t *testing.T) {
	s := newUpdateStoreFixture(t)
	_, first, _ := updateReapPublishedFixture(t, &s)
	p, second, _ := updateReapPublishedFixture(t, &s)
	if second < first {
		first, second = second, first
	}
	parent := filepath.Dir(first)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	firstSettled := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent {
			if _, err := os.Lstat(first); errors.Is(err, fs.ErrNotExist) {
				firstSettled = true
			}
		}
		return nil
	}
	beforeUpdateReapRemove = func(path string) {
		if path == filepath.Join(second, "preparation.json") && !firstSettled {
			t.Fatal("reap started a second folder before syncing the first removal")
		}
	}
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	restore()
	updateReapAbsent(t, first)
	updateReapAbsent(t, second)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapEveryRemovalCut(t *testing.T) {
	steps := []string{"remove_file", "sync_operation", "remove_operation", "sync_updates"}
	for _, image := range []string{"preparation", "pending"} {
		for cutoff, cut := range steps {
			t.Run(image+"/"+cut, func(t *testing.T) {
				s := newUpdateStoreFixture(t)
				p, dir, _ := updateReapPublishedFixture(t, &s)
				file := filepath.Join(dir, "preparation.json")
				if image == "pending" {
					pending := filepath.Join(dir, ".pending-1234")
					updateHoldCheck(t, os.Rename(file, pending))
					file = pending
				}
				parent := filepath.Dir(dir)
				fresh := updateReapResume(t, s)
				restore := preserveUpdateReapHooks(t)
				var seen []string
				cutError := errors.New("interrupted reap")
				observe := func(step string) error {
					seen = append(seen, step)
					if step == cut {
						return cutError
					}
					return nil
				}
				removeUpdateReap = func(path string) error {
					if err := os.Remove(path); err != nil {
						return err
					}
					switch path {
					case file:
						return observe("remove_file")
					case dir:
						return observe("remove_operation")
					default:
						t.Fatal("reap removed an unrelated name")
						return nil
					}
				}
				syncUpdateReap = func(path string) error {
					if err := syncDirectory(path); err != nil {
						return err
					}
					if path == dir {
						return observe("sync_operation")
					}
					if path == parent && slices.Contains(seen, "remove_operation") {
						return observe("sync_updates")
					}
					return nil
				}
				if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !slices.Equal(seen, steps[:cutoff+1]) {
					t.Fatalf("reap did not stop at the selected cut, steps = %v", seen)
				}
				updateReapAbsent(t, file)
				if cutoff >= 2 {
					updateReapAbsent(t, dir)
				} else if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
					t.Fatal("cut before folder removal did not leave an empty folder")
				}

				restore()
				fresh = updateReapResume(t, fresh)
				var freshSyncs []string
				syncUpdateReap = func(path string) error {
					freshSyncs = append(freshSyncs, path)
					return syncDirectory(path)
				}
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				restore()
				if !slices.Contains(freshSyncs, parent) {
					t.Fatal("fresh hold did not sync the updates directory to settle absence")
				}
				if cutoff < 2 && !slices.Contains(freshSyncs, dir) {
					t.Fatal("fresh hold removed an empty folder without syncing it")
				}
				updateReapAbsent(t, dir)
				assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
			})
		}
	}
}

func TestUpdateReapRechecksBeforeRemoval(t *testing.T) {
	for _, row := range []string{"file_exchange", "folder_exchange", "empty_folder_exchange", "lost_hold", "changed_store"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			saved := s.cell.path("journal", "saved")
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			reached := false
			beforeUpdateReapRemove = func(path string) {
				switch row {
				case "file_exchange":
					if path != file {
						return
					}
					updateHoldCheck(t, os.Rename(file, saved))
					updateHoldCheck(t, os.WriteFile(file, raw, 0o600))
				case "folder_exchange":
					if path != file {
						return
					}
					updateHoldCheck(t, os.Rename(dir, saved))
					updateHoldCheck(t, os.Mkdir(dir, 0o700))
					// Preserve the member's inode while changing the directory.
					updateHoldCheck(t, os.Rename(filepath.Join(saved, filepath.Base(file)), file))
				case "empty_folder_exchange", "lost_hold", "changed_store":
					if path != dir {
						return
					}
					updateReapAbsent(t, file)
					switch row {
					case "empty_folder_exchange":
						updateHoldCheck(t, os.Rename(dir, saved))
						updateHoldCheck(t, os.Mkdir(dir, 0o700))
					case "lost_hold":
						lock := s.cell.path(updateHoldOwnerFile)
						updateHoldCheck(t, os.Rename(lock, saved))
					case "changed_store":
						writeUpdateStoreFixtureOwner(t, s.cell, "different-installation")
					}
				}
				reached = true
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reached {
				t.Fatal("reap continued after a classified object or authority changed")
			}
			restore()
			if names, err := os.ReadDir(dir); err != nil || ((row == "file_exchange" || row == "folder_exchange") && len(names) != 1) {
				t.Fatal("reap removed an object after identity or authority changed")
			}
			switch row {
			case "file_exchange":
				updateReapFileUnchanged(t, saved, raw)
				updateReapFileUnchanged(t, file, raw)
			case "folder_exchange":
				updateReapFileUnchanged(t, file, raw)
			case "lost_hold":
				updateHoldCheck(t, os.Rename(saved, s.cell.path(updateHoldOwnerFile)))
			case "changed_store":
				writeUpdateStoreFixtureOwner(t, s.cell, "store-installation")
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapRechecksAfterStoreValidation(t *testing.T) {
	for _, row := range []string{"file_exchange", "folder_exchange"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			saved := s.cell.path("journal", "saved")
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			t.Cleanup(func() { s.cell.observeRootWalk = nil })
			checks, exchanged := 0, false
			beforeUpdateReapRemove = func(path string) {
				if path != file {
					return
				}
				s.cell.observeRootWalk = func(before bool) {
					if !before {
						return
					}
					checks++
					if checks != 2 {
						return
					}
					// The second store check follows that inventory's reading of
					// the folder. Keep the replacement's contents identical.
					if row == "file_exchange" {
						updateHoldCheck(t, os.Rename(file, saved))
						updateHoldCheck(t, os.WriteFile(file, raw, 0o600))
					} else {
						updateHoldCheck(t, os.Rename(dir, saved))
						updateHoldCheck(t, os.Mkdir(dir, 0o700))
						updateHoldCheck(t, os.Rename(filepath.Join(saved, filepath.Base(file)), file))
					}
					exchanged = true
				}
			}
			err := fresh.reapUpdatePreparations(t.Context())
			restore()
			s.cell.observeRootWalk = nil
			after, readErr := os.ReadFile(file)
			if !exchanged || err == nil || readErr != nil || !bytes.Equal(after, raw) {
				t.Fatal("reap accepted an exchange made during store revalidation")
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapProvesAbsenceAfterSync(t *testing.T) {
	s := newUpdateStoreFixture(t)
	_, dir, _ := updateReapPublishedFixture(t, &s)
	p, second, _ := updateReapPublishedFixture(t, &s)
	if second < dir {
		dir, second = second, dir
	}
	parent := filepath.Dir(dir)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	reappeared := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent && !reappeared {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
				reappeared = true
			}
		}
		return nil
	}
	// If another folder were started, the final inventory would no longer
	// observe the reappearance. This requires a proof at the first folder.
	beforeUpdateReapRemove = func(path string) {
		if path == filepath.Join(second, "preparation.json") && reappeared {
			updateHoldCheck(t, os.Remove(dir))
		}
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reappeared {
		t.Fatal("reap claimed success without proving the folder was still absent")
	}
	restore()
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	updateReapAbsent(t, second)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapRereadsEmptyInventory(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	parent := s.cell.path("journal", "updates")
	dir := filepath.Join(parent, p.OperationID)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	reappeared := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent && !reappeared {
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			reappeared = true
		}
		return nil
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reappeared {
		t.Fatal("reap relied on an empty inventory without rereading after sync")
	}
	restore()
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapDoesNotRemoveNestedNames(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p, dir, _ := updateReapPublishedFixture(t, &s)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	remove := removeUpdateReap
	inserted := filepath.Join(dir, "unclassified")
	removeUpdateReap = func(path string) error {
		if path == dir {
			updateHoldCheck(t, os.WriteFile(inserted, []byte("unclassified"), 0o600))
		}
		return remove(path)
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
		t.Fatal("folder removal accepted a member that was never classified")
	}
	restore()
	updateReapFileUnchanged(t, inserted, []byte("unclassified"))
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}
