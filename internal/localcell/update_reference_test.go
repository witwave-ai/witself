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
)

const (
	updateReferenceTestPrior  = "update_aaaaaaaaaaaaaaaa"
	updateReferenceTestOwn    = "update_bbbbbbbbbbbbbbbb"
	updateReferenceTestSource = "stable-7-0123456789abcdef"
)

func updateReferenceTestWrite(t *testing.T, s updateStore, name string, value any) {
	t.Helper()
	raw, ok := value.([]byte)
	if !ok {
		var err error
		raw, err = json.Marshal(value)
		updateHoldCheck(t, err)
	}
	dir := s.cell.path("journal", "updates")
	updateHoldCheck(t, os.MkdirAll(dir, 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), raw, 0o600))
}

type updateReferenceTestCase struct {
	counter int
	record  *updateReferenceRecord
	source  updateReferenceSource
	prep    *updatePreparation
}

// A second update of an installation whose first one landed.
func updateReferenceTestFixture(s updateStore) updateReferenceTestCase {
	prior := updateReferenceRecord{s.scope, updateReferenceTestPrior, 2, "lineage", "data-2"}
	return updateReferenceTestCase{
		counter: 3, record: &prior,
		source: updateReferenceSource{updateReferenceTestSource, strings.Repeat("a", 64), &update.Binding{
			Installation: s.scope.InstallationID, Operation: prior.Operation, Generation: 2, CandidateData: "data-2",
		}},
		prep: &updatePreparation{Initial: updateRetainedReference{s.scope, 3, "lineage", "data-2"}, OperationID: updateReferenceTestOwn, Data: "data-3"},
	}
}

func (c updateReferenceTestCase) write(t *testing.T, s updateStore) {
	t.Helper()
	updateReferenceTestWrite(t, s, "high-water.json", updateCounter{s.scope, c.counter})
	if c.record != nil {
		updateReferenceTestWrite(t, s, updateReferenceName, *c.record)
	}
}

func TestUpdateReferenceCurrent(t *testing.T) {
	first := func(s updateStore, c *updateReferenceTestCase) {
		c.record, c.source.binding, c.counter = nil, nil, 2
		c.prep.Initial.Counter = 2
		c.prep.Initial.Lineage, c.prep.Initial.Data = update.FirstReference(s.scope.InstallationID, c.source.generation, c.source.receipt)
	}
	landed := func(_ updateStore, c *updateReferenceTestCase) {
		c.record = &updateReferenceRecord{c.record.Scope, updateReferenceTestOwn, 3, "lineage", "data-3"}
	}
	for _, row := range []struct {
		name   string
		change func(updateStore, *updateReferenceTestCase)
		data   string // Empty for the first data of the installation.
		want   error
	}{
		{name: "later_update", data: "data-2"},
		{name: "later_update_before_preparation", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep = nil }, data: "data-2"},
		{name: "first_update", change: first},
		{name: "first_update_before_preparation", change: func(s updateStore, c *updateReferenceTestCase) { first(s, c); c.prep = nil }},
		{name: "own_landing", change: landed, data: "data-3"},
		{name: "own_first_landing", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			c.record = &updateReferenceRecord{s.scope, updateReferenceTestOwn, 2, c.prep.Initial.Lineage, "data-3"}
		}, data: "data-3"},
		{name: "own_landing_wrong_bound_original", change: func(s updateStore, c *updateReferenceTestCase) {
			landed(s, c)
			c.prep.Initial.Data = "data-1"
		}, want: errUpdateReferenceImage},
		{name: "own_first_landing_wrong_original_data", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			c.prep.Initial.Data = "foreign-first-data"
			c.record = &updateReferenceRecord{s.scope, updateReferenceTestOwn, 2, c.prep.Initial.Lineage, "data-3"}
		}, want: errUpdateReferenceImage},
		{name: "own_first_landing_wrong_original_lineage", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			c.prep.Initial.Lineage = "foreign-first-lineage"
			c.record = &updateReferenceRecord{s.scope, updateReferenceTestOwn, 2, c.prep.Initial.Lineage, "data-3"}
		}, want: errUpdateReferenceImage},
		{name: "record_lost", change: func(_ updateStore, c *updateReferenceTestCase) { c.record = nil }, want: errUpdateHistoryMissing},
		{name: "source_without_its_binding", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding = nil }, want: errUpdateReferenceImage},
		{name: "binding_other_installation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Installation = "other" }, want: errUpdateReferenceImage},
		{name: "binding_other_operation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Operation = "other" }, want: errUpdateReferenceImage},
		{name: "binding_other_generation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Generation = 3 }, want: errUpdateReferenceImage},
		{name: "binding_other_data", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.CandidateData = "data-1" }, want: errUpdateReferenceImage},
		{name: "own_landing_old_data", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.record.Data = "data-2" }, want: errUpdateReferenceImage},
		{name: "own_landing_other_generation", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.record.Generation = 2 }, want: errUpdateReferenceImage},
		{name: "own_landing_before_preparation", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.prep = nil }, want: errUpdateReferenceImage},
		{name: "prior_record_names_new_data", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Data, c.source.binding.CandidateData = "data-3", "data-3"
		}, want: errUpdateReferenceImage},
		{name: "preparation_other_lineage", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Lineage = "other" }, want: errUpdateReferenceImage},
		{name: "preparation_other_counter", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Counter = 4 }, want: errUpdateReferenceImage},
		{name: "first_update_other_receipt", change: func(s updateStore, c *updateReferenceTestCase) { first(s, c); c.source.receipt = "other" }, want: errUpdateReferenceImage},
		{name: "record_above_counter", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Generation, c.source.binding.Generation, c.prep = 4, 4, nil
		}, want: errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			if row.change != nil {
				row.change(s, &c)
			}
			c.write(t, s)
			got, err := s.currentUpdateReference(t.Context(), c.source, c.prep, false)
			if err != row.want {
				t.Fatalf("answer = %v, want %v", err, row.want)
			}
			if row.want != nil {
				if got != (updateRetainedReference{}) {
					t.Fatal("a refusal carried a reference")
				}
				return
			}
			want := updateRetainedReference{s.scope, c.counter, "lineage", row.data}
			lineage, data := update.FirstReference(s.scope.InstallationID, c.source.generation, c.source.receipt)
			if c.source.binding == nil {
				want.Lineage = lineage
			}
			if row.data == "" {
				want.Data = data
			}
			if got != want {
				t.Fatalf("reference = %+v, want %+v", got, want)
			}
		})
	}
}

func TestUpdateReferenceRecordRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateReferenceRecord)
	}{
		{"installation", func(r *updateReferenceRecord) { r.Scope.InstallationID = "other" }},
		{"root", func(r *updateReferenceRecord) { r.Scope.Root = "/other" }},
		{"uid", func(r *updateReferenceRecord) { r.Scope.UID = "0" }},
		{"operation", func(r *updateReferenceRecord) { r.Operation = "" }},
		{"operation_form", func(r *updateReferenceRecord) { r.Operation = "../x" }},
		{"generation_never_issued", func(r *updateReferenceRecord) { r.Generation = 1 }},
		{"generation_negative", func(r *updateReferenceRecord) { r.Generation = -1 }},
		{"lineage", func(r *updateReferenceRecord) { r.Lineage = "" }},
		{"data", func(r *updateReferenceRecord) { r.Data = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			if _, err := s.updateReferenceBytes(*c.record); err != nil {
				t.Fatal("control record refused")
			}
			row.change(c.record)
			if _, err := s.updateReferenceBytes(*c.record); err != errUpdateStoreRecord {
				t.Fatal("the writer's encoder accepted the record")
			}
			c.write(t, s)
			if got, found, err := s.readUpdateReference(t.Context()); found || err != errUpdateStoreRecord || got != (updateReferenceRecord{}) {
				t.Fatalf("reader answered %+v, %t, %v", got, found, err)
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		if got, found, err := s.readUpdateReference(t.Context()); found || err != nil || got != (updateReferenceRecord{}) {
			t.Fatalf("absence answered %+v, %t, %v", got, found, err)
		}
	})
	for name, change := range map[string]func([]byte) []byte{
		"trailing_space":  func(b []byte) []byte { return append(b, ' ') },
		"trailing_record": func(b []byte) []byte { return append(b, b...) },
		"unknown_member":  func(b []byte) []byte { return append([]byte(`{"Extra":1,`), b[1:]...) },
		"empty":           func([]byte) []byte { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			raw, err := json.Marshal(*c.record)
			updateHoldCheck(t, err)
			updateReferenceTestWrite(t, s, updateReferenceName, change(raw))
			if _, found, err := s.readUpdateReference(t.Context()); found || err != errUpdateStoreRecord {
				t.Fatalf("damaged record answered %t, %v", found, err)
			}
		})
	}
}

