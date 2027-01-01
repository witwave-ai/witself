//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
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

func updateReferenceFileIdentities(t *testing.T, s updateStore) map[string]fs.FileInfo {
	t.Helper()
	entries := make(map[string]fs.FileInfo)
	updateHoldCheck(t, filepath.WalkDir(s.cell.cfg.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		entries[path] = info
		return nil
	}))
	return entries
}

// The shared snapshot checks names, bytes and modes. Also check every
// member's identity and modification time with the same set of names.
func updateReferenceObserve(ctx context.Context, t *testing.T, s updateStore, source updateReferenceSource, prep *updatePreparation, required bool) (updateReferenceObservation, error) {
	t.Helper()
	before, identities := updateHoldTree(t, s.cell), updateReferenceFileIdentities(t, s)
	uninstallCounters := updateReferenceReadEffects(t)
	defer uninstallCounters()
	got, err := s.currentUpdateReference(ctx, source, prep, required)
	updateHoldUnchanged(t, s.cell, before)
	after := updateReferenceFileIdentities(t, s)
	if len(after) != len(identities) {
		t.Fatal("reference observation changed the number of names")
	}
	for name, old := range identities {
		if newInfo := after[name]; newInfo == nil || !os.SameFile(old, newInfo) || !old.ModTime().Equal(newInfo.ModTime()) {
			t.Fatal("reference observation changed a name's identity or modification time")
		}
	}
	return got, err
}

func updateReferenceReadEffects(t *testing.T) func() {
	t.Helper()
	oldFile, oldDirectory, oldReapSync, oldRemove, oldLog := syncFile, syncUpdateStoreDirectory, syncUpdateReap, removeUpdateReap, syncUpdateJournalDirectory
	attempts := 0
	recordFile := func(*os.File) error { attempts++; return nil }
	recordName := func(string) error { attempts++; return nil }
	syncFile, syncUpdateStoreDirectory, syncUpdateReap, removeUpdateReap, syncUpdateJournalDirectory = recordFile, recordName, recordName, recordName, recordName
	return func() {
		syncFile, syncUpdateStoreDirectory, syncUpdateReap, removeUpdateReap, syncUpdateJournalDirectory = oldFile, oldDirectory, oldReapSync, oldRemove, oldLog
		if attempts != 0 {
			t.Errorf("reference observation attempted %d syncs or removals", attempts)
		}
	}
}

type updateReferenceTestCase struct {
	counter int
	record  *updateReferenceRecord
	source  updateReferenceSource
	prep    *updatePreparation
}

var updateReferenceBindingChanges = []struct {
	name   string
	change func(*update.Binding)
}{
	{"intent", func(b *update.Binding) { b.Intent = "alternate-intent" }},
	{"installation", func(b *update.Binding) { b.Installation = "alternate-installation" }},
	{"operation", func(b *update.Binding) { b.Operation = "update_cccccccccccccccc" }},
	{"generation", func(b *update.Binding) { b.Generation++ }},
	{"health_link", func(b *update.Binding) { b.HealthLink = "alternate-health" }},
	{"health_revision", func(b *update.Binding) { b.HealthRevision++ }},
	{"health_proof", func(b *update.Binding) { b.HealthProof = update.Digest([]byte("alternate-proof")) }},
	{"candidate_data", func(b *update.Binding) { b.CandidateData = "alternate-data" }},
}

func updateReferenceTestRecord(s updateStore, operation string, generation int, lineage, data string) updateReferenceRecord {
	binding := update.Binding{
		Intent: operation + "-intent", Installation: s.scope.InstallationID, Operation: operation,
		Generation: uint64(generation), HealthLink: operation + "-health", HealthRevision: 16,
		HealthProof: update.Digest([]byte(operation + "-proof")), CandidateData: data,
	}
	return updateReferenceRecord{s.scope, operation, generation, lineage, data, binding}
}

func updateReferenceUnboundSource() updateReferenceSource {
	return updateReferenceSource{generation: updateReferenceTestSource, receipt: strings.Repeat("a", 64)}
}

