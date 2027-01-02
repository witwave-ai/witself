//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func recoverySourceCommitProgress(t *testing.T, f *updateTicketFixture, witness string, count int) updateTxnLink {
	t.Helper()
	f.progress(t, 9)
	events := updateTxnFixture(updateTxnEventLimit).progress.entries
	event := events[9]
	event.subject = updateTxnSubject{f.plan.IntentID, f.key, f.preparation.updateTxnOwner()}
	event.proof = ""
	body := []byte(`{"version":1,"witness":"` + witness + `"}`)
	updateHoldCheck(t, f.store.appendUpdateProgress(t.Context(), event, progressTestLine(event), "copy-witness", body, updateFenceAcknowledgment{}))
	f.progress(t, count)
	return events[count-1].link
}

func recoverySourceCommitOperation(f *updateTicketFixture, head updateTxnLink) updateRecoveryOperation {
	return updateRecoveryOperation{
		settled: updateSettled{f.key.operation}, prep: f.preparation, intent: f.plan.updatePlanIntent(f.preparation),
		head: head, selection: updateTxnCommitSelected,
	}
}

func recoverySourceWriteWitness(t *testing.T, path string, edit func(*updateCopyWitness)) []byte {
	t.Helper()
	var witness updateCopyWitness
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, json.Unmarshal(raw, &witness))
	edit(&witness)
	raw, err = json.Marshal(witness)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
	return raw
}

type recoverySourceFileSnapshot struct {
	info os.FileInfo
	data []byte
}

func recoverySourceSnapshot(t *testing.T, f *updateTicketFixture) map[string]recoverySourceFileSnapshot {
	t.Helper()
	out := make(map[string]recoverySourceFileSnapshot)
	operation := filepath.Dir(f.copyDir)
	retained := filepath.Join(operation, "source", "pg")
	for _, base := range []string{f.source(), f.candidate(), retained, operation} {
		err := filepath.WalkDir(base, func(path string, item fs.DirEntry, err error) error {
			if err != nil {
				if path == base && errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			info, err := item.Info()
			if err != nil {
				return err
			}
			snapshot := recoverySourceFileSnapshot{info: info}
			read := base != operation && info.Mode().IsRegular()
			switch path {
			case filepath.Join(f.copyDir, checkpointInventoryName), filepath.Join(f.copyDir, checkpointWitnessName),
				filepath.Join(f.copyDir, updateCopyPendingWitness), f.ticketPath(), f.finalPath():
				read = info.Mode().IsRegular()
			}
			if read && info.Mode().Perm()&0o400 != 0 {
				snapshot.data, err = os.ReadFile(path)
			}
			if _, exists := out[path]; !exists {
				out[path] = snapshot
			}
			return err
		})
		updateHoldCheck(t, err)
	}
	return out
}

func recoverySourceUnchanged(t *testing.T, f *updateTicketFixture, before map[string]recoverySourceFileSnapshot) {
	t.Helper()
	after := recoverySourceSnapshot(t, f)
	if !maps.EqualFunc(before, after, func(a, b recoverySourceFileSnapshot) bool {
		return os.SameFile(a.info, b.info) && a.info.Mode() == b.info.Mode() &&
			a.info.Size() == b.info.Size() && a.info.ModTime().Equal(b.info.ModTime()) && bytes.Equal(a.data, b.data)
	}) {
		t.Fatal("source inquiry changed names, identities, or contents")
	}
}

func recoverySourceNoOpens(t *testing.T, paths ...string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	for _, path := range paths {
		_, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN)
		updateHoldCheck(t, err)
	}
	return func() {
		t.Helper()
		var events [4096]byte
		if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
			t.Fatal("source inquiry opened a file outside the requested evidence")
		}
	}
}

// Run a cut while the contextual hash reader owns the relation FD. Neither
// the first control read nor the directory opens can trigger the cut.
type recoverySourceReadCut struct {
	context.Context
	t      *testing.T
	member string
	cut    func()
}

func (c *recoverySourceReadCut) Err() error {
	if c.cut != nil {
		fds, err := os.ReadDir("/proc/self/fd")
		updateHoldCheck(c.t, err)
		for _, entry := range fds {
			target, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
			if target == c.member {
				cut := c.cut
				c.cut = nil
				cut()
				break
			}
		}
	}
	return c.Context.Err()
}

func TestUpdateRecoverySourceWitness(t *testing.T) {
	changed := strings.Repeat("b", 64)
	mutations := []struct {
		name string
		edit func(*updateCopyWitness)
	}{
		{"operation", func(w *updateCopyWitness) { w.Operation = "another-operation" }},
		{"generation", func(w *updateCopyWitness) { w.Generation++ }},
		{"candidate_data", func(w *updateCopyWitness) { w.CandidateData = changed }},
		{"source_data", func(w *updateCopyWitness) { w.SourceData = changed }},
		{"custody", func(w *updateCopyWitness) { w.Custody = changed }},
		{"source_inventory", func(w *updateCopyWitness) { w.SourceInventory = changed }},
		{"invalid_control_digest", func(w *updateCopyWitness) { w.Control = "invalid" }},
		{"invalid_inventory_digest", func(w *updateCopyWitness) { w.Inventory = "invalid" }},
		{"negative_total", func(w *updateCopyWitness) { w.Bytes = -1 }},
	}
	for _, row := range mutations {
		t.Run(row.name, func(t *testing.T) {
			testRecoverySourceWitness(t, func(t *testing.T, _ *updateTicketFixture, witness, inventory string, _ []byte) string {
				updateHoldCheck(t, os.Remove(inventory))
				return update.Digest(recoverySourceWriteWitness(t, witness, row.edit))
			}, errUpdateCopyInvalid, false)
		})
	}
	for _, row := range []struct {
		name string
		edit func(*testing.T, *updateTicketFixture, string, string, []byte) string
	}{
		{"event_digest", func(t *testing.T, _ *updateTicketFixture, witness, inventory string, original []byte) string {
			updateHoldCheck(t, os.Remove(inventory))
			recoverySourceWriteWitness(t, witness, func(w *updateCopyWitness) { w.Bytes++ })
			return update.Digest(original)
		}},
		{"extra_member", func(t *testing.T, _ *updateTicketFixture, witness, _ string, original []byte) string {
			image := append(original[:len(original)-1:len(original)-1], []byte(`,"unexpected":0}`)...)
			updateHoldCheck(t, os.WriteFile(witness, image, 0o600))
			return update.Digest(image)
		}},
		{"noncanonical", func(t *testing.T, _ *updateTicketFixture, witness, _ string, original []byte) string {
			image := append([]byte(" "), original...)
			updateHoldCheck(t, os.WriteFile(witness, image, 0o600))
			return update.Digest(image)
		}},
		{"pending", func(t *testing.T, f *updateTicketFixture, _, _ string, original []byte) string {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, updateCopyPendingWitness), original, 0o600))
			return update.Digest(original)
		}},
		{"absent", func(t *testing.T, _ *updateTicketFixture, witness, _ string, original []byte) string {
			updateHoldCheck(t, os.Remove(witness))
			return update.Digest(original)
		}},
		{"unreadable", func(t *testing.T, _ *updateTicketFixture, witness, _ string, original []byte) string {
			updateHoldCheck(t, os.Chmod(witness, 0))
			return update.Digest(original)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testRecoverySourceWitness(t, row.edit, errUpdateCopyInvalid, false)
		})
	}
}