func TestUpdateReferenceCounterRefusals(t *testing.T) {
	for _, row := range []struct {
		name string
		raw  func(updateStore) any
		want error
	}{
		{"absent", nil, errUpdateHistoryMissing},
		{"foreign_scope", func(s updateStore) any { s.scope.UID = "0"; return updateCounter{s.scope, 3} }, errUpdateStoreRecord},
		{"zero", func(s updateStore) any { return updateCounter{s.scope, 0} }, errUpdateStoreRecord},
		{"damaged", func(updateStore) any { return []byte("{") }, errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			c.write(t, s)
			path := s.cell.path("journal", "updates", "high-water.json")
			updateHoldCheck(t, os.Remove(path))
			if row.raw != nil {
				updateReferenceTestWrite(t, s, "high-water.json", row.raw(s))
			}
			c.record, c.prep = nil, nil
			updateHoldCheck(t, os.Remove(s.cell.path("journal", "updates", updateReferenceName)))
			c.source.binding = nil
			if _, err := s.currentUpdateReference(t.Context(), c.source, nil, false); err != row.want {
				t.Fatalf("answer = %v, want %v", err, row.want)
			}
		})
	}
	t.Run("lost_hold", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		updateHoldCheck(t, s.hold.Close())
		if _, err := s.currentUpdateReference(t.Context(), c.source, c.prep, false); err != errUpdateStoreScope {
			t.Fatalf("a lost hold answered %v", err)
		}
		s.hold = nil
		s.hold = nil
		if got, err := s.currentUpdateReference(t.Context(), c.source, c.prep, false); err != nil || got != c.prep.Initial {
			t.Fatal("observation without a hold did not read the reference")
		}
	})
}

// Both walks of journal/updates know the record's name, and nothing beside it.
func TestUpdateReferenceNameAdmission(t *testing.T) {
	for _, row := range []struct {
		name    string
		change  func(*testing.T, updateStore, *updateReferenceTestCase)
		refused bool
	}{
		{name: "valid"},
		{name: "above_counter", change: func(_ *testing.T, _ updateStore, c *updateReferenceTestCase) { c.counter = 1 }, refused: true},
		{name: "foreign", change: func(_ *testing.T, _ updateStore, c *updateReferenceTestCase) { c.record.Scope.UID = "0" }, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			if row.change != nil {
				row.change(t, s, &c)
			}
			c.write(t, s)
			view, err := s.readUpdateReapInventory(t.Context())
			if refused := err != nil; refused != row.refused {
				t.Fatalf("the clean-up's walk answered %v", err)
			}
			if !row.refused && view.reference != *c.record {
				t.Fatal("the clean-up's walk did not keep the record it saw")
			}
			members, err := s.readUpdateStageClaims(t.Context())
			if err != nil || len(members) != 0 {
				t.Fatalf("the claims' walk took the record for an operation: %d members, %v", len(members), err)
			}
		})
	}
	t.Run("changed_during_clean_up", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		view, err := s.readUpdateReapInventory(t.Context())
		updateHoldCheck(t, err)
		c.record.Data = "data-9"
		c.write(t, s)
		now, err := s.readUpdateReapInventory(t.Context())
		updateHoldCheck(t, err)
		if view.sameUpdateReapInventory(now) {
			t.Fatal("the clean-up did not notice another reference")
		}
	})
	t.Run("clean_up_keeps_it", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
		if got, found, err := s.readUpdateReference(t.Context()); err != nil || !found || got != *c.record {
			t.Fatal("the clean-up changed the reference")
		}
	})
	t.Run("no_link", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		path := s.cell.path("journal", "updates", updateReferenceName)
		updateHoldCheck(t, os.Link(path, s.cell.path("journal", "second")))
		if _, found, err := s.readUpdateReference(t.Context()); found || errors.Is(err, os.ErrNotExist) || err == nil {
			t.Fatal("a second link of the record was accepted")
		}
	})
}