// A second update of an installation whose first one landed.
func updateReferenceTestFixture(s updateStore) updateReferenceTestCase {
	prior := updateReferenceTestRecord(s, updateReferenceTestPrior, 2, "lineage", "data-2")
	binding := prior.Binding
	source := updateReferenceUnboundSource()
	source.binding = &binding
	source.commitment = update.BindingCommitment(binding)
	return updateReferenceTestCase{
		counter: 3, record: &prior, source: source,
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
		c.record, c.source, c.counter = nil, updateReferenceUnboundSource(), 2
		c.prep.Initial.Counter = 2
		c.prep.Initial.Lineage, c.prep.Initial.Data = update.FirstReference(s.scope.InstallationID, c.source.generation, c.source.receipt)
	}
	landed := func(s updateStore, c *updateReferenceTestCase) {
		next := updateReferenceTestRecord(s, c.prep.OperationID, c.prep.Initial.Counter, c.prep.Initial.Lineage, c.prep.Data)
		c.record = &next
	}
	for _, row := range []struct {
		name   string
		change func(updateStore, *updateReferenceTestCase)
		data   string // Empty for the first data of the installation.
		want   error
	}{
		{name: "later_update", data: "data-2"},
		{name: "later_update_before_preparation", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep, c.source.binding = nil, nil }, data: "data-2"},
		{name: "first_update", change: first},
		{name: "first_update_before_preparation", change: func(s updateStore, c *updateReferenceTestCase) { first(s, c); c.prep = nil }},
		{name: "own_landing", change: landed, data: "data-3"},
		{name: "own_first_landing", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			landed(s, c)
		}, data: "data-3"},
		{name: "own_landing_wrong_bound_original", change: func(s updateStore, c *updateReferenceTestCase) {
			landed(s, c)
			c.prep.Initial.Data = "data-1"
		}, want: errUpdateReferenceImage},
		{name: "own_first_landing_wrong_original_data", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			c.prep.Initial.Data = "foreign-first-data"
			landed(s, c)
		}, want: errUpdateReferenceImage},
		{name: "own_first_landing_wrong_original_lineage", change: func(s updateStore, c *updateReferenceTestCase) {
			first(s, c)
			c.prep.Initial.Lineage = "foreign-first-lineage"
			landed(s, c)
		}, want: errUpdateReferenceImage},
		{name: "record_lost", change: func(_ updateStore, c *updateReferenceTestCase) { c.record = nil }, want: errUpdateHistoryMissing},
		{name: "bound_selection_without_record", change: func(_ updateStore, c *updateReferenceTestCase) { c.record, c.prep, c.source.binding = nil, nil, nil }, want: errUpdateHistoryMissing},
		{name: "unbound_selection_with_record", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.source, c.prep = updateReferenceUnboundSource(), nil
		}, want: errUpdateReferenceImage},
		{name: "wrong_source_commitment", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.source.commitment, c.prep = update.Digest([]byte("wrong target")), nil
		}, want: errUpdateReferenceImage},
		{name: "source_without_its_binding", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding = nil }, want: errUpdateReferenceImage},
		{name: "binding_other_installation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Installation = "other" }, want: errUpdateReferenceImage},
		{name: "binding_other_operation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Operation = "other" }, want: errUpdateReferenceImage},
		{name: "binding_other_generation", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.Generation = 3 }, want: errUpdateReferenceImage},
		{name: "binding_other_data", change: func(_ updateStore, c *updateReferenceTestCase) { c.source.binding.CandidateData = "data-1" }, want: errUpdateReferenceImage},
		{name: "prepared_source_other_health", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Binding.HealthProof = update.Digest([]byte("another health proof"))
		}, want: errUpdateReferenceImage},
		{name: "own_landing_old_data", change: func(s updateStore, c *updateReferenceTestCase) {
			landed(s, c)
			c.record.Data, c.record.Binding.CandidateData = "data-2", "data-2"
		}, want: errUpdateReferenceImage},
		{name: "other_operation_at_own_generation", change: func(s updateStore, c *updateReferenceTestCase) {
			landed(s, c)
			c.record.Operation, c.record.Binding.Operation = "update_cccccccccccccccc", "update_cccccccccccccccc"
		}, want: errUpdateReferenceImage},
		{name: "own_landing_other_generation", change: func(s updateStore, c *updateReferenceTestCase) {
			landed(s, c)
			c.record.Generation, c.record.Binding.Generation = 2, 2
		}, want: errUpdateReferenceImage},
		{name: "own_landing_before_preparation", change: func(s updateStore, c *updateReferenceTestCase) { landed(s, c); c.prep = nil }, want: errUpdateReferenceImage},
		{name: "prior_record_names_new_data", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Data, c.record.Binding.CandidateData, c.source.binding.CandidateData = "data-3", "data-3", "data-3"
		}, want: errUpdateReferenceImage},
		{name: "preparation_other_lineage", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Lineage = "other" }, want: errUpdateReferenceImage},
		{name: "preparation_other_counter", change: func(_ updateStore, c *updateReferenceTestCase) { c.prep.Initial.Counter = 4 }, want: errUpdateReferenceImage},
		{name: "first_update_other_receipt", change: func(s updateStore, c *updateReferenceTestCase) { first(s, c); c.source.receipt = "other" }, want: errUpdateReferenceImage},
		{name: "record_above_counter", change: func(_ updateStore, c *updateReferenceTestCase) {
			c.record.Generation, c.record.Binding.Generation, c.source.binding.Generation, c.prep = 4, 4, 4, nil
			c.source.commitment = update.BindingCommitment(*c.source.binding)
		}, want: errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			if row.change != nil {
				row.change(s, &c)
			}
			c.write(t, s)
			got, err := updateReferenceObserve(t.Context(), t, s, c.source, c.prep, false)
			if err != row.want {
				t.Fatalf("answer = %v, want %v", err, row.want)
			}
			if row.want != nil {
				if got != (updateReferenceObservation{}) {
					t.Fatal("a refusal carried a reference")
				}
				return
			}
			want := updateRetainedReference{s.scope, c.counter, "lineage", row.data}
			lineage, data := update.FirstReference(s.scope.InstallationID, c.source.generation, c.source.receipt)
			if c.source.binding == nil && c.source.commitment == "" {
				want.Lineage = lineage
			}
			if row.data == "" {
				want.Data = data
			}
			var binding update.Binding
			if c.record != nil {
				binding = c.record.Binding
			}
			if got.updateRetainedReference != want || got.binding != binding || !got.counterPresent || got.spendMinimum() != c.counter {
				t.Fatal("observed reference, binding, or counter differs from the admitted image")
			}
		})
	}
}