func TestUpdateRecoverySourceInventory(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, *updateTicketFixture, string, string, []byte) string
	}{
		{"absent", func(t *testing.T, _ *updateTicketFixture, _, inventory string, original []byte) string {
			updateHoldCheck(t, os.Remove(inventory))
			return update.Digest(original)
		}},
		{"unreadable", func(t *testing.T, _ *updateTicketFixture, _, inventory string, original []byte) string {
			updateHoldCheck(t, os.Chmod(inventory, 0))
			return update.Digest(original)
		}},
		{"damaged", func(t *testing.T, _ *updateTicketFixture, _, inventory string, original []byte) string {
			updateHoldCheck(t, os.WriteFile(inventory, []byte("{"), 0o600))
			return update.Digest(original)
		}},
		{"different_total", func(t *testing.T, _ *updateTicketFixture, witness, _ string, _ []byte) string {
			return update.Digest(recoverySourceWriteWitness(t, witness, func(w *updateCopyWitness) { w.Bytes++ }))
		}},
		{"different_digest", func(t *testing.T, _ *updateTicketFixture, _, inventory string, original []byte) string {
			var image checkpointInventory
			raw, err := os.ReadFile(inventory)
			updateHoldCheck(t, err)
			updateHoldCheck(t, json.Unmarshal(raw, &image))
			changed := false
			for i, entry := range image.Entries {
				if entry.Path == "manifest.json" && entry.Type == "file" {
					image.Entries[i].SHA256 = strings.Repeat("b", 64)
					changed = true
					break
				}
			}
			if !changed {
				t.Fatal("fixture has no non-PG file to change")
			}
			raw, err = json.Marshal(image)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(inventory, append(raw, '\n'), 0o600))
			return update.Digest(original)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testRecoverySourceWitness(t, row.edit, nil, true)
		})
	}
}

func testRecoverySourceWitness(t *testing.T, edit func(*testing.T, *updateTicketFixture, string, string, []byte) string, wantErr error, differs bool) {
	t.Helper()
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	witness, inventory := filepath.Join(f.copyDir, checkpointWitnessName), filepath.Join(f.copyDir, checkpointInventoryName)
	raw, err := os.ReadFile(witness)
	updateHoldCheck(t, err)
	digest := edit(t, f, witness, inventory, raw)
	head := recoverySourceCommitProgress(t, f, digest, 17)
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
	s := &updateCommandScope{store: &f.store, ctx: t.Context()}
	before := recoverySourceSnapshot(t, f)
	got, err := s.readUpdateRecoverySource(t.Context(), recoverySourceCommitOperation(f, head), digest, "", true)
	recoverySourceUnchanged(t, f, before)
	if wantErr != nil {
		if got != (updateRecoverySource{}) || !errors.Is(err, wantErr) {
			t.Fatalf("unverified witness returned %+v, %v", got.location, err)
		}
		return
	}
	if err != nil || got.location != updateRecoveryAtRoot || got.differs != differs || (got.digest == "") != differs {
		t.Fatalf("inventory exactness returned location %v, differs %v, digest present %v, error %v", got.location, got.differs, got.digest != "", err)
	}
}

func TestUpdateRecoverySourceCommittedOldData(t *testing.T) {
	t.Run("exact", func(t *testing.T) {
		testRecoverySourceWitness(t, func(_ *testing.T, _ *updateTicketFixture, _, _ string, raw []byte) string {
			return update.Digest(raw)
		}, nil, false)
	})
	for _, damage := range updateLandingDamages {
		t.Run(damage.name, func(t *testing.T) {
			var want error
			if damage.member == "global/pg_control" {
				want = errUpdateLandOldControlDiffers
				if damage.unreadable {
					want = errUpdateLandOldControlUnreadable
				}
			}
			testRecoverySourceWitness(t, func(t *testing.T, f *updateTicketFixture, _, _ string, raw []byte) string {
				_ = damage.apply(t, f.source())
				return update.Digest(raw)
			}, want, want == nil)
		})
	}
}

func TestUpdateRecoverySourcePreTicketCut(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		cut  func(*testing.T, *updateTicketFixture, context.CancelFunc)
	}{
		{"control_changed", errUpdateLandOldControlDiffers, func(t *testing.T, f *updateTicketFixture, _ context.CancelFunc) {
			_ = (updateLandingDamage{member: "global/pg_control"}).apply(t, f.source())
		}},
		{"control_unreadable", errUpdateLandOldControlUnreadable, func(t *testing.T, f *updateTicketFixture, _ context.CancelFunc) {
			updateHoldCheck(t, os.Chmod(filepath.Join(f.source(), "global/pg_control"), 0))
		}},
		{"canceled", context.Canceled, func(_ *testing.T, _ *updateTicketFixture, cancel context.CancelFunc) {
			cancel()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			digest := recoverySourceFixtureWitness(t, f)
			recoverySourceCommitProgress(t, f, digest, 17)
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			var before map[string]recoverySourceFileSnapshot
			cut := &recoverySourceReadCut{
				Context: ctx, t: t, member: filepath.Join(f.source(), "base/100"),
				cut: func() {
					row.cut(t, f, cancel)
					before = recoverySourceSnapshot(t, f)
				},
			}
			got, err := recoverySourceReadCommittedCut(cut, f, digest, "")
			if cut.cut != nil {
				t.Fatal("did not reach the old relation read")
			}
			recoverySourceUnchanged(t, f, before)
			if got != (updateRecoverySource{}) || !errors.Is(err, row.err) {
				t.Fatalf("old comparison cut returned location %v, differs %v, error %v", got.location, got.differs, err)
			}
		})
	}
}

func recoverySourceFixtureWitness(t *testing.T, f *updateTicketFixture) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.copyDir, checkpointWitnessName))
	updateHoldCheck(t, err)
	return update.Digest(raw)
}

