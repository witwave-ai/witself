//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func writeUpdateStoreFixtureOwner(t *testing.T, c *Cell, id string) {
	t.Helper()
	marker, err := lockfile.EncodeInstallationRecord(c.cfg.Root, strconv.Itoa(os.Geteuid()), id)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldMarker), marker, 0o600))
	manifest := Manifest{
		InstallationID: id, LayoutVersion: LayoutVersion, Installed: true,
		CreatedAt: time.Unix(1700000000, 0).UTC(), Database: localDatabaseName, Role: "localcell",
		Ports:                  Ports{Postgres: 10101, ServerAPI: 10102, ServerHealth: 10103, ServerMetrics: 10104, WorkerHealth: 10105, WorkerMetrics: 10106},
		PrincipalLayoutVersion: PrincipalLayoutVersion, PrincipalRoles: installerRoleNames(),
		AccountID: "acc_aaaaaaaaaaaaaaaa", LastVerifiedSchemaVersion: 100,
	}
	data, err := json.Marshal(manifest)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(c.path("manifest.json"), data, 0o600))
}

func openUpdateStoreFixture(t *testing.T, c *Cell) updateStore {
	t.Helper()
	hold, err := c.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
	return heldUpdateStoreFixture(t, c, hold)
}

type updateStoreTestInstallation func(context.Context, string) error

func (hold updateStoreTestInstallation) RevalidateInstallation(ctx context.Context, root string) error {
	if hold == nil {
		return errUpdateStoreScope
	}
	return hold(ctx, root)
}

func heldUpdateStoreFixture(t *testing.T, c *Cell, hold *UpdateHold) updateStore {
	t.Helper()
	s, err := newUpdateStore(t.Context(), c, hold)
	updateHoldCheck(t, err)
	s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
		if root != c.cfg.Root {
			return errUpdateStoreScope
		}
		return ctx.Err()
	})
	return s
}

func newUpdateStoreFixture(t *testing.T) updateStore {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	c := updateHoldPairFixture(t)
	updateHoldCheck(t, os.Mkdir(c.path("journal"), 0o700))
	writeUpdateStoreFixtureOwner(t, c, "store-installation")
	return openUpdateStoreFixture(t, c)
}

func assertUpdateStoreGeneration(t *testing.T, s updateStore, want int) {
	t.Helper()
	path := s.cell.path("journal", "updates", "high-water.json")
	info, err := os.Lstat(path)
	updateHoldCheck(t, err)
	if info.Mode() != 0o600 {
		t.Fatalf("counter mode = %v, want private regular file", info.Mode())
	}
	data, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	expected, err := json.Marshal(updateCounter{Scope: s.scope, Value: want})
	updateHoldCheck(t, err)
	if string(data) != string(expected) {
		t.Fatalf("durable counter did not preserve scope and generation %d", want)
	}
}

func seedUpdateStoreCounter(t *testing.T, s updateStore, counter updateCounter) {
	t.Helper()
	updateHoldCheck(t, os.MkdirAll(s.cell.path("journal", "updates"), 0o700))
	raw, err := json.Marshal(counter)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "updates", "high-water.json"), raw, 0o600))
}

func TestUpdateStoreCounterFirstAndLater(t *testing.T) {
	s := newUpdateStoreFixture(t)
	for _, want := range []int{2, 3, 4} {
		spent, err := s.spendUpdateGeneration(t.Context(), 0)
		if spent != want || err != nil {
			t.Fatalf("generation = %d, %v, want %d", spent, err, want)
		}
		assertUpdateStoreGeneration(t, s, want)
	}
}

func TestUpdateStoreInstallationHold(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
		reader, err := newUpdateStore(t.Context(), s.cell, s.hold)
		updateHoldCheck(t, err)
		if view, err := reader.readUpdateReapInventory(t.Context()); err != nil || view.counter == nil {
			t.Fatal("reader needed the installation hold")
		}
		if n, err := reader.spendUpdateGeneration(t.Context(), 0); n != 0 || err != errUpdateStoreScope {
			t.Fatal("store without the installation hold spent a generation")
		}
		assertUpdateStoreGeneration(t, s, 2)
		if n, err := s.spendUpdateGeneration(t.Context(), 0); n != 3 || err != nil {
			t.Fatal("refusal without an installation hold ended the operation pair")
		}
	})
	t.Run("reap_missing", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		s.installation = nil
		if err := s.reapUpdatePreparations(t.Context()); err != errUpdateStoreRecord {
			t.Fatal("reap authorized an empty store without the installation hold")
		}
	})
	t.Run("typed_nil", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		s.installation = updateStoreTestInstallation(nil)
		if n, err := s.spendUpdateGeneration(t.Context(), 0); n != 0 || err != errUpdateStoreScope {
			t.Fatal("store accepted a typed nil installation hold")
		}
		if _, err := s.readUpdateReapInventory(t.Context()); err != nil {
			t.Fatal("typed nil installation hold prevented reading")
		}
	})
	t.Run("no_pair", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		s.hold = nil
		s.installation = updateStoreTestInstallation(func(context.Context, string) error {
			t.Fatal("store asked an installation hold before checking the absent operation pair")
			return errUpdateStoreScope
		})
		if n, err := s.spendUpdateGeneration(t.Context(), 0); n != 0 || err != errUpdateStoreScope {
			t.Fatal("store accepted a missing operation pair")
		}
	})
	t.Run("lost_after_file_sync", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
		marker, err := lockfile.AcquireExisting(t.Context(), s.scope.Root, updateHoldMarker)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })
		s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
			return marker.RevalidateAt(ctx, root, updateHoldMarker)
		})
		sync := syncFile
		t.Cleanup(func() { syncFile = sync })
		syncFile = func(f *os.File) error {
			updateHoldCheck(t, sync(f))
			return marker.Close()
		}
		n, err := s.spendUpdateGeneration(t.Context(), 0)
		if n != 0 || err != errUpdateStoreRecord {
			t.Fatal("counter published after the installation hold ended")
		}
		assertUpdateStoreGeneration(t, s, 2)
	})
}

func TestUpdateStoreCounterDirectorySyncEndsHold(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
	originalSync := syncUpdateStoreDirectory
	t.Cleanup(func() { syncUpdateStoreDirectory = originalSync })
	var reached bool
	syncUpdateStoreDirectory = func(dir string) error {
		if dir != s.cell.path("journal", "updates") {
			t.Fatal("counter synced the wrong directory")
		}
		assertUpdateStoreGeneration(t, s, 3)
		reached = true
		return errUpdateStoreRecord
	}
	if spent, err := s.spendUpdateGeneration(t.Context(), 0); spent != 0 || err != errUpdateStoreRecord || !reached {
		t.Fatal("counter did not report its failed directory sync after rename")
	}
	syncUpdateStoreDirectory = originalSync
	if spent, err := s.spendUpdateGeneration(t.Context(), 0); spent != 0 || err != errUpdateStoreScope {
		t.Fatal("counter spent another generation under an uncertain hold")
	}
	assertUpdateStoreGeneration(t, s, 3)
	fresh := updateReapResume(t, s)
	if spent, err := fresh.spendUpdateGeneration(t.Context(), 3); spent != 4 || err != nil {
		t.Fatal("fresh hold did not advance beyond the surviving generation")
	}
}

func TestUpdateStoreCounterNewDirectoryUnprovedEndsHold(t *testing.T) {
	s := newUpdateStoreFixture(t)
	ctx := t.Context()
	journal := s.cell.path("journal")
	updates := s.cell.path("journal", "updates")
	installation := s.installation
	changed := false
	s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
		if !changed {
			_, err := os.Lstat(updates)
			if !errors.Is(err, os.ErrNotExist) {
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.Chmod(journal, 0o744))
				changed = true
			}
		}
		return installation.RevalidateInstallation(ctx, root)
	})
	t.Cleanup(func() { updateHoldCheck(t, os.Chmod(journal, 0o700)) })
	if spent, err := s.spendUpdateGeneration(ctx, 0); spent != 0 || err != errUpdateStoreRecord || !changed {
		t.Fatal("spend did not refuse the journal made public after creating the updates directory")
	}
	updateReapAbsent(t, s.cell.path("journal", "updates", "high-water.json"))
	updateHoldCheck(t, os.Chmod(journal, 0o700))
	if s.checkUpdateStore(ctx) {
		t.Fatal("restoring the journal mode revived the hold after an unproved directory publication")
	}
}

