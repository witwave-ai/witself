package localcell

import (
	"maps"
	"os"
	"testing"
	"time"
)

// repairFaultSeed sets the two halves of the predicate directly: the mark in
// the service record and a supervisor record of the given revision.
func repairFaultSeed(t *testing.T, c *Cell, marked bool, record *supervisorRecord) ServiceDescriptor {
	t.Helper()
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("cannot read the fixture's service record")
	}
	d.Faulted = marked
	if writeAtomic(c.path("service", "descriptor.json"), d, nil) != nil {
		t.Fatal("cannot seed the fixture's service record")
	}
	if record != nil && writeAtomic(c.path("service", "supervisor.json"), record, nil) != nil {
		t.Fatal("cannot seed the fixture's supervisor record")
	}
	return d
}

func repairFaultFailures(count int, revision uint64) *supervisorRecord {
	record := &supervisorRecord{Version: 1, RepairRevision: revision, Attempts: count}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range count {
		record.Failures = append(record.Failures, at.Add(time.Duration(i)*time.Second))
	}
	return record
}

// One predicate decides for status and repair, it reads the records as the
// host that loads them does, and it changes nothing.
func TestRepairFaultPredicate(t *testing.T) {
	const revision = 3
	invalid := func(change func(*supervisorRecord)) *supervisorRecord {
		record := repairFaultFailures(5, revision)
		change(record)
		return record
	}
	for _, tc := range []struct {
		name     string
		marked   bool
		record   *supervisorRecord
		faulted  bool
		unusable bool
	}{
		{name: "clear"},
		{name: "marked", marked: true, faulted: true},
		{name: "marked_stale_revision", marked: true, record: repairFaultFailures(5, revision-1), faulted: true},
		{name: "failures", record: repairFaultFailures(5, revision), faulted: true},
		{name: "four_failures", record: repairFaultFailures(4, revision)},
		{name: "stale_revision", record: repairFaultFailures(5, revision-1)},
		{name: "later_revision", record: repairFaultFailures(5, revision+1)},
		{name: "legacy_version", record: invalid(func(r *supervisorRecord) { r.Version = 0 }), faulted: true},
		{name: "six_failures", record: repairFaultFailures(6, revision), unusable: true},
		{name: "six_stale_failures", record: repairFaultFailures(6, revision-1), unusable: true},
		{name: "negative_attempts", record: invalid(func(r *supervisorRecord) { r.Attempts = -1 }), unusable: true},
		{name: "unknown_version", record: invalid(func(r *supervisorRecord) { r.Version = 2 }), unusable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := descriptorTestCell(t)
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("cannot read the fixture's service record")
			}
			d.RepairRevision = revision
			if writeAtomic(c.path("service", "descriptor.json"), d, nil) != nil {
				t.Fatal("cannot seed the fixture's repair revision")
			}
			d = repairFaultSeed(t, c, tc.marked, tc.record)
			before := supervisorSnapshotInventory(t, c.cfg.Root)

			faulted, err := c.ServiceFaulted()
			if (err != nil) != tc.unusable {
				t.Fatalf("the observation's error differs, want an unusable record = %t", tc.unusable)
			}
			if faulted != tc.faulted {
				t.Fatalf("faulted = %t, want %t", faulted, tc.faulted)
			}
			record, err := c.readSupervisorRecord()
			if (err != nil) != tc.unusable {
				t.Fatal("the supervisor record's validation differs")
			}
			if err == nil && serviceFaulted(d, record) != tc.faulted {
				t.Fatal("the predicate differs from the observation")
			}
			// The host's own load is the reference for both answers.
			h, _, _, _, _ := supervisorTestHooks()
			s := newSupervisor(c, SupervisorPolicy{hooks: &h})
			if err := s.load(t.Context(), d); (err != nil) != tc.unusable {
				t.Fatal("the host accepts another set of supervisor records")
			}
			if s.startupFaulted != tc.faulted {
				t.Fatal("the host that loads these records decides otherwise")
			}
			if !maps.Equal(before, supervisorSnapshotInventory(t, c.cfg.Root)) {
				t.Fatal("the observation changed the cell")
			}
		})
	}
	t.Run("no_service_record", func(t *testing.T) {
		c, _ := unitCell(t)
		if faulted, err := c.ServiceFaulted(); faulted || err != nil {
			t.Fatal("a cell without a service record is faulted or unreadable")
		}
	})
	t.Run("mark_decides_alone", func(t *testing.T) {
		c, _ := descriptorTestCell(t)
		repairFaultSeed(t, c, true, repairFaultFailures(6, 0))
		if faulted, err := c.ServiceFaulted(); !faulted || err != nil {
			t.Fatal("an unusable supervisor record hides the mark")
		}
	})
	t.Run("unreadable_service_record", func(t *testing.T) {
		c, _ := descriptorTestCell(t)
		if testWriteFile(c.path("service", "descriptor.json"), []byte("{"), 0o600) != nil {
			t.Fatal("cannot damage the fixture's service record")
		}
		if faulted, err := c.ServiceFaulted(); faulted || err == nil {
			t.Fatal("an unreadable service record passed for a cell without a fault")
		}
		if _, err := os.Stat(c.path("service", "descriptor.json")); err != nil {
			t.Fatal("the observation removed the service record")
		}
	})
}
