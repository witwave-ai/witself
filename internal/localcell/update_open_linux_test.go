//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

const updateOpenTestInstallation = "lc_abcdefghijklmnop"

type updateOpenTestHost struct{ guard *lockfile.Guard }

func (h updateOpenTestHost) RevalidateHostSession(ctx context.Context, root string) error {
	return h.guard.RevalidateAt(ctx, root, updateHoldHostFile)
}

func updateOpenBoundStore(t *testing.T, c *Cell, marker *trust.InstallationHold, pair *UpdateHold) updateStore {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, updateHoldHostFile)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, guard.Close()) })
	s, err := newUpdateStore(t.Context(), c, pair)
	updateHoldCheck(t, err)
	s.installation = marker
	s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: pair, installationID: marker.ID(), hostSession: updateOpenTestHost{guard}})
	updateHoldCheck(t, err)
	return s
}

func newUpdateOpenStore(t *testing.T) updateStore {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, updateOpenTestInstallation)
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldHostFile), nil, 0o600))
	s := updateOpenBoundStore(t, c, marker, pair)
	seedUpdateReapIdleJournal(t, s)
	return s
}

func newUpdateOpenFixture(t *testing.T) (updateStore, updatePreparationInput, updateLog) {
	t.Helper()
	s := newUpdateOpenStore(t)
	input := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
	return s, input, updateLogObserve(t, s.cell)
}

func closeUpdateOpenFixture(t *testing.T, s updateStore) {
	t.Helper()
	updateHoldCheck(t, s.cold.hostSession.(updateOpenTestHost).guard.Close())
	updateHoldCheck(t, s.hold.Close())
	updateHoldCheck(t, s.installation.(*trust.InstallationHold).Close())
}

func reopenUpdateOpenFixture(t *testing.T, c *Cell) updateStore {
	t.Helper()
	marker, err := trust.HoldInstallation(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })
	pair, err := c.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	return updateOpenBoundStore(t, c, marker, pair)
}

type updateOpenEffectProbe struct {
	mu      sync.Mutex
	calls   []string
	writes  [][]byte
	write   func(*os.File, []byte) (int, error)
	barrier func(string, bool) error
	restore func()
}

func updateOpenEffects(t *testing.T, s *updateStore) *updateOpenEffectProbe {
	t.Helper()
	fileSync, directorySync, write := syncFile, syncUpdateJournalDirectory, writeUpdateOpenBytes
	p := &updateOpenEffectProbe{}
	p.restore = func() { syncFile, syncUpdateJournalDirectory, writeUpdateOpenBytes = fileSync, directorySync, write }
	t.Cleanup(p.restore)
	barrier := func(name string, sync func() error) error {
		p.mu.Lock()
		phase := "idle-"
		if len(p.writes) != 0 {
			phase = "open-"
		}
		name = phase + name
		p.calls = append(p.calls, name)
		p.mu.Unlock()
		if p.barrier != nil {
			if err := p.barrier(name, false); err != nil {
				return err
			}
		}
		if err := sync(); err != nil {
			return err
		}
		if p.barrier != nil {
			return p.barrier(name, true)
		}
		return nil
	}
	syncFile = func(f *os.File) error {
		if f.Name() != s.cell.path(repairLog) {
			t.Error("opener synchronized a different file")
		}
		return barrier("file", func() error { return fileSync(f) })
	}
	syncUpdateJournalDirectory = func(path string) error {
		if path != s.cell.path("journal") {
			t.Error("opener synchronized a different directory")
		}
		return barrier("directory", func() error { return directorySync(path) })
	}
	writeUpdateOpenBytes = func(f *os.File, raw []byte) (int, error) {
		p.mu.Lock()
		p.calls = append(p.calls, "write")
		p.writes = append(p.writes, bytes.Clone(raw))
		p.mu.Unlock()
		if f.Name() != s.cell.path(repairLog) {
			t.Error("opener wrote a different file")
		}
		if p.write != nil {
			return p.write(f, raw)
		}
		return write(f, raw)
	}
	return p
}

func assertUpdateOpenNoDerived(t *testing.T, c *Cell) {
	t.Helper()
	entries, err := os.ReadDir(c.path("journal"))
	updateHoldCheck(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "update-") {
			t.Fatal("protected update created a derived name in the outer journal directory")
		}
	}
}

func assertUpdateOpenHolderUnproved(t *testing.T, s updateStore, surviving string) {
	t.Helper()
	if s.hold.RevalidatePair(t.Context(), s.cell.cfg.Root) == nil {
		t.Error("publication uncertainty left the pair usable on live OPERATION")
	}
	// Give the independent writer a valid pending operation on the same pair;
	// the earlier torn or complete opener must not be what refuses this write.
	path, heldImage := s.cell.path(repairLog), s.cell.path("journal", "opener-cut-image")
	updateHoldCheck(t, os.Rename(path, heldImage))
	open := journalUpdateTestOpen(journalUpdateTestID)
	repairSeed(t, s.cell, open)
	progress := logTestAppend(journalUpdateTestStep("prepared", "started"))
	_, err := s.cell.changeUpdateLog(t.Context(), s.hold, updateLogObserve(t, s.cell), updateLogClosure{}, progress, nil)
	if err == nil || updateLogContents(t, path) != open {
		t.Error("publication uncertainty permitted an independent valid write on the same pair")
	}
	updateHoldCheck(t, os.Rename(heldImage, path))
	if updateLogContents(t, path) != surviving {
		t.Fatal("independent write trial did not preserve the surviving journal image")
	}
}

var updateOpenEffectOrder = []string{"idle-file", "idle-directory", "write", "open-file", "open-directory"}

func TestUpdateOpenBarrierCuts(t *testing.T) {
	for i, boundary := range updateOpenEffectOrder {
		if boundary == "write" {
			continue // A separate matrix exercises every short-write image.
		}
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/after_%t", boundary, after), func(t *testing.T) {
				s, input, idle := newUpdateOpenFixture(t)
				prefix := updateLogContents(t, s.cell.path(repairLog))
				p := updateOpenEffects(t, &s)
				p.barrier = func(name string, completed bool) error {
					if name == boundary && completed == after {
						return errors.New("injected opener sync cut")
					}
					return nil
				}
				if _, err := s.openUpdateLog(t.Context(), input, idle); err == nil {
					t.Fatal("an interrupted opener barrier was acknowledged")
				}
				p.restore()
				if !slices.Equal(p.calls, updateOpenEffectOrder[:i+1]) {
					t.Fatal("opener crossed or skipped the selected sync boundary")
				}
				surviving := updateLogContents(t, s.cell.path(repairLog))
				if i < 2 {
					if surviving != prefix {
						t.Fatal("idle settlement failure changed the journal")
					}
				} else if len(p.writes) != 1 || surviving != prefix+string(p.writes[0]) {
					t.Fatal("open settlement failure lost the exact written prefix")
				}
				assertUpdateOpenHolderUnproved(t, s, surviving)
				assertUpdateOpenNoDerived(t, s.cell)
				observation := "observe-open"
				if i < 2 {
					observation = "observe-idle"
				}
				runUpdateOpenSuccessor(t, s, input.OperationID, observation)
			})
		}
	}
}