func TestUpdateStoreCounterCut(t *testing.T) {
	t.Run("before_increase", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		originalSync := syncFile
		t.Cleanup(func() { syncFile = originalSync })
		attempts := 0
		syncFile = func(f *os.File) error {
			attempts++
			if attempts == 2 {
				assertUpdateStoreGeneration(t, s, 1)
				return errors.New("cut before increase")
			}
			return originalSync(f)
		}
		spent, err := s.spendUpdateGeneration(t.Context(), 0)
		syncFile = originalSync
		if spent != 0 || err == nil || attempts != 2 {
			t.Fatalf("cut returned %d, %v after %d file syncs", spent, err, attempts)
		}
		assertUpdateStoreGeneration(t, s, 1)
		updateHoldCheck(t, s.hold.Close())
		resumed := openUpdateStoreFixture(t, s.cell)
		if spent, err = resumed.spendUpdateGeneration(t.Context(), 0); spent != 2 || err != nil {
			t.Fatalf("resume after pre-increase cut = %d, %v, want 2", spent, err)
		}
	})
	t.Run("after_increase", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		spent, err := s.spendUpdateGeneration(t.Context(), 0)
		if spent != 2 || err != nil {
			t.Fatalf("initial spend = %d, %v", spent, err)
		}
		assertUpdateStoreGeneration(t, s, 2)
		// The first holder ends before writing a preparation or an opener.
		updateHoldCheck(t, s.hold.Close())
		resumed := openUpdateStoreFixture(t, s.cell)
		if spent, err = resumed.spendUpdateGeneration(t.Context(), 0); spent != 3 || err != nil {
			t.Fatalf("resume after durable increase = %d, %v, want 3", spent, err)
		}
		assertUpdateStoreGeneration(t, resumed, 3)
	})
}