func TestUpdateRecoverySourceCommittedLayout(t *testing.T) {
	for _, name := range []string{"no_old_reads", "unreadable_old", "extra_retained", "missing_old", "missing_candidate", "substituted_candidate"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			witness := recoverySourceFixtureWitness(t, f)
			head := recoverySourceCommitProgress(t, f, witness, 16)
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			relation := filepath.Join(f.source(), "base/100")
			config := filepath.Join(f.source(), "postgresql.conf")
			control := filepath.Join(f.source(), "global/pg_control")
			switch name {
			case "unreadable_old":
				for _, path := range []string{relation, config, control} {
					updateHoldCheck(t, os.Chmod(path, 0))
				}
			case "extra_retained":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(filepath.Dir(f.copyDir), "source", "pg"), 0o700))
			case "missing_old":
				updateHoldCheck(t, os.Rename(f.source(), f.source()+"-outside"))
			case "missing_candidate":
				updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-outside"))
			case "substituted_candidate":
				updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-outside"))
				updateHoldCheck(t, os.Symlink(f.candidate()+"-outside", f.candidate()))
			}
			before := recoverySourceSnapshot(t, f)
			var noOpens func()
			if name == "no_old_reads" {
				noOpens = recoverySourceNoOpens(t, relation, config, control, filepath.Join(f.copyDir, checkpointWitnessName),
					filepath.Join(f.copyDir, checkpointInventoryName), f.finalPath())
			}
			s := &updateCommandScope{store: &f.store, ctx: t.Context()}
			got, err := s.readUpdateRecoverySource(t.Context(), recoverySourceCommitOperation(f, head), "", "", false)
			if noOpens != nil {
				noOpens()
			}
			recoverySourceUnchanged(t, f, before)
			if name == "no_old_reads" || name == "unreadable_old" {
				if err != nil || got.location != updateRecoveryAtRoot || got.candidate != updateRecoveryAtCopy || got.differs || got.digest != "" {
					t.Fatalf("layout inquiry returned location %v, candidate %v, differs %v, digest present %v, error %v",
						got.location, got.candidate, got.differs, got.digest != "", err)
				}
			} else if got != (updateRecoverySource{}) || !errors.Is(err, errUpdateLandIdentity) {
				t.Fatalf("unproved arrangement returned location %v, error %v", got.location, err)
			}
		})
	}
}

func TestUpdateRecoverySourceCommittedExclusion(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	witness := recoverySourceFixtureWitness(t, f)
	head := recoverySourceCommitProgress(t, f, witness, 16)
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
	cell := f.store.cell
	record := ProcessRecord{Root: cell.cfg.Root, Component: "postgres", InstallationID: f.key.installation, LaunchPending: true}
	updateHoldCheck(t, writeAtomic(cell.path("run", "postgres.json"), record, nil))
	before := recoverySourceSnapshot(t, f)
	effects := recoverySourceNoEffects(t, &f.store)
	noOpens := recoverySourceNoOpens(t, f.source(), f.candidate())
	scope := &updateCommandScope{store: &f.store, ctx: t.Context()}
	got, err := scope.readUpdateRecoverySource(t.Context(), recoverySourceCommitOperation(f, head), "", "", false)
	noOpens()
	if got != (updateRecoverySource{}) || !errors.Is(err, errUpdateProcessPending) {
		t.Fatalf("committed layout accepted a pending ordinary launch: %v", err)
	}
	if recoverySourceWatchedEvents(t, effects) != 0 {
		t.Fatal("committed layout refusal changed the installation")
	}
	recoverySourceUnchanged(t, f, before)
}

func recoverySourceReadTicket(t *testing.T, f *updateTicketFixture, head updateTxnLink, witness, ticket string) (updateRecoverySource, error) {
	t.Helper()
	s := &updateCommandScope{store: &f.store, ctx: t.Context()}
	return s.readUpdateRecoverySource(t.Context(), recoverySourceCommitOperation(f, head), witness, ticket, true)
}

// Use the held operation directly at cuts so the command scope's outer
// cancellation check cannot mask a missing check in the inspection itself.
func recoverySourceReadCommittedCut(ctx context.Context, f *updateTicketFixture, witness, ticket string) (result updateRecoverySource, err error) {
	err = f.store.withUpdateOperation(ctx, f.key, func(parent *os.File, prep updatePreparation) error {
		reading := updateDisposalSession{ctx: ctx, store: f.store, prep: prep, parent: parent}
		result, err = reading.observeUpdateRecoveryCommitted(f.plan.Custody, witness, ticket, true)
		return err
	})
	return result, err
}

func recoverySourceSyncDirectories(t *testing.T, dirs ...string) {
	t.Helper()
	for _, path := range dirs {
		dir, err := os.Open(path)
		updateHoldCheck(t, err)
		updateHoldCheck(t, dir.Sync())
		updateHoldCheck(t, dir.Close())
	}
}

func recoverySourceMove(t *testing.T, f *updateTicketFixture, cut int) (old, candidate string) {
	t.Helper()
	old, candidate = f.source(), f.candidate()
	if cut == 0 {
		return old, candidate
	}
	source := filepath.Join(filepath.Dir(f.copyDir), "source")
	updateHoldCheck(t, os.Mkdir(source, 0o700))
	recoverySourceSyncDirectories(t, filepath.Dir(source))
	old = filepath.Join(source, "pg")
	updateHoldCheck(t, os.Rename(f.source(), old))
	if cut > 1 {
		recoverySourceSyncDirectories(t, source, filepath.Dir(f.source()))
	}
	if cut > 2 {
		updateHoldCheck(t, os.Rename(f.candidate(), f.source()))
		candidate = f.source()
	}
	if cut > 3 {
		recoverySourceSyncDirectories(t, filepath.Dir(f.source()), f.copyDir)
	}
	return old, candidate
}

func recoverySourceTicketProof(t *testing.T, ticket update.MoveTicket) string {
	t.Helper()
	raw, err := ticket.Canonical()
	updateHoldCheck(t, err)
	return update.Digest(raw)
}

func TestUpdateRecoverySourceTicketedArrangements(t *testing.T) {
	for _, stage := range []struct {
		name string
		cut  int
		sync bool
	}{
		{"before_first", 0, false},
		{"after_first_rename", 1, false},
		{"after_source_sync", 1, true},
		{"after_first_sync", 2, false},
		{"after_second_rename", 3, false},
		{"after_second_root_sync", 3, true},
		{"after_second_sync", 4, false},
	} {
		cut := stage.cut
		for _, damage := range []string{"exact", "old_relation", "new_relation", "old_control", "old_control_unreadable"} {
			t.Run(stage.name+"/"+damage, func(t *testing.T) {
				f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
				witness := recoverySourceFixtureWitness(t, f)
				head := recoverySourceCommitProgress(t, f, witness, 17)
				ticket := f.ready(t)
				old, candidate := recoverySourceMove(t, f, cut)
				if stage.sync && cut == 1 {
					recoverySourceSyncDirectories(t, filepath.Dir(old))
				}
				if stage.sync && cut == 3 {
					recoverySourceSyncDirectories(t, filepath.Dir(candidate))
				}
				var wantErr error
				switch damage {
				case "old_relation":
					_ = (updateLandingDamage{member: "base/100"}).apply(t, old)
				case "new_relation":
					_ = (updateLandingDamage{member: "base/100"}).apply(t, candidate)
					wantErr = errUpdateLandIdentity
				case "old_control":
					_ = (updateLandingDamage{member: "global/pg_control"}).apply(t, old)
					wantErr = errUpdateLandOldControlDiffers
				case "old_control_unreadable":
					updateHoldCheck(t, os.Chmod(filepath.Join(old, "global/pg_control"), 0))
					wantErr = errUpdateLandOldControlUnreadable
				}
				f.updateCopyTestFixture.fresh(t)
				f.bind(t)
				before := recoverySourceSnapshot(t, f)
				got, err := recoverySourceReadTicket(t, f, head, witness, recoverySourceTicketProof(t, ticket))
				recoverySourceUnchanged(t, f, before)
				if wantErr != nil {
					if got != (updateRecoverySource{}) || !errors.Is(err, wantErr) {
						t.Fatalf("damaged ticketed arrangement returned location %v, candidate %v, error %v", got.location, got.candidate, err)
					}
					return
				}
				oldPlace, newPlace := updateRecoveryAtRoot, updateRecoveryAtCopy
				if cut > 0 {
					oldPlace = updateRecoveryAtSource
				}
				if cut > 2 {
					newPlace = updateRecoveryAtRoot
				}
				if err != nil || got.location != oldPlace || got.candidate != newPlace || got.differs != (damage == "old_relation") {
					t.Fatalf("ticketed arrangement returned location %v, candidate %v, differs %v, error %v", got.location, got.candidate, got.differs, err)
				}
			})
		}
	}
}