func TestUpdateOpenAppendCuts(t *testing.T) {
	// Include the complete range of possible RFC3339Nano wire lengths.
	for cut := 0; cut <= len(journalUpdateTestOpen("update_aaaaaaaaaaaaaaaa"))+11; cut++ {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			s, input, idle := newUpdateOpenFixture(t)
			prefix := updateLogContents(t, s.cell.path(repairLog))
			p := updateOpenEffects(t, &s)
			var written int
			p.write = func(f *os.File, raw []byte) (int, error) {
				written = min(cut, len(raw)-1)
				return f.Write(raw[:written])
			}
			if _, err := s.openUpdateLog(t.Context(), input, idle); err == nil {
				t.Fatal("nil-error short write was acknowledged")
			}
			p.restore()
			if !slices.Equal(p.calls, updateOpenEffectOrder[:3]) || len(p.writes) != 1 ||
				!bytes.HasSuffix(p.writes[0], []byte{'\n'}) || bytes.Count(p.writes[0], []byte{'\n'}) != 1 {
				t.Fatal("short append was retried, synced, or split into multiple buffers")
			}
			surviving := prefix + string(p.writes[0][:written])
			if updateLogContents(t, s.cell.path(repairLog)) != surviving {
				t.Fatal("surviving short append differs from the exact written bytes")
			}
			assertUpdateOpenHolderUnproved(t, s, surviving)
			assertUpdateOpenNoDerived(t, s.cell)
			runUpdateOpenSuccessor(t, s, input.OperationID, "observe-short-"+strconv.Itoa(written))
		})
	}
}
func TestUpdateOpenWireAndReaders(t *testing.T) {
	s, input, _ := newUpdateOpenFixture(t)
	c := s.cell
	path := c.path(repairLog)
	const previous = "unrelated-closed"
	prefix := journalUpdateTestOpen(previous) + journalUpdateTestStep("operation", "done")
	repairSeed(t, c, prefix)
	seen := updateLogObserve(t, c)
	effects := updateOpenEffects(t, &s)
	earliest := time.Now()
	after, err := s.openUpdateLog(t.Context(), input, seen)
	updateHoldCheck(t, err)
	latest := time.Now()
	line := strings.TrimPrefix(updateLogContents(t, path), prefix)
	var fields struct {
		At time.Time `json:"at"`
	}
	updateHoldCheck(t, json.Unmarshal([]byte(line), &fields))
	if fields.At.Location() != time.UTC || fields.At.Before(earliest) || fields.At.After(latest) {
		t.Fatal("opening timestamp is not the current UTC time")
	}
	want := fmt.Sprintf("{\"operation\":\"update\",\"step\":\"operation\",\"state\":\"started\",\"at\":%q,\"update_id\":%q}\n",
		fields.At.Format(time.RFC3339Nano), input.OperationID)
	if line != want || updateLogContents(t, path) != prefix+want {
		t.Fatal("opening bytes differ from historical field order, ID, omitted cause, or LF")
	}
	if len(effects.writes) != 1 || string(effects.writes[0]) != want {
		t.Fatal("opener did not write the complete historical line in one call")
	}
	wantPending := Interruption{Operation: "update", Step: "operation"}
	strict := updateLogObserve(t, c)
	for _, log := range []updateLog{after, strict} {
		closed, found := log.history[input.OperationID]
		if !found || closed || !log.history[previous] || len(log.lines) != 0 || log.updateID != input.OperationID ||
			log.pending == nil || *log.pending != wantPending || log.competing || log.cleanup != nil || log.updateComplete ||
			log.tornTail || log.tail != "" || log.padding != 0 || log.length != int64(len(prefix+want)) ||
			log.length != log.durableBytes || log.digest != sha256.Sum256([]byte(prefix+want)) {
			t.Fatal("strict reader lost the issued open ID, earlier closed history, zero progress, or exact new prefix")
		}
	}
	ordinary, err := c.readJournal(t.Context())
	updateHoldCheck(t, err)
	if ordinary.pending == nil || *ordinary.pending != wantPending || ordinary.updateID != "" ||
		ordinary.updateState != "" || ordinary.updateMaxState != "" || ordinary.updateComplete {
		t.Fatal("ordinary reader lost the update interruption or exposed private update state")
	}
}

func openAdmissionCleanup(t *testing.T, c *Cell) {
	t.Helper()
	manifest, err := readManifest(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	data, err := openAdmissionCleanupBytes(manifest)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(c.path("manifest.json"), data, 0o600))
}

func openAdmissionCleanupBytes(manifest *Manifest) ([]byte, error) {
	manifest.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: manifest.CreatedAt}
	return json.Marshal(manifest)
}

func TestUpdateOpenRejectsNonIdleJournal(t *testing.T) {
	for _, name := range []string{
		"absent", "pending_update", "pending_ordinary", "cleanup_only", "torn_object",
		"torn_zero_fill", "fence", "unreadable_fence", "same_id_closed_behind_later_update",
	} {
		t.Run(name, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			c := s.cell
			path := c.path(repairLog)
			before := updateLogContents(t, path)
			fencePath := c.path("journal", "maintenance.json")
			open := journalUpdateTestOpen(input.OperationID)
			closeLine := journalUpdateTestStep("operation", "done")
			switch name {
			case "absent":
				updateHoldCheck(t, os.Remove(path))
			case "pending_update":
				repairSeed(t, c, before+journalUpdateTestOpen("different-open"))
			case "pending_ordinary":
				repairSeed(t, c, before+journalUpdateTestLine("start", "operation", "started", ""))
			case "cleanup_only":
				openAdmissionCleanup(t, c)
			case "torn_object":
				repairSeed(t, c, before+strings.TrimSuffix(open, "\n"))
			case "torn_zero_fill":
				repairSeed(t, c, before+open[:len(open)/2]+strings.Repeat("\x00", 4096))
			case "fence":
				updateHoldCheck(t, os.WriteFile(fencePath, updateMaintenanceBytes(input.Fence), 0o600))
			case "unreadable_fence":
				updateHoldCheck(t, os.WriteFile(fencePath, []byte("{"), 0o600))
			case "same_id_closed_behind_later_update":
				repairSeed(t, c, before+open+closeLine+journalUpdateTestOpen("later-closed")+closeLine)
			}
			if name != "absent" {
				seen = updateLogObserve(t, c)
			}
			if name == "same_id_closed_behind_later_update" &&
				(!seen.history[input.OperationID] || !seen.history["later-closed"] || seen.pending != nil || seen.updateID == input.OperationID) {
				t.Fatal("fixture did not hide the duplicate behind a later closed ID")
			}
			if name != "absent" {
				before = updateLogContents(t, path)
			}
			openAdmissionRefused(t, &s, input, seen)
			updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
			if name == "absent" {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("absent journal was created")
				}
			} else if updateLogContents(t, path) != before {
				t.Fatal("preliminary refusal changed an existing journal")
			}
		})
	}
}