func TestUpdateReferenceBindingComparison(t *testing.T) {
	for _, row := range updateReferenceBindingChanges {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			selected := c.source
			selected.binding = nil
			c.counter = 4
			c.prep.Initial.Counter = 4
			c.write(t, s)
			control, err := updateReferenceObserve(t.Context(), t, s, selected, nil, false)
			updateHoldCheck(t, err)
			if control.binding != c.record.Binding {
				t.Fatal("selected binding was not returned")
			}
			row.change(&c.record.Binding)
			b := c.record.Binding
			// Keep the record's four outer members in agreement with the
			// mutated binding. Only event 16's revision must remain invalid.
			if row.name == "installation" {
				updateHoldCheck(t, s.hold.Close())
				writeUpdateStoreFixtureOwner(t, s.cell, b.Installation)
				s = openUpdateStoreFixture(t, s.cell)
				c.record.Scope = s.scope
			}
			c.record.Operation, c.record.Generation, c.record.Data = b.Operation, int(b.Generation), b.CandidateData
			_, shapeErr := s.updateReferenceBytes(*c.record)
			if (shapeErr != nil) != (row.name == "health_revision") {
				t.Fatal("binding replacement had the wrong record shape")
			}
			c.write(t, s)
			want := errUpdateReferenceImage
			if row.name == "health_revision" {
				want = errUpdateStoreRecord
			}
			got, err := updateReferenceObserve(t.Context(), t, s, selected, nil, false)
			if err != want || got != (updateReferenceObservation{}) {
				t.Fatalf("a selected record carrying changed evidence answered %v", err)
			}
		})
	}
}

func TestUpdateReferenceRecordRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateReferenceRecord)
	}{
		{"scope_installation", func(r *updateReferenceRecord) { r.Scope.InstallationID, r.Binding.Installation = "other", "other" }},
		{"scope_root", func(r *updateReferenceRecord) { r.Scope.Root = "/other" }},
		{"scope_uid", func(r *updateReferenceRecord) { r.Scope.UID = "0" }},
		{"operation", func(r *updateReferenceRecord) { r.Operation, r.Binding.Operation = "", "" }},
		{"operation_form", func(r *updateReferenceRecord) { r.Operation, r.Binding.Operation = "../x", "../x" }},
		{"generation_never_issued", func(r *updateReferenceRecord) { r.Generation, r.Binding.Generation = 1, 1 }},
		{"generation_negative", func(r *updateReferenceRecord) { r.Generation = -1; r.Binding.Generation = ^uint64(0) }},
		{"lineage", func(r *updateReferenceRecord) { r.Lineage = "" }},
		{"data", func(r *updateReferenceRecord) { r.Data, r.Binding.CandidateData = "", "" }},
		{"binding_installation", func(r *updateReferenceRecord) { r.Binding.Installation = "other" }},
		{"binding_operation", func(r *updateReferenceRecord) { r.Binding.Operation = "other" }},
		{"binding_generation", func(r *updateReferenceRecord) { r.Binding.Generation++ }},
		{"binding_data", func(r *updateReferenceRecord) { r.Binding.CandidateData = "other" }},
		{"zero_binding", func(r *updateReferenceRecord) { r.Binding = update.Binding{} }},
		{"intent_form", func(r *updateReferenceRecord) { r.Binding.Intent = "../x" }},
		{"health_link_form", func(r *updateReferenceRecord) { r.Binding.HealthLink = "../x" }},
		{"health_revision", func(r *updateReferenceRecord) { r.Binding.HealthRevision = 18 }},
		{"health_proof", func(r *updateReferenceRecord) { r.Binding.HealthProof = "invalid-proof" }},
		{"intent_equals_health_link", func(r *updateReferenceRecord) { r.Binding.Intent = r.Binding.HealthLink }},
		{"intent_equals_proof", func(r *updateReferenceRecord) { r.Binding.Intent = r.Binding.HealthProof }},
		{"health_link_equals_proof", func(r *updateReferenceRecord) { r.Binding.HealthLink = r.Binding.HealthProof }},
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
				t.Fatalf("reader answered found=%t, error=%v, nonempty=%t", found, err, got != (updateReferenceRecord{}))
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		if got, found, err := s.readUpdateReference(t.Context()); found || err != nil || got != (updateReferenceRecord{}) {
			t.Fatalf("absence answered found=%t, error=%v, nonempty=%t", found, err, got != (updateReferenceRecord{}))
		}
	})
	for name, change := range map[string]func([]byte) []byte{
		"trailing_space":  func(b []byte) []byte { return append(b, ' ') },
		"trailing_record": func(b []byte) []byte { return append(b, b...) },
		"old_shorter_record": func(b []byte) []byte {
			before, _, _ := bytes.Cut(b, []byte(`,"Binding":`))
			return append(before, '}')
		},
		"unknown_member": func(b []byte) []byte { return append([]byte(`{"Extra":1,`), b[1:]...) },
		"empty":          func([]byte) []byte { return nil },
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

func updateReferenceOrdinaryJournal() string {
	return journalUpdateTestLine("stop", "operation", "started", "") +
		journalUpdateTestLine("stop", "operation", "done", "")
}

func assertUpdateFirstReference(t *testing.T, s updateStore, got updateReferenceObservation, source updateReferenceSource, floor, minimum int, present bool) {
	t.Helper()
	lineage, data := update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
	if got.updateRetainedReference != (updateRetainedReference{s.scope, floor, lineage, data}) || got.binding != (update.Binding{}) {
		t.Fatalf("the installation's first reference changed at floor %d", floor)
	}
	if got.counterPresent != present {
		t.Fatalf("counter present = %t, want %t", got.counterPresent, present)
	}
	if got.spendMinimum() != minimum {
		t.Fatalf("spend minimum = %d, want %d", got.spendMinimum(), minimum)
	}
}

func TestUpdateReferenceCounterObservations(t *testing.T) {
	for _, row := range []struct {
		name      string
		onDisk    int
		directory bool
		pending   string
	}{
		{name: "no_updates_folder"},
		{name: "empty_folder", directory: true},
		{name: "pending_file", directory: true, pending: ".pending-4294967295"},
		{name: "actual_one", onDisk: 1},
		{name: "spent_without_operation", onDisk: 2},
		{name: "gap_without_operation", onDisk: 9},
		{name: "last_available", onDisk: math.MaxInt - 1},
		{name: "exhausted", onDisk: math.MaxInt},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			source := updateReferenceUnboundSource()
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			if row.directory {
				updateHoldCheck(t, os.Mkdir(s.cell.path("journal", "updates"), 0o700))
			}
			if row.pending != "" {
				// A pending name is a cleanup obligation even when its bytes
				// could be mistaken for a well-formed counter.
				updateReferenceTestWrite(t, s, row.pending, updateCounter{s.scope, 99})
			}
			if row.onDisk != 0 {
				seedUpdateStoreCounter(t, s, updateCounter{s.scope, row.onDisk})
			}
			observed, err := updateReferenceObserve(t.Context(), t, s, source, nil, false)
			updateHoldCheck(t, err)
			assertUpdateFirstReference(t, s, observed, source, max(1, row.onDisk), row.onDisk, row.onDisk != 0)
			if row.onDisk == math.MaxInt {
				seen := updatePreparation{Initial: observed.updateRetainedReference, OperationID: updateReferenceTestOwn, Data: "next-data"}
				prepared, err := updateReferenceObserve(t.Context(), t, s, source, &seen, false)
				updateHoldCheck(t, err)
				if prepared != observed {
					t.Fatal("exhaustion prevented reading the prepared operation")
				}
				before := updateHoldTree(t, s.cell)
				if spent, err := s.spendUpdateGeneration(t.Context(), observed.spendMinimum()); spent != 0 || err != errUpdateCounterFull {
					t.Fatal("exhaustion did not refuse a fresh spend")
				}
				updateHoldUnchanged(t, s.cell, before)
				return
			}
			updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
			if row.pending != "" {
				updateReapAbsent(t, s.cell.path("journal", "updates", row.pending))
				updateReapAbsent(t, s.cell.path("journal", "updates", "high-water.json"))
			}
			spent, err := s.spendUpdateGeneration(t.Context(), observed.spendMinimum())
			updateHoldCheck(t, err)
			want := max(1, row.onDisk) + 1
			if spent != want {
				t.Fatalf("spend = %d, want %d", spent, want)
			}
			after, err := updateReferenceObserve(t.Context(), t, s, source, nil, false)
			updateHoldCheck(t, err)
			assertUpdateFirstReference(t, s, after, source, spent, spent, true)
			prep := updatePreparation{Initial: after.updateRetainedReference, OperationID: s.operation, Data: "next-data"}
			got, err := updateReferenceObserve(t.Context(), t, s, source, &prep, false)
			updateHoldCheck(t, err)
			if got != after || prep.Initial.Counter != spent {
				t.Fatal("the preparation did not use the verified post-spend reference")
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
		{"foreign_scope", func(s updateStore) any { s.scope.UID = "0"; return updateCounter{s.scope, 3} }, errUpdateStoreRecord},
		{"zero", func(s updateStore) any { return updateCounter{s.scope, 0} }, errUpdateStoreRecord},
		{"damaged", func(updateStore) any { return []byte("{") }, errUpdateStoreRecord},
		{"noncanonical", func(s updateStore) any {
			raw, _ := json.Marshal(updateCounter{s.scope, 1})
			return append(raw, ' ')
		}, errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			updateReferenceTestWrite(t, s, "high-water.json", row.raw(s))
			if got, err := updateReferenceObserve(t.Context(), t, s, updateReferenceUnboundSource(), nil, false); err != row.want || got != (updateReferenceObservation{}) {
				t.Fatalf("counter refusal answered %v, want %v", err, row.want)
			}
		})
	}
	t.Run("lost_hold", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		c := updateReferenceTestFixture(s)
		c.write(t, s)
		updateHoldCheck(t, s.hold.Close())
		if got, err := updateReferenceObserve(t.Context(), t, s, c.source, c.prep, false); err != errUpdateStoreScope || got != (updateReferenceObservation{}) {
			t.Fatalf("a lost hold answered %v", err)
		}
		s.hold = nil
		if got, err := updateReferenceObserve(t.Context(), t, s, c.source, c.prep, false); err != nil || got.updateRetainedReference != c.prep.Initial || got.binding != c.record.Binding {
			t.Fatal("observation without a hold did not read the reference")
		}
	})
	t.Run("counter_is_a_symlink", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
		updateReferenceTestWrite(t, s, ".pending-1", updateCounter{s.scope, 1})
		updateHoldCheck(t, os.Symlink(".pending-1", s.cell.path("journal", "updates", "high-water.json")))
		if got, err := updateReferenceObserve(t.Context(), t, s, updateReferenceUnboundSource(), nil, false); err != errUpdateStoreRecord || got != (updateReferenceObservation{}) {
			t.Fatalf("counter read failure became absence: %v", err)
		}
	})
}