func TestUpdateRecoverySourceTicketSettlement(t *testing.T) {
	for _, name := range []string{"visible_before_sync", "different_canonical", "wrong_lineage", "wrong_old_data", "wrong_new_data", "broken"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			witness := recoverySourceFixtureWitness(t, f)
			head := recoverySourceCommitProgress(t, f, witness, 17)
			var expected string
			if name == "visible_before_sync" {
				visited := false
				restore := afterUpdateTicketTestEffect(t, func(site string) error {
					if site == "record-rename" {
						visited = true
						return unix.EIO
					}
					return nil
				})
				_, err := f.prepare(t)
				restore()
				if !visited || err == nil {
					t.Fatal("ticket writer did not cut after the visible rename")
				}
				raw, err := os.ReadFile(f.ticketPath())
				updateHoldCheck(t, err)
				_, err = update.ReadMoveTicket(raw)
				updateHoldCheck(t, err)
			} else {
				ticket := f.ready(t)
				expected = recoverySourceTicketProof(t, ticket)
				switch name {
				case "different_canonical":
					ticket.Target.ServerVersion = "witself-server v3"
				case "wrong_lineage":
					ticket.Lineage = strings.Repeat("b", 64)
				case "wrong_old_data":
					ticket.OldData = strings.Repeat("b", 64)
				case "wrong_new_data":
					ticket.NewData = strings.Repeat("b", 64)
				}
				raw, err := ticket.Canonical()
				updateHoldCheck(t, err)
				switch name {
				case "broken":
					raw = []byte("{")
				case "wrong_lineage", "wrong_old_data", "wrong_new_data":
					expected = update.Digest(raw)
				}
				updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
			}
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			before := recoverySourceSnapshot(t, f)
			noWitness := recoverySourceNoOpens(t, filepath.Join(f.copyDir, checkpointWitnessName))
			got, err := recoverySourceReadTicket(t, f, head, witness, expected)
			noWitness()
			recoverySourceUnchanged(t, f, before)
			if got != (updateRecoverySource{}) || err == nil {
				t.Fatalf("unproved ticket returned location %v, candidate %v, error %v", got.location, got.candidate, err)
			}
			if name == "visible_before_sync" && !errors.Is(err, errUpdateRecoveryUnsettledTicket) {
				t.Fatalf("visible unsettled ticket returned %v", err)
			}
		})
	}
}

func TestUpdateRecoverySourceTicketExcludesEarlierEvidence(t *testing.T) {
	for _, missing := range []string{"none", "witness", "inventory", "sql_final", "sql_target"} {
		t.Run(missing, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			witness := recoverySourceFixtureWitness(t, f)
			head := recoverySourceCommitProgress(t, f, witness, 17)
			ticket := f.ready(t)
			recoverySourceMove(t, f, 3)
			paths := map[string]string{
				"witness":    filepath.Join(f.copyDir, checkpointWitnessName),
				"inventory":  filepath.Join(f.copyDir, checkpointInventoryName),
				"sql_final":  f.finalPath(),
				"sql_target": filepath.Join(filepath.Dir(f.copyDir), "sql-target.json"),
			}
			if path := paths[missing]; path != "" {
				updateHoldCheck(t, os.Remove(path))
				delete(paths, missing)
			}
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			before := recoverySourceSnapshot(t, f)
			watch := make([]string, 0, len(paths))
			for _, path := range paths {
				watch = append(watch, path)
			}
			noOpens := recoverySourceNoOpens(t, watch...)
			got, err := recoverySourceReadTicket(t, f, head, witness, recoverySourceTicketProof(t, ticket))
			noOpens()
			recoverySourceUnchanged(t, f, before)
			if err != nil || got.location != updateRecoveryAtSource || got.candidate != updateRecoveryAtRoot || got.differs {
				t.Fatalf("settled ticket depended on former evidence: location %v, candidate %v, differs %v, error %v", got.location, got.candidate, got.differs, err)
			}
		})
	}
}

func recoverySourceCopyTree(t *testing.T, source, dest string) {
	t.Helper()
	updateHoldCheck(t, os.CopyFS(dest, os.DirFS(source)))
	updateHoldCheck(t, fs.WalkDir(os.DirFS(source), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		path := filepath.Join(dest, name)
		if err = os.Chmod(path, info.Mode().Perm()); err != nil {
			return err
		}
		return os.Chtimes(path, info.ModTime(), info.ModTime())
	}))
}