func TestUpdateStoreCounterMissingHistory(t *testing.T) {
	for _, row := range []struct {
		name, artifact, data string
		minimum              int
	}{
		{name: "known_lower_bound", minimum: 2},
		{name: "unexplained_residue", artifact: "updates/foreign", data: "unknown"},
		{name: "retained_current_reference", artifact: "updates/current.json", data: "retained"},
		{name: "fence", artifact: "maintenance.json", data: "fence"},
		{name: "standalone_update_intent", artifact: "update-earlier.intent.json", data: "intent"},
		{name: "closed_opener", artifact: "operations.jsonl", data: `{"operation":"update","step":"operation","state":"started","at":"2026-12-30T00:00:00Z","update_id":"earlier"}` + "\n" +
			`{"operation":"update","step":"operation","state":"done","at":"2026-12-30T00:00:01Z"}` + "\n" +
			`{"operation":"stop","step":"operation","state":"started","at":"2026-12-30T00:00:02Z"}` + "\n" +
			`{"operation":"stop","step":"operation","state":"done","at":"2026-12-30T00:00:03Z"}` + "\n"},
		{name: "torn_opener", artifact: "operations.jsonl", data: `{"operation":"update","step":"operation"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			if row.artifact != "" {
				path := s.cell.path("journal", row.artifact)
				updateHoldCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
				updateHoldCheck(t, os.WriteFile(path, []byte(row.data), 0o600))
			}
			spent, err := s.spendUpdateGeneration(t.Context(), row.minimum)
			if spent != 0 || !errors.Is(err, errUpdateHistoryMissing) {
				t.Fatalf("missing counter returned %d, %v, want missing history", spent, err)
			}
			if _, err := os.Lstat(s.cell.path("journal", "updates", "high-water.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("missing-history refusal initialized a counter")
			}
		})
	}
}

func TestUpdateStoreCounterRefusesChangedScope(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateStoreScope)
	}{
		{"uid", func(s *updateStoreScope) { s.UID += "1" }},
		{"root", func(s *updateStoreScope) { s.Root += "-other" }},
		{"installation", func(s *updateStoreScope) { s.InstallationID += "-other" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			counter := updateCounter{Scope: s.scope, Value: 3}
			row.change(&counter.Scope)
			seedUpdateStoreCounter(t, s, counter)
			spent, err := s.spendUpdateGeneration(t.Context(), 0)
			if spent != 0 || !errors.Is(err, errUpdateStoreScope) {
				t.Fatalf("counter in other scope returned %d, %v, want scope refusal", spent, err)
			}
			s.scope = counter.Scope
			assertUpdateStoreGeneration(t, s, 3)
		})
	}
}

func TestUpdateStoreCounterReplacementAtSamePath(t *testing.T) {
	s := newUpdateStoreFixture(t)
	c := s.cell
	const saved = "-saved"
	seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: 4})
	counterPath := c.path("journal", "updates", "high-water.json")
	oldCounter, err := os.ReadFile(counterPath)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Rename(c.cfg.Root, c.cfg.Root+saved))
	updateHoldCheck(t, os.Mkdir(c.cfg.Root, 0o700))
	updateHoldCheck(t, os.Mkdir(c.path("run"), 0o700))
	updateHoldCheck(t, os.MkdirAll(filepath.Dir(counterPath), 0o700))
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile} {
		updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
	}
	writeUpdateStoreFixtureOwner(t, c, "different-installation")
	updateHoldCheck(t, os.WriteFile(counterPath, oldCounter, 0o600))
	if spent, err := s.spendUpdateGeneration(t.Context(), 0); spent != 0 || !errors.Is(err, errUpdateStoreScope) {
		t.Fatalf("old hold used a replaced root: %d, %v", spent, err)
	}
	replacement := openUpdateStoreFixture(t, c)
	if spent, err := replacement.spendUpdateGeneration(t.Context(), 0); spent != 0 || !errors.Is(err, errUpdateStoreScope) {
		t.Fatalf("new installation used the old counter: %d, %v", spent, err)
	}
	assertUpdateStoreGeneration(t, s, 4)
}

func TestUpdateStoreCounterBounds(t *testing.T) {
	t.Run("regression", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: 5})
		if spent, err := s.spendUpdateGeneration(t.Context(), 6); spent != 0 || !errors.Is(err, errUpdateCounterBackward) {
			t.Fatalf("counter below known history returned %d, %v", spent, err)
		}
		assertUpdateStoreGeneration(t, s, 5)
	})
	t.Run("exhaustion", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: math.MaxInt - 1})
		if spent, err := s.spendUpdateGeneration(t.Context(), math.MaxInt-1); spent != math.MaxInt || err != nil {
			t.Fatalf("last available value returned %d, %v", spent, err)
		}
		if spent, err := s.spendUpdateGeneration(t.Context(), math.MaxInt); spent != 0 || !errors.Is(err, errUpdateCounterFull) {
			t.Fatalf("exhausted counter returned %d, %v", spent, err)
		}
		assertUpdateStoreGeneration(t, s, math.MaxInt)
	})
}

func TestUpdateStoreReferenceImages(t *testing.T) {
	initial := updateRetainedReference{
		Scope:   updateStoreScope{InstallationID: "cell-1", Root: "/cell-1", UID: "1000"},
		Counter: 2, Lineage: "lineage-1", Data: "source-1",
	}
	preparation := updatePreparation{Initial: initial, Data: "target-1"}
	for _, row := range []struct {
		name                  string
		change                func(*updateRetainedReference)
		wantNew, wantAccepted bool
	}{
		{"old", func(*updateRetainedReference) {}, false, true},
		{"new", func(r *updateRetainedReference) { r.Data = "target-1" }, true, true},
		{"wrong_installation", func(r *updateRetainedReference) { r.Scope.InstallationID = "cell-2" }, false, false},
		{"wrong_root", func(r *updateRetainedReference) { r.Scope.Root = "/cell-2" }, false, false},
		{"wrong_uid", func(r *updateRetainedReference) { r.Scope.UID = "1001" }, false, false},
		{"wrong_counter", func(r *updateRetainedReference) { r.Counter++ }, false, false},
		{"wrong_lineage", func(r *updateRetainedReference) { r.Lineage = "lineage-2" }, false, false},
		{"wrong_data", func(r *updateRetainedReference) { r.Data = "third-data" }, false, false},
		{"new_with_wrong_counter", func(r *updateRetainedReference) { r.Data = "target-1"; r.Counter++ }, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			observed := initial
			row.change(&observed)
			successor, valid := preparation.updateReferenceImage(observed)
			if successor != row.wantNew || valid != row.wantAccepted {
				t.Fatalf("successor, valid = %t, %t, want %t, %t", successor, valid, row.wantNew, row.wantAccepted)
			}
			if preparation.Initial != initial {
				t.Fatal("reference observation changed the initial record")
			}
		})
	}
	t.Run("identical_images", func(t *testing.T) {
		preparation.Data = initial.Data
		if successor, valid := preparation.updateReferenceImage(initial); successor || valid {
			t.Fatal("accepted an observation when both reference images are identical")
		}
	})
}

func updateStorePreparationFixture(t *testing.T, s *updateStore) updatePreparationInput {
	t.Helper()
	return updateStorePreparationForTarget(t.Context(), t, s,
		updateComponentSetIdentity{ManifestDigest: strings.Repeat("a", 64), Sequence: 2, Tag: "v2", Channel: "stable"},
		"stable-2-aaaaaaaaaaaaaaaa")
}

func updateStorePreparationForTarget(ctx context.Context, t *testing.T, s *updateStore, target updateComponentSetIdentity, generation string) updatePreparationInput {
	t.Helper()
	gen, err := s.spendUpdateGeneration(ctx, 0)
	updateHoldCheck(t, err)
	owner, reason := s.cell.readUpdateStableOwner(ctx, s.hold)
	if reason != 0 {
		t.Fatal("stable owner not established")
	}
	boot := "linux:993dec2a-a76a-43a5-a4a2-639b6af30237"
	witness, ok := update.PreparationWitnessFromLinuxLease(boot, boot+":84", 42)
	if !ok {
		t.Fatal("fixture witness invalid")
	}
	inventory := strings.Repeat("b", 64)
	prep := updatePreparation{
		Initial:     updateRetainedReference{Scope: s.scope, Counter: gen, Lineage: "lineage", Data: "source-data"},
		OperationID: s.operation, Owner: owner, Witness: witness, StopEpoch: 7, SourceInventory: inventory,
		SourceSystem: "1",
		Fence:        maintenanceFence{Generation: gen, OperationID: s.operation, Since: time.Unix(1700000001, 0).UTC()},
		Target:       target,
		Generation:   generation, Data: "target-data",
		Barrier: updateBarrierRecord{Version: 1, Method: updateBarrierCensus, InstallationID: s.scope.InstallationID,
			BootID: boot, Passes: processCensusPasses, Observer: witness, SourceDigest: inventory},
	}
	plan, journal := updatePlanFixture(prep)
	prep.Entry = plan.TargetMember.EntryIdentity(prep.Generation, plan.TargetAnchor.Document)
	bindUpdatePlanFixture(t, &prep, plan, journal)
	return updatePreparationInput{prep, plan, journal}
}

func TestUpdateStorePreparationPublication(t *testing.T) {
	s := newUpdateStoreFixture(t)
	first := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), first))
	dir := s.cell.path("journal", "updates", first.OperationID)
	raw, err := s.updatePreparationRecords(first.updatePreparation, first.plan, first.journal)
	updateHoldCheck(t, err)
	for i, name := range updatePreparationNames {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		updateHoldCheck(t, err)
		got, err := os.ReadFile(path)
		updateHoldCheck(t, err)
		if info.Mode() != 0o600 || !bytes.Equal(got, raw[i]) {
			t.Fatalf("record %s changed or was published with the wrong mode", name)
		}
	}
	view, preparation, err := s.observeUpdatePreparation(t.Context(), dir, raw)
	if view != updateTxnPresent || err != nil {
		t.Fatalf("whole preparation = %v, %v", view, err)
	}
	if preparation.Barrier != first.Barrier {
		t.Fatal("preparation reader did not return the typed barrier")
	}
	if err := s.publishUpdatePreparation(t.Context(), first); err != errUpdateStoreRecord {
		t.Fatalf("replacement of immutable preparation returned %v", err)
	}
	second := updateStorePreparationFixture(t, &s)
	if second.StopEpoch != first.StopEpoch || second.Initial.Counter != first.Initial.Counter+1 || second.OperationID == first.OperationID {
		t.Fatal("repeated handoff revision did not spend a distinct generation and operation ID")
	}
	if err := s.publishUpdatePreparation(t.Context(), first); err != errUpdateStoreRecord {
		t.Fatalf("spent generation reuse returned %v", err)
	}
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), second))
	for i, name := range updatePreparationNames {
		after, err := os.ReadFile(filepath.Join(dir, name))
		updateHoldCheck(t, err)
		if !bytes.Equal(after, raw[i]) {
			t.Fatalf("later preparation modified %s", name)
		}
	}
	for _, name := range []string{"operations.jsonl", "maintenance.json"} {
		if _, err := os.Lstat(s.cell.path("journal", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preparation created %s", name)
		}
	}
}

func TestUpdateStorePreparationCuts(t *testing.T) {
	type cut struct{ file, effect string }
	cuts := []cut{{"", "mkdir"}, {"", "parent-sync"}}
	for _, name := range updatePreparationNames {
		for _, effect := range []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
			cuts = append(cuts, cut{name, effect})
		}
	}
	for i, point := range cuts {
		t.Run(point.file+"/"+point.effect, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			p := updateStorePreparationFixture(t, &s)
			expected, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
			updateHoldCheck(t, err)
			dir := s.cell.path("journal", "updates", p.OperationID)
			if view, _, err := s.observeUpdatePreparation(t.Context(), dir, expected); view != updateTxnAbsent || err != nil {
				t.Fatalf("missing operation = %v, %v", view, err)
			}
			var effected []cut
			afterUpdatePreparationEffect = func(file, effect string) error {
				effected = append(effected, cut{file, effect})
				if (cut{file, effect}) == point {
					return errUpdateStoreRecord
				}
				return nil
			}
			t.Cleanup(func() { afterUpdatePreparationEffect = nil })
			if err := s.publishUpdatePreparation(t.Context(), p); err != errUpdateStoreRecord {
				t.Fatalf("cut publication returned %v", err)
			}
			if !slices.Equal(effected, cuts[:i+1]) {
				t.Fatal("publication did not stop at the selected effect")
			}
			if view, _, _ := s.observeUpdatePreparation(t.Context(), dir, expected); view != updateTxnUnknown {
				t.Fatalf("interrupted author observation = %v", view)
			}
			fresh := updateReapResume(t, s)
			want := updateTxnUnknown
			if point.file == updatePreparationName && (point.effect == "record-rename" || point.effect == "directory-sync") {
				want = updateTxnPresent
			}
			if view, _, err := fresh.observeUpdatePreparation(t.Context(), dir, expected); view != want || err != nil {
				t.Fatalf("independent observation = %v, %v; want %v", view, err, want)
			}
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
		})
	}
}

func TestUpdateStorePreparationRefusals(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	for _, row := range []struct {
		name string
		edit func(*updatePreparation)
		want error
	}{
		{"scope", func(p *updatePreparation) { p.Initial.Scope.Root = "/foreign" }, errUpdateStoreRecord},
		{"spend", func(p *updatePreparation) { p.Initial.Counter++; p.Fence.Generation++ }, errUpdateStoreRecord},
		{"operation", func(p *updatePreparation) { p.OperationID = "other"; p.Fence.OperationID = "other" }, errUpdateStoreRecord},
		{"owner", func(p *updatePreparation) { p.Owner.Host = "foreign-host" }, errUpdateStoreScope},
		{"fence_generation", func(p *updatePreparation) { p.Fence.Generation++ }, errUpdateStoreRecord},
		{"fence_operation", func(p *updatePreparation) { p.Fence.OperationID = "other" }, errUpdateStoreRecord},
		{"fence_time", func(p *updatePreparation) { p.Fence.Since = p.Fence.Since.In(time.FixedZone("UTC", 3600)) }, errUpdateStoreRecord},
		{"witness", func(p *updatePreparation) { p.Witness.PID = 0 }, errUpdateStoreRecord},
		{"stop_epoch", func(p *updatePreparation) { p.StopEpoch = 0 }, errUpdateStoreRecord},
		{"barrier_observer", func(p *updatePreparation) { p.Barrier.Observer.PID++ }, errUpdateStoreRecord},
		{"source_inventory", func(p *updatePreparation) { p.SourceInventory = "" }, errUpdateStoreRecord},
		{"source_system", func(p *updatePreparation) { p.SourceSystem = "" }, errUpdateStoreRecord},
		{"target_set", func(p *updatePreparation) { p.Target.Sequence = 0 }, errUpdateStoreRecord},
		{"target_generation", func(p *updatePreparation) { p.Generation = "" }, errUpdateStoreRecord},
		{"target_entry", func(p *updatePreparation) { p.Entry = "" }, errUpdateStoreRecord},
		{"target_binding", func(p *updatePreparation) { p.BindingPlan = "" }, errUpdateStoreRecord},
		{"candidate_data", func(p *updatePreparation) { p.Data = p.Initial.Data }, errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := p
			row.edit(&changed.updatePreparation)
			if row.name == "spend" {
				seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: changed.Initial.Counter})
				t.Cleanup(func() {
					seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: p.Initial.Counter})
				})
			}
			if err := s.publishUpdatePreparation(t.Context(), changed); err != row.want {
				t.Fatalf("preparation returned %v, want %v", err, row.want)
			}
			if _, err := os.Lstat(s.cell.path("journal", "updates", changed.OperationID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused preparation created its operation directory")
			}
		})
	}
}

func TestUpdateStorePreparationReaderRequiresBarrier(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	records, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
	updateHoldCheck(t, err)
	dir := s.cell.path("journal", "updates", p.OperationID)
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	for i, name := range updatePreparationNames[:2] {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), records[i], 0o600))
	}
	for _, row := range []struct {
		name string
		edit func(*updatePreparation)
	}{
		{"missing", func(p *updatePreparation) { p.Barrier = updateBarrierRecord{} }},
		{"foreign", func(p *updatePreparation) { p.Barrier.InstallationID = "foreign" }},
		{"changed_inventory", func(p *updatePreparation) { p.Barrier.SourceDigest = strings.Repeat("c", 64) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := p.updatePreparation
			row.edit(&changed)
			if _, err := s.updatePreparationBytes(changed); err != errUpdateStoreRecord {
				t.Fatalf("preparation writer admitted a different barrier: %v", err)
			}
			// Matching bytes are insufficient when the stored preparation is invalid.
			raw, err := json.Marshal(changed)
			updateHoldCheck(t, err)
			if row.name == "missing" {
				fields := bytes.LastIndex(raw, []byte(`,"Barrier":`))
				if fields < 0 {
					t.Fatal("preparation fixture has no barrier slot")
				}
				raw = append(raw[:fields], '}')
			}
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationName), raw, 0o600))
			expected := records
			expected[2] = raw
			if view, got, err := s.observeUpdatePreparation(t.Context(), dir, expected); view != updateTxnUnknown ||
				got.Barrier != (updateBarrierRecord{}) || err != errUpdateStoreRecord {
				t.Fatalf("preparation reader admitted a different barrier: %v, %v", view, err)
			}
		})
	}
}

func TestUpdateStorePreparationRecordAgreement(t *testing.T) {
	s := newUpdateStoreFixture(t)
	input := updateStorePreparationFixture(t, &s)
	dir := s.cell.path("journal", "updates", input.OperationID)
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	for _, row := range []struct {
		name   string
		change func(*updatePreparationInput)
	}{
		{"target_entry", func(p *updatePreparationInput) { p.plan.TargetMember.Path = "bin/other-host" }},
		{"target_path", func(p *updatePreparationInput) {
			p.plan.TargetMember.Path = "bin/../host"
			p.Entry = p.plan.TargetMember.EntryIdentity(p.Generation, p.plan.TargetAnchor.Document)
		}},
		{"target_role", func(p *updatePreparationInput) {
			p.plan.TargetMember.Role = "server"
			p.Entry = p.plan.TargetMember.EntryIdentity(p.Generation, p.plan.TargetAnchor.Document)
		}},
		{"target_digest", func(p *updatePreparationInput) {
			p.plan.TargetMember.Digest = "member"
			p.Entry = p.plan.TargetMember.EntryIdentity(p.Generation, p.plan.TargetAnchor.Document)
		}},
		{"stop_epoch", func(p *updatePreparationInput) { p.StopEpoch-- }},
		{"source_custody", func(p *updatePreparationInput) {
			p.SourceInventory = update.Digest([]byte("different stopped source"))
			p.Barrier.SourceDigest = p.SourceInventory
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed)
			rawPlan, err := changed.plan.updatePlanBytes(changed.journal)
			updateHoldCheck(t, err)
			changed.BindingPlan = update.Digest(rawPlan)
			rawPrep, err := s.updatePreparationBytes(changed.updatePreparation)
			updateHoldCheck(t, err)
			if _, err := s.updatePreparationRecords(changed.updatePreparation, changed.plan, changed.journal); err != errUpdateStoreRecord {
				t.Errorf("writer admitted disagreeing records: %v", err)
			}
			for i, raw := range [3][]byte{changed.journal, rawPlan, rawPrep} {
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationNames[i]), raw, 0o600))
			}
			if _, _, err := s.readUpdatePreparationSet(t.Context(), dir); err != errUpdateStoreRecord {
				t.Errorf("reader admitted disagreeing records: %v", err)
			}
		})
	}
}

func TestUpdateStorePreparationBound(t *testing.T) {
	s := newUpdateStoreFixture(t)
	target := s.cell.path("journal", "bounded-record.json")
	if err := s.writeUpdateStoreRecord(t.Context(), target, nil, make([]byte, updateStoreMaxBytes+1)); err != errUpdateStoreRecord {
		t.Fatalf("oversized publication returned %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oversized publication modified the target")
	}
}

func TestUpdateStorePreparationRevalidatesBeforeRename(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	originalSync := syncFile
	t.Cleanup(func() { syncFile = originalSync })
	syncFile = func(f *os.File) error {
		syncFile = originalSync
		if err := originalSync(f); err != nil {
			return err
		}
		return os.Rename(s.cell.path(".owner.lock"), s.cell.path(".owner.lock.moved"))
	}
	if err := s.publishUpdatePreparation(t.Context(), p); err != errUpdateStoreRecord {
		t.Fatalf("preparation with lost operation pair returned %v", err)
	}
	path := s.cell.path("journal", "updates", p.OperationID, updateOldJournalName)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preparation was published after losing its operation pair")
	}
	if pending, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".pending-*")); err != nil || len(pending) != 1 {
		t.Fatal("publication removed its temporary record after losing its operation pair")
	}
}

func TestUpdateStoreColdBinding(t *testing.T) {
	s := newUpdateStoreFixture(t)
	var hostErr error
	source := updateColdSource{s.cell, s.hold, s.scope.InstallationID, updateColdTestHost(func(_ context.Context, root string) error {
		if root != s.scope.Root {
			t.Fatal("host was checked for another root")
		}
		return hostErr
	})}
	for _, row := range []struct {
		name   string
		change func(*updateColdSource)
	}{
		{"cell", func(source *updateColdSource) { source.cell = &Cell{} }},
		{"pair", func(source *updateColdSource) { source.hold = &UpdateHold{} }},
		{"installation", func(source *updateColdSource) { source.installationID = "other" }},
		{"host", func(source *updateColdSource) { source.hostSession = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			foreign := source
			row.change(&foreign)
			if _, err := s.underUpdateColdSource(foreign); err != errUpdateStoreScope {
				t.Fatal("foreign or incomplete cold source bound to the store")
			}
		})
	}
	bound, err := s.underUpdateColdSource(source)
	updateHoldCheck(t, err)
	if _, err := bound.underUpdateColdSource(source); err != errUpdateStoreScope {
		t.Fatal("bound store accepted a replacement host guard")
	}
	if !bound.checkUpdateStore(t.Context()) {
		t.Fatal("bound store refused its current holds")
	}
	hostErr = errUpdateColdHold
	if spent, err := bound.spendUpdateGeneration(t.Context(), 0); spent != 0 || err != errUpdateStoreScope {
		t.Fatal("bound store spent a counter after losing its host hold")
	}
	hostErr = nil
	if bound.checkUpdateStore(t.Context()) {
		t.Fatal("bound store recovered mutation authority after a failed host check")
	}
}

// Break O only once the tested record open has encountered the real lease.
func loseUpdateStorePairAtLease(t *testing.T, s updateStore, path string) <-chan error {
	t.Helper()
	lease := leaseTaken(t, &writerLease{lease: unix.F_WRLCK}, path)
	t.Cleanup(lease.close)
	result := make(chan error, 1)
	go func() {
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		poll := time.NewTicker(time.Millisecond)
		defer poll.Stop()
		for {
			if lease.broken() {
				err := os.Rename(s.cell.path(".owner.lock"), s.cell.path(".owner.lock.moved"))
				lease.release()
				result <- err
				return
			}
			select {
			case <-timer.C:
				lease.release()
				result <- errors.New("record read did not reach the lease")
				return
			case <-poll.C:
			}
		}
	}()
	return result
}

func TestUpdateStoreCounterChecksAfterLeasedRead(t *testing.T) {
	for _, at := range []string{"before_rename", "final_readback"} {
		t.Run(at, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
			path := s.cell.path("journal", "updates", "high-water.json")
			var lost <-chan error
			want := 2
			if at == "before_rename" {
				original := syncFile
				t.Cleanup(func() { syncFile = original })
				syncFile = func(f *os.File) error {
					if err := original(f); err != nil {
						return err
					}
					lost = loseUpdateStorePairAtLease(t, s, path)
					return nil
				}
			} else {
				want = 3
				prior, err := os.Lstat(path)
				updateHoldCheck(t, err)
				s, err = s.underUpdateColdSource(updateColdSource{s.cell, s.hold, s.scope.InstallationID, updateColdTestHost(func(context.Context, string) error {
					got, err := os.Lstat(path)
					updateHoldCheck(t, err)
					if lost == nil && !os.SameFile(prior, got) {
						lost = loseUpdateStorePairAtLease(t, s, path)
					}
					return nil
				})})
				updateHoldCheck(t, err)
			}
			spent, err := s.spendUpdateGeneration(t.Context(), 0)
			if lost == nil {
				t.Fatal("counter did not reach the leased-read cut")
			}
			updateHoldCheck(t, <-lost)
			if spent != 0 || err != errUpdateStoreRecord || s.issued != 0 || s.operation != "" {
				t.Fatal("counter issued a generation after losing its operation pair during a record read")
			}
			assertUpdateStoreGeneration(t, s, want)
		})
	}
}

func TestUpdateStoreEnsureChecksAfterLeasedRead(t *testing.T) {
	for _, at := range []string{"prior", "readback"} {
		t.Run(at, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			path := s.cell.path("journal", "immutable-record")
			image := []byte("durable image")
			updateHoldCheck(t, os.WriteFile(path, image, 0o600))
			var lost <-chan error
			if at == "prior" {
				lost = loseUpdateStorePairAtLease(t, s, path)
			}
			original := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = original })
			synced := false
			syncUpdateJournalDirectory = func(pathDir string) error {
				synced = true
				if err := original(pathDir); err != nil {
					return err
				}
				if at == "readback" {
					lost = loseUpdateStorePairAtLease(t, s, path)
				}
				return nil
			}
			err := s.ensureUpdateStoreRecord(t.Context(), path, image)
			if lost == nil {
				t.Fatal("ensure did not reach the leased-read cut")
			}
			updateHoldCheck(t, <-lost)
			if synced != (at == "readback") {
				t.Fatal("ensure synced the directory across the refused hold check")
			}
			if err != errUpdateStoreRecord {
				t.Fatal("ensure succeeded after losing the operation pair during its read")
			}
		})
	}
}

func TestUpdateStoreEnsureDirectorySyncEndsHold(t *testing.T) {
	s := newUpdateStoreFixture(t)
	path := s.cell.path("journal", "immutable-fixture")
	image := []byte("visible record")
	updateHoldCheck(t, os.WriteFile(path, image, 0o600))
	originalSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = originalSync })
	var reached bool
	syncUpdateJournalDirectory = func(dir string) error {
		reached = dir == filepath.Dir(path)
		return errUpdateStoreRecord
	}
	if err := s.ensureUpdateStoreRecord(t.Context(), path, image); err != errUpdateStoreRecord || !reached {
		t.Fatal("ensure did not report the directory sync failure")
	}
	syncUpdateJournalDirectory = originalSync
	if err := s.ensureUpdateStoreRecord(t.Context(), path, image); err != errUpdateStoreRecord {
		t.Fatal("ensure settled the record again under an uncertain hold")
	}
	fresh := updateReapResume(t, s)
	updateHoldCheck(t, fresh.ensureUpdateStoreRecord(t.Context(), path, image))
}

func TestUpdateStoreRefusalBeforeEffectKeepsHold(t *testing.T) {
	for _, row := range []struct {
		name string
		fail func(updateStore, context.Context, string) error
	}{
		{"write", func(s updateStore, ctx context.Context, path string) error {
			return s.writeUpdateStoreRecord(ctx, path, nil, []byte("replacement"))
		}},
		{"ensure", func(s updateStore, ctx context.Context, path string) error {
			return s.ensureUpdateStoreRecord(ctx, path, []byte("replacement"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			path := s.cell.path("journal", "existing")
			prior, next := []byte("prior"), []byte("next")
			updateHoldCheck(t, os.WriteFile(path, prior, 0o600))
			if err := row.fail(s, t.Context(), path); err != errUpdateStoreRecord {
				t.Fatal("store accepted a mismatched prior record")
			}
			if err := s.writeUpdateStoreRecord(t.Context(), path, prior, next); err != nil {
				t.Fatal("a refusal before any effect ended the hold")
			}
			updateReapFileUnchanged(t, path, next)
		})
	}
}

func TestUpdateStoreImmutableRetry(t *testing.T) {
	s := newUpdateStoreFixture(t)
	path := s.cell.path("journal", "immutable-fixture")
	first := []byte("first")
	updateHoldCheck(t, s.ensureUpdateStoreRecord(t.Context(), path, first))
	original, err := os.Stat(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, s.ensureUpdateStoreRecord(t.Context(), path, first))
	if err := s.ensureUpdateStoreRecord(t.Context(), path, []byte("other")); !errors.Is(err, errUpdateStoreRecord) {
		t.Fatalf("conflicting immutable write returned %v", err)
	}
	got, err := os.Stat(path)
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	if !os.SameFile(original, got) || string(raw) != string(first) {
		t.Fatal("immutable retry replaced the first record")
	}
}

func TestUpdateStorePreparationObserverZeroFill(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	expected, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
	updateHoldCheck(t, err)
	dir := s.cell.path("journal", "updates", p.OperationID)
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	for i, name := range updatePreparationNames[:2] {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), expected[i], 0o600))
	}
	partial := expected[2][:len(expected[2])/2]
	for _, row := range []struct {
		name string
		size int
		tail byte
		want error
	}{
		{"attributable", len(expected[2]), 0, nil},
		{"foreign", len(expected[2]), 'x', errUpdateStoreRecord},
		{"oversized", updateStoreMaxBytes + 1, 0, errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := make([]byte, row.size)
			copy(raw, partial)
			raw[len(raw)-1] = row.tail
			path := filepath.Join(dir, ".pending-1")
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			if state, _, err := s.observeUpdatePreparation(t.Context(), dir, expected); state != updateTxnUnknown || err != row.want {
				t.Fatal("preparation observer misclassified the bounded zero-filled prefix")
			}
			updateReapFileUnchanged(t, path, raw)
		})
	}
}

func TestUpdateStorePreparationObserverRefusals(t *testing.T) {
	for _, row := range []string{"wrong_order", "fourth_name", "foreign_pending", "foreign_journal", "foreign_journal_prefix", "public_plan", "unsettled_directory"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p := updateStorePreparationFixture(t, &s)
			expected, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
			updateHoldCheck(t, err)
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
			dir := s.cell.path("journal", "updates", p.OperationID)
			path := func(name string) string { return filepath.Join(dir, name) }
			switch row {
			case "wrong_order":
				updateHoldCheck(t, os.Remove(path(updateOldJournalName)))
			case "fourth_name":
				updateHoldCheck(t, os.WriteFile(path("another"), nil, 0o600))
			case "foreign_pending":
				updateHoldCheck(t, os.Remove(path(updatePreparationName)))
				updateHoldCheck(t, os.WriteFile(path(".pending-1"), []byte("foreign"), 0o600))
			case "foreign_journal", "foreign_journal_prefix":
				if row == "foreign_journal_prefix" {
					updateHoldCheck(t, os.Remove(path(updatePreparationName)))
					updateHoldCheck(t, os.Remove(path(updatePlanName)))
				}
				updateHoldCheck(t, os.WriteFile(path(updateOldJournalName), []byte("foreign"), 0o600))
			case "public_plan":
				updateHoldCheck(t, os.Chmod(path(updatePlanName), 0o644))
			case "unsettled_directory":
				sync := syncUpdateJournalDirectory
				t.Cleanup(func() { syncUpdateJournalDirectory = sync })
				syncUpdateJournalDirectory = func(string) error { return errUpdateStoreRecord }
			}
			if view, _, err := s.observeUpdatePreparation(t.Context(), dir, expected); view != updateTxnUnknown || err != errUpdateStoreRecord {
				t.Fatalf("refused preparation observation = %v, %v", view, err)
			}
		})
	}
}

func TestUpdateStorePreparationRereadsSyncedRecords(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	replaced := p.updatePreparation
	replaced.Fence.Since = replaced.Fence.Since.Add(time.Second)
	raw, err := s.updatePreparationBytes(replaced)
	updateHoldCheck(t, err)
	t.Cleanup(func() { afterUpdatePreparationEffect = nil })
	var didReplace bool
	afterUpdatePreparationEffect = func(name, effect string) error {
		if name == updatePreparationName && effect == "directory-sync" {
			didReplace = true
			return os.WriteFile(s.cell.path("journal", "updates", p.OperationID, name), raw, 0o600)
		}
		return nil
	}
	err = s.publishUpdatePreparation(t.Context(), p)
	if !didReplace || err != errUpdateStoreRecord {
		t.Fatalf("writer acknowledged different settled preparation bytes: %v", err)
	}
}

func TestUpdateStoreLandingRequiresBoundTicket(t *testing.T) {
	for _, name := range []string{"host", "installation", "root", "fence", "operation", "generation", "since", "missing_ticket", "different_ticket", "noncanonical_ticket"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			ticket := f.ticket
			movePath := filepath.Join(f.parent, "move.json")
			fencePath := f.store.cell.path("journal", "maintenance.json")
			fence, err := f.store.cell.readMaintenanceFence(t.Context())
			updateHoldCheck(t, err)
			switch name {
			case "host":
				f.store.cold = nil
			case "installation", "root":
				if name == "installation" {
					ticket.InstallationID = "other-installation"
				} else {
					root := t.TempDir()
					updateHoldCheck(t, os.Chmod(root, 0o700))
					foreign := new(updateLandFixture)
					foreign.setUpDisk(t, root, ticket.OperationID)
					ticket.Root = root
				}
				raw, err := ticket.Canonical()
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(movePath, raw, 0o600))
			case "fence":
				updateHoldCheck(t, os.Remove(fencePath))
			case "operation", "generation", "since":
				switch name {
				case "operation":
					fence.OperationID = "other-operation"
				case "generation":
					fence.Generation++
				case "since":
					fence.Since = fence.Since.Add(time.Second)
				}
				updateHoldCheck(t, os.WriteFile(fencePath, updateMaintenanceBytes(*fence), 0o600))
			case "missing_ticket":
				updateHoldCheck(t, os.Remove(movePath))
			case "different_ticket":
				other := ticket
				other.Target.ServerVersion = "other server measurement"
				raw, err := other.Canonical()
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(movePath, raw, 0o600))
			case "noncanonical_ticket":
				updateHoldCheck(t, os.WriteFile(movePath, append(bytes.Clone(f.ticketBytes), '\n'), 0o600))
			}
			_, err = f.store.landUpdateData(t.Context(), ticket, updateLandFixtureInventory, updateLandHooks{
				apply: func(string, func() error) error {
					t.Fatal("unbound ticket reached a filesystem effect")
					return nil
				},
			})
			if !errors.Is(err, errUpdateLandScope) {
				t.Fatalf("unbound ticket returned %v, want scope refusal", err)
			}
			f.assertArrangement(t, updateLandFixtureArrangements[0])
		})
	}
}

func updateSQLStoreFixture(t *testing.T) (updateStore, updatePreparationInput, updateTxnKey, update.SQLEvidence) {
	t.Helper()
	s := bindStoppedUpdateStore(t, newUpdateStoreFixture(t))
	p := updateStorePreparationFixture(t, &s)
	p.plan.SchemaTo.Core++
	p.plan.Migration = updatePlanMigration{Digest: strings.Repeat("c", 64)}
	bindUpdatePlanFixture(t, &p.updatePreparation, p.plan, p.journal)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	key := updateTxnKey{s.scope.InstallationID, p.OperationID, p.Initial.Counter}
	scope := updatePermitScope{key.installation, key.operation, key.generation, p.Data}
	start := update.SQLStart{Attempt: "attempt_aaaaaaaaaaaaaaaa", Birth: p.Barrier.BootID + ":12", PID: 51, Started: 1700000001000000}
	e := update.SQLEvidence{
		Version: 1, Operation: key.operation, Generation: uint64(key.generation), Candidate: p.Data,
		Start: start, From: p.plan.SchemaFrom, Previous: p.BindingPlan, Migration: p.plan.Migration.Digest,
		Reading: update.SQLReading{
			Version: 160010, System: "1234", Marker: updateSQLMarker(scope), Directory: s.cell.path("journal", "updates", key.operation, "copy", "pg"),
			Backend: 52, Account: p.plan.Account, Schemas: p.plan.SchemaTo, ProofOID: 1234,
			Principals: [8]int{127, 0, 1, 1, 1, 1, 1, 1}, Settings: [5]int{100, 8, 10, 0, 64},
		},
	}
	addUpdateSQLStorePermit(t, s, p, e.Start, updatePGPermitRole(false), 1)
	return s, p, key, e
}

func addUpdateSQLStorePermit(t *testing.T, s updateStore, p updatePreparationInput, start update.SQLStart, role string, number int) {
	t.Helper()
	i := updatePermitIntent{
		Scope: updatePermitScope{s.scope.InstallationID, p.OperationID, p.Initial.Counter, p.Data},
		Role:  role, Number: number, Program: "private/" + role, ProgramDigest: strings.Repeat("a", 64),
		Endpoint: "private/socket", Boot: p.Barrier.BootID, Namespace: "pid:[4026531836]", Attempt: start.Attempt,
		ParentPID: 46, ParentIdentity: p.Barrier.BootID + ":10",
	}
	updateHoldCheck(t, s.beginUpdatePermit(t.Context(), i))
	raw, err := json.Marshal(i)
	updateHoldCheck(t, err)
	binding, err := s.writeUpdatePermit(t.Context(), i, updatePermitBinding{update.Digest(raw), start.PID, start.Birth})
	updateHoldCheck(t, err)
	_, err = s.writeUpdatePermit(t.Context(), i, updatePermitPermission{binding})
	updateHoldCheck(t, err)
}

func updateSQLStoreFinal(t *testing.T, target update.SQLEvidence) update.SQLEvidence {
	t.Helper()
	raw, err := target.Bytes()
	updateHoldCheck(t, err)
	target.Previous, target.Final, target.Reading.ProofOID = update.Digest(raw), true, 0
	return target
}

func TestUpdateStoreSQLBindings(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	live := func() bool { return true }
	path := s.cell.path("journal", "updates", key.operation, updateSQLTargetName)
	t.Run("host_hold", func(t *testing.T) {
		unbound := s
		unbound.cold = nil
		if err := unbound.publishUpdateSQL(t.Context(), key, target, live); err != errUpdateStoreRecord {
			t.Fatal("the operation pair was accepted without a host hold")
		}
	})
	for _, row := range []struct {
		name string
		edit func(*update.SQLEvidence)
	}{
		{"operation", func(e *update.SQLEvidence) { e.Operation = "other" }},
		{"generation", func(e *update.SQLEvidence) { e.Generation++ }},
		{"candidate", func(e *update.SQLEvidence) { e.Candidate = "other" }},
		{"directory", func(e *update.SQLEvidence) { e.Reading.Directory += "-other" }},
		{"version", func(e *update.SQLEvidence) { e.Reading.Version++ }},
		{"account", func(e *update.SQLEvidence) { e.Reading.Account = "other" }},
		{"migration", func(e *update.SQLEvidence) { e.Migration = strings.Repeat("d", 64) }},
		{"source_schema", func(e *update.SQLEvidence) { e.From.Core-- }},
		{"target_schema", func(e *update.SQLEvidence) { e.Reading.Schemas.Core++ }},
		{"predecessor", func(e *update.SQLEvidence) { e.Previous = strings.Repeat("f", 64) }},
		{"attempt", func(e *update.SQLEvidence) { e.Start.Attempt = "attempt_bbbbbbbbbbbbbbbb" }},
		{"pid", func(e *update.SQLEvidence) { e.Start.PID += 2 }},
		{"birth", func(e *update.SQLEvidence) { e.Start.Birth += "1" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := target
			row.edit(&changed)
			if _, err := changed.Bytes(); err != nil {
				t.Fatal("fixture should pass the standalone canonical validator")
			}
			if err := s.publishUpdateSQL(t.Context(), key, changed, live); err != errUpdateStoreRecord {
				t.Fatal("binding mismatch did not refuse")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("binding mismatch wrote the target record")
			}
		})
	}
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
	before, err := os.Stat(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
	changed := target
	changed.Reading.Backend++
	if err := s.publishUpdateSQL(t.Context(), key, changed, live); err != errUpdateStoreRecord {
		t.Fatal("already published target replaced")
	}
	after, err := os.Stat(path)
	updateHoldCheck(t, err)
	if !os.SameFile(before, after) {
		t.Fatal("idempotent publication changed the target inode")
	}
}

func TestUpdateStoreSQLRecoveryRecords(t *testing.T) {
	s, p, key, target := updateSQLStoreFixture(t)
	live := func() bool { return true }
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
	first := updateSQLStoreFinal(t, target)
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, first, live))
	foreign := first
	foreign.Start.Started++
	if err := s.publishUpdateSQL(t.Context(), key, foreign, live); err != errUpdateStoreRecord {
		t.Fatal("one permit accepted an unrelated PostgreSQL start")
	}
	if _, err := s.readUpdateSQL(t.Context(), key, foreign.Start, true); err != errUpdateStoreRecord {
		t.Fatal("wrong start read the durable final record")
	}
	foreign.Start.Started = 0
	if _, err := s.readUpdateSQL(t.Context(), key, foreign.Start, true); err != errUpdateStoreRecord {
		t.Fatal("unmeasured live start read the durable final record")
	}
	next := first
	next.Start.Attempt, next.Start.PID, next.Start.Birth, next.Start.Started = "attempt_bbbbbbbbbbbbbbbb", 62, p.Barrier.BootID+":81", first.Start.Started+1000000
	next.Reading.Backend = 63
	if err := s.publishUpdateSQL(t.Context(), key, next, live); err != errUpdateStoreRecord {
		t.Fatal("recovery start without a permit wrote evidence")
	}
	wrongRole := next
	wrongRole.Start.Attempt = "attempt_cccccccccccccccc"
	addUpdateSQLStorePermit(t, s, p, wrongRole.Start, "migrator", 0)
	if err := s.publishUpdateSQL(t.Context(), key, wrongRole, live); err != errUpdateStoreRecord {
		t.Fatal("migrator permit was accepted for a recovery start")
	}
	addUpdateSQLStorePermit(t, s, p, next.Start, updatePGPermitRole(true), 2)
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, next, live))
	for _, want := range []update.SQLEvidence{target, first, next} {
		got, err := s.readUpdateSQL(t.Context(), key, want.Start, want.Final)
		updateHoldCheck(t, err)
		if got != want {
			t.Fatal("a later start changed earlier evidence")
		}
	}
}

func TestUpdateStoreSQLCuts(t *testing.T) {
	effects := []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"}
	for _, final := range []bool{false, true} {
		phase := "target"
		if final {
			phase = "final"
		}
		for i, cut := range effects {
			t.Run(phase+"/"+cut, func(t *testing.T) {
				s, _, key, evidence := updateSQLStoreFixture(t)
				live := func() bool { return true }
				if final {
					updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, evidence, live))
					evidence = updateSQLStoreFinal(t, evidence)
				}
				var seen []string
				afterUpdateSQLEffect = func(site string) error {
					seen = append(seen, site)
					if site == cut {
						return errUpdateStoreRecord
					}
					return nil
				}
				t.Cleanup(func() { afterUpdateSQLEffect = nil })
				if err := s.publishUpdateSQL(t.Context(), key, evidence, live); err != errUpdateStoreRecord || !slices.Equal(seen, effects[:i+1]) {
					t.Fatal("publication did not stop at the cut")
				}
				if _, err := s.readUpdateSQL(t.Context(), key, evidence.Start, final); err == nil {
					t.Fatal("interrupted author treated its own publication as durable")
				}
				fresh := bindStoppedUpdateStore(t, updateReapResume(t, s))
				got, err := fresh.readUpdateSQL(t.Context(), key, evidence.Start, final)
				if i < 3 && !errors.Is(err, os.ErrNotExist) || i >= 3 && (err != nil || got != evidence) {
					t.Fatal("independent observation did not see absence or exact complete evidence")
				}
				afterUpdateSQLEffect = nil
				updateHoldCheck(t, fresh.publishUpdateSQL(t.Context(), key, evidence, live))
			})
		}
	}
}

func TestUpdateStoreSQLStartLostBeforeRename(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	live := true
	afterUpdateSQLEffect = func(site string) error {
		if site == "record-sync" {
			live = false
		}
		return nil
	}
	t.Cleanup(func() { afterUpdateSQLEffect = nil })
	if err := s.publishUpdateSQL(t.Context(), key, target, func() bool { return live }); err != errUpdateStoreRecord || live {
		t.Fatal("a foreign start took over the SQL measurement")
	}
	if _, err := os.Stat(s.cell.path("journal", "updates", key.operation, updateSQLTargetName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("publication crossed a lost start")
	}
}

func TestUpdateStoreSQLRenameDoesNotReplace(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	file := s.cell.path("journal", "updates", key.operation, updateSQLTargetName)
	foreign := []byte("unexpected occupied evidence name")
	afterUpdateSQLEffect = func(site string) error {
		if site == "record-sync" {
			return os.WriteFile(file, foreign, 0o600)
		}
		return nil
	}
	t.Cleanup(func() { afterUpdateSQLEffect = nil })
	if err := s.publishUpdateSQL(t.Context(), key, target, func() bool { return true }); err != errUpdateStoreRecord {
		t.Fatal("a racing record was overwritten")
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, foreign) {
		t.Fatal("a racing record was overwritten")
	}
}

func TestUpdateStoreSQLPendingRetryCut(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	live := func() bool { return true }
	path := s.cell.path("journal", "updates", key.operation, ".pending-"+updateSQLTargetName)
	t.Cleanup(func() { afterUpdateSQLEffect = nil })
	afterUpdateSQLEffect = func(site string) error {
		if site == "record-write" {
			return errUpdateStoreRecord
		}
		return nil
	}
	if err := s.publishUpdateSQL(t.Context(), key, target, live); err != errUpdateStoreRecord {
		t.Fatal("initial cut did not interrupt publication")
	}
	if _, err := updateLockNamedFile(path); err != nil {
		t.Fatal("initial cut did not leave a single attributable pending name")
	}
	fresh := bindStoppedUpdateStore(t, updateReapResume(t, s))
	afterUpdateSQLEffect = func(site string) error {
		if site == "pending-remove" {
			return errUpdateStoreRecord
		}
		return nil
	}
	if err := fresh.publishUpdateSQL(t.Context(), key, target, live); err != errUpdateStoreRecord {
		t.Fatal("cut while removing pending did not interrupt the retry")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the interrupted retry recreated the pending name")
	}
	resumed := bindStoppedUpdateStore(t, updateReapResume(t, fresh))
	afterUpdateSQLEffect = nil
	updateHoldCheck(t, resumed.publishUpdateSQL(t.Context(), key, target, live))
}

func TestUpdateStoreSQLForeignPending(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	path := s.cell.path("journal", "updates", key.operation, ".pending-"+updateSQLTargetName)
	updateHoldCheck(t, os.WriteFile(path, []byte("unproved staging file"), 0o600))
	updateHoldCheck(t, os.Chmod(path, 0o644))
	if err := s.publishUpdateSQL(t.Context(), key, target, func() bool { return true }); err != errUpdateStoreRecord {
		t.Fatal("the publisher removed an unproved pending file")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "unproved staging file" {
		t.Fatal("the publisher removed an unproved pending file")
	}
}

func TestUpdateStoreSQLRereadsExactBytes(t *testing.T) {
	s, _, key, target := updateSQLStoreFixture(t)
	file := s.cell.path("journal", "updates", key.operation, updateSQLTargetName)
	changed := target
	changed.Reading.Backend++
	foreign, err := changed.Bytes()
	updateHoldCheck(t, err)
	afterUpdateSQLEffect = func(site string) error {
		if site == "directory-sync" {
			return os.WriteFile(file, foreign, 0o600)
		}
		return nil
	}
	t.Cleanup(func() { afterUpdateSQLEffect = nil })
	if err := s.publishUpdateSQL(t.Context(), key, target, func() bool { return true }); err != errUpdateStoreRecord {
		t.Fatal("readback accepted different canonical bytes")
	}
}

func updateDisposalRecordsFixture(t *testing.T) (updateProgressFixture, updateTxnKey, updateAbortDecision, updateDisposalTicket, func() (updateTxnSelection, error)) {
	t.Helper()
	f := newUpdateProgressFixture(t)
	f.bindStopped(t)
	prep, plan, err := f.readUpdatePreparationSet(t.Context(), f.dir)
	updateHoldCheck(t, err)
	intent := plan.updatePlanIntent(prep)
	abort := updateAbortDecision{Operation: prep.OperationID, Generation: prep.Fence.Generation,
		Selected: plan.SourceGeneration, Revision: prep.StopEpoch, Reason: updateAbortFailedStep}
	ticket := updateDisposalTicket{Operation: prep.OperationID, Generation: prep.Fence.Generation, Data: prep.Data, Custody: plan.Custody,
		Copy: updateDisposalIdentity{1, 13}, PG: updateDisposalIdentity{1, 14}, Control: [5]string{"1300", "202307071", "1", "shut down", "0/A"}}
	read := func() (updateTxnSelection, error) {
		old := intent.handoff.old
		return updateTxnSelection{journal: old, bridge: &updateTxnBridgeEvidence{current: old, old: old}}, nil
	}
	return f, intent.key, abort, ticket, read
}

func TestUpdateDisposalAbortAdmission(t *testing.T) {
	t.Run("failed step", func(t *testing.T) {
		f, key, abort, _, read := updateDisposalRecordsFixture(t)
		wrong := abort
		wrong.Reason = updateAbortDiscardConsent
		if f.recordUpdateAbort(t.Context(), key, wrong, read) != errUpdateStoreRecord {
			t.Fatal("consent to discard was accepted for the old image")
		}
		updateHoldCheck(t, f.recordUpdateAbort(t.Context(), key, abort, read))
		updateHoldCheck(t, f.recordUpdateAbort(t.Context(), key, abort, read))
		updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, prep updatePreparation) error {
			got, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep)
			updateHoldCheck(t, err)
			if got != abort {
				t.Fatal("durable decision changed")
			}
			return nil
		}))
	})
	t.Run("different standing record", func(t *testing.T) {
		f, key, abort, _, read := updateDisposalRecordsFixture(t)
		old := abort
		old.Reason = updateAbortDiscardConsent
		updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, _ updatePreparation) error {
			return f.writeUpdateDisposalRecord(t.Context(), parent, updateAbortName, old, func() bool { return true })
		}))
		effects := 0
		prior := afterUpdateDisposalRecordEffect
		afterUpdateDisposalRecordEffect = func(string, string) error {
			effects++
			return nil
		}
		t.Cleanup(func() { afterUpdateDisposalRecordEffect = prior })
		if f.recordUpdateAbort(t.Context(), key, abort, read) != errUpdateStoreRecord {
			t.Fatal("different standing record did not refuse")
		}
		raw, err := os.ReadFile(filepath.Join(f.dir, updateAbortName))
		updateHoldCheck(t, err)
		if !bytes.Equal(raw, updateDisposalRecordBytes(old)) {
			t.Fatal("a different standing record changed")
		}
		if effects != 0 {
			t.Fatal("a different standing record reached a publication effect")
		}
		updateHoldCheck(t, f.hold.RevalidatePair(t.Context(), f.scope.Root))
	})
	for _, row := range []struct {
		name   string
		change func(*updateAbortDecision, *updateTxnSelection)
	}{
		{"operation", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Operation = "different-update" }},
		{"generation", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Generation++ }},
		{"events", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Events++ }},
		{"selected", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Selected = "other-generation" }},
		{"revision", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Revision++ }},
		{"reason", func(a *updateAbortDecision, _ *updateTxnSelection) { a.Reason = "unknown reason" }},
		{"undecided", func(_ *updateAbortDecision, s *updateTxnSelection) { s.bridge = nil }},
		{"other selection", func(_ *updateAbortDecision, s *updateTxnSelection) {
			s.journal.rows.source.state = updateTxnRowSuperseded
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, key, abort, _, read := updateDisposalRecordsFixture(t)
			selection, err := read()
			updateHoldCheck(t, err)
			row.change(&abort, &selection)
			if f.recordUpdateAbort(t.Context(), key, abort, func() (updateTxnSelection, error) { return selection, nil }) != errUpdateStoreRecord {
				t.Fatal("unadmitted decision was accepted")
			}
			for _, name := range []string{updateAbortName, ".pending-" + updateAbortName} {
				if _, err := os.Lstat(filepath.Join(f.dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refused decision touched the ledger")
				}
			}
		})
	}
}

func TestUpdateDisposalRecordMembers(t *testing.T) {
	f, key, abort, ticket, _ := updateDisposalRecordsFixture(t)
	completion := updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}
	updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, prep updatePreparation) error {
		files := [...]struct {
			name   string
			record any
		}{
			{updateAbortName, abort}, {updateDisposalName, ticket}, {updateDisposedName, completion},
		}
		for _, file := range files {
			updateHoldCheck(t, f.writeUpdateDisposalRecord(t.Context(), parent, file.name, file.record, func() bool { return true }))
		}
		if a, tk, done, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != nil || !done || a != abort || tk != ticket {
			t.Fatal("exact record chain did not survive")
		}
		for _, file := range files {
			path := filepath.Join(f.dir, file.name)
			raw := updateDisposalRecordBytes(file.record)
			var image updateDisposalImage
			updateHoldCheck(t, json.Unmarshal(raw, &image))
			var fields map[string]json.RawMessage
			updateHoldCheck(t, json.Unmarshal(image.Record, &fields))
			for _, member := range slices.Sorted(maps.Keys(fields)) {
				t.Run(file.name+"/"+member, func(t *testing.T) {
					prefix := `"` + member + `":`
					old := string(fields[member])
					var replacement string
					switch member {
					case "Events", "Generation", "Revision":
						number, err := strconv.Atoi(old)
						updateHoldCheck(t, err)
						replacement = strconv.Itoa(number + 1)
					case "Copy", "PG":
						replacement = `{"Device":1,"Inode":99}`
					case "Control":
						replacement = `["different","","","",""]`
					default:
						replacement = `"different"`
					}
					tampered := image
					tampered.Record = bytes.Replace(image.Record, []byte(prefix+old), []byte(prefix+replacement), 1)
					body, err := json.Marshal(tampered)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.WriteFile(path, body, 0o600))
					t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, raw, 0o600)) })
					if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
						t.Fatal("tampered member was accepted")
					}
				})
			}
			if file.name != updateDisposedName {
				t.Run(file.name+"/missing", func(t *testing.T) {
					updateHoldCheck(t, os.Remove(path))
					t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, raw, 0o600)) })
					if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
						t.Fatal("record chain was accepted without its prerequisite")
					}
				})
			}
		}
		t.Run("abort.json/other valid reason", func(t *testing.T) {
			path := filepath.Join(f.dir, updateAbortName)
			raw := updateDisposalRecordBytes(abort)
			body := bytes.Replace(raw, []byte(updateAbortFailedStep), []byte(updateAbortDiscardConsent), 1)
			updateHoldCheck(t, os.WriteFile(path, body, 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, raw, 0o600)) })
			if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
				t.Fatal("a different valid reason passed the recorded digest")
			}
		})
		return nil
	}))
}

func TestUpdateDisposalRecordCuts(t *testing.T) {
	for _, name := range []string{updateAbortName, updateDisposalName, updateDisposedName} {
		for _, site := range []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
			t.Run(name+"/"+site, func(t *testing.T) {
				f, key, abort, ticket, _ := updateDisposalRecordsFixture(t)
				var effect any = abort
				switch name {
				case updateDisposalName:
					effect = ticket
				case updateDisposedName:
					effect = updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}
				}
				write := func() error {
					return f.withUpdateOperation(t.Context(), key, func(parent *os.File, _ updatePreparation) error {
						return f.writeUpdateDisposalRecord(t.Context(), parent, name, effect, func() bool { return true })
					})
				}
				t.Cleanup(func() { afterUpdateDisposalRecordEffect = nil })
				for attempt := range 2 {
					reached := false
					cut := site
					if attempt == 1 && site == "record-rename" {
						// A surviving final name leaves only a directory sync.
						cut = "directory-sync"
					}
					afterUpdateDisposalRecordEffect = func(receivedName, receivedSite string) error {
						if receivedName == name && receivedSite == cut {
							reached = true
							return errUpdateStoreRecord
						}
						return nil
					}
					err := write()
					afterUpdateDisposalRecordEffect = nil
					if !reached || err != errUpdateStoreRecord {
						t.Fatal("selected publication effect did not cut the writer")
					}
					if write() != errUpdateStoreScope {
						t.Fatal("uncertain writer retained the hold's authority")
					}
					updateHoldCheck(t, f.hold.Close())
					f.updateStore = openUpdateStoreFixture(t, f.cell)
					f.bindStopped(t)
				}
				updateHoldCheck(t, write())
				raw, err := os.ReadFile(filepath.Join(f.dir, name))
				if err != nil || !bytes.Equal(raw, updateDisposalRecordBytes(effect)) {
					t.Fatal("fresh writer failed to publish exact record")
				}
				if _, err := os.Lstat(filepath.Join(f.dir, ".pending-"+name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("fresh writer left the pending record")
				}
			})
		}
	}
}

func TestUpdateDisposalRecordScope(t *testing.T) {
	f, key, abort, ticket, _ := updateDisposalRecordsFixture(t)
	updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, prep updatePreparation) error {
		put := func(t *testing.T, name string, value any) {
			t.Helper()
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, name), updateDisposalRecordBytes(value), 0o600))
		}
		put(t, updateAbortName, abort)
		for _, row := range []struct {
			name   string
			change func(*updateDisposalTicket)
		}{
			{"operation", func(t *updateDisposalTicket) { t.Operation = "other-operation" }},
			{"generation", func(t *updateDisposalTicket) { t.Generation++ }},
			{"data", func(t *updateDisposalTicket) { t.Data = "source-data" }},
			{"custody", func(t *updateDisposalTicket) { t.Custody = "other-custody" }},
			{"control", func(t *updateDisposalTicket) { t.Control = [5]string{} }},
			{"control system", func(t *updateDisposalTicket) { t.Control[2] = "2" }},
			{"copy absent", func(t *updateDisposalTicket) { t.Copy = updateDisposalIdentity{} }},
			{"copy no inode", func(t *updateDisposalTicket) { t.Copy.Inode = 0; t.PG = updateDisposalIdentity{} }},
			{"pg no inode", func(t *updateDisposalTicket) { t.PG.Inode = 0 }},
			{"pg other device", func(t *updateDisposalTicket) { t.PG.Device++ }},
			{"copy equal pg", func(t *updateDisposalTicket) { t.PG = t.Copy }},
		} {
			t.Run(row.name, func(t *testing.T) {
				foreign := ticket
				row.change(&foreign)
				put(t, updateDisposalName, foreign)
				if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
					t.Fatal("self-consistent foreign ticket was accepted")
				}
			})
		}
		put(t, updateDisposalName, ticket)
		t.Run("completion names a different ticket", func(t *testing.T) {
			put(t, updateDisposedName, updateDisposalCompletion{Ticket: update.Digest([]byte("other ticket"))})
			if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
				t.Fatal("wrong ticket digest was accepted")
			}
			updateHoldCheck(t, os.Remove(filepath.Join(f.dir, updateDisposedName)))
		})
		t.Run("complete event without proof", func(t *testing.T) {
			abort.Events = 1
			put(t, updateAbortName, abort)
			repairSeed(t, f.cell, f.open+progressTestLine(f.events[0]))
			if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
				t.Fatal("complete event was accepted without its durable evidence")
			}
		})
		return nil
	}))
}

func TestUpdateDisposalPendingRecordBoundary(t *testing.T) {
	for _, row := range []struct {
		name  string
		bytes func([]byte) []byte
		allow bool
	}{
		{"partial", func(raw []byte) []byte { return raw[:len(raw)/2] }, true},
		{"zero suffix", func(raw []byte) []byte { return append(bytes.Clone(raw[:len(raw)/2]), 0, 0) }, true},
		{"changed", func(_ []byte) []byte { return []byte("unrelated") }, false},
		{"too long", func(raw []byte) []byte { return append(bytes.Clone(raw), 0) }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, key, abort, _, read := updateDisposalRecordsFixture(t)
			path := filepath.Join(f.dir, ".pending-"+updateAbortName)
			original := row.bytes(updateDisposalRecordBytes(abort))
			updateHoldCheck(t, os.WriteFile(path, original, 0o600))
			err := f.recordUpdateAbort(t.Context(), key, abort, read)
			if row.allow {
				updateHoldCheck(t, err)
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("attributable pending record was left behind")
				}
				return
			}
			if err != errUpdateStoreRecord {
				t.Fatal("foreign pending record was accepted")
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatal("refusal changed the foreign pending record")
			}
		})
	}
}

func TestUpdateDisposalReplayRequiresExistingRecord(t *testing.T) {
	f, key, abort, _, _ := updateDisposalRecordsFixture(t)
	raw := updateDisposalRecordBytes(abort)
	pending := filepath.Join(f.dir, ".pending-"+updateAbortName)
	updateHoldCheck(t, os.WriteFile(pending, raw, 0o600))
	updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, _ updatePreparation) error {
		if f.syncUpdateDisposalRecord(t.Context(), parent, updateAbortName, abort, func() bool { return true }) != errUpdateStoreRecord {
			t.Fatal("replay of a missing record created it")
		}
		if _, err := os.Lstat(filepath.Join(f.dir, updateAbortName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("replay published a final name")
		}
		got, err := os.ReadFile(pending)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatal("replay changed the pending record")
		}
		return nil
	}))
}

func TestUpdateDisposalAbortExcludesLogWriter(t *testing.T) {
	f, key, abort, _, read := updateDisposalRecordsFixture(t)
	activeUpdateLogWriters.Store(f.hold, struct{}{})
	t.Cleanup(func() { activeUpdateLogWriters.Delete(f.hold) })
	if f.recordUpdateAbort(t.Context(), key, abort, read) != errUpdateStoreRecord {
		t.Fatal("an active log writer did not exclude abort publication")
	}
	if _, err := os.Lstat(filepath.Join(f.dir, updateAbortName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abort was published while the log writer was active")
	}
	activeUpdateLogWriters.Delete(f.hold)
	updateHoldCheck(t, f.recordUpdateAbort(t.Context(), key, abort, read))
}