func TestUpdateReferenceMissingCounterHistory(t *testing.T) {
	for _, name := range []string{
		"absent", "current_record", "bound_row", "bound_plan_source", "operation_folder", "tickets_folder",
		"maintenance", "update_journal_name", "closed_update_then_ordinary", "second_pending",
		"bad_pending_spelling", "bad_pending_range", "foreign_pending_kind", "public_pending",
		"torn_journal", "open_update", "open_ordinary", "cleanup", "record_required", "prepared", "without_hold",
	} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			source := updateReferenceUnboundSource()
			path := s.cell.path("journal", "updates")
			var prep *updatePreparation
			if name != "absent" {
				repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			}
			switch name {
			case "current_record":
				c := updateReferenceTestFixture(s)
				updateReferenceTestWrite(t, s, updateReferenceName, *c.record)
			case "bound_row":
				source.commitment = update.Digest([]byte("selected binding"))
			case "bound_plan_source":
				source.binding = updateReferenceTestFixture(s).source.binding
			case "operation_folder":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(path, updateReferenceTestPrior), 0o700))
			case "tickets_folder":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(path, "tickets"), 0o700))
			case "maintenance":
				updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "maintenance.json"), nil, 0o600))
			case "update_journal_name":
				updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "update-leftover"), nil, 0o600))
			case "closed_update_then_ordinary":
				repairSeed(t, s.cell, journalUpdateTestClosed()+updateReferenceOrdinaryJournal())
			case "second_pending":
				updateReferenceTestWrite(t, s, ".pending-1", []byte{})
				updateReferenceTestWrite(t, s, ".pending-2", []byte{})
			case "bad_pending_spelling":
				updateReferenceTestWrite(t, s, ".pending-01", []byte{})
			case "bad_pending_range":
				updateReferenceTestWrite(t, s, ".pending-4294967296", []byte{})
			case "foreign_pending_kind":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(path, ".pending-1"), 0o700))
			case "public_pending":
				updateReferenceTestWrite(t, s, ".pending-1", []byte{})
				updateHoldCheck(t, os.Chmod(filepath.Join(path, ".pending-1"), 0o644))
			case "torn_journal":
				repairSeed(t, s.cell, updateReferenceOrdinaryJournal()+`{"operation":"stop"`)
			case "open_update":
				repairSeed(t, s.cell, journalUpdateTestOpen(updateReferenceTestPrior))
				original := s.installation
				checks := 0
				s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					checks++
					if checks != 1 {
						t.Fatal("inventory read was attempted with an open update")
					}
					return original.RevalidateInstallation(ctx, root)
				})
			case "open_ordinary":
				repairSeed(t, s.cell, journalUpdateTestLine("stop", "operation", "started", ""))
			case "cleanup":
				m, err := readManifest(t.Context(), s.scope.Root)
				updateHoldCheck(t, err)
				m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: time.Unix(1700000000, 0).UTC()}
				raw, err := json.Marshal(m)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(s.cell.path("manifest.json"), raw, 0o600))
			case "prepared":
				prep = updateReferenceTestFixture(s).prep
			case "without_hold":
				updateHoldCheck(t, s.hold.Close())
				s.hold = nil
			}
			if got, err := updateReferenceObserve(t.Context(), t, s, source, prep, name == "record_required"); err != errUpdateHistoryMissing || got != (updateReferenceObservation{}) {
				t.Fatalf("missing counter returned %v, want missing history and no answer", err)
			}
		})
	}
}