func TestUpdateRecoverySourceTicketedOldTreeIdentity(t *testing.T) {
	for _, name := range []string{"duplicate_candidate", "restored_tree", "unreadable_member", "missing_member", "extra_folder", "missing_folder", "substituted_folder"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			witness := recoverySourceFixtureWitness(t, f)
			head := recoverySourceCommitProgress(t, f, witness, 17)
			relation := filepath.Join(f.source(), "base/100")
			original, err := os.ReadFile(relation)
			updateHoldCheck(t, err)
			if name == "restored_tree" {
				_ = (updateLandingDamage{member: "base/100"}).apply(t, f.source())
			}
			ticket := f.ready(t)
			if name == "restored_tree" {
				if ticket.OldState != update.MoveSourceDiffers {
					t.Fatal("fixture did not record the old-tree difference")
				}
				updateHoldCheck(t, os.WriteFile(relation, original, 0o600))
			}
			old, candidate := recoverySourceMove(t, f, 3)
			var succeeds bool
			switch name {
			case "restored_tree":
				succeeds = true
			case "duplicate_candidate":
				updateHoldCheck(t, os.RemoveAll(old))
				recoverySourceCopyTree(t, candidate, old)
			case "extra_folder":
				updateHoldCheck(t, os.Mkdir(f.candidate(), 0o700))
			case "missing_folder":
				updateHoldCheck(t, os.Rename(old, old+"-outside"))
			case "substituted_folder":
				updateHoldCheck(t, os.Rename(old, old+"-outside"))
				updateHoldCheck(t, os.Symlink(old+"-outside", old))
			case "unreadable_member":
				updateHoldCheck(t, os.Chmod(filepath.Join(old, "base/100"), 0))
				succeeds = true
			case "missing_member":
				updateHoldCheck(t, os.Remove(filepath.Join(old, "base/100")))
				succeeds = true
			}
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			before := recoverySourceSnapshot(t, f)
			got, err := recoverySourceReadTicket(t, f, head, witness, recoverySourceTicketProof(t, ticket))
			recoverySourceUnchanged(t, f, before)
			if succeeds {
				if err != nil || got.location != updateRecoveryAtSource || !got.differs {
					t.Fatalf("retained old tree returned location %v, differs %v, error %v", got.location, got.differs, err)
				}
			} else if got != (updateRecoverySource{}) || err == nil {
				t.Fatalf("unproved retained tree returned location %v, error %v", got.location, err)
			}
		})
	}
}

func TestUpdateRecoverySourceTicketedCut(t *testing.T) {
	for _, name := range []string{"candidate_canceled", "control_changed", "exchanged_old", "exchanged_candidate", "exchanged_parent"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			witness := recoverySourceFixtureWitness(t, f)
			recoverySourceCommitProgress(t, f, witness, 17)
			ticket := recoverySourceTicketProof(t, f.ready(t))
			old, candidate := recoverySourceMove(t, f, 2)
			f.updateCopyTestFixture.fresh(t)
			f.bind(t)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			member := filepath.Join(old, "base/100")
			var want error = errUpdateLandIdentity
			var change func()
			switch name {
			case "candidate_canceled":
				member, want, change = filepath.Join(candidate, "base/100"), context.Canceled, cancel
			case "control_changed":
				want = errUpdateLandOldControlDiffers
				change = func() { _ = (updateLandingDamage{member: "global/pg_control"}).apply(t, old) }
			default:
				target := old
				if name == "exchanged_candidate" {
					target = candidate
				}
				if name == "exchanged_parent" {
					target = filepath.Dir(candidate)
				}
				replacement := filepath.Join(filepath.Dir(f.source()), "equivalent")
				if name == "exchanged_parent" {
					updateHoldCheck(t, os.Mkdir(replacement, 0o700))
					// The held parent still contains the held candidate.
					recoverySourceCopyTree(t, candidate, filepath.Join(replacement, "pg"))
				} else {
					recoverySourceCopyTree(t, target, replacement)
				}
				change = func() {
					updateHoldCheck(t, unix.Renameat2(unix.AT_FDCWD, target, unix.AT_FDCWD, replacement, unix.RENAME_EXCHANGE))
				}
			}
			var before map[string]recoverySourceFileSnapshot
			cut := &recoverySourceReadCut{
				Context: ctx, t: t, member: member,
				cut: func() {
					change()
					before = recoverySourceSnapshot(t, f)
				},
			}
			got, err := recoverySourceReadCommittedCut(cut, f, witness, ticket)
			if cut.cut != nil {
				t.Fatal("did not reach the selected ticketed digest")
			}
			recoverySourceUnchanged(t, f, before)
			if got != (updateRecoverySource{}) || !errors.Is(err, want) {
				t.Fatalf("ticketed cut returned location %v, candidate %v, error %v", got.location, got.candidate, err)
			}
		})
	}
}

func recoverySourceOperation(t *testing.T, f disposalFixture) updateRecoveryOperation {
	t.Helper()
	prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
	updateHoldCheck(t, err)
	return updateRecoveryOperation{
		settled: updateSettled{operationID: f.key.operation}, prep: prep, intent: plan.updatePlanIntent(prep),
		head: updateTxnFixture(16).progress.entries[15].link, selection: updateTxnSourceSelected,
	}
}

func recoverySourceRead(t *testing.T, store *updateStore, op updateRecoveryOperation) (updateRecoverySource, error) {
	t.Helper()
	scope := &updateCommandScope{store: store, ctx: t.Context()}
	return scope.readUpdateRecoverySource(t.Context(), op, "", "", false)
}

func recoverySourceWatch(t *testing.T) int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	return fd
}

func recoverySourceWatchedEvents(t *testing.T, fd int) int {
	t.Helper()
	var buffer [4096]byte
	n, err := unix.Read(fd, buffer[:])
	if errors.Is(err, unix.EAGAIN) {
		return 0
	}
	updateHoldCheck(t, err)
	// Only zero and nonzero are used. The kernel may coalesce like events.
	return n
}

type recoverySourceMember struct {
	info fs.FileMode
	size int64
	mod  time.Time
	body string
}

// Track all names and modes, and read contents only from the fixture's old
// and candidate PGDATA trees and the files recording this operation.
func recoverySourceInstallationImage(t *testing.T, store *updateStore, copyDir string) map[string]recoverySourceMember {
	t.Helper()
	root := store.scope.Root
	members := make(map[string]recoverySourceMember)
	updateHoldCheck(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		member := recoverySourceMember{info: info.Mode(), size: info.Size(), mod: info.ModTime()}
		if info.Mode().IsRegular() && info.Mode().Perm()&0o400 != 0 && (strings.HasPrefix(path, store.cell.path("pg")+"/") ||
			strings.HasPrefix(path, filepath.Join(copyDir, "pg")+"/") ||
			strings.HasPrefix(path, store.cell.path("journal")+"/") && strings.HasSuffix(path, ".json")) {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			member.body = string(raw)
		}
		members[path] = member
		return nil
	}))
	return members
}

func recoverySourceNoEffects(t *testing.T, store *updateStore) int {
	t.Helper()
	fd := recoverySourceWatch(t)
	const effects = unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO
	updateHoldCheck(t, filepath.WalkDir(store.scope.Root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_, err = unix.InotifyAddWatch(fd, path, effects)
		}
		return err
	}))
	return fd
}

