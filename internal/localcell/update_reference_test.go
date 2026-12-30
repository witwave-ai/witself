//go:build linux

package localcell

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		{name: "record_lost", change: func(_ updateStore, c *updateReferenceTestCase) { c.record = nil }, want: errUpdateHistoryMissing},
		{name: "source_without_its_binding", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding = nil }, want: errUpdateStoreRecord},
		{name: "binding_other_installation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Installation = "other" }, want: errUpdateStoreRecord},
		{name: "binding_other_operation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Operation = "other" }, want: errUpdateStoreRecord},
		{name: "binding_other_generation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Generation = 3 }, want: errUpdateStoreRecord},
		{name: "binding_other_data", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.CandidateData = "data-1" }, want: errUpdateStoreRecord},
		{name: "own_landing_old_data", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.record.Data = "data-2" }, want: errUpdateStoreRecord},
		{name: "own_landing_other_generation", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.record.Generation = 2 }, want: errUpdateStoreRecord},
		{name: "own_landing_before_preparation", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.prep = nil }, want: errUpdateStoreRecord},
		{name: "prior_record_names_new_data", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Data, c.source.binding.CandidateData = "data-3", "data-3"
		}, want: errUpdateStoreRecord},
		{name: "preparation_other_lineage", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Lineage = "other" }, want: errUpdateStoreRecord},
		{name: "preparation_other_counter", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Counter = 4 }, want: errUpdateStoreRecord},
		{name: "first_update_other_receipt", change: func(s updateStore, c *updateReferenceTestCase) { first(s, c); c.source.receipt = "other" }, want: errUpdateStoreRecord},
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
			got, err := s.currentUpdateReference(t.Context(), c.source, c.prep)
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
			if _, err := s.currentUpdateReference(t.Context(), c.source, nil); err != row.want {
				t.Fatalf("answer = %v, want %v", err, row.want)
			}
		})
	}
	t.Run("lost_hold", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		updateHoldCheck(t, s.hold.Close())
		if _, err := s.currentUpdateReference(t.Context(), c.source, c.prep); err != errUpdateStoreScope {
			t.Fatalf("a lost hold answered %v", err)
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