func TestUpdateReferenceVirginReadRechecksHold(t *testing.T) {
	for _, event := range []string{"end_hold", "end_context"} {
		t.Run(event, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			original := s.installation
			checks := 0
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				if checks == 3 { // The final check after inventory saw an absent updates directory.
					if event == "end_hold" {
						updateHoldCheck(t, s.hold.Close())
					} else {
						cancel()
					}
				}
				return original.RevalidateInstallation(ctx, root)
			})
			got, err := updateReferenceObserve(ctx, t, s, updateReferenceUnboundSource(), nil, false)
			if checks != 3 || err != errUpdateStoreScope || got != (updateReferenceObservation{}) {
				t.Fatalf("lost read hold returned %v after %d checks", err, checks)
			}
		})
	}
}

func TestUpdateReferenceVirginInventoryRereads(t *testing.T) {
	for _, name := range []string{"journal_disappeared", "journal_has_closed_update", "journal_now_open", "journal_now_torn", "journal_damaged", "counter_appeared"} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			original := s.installation
			checks := 0
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				if checks == 2 {
					switch name {
					case "journal_disappeared":
						updateHoldCheck(t, os.Remove(s.cell.path(repairLog)))
					case "journal_has_closed_update":
						repairSeed(t, s.cell, journalUpdateTestClosed()+updateReferenceOrdinaryJournal())
					case "journal_now_open":
						repairSeed(t, s.cell, journalUpdateTestOpen(updateReferenceTestPrior))
					case "journal_now_torn":
						repairSeed(t, s.cell, updateReferenceOrdinaryJournal()+`{"operation":"stop"`)
					case "journal_damaged":
						repairSeed(t, s.cell, "invalid journal record\n")
					case "counter_appeared":
						seedUpdateStoreCounter(t, s, updateCounter{s.scope, 1})
					}
				}
				return original.RevalidateInstallation(ctx, root)
			})
			restore := updateReferenceReadEffects(t)
			defer restore()
			got, err := s.currentUpdateReference(t.Context(), updateReferenceUnboundSource(), nil, false)
			want := errUpdateHistoryMissing
			if name == "journal_damaged" {
				want = errUpdatePartialState
			}
			if checks < 3 || err != want || got != (updateReferenceObservation{}) {
				t.Fatalf("changing virgin inventory answered %v after %d held checks, want %v", err, checks, want)
			}
		})
	}
}

func TestUpdateReferenceVirginJournalReadError(t *testing.T) {
	s := newUpdateStoreFixture(t)
	repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
	updateHoldCheck(t, os.Chmod(s.cell.path(repairLog), 0o644))
	got, err := updateReferenceObserve(t.Context(), t, s, updateReferenceUnboundSource(), nil, false)
	if err != errUpdatePartialState || got != (updateReferenceObservation{}) {
		t.Fatalf("the strict journal read error was lost: %v", err)
	}
}

func TestUpdateReferenceCounterRecoveryReads(t *testing.T) {
	for _, row := range []struct {
		site    string
		minimum int
	}{
		{"folder_created", 0},
		{"floor_published", 1},
		{"before_increment", 1},
		{"increment_published", 2},
	} {
		t.Run(row.site, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			source := updateReferenceUnboundSource()
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			before, err := updateReferenceObserve(t.Context(), t, s, source, nil, false)
			updateHoldCheck(t, err)
			assertUpdateFirstReference(t, s, before, source, 1, 0, false)
			updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))

			cut := errors.New("injected counter cut")
			atCut := false
			oldFile, oldDirectory, oldInstallation := syncFile, syncUpdateStoreDirectory, s.installation
			t.Cleanup(func() { syncFile, syncUpdateStoreDirectory = oldFile, oldDirectory })
			fileSyncs, dirSyncs := 0, 0
			syncFile = func(f *os.File) error {
				fileSyncs++
				if row.site == "before_increment" && fileSyncs == 2 {
					atCut = true
					assertUpdateStoreGeneration(t, s, 1)
					return cut
				}
				return oldFile(f)
			}
			syncUpdateStoreDirectory = func(path string) error {
				dirSyncs++
				if row.site == "floor_published" && dirSyncs == 1 {
					atCut = true
					assertUpdateStoreGeneration(t, s, 1)
					return cut
				}
				err := oldDirectory(path)
				if err == nil && row.site == "increment_published" && dirSyncs == 2 {
					atCut = true
					assertUpdateStoreGeneration(t, s, 2)
					return cut
				}
				return err
			}
			if row.site == "folder_created" {
				s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					if _, err := os.Stat(s.cell.path("journal", "updates")); err == nil {
						atCut = true
						return cut
					}
					return oldInstallation.RevalidateInstallation(ctx, root)
				})
			}
			if n, err := s.spendUpdateGeneration(t.Context(), before.spendMinimum()); n != 0 || err == nil || !atCut {
				t.Fatalf("the selected counter effect did not cut the spend: %d, %v", n, err)
			}
			syncFile, syncUpdateStoreDirectory = oldFile, oldDirectory
			fresh := updateReapResume(t, s)
			observed, err := updateReferenceObserve(t.Context(), t, fresh, source, nil, false)
			updateHoldCheck(t, err)
			assertUpdateFirstReference(t, fresh, observed, source, max(1, row.minimum), row.minimum, row.minimum != 0)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			next, err := fresh.spendUpdateGeneration(t.Context(), observed.spendMinimum())
			updateHoldCheck(t, err)
			if next != max(1, row.minimum)+1 {
				t.Fatal("a resumed spend did not advance by one from the observed floor")
			}
			after, err := updateReferenceObserve(t.Context(), t, fresh, source, nil, false)
			updateHoldCheck(t, err)
			assertUpdateFirstReference(t, fresh, after, source, next, next, true)
			prep := updatePreparation{Initial: after.updateRetainedReference, OperationID: fresh.operation, Data: "next-data"}
			got, err := updateReferenceObserve(t.Context(), t, fresh, source, &prep, false)
			updateHoldCheck(t, err)
			if got != after || prep.Initial.Counter != next {
				t.Fatal("the preparation failed to carry the resumed spend")
			}
		})
	}
}