func openAdmissionRefused(t *testing.T, s *updateStore, input updatePreparationInput, seen updateLog) {
	t.Helper()
	effects := updateOpenEffects(t, s)
	if after, err := s.openUpdateLog(t.Context(), input, seen); err == nil || after.nameFile != nil {
		t.Error("opener returned authority after preliminary refusal")
	}
	if len(effects.calls) != 0 || len(effects.writes) != 0 {
		t.Fatal("opener synced or attempted an append on preliminary refusal")
	}
}

func TestUpdateOpenRejectsChangedProtectedRecords(t *testing.T) {
	for i, name := range updatePreparationNames {
		for _, change := range []string{"changed", "removed"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				s, input, seen := newUpdateOpenFixture(t)
				dir := s.cell.path("journal", "updates", input.OperationID)
				path := filepath.Join(dir, name)
				switch change {
				case "changed":
					records, err := s.updatePreparationRecords(input.updatePreparation, input.plan, input.journal)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.WriteFile(path, append(records[i], ' '), 0o600))
				case "removed":
					updateHoldCheck(t, os.Remove(path))
				}
				openAdmissionRefused(t, &s, input, seen)
				updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
			})
		}
	}
	for _, row := range []string{"pending", "fourth_member", "coherent_other_plan", "different_input"} {
		t.Run(row, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			dir := s.cell.path("journal", "updates", input.OperationID)
			switch row {
			case "pending":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-"+updatePreparationName), nil, 0o600))
			case "fourth_member":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "unexpected"), nil, 0o600))
			case "coherent_other_plan", "different_input":
				other := input
				other.plan.IntentID = "different-intent"
				bindUpdatePlanFixture(t, &other.updatePreparation, other.plan, other.journal)
				records, err := s.updatePreparationRecords(other.updatePreparation, other.plan, other.journal)
				updateHoldCheck(t, err)
				if row == "different_input" {
					input = other
				} else {
					for i, name := range updatePreparationNames {
						updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), records[i], 0o600))
					}
					loaded, _, err := s.readUpdatePreparationSet(t.Context(), dir)
					updateHoldCheck(t, err)
					if loaded.BindingPlan == input.BindingPlan {
						t.Fatal("fixture did not publish the different authenticated preparation")
					}
				}
			}
			openAdmissionRefused(t, &s, input, seen)
			updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
		})
	}
}

type updateOpenWrappedPair struct{ *UpdateHold }

func TestUpdateOpenRejectsChangedAuthority(t *testing.T) {
	for _, row := range []string{
		"counter", "issuer", "operation", "owner", "preparation_owner", "scope", "root", "missing_installation", "lost_installation",
		"lost_pair", "lost_host_session", "no_cold_source", "cold_source_cell", "cold_source_pair",
		"cold_source_installation", "fresh_store", "fresh_pair", "publication_unproved",
	} {
		t.Run(row, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			c := s.cell
			switch row {
			case "counter":
				seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: s.issued + 1})
			case "issuer":
				s.issued++
			case "operation":
				s.operation = "different-operation"
			case "owner":
				manifest, err := readManifest(t.Context(), c.cfg.Root)
				updateHoldCheck(t, err)
				manifest.CreatedAt = manifest.CreatedAt.Add(time.Second)
				raw, err := json.Marshal(manifest)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(c.path("manifest.json"), raw, 0o600))
			case "preparation_owner":
				input.Owner.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
				records, err := s.updatePreparationRecords(input.updatePreparation, input.plan, input.journal)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(c.path("journal", "updates", input.OperationID, updatePreparationName), records[2], 0o600))
			case "scope":
				s.scope.InstallationID = "different-installation"
			case "root":
				s.scope.Root = filepath.Join(t.TempDir(), "other-root")
			case "missing_installation":
				s.installation = nil
			case "lost_installation":
				openAdmissionDisplace(t, c.path(updateHoldMarker))
			case "lost_pair":
				openAdmissionDisplace(t, c.path(updateHoldOwnerFile))
			case "lost_host_session":
				openAdmissionDisplace(t, c.path(updateHoldHostFile))
			case "no_cold_source":
				s.cold = nil
			case "cold_source_cell":
				s.cold.cell = &Cell{cfg: c.cfg}
			case "cold_source_pair":
				s.cold.hold = updateOpenWrappedPair{s.hold}
			case "cold_source_installation":
				s.cold.installationID = "different-installation"
			case "fresh_pair":
				closeUpdateOpenFixture(t, s)
				s = reopenUpdateOpenFixture(t, c)
			case "fresh_store":
				fresh, err := newUpdateStore(t.Context(), c, s.hold)
				updateHoldCheck(t, err)
				fresh.installation = s.installation
				fresh, err = fresh.underUpdateColdSource(updateColdSource{c, s.hold, s.scope.InstallationID, s.cold.hostSession})
				updateHoldCheck(t, err)
				s = fresh
			case "publication_unproved":
				s.hold.MarkPublicationUnproved()
				updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
			}
			if (row == "fresh_pair" || row == "fresh_store") && !s.checkUpdateStore(t.Context()) {
				t.Fatal("fresh holder could not validate its real holds")
			}
			openAdmissionRefused(t, &s, input, seen)
		})
	}
}

func openAdmissionDisplace(t *testing.T, path string) {
	t.Helper()
	updateHoldCheck(t, os.Rename(path, path+".displaced"))
}

func openAdmissionExchange(t *testing.T, path string) {
	t.Helper()
	updateHoldCheck(t, openAdmissionExchangeFile(path))
}

func openAdmissionExchangeFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := os.Rename(path, path+".displaced"); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(path, info.ModTime(), info.ModTime())
}

func openAdmissionReplacePrefix(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	updateHoldCheck(t, err)
	before := updateLogContents(t, path)
	after := strings.Replace(before, "2026-", "2027-", 1)
	if len(before) != len(after) || before == after {
		t.Fatal("fixture did not make a same-length journal prefix change")
	}
	updateHoldCheck(t, os.WriteFile(path, []byte(after), 0o600))
	updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	current, err := os.Lstat(path)
	updateHoldCheck(t, err)
	if !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) {
		t.Fatal("fixture did not preserve inode and mtime of changed prefix")
	}
}