func updateReferencePendingNames(t *testing.T, s updateStore) []string {
	t.Helper()
	entries, err := os.ReadDir(s.cell.path("journal", "updates"))
	updateHoldCheck(t, err)
	var names []string
	for _, entry := range entries {
		if updateCounterPendingName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func cutUpdateReferenceEffect(t *testing.T, f *updateManifestFixture, name string) {
	t.Helper()
	cut := new(int)
	defer func() {
		if stopped := recover(); stopped != cut {
			if stopped == nil {
				t.Fatalf("reference effect %s was never reached", name)
			}
			panic(stopped)
		}
	}()
	err := f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
		apply: func(site string, run func() error) error {
			if err := run(); err != nil {
				return err
			}
			if site == name {
				panic(cut)
			}
			return nil
		},
	})
	t.Fatalf("reference publisher ended before %s: %v", name, err)
}

func TestUpdateReferencePendingCutsAndClose(t *testing.T) {
	for _, row := range []struct {
		name  string
		prior bool
		cuts  []string
	}{
		{name: "first_cut", cuts: []string{"record-create"}},
		{name: "second_cut_replacing_predecessor", prior: true, cuts: []string{"record-create", "record-write"}},
		{name: "two_inherited_temporaries"},
		{name: "cut_after_first_removal", cuts: []string{"pending-remove"}},
		{name: "cut_after_removal_sync", cuts: []string{"pending-sync"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateManifestFixture(t, row.prior)
			f.finish(t, 0)
			s, c := f.store, f.store.cell
			updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
			prepPath := filepath.Join(f.parent, "preparation.json")
			prepFile, err := os.Open(prepPath)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, prepFile.Close()) })
			prepInfo, err := prepFile.Stat()
			updateHoldCheck(t, err)
			prepBytes, err := os.ReadFile(prepPath)
			updateHoldCheck(t, err)
			log := journalUpdateTestOpen(f.prep.OperationID)
			for _, step := range journalUpdateTestSteps {
				log += journalUpdateTestStep(step, "started") + journalUpdateTestStep(step, "done")
			}
			repairSeed(t, c, log)

			if len(row.cuts) == 0 || strings.HasPrefix(row.cuts[0], "pending-") {
				updateReferenceTestWrite(t, s, ".pending-1", []byte{})
				updateReferenceTestWrite(t, s, ".pending-2", []byte("{"))
			}
			for _, site := range row.cuts {
				cutUpdateReferenceEffect(t, f, site)
				pending := updateReferencePendingNames(t, s)
				want := 1
				if site == "pending-sync" {
					want = 0
				}
				if len(pending) != want {
					t.Fatalf("%s left %d temporaries, want %d", site, len(pending), want)
				}
				ref := c.path("journal", "updates", updateReferenceName)
				if row.prior {
					updateReapFileUnchanged(t, ref, f.prior)
				} else {
					updateReapAbsent(t, ref)
				}
				f.fresh(t)
				f.reland(t)
				s = f.store
			}
			if pending := updateReferencePendingNames(t, s); len(pending) > 0 {
				if _, err := s.readUpdateReapInventory(t.Context()); err == nil {
					t.Fatal("reaping inventory accepted pending publication while an update was open")
				}
				before := updateHoldTree(t, c)
				if err := s.reapUpdatePreparations(t.Context()); err == nil {
					t.Fatal("reaping proceeded while an update was open")
				}
				updateHoldUnchanged(t, c, before)
			}
			updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{}))
			if got, err := s.readUpdateLandingNames(t.Context(), f.ticket, f.original, f.source, f.prep); err != nil || got != updateNamesComplete {
				t.Fatal("recovered publication did not prove the landing named the candidate")
			}
			if len(updateReferencePendingNames(t, s)) != 0 {
				t.Fatal("publication left old temporaries in the update journal")
			}
			seen, err := c.readUpdateLog(t.Context())
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
			updateHoldCheck(t, syncDirectory(c.path("journal")))
			end := updateTerminalLine(time.Unix(1700000003, 0).UTC())
			proof := updateLogClosure{hold: s.hold, settled: updateSettled{operationID: f.prep.OperationID}, line: end}
			closed, err := c.closeUpdateLog(t.Context(), s.hold, seen, proof, &s)
			updateHoldCheck(t, err)
			if !closed.updateComplete || closed.pending != nil || closed.closureLine != end {
				t.Fatal("the ordinary closing reader did not see the settled operation")
			}
			f.fresh(t)
			s = f.store
			updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
			if len(updateReferencePendingNames(t, s)) != 0 {
				t.Fatal("reaping after the close left a pending publication")
			}
			want := updateReferenceRecord{s.scope, f.prep.OperationID, f.prep.Initial.Counter, f.prep.Initial.Lineage, f.prep.Data}
			if got, found, err := s.readUpdateReference(t.Context()); err != nil || !found || got != want {
				t.Fatal("reaping after the close lost the new current reference")
			}
			after, err := os.Stat(prepPath)
			updateHoldCheck(t, err)
			if !os.SameFile(prepInfo, after) {
				t.Fatal("closing or reaping replaced the preparation")
			}
			updateReapFileUnchanged(t, prepPath, prepBytes)
		})
	}
}