func TestUpdateReferenceCounterSpendRegression(t *testing.T) {
	for _, kind := range []string{"lower", "remove"} {
		t.Run(kind, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			repairSeed(t, s.cell, updateReferenceOrdinaryJournal())
			seedUpdateStoreCounter(t, s, updateCounter{s.scope, 5})
			seen, err := updateReferenceObserve(t.Context(), t, s, updateReferenceUnboundSource(), nil, false)
			updateHoldCheck(t, err)
			want := errUpdateCounterBackward
			if kind == "lower" {
				seedUpdateStoreCounter(t, s, updateCounter{s.scope, 4})
			} else {
				updateHoldCheck(t, os.Remove(s.cell.path("journal", "updates", "high-water.json")))
				want = errUpdateHistoryMissing
			}
			before := updateHoldTree(t, s.cell)
			if spent, err := s.spendUpdateGeneration(t.Context(), seen.spendMinimum()); spent != 0 || err != want {
				t.Fatalf("spend after counter regression returned %d, %v", spent, err)
			}
			updateHoldUnchanged(t, s.cell, before)
		})
	}
}

func TestUpdateReferenceAfterFirstAbort(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 0)
	for _, step := range []updateTerminalStep{updateTerminalFenceReplayed, updateTerminalWritten, updateTerminalFenceRemoved, updateTerminalClosed} {
		f.step(t, step)
	}
	f.successor(t)
	updateReapAbsent(t, f.cell.path("journal", "updates", updateReferenceName))
	source := updateReferenceUnboundSource()
	got, err := updateReferenceObserve(t.Context(), t, f.updateStore, source, nil, false)
	updateHoldCheck(t, err)
	assertUpdateFirstReference(t, f.updateStore, got, source, 2, 2, true)
}

func TestUpdateReferenceAfterCommit(t *testing.T) {
	for _, name := range []string{"second_update", "after_abort", "after_unopened_spend", "lost_earlier_folder"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateManifestFixture(t, false)
			f.finish(t, 0)
			updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
			updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
			s := f.store
			previous := f.landing.binding
			selected := updateReferenceSource{
				generation: f.prep.Generation, receipt: update.Digest([]byte("selected activation receipt")),
				commitment: f.landing.target,
			}

			log := journalUpdateTestOpen(f.prep.OperationID)
			for _, step := range journalUpdateTestSteps {
				log += journalUpdateTestStep(step, "started") + journalUpdateTestStep(step, "done")
			}
			repairSeed(t, s.cell, log)
			opened, err := s.cell.readUpdateLog(t.Context())
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.Remove(s.cell.path("journal", "maintenance.json")))
			updateHoldCheck(t, syncDirectory(s.cell.path("journal")))
			closed, err := s.cell.closeUpdateLog(t.Context(), s.hold, opened, updateLogClosure{
				hold: s.hold, settled: updateSettled{operationID: f.prep.OperationID},
				line: updateTerminalLine(time.Unix(1700000003, 0).UTC()),
			}, &s)
			updateHoldCheck(t, err)
			if closed.pending != nil || !closed.updateComplete {
				t.Fatal("the committed operation did not close in the outer journal")
			}
			f.fresh(t)
			s = f.store
			want := updateRetainedReference{s.scope, f.prep.Initial.Counter, f.prep.Initial.Lineage, f.prep.Data}
			got, err := updateReferenceObserve(t.Context(), t, s, selected, nil, false)
			updateHoldCheck(t, err)
			if got.updateRetainedReference != want || got.binding != previous || got.spendMinimum() != want.Counter {
				t.Fatal("the selected program did not get the full binding of its landed data")
			}

			switch name {
			case "after_abort", "after_unopened_spend":
				updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
				spent, err := s.spendUpdateGeneration(t.Context(), got.spendMinimum())
				updateHoldCheck(t, err)
				if spent != want.Counter+1 {
					t.Fatal("the next update did not spend the next generation")
				}
				want.Counter = spent
				if name == "after_abort" {
					afterSpend, err := updateReferenceObserve(t.Context(), t, s, selected, nil, false)
					updateHoldCheck(t, err)
					if afterSpend.updateRetainedReference != want || afterSpend.binding != previous {
						t.Fatal("second preparation would use the wrong initial reference")
					}
					abortUpdateReferenceSuccessor(t, s, f.prep, afterSpend)
				}
			case "lost_earlier_folder":
				updateHoldCheck(t, os.RemoveAll(f.parent))
				updateReapAbsent(t, f.parent)
			}
			f.fresh(t)
			s = f.store
			got, err = updateReferenceObserve(t.Context(), t, s, selected, nil, false)
			updateHoldCheck(t, err)
			if got.updateRetainedReference != want || got.binding != previous || !got.counterPresent || got.spendMinimum() != want.Counter {
				t.Fatal("earlier folder state or another spend changed the selected binding")
			}
		})
	}
}