func TestUpdateRecoverySourceSelection(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
	f.fill(t)
	f.renew(t)
	op := recoverySourceOperation(t, f)
	_, plan, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
	updateHoldCheck(t, err)
	var seen updateProgressObservation
	health := updateTxnFixture(16).progress.entries[15]
	health.proof = strings.Repeat("d", 64)
	seen.progress.entries[15] = health
	seen.progress.head = health.link
	progress := updateTxnScanResult{head: health.link, health: health}
	evidence := updateEvidenceFixture{
		updateProgressFixture: updateProgressFixture{updateStore: f.store, preparation: op.prep},
		plan:                  plan,
	}
	for _, row := range []struct {
		name    string
		meaning update.HandoffMeaning
		want    updateTxnSelectionResult
		closed  bool
		readOld bool
		refused bool
	}{
		{name: "source", meaning: update.HandoffOwnStaged, want: updateTxnSourceSelected, readOld: true},
		{name: "X", meaning: update.HandoffFaulted, want: updateTxnSourceSelected, readOld: true},
		{name: "I", meaning: update.HandoffActivating, want: updateTxnSwitchPending, refused: true},
		{name: "C", meaning: update.HandoffCommitted, want: updateTxnCommitSelected},
		{name: "unproved", want: updateTxnSelectionUnknown, refused: true},
		{name: "closed", want: updateTxnSelectionUnknown, closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := op
			checked.closed = row.closed
			checked.selection = updateTxnSelectionUnknown
			if row.meaning != 0 {
				image := evidence.selection(row.meaning, false, seen)
				selected, ok := updateTxnAdmitSelection(op.intent.handoff, image)
				if !ok {
					t.Fatal("fixture's handoff image did not admit")
				}
				checked.selection = updateTxnSelect(op.intent, progress, selected, updateTxnFresh{})
			}
			if checked.selection != row.want || checked.head.revision != 16 {
				t.Fatal("fixture did not select the named row at the common event count")
			}
			before := recoverySourceInstallationImage(t, &f.store, f.copyDir)
			effects := recoverySourceNoEffects(t, &f.store)
			source := recoverySourceWatch(t)
			_, err := unix.InotifyAddWatch(source, f.store.cell.path("pg", "base", "100"), unix.IN_OPEN)
			updateHoldCheck(t, err)
			view, err := recoverySourceRead(t, &f.store, checked)
			if row.refused {
				if view != (updateRecoverySource{}) || !errors.Is(err, errUpdateRecoverySelection) {
					t.Fatalf("unselected operation gave a recovery answer: %v", err)
				}
			} else if row.closed {
				if view != (updateRecoverySource{}) || err != nil {
					t.Fatalf("closed operation gave a source answer: %v", err)
				}
			} else if err != nil || view.location != updateRecoveryAtRoot {
				t.Fatalf("selected source location differs: %v", err)
			}
			if (recoverySourceWatchedEvents(t, source) != 0) != row.readOld {
				t.Fatal("selection used the wrong old-source reading at the common event count")
			}
			if recoverySourceWatchedEvents(t, effects) != 0 || !maps.Equal(before, recoverySourceInstallationImage(t, &f.store, f.copyDir)) {
				t.Fatal("reading changed the installation")
			}
		})
	}
}

func TestUpdateRecoverySourceBeforeCommit(t *testing.T) {
	const system = "7161146583039329445"
	for _, row := range []struct {
		name string
		copy string
		good bool
	}{
		{"complete", "full", true},
		{"relation_same_metadata", "full", false},
		{"times_only", "full", true},
		{"missing_relation", "full", false},
		{"extra_relation", "full", false},
		{"damaged_inventory", "full", false},
		{"unreadable_inventory", "full", false},
		{"no_witness", "full", true},
		{"partial_copy", "partial", true},
		{"removed_copy_pg", "full", true},
		{"no_copy", "", true},
		{"different_system", "partial", false},
		{"not_clean", "partial", false},
		{"premature_retention", "partial", false},
		{"unproved_retention", "partial", false},
		{"unproved_copy", "", false},
		{"unproved_copy_pg", "partial", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
			switch row.copy {
			case "full":
				f.fill(t)
				publishUpdateWitnessFixture(t, f.updateCopyTestFixture)
			case "partial":
				f.seedCopy(t)
			}
			f.renew(t)
			op := recoverySourceOperation(t, f)
			cell := f.store.cell
			relation := cell.path(updateCopyTestRelation)
			inventory := filepath.Join(f.copyDir, checkpointInventoryName)
			retained := filepath.Join(filepath.Dir(f.copyDir), "source")
			switch row.name {
			case "relation_same_metadata":
				mutateUpdateWitnessRelation(t, relation)
			case "times_only":
				changed := time.Unix(1000, 0)
				updateHoldCheck(t, os.Chtimes(relation, changed, changed))
			case "missing_relation":
				updateHoldCheck(t, os.Remove(relation))
			case "extra_relation":
				updateHoldCheck(t, os.WriteFile(cell.path("pg", "base", "101"), []byte("extra"), 0o600))
			case "damaged_inventory":
				updateHoldCheck(t, os.WriteFile(inventory, []byte("incomplete"), 0o600))
			case "unreadable_inventory":
				updateHoldCheck(t, os.Chmod(inventory, 0))
				if _, err := os.ReadFile(inventory); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("fixture inventory is readable: %v", err)
				}
			case "no_witness":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, checkpointWitnessName)))
			case "removed_copy_pg":
				updateHoldCheck(t, os.RemoveAll(filepath.Join(f.copyDir, "pg")))
				updateHoldCheck(t, syncDirectory(f.copyDir))
				updateHoldCheck(t, os.Remove(inventory))
			case "different_system", "not_clean":
				tool := filepath.Join(cell.cfg.Binaries.PostgresDir, "pg_controldata")
				raw, err := os.ReadFile(tool)
				updateHoldCheck(t, err)
				old, newValue := system, "7161146583039329446"
				if row.name == "not_clean" {
					old, newValue = "shut down", "in production"
				}
				updateHoldCheck(t, os.WriteFile(tool, []byte(strings.Replace(string(raw), old, newValue, 1)), 0o700))
			case "premature_retention":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(retained, "pg"), 0o700))
			case "unproved_retention":
				updateHoldCheck(t, os.Symlink(cell.path("pg"), retained))
			case "unproved_copy":
				updateHoldCheck(t, os.Symlink(cell.path("pg"), f.copyDir))
			case "unproved_copy_pg":
				updateHoldCheck(t, os.Rename(filepath.Join(f.copyDir, "pg"), filepath.Join(f.copyDir, "partial")))
				updateHoldCheck(t, os.Symlink(cell.path("pg"), filepath.Join(f.copyDir, "pg")))
			}
			before := recoverySourceInstallationImage(t, &f.store, f.copyDir)
			effects := recoverySourceNoEffects(t, &f.store)
			var noOpens func()
			if row.name == "unproved_retention" {
				noOpens = recoverySourceNoOpens(t, relation)
			}
			view, err := recoverySourceRead(t, &f.store, op)
			if noOpens != nil {
				noOpens()
			}
			if row.good {
				if view.location != updateRecoveryAtRoot || err != nil {
					t.Fatalf("proved source did not survive this pre-commit cut: %v", err)
				}
			} else if view != (updateRecoverySource{}) || err == nil {
				t.Fatal("unproved source gave a pre-commit recovery answer")
			}
			if recoverySourceWatchedEvents(t, effects) != 0 || !maps.Equal(before, recoverySourceInstallationImage(t, &f.store, f.copyDir)) {
				t.Fatal("reading changed the installation")
			}
		})
	}
}