func TestUpdateReferencePendingRefusals(t *testing.T) {
	for _, row := range []struct {
		name  string
		plant func(*testing.T, *Cell, string)
	}{
		{"directory", func(t *testing.T, _ *Cell, path string) {
			updateHoldCheck(t, os.Mkdir(path, 0o700))
		}},
		{"symlink", func(t *testing.T, _ *Cell, path string) {
			updateHoldCheck(t, os.Symlink(".pending-1", path))
		}},
		{"second_link", func(t *testing.T, c *Cell, path string) {
			updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			updateHoldCheck(t, os.Link(path, c.path("journal", "second")))
		}},
		{"readable_by_others", func(t *testing.T, _ *Cell, path string) {
			updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			updateHoldCheck(t, os.Chmod(path, 0o644))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			s, c := f.store, f.store.cell
			updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
			updateReferenceTestWrite(t, s, ".pending-1", []byte("{"))
			row.plant(t, c, c.path("journal", "updates", ".pending-2"))
			before := updateHoldTree(t, c)
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
				apply: func(site string, _ func() error) error {
					t.Fatalf("invalid pending name reached the %s effect", site)
					return nil
				},
			})
			if err == nil {
				t.Fatal("invalid pending entry was accepted")
			}
			updateHoldUnchanged(t, c, before)
		})
	}
}

func TestUpdateReferencePendingIdentityRechecked(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	s, c := f.store, f.store.cell
	updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
	raw := []byte("{")
	updateReferenceTestWrite(t, s, ".pending-1", raw)
	path, saved := c.path("journal", "updates", ".pending-1"), c.path("journal", "saved-pending")
	exchanged := false
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
		before: func(site string) {
			if site == "pending-remove" && !exchanged {
				exchanged = true
				updateHoldCheck(t, os.Rename(path, saved))
				updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			}
		},
	})
	if !exchanged || err == nil {
		t.Fatal("publication accepted a temporary replaced before removal")
	}
	updateReapFileUnchanged(t, path, raw)
	updateReapFileUnchanged(t, saved, raw)
	updateReapFileUnchanged(t, c.path("journal", "updates", updateReferenceName), f.prior)
}

func TestUpdateReferencePendingNameBoundary(t *testing.T) {
	f := newUpdateManifestFixture(t, false)
	f.finish(t, 0)
	s, c := f.store, f.store.cell
	updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
	raw := []byte("{")
	lookalikes := []string{".pending-01", ".pending-4294967296", ".pending-other"}
	for _, name := range lookalikes {
		updateReferenceTestWrite(t, s, name, raw)
	}
	updateReferenceTestWrite(t, s, ".pending-1", raw)
	updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{}))
	updateReapAbsent(t, c.path("journal", "updates", ".pending-1"))
	for _, name := range lookalikes {
		updateReapFileUnchanged(t, c.path("journal", "updates", name), raw)
	}
}

func TestUpdateReferenceRechecksManifestBeforeEffects(t *testing.T) {
	t.Run("manifest_not_published", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		err := f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
			before: func(site string) {
				t.Fatalf("reference reached %s before the manifest was published", site)
			},
		})
		if err == nil {
			t.Fatal("reference publication accepted the original manifest")
		}
	})
	for _, site := range []string{"pending-remove", "record-rename"} {
		t.Run(site, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			s, c := f.store, f.store.cell
			updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
			if site == "pending-remove" {
				updateReferenceTestWrite(t, s, ".pending-1", []byte("{"))
			}
			changed := false
			manifest := c.path("manifest.json")
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
				before: func(got string) {
					if got == site {
						updateHoldCheck(t, os.WriteFile(manifest, f.original, 0o600))
						changed = true
					}
				},
				apply: func(got string, run func() error) error {
					if changed {
						t.Fatalf("the %s effect ran after the manifest changed", got)
					}
					return run()
				},
			})
			if !changed || err == nil {
				t.Fatal("reference publication accepted a changed manifest after initial validation")
			}
			updateReapFileUnchanged(t, manifest, f.original)
			updateReapFileUnchanged(t, c.path("journal", "updates", updateReferenceName), f.prior)
			if site == "pending-remove" {
				updateReapFileUnchanged(t, c.path("journal", "updates", ".pending-1"), []byte("{"))
			}
		})
	}
}