func TestUpdateOpenRejectsJournalExchangeAtBoundaries(t *testing.T) {
	for _, phase := range []string{"before_settlement", "before_append", "after_append"} {
		for _, mutation := range []string{"file", "name", "directory", "same_length_prefix", "public_mode", "hard_link"} {
			t.Run(phase+"/"+mutation, func(t *testing.T) {
				s, input, seen := newUpdateOpenFixture(t)
				c := s.cell
				path := c.path(repairLog)
				mutate := func() {
					switch mutation {
					case "file":
						openAdmissionExchange(t, path)
					case "name":
						openAdmissionDisplace(t, path)
						updateHoldCheck(t, os.Symlink(filepath.Base(path)+".displaced", path))
					case "directory":
						dir := c.path("journal")
						openAdmissionDisplace(t, dir)
						updateHoldCheck(t, os.Mkdir(dir, 0o700))
						for _, entry := range []string{"operations.jsonl", "updates"} {
							updateHoldCheck(t, os.Rename(filepath.Join(dir+".displaced", entry), filepath.Join(dir, entry)))
						}
					case "same_length_prefix":
						openAdmissionReplacePrefix(t, path)
					case "public_mode":
						updateHoldCheck(t, os.Chmod(path, 0o644))
					case "hard_link":
						updateHoldCheck(t, os.Link(path, path+".linked"))
					}
				}
				effects := updateOpenEffects(t, &s)
				mutated := false
				switch phase {
				case "before_settlement":
					mutate()
					mutated = true
				case "before_append", "after_append":
					at := "idle-directory"
					if phase == "after_append" {
						at = "open-directory"
					}
					effects.barrier = func(phase string, after bool) error {
						if phase == at && after {
							mutate()
							mutated = true
						}
						return nil
					}
				}
				if after, err := s.openUpdateLog(t.Context(), input, seen); err == nil || after.nameFile != nil || !mutated {
					t.Error("opener accepted an exchanged file, directory, or journal prefix")
				}
				want := 0
				if phase == "after_append" {
					want = 1
				}
				if len(effects.writes) != want || phase == "before_settlement" && len(effects.calls) != 0 {
					t.Fatal("opener reached an effect past the damaged observation")
				}
			})
		}
	}
}

func TestUpdateOpenRechecksPreparationAndFenceAfterIdleSync(t *testing.T) {
	names := slices.Concat(updatePreparationNames[:], []string{"operation_directory", "updates_directory", "fence", "unreadable_fence", "cleanup", "counter"})
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			c := s.cell
			before := updateLogContents(t, c.path(repairLog))
			effects := updateOpenEffects(t, &s)
			effects.barrier = func(phase string, after bool) error {
				if phase != "idle-directory" || !after {
					return nil
				}
				switch name {
				case "fence":
					updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), updateMaintenanceBytes(input.Fence), 0o600))
				case "unreadable_fence":
					updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), []byte("{"), 0o600))
				case "cleanup":
					openAdmissionCleanup(t, c)
				case "counter":
					seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: s.issued + 1})
				case "operation_directory", "updates_directory":
					dir := c.path("journal", "updates", input.OperationID)
					entries := updatePreparationNames[:]
					if name == "updates_directory" {
						dir = filepath.Dir(dir)
						entries = []string{input.OperationID, "high-water.json"}
					}
					openAdmissionDisplace(t, dir)
					updateHoldCheck(t, os.Mkdir(dir, 0o700))
					for _, entry := range entries {
						updateHoldCheck(t, os.Rename(filepath.Join(dir+".displaced", entry), filepath.Join(dir, entry)))
					}
				default:
					openAdmissionExchange(t, c.path("journal", "updates", input.OperationID, name))
					// Keep only the three final names so the exchange is visible
					// through the recorded inode, even though the bytes match.
					updateHoldCheck(t, os.Remove(c.path("journal", "updates", input.OperationID, name+".displaced")))
				}
				return nil
			}
			if after, err := s.openUpdateLog(t.Context(), input, seen); err == nil || after.nameFile != nil {
				t.Error("opener returned authority after preparation, fence, or cleanup changed")
			}
			if len(effects.writes) != 0 || updateLogContents(t, c.path(repairLog)) != before {
				t.Fatal("opener did not recheck changed evidence before attempting the append")
			}
		})
	}
}

func TestUpdateOpenRechecksAfterStoreRevalidation(t *testing.T) {
	for _, change := range []string{"protected_member", "counter", "cleanup", "fence"} {
		t.Run(change, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			c := s.cell
			before := updateLogContents(t, c.path(repairLog))
			effects := updateOpenEffects(t, &s)
			var armed, changed bool
			effects.barrier = func(phase string, after bool) error {
				if phase == "idle-directory" && after {
					armed = true
				}
				return nil
			}
			installation := s.installation
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				if armed {
					armed, changed = false, true
					switch change {
					case "protected_member":
						plan := c.path("journal", "updates", input.OperationID, updatePlanName)
						openAdmissionExchange(t, plan)
						updateHoldCheck(t, os.Remove(plan+".displaced"))
					case "counter":
						counter := c.path("journal", "updates", "high-water.json")
						openAdmissionDisplace(t, counter)
						seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: s.issued + 1})
						updateHoldCheck(t, os.Remove(counter+".displaced"))
					case "cleanup":
						openAdmissionCleanup(t, c)
					case "fence":
						updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), updateMaintenanceBytes(input.Fence), 0o600))
					}
				}
				return installation.RevalidateInstallation(ctx, root)
			})
			got, err := s.openUpdateLog(t.Context(), input, seen)
			if !changed {
				t.Fatal("opener did not reach the final pre-append store revalidation")
			}
			if err == nil || got.nameFile != nil || len(effects.writes) != 0 || updateLogContents(t, c.path(repairLog)) != before {
				t.Fatal("opener attempted an append after evidence changed during store revalidation")
			}
		})
	}
}