func TestUpdateRecoverySourcePreparation(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateRecoveryOperation)
	}{
		{"operation", func(o *updateRecoveryOperation) { o.settled.operationID = "foreign-operation" }},
		{"key", func(o *updateRecoveryOperation) { o.intent.key.generation++ }},
		{"installation", func(o *updateRecoveryOperation) { o.intent.key.installation = "foreign-installation" }},
		{"candidate", func(o *updateRecoveryOperation) { o.intent.stagedData = "foreign-candidate" }},
		{"lineage", func(o *updateRecoveryOperation) { o.intent.sourceLineage = "foreign-lineage" }},
		{"source", func(o *updateRecoveryOperation) { o.intent.sourceData = "foreign-source" }},
		{"plan", func(o *updateRecoveryOperation) { o.prep.BindingPlan = strings.Repeat("0", 64) }},
		{"intent", func(o *updateRecoveryOperation) { o.intent.id = "foreign-intent" }},
		{"owner", func(o *updateRecoveryOperation) { o.prep.Witness.PID++ }},
		{"barrier", func(o *updateRecoveryOperation) { o.prep.Barrier.EarlierBootID = updateExitOldBoot }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.renew(t)
			op := recoverySourceOperation(t, f)
			before := op
			row.change(&op)
			if reflect.DeepEqual(op, before) {
				t.Fatal("fixture left the checked preparation unchanged")
			}
			fd := recoverySourceWatch(t)
			_, err := unix.InotifyAddWatch(fd, f.store.cell.path("pg", "base", "100"), unix.IN_OPEN)
			updateHoldCheck(t, err)
			if got, err := recoverySourceRead(t, &f.store, op); err == nil || got != (updateRecoverySource{}) {
				t.Fatal("mismatched operation evidence reached a recovery answer")
			}
			if recoverySourceWatchedEvents(t, fd) != 0 {
				t.Fatal("mismatched operation evidence reached the held source")
			}
		})
	}

	t.Run("replaced_between_reads", func(t *testing.T) {
		f := newDisposalFixture(t, nil)
		f.renew(t)
		op := recoverySourceOperation(t, f)
		if op.prep.Barrier.Method != updateBarrierEarlierBoot {
			t.Fatal("fixture did not start with an independently valid earlier-boot witness")
		}
		updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
			replacement := d.prep
			replacement.Witness.PID++
			raw, err := f.store.updatePreparationBytes(replacement)
			updateHoldCheck(t, err)
			dir := filepath.Dir(f.copyDir)
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationName), raw, 0o600))
			set, _, err := f.store.readUpdatePreparationSet(t.Context(), dir)
			updateHoldCheck(t, err)
			if set.Witness != replacement.Witness {
				t.Fatal("replacement preparation set was not independently readable")
			}
			if got, err := d.observeUpdateRecoverySource(op, "", "", false); err == nil || got != (updateRecoverySource{}) {
				t.Fatal("valid replacement preparation changed the original hold's witness")
			}
			return nil
		}))
	})
}

func TestUpdateRecoverySourceService(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"earlier_boot", nil},
		{"protective_stop", nil},
		{"transition", errUpdateServiceTransition},
		{"fault", errUpdateServiceFault},
		{"five_failures", errUpdateServiceCircuit},
		{"maintenance", errUpdateServiceMaint},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.renew(t)
			op := recoverySourceOperation(t, f)
			boot, err := serviceBootID()
			updateHoldCheck(t, err)
			if !validUpdateBarrierBoot(boot) || boot == op.prep.Barrier.BootID {
				t.Fatal("test did not acquire a valid current boot different from the preparation")
			}
			if row.name != "earlier_boot" {
				writeUpdateColdServiceRefusal(t, f, row.want)
			}
			before := recoverySourceInstallationImage(t, &f.store, f.copyDir)
			effects := recoverySourceNoEffects(t, &f.store)
			if got, err := recoverySourceRead(t, &f.store, op); err != nil || got.location != updateRecoveryAtRoot {
				t.Fatalf("held recovery used a fresh admission check: %v", err)
			}
			if recoverySourceWatchedEvents(t, effects) != 0 || !maps.Equal(before, recoverySourceInstallationImage(t, &f.store, f.copyDir)) {
				t.Fatal("recovery changed present service state")
			}
			fence := f.store.cell.path("journal", "maintenance.json")
			updateHoldCheck(t, os.Remove(fence))
			// This is a fresh-admission control without the existing fence.
			if _, err := f.store.cold.observeUpdateCold(t.Context(), nil); err != row.want {
				t.Fatalf("fresh admission returned %v, want %v", err, row.want)
			}
		})
	}
}

func TestUpdateRecoverySourceExclusion(t *testing.T) {
	for _, name := range []string{"live_launch", "pending_launch", "unreadable_lease", "fence_time", "absent_fence", "foreign_fence", "own_fence_removal", "other_hold_removal"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.renew(t)
			op := recoverySourceOperation(t, f)
			cell := f.store.cell
			fence := cell.path("journal", "maintenance.json")
			var want error
			switch name {
			case "live_launch", "pending_launch":
				record := ProcessRecord{Root: cell.cfg.Root, Component: "postgres", InstallationID: f.key.installation}
				record.LaunchPending = name == "pending_launch"
				if !record.LaunchPending {
					record.PID = os.Getpid()
					birth, live, err := updateColdProcessIdentity(record.PID)
					updateHoldCheck(t, err)
					if !live {
						t.Fatal("fixture launch is not alive")
					}
					record.StartTime, record.BootID = birth, linuxRecordBoot(birth)
				}
				updateHoldCheck(t, writeAtomic(cell.path("run", "postgres.json"), record, nil))
			case "unreadable_lease":
				lease := cell.path("service", "lease.json")
				updateHoldCheck(t, os.WriteFile(lease, []byte("{}"), 0o600))
				updateHoldCheck(t, os.Chmod(lease, 0))
			case "fence_time":
				changed := op.prep.Fence
				changed.Since = changed.Since.Add(time.Second)
				updateHoldCheck(t, writeAtomic(fence, changed, nil))
			case "foreign_fence":
				changed := op.prep.Fence
				changed.OperationID = "foreign-operation"
				updateHoldCheck(t, writeAtomic(fence, changed, nil))
			case "absent_fence":
				updateHoldCheck(t, os.Remove(fence))
				want = errUpdateRecoveryReplayFence
			case "own_fence_removal", "other_hold_removal":
				updateHoldCheck(t, os.Remove(fence))
				record := updateTerminalRecord{
					Version: 1, Operation: op.prep.OperationID, Direction: updateTerminalAborted,
					Events: op.head.revision, Last: op.head.id, Generation: op.prep.Fence.Generation,
					Data: op.prep.Initial.Data, Writer: op.prep.Witness, At: op.prep.Fence.Since,
				}
				body, err := json.Marshal(record)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(f.copyDir), "terminal.json"), body, 0o600))
				op.removal = &updateTerminalRemoval{hold: f.store.hold, cold: f.store.cold, record: record}
				if name == "other_hold_removal" {
					f.renew(t)
					want = errUpdateRecoveryReplayFence
				}
			}
			fd := recoverySourceWatch(t)
			_, err := unix.InotifyAddWatch(fd, cell.path("pg", "base", "100"), unix.IN_OPEN)
			updateHoldCheck(t, err)
			got, err := recoverySourceRead(t, &f.store, op)
			if got != (updateRecoverySource{}) || (name == "own_fence_removal") != (err == nil) ||
				want != nil && !errors.Is(err, want) {
				t.Fatalf("source selection under missing exclusion returned %v, want %v", err, want)
			}
			if recoverySourceWatchedEvents(t, fd) != 0 {
				t.Fatal("opened the old relation with no admissible source inquiry")
			}
		})
	}
}