func TestUpdateReferenceRechecksJournalDirectory(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	s, c := f.store, f.store.cell
	updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
	dir, displaced := c.path("journal", "updates"), c.path("journal", "displaced-updates")
	exchanged := false
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
		before: func(site string) {
			if site != "record-create" {
				return
			}
			updateHoldCheck(t, os.Rename(dir, displaced))
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			updateHoldCheck(t, os.Rename(filepath.Join(displaced, f.prep.OperationID), f.parent))
			exchanged = true
		},
		apply: func(site string, run func() error) error {
			if exchanged {
				t.Fatalf("the %s effect ran after the updates directory changed", site)
			}
			return run()
		},
	})
	if !exchanged || err == nil {
		t.Fatal("reference publication accepted a changed updates directory")
	}
	updateReapFileUnchanged(t, filepath.Join(displaced, updateReferenceName), f.prior)
	if len(updateReferencePendingNames(t, s)) != 0 {
		t.Fatal("refused publication left a temporary in the replacement directory")
	}
}

func TestUpdateReferenceRejectsExchangedSettledInode(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	s, c := f.store, f.store.cell
	updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
	updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{}))
	current, displaced := c.path("journal", "updates", updateReferenceName), c.path("journal", "displaced-reference")
	raw, err := os.ReadFile(current)
	updateHoldCheck(t, err)
	exchanged := false
	err = s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
		before: func(site string) {
			if site == "record-sync" && !exchanged {
				updateHoldCheck(t, os.Rename(current, displaced))
				updateHoldCheck(t, os.WriteFile(current, raw, 0o600))
				exchanged = true
			}
		},
	})
	if !exchanged || err == nil {
		t.Fatal("reference replay accepted a byte-equal inode exchanged before file sync")
	}
	updateReapFileUnchanged(t, current, raw)
	updateReapFileUnchanged(t, displaced, raw)
}

func TestUpdateReferenceRejectsExchangedPendingInode(t *testing.T) {
	for _, row := range []struct {
		name  string
		equal bool
	}{
		{"same_bytes", true},
		{"foreign_bytes", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			s, c := f.store, f.store.cell
			updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
			exchanged := false
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
				before: func(site string) {
					if site != "record-rename" {
						return
					}
					names := updateReferencePendingNames(t, s)
					if len(names) != 1 {
						t.Fatal("expected one synced temporary before the rename")
					}
					pending := c.path("journal", "updates", names[0])
					raw, err := os.ReadFile(pending)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.Rename(pending, c.path("journal", "displaced-pending")))
					if !row.equal {
						raw = []byte("{")
					}
					updateHoldCheck(t, os.WriteFile(pending, raw, 0o600))
					exchanged = true
				},
			})
			if !exchanged || err == nil {
				t.Fatal("reference publication accepted an exchanged temporary inode")
			}
			current, err := os.ReadFile(c.path("journal", "updates", updateReferenceName))
			if err != nil || !bytes.Equal(current, f.prior) {
				t.Fatal("reference publication replaced the predecessor with an exchanged temporary")
			}
		})
	}
}

func TestUpdateReferencePendingSyncFailureEndsHold(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	s, c := f.store, f.store.cell
	updateHoldCheck(t, s.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, updateLandHooks{}))
	updateReferenceTestWrite(t, s, ".pending-1", []byte("{"))
	syncFailure := errors.New("injected pending directory sync failure")
	atSync := false
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{
		apply: func(site string, run func() error) error {
			if site == "pending-sync" {
				atSync = true
				return syncFailure
			}
			return run()
		},
	})
	if !atSync || err == nil {
		t.Fatal("pending directory sync failure did not end the publication")
	}
	updateReapAbsent(t, c.path("journal", "updates", ".pending-1"))
	updateReapFileUnchanged(t, c.path("journal", "updates", updateReferenceName), f.prior)
	before := updateHoldTree(t, c)
	if err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{}); err == nil {
		t.Fatal("the same hold published after the pending directory sync failed")
	}
	updateHoldUnchanged(t, c, before)
	f.fresh(t)
	f.reland(t)
	updateHoldCheck(t, f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, updateLandHooks{}))
}