func TestUpdateOpenRejectsChangesDuringPreAppendRecordsRead(t *testing.T) {
	for _, mutation := range []string{"fence", "cleanup", "protected_member"} {
		t.Run(mutation, func(t *testing.T) {
			s, input, seen := newUpdateOpenFixture(t)
			c := s.cell
			before := updateLogContents(t, c.path(repairLog))
			prep := c.path("journal", "updates", input.OperationID, updatePreparationName)
			mutate := func() error {
				switch mutation {
				case "fence":
					return os.WriteFile(c.path("journal", "maintenance.json"), updateMaintenanceBytes(input.Fence), 0o600)
				case "cleanup":
					manifest, err := readManifest(t.Context(), c.cfg.Root)
					if err != nil {
						return err
					}
					data, err := openAdmissionCleanupBytes(manifest)
					if err != nil {
						return err
					}
					return os.WriteFile(c.path("manifest.json"), data, 0o600)
				default:
					replacement := c.path("journal", "replacement-preparation")
					if err := os.WriteFile(replacement, []byte("{"), 0o600); err != nil {
						return err
					}
					return os.Rename(replacement, prep)
				}
			}
			effects := updateOpenEffects(t, &s)
			var finish func()
			effects.barrier = func(phase string, after bool) error {
				if phase != "idle-directory" || !after {
					return nil
				}
				// The next preparation read occurs after the idle journal
				// reread. Pause it with a lease on the actual record.
				finish = openAdmissionAtLease(t, prep, mutate)
				return nil
			}
			after, err := s.openUpdateLog(t.Context(), input, seen)
			if err == nil || after.nameFile != nil || len(effects.writes) != 0 || updateLogContents(t, c.path(repairLog)) != before {
				t.Error("opener attempted an append after evidence changed during the preparation read")
			}
			if finish == nil {
				t.Fatal("opener did not reach the leased preparation read")
			}
			finish()
		})
	}
}

func TestUpdateOpenRevalidatesAtLeasedPreparation(t *testing.T) {
	for _, phase := range []string{"before_first_sync", "before_append"} {
		for _, lost := range []string{updateHoldMarker, updateHoldOwnerFile, updateHoldHostFile, "journal_name"} {
			t.Run(phase+"/"+lost, func(t *testing.T) {
				s, input, seen := newUpdateOpenFixture(t)
				c := s.cell
				before := updateLogContents(t, c.path(repairLog))
				prep := c.path("journal", "updates", input.OperationID, updatePreparationName)
				lose := func() error {
					if lost == "journal_name" {
						return openAdmissionExchangeFile(c.path(repairLog))
					}
					return os.Rename(c.path(lost), c.path(lost+".displaced"))
				}
				effects := updateOpenEffects(t, &s)
				var finish func()
				wantEvents := 0
				if phase == "before_first_sync" {
					finish = openAdmissionAtLease(t, prep, lose)
				} else {
					wantEvents = 2
					effects.barrier = func(name string, after bool) error {
						if name == "idle-directory" && after {
							finish = openAdmissionAtLease(t, prep, lose)
						}
						return nil
					}
				}
				got, err := s.openUpdateLog(t.Context(), input, seen)
				if err == nil || got.nameFile != nil || len(effects.calls) != wantEvents || len(effects.writes) != 0 ||
					updateLogContents(t, c.path(repairLog)) != before {
					t.Error("opener attempted an effect after a hold or journal name changed during the leased preparation read")
				}
				if finish == nil {
					t.Fatal("opener did not reach the leased preparation read")
				}
				finish()
			})
		}
	}
}

func TestUpdateOpenRevalidatesHoldAfterLeasedFinalRead(t *testing.T) {
	s, input, seen := newUpdateOpenFixture(t)
	c := s.cell
	effects := updateOpenEffects(t, &s)
	var finish func()
	effects.barrier = func(name string, after bool) error {
		if name == "open-directory" && after {
			// The strict final reread checks cleanup in this manifest after
			// parsing the complete line. Lose the actual host hold there.
			finish = openAdmissionAtLease(t, c.path("manifest.json"), func() error {
				return os.Rename(c.path(updateHoldHostFile), c.path(updateHoldHostFile+".displaced"))
			})
		}
		return nil
	}
	got, err := s.openUpdateLog(t.Context(), input, seen)
	if err == nil || got.nameFile != nil {
		t.Error("opener returned final evidence after losing the host hold during the final reread")
	}
	if finish == nil {
		t.Fatal("opener did not reach the final reread")
	}
	finish()
	if !slices.Equal(effects.calls, []string{"idle-file", "idle-directory", "write", "open-file", "open-directory"}) ||
		s.hold.RevalidatePair(t.Context(), s.scope.Root) == nil {
		t.Fatal("final-reread failure did not leave exactly one opener and permanently end the hold")
	}
	surviving := updateLogObserve(t, c)
	if surviving.updateID != input.OperationID || surviving.pending == nil || surviving.tornTail {
		t.Fatal("final-reread failure lost the complete surviving opener")
	}
}

func openAdmissionAtLease(t *testing.T, path string, mutate func() error) func() {
	t.Helper()
	lease := leaseTaken(t, &writerLease{lease: unix.F_WRLCK}, path)
	t.Cleanup(lease.close)
	stop := make(chan struct{})
	outcome := make(chan error, 1)
	go func() {
		defer lease.release()
		poll := time.NewTicker(time.Millisecond)
		defer poll.Stop()
		for {
			if lease.broken() {
				outcome <- mutate()
				return
			}
			select {
			case <-stop:
				outcome <- errors.New("opener passed the proof without breaking its lease")
				return
			case <-poll.C:
			}
		}
	}()
	return func() {
		close(stop)
		select {
		case err := <-outcome:
			updateHoldCheck(t, err)
		case <-time.After(time.Second):
			t.Fatal("opener did not reach the leased read")
		}
	}
}

type updateOpenWorkCut struct {
	context.Context
	cancel context.CancelFunc
	cutAt  int
	checks int
}

func (w *updateOpenWorkCut) Err() error {
	w.checks++
	if w.checks == w.cutAt {
		w.cancel()
	}
	return w.Context.Err()
}

func TestUpdateOpenWorkAdmission(t *testing.T) {
	newWork := func(t *testing.T) *updateOpenWorkCut {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		return &updateOpenWorkCut{Context: ctx, cancel: cancel}
	}
	var lastWorkCheck int
	t.Run("uninterrupted", func(t *testing.T) {
		s, input, idle := newUpdateOpenFixture(t)
		p := updateOpenEffects(t, &s)
		work := newWork(t)
		p.barrier = func(name string, after bool) error {
			if name == "idle-file" && !after {
				lastWorkCheck = work.checks
			}
			return nil
		}
		_, err := s.openUpdateLog(WithUpdateOperation(work, t.Context()), input, idle)
		updateHoldCheck(t, err)
		if lastWorkCheck == 0 {
			t.Fatal("fixture never observed admission on WORK")
		}
	})
	t.Run("end_at_admission", func(t *testing.T) {
		if lastWorkCheck == 0 {
			t.Skip("control is required to locate the admission boundary")
		}
		s, input, idle := newUpdateOpenFixture(t)
		p := updateOpenEffects(t, &s)
		work := newWork(t)
		work.cutAt = lastWorkCheck
		_, err := s.openUpdateLog(WithUpdateOperation(work, t.Context()), input, idle)
		if err == nil || len(p.calls) != 0 {
			t.Fatal("WORK ended at admission but a publication effect was attempted")
		}
		if s.hold.RevalidatePair(t.Context(), s.cell.cfg.Root) != nil {
			t.Fatal("WORK cancellation before admission invalidated the live pair")
		}
	})
	t.Run("end_during_write", func(t *testing.T) {
		s, input, idle := newUpdateOpenFixture(t)
		p := updateOpenEffects(t, &s)
		work := newWork(t)
		p.write = func(f *os.File, raw []byte) (int, error) {
			work.cancel()
			return f.Write(raw)
		}
		after, err := s.openUpdateLog(WithUpdateOperation(work, t.Context()), input, idle)
		if err != nil || after.updateID != input.OperationID || !slices.Equal(p.calls, updateOpenEffectOrder) {
			t.Fatal("WORK cancellation interrupted the admitted write and OPERATION proof")
		}
	})
}