func TestUpdateRecoverySourceDisposalComparison(t *testing.T) {
	t.Run("unreadable_relation_after_cold_walk", func(t *testing.T) {
		f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
		f.fill(t)
		f.renew(t)
		relation := f.store.cell.path(updateCopyTestRelation)
		tool := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
		raw, err := os.ReadFile(tool)
		updateHoldCheck(t, err)
		script := string(raw) + "\n/bin/chmod 000 -- " + updateCopyTestRelation + "\n"
		updateHoldCheck(t, os.WriteFile(tool, []byte(script), 0o700))
		t.Cleanup(func() { updateHoldCheck(t, os.Chmod(relation, 0o600)) })

		updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
			copyDir, err := statUpdateDisposal(d.parent, updateCopyDirectory)
			updateHoldCheck(t, err)
			copyPG, err := statUpdateDisposal(d.parent, "copy/pg")
			updateHoldCheck(t, err)
			if _, err := d.proveDisposalSource(copyDir, copyPG); !errors.Is(err, errUpdateDisposalSource) {
				t.Fatalf("source comparison accepted a relation that became unreadable after the walk: %v", err)
			}
			if _, err := os.ReadFile(relation); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("fixture relation remains readable: %v", err)
			}
			updateHoldCheck(t, os.Chmod(relation, 0o600))
			return nil
		}))
		if got, err := recoverySourceRead(t, &f.store, recoverySourceOperation(t, f)); err == nil || got != (updateRecoverySource{}) {
			t.Fatal("recovery accepted a source with an unreadable relation")
		}
	})

	t.Run("deletion_is_source", func(t *testing.T) {
		f := newDisposalFixture(t, nil)
		f.seedCopy(t)
		f.renew(t)
		updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
			copyDir, err := statUpdateDisposal(d.parent, updateCopyDirectory)
			updateHoldCheck(t, err)
			old, err := statUpdateDisposal(f.store.hold.directories[0], "pg")
			updateHoldCheck(t, err)
			if _, err := d.proveDisposalSource(copyDir, old); !errors.Is(err, errUpdateDisposalSource) {
				t.Fatalf("direct comparison accepted source as the deletion identity: %v", err)
			}
			return nil
		}))
	})
}

func TestUpdateRecoverySourceHolds(t *testing.T) {
	for _, name := range []string{"entry_installation", "entry_pair", "entry_host", "entry_scope_context", "entry_read_context", "final_installation", "final_pair", "final_host", "final_context"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.renew(t)
			op := recoverySourceOperation(t, f)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if strings.HasPrefix(name, "entry") {
				scope := &updateCommandScope{store: &f.store, ctx: t.Context()}
				switch name {
				case "entry_installation":
					f.store.installation = nil
				case "entry_pair":
					updateHoldCheck(t, f.store.hold.Close())
				case "entry_host":
					updateHoldCheck(t, f.host.Close())
				case "entry_scope_context":
					scope.ctx = ctx
					cancel()
					ctx = t.Context()
				case "entry_read_context":
					cancel()
				}
				fd := recoverySourceWatch(t)
				_, err := unix.InotifyAddWatch(fd, f.store.cell.path("pg", "base", "100"), unix.IN_OPEN)
				updateHoldCheck(t, err)
				if got, err := scope.readUpdateRecoverySource(ctx, op, "", "", false); err == nil || got != (updateRecoverySource{}) {
					t.Fatal("source answer survived a missing or ended entry hold")
				}
				if recoverySourceWatchedEvents(t, fd) != 0 {
					t.Fatal("opened the old relation before revalidating entry holds")
				}
				return
			}

			updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
				d.ctx = ctx
				installation, host := d.store.installation, d.store.cold.hostSession
				installationVisits, hostVisits := 0, 0
				d.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					installationVisits++
					switch name {
					case "final_installation":
						return os.ErrPermission
					case "final_pair":
						updateHoldCheck(t, d.store.hold.Close())
					case "final_context":
						cancel()
					}
					return installation.RevalidateInstallation(ctx, root)
				})
				d.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
					hostVisits++
					if name == "final_host" && installationVisits == 1 {
						updateHoldCheck(t, f.host.Close())
					}
					return host.RevalidateHostSession(ctx, root)
				})
				got, err := d.observeUpdateRecoveryBeforeCommit()
				if installationVisits != 1 || hostVisits < 4 || name == "final_host" && hostVisits != 5 {
					t.Fatalf("final hold visit was not reached after the source checks: installation=%d host=%d", installationVisits, hostVisits)
				}
				if err == nil || got != (updateRecoverySource{}) {
					t.Fatal("finished the source observation with a lost final hold")
				}
				return nil
			}))
		})
	}
}

func TestUpdateRecoverySourceRechecksBeforeCommit(t *testing.T) {
	for _, name := range []string{"copy_folder", "copy_pg", "retained_pg", "old_control"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			if name == "copy_folder" {
				updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
			} else {
				f.seedCopy(t)
			}
			f.renew(t)
			updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
				host := d.store.cold.hostSession
				visits := 0
				d.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
					visits++
					if visits == 2 {
						// The first cold walk has finished, before the
						// source and deletion names are looked at again.
						switch name {
						case "copy_folder":
							updateHoldCheck(t, os.Rename(f.copyDir, f.copyDir+"-saved"))
							updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
						case "copy_pg":
							pg := filepath.Join(f.copyDir, "pg")
							updateHoldCheck(t, os.Rename(pg, pg+"-saved"))
							f.seedCopy(t)
						case "retained_pg":
							updateHoldCheck(t, os.MkdirAll(filepath.Join(filepath.Dir(f.copyDir), "source", "pg"), 0o700))
						case "old_control":
							mutateUpdateWitnessRelation(t, f.store.cell.path("pg", "global", "pg_control"))
						}
					}
					return host.RevalidateHostSession(ctx, root)
				})
				got, err := d.observeUpdateRecoveryBeforeCommit()
				if visits < 2 || err == nil || got != (updateRecoverySource{}) {
					t.Fatal("source recheck accepted a substitution after the first observation")
				}
				return nil
			}))
		})
	}
}