func abortUpdateReferenceSuccessor(t *testing.T, s updateStore, prior updatePreparation, observed updateReferenceObservation) {
	t.Helper()
	prep := prior
	prep.Initial, prep.OperationID, prep.Data = observed.updateRetainedReference, s.operation, "later-data"
	prep.Fence.OperationID, prep.Fence.Generation = prep.OperationID, prep.Initial.Counter
	prep.Target = updateComponentSetIdentity{
		ManifestDigest: update.Digest([]byte("later manifest")), Sequence: prior.Target.Sequence + 1, Tag: "v3", Channel: prior.Target.Channel,
	}
	prep.Generation = "stable-3-" + prep.Target.ManifestDigest[:16]
	plan, _ := updatePlanFixture(prep)
	plan.Source, plan.SourceGeneration, plan.SourceEntry, plan.SourceBinding = prior.Target, prior.Generation, prior.Entry, &observed.binding
	prep.Entry = plan.TargetMember.EntryIdentity(prep.Generation, plan.TargetAnchor.Document)
	journal := makeUpdatePlanJournal(&plan, prep, 0)
	bindUpdatePlanFixture(t, &prep, plan, journal)
	if intent := plan.updatePlanIntent(prep); intent.sourceBinding != observed.binding || intent.sourceData != prior.Data {
		t.Fatal("the operation plan did not receive the selected binding and data")
	}
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), updatePreparationInput{prep, plan, journal}))
	log, err := os.ReadFile(s.cell.path(repairLog))
	updateHoldCheck(t, err)
	repairSeed(t, s.cell, string(log)+journalUpdateTestOpen(prep.OperationID))
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	removal := new(updateTerminalRemoval)
	for _, want := range []updateTerminalStep{updateTerminalFenceReplayed, updateTerminalWritten, updateTerminalFenceRemoved, updateTerminalClosed} {
		step, err := s.advanceUpdateTerminal(t.Context(), prep, subject, updateSettled{operationID: prep.OperationID}, updateTerminalAborted, removal)
		if err != nil || step != want {
			t.Fatalf("second update abort step = %d, %v, want %d", step, err, want)
		}
	}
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
	for _, kind := range []string{"data", "health"} {
		t.Run("changed_during_clean_up/"+kind, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := updateReferenceTestFixture(s)
			c.write(t, s)
			view, err := s.readUpdateReapInventory(t.Context())
			updateHoldCheck(t, err)
			if kind == "data" {
				c.record.Data, c.record.Binding.CandidateData = "data-9", "data-9"
			} else {
				c.record.Binding.HealthProof = update.Digest([]byte("replacement proof"))
			}
			updateReferenceTestWrite(t, s, updateReferenceName, *c.record)
			now, err := s.readUpdateReapInventory(t.Context())
			updateHoldCheck(t, err)
			if view.sameUpdateReapInventory(now) {
				t.Fatal("the clean-up did not notice another reference")
			}
			now.reference = view.reference
			if !view.sameUpdateReapInventory(now) {
				t.Fatal("the fixture changed an inventory member besides the reference")
			}
		})
	}
	t.Run("clean_up_keeps_it", func(t *testing.T) {
		s := newUpdateStoreFixture(t)
		seedUpdateReapIdleJournal(t, s)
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
	err := f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
			updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{}))
			if got, err := s.readUpdateLandingNames(t.Context(), f.ticket, f.original, f.source, f.prep, f.landing); err != nil || got != updateNamesComplete {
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
			want := updateReferenceRecord{s.scope, f.prep.OperationID, f.prep.Initial.Counter, f.prep.Initial.Lineage, f.prep.Data, f.landing.binding}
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
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{}))
	updateReapAbsent(t, c.path("journal", "updates", ".pending-1"))
	for _, name := range lookalikes {
		updateReapFileUnchanged(t, c.path("journal", "updates", name), raw)
	}
}

func TestUpdateReferenceRechecksManifestBeforeEffects(t *testing.T) {
	t.Run("manifest_not_published", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		err := f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	updateHoldCheck(t, s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{}))
	current, displaced := c.path("journal", "updates", updateReferenceName), c.path("journal", "displaced-reference")
	raw, err := os.ReadFile(current)
	updateHoldCheck(t, err)
	exchanged := false
	err = s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
			err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{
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
	if err := s.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{}); err == nil {
		t.Fatal("the same hold published after the pending directory sync failed")
	}
	updateHoldUnchanged(t, c, before)
	f.fresh(t)
	f.reland(t)
	updateHoldCheck(t, f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, updateLandHooks{}))
}