func TestUpdateOpenLostAuthority(t *testing.T) {
	for _, loss := range []string{"operation", "pair", "installation", "host"} {
		for i, boundary := range updateOpenEffectOrder {
			t.Run(loss+"/"+boundary, func(t *testing.T) {
				s, input, idle := newUpdateOpenFixture(t)
				p := updateOpenEffects(t, &s)
				operation, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				end := func() {
					switch loss {
					case "operation":
						cancel()
					case "pair":
						updateHoldCheck(t, s.hold.Close())
					case "installation":
						updateHoldCheck(t, s.installation.(*trust.InstallationHold).Close())
					case "host":
						updateHoldCheck(t, s.cold.hostSession.(updateOpenTestHost).guard.Close())
					}
				}
				p.barrier = func(name string, after bool) error {
					if name == boundary && after {
						end()
					}
					return nil
				}
				if boundary == "write" {
					p.write = func(f *os.File, raw []byte) (int, error) {
						n, err := f.Write(raw)
						end()
						return n, err
					}
				}
				if _, err := s.openUpdateLog(WithUpdateOperation(t.Context(), operation), input, idle); err == nil {
					t.Fatal("opener acknowledged a result with lost OPERATION or hold")
				}
				if !slices.Equal(p.calls, updateOpenEffectOrder[:i+1]) {
					t.Fatal("opener attempted the next effect after loss of authority")
				}
				p.restore()
				assertUpdateOpenHolderUnproved(t, s, updateLogContents(t, s.cell.path(repairLog)))
			})
		}
	}
}

func TestUpdateOpenExcludesExistingLogWriter(t *testing.T) {
	for _, boundary := range []string{"idle-file", "open-directory"} {
		t.Run(boundary, func(t *testing.T) {
			s, input, idle := newUpdateOpenFixture(t)
			p := updateOpenEffects(t, &s)
			entered := make(chan struct{})
			resume := make(chan struct{})
			opened := make(chan error, 1)
			var blockFirst sync.Once
			p.barrier = func(name string, after bool) error {
				if name == boundary && !after {
					first := false
					blockFirst.Do(func() { first = true })
					if first {
						close(entered)
						<-resume
					}
				}
				return nil
			}
			go func() {
				_, err := s.openUpdateLog(t.Context(), input, idle)
				opened <- err
			}()
			select {
			case <-entered:
			case <-opened:
				t.Fatal("opener did not reach the contention boundary")
			case <-time.After(5 * time.Second):
				close(resume)
				<-opened
				t.Fatal("timed out waiting for the first journal writer")
			}
			defer func() {
				close(resume)
				updateHoldCheck(t, <-opened)
				if !slices.Equal(p.calls, updateOpenEffectOrder) {
					t.Error("competing writer reached an effect on the reserved pair")
				}
			}()
			competing := updateLogObserve(t, s.cell)
			if _, err := s.cell.settleUpdateLog(t.Context(), s.hold, competing, updateLogSuffix{}, &s); err == nil {
				t.Fatal("an existing journal writer obtained the opener's reserved pair")
			}
		})
	}
}

func TestUpdateOpenPreparationCutsStayPrivate(t *testing.T) {
	type cut struct{ file, effect string }
	cuts := []cut{{"", "spend"}, {"", "mkdir"}, {"", "parent-sync"}, {"", "complete-set"}}
	for _, name := range updatePreparationNames {
		for _, effect := range []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
			cuts = append(cuts, cut{name, effect})
		}
	}
	for _, point := range cuts {
		t.Run(strings.TrimPrefix(point.file+"/"+point.effect, "/"), func(t *testing.T) {
			s := newUpdateOpenStore(t)
			old, retained, oldBytes := updateReapPublishedFixture(t, &s)
			before := updateLogContents(t, s.cell.path(repairLog)) + journalUpdateTestOpen(old.OperationID) + journalUpdateTestStep("operation", "done")
			repairSeed(t, s.cell, before)
			input := updateStorePreparationFixture(t, &s)
			dir := s.cell.path("journal", "updates", input.OperationID)
			switch point.effect {
			case "spend":
			case "complete-set":
				updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
			default:
				saved := afterUpdatePreparationEffect
				t.Cleanup(func() { afterUpdatePreparationEffect = saved })
				reached := false
				afterUpdatePreparationEffect = func(file, effect string) error {
					if point != (cut{file, effect}) {
						return nil
					}
					reached = true
					return errUpdateStoreRecord
				}
				if err := s.publishUpdatePreparation(t.Context(), input); err == nil || !reached {
					t.Fatal("preparation did not stop at the selected private effect")
				}
				afterUpdatePreparationEffect = saved
			}
			assertUpdateOpenNoDerived(t, s.cell)
			ordinary, err := s.cell.readJournal(t.Context())
			if err != nil || ordinary.pending != nil || ordinary.tornTail {
				t.Fatal("ordinary journal reader treated unopened preparation as an interruption")
			}
			closeUpdateOpenFixture(t, s)
			fresh := reopenUpdateOpenFixture(t, s.cell)
			idle := updateLogObserve(t, fresh.cell)
			if idle.absent || !idle.updateReapIdle() {
				t.Fatal("positive reap case did not establish strict idle history")
			}
			if point.effect == "complete-set" {
				restore := preserveUpdateReapHooks(t)
				reached := false
				removeUpdateReap = func(path string) error {
					err := os.Remove(path)
					if err == nil && path == filepath.Join(dir, updatePreparationName) {
						reached = true
						return errUpdateStoreRecord
					}
					return err
				}
				if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reached {
					t.Fatal("second cut did not interrupt reap after an actual removal")
				}
				restore()
				assertUpdateOpenNoDerived(t, fresh.cell)
				closeUpdateOpenFixture(t, fresh)
				fresh = reopenUpdateOpenFixture(t, s.cell)
			}
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			updateReapFileUnchanged(t, filepath.Join(retained, updatePreparationName), oldBytes)
			if updateLogContents(t, fresh.cell.path(repairLog)) != before {
				t.Fatal("reap changed the outer journal or earlier opened history")
			}
			assertUpdateStoreGeneration(t, fresh, input.Initial.Counter)
			assertUpdateOpenNoDerived(t, fresh.cell)
			next, err := fresh.spendUpdateGeneration(t.Context(), input.Initial.Counter)
			updateHoldCheck(t, err)
			if next != input.Initial.Counter+1 {
				t.Fatal("fresh command reused the unopened preparation's spent value")
			}
		})
	}
}

func updateOpenProgressEvent(input updatePreparation) updateTxnEvent {
	event := updateTxnFixture(1).progress.entries[0]
	event.subject.key = updateTxnKey{input.Initial.Scope.InstallationID, input.OperationID, input.Initial.Counter}
	event.subject.owner = input.updateTxnOwner()
	event.proof = ""
	return event
}

func TestUpdateOpenFirstProgressAndFence(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, updateOpenTestInstallation)
	updateHoldCheck(t, trust.WithUpdateSession(t.Context(), marker, pair, updateOpenTestInstallation, func(session trust.UpdateSession, _ trust.TrustState) error {
		s, err := newUpdateStore(t.Context(), c, pair)
		updateHoldCheck(t, err)
		s.installation = marker
		s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: pair, installationID: marker.ID(), hostSession: session.HostSession})
		updateHoldCheck(t, err)
		seedUpdateReapIdleJournal(t, s)
		input := updateStorePreparationFixture(t, &s)
		updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
		_, err = s.openUpdateLog(t.Context(), input, updateLogObserve(t, c))
		updateHoldCheck(t, err)
		event := updateOpenProgressEvent(input.updatePreparation)
		line := progressTestLine(event)
		kind, body := progressTestBody(1)
		derived := c.updateRecordPath(input.OperationID)
		updateHoldCheck(t, os.WriteFile(derived, []byte("{}"), 0o600))
		if err := s.appendUpdateProgress(t.Context(), event, line, kind, body, updateFenceAcknowledgment{}); err == nil {
			t.Fatal("stray conflicting derived file allowed progress")
		}
		updateHoldCheck(t, os.Remove(derived))
		updateHoldCheck(t, s.appendUpdateProgress(t.Context(), event, line, kind, body, updateFenceAcknowledgment{}))
		log := updateLogObserve(t, c)
		if len(log.lines) != 1 || log.lines[0] != line {
			t.Fatal("uninterrupted issuer did not append the exact first progress line")
		}
		updateHoldCheck(t, s.publishUpdateMaintenance(t.Context(), input.updatePreparation, log))
		fence, err := c.readMaintenanceFence(t.Context())
		if err != nil || fence == nil || *fence != input.Fence {
			t.Fatal("row 08 lacked the exact prepared fence")
		}
		assertUpdateOpenNoDerived(t, c)
		return nil
	}))
}

func TestUpdateOpenFreshProcessAfterCut(t *testing.T) {
	for _, cut := range []string{"before-write", "json-without-lf", "crash-zero-tail", "invalid-tail", "visible-lf"} {
		t.Run(cut, func(t *testing.T) {
			s, input, idle := newUpdateOpenFixture(t)
			p := updateOpenEffects(t, &s)
			p.barrier = func(name string, after bool) error {
				if cut == "before-write" && name == "idle-directory" && after {
					return errUpdatePartialState
				}
				return nil
			}
			p.write = func(f *os.File, raw []byte) (int, error) {
				switch cut {
				case "json-without-lf":
					return f.Write(raw[:len(raw)-1])
				case "crash-zero-tail":
					image := append(bytes.Clone(raw[:len(raw)-1]), 0, 0, 0)
					_, err := f.Write(image)
					return len(raw) - 1, err
				case "invalid-tail":
					return f.Write([]byte("{,}"))
				case "visible-lf":
					n, err := f.Write(raw)
					return n, errors.Join(err, errors.New("cut after the complete write"))
				default:
					t.Error("before-write cut reached the writer")
					return 0, errUpdatePartialState
				}
			}
			if _, err := s.openUpdateLog(t.Context(), input, idle); err == nil {
				t.Fatal("a failed write or preceding barrier was acknowledged")
			}
			p.restore()
			if s.hold.RevalidatePair(t.Context(), s.cell.cfg.Root) == nil {
				t.Fatal("the interrupted issuer still held publication authority")
			}
			assertUpdateOpenNoDerived(t, s.cell)
			runUpdateOpenSuccessor(t, s, input.OperationID, cut)
		})
	}
}

func runUpdateOpenSuccessor(t *testing.T, s updateStore, id, cut string) {
	t.Helper()
	closeUpdateOpenFixture(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateOpenRecoveryHelper$", "--", "update-open-recovery", cut, s.cell.cfg.Root, id)
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0", "TMPDIR=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fresh process refused the expected recovery path: %v\n%s", err, out)
	}
}

func checkUpdateOpenSuccessorPrefix(t *testing.T, c *Cell, cut, id string) {
	t.Helper()
	log := updateLogObserve(t, c)
	closed, opened := log.history[id]
	if cut == "observe-open" {
		if !opened || closed || log.updateID != id || log.pending == nil ||
			*log.pending != (Interruption{Operation: "update", Step: "operation"}) ||
			len(log.lines) != 0 || log.length != log.durableBytes || log.tornTail || log.padding != 0 {
			t.Fatal("fresh process lost the complete unsettled opener or counted progress")
		}
		return
	}
	wantTail := 0
	if cut != "observe-idle" {
		var err error
		wantTail, err = strconv.Atoi(strings.TrimPrefix(cut, "observe-short-"))
		updateHoldCheck(t, err)
	}
	idle := journalUpdateTestLine("stop", "operation", "started", "") + journalUpdateTestLine("stop", "operation", "done", "")
	if opened || log.absent || log.pending != nil || log.tornOpener != (wantTail > 0) ||
		log.durableBytes != int64(len(idle)) || log.digest != sha256.Sum256([]byte(idle)) ||
		log.padding != 0 || len(log.tail) != wantTail || log.length != int64(len(idle)+wantTail) {
		t.Fatal("fresh process misclassified the surviving idle prefix or LF-less opener bytes")
	}
}

func TestUpdateOpenRecoveryHelper(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-4] != "update-open-recovery" {
		return
	}
	cut, root, id := args[len(args)-3], args[len(args)-2], args[len(args)-1]
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, err := New(Config{Root: root})
	updateHoldCheck(t, err)
	s := reopenUpdateOpenFixture(t, c)
	dir := c.path("journal", "updates", id)
	prep, _, err := s.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)
	if prep.OperationID != id || prep.Owner.Evidence() != s.owner {
		t.Fatal("fresh process did not authenticate the protected set before settlement")
	}
	if strings.HasPrefix(cut, "observe-") {
		names, err := os.ReadDir(dir)
		updateHoldCheck(t, err)
		if len(names) != len(updatePreparationNames) {
			t.Fatal("fresh process found a missing or extra protected record")
		}
		fence, err := c.readMaintenanceFence(t.Context())
		if err != nil || fence != nil {
			t.Fatal("opener cut unexpectedly established a maintenance fence")
		}
		checkUpdateOpenSuccessorPrefix(t, c, cut, id)
		assertUpdateStoreGeneration(t, s, prep.Initial.Counter)
		assertUpdateOpenNoDerived(t, c)
		return
	}
	before := updateLogContents(t, c.path(repairLog))
	if cut == "invalid-tail" {
		if _, err := c.readUpdateLog(t.Context()); err == nil {
			t.Fatal("strict reader treated invalid damage as an admissible tail")
		}
		closeUpdateOpenFixture(t, s)
		if err := c.Repair(t.Context()); err == nil || updateLogContents(t, c.path(repairLog)) != before {
			t.Fatal("whole-cell repair trimmed unexplained damage")
		}
		return
	}
	log := updateLogObserve(t, c)
	event := updateOpenProgressEvent(prep)
	switch cut {
	case "json-without-lf", "crash-zero-tail":
		_, opened := log.history[id]
		if opened || !log.tornOpener || log.pending != nil || (log.padding > 0) != (cut == "crash-zero-tail") {
			t.Fatal("LF-less crash image established open history or lost its exact tail")
		}
		if _, err := c.settleUpdateLog(t.Context(), s.hold, log, updateLogSuffix{}, &s); !errors.Is(err, errUpdateLogTornOpener) {
			t.Fatal("update settlement did not refer the torn opener to whole-cell repair")
		}
		if s.reapUpdatePreparations(t.Context()) == nil || s.publishUpdateMaintenance(t.Context(), prep, log) == nil ||
			updateLogContents(t, c.path(repairLog)) != before || !c.updateFenceAbsent() {
			t.Fatal("torn opener authorized an update effect")
		}
		closeUpdateOpenFixture(t, s)
		updateHoldCheck(t, c.Repair(t.Context()))
		s = reopenUpdateOpenFixture(t, c)
		fallthrough
	case "before-write":
		prefix := journalUpdateTestLine("stop", "operation", "started", "") + journalUpdateTestLine("stop", "operation", "done", "")
		if current := updateLogObserve(t, c); current.absent || !current.updateReapIdle() || updateLogContents(t, c.path(repairLog)) != prefix {
			t.Fatal("fresh reap did not have the exact surviving idle prefix")
		}
		updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
		updateReapAbsent(t, dir)
		if updateLogContents(t, c.path(repairLog)) != prefix {
			t.Fatal("reap changed the surviving idle journal")
		}
	case "visible-lf":
		closed, opened := log.history[id]
		if closed || !opened || log.pending == nil || log.pending.Operation != "update" ||
			log.updateID != id || len(log.lines) != 0 || log.tornTail {
			t.Fatal("visible unsynced LF was treated as unopened")
		}
		if s.reapUpdatePreparations(t.Context()) == nil || !c.updateFenceAbsent() {
			t.Fatal("a surviving complete opener authorized reap before settlement")
		}
		settled, err := c.settleUpdateLog(t.Context(), s.hold, log, updateLogSuffix{}, &s)
		updateHoldCheck(t, err)
		if settled.digest != log.digest || settled.length != log.length {
			t.Fatal("fresh holder settled a different visible prefix")
		}
		updateHoldCheck(t, s.publishUpdateMaintenance(t.Context(), prep, updateLogObserve(t, c)))
		fence, err := c.readMaintenanceFence(t.Context())
		if err != nil || fence == nil || *fence != prep.Fence {
			t.Fatal("fresh holder failed to replay the exact authenticated fence")
		}
		kind, body := progressTestBody(1)
		if s.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, updateFenceAcknowledgment{}) == nil {
			t.Fatal("fresh holder was permitted to append event one beside the replayed fence")
		}
		f := &updateTerminalFixture{
			updateProgressFixture: updateProgressFixture{updateStore: s, preparation: prep},
			direction:             updateTerminalAborted, prefix: before, path: filepath.Join(dir, "terminal.json"),
		}
		f.events[0] = event
		f.step(t, updateTerminalWritten)
		record, _ := f.terminal(t)
		if record.Events != 0 {
			t.Fatal("fresh zero-progress abort counted unpublished progress")
		}
		f.step(t, updateTerminalFenceRemoved)
		f.step(t, updateTerminalClosed)
		f.assertFence(t, false)
		closedLog := updateLogObserve(t, c)
		if !closedLog.history[id] || closedLog.pending != nil || closedLog.tornTail ||
			updateLogContents(t, c.path(repairLog)) != before+updateTerminalLine(record.At) {
			t.Fatal("zero-progress abort did not append exactly one terminal line")
		}
	default:
		t.Fatal("unknown test cut")
	}
	assertUpdateStoreGeneration(t, s, prep.Initial.Counter)
	assertUpdateOpenNoDerived(t, c)
}

func TestUpdateOpenWriteResult(t *testing.T) {
	for _, outcome := range []string{"short_count", "full_count_with_error"} {
		t.Run(outcome, func(t *testing.T) {
			s, input, idle := newUpdateOpenFixture(t)
			prefix := updateLogContents(t, s.cell.path(repairLog))
			p := updateOpenEffects(t, &s)
			p.write = func(f *os.File, raw []byte) (int, error) {
				n, err := f.Write(raw)
				if outcome == "short_count" {
					return n - 1, err
				}
				return n, errors.Join(err, errors.New("full write reported an error"))
			}
			if _, err := s.openUpdateLog(t.Context(), input, idle); err == nil {
				t.Fatal("opener accepted a short count or a write error despite complete visible bytes")
			}
			p.restore()
			if !slices.Equal(p.calls, updateOpenEffectOrder[:3]) || len(p.writes) != 1 {
				t.Fatal("failed count or error did not stop before syncing the opener")
			}
			surviving := updateLogContents(t, s.cell.path(repairLog))
			if surviving != prefix+string(p.writes[0]) {
				t.Fatal("fixture did not leave a complete LF after reporting failed publication")
			}
			assertUpdateOpenHolderUnproved(t, s, surviving)
			runUpdateOpenSuccessor(t, s, input.OperationID, "observe-open")
		})
	}
}
