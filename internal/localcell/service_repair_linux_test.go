package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"golang.org/x/sys/unix"
)

const (
	repairFaultJournal  = "journal/operations.jsonl"
	repairFaultRecord   = "service/descriptor.json"
	repairFaultPending  = "service/transition.json"
	repairFaultRevision = 1
)

// repairFaultCell is a stopped, installed cell whose service record has a
// fault: the mark, or five failures under the record's own repair revision.
func repairFaultCell(t *testing.T, desired string, marked bool) (*Cell, ServiceDescriptor) {
	t.Helper()
	c, _ := unitCell(t)
	d := prepareSupervisorTest(t, c)
	d.DesiredState, d.Revision, d.RepairRevision = desired, 7, repairFaultRevision
	repairFaultJSON(t, c, repairFaultRecord, d)
	if marked {
		d = repairFaultSeed(t, c, true, nil)
	} else {
		d = repairFaultSeed(t, c, false, repairFaultFailures(5, repairFaultRevision))
	}
	if err := privateDir(c.path("pg"), true); err != nil {
		t.Fatal("cannot create the fixture's data directory")
	}
	repairFaultWrite(t, c, ".service-host.lock", nil)
	repairFaultWrite(t, c, repairFaultJournal, bytes.Join([][]byte{
		journalRecord(t, "start", "operation", "started"), journalRecord(t, "start", "operation", "done"),
	}, nil))
	return c, d
}

func repairFaultWrite(t *testing.T, c *Cell, name string, data []byte) {
	t.Helper()
	if os.WriteFile(c.path(filepath.FromSlash(name)), data, 0o600) != nil {
		t.Fatalf("cannot write the fixture's %s", name)
	}
}

func repairFaultJSON(t *testing.T, c *Cell, name string, value any) {
	t.Helper()
	if writeAtomic(c.path(filepath.FromSlash(name)), value, nil) != nil {
		t.Fatalf("cannot write the fixture's %s", name)
	}
}

func repairFaultRead(t *testing.T, c *Cell, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(c.path(filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read the fixture's %s", name)
	}
	return data
}

func repairFaultAppend(t *testing.T, c *Cell, data []byte) {
	t.Helper()
	repairFaultWrite(t, c, repairFaultJournal, append(repairFaultRead(t, c, repairFaultJournal), data...))
}

func repairFaultPresent(t *testing.T, c *Cell, name string, want bool) {
	t.Helper()
	_, err := os.Lstat(c.path(filepath.FromSlash(name)))
	if err != nil && !errors.Is(err, os.ErrNotExist) || (err == nil) != want {
		t.Fatalf("%s present = %t, want %t", name, err == nil, want)
	}
}

// repairFaultTree has every name with its mode, its time and its bytes, so a
// file that was rewritten with the same bytes differs too.
func repairFaultTree(t *testing.T, c *Cell) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(c.cfg.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		content := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			content = string(data)
		}
		name, err := filepath.Rel(c.cfg.Root, path)
		tree[name] = fmt.Sprint(info.Mode(), info.ModTime().UnixNano(), " ", content)
		return err
	})
	if err != nil {
		t.Fatal("cannot inventory the fixture")
	}
	return tree
}

func repairFaultSame(t *testing.T, before, after map[string]string) {
	t.Helper()
	for name := range before {
		if after[name] != before[name] {
			t.Errorf("%s changed", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("%s appeared", name)
		}
	}
	if t.Failed() {
		t.Fatal("the refusal changed the cell")
	}
}

type repairFaultCall struct {
	options FaultRepairOptions
	asked   int    // calls for verified programs
	before  string // what the synthetic pg_ctl does first
	after   string // and last
}

// repairFaultPrograms supplies a pg_ctl that ends only the process this test
// started, and leaves a mark when anything calls it.
func repairFaultPrograms(t *testing.T, available bool) *repairFaultCall {
	t.Helper()
	call := &repairFaultCall{}
	call.options = FaultRepairOptions{InstallationID: "lc_test", Binaries: func(context.Context, ServiceDescriptor) (Binaries, error) {
		call.asked++
		if !available {
			return Binaries{}, errors.New("synthetic unverified programs")
		}
		directory := t.TempDir()
		script := "#!/bin/sh\n" + call.before + "read -r pid < \"$3/postmaster.pid\" || exit 1\nkill -TERM \"$pid\" || exit 1\n: > \"$3/called\"\n" + call.after
		if os.WriteFile(filepath.Join(directory, "pg_ctl"), []byte(script), 0o700) != nil {
			t.Error("cannot prepare the synthetic pg_ctl")
		}
		return Binaries{PostgresDir: directory}, nil
	}}
	return call
}

func (call *repairFaultCall) run(t *testing.T, c *Cell) FaultRepair {
	t.Helper()
	return c.RepairFault(t.Context(), call.options)
}

func repairFaultWant(t *testing.T, got FaultRepair, reason FaultRepairReason, record string) {
	t.Helper()
	if got.Reason != reason || got.Record != record {
		t.Fatalf("result = %q %q, want %q %q", got.Reason, got.Record, reason, record)
	}
}

// repairFaultCleared checks the one write: the fault, both revisions and
// nothing else, with no write left pending.
func repairFaultCleared(t *testing.T, c *Cell, before ServiceDescriptor) {
	t.Helper()
	after, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("the repaired service record is unreadable")
	}
	want := before
	want.Faulted, want.Revision, want.RepairRevision = false, before.Revision+1, before.RepairRevision+1
	if !reflect.DeepEqual(after, want) {
		t.Fatal("the repair's write differs from clearing the fault and raising both revisions by one")
	}
	repairFaultPresent(t, c, repairFaultPending, false)
}

// repairFaultExhausted has one counter at its maximum, where it cannot rise.
var repairFaultExhausted = []struct {
	name             string
	revision, repair uint64
}{{"revision", ^uint64(0), repairFaultRevision}, {"repair_revision", 7, ^uint64(0)}}

// repairFaultCounters replaces both counters and keeps the mark.
func repairFaultCounters(t *testing.T, c *Cell, revision, repair uint64) ServiceDescriptor {
	t.Helper()
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("cannot read the fixture's service record")
	}
	d.Revision, d.RepairRevision = revision, repair
	repairFaultJSON(t, c, repairFaultRecord, d)
	return d
}

// repairFaultUnpublished fails when the repair begins to write its record.
func repairFaultUnpublished(t *testing.T, c *Cell) {
	t.Helper()
	c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) {
		t.Errorf("the repair published its record up to %s", stage)
	}
}

func repairFaultPostmaster(t *testing.T, c *Cell, pid int, epoch int64) {
	t.Helper()
	repairFaultWrite(t, c, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n%d\n", pid, c.path("pg"), epoch))
}

// Every refusal is made before the first write, in the documented order, and
// leaves the whole tree as it was: lock files, their times and a torn tail too.
func TestRepairFaultAdmission(t *testing.T) {
	repair := func(t *testing.T, ctx context.Context, c *Cell, call *repairFaultCall) FaultRepair {
		t.Helper()
		names := [...]string{".owner.lock", ".service-host.lock", "run/operation.lock"}
		var locks [len(names)]*os.File
		for i, name := range names {
			path := c.path(filepath.FromSlash(name))
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("cannot inspect fixture lock %s before repair", name)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatalf("cannot open fixture lock %s before repair", name)
			}
			defer func() { _ = file.Close() }()
			locks[i] = file
		}

		got := c.RepairFault(ctx, call.options)

		for i, name := range names {
			path := c.path(filepath.FromSlash(name))
			entry, err := os.Lstat(path)
			file := locks[i]
			if file == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fixture lock %s did not stay absent", name)
				}
				continue
			}
			if err != nil || !entry.Mode().IsRegular() {
				t.Fatalf("fixture lock %s did not stay a regular file", name)
			}
			held, heldErr := file.Stat()
			current, currentErr := os.Stat(path)
			if heldErr != nil || currentErr != nil || !os.SameFile(held, current) {
				t.Fatalf("fixture lock %s changed identity", name)
			}
			if held.Sys().(*syscall.Stat_t).Nlink < 1 {
				t.Fatalf("fixture lock %s was unlinked", name)
			}
		}
		return got
	}
	tail := []byte(`{"operation":"checkpoint","step":"co`)
	maintenance := func(t *testing.T, c *Cell, name string, change func(*ServiceDescriptor)) {
		d, err := c.ServiceDescriptor()
		if err != nil {
			t.Fatal("cannot read the fixture's service record")
		}
		d.DesiredState = "maintenance"
		if change != nil {
			change(&d)
		}
		repairFaultJSON(t, c, name, d)
	}
	checkpoint := func(t *testing.T, c *Cell) {
		repairFaultAppend(t, c, append(journalRecord(t, "checkpoint", "operation", "started"), tail...))
	}
	manifest := func(change func(*Manifest)) func(*testing.T, *Cell) {
		return func(t *testing.T, c *Cell) {
			m, err := readManifest(t.Context(), c.cfg.Root)
			if err != nil {
				t.Fatal("cannot read the fixture's manifest")
			}
			change(m)
			repairFaultJSON(t, c, "manifest.json", m)
		}
	}
	damage := func(name string) func(*testing.T, *Cell) {
		return func(t *testing.T, c *Cell) { repairFaultWrite(t, c, name, []byte("{")) }
	}
	// The row's own context ends the child, so its end is no place to look for it.
	var children []ProcessRecord
	live := func(t *testing.T, c *Cell) {
		child := signalSafetyChild(t)
		child.Root, child.Component = c.cfg.Root, "server"
		repairFaultJSON(t, c, "run/server.json", child)
		children = append(children, child)
	}
	unsignalled := func(t *testing.T) {
		t.Helper()
		for _, child := range children {
			requireSafetyChildAlive(t, child)
		}
		children = nil
	}
	earlierBoot := func(t *testing.T, c *Cell) {
		repairFaultJSON(t, c, "service/boot.json", serviceBootRecord{"lc_test", "linux:old-boot"})
		repairFaultJSON(t, c, "run/postgres.json", ProcessRecord{PID: os.Getpid(), StartTime: "linux:old-boot:7", Root: c.cfg.Root, Component: "postgres"})
		repairFaultPostmaster(t, c, os.Getpid(), 1)
	}
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *Cell)
		reason  FaultRepairReason
		record  string
		asked   int
	}{
		{"none", func(t *testing.T, c *Cell) { repairFaultSeed(t, c, false, repairFaultFailures(4, repairFaultRevision)) }, FaultNone, "", 0},
		{"stale_failures", func(t *testing.T, c *Cell) {
			repairFaultSeed(t, c, false, repairFaultFailures(5, repairFaultRevision-1))
		}, FaultNone, "", 0},
		{"no_service", func(t *testing.T, c *Cell) {
			if os.RemoveAll(c.path("service")) != nil {
				t.Fatal("cannot remove the fixture's service records")
			}
		}, FaultNone, "", 0},
		{"busy", func(t *testing.T, c *Cell) { repairFaultHeld(t, c.cfg.Root, ".service-host.lock") }, FaultBusy, "", 0},
		{"owner_busy", func(t *testing.T, c *Cell) { repairFaultHeld(t, c.cfg.Root, ".owner.lock") }, FaultBusy, "", 0},
		{"operation_busy", func(t *testing.T, c *Cell) { repairFaultHeld(t, c.path("run"), "operation.lock") }, FaultBusy, "", 0},
		{"no_host_lock", func(t *testing.T, c *Cell) { repairFaultRemove(t, c, ".service-host.lock") }, FaultStateUnreadable, "host_lock", 0},
		{"no_owner_lock", func(t *testing.T, c *Cell) { repairFaultRemove(t, c, ".owner.lock") }, FaultStateUnreadable, "owner_lock", 0},
		{"no_operation_lock", func(t *testing.T, c *Cell) { repairFaultRemove(t, c, "run/operation.lock") }, FaultStateUnreadable, "owner_lock", 0},
		{"no_directory", func(t *testing.T, c *Cell) { repairFaultRemove(t, c, "tmp") }, FaultStateUnreadable, "installation", 0},
		{"service", damage(repairFaultRecord), FaultStateUnreadable, "service", 0},
		{"service_other_cell", func(t *testing.T, c *Cell) {
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("cannot read the fixture's service record")
			}
			d.InstallationID = "lc_other"
			repairFaultJSON(t, c, repairFaultRecord, d)
		}, FaultStateUnreadable, "service", 0},
		{"supervisor", damage("service/supervisor.json"), FaultStateUnreadable, "supervisor", 0},
		{"supervisor_six", func(t *testing.T, c *Cell) {
			repairFaultJSON(t, c, "service/supervisor.json", repairFaultFailures(6, repairFaultRevision))
		}, FaultStateUnreadable, "supervisor", 0},
		{"transition", damage(repairFaultPending), FaultStateUnreadable, "transition", 0},
		{"journal", func(t *testing.T, c *Cell) { repairFaultAppend(t, c, []byte("damaged\n")) }, FaultStateUnreadable, "journal", 0},
		{"no_journal", func(t *testing.T, c *Cell) { repairFaultRemove(t, c, repairFaultJournal) }, FaultStateUnreadable, "journal", 0},
		{"manifest", damage("manifest.json"), FaultStateUnreadable, "manifest", 0},
		{"manifest_other_cell", manifest(func(m *Manifest) { m.InstallationID = "lc_other" }), FaultStateUnreadable, "service", 0},
		{"run", damage("run/worker.json"), FaultStateUnreadable, "run", 0},
		{"run_pending", func(t *testing.T, c *Cell) {
			repairFaultJSON(t, c, "run/worker.json", ProcessRecord{PID: os.Getpid(), StartTime: "linux:old-boot:7", Root: c.cfg.Root, Component: "worker", LaunchPending: true})
		}, FaultStateUnreadable, "run", 0},
		{"postmaster", func(t *testing.T, c *Cell) {
			repairFaultWrite(t, c, "pg/postmaster.pid", []byte("1234\n/foreign\n1\n"))
		}, FaultStateUnreadable, "run", 0},
		{"boot", damage("service/boot.json"), FaultStateUnreadable, "boot", 0},
		{"maintenance_record", func(t *testing.T, c *Cell) { maintenance(t, c, repairFaultRecord, nil) }, FaultMaintenance, "", 0},
		{"maintenance_transition", func(t *testing.T, c *Cell) {
			maintenance(t, c, repairFaultPending, func(d *ServiceDescriptor) { d.Revision++ })
		}, FaultMaintenance, "", 0},
		{"maintenance_fence", func(t *testing.T, c *Cell) { serviceTransitionFence(t, c, "Valid") }, FaultMaintenance, "", 0},
		{"maintenance_fence_damaged", func(t *testing.T, c *Cell) { serviceTransitionFence(t, c, "Corrupt") }, FaultMaintenance, "", 0},
		// The order: the fence comes before the records' own write and before
		// an open operation; an open operation before an earlier boot's records.
		{"failures_fence", func(t *testing.T, c *Cell) {
			repairFaultSeed(t, c, false, repairFaultFailures(5, repairFaultRevision))
			serviceTransitionFence(t, c, "Valid")
			checkpoint(t, c)
		}, FaultMaintenance, "", 0},
		{"checkpoint", checkpoint, FaultOperationOpen, "", 0},
		{"earlier_boot_checkpoint", func(t *testing.T, c *Cell) { earlierBoot(t, c); checkpoint(t, c) }, FaultOperationOpen, "", 0},
		{"install", func(t *testing.T, c *Cell) {
			repairFaultAppend(t, c, journalRecord(t, "install", "operation", "started"))
		}, FaultOperationOpen, "", 0},
		{"remove", func(t *testing.T, c *Cell) {
			repairFaultAppend(t, c, journalRecord(t, "remove", "operation", "started"))
		}, FaultOperationOpen, "", 0},
		{"not_installed", manifest(func(m *Manifest) { m.Installed = false }), FaultOperationOpen, "", 0},
		{"removal_retained", manifest(func(m *Manifest) { m.RemovalRetained = true }), FaultOperationOpen, "", 0},
		{"live_unverified", live, FaultBinariesUnavailable, "", 1},
		{"live_checkpoint", func(t *testing.T, c *Cell) { live(t, c); checkpoint(t, c) }, FaultOperationOpen, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			tc.prepare(t, c)
			before, call := repairFaultTree(t, c), repairFaultPrograms(t, false)
			got := repair(t, t.Context(), c, call)
			unsignalled(t)
			repairFaultSame(t, before, repairFaultTree(t, c))
			repairFaultWant(t, got, tc.reason, tc.record)
			if got.JournalTailDiscarded || got.StaleBootRecordsRemoved || got.RecordWriteFinished || got.MayHaveChanged || got.StepsTaken {
				t.Fatal("a refusal reported a change")
			}
			if got.Unfinished != (tc.reason == FaultOperationOpen) {
				t.Fatal("the proof of an unfinished operation differs")
			}
			if call.asked != tc.asked {
				t.Fatalf("verified programs were asked for %d times, want %d", call.asked, tc.asked)
			}
		})
	}
	t.Run("other_installation", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		before, call := repairFaultTree(t, c), repairFaultPrograms(t, false)
		call.options.InstallationID = "lc_other"
		got := repair(t, t.Context(), c, call)
		repairFaultSame(t, before, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultStateUnreadable, "manifest")
	})
	// A cancelled command changes nothing: not a cut write that only waits to be
	// retired, and it does not go on to verify programs.
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *Cell)
	}{
		{"cancelled", nil},
		{"cancelled_live", live},
		{"cancelled_equal_write", func(t *testing.T, c *Cell) {
			repairFaultWrite(t, c, repairFaultPending, repairFaultRead(t, c, repairFaultRecord))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			if tc.prepare != nil {
				tc.prepare(t, c)
			}
			before, call := repairFaultTree(t, c), repairFaultPrograms(t, true)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			got := repair(t, ctx, c, call)
			unsignalled(t)
			repairFaultSame(t, before, repairFaultTree(t, c))
			if got != (FaultRepair{Reason: FaultNotStopped, DesiredState: "running", Marked: true}) || call.asked != 0 {
				t.Fatalf("a cancelled repair answers %+v after %d calls for programs", got, call.asked)
			}
		})
	}
	t.Run("cancelled_verifying", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		live(t, c)
		before, call := repairFaultTree(t, c), repairFaultPrograms(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		call.options.Binaries = func(verifying context.Context, _ ServiceDescriptor) (Binaries, error) {
			cancel()
			return Binaries{}, verifying.Err()
		}
		got := repair(t, ctx, c, call)
		unsignalled(t)
		repairFaultSame(t, before, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultNotStopped, "")
	})
	// What the records alone decided stays the answer of a cancelled command,
	// including proof of an unfinished operation.
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *Cell)
		want    FaultRepair
	}{
		{"none", func(t *testing.T, c *Cell) { repairFaultSeed(t, c, false, nil) }, FaultRepair{Reason: FaultNone, DesiredState: "running"}},
		{"busy", func(t *testing.T, c *Cell) { repairFaultHeld(t, c.cfg.Root, ".service-host.lock") }, FaultRepair{Reason: FaultBusy, DesiredState: "running", Marked: true}},
		{"unreadable", damage("manifest.json"), FaultRepair{Reason: FaultStateUnreadable, Record: "manifest", DesiredState: "running", Marked: true}},
		{"maintenance", func(t *testing.T, c *Cell) { serviceTransitionFence(t, c, "Valid") }, FaultRepair{Reason: FaultMaintenance, DesiredState: "running", Marked: true}},
		{"exhausted", func(t *testing.T, c *Cell) { repairFaultCounters(t, c, ^uint64(0), repairFaultRevision) },
			FaultRepair{Reason: FaultStateUnreadable, Record: "service", DesiredState: "running", Marked: true}},
		{"pending", func(t *testing.T, c *Cell) {
			d := repairFaultCounters(t, c, 7, repairFaultRevision)
			d.DesiredState, d.Revision = "stopped", d.Revision+1
			repairFaultJSON(t, c, repairFaultPending, d)
		}, FaultRepair{Reason: FaultRecordWritePending, DesiredState: "running", Marked: true}},
		{"operation", checkpoint, FaultRepair{Reason: FaultOperationOpen, DesiredState: "running", Marked: true, Unfinished: true}},
	} {
		t.Run("cancelled_answer_"+tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			tc.prepare(t, c)
			before, call := repairFaultTree(t, c), repairFaultPrograms(t, true)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			got := repair(t, ctx, c, call)
			repairFaultSame(t, before, repairFaultTree(t, c))
			if !errors.Is(ctx.Err(), context.Canceled) || got != tc.want || call.asked != 0 {
				t.Fatalf("a cancelled repair answers %+v after %d calls for programs", got, call.asked)
			}
		})
	}
	// The caller's context reaches the reads that look for a live program: a
	// foreign lease on one ends with the command, before any program is asked for.
	t.Run("cancelled_lease", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		live(t, c)
		call := repairFaultPrograms(t, true)
		r := &faultRepair{cell: c, options: call.options, stop: c}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		l := leaseTaken(t, leaseHolder(t, "kept", unix.F_WRLCK), c.path("run", "server.json"))
		leaseWait.ceiling = 10 * time.Second
		started := time.Now()
		err := r.stopPrograms(ctx, d)
		elapsed := time.Since(started)
		l.close()
		unsignalled(t)
		if !errors.Is(err, context.Canceled) || call.asked != 0 || r.stop != c {
			t.Fatal("a cancelled step went on to the programs")
		}
		if elapsed >= leaseWait.ceiling/2 {
			t.Fatal("a cancelled step waited for the lease")
		}
	})
	// A counter that cannot rise refuses after every unreadable record, a clear
	// cell, maintenance and an open operation, and before the programs.
	for _, counter := range repairFaultExhausted {
		for _, tc := range []struct {
			name    string
			prepare func(*testing.T, *Cell)
			reason  FaultRepairReason
			record  string
		}{
			{"alone", nil, FaultStateUnreadable, "service"},
			{"live", live, FaultStateUnreadable, "service"},
			{"clear", func(t *testing.T, c *Cell) { repairFaultSeed(t, c, false, nil) }, FaultNone, ""},
			{"manifest", damage("manifest.json"), FaultStateUnreadable, "manifest"},
			{"journal", func(t *testing.T, c *Cell) { repairFaultAppend(t, c, []byte("damaged\n")) }, FaultStateUnreadable, "journal"},
			{"maintenance", func(t *testing.T, c *Cell) { maintenance(t, c, repairFaultRecord, nil) }, FaultMaintenance, ""},
			{"fence", func(t *testing.T, c *Cell) { serviceTransitionFence(t, c, "Valid") }, FaultMaintenance, ""},
			{"checkpoint", checkpoint, FaultOperationOpen, ""},
		} {
			t.Run("exhausted_"+counter.name+"_"+tc.name, func(t *testing.T) {
				c, _ := repairFaultCell(t, "running", true)
				repairFaultCounters(t, c, counter.revision, counter.repair)
				if tc.prepare != nil {
					tc.prepare(t, c)
				}
				repairFaultUnpublished(t, c)
				before, call := repairFaultTree(t, c), repairFaultPrograms(t, true)
				got := repair(t, t.Context(), c, call)
				unsignalled(t)
				repairFaultSame(t, before, repairFaultTree(t, c))
				repairFaultWant(t, got, tc.reason, tc.record)
				if got.MayHaveChanged || call.asked != 0 {
					t.Fatal("an exhausted counter led to a change or to the programs")
				}
			})
		}
	}
	// One step below the maximum is still a step.
	for _, tc := range []struct {
		name             string
		revision, repair uint64
	}{
		{"last_revision", ^uint64(0) - 1, repairFaultRevision}, {"last_repair_revision", 7, ^uint64(0) - 1}, {"last_both", ^uint64(0) - 1, ^uint64(0) - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			d := repairFaultCounters(t, c, tc.revision, tc.repair)
			repairFaultWant(t, repair(t, t.Context(), c, repairFaultPrograms(t, false)), FaultRepaired, "")
			repairFaultCleared(t, c, d)
		})
	}
	for _, desired := range []string{"running", "stopped"} {
		for _, marked := range []bool{true, false} {
			t.Run(fmt.Sprintf("admitted_%s_marked_%t", desired, marked), func(t *testing.T) {
				c, d := repairFaultCell(t, desired, marked)
				supervisor := map[string]string{}
				maps.Copy(supervisor, repairFaultTree(t, c))
				call := repairFaultPrograms(t, false)
				got := repair(t, t.Context(), c, call)
				repairFaultWant(t, got, FaultRepaired, "")
				if got.DesiredState != desired || got.Marked != marked || got.Failures == marked {
					t.Fatal("the result differs from the records it found")
				}
				if got.JournalTailDiscarded || got.StaleBootRecordsRemoved || got.RecordWriteFinished || call.asked != 0 {
					t.Fatal("a plain repair reported or used more than it did")
				}
				repairFaultCleared(t, c, d)

				// With no host since, the failures stay under the old revision.
				if faulted, err := c.ServiceFaulted(); faulted || err != nil {
					t.Fatal("the repaired cell is still faulted")
				}
				settled := repairFaultTree(t, c)
				if settled["service/supervisor.json"] != supervisor["service/supervisor.json"] {
					t.Fatal("the repair changed the supervisor record")
				}
				repairFaultWant(t, repair(t, t.Context(), c, call), FaultNone, "")
				repairFaultSame(t, settled, repairFaultTree(t, c))
			})
		}
	}
}

func repairFaultHeld(t *testing.T, directory, name string) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), directory, name)
	if err != nil {
		t.Fatalf("cannot hold the fixture's %s", name)
	}
	t.Cleanup(func() { _ = guard.Close() })
}

func repairFaultRemove(t *testing.T, c *Cell, name string) {
	t.Helper()
	if os.Remove(c.path(filepath.FromSlash(name))) != nil {
		t.Fatalf("cannot remove the fixture's %s", name)
	}
}

// A write that was cut is finished, taken over or left alone by comparing both
// files field by field.
func TestRepairFaultTransition(t *testing.T) {
	delta := func(d ServiceDescriptor) ServiceDescriptor {
		d.Faulted, d.Revision, d.RepairRevision = false, d.Revision+1, d.RepairRevision+1
		return d
	}
	unfaulted := func(t *testing.T, c *Cell) { repairFaultSeed(t, c, false, repairFaultFailures(0, repairFaultRevision)) }
	failures := func(t *testing.T, c *Cell) { repairFaultSeed(t, c, false, repairFaultFailures(5, repairFaultRevision)) }
	for _, tc := range []struct {
		name     string
		prepare  func(*testing.T, *Cell)
		pending  func(ServiceDescriptor) ServiceDescriptor
		reason   FaultRepairReason
		finished bool
	}{
		{"equal_marked", nil, func(d ServiceDescriptor) ServiceDescriptor { return d }, FaultRepaired, true},
		{"equal_failures", failures, func(d ServiceDescriptor) ServiceDescriptor { return d }, FaultRepaired, true},
		{"equal_clear", unfaulted, func(d ServiceDescriptor) ServiceDescriptor { return d }, FaultNone, true},
		{"delta_marked", nil, delta, FaultRepaired, false},
		{"delta_failures", failures, delta, FaultRepaired, false},
		{"delta_clear", unfaulted, delta, FaultRecordWritePending, false},
		{"extra_field", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d = delta(d)
			d.DesiredState = "stopped"
			return d
		}, FaultRecordWritePending, false},
		{"extra_payload", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d = delta(d)
			d.Payload.Args = append([]string{}, append(d.Payload.Args, "--changed")...)
			return d
		}, FaultRecordWritePending, false},
		{"revision_only", nil, func(d ServiceDescriptor) ServiceDescriptor { d.Revision++; return d }, FaultRecordWritePending, false},
		{"revision_twice", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d = delta(d)
			d.Revision++
			return d
		}, FaultRecordWritePending, false},
		{"still_marked", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d = delta(d)
			d.Faulted = true
			return d
		}, FaultRecordWritePending, false},
		{"pending_stop", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d.DesiredState, d.Revision = "stopped", d.Revision+1
			return d
		}, FaultRecordWritePending, false},
		{"pending_mark", failures, func(d ServiceDescriptor) ServiceDescriptor {
			d.Faulted, d.Revision = true, d.Revision+1
			return d
		}, FaultRecordWritePending, false},
		{"pending_maintenance", nil, func(d ServiceDescriptor) ServiceDescriptor {
			d.DesiredState, d.Revision = "maintenance", d.Revision+1
			return d
		}, FaultMaintenance, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			if tc.prepare != nil {
				tc.prepare(t, c)
			}
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("cannot read the fixture's service record")
			}
			repairFaultJSON(t, c, repairFaultPending, tc.pending(d))
			before, call := repairFaultTree(t, c), repairFaultPrograms(t, false)
			got := call.run(t, c)
			if got.Reason != tc.reason {
				t.Fatalf("result = %q, want %q", got.Reason, tc.reason)
			}
			if got.RecordWriteFinished != tc.finished {
				t.Fatalf("record write finished = %t, want %t", got.RecordWriteFinished, tc.finished)
			}
			after := repairFaultTree(t, c)
			switch {
			case tc.reason == FaultRepaired:
				repairFaultCleared(t, c, d)
			case tc.finished:
				repairFaultPresent(t, c, repairFaultPending, false)
				// Only the retired copy and its directory's time differ.
				delete(before, repairFaultPending)
				delete(before, "service")
				delete(after, "service")
				repairFaultSame(t, before, after)
			default:
				repairFaultSame(t, before, after)
			}
			if call.asked != 0 {
				t.Fatal("verified programs were asked for without a live program")
			}
		})
	}
	// An exhausted counter comes before every cut write: the finished one is not
	// retired, and the wrapped counters are never this repair's own write.
	for _, counter := range repairFaultExhausted {
		for _, tc := range []struct {
			name    string
			marked  bool
			pending func(ServiceDescriptor) ServiceDescriptor
		}{
			{"equal_marked", true, func(d ServiceDescriptor) ServiceDescriptor { return d }},
			{"equal_clear", false, func(d ServiceDescriptor) ServiceDescriptor { return d }},
			{"wrapped", true, delta},
			{"foreign", true, func(d ServiceDescriptor) ServiceDescriptor { d.DesiredState = "stopped"; return d }},
		} {
			t.Run("exhausted_"+counter.name+"_"+tc.name, func(t *testing.T) {
				c, _ := repairFaultCell(t, "running", true)
				repairFaultSeed(t, c, tc.marked, nil)
				d := repairFaultCounters(t, c, counter.revision, counter.repair)
				repairFaultJSON(t, c, repairFaultPending, tc.pending(d))
				repairFaultUnpublished(t, c)
				if records, unreadable := c.readFaultRecords(); unreadable != "" || records.repairPending() {
					t.Fatal("a write with an exhausted counter passes for this repair's own")
				}
				before := repairFaultTree(t, c)
				got := repairFaultPrograms(t, false).run(t, c)
				repairFaultSame(t, before, repairFaultTree(t, c))
				if got != (FaultRepair{Reason: FaultStateUnreadable, Record: "service", DesiredState: "running", Marked: tc.marked}) {
					t.Fatalf("result = %+v", got)
				}
			})
		}
	}
	t.Run("last_pending", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		d := repairFaultCounters(t, c, ^uint64(0)-1, ^uint64(0)-1)
		repairFaultJSON(t, c, repairFaultPending, delta(d))
		if records, unreadable := c.readFaultRecords(); unreadable != "" || !records.repairPending() {
			t.Fatal("the last possible repair is not recognized")
		}
		repairFaultWant(t, repairFaultPrograms(t, false).run(t, c), FaultRepaired, "")
		repairFaultCleared(t, c, d)
	})
	for _, tc := range []struct{ name, data string }{
		{"malformed", "{"}, {"empty", ""}, {"two_values", "{}{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			repairFaultWrite(t, c, repairFaultPending, []byte(tc.data))
			before := repairFaultTree(t, c)
			got := repairFaultPrograms(t, false).run(t, c)
			repairFaultSame(t, before, repairFaultTree(t, c))
			repairFaultWant(t, got, FaultStateUnreadable, "transition")
		})
	}
	t.Run("unknown_member", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		// Equal in every known field: only the decoder can refuse it.
		data := bytes.TrimSpace(repairFaultRead(t, c, repairFaultRecord))
		repairFaultWrite(t, c, repairFaultPending, append(bytes.TrimSuffix(data, []byte("}")), []byte(`,"later":true}`)...))
		before := repairFaultTree(t, c)
		got := repairFaultPrograms(t, false).run(t, c)
		repairFaultSame(t, before, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultStateUnreadable, "transition")
	})
	t.Run("no_record", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		repairFaultRemove(t, c, repairFaultRecord)
		repairFaultJSON(t, c, repairFaultPending, d)
		before := repairFaultTree(t, c)
		got := repairFaultPrograms(t, false).run(t, c)
		repairFaultSame(t, before, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultRecordWritePending, "")
	})
	// A live program without verified programs refuses before the retirement.
	t.Run("equal_live", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		repairFaultJSON(t, c, repairFaultPending, d)
		child := signalSafetyChild(t)
		record := child
		record.Root, record.Component = c.cfg.Root, "worker"
		repairFaultJSON(t, c, "run/worker.json", record)
		before := repairFaultTree(t, c)
		got := repairFaultPrograms(t, false).run(t, c)
		repairFaultSame(t, before, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultBinariesUnavailable, "")
		requireSafetyChildAlive(t, child)
	})
	for _, boundary := range []string{"journal", "descriptor", "retired"} {
		for _, next := range []string{"rerun", "host"} {
			t.Run("cut_"+boundary+"_"+next, func(t *testing.T) { repairFaultCut(t, boundary, next == "host") })
		}
	}
}

// repairFaultCut ends the repair at one boundary of its record write, then
// either runs it once more or starts a host as a login would.
func repairFaultCut(t *testing.T, boundary string, host bool) {
	c, before := repairFaultCell(t, "running", true)
	call := repairFaultPrograms(t, false)
	func() {
		defer func() {
			c.observeServiceDescriptor = nil
			if recover() != boundary {
				t.Fatal("the repair did not reach the boundary")
			}
		}()
		c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) {
			if stage == boundary {
				panic(boundary)
			}
		}
		call.run(t, c)
	}()
	repairFaultPresent(t, c, repairFaultPending, boundary != "retired")
	if !host {
		got := call.run(t, c)
		if boundary == "journal" {
			repairFaultWant(t, got, FaultRepaired, "")
		} else {
			repairFaultWant(t, got, FaultNone, "")
		}
		if got.RecordWriteFinished != (boundary == "descriptor") {
			t.Fatal("the rerun misreports the finished record write")
		}
		repairFaultCleared(t, c, before)
		return
	}
	starts, state := repairFaultHost(t, c)
	after, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("cannot read the service record after the host")
	}
	switch boundary {
	case "journal":
		// The old record still stands, so the host stays faulted.
		if starts != 0 || state != "faulted" || !reflect.DeepEqual(after, before) {
			t.Fatal("the host used a record write that was never published")
		}
		repairFaultWant(t, call.run(t, c), FaultRepaired, "")
		repairFaultCleared(t, c, before)
	case "descriptor":
		// Today the leftover copy refuses every start, so the host opens the
		// circuit again and its own record write replaces the copy.
		if starts != 0 || state != "faulted" || !after.Faulted || after.RepairRevision != before.RepairRevision+1 {
			t.Fatal("a host no longer faults again over a leftover record write")
		}
		repairFaultPresent(t, c, repairFaultPending, false)
		repairFaultWant(t, call.run(t, c), FaultRepaired, "")
		repairFaultCleared(t, c, after)
	case "retired":
		if starts != 1 || state != "running" || after.Faulted {
			t.Fatal("a host did not start the repaired cell")
		}
	}
}

// repairFaultHost runs the unattended start of a host on a synthetic clock,
// with the real reconciliation, repair, stop and start fence. No program runs.
func repairFaultHost(t *testing.T, c *Cell) (starts int, state string) {
	t.Helper()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	h := supervisorHooks{
		start: func(ctx context.Context) error {
			if err := c.serviceStartFence(ctx); err != nil {
				return err
			}
			starts++
			return nil
		},
		stop: c.stopServiceChildren, repair: c.Repair, reconcile: c.reconcileServiceBoot,
		health: func(context.Context) error { return nil },
		now:    func() time.Time { return now }, initialBackoff: time.Millisecond, maxBackoff: 10 * time.Millisecond, failureWindow: time.Minute,
	}
	s := newSupervisor(c, SupervisorPolicy{hooks: &h})
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("the host cannot read the service record")
	}
	if err := s.load(t.Context(), d); err != nil {
		t.Fatal("the host cannot load the supervisor record")
	}
	s.pendingStartup = serviceStartupReconcile
	for range 12 {
		if err := s.tick(t.Context()); err != nil {
			t.Fatalf("the host failed: %v", err)
		}
		if s.status.State == "faulted" {
			break
		}
		now = now.Add(20 * time.Millisecond)
	}
	return starts, s.status.State
}

// The host lock is held from the first decision to the last write. Whatever
// happens between two owner holds is found by the last one.
func TestRepairFaultHolds(t *testing.T) {
	locks := []string{".owner.lock", "run/operation.lock", ".service-host.lock"}
	openLock := func(t *testing.T, c *Cell, name string) *os.File {
		t.Helper()
		file, err := os.Open(c.path(name))
		if err != nil {
			t.Fatal("cannot open a fixture lock")
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	sameLock := func(t *testing.T, c *Cell, name string, file *os.File) {
		t.Helper()
		current, err := os.Lstat(c.path(name))
		original, statErr := file.Stat()
		if err != nil || statErr != nil || !current.Mode().IsRegular() ||
			!os.SameFile(original, current) || original.Sys().(*syscall.Stat_t).Nlink < 1 {
			t.Fatalf("fixture lock %s changed identity", name)
		}
	}
	const bootRecord = "service/boot.json"
	bareTail := []byte(`{"operation":"checkpoint"`)
	for _, tc := range []struct {
		name, boundary string
		want           FaultRepair
	}{
		{"layout_first_pair", "host_held", FaultRepair{
			Reason: FaultStateUnreadable, Record: "installation", DesiredState: "running", Marked: true,
		}},
		{"layout_middle_pair", "boot_settled", FaultRepair{
			Reason: FaultNotStopped, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true,
		}},
		{"layout_last_pair", "stopped", FaultRepair{
			Reason: FaultOperationOpen, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true,
			JournalTailDiscarded: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			repairFaultUnpublished(t, c)
			fault := repairFaultRead(t, c, repairFaultRecord)
			repairFaultAppend(t, c, bareTail)
			dir := c.path("recovery")
			if err := privateDir(dir, true); err != nil {
				t.Fatal("could not prepare private layout fixture")
			}
			files := make([]*os.File, 0, len(locks))
			for _, name := range locks {
				files = append(files, openLock(t, c, name))
			}
			call := repairFaultPrograms(t, false)
			boundaries, starts, finishes := 0, 0, 0
			var afterHook map[string]string
			call.options.reached = func(point string) {
				if point == tc.boundary {
					boundaries++
				}
			}
			c.observeRootWalk = func(start bool) {
				if boundaries == 0 {
					return
				}
				if !start {
					finishes++
					return
				}
				starts++
				if starts != 2 {
					return
				}
				for _, file := range files {
					if err := lockFile(file); !errors.Is(err, ErrLocked) {
						if err == nil {
							_ = unlockFile(file)
						}
						t.Fatal("second layout walk did not hold all three locks")
					}
				}
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal("could not invalidate private layout fixture")
				}
				repairFaultPresent(t, c, repairFaultPending, false)
				afterHook = repairFaultTree(t, c)
			}

			got := call.run(t, c)
			if got != tc.want {
				t.Fatal("wrong receipt for layout failure under the held pair")
			}
			if boundaries != 1 || starts != 2 || finishes != 2 || afterHook == nil {
				t.Fatal("did not invalidate layout at exactly the second walk of the selected hold")
			}
			if call.asked != 0 || !bytes.Equal(fault, repairFaultRead(t, c, repairFaultRecord)) {
				t.Fatal("layout failure requested binaries or changed the fault record")
			}
			repairFaultPresent(t, c, repairFaultPending, false)
			repairFaultSame(t, afterHook, repairFaultTree(t, c))
			for i, name := range locks {
				file := files[i]
				sameLock(t, c, name, file)
				if err := lockFile(file); err != nil {
					t.Fatal("layout refusal left a lock held")
				}
				if err := unlockFile(file); err != nil {
					t.Fatal("could not release the fixture probe")
				}
			}
		})
	}
	for _, tc := range []struct {
		name, point string
		cancelled   bool
	}{
		{"newer_checkpoint_decided", "decided", false},
		{"newer_checkpoint_boot_settled", "boot_settled", false},
		{"newer_checkpoint_boot_settled_cancelled", "boot_settled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			if err := os.Remove(c.path(bootRecord)); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cannot arrange absent boot publication")
			}
			repairFaultUnpublished(t, c)
			kept := repairFaultRead(t, c, repairFaultJournal)
			opener := journalRecord(t, "checkpoint", "operation", "started")
			repairFaultAppend(t, c, opener[:len(opener)-2])
			progress, err := c.readJournal(t.Context())
			if err != nil || !progress.tornTail || progress.pending != nil {
				t.Fatal("the initial journal lacks an uncommitted checkpoint opener")
			}
			call := repairFaultPrograms(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var afterHook map[string]string
			hits := 0
			call.options.reached = func(point string) {
				if point != tc.point {
					return
				}
				hits++
				func() {
					lock, err := c.holdExistingLocks()
					if err != nil {
						t.Fatal("cannot independently hold the fixture")
					}
					defer func() {
						if lock.Close() != nil {
							t.Error("cannot release the fixture owner pair")
						}
					}()
					root, err := os.OpenRoot(c.cfg.Root)
					if err != nil {
						t.Fatal("cannot open the fixture root")
					}
					defer func() { _ = root.Close() }()
					status, err := c.repairOwnedJournal(t.Context(), lock.files[0], root)
					if err != nil || status != CheckpointJournalTailDiscarded ||
						!bytes.Equal(repairFaultRead(t, c, repairFaultJournal), kept) {
						t.Fatal("the checkpoint journal did not settle only the tear")
					}
					// This writes a durable opener without executing a checkpoint.
					if err := c.journal(t.Context(), "checkpoint", "operation", "started"); err != nil {
						t.Fatal("cannot open the synthetic checkpoint durably")
					}
				}()
				afterHook = repairFaultTree(t, c)
				if tc.cancelled {
					cancel()
				}
			}
			got := c.RepairFault(ctx, call.options)
			after := repairFaultTree(t, c)
			if hits != 1 {
				t.Fatal("the checkpoint replacement point was not reached once")
			}
			if after[bootRecord] != afterHook[bootRecord] {
				t.Fatal("boot.json changed after the checkpoint opened")
			}
			steps := tc.point == "boot_settled"
			repairFaultPresent(t, c, bootRecord, steps)
			repairFaultWant(t, got, FaultOperationOpen, "")
			if got != (FaultRepair{Reason: FaultOperationOpen, DesiredState: "running", Marked: true,
				StepsTaken: steps, MayHaveChanged: steps, Unfinished: true}) {
				t.Fatal("the repair misreported the proof or its earlier effects")
			}
			if tc.cancelled && !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatal("the repair was not cancelled after the checkpoint opened")
			}
			repairFaultSame(t, afterHook, after)
		})
	}
	t.Run("journal_time_only", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		repairFaultUnpublished(t, c)
		repairFaultAppend(t, c, bareTail)
		call := repairFaultPrograms(t, false)
		var afterHook map[string]string
		hits := 0
		call.options.reached = func(point string) {
			if point != "boot_settled" {
				return
			}
			hits++
			path := c.path(repairFaultJournal)
			data := repairFaultRead(t, c, repairFaultJournal)
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal("cannot read the journal's previous timestamps")
			}
			atime := before.Sys().(*syscall.Stat_t).Atim
			if os.Chtimes(path, time.Unix(int64(atime.Sec), int64(atime.Nsec)), before.ModTime().Add(time.Hour)) != nil {
				t.Fatal("cannot change just the fixture journal time")
			}
			after, err := os.Stat(path)
			if err != nil || before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() ||
				after.Sys().(*syscall.Stat_t).Atim != atime || !os.SameFile(before, after) || !bytes.Equal(data, repairFaultRead(t, c, repairFaultJournal)) {
				t.Fatal("the journal time change also changed the journal contents or identity")
			}
			serviceTransitionFence(t, c, "Valid")
			afterHook = repairFaultTree(t, c)
		}
		got := call.run(t, c)
		if got.JournalTailDiscarded {
			t.Fatal("the repair attributed a timestamp change to a truncation")
		}
		repairFaultWant(t, got, FaultOperationOpen, "")
		if hits != 1 || got.Unfinished || !got.StepsTaken || !got.MayHaveChanged {
			t.Fatal("the maintenance refusal misreported the prior step")
		}
		repairFaultSame(t, afterHook, repairFaultTree(t, c))
	})

	for _, missing := range []struct{ label, path string }{
		{"owner", ".owner.lock"}, {"operation", "run/operation.lock"}, {"run", "run"},
	} {
		for _, boundary := range []string{"decided", "boot_settled", "repaired", "stopped"} {
			if missing.label == "run" && boundary != "boot_settled" {
				continue
			}
			t.Run("lost_"+missing.label+"_"+boundary, func(t *testing.T) {
				c, _ := repairFaultCell(t, "running", true)
				repairFaultUnpublished(t, c)
				repairFaultAppend(t, c, bareTail)
				surviving := make(map[string]*os.File)
				for _, name := range locks {
					if name != missing.path && (name != "run/operation.lock" || missing.label != "run") {
						surviving[name] = openLock(t, c, name)
					}
				}
				var movedOperation *os.File
				if missing.label == "run" {
					movedOperation = openLock(t, c, "run/operation.lock")
				}
				call := repairFaultPrograms(t, false)
				var afterHook map[string]string
				hits := 0
				call.options.reached = func(point string) {
					if point != boundary {
						return
					}
					hits++
					if missing.label == "run" {
						if os.Rename(c.path("run"), c.path("saved-run")) != nil {
							t.Fatal("cannot move the fixture run directory")
						}
						repairFaultPresent(t, c, "run/operation.lock", false)
					} else {
						repairFaultRemove(t, c, missing.path)
					}
					repairFaultPresent(t, c, missing.path, false)
					afterHook = repairFaultTree(t, c)
				}
				got := call.run(t, c)
				if hits != 1 {
					t.Fatal("the lock removal point was not reached once")
				}
				repairFaultPresent(t, c, missing.path, false)
				if missing.label == "run" {
					repairFaultPresent(t, c, "run/operation.lock", false)
					sameLock(t, c, "saved-run/operation.lock", movedOperation)
				}
				for name, file := range surviving {
					sameLock(t, c, name, file)
				}
				steps := boundary != "decided"
				discarded := boundary == "repaired" || boundary == "stopped"
				repairFaultWant(t, got, FaultStateUnreadable, "owner_lock")
				if got != (FaultRepair{Reason: FaultStateUnreadable, Record: "owner_lock", DesiredState: "running",
					Marked: true, StepsTaken: steps, MayHaveChanged: steps, JournalTailDiscarded: discarded}) {
					t.Fatal("the missing-lock refusal misreported the earlier effects")
				}
				repairFaultSame(t, afterHook, repairFaultTree(t, c))
			})
		}
	}

	for _, tc := range []struct{ name, point string }{
		{"replaced_host_decided", "decided"}, {"replaced_host_boot_settled", "boot_settled"},
		{"replaced_host_repaired", "repaired"}, {"replaced_host_retirement", "host_held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			if tc.point == "host_held" {
				repairFaultJSON(t, c, repairFaultPending, d)
			} else {
				repairFaultAppend(t, c, bareTail)
			}
			repairFaultUnpublished(t, c)
			owner := openLock(t, c, ".owner.lock")
			operation := openLock(t, c, "run/operation.lock")
			host := openLock(t, c, ".service-host.lock")
			call := repairFaultPrograms(t, false)
			var replacement *os.File
			var afterHook map[string]string
			hits := 0
			call.options.reached = func(point string) {
				if afterHook != nil {
					t.Error("the repair reached a later step after the host replacement")
				}
				if point != tc.point {
					return
				}
				hits++
				repairFaultRemove(t, c, ".service-host.lock")
				repairFaultWrite(t, c, ".service-host.lock", nil)
				replacement = openLock(t, c, ".service-host.lock")
				old, oldErr := host.Stat()
				current, currentErr := replacement.Stat()
				if oldErr != nil || currentErr != nil || os.SameFile(old, current) {
					t.Fatal("the host lock was not replaced")
				}
				afterHook = repairFaultTree(t, c)
			}
			got := call.run(t, c)
			if hits != 1 {
				t.Fatal("the host replacement point was not reached once")
			}
			sameLock(t, c, ".owner.lock", owner)
			sameLock(t, c, "run/operation.lock", operation)
			sameLock(t, c, ".service-host.lock", replacement)
			repairFaultWant(t, got, FaultOperationOpen, "")
			steps := tc.point == "boot_settled" || tc.point == "repaired"
			if got != (FaultRepair{Reason: FaultOperationOpen, DesiredState: "running", Marked: true,
				StepsTaken: steps, MayHaveChanged: steps, JournalTailDiscarded: tc.point == "repaired"}) {
				t.Fatal("the host replacement refusal misreported the earlier effects")
			}
			repairFaultSame(t, afterHook, repairFaultTree(t, c))
		})
	}
	t.Run("host_lifetime", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		call, seen := repairFaultPrograms(t, false), []string{}
		// A competing host tries the lock at each point, on its own handle.
		compete := func(point string) {
			guard, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, ".service-host.lock")
			if guard != nil {
				_ = guard.Close()
			}
			if !errors.Is(err, lockfile.ErrBusy) {
				t.Errorf("a host could take the lock at %s", point)
			}
			seen = append(seen, point)
		}
		call.options.reached = func(point string) {
			if point != "observed" {
				compete(point)
			}
		}
		c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) { compete("write_" + stage) }
		got := call.run(t, c)
		if t.Failed() {
			t.Fatal("the host lock was free during the repair")
		}
		repairFaultWant(t, got, FaultRepaired, "")
		if strings.Join(seen, " ") != "host_held decided boot_settled repaired stopped write_journal write_descriptor write_retired" {
			t.Fatal("the repair's points differ")
		}
		repairFaultCleared(t, c, d)
		repairFaultHeld(t, c.cfg.Root, ".service-host.lock")
	})
	t.Run("late_operation", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		call, opened := repairFaultPrograms(t, false), []byte(nil)
		record := repairFaultRead(t, c, repairFaultRecord)
		call.options.reached = func(point string) {
			if point == "stopped" {
				repairFaultAppend(t, c, journalRecord(t, "checkpoint", "operation", "started"))
				opened = repairFaultRead(t, c, repairFaultJournal)
			}
		}
		got := call.run(t, c)
		if !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) {
			t.Fatal("the repair cleared the fault over an operation that opened after the stop")
		}
		repairFaultWant(t, got, FaultOperationOpen, "")
		if !got.Unfinished || !got.StepsTaken || !got.MayHaveChanged {
			t.Fatal("the last hold did not report the proof and earlier effects")
		}
		if opened == nil || !bytes.Equal(opened, repairFaultRead(t, c, repairFaultJournal)) {
			t.Fatal("the repair changed the open operation")
		}
	})
	for _, tc := range []struct {
		name, point string
		change      func(*testing.T, *Cell)
		reason      FaultRepairReason
	}{
		{"early_operation", "decided", func(t *testing.T, c *Cell) {
			repairFaultAppend(t, c, journalRecord(t, "checkpoint", "operation", "started"))
		}, FaultOperationOpen},
		{"middle_operation", "repaired", func(t *testing.T, c *Cell) {
			repairFaultAppend(t, c, journalRecord(t, "checkpoint", "operation", "started"))
		}, FaultOperationOpen},
		{"late_fence", "stopped", func(t *testing.T, c *Cell) { serviceTransitionFence(t, c, "Valid") }, FaultOperationOpen},
		{"late_write", "stopped", func(t *testing.T, c *Cell) {
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("cannot read the fixture's service record")
			}
			repairFaultJSON(t, c, repairFaultPending, repairedDescriptor(d))
		}, FaultOperationOpen},
		{"late_owner", "stopped", func(t *testing.T, c *Cell) { repairFaultHeld(t, c.cfg.Root, ".owner.lock") }, FaultOperationOpen},
		{"late_damage", "stopped", func(t *testing.T, c *Cell) { repairFaultWrite(t, c, repairFaultJournal, []byte("damaged\n")) }, FaultWriteFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			call, record := repairFaultPrograms(t, false), repairFaultRead(t, c, repairFaultRecord)
			call.options.reached = func(point string) {
				if point == tc.point {
					tc.change(t, c)
				}
			}
			got := call.run(t, c)
			if !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) {
				t.Fatal("the repair cleared the fault over a later change")
			}
			repairFaultWant(t, got, tc.reason, "")
			if tc.name == "early_operation" || tc.name == "middle_operation" {
				steps := tc.name == "middle_operation"
				if !got.Unfinished || got.StepsTaken != steps || got.MayHaveChanged != steps {
					t.Fatal("the refusal misreported the journal proof or earlier effects")
				}
			}
		})
	}
	// The last hold writes what it reads, so a state set in between survives.
	t.Run("late_state", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		call, changed := repairFaultPrograms(t, false), ServiceDescriptor{}
		call.options.reached = func(point string) {
			if point != "stopped" {
				return
			}
			if c.SetServiceDesiredState(t.Context(), "stopped") != nil {
				t.Error("cannot change the desired state")
			}
			changed, _ = c.ServiceDescriptor()
		}
		got := call.run(t, c)
		repairFaultWant(t, got, FaultRepaired, "")
		repairFaultCleared(t, c, changed)
		if got.DesiredState != "stopped" {
			t.Fatal("the result keeps the state of an earlier read")
		}
	})
	t.Run("stale_read", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		first, second := repairFaultPrograms(t, false), repairFaultPrograms(t, false)
		var settled map[string]string
		second.options.reached = func(point string) {
			if point == "observed" {
				repairFaultWant(t, first.run(t, c), FaultRepaired, "")
				settled = repairFaultTree(t, c)
			}
		}
		if got := second.run(t, c); got != (FaultRepair{Reason: FaultNone, DesiredState: "running"}) {
			t.Fatalf("result = %+v", got)
		}
		repairFaultSame(t, settled, repairFaultTree(t, c))
		repairFaultCleared(t, c, d)
	})
	// The record that is read under the lock is another one and has a fault too.
	// It stays, and the result describes it alone.
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Cell)
		want   FaultRepair
	}{
		{"stale_read_new_fault", func(t *testing.T, c *Cell) {
			repairFaultWant(t, repairFaultPrograms(t, false).run(t, c), FaultRepaired, "")
			if c.SetServiceDesiredState(t.Context(), "stopped") != nil {
				t.Error("cannot change the desired state")
			}
			repairFaultSeed(t, c, false, repairFaultFailures(5, repairFaultRevision+1))
		}, FaultRepair{Reason: FaultOperationOpen, DesiredState: "stopped", Failures: true}},
		{"stale_read_new_installation", func(t *testing.T, c *Cell) {
			d, err := c.ServiceDescriptor()
			m, manifestErr := readManifest(t.Context(), c.cfg.Root)
			if err != nil || manifestErr != nil {
				t.Fatal("cannot read the fixture's records")
			}
			d.InstallationID, m.InstallationID = "lc_next", "lc_next"
			repairFaultJSON(t, c, repairFaultRecord, d)
			repairFaultJSON(t, c, "manifest.json", m)
		}, FaultRepair{Reason: FaultOperationOpen, DesiredState: "running", Marked: true}},
		{"stale_read_damaged", func(t *testing.T, c *Cell) {
			repairFaultWrite(t, c, repairFaultRecord, []byte("{"))
		}, FaultRepair{Reason: FaultStateUnreadable, Record: "service"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			call := repairFaultPrograms(t, false)
			var settled map[string]string
			call.options.reached = func(point string) {
				if point == "observed" {
					tc.change(t, c)
					settled = repairFaultTree(t, c)
				}
			}
			got := call.run(t, c)
			repairFaultSame(t, settled, repairFaultTree(t, c))
			if got != tc.want {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	// The same after the programs were stopped: only a clear last read is none.
	// Every newer record differs from the first in state, mark and failures.
	for _, equal := range []bool{false, true} {
		for _, tc := range []struct {
			name             string
			marked, failures bool
			reason           FaultRepairReason
		}{
			{"clear", false, false, FaultNone}, {"marked", true, false, FaultOperationOpen}, {"failures", false, true, FaultOperationOpen},
		} {
			start := "late"
			if equal {
				start = "equal"
			}
			t.Run(start+"_superseded_"+tc.name, func(t *testing.T) {
				c, d := repairFaultCell(t, "running", !tc.marked)
				if equal {
					repairFaultJSON(t, c, repairFaultPending, d)
				}
				repairFaultUnpublished(t, c)
				call, newer := repairFaultPrograms(t, false), map[string][]byte{}
				var last map[string]string
				call.options.reached = func(point string) {
					if point != "stopped" {
						return
					}
					d.DesiredState, d.Faulted, d.Revision, d.RepairRevision = "stopped", tc.marked, d.Revision+2, d.RepairRevision+1
					repairFaultJSON(t, c, repairFaultRecord, d)
					if tc.failures {
						repairFaultJSON(t, c, "service/supervisor.json", repairFaultFailures(5, d.RepairRevision))
					}
					newer[repairFaultRecord] = repairFaultRead(t, c, repairFaultRecord)
					if !equal && tc.failures {
						last = repairFaultTree(t, c)
					}
				}
				got := call.run(t, c)
				if !equal && tc.failures {
					repairFaultSame(t, last, repairFaultTree(t, c))
				}
				if len(newer) != 1 || !bytes.Equal(newer[repairFaultRecord], repairFaultRead(t, c, repairFaultRecord)) {
					t.Fatal("the repair changed a newer service record")
				}
				repairFaultPresent(t, c, repairFaultPending, false)
				if got != (FaultRepair{
					Reason: tc.reason, DesiredState: "stopped", Marked: tc.marked, Failures: tc.failures,
					RecordWriteFinished: equal, StepsTaken: true, MayHaveChanged: true,
				}) {
					t.Fatalf("result = %+v", got)
				}
			})
		}
	}
	t.Run("cancelled_late_superseded_marked", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", false)
		repairFaultUnpublished(t, c)
		call := repairFaultPrograms(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var last map[string]string
		hits := 0
		call.options.reached = func(point string) {
			if point != "stopped" {
				return
			}
			hits++
			d.DesiredState, d.Faulted, d.Revision, d.RepairRevision = "stopped", true, d.Revision+2, d.RepairRevision+1
			repairFaultJSON(t, c, repairFaultRecord, d)
			cancel()
			last = repairFaultTree(t, c)
		}
		got := c.RepairFault(ctx, call.options)
		if hits != 1 || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("the cancelled newer fault was not staged")
		}
		repairFaultWant(t, got, FaultNotStopped, "")
		if got != (FaultRepair{Reason: FaultNotStopped, DesiredState: "stopped", Marked: true,
			StepsTaken: true, MayHaveChanged: true}) {
			t.Fatal("the result differs from the refreshed cancelled receipt")
		}
		repairFaultSame(t, last, repairFaultTree(t, c))
	})
	for _, tc := range []struct {
		name, damaged string
		advance       bool
		reason        FaultRepairReason
	}{
		{"late_clear_bad_transition", repairFaultPending, true, FaultNone},
		{"late_clear_same_repair_bad_transition", repairFaultPending, false, FaultWriteFailed},
		{"late_clear_bad_supervisor", "service/supervisor.json", true, FaultWriteFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			repairFaultJSON(t, c, "service/supervisor.json", repairFaultFailures(5, d.RepairRevision))
			repairFaultUnpublished(t, c)
			call := repairFaultPrograms(t, false)
			var last map[string]string
			hits := 0
			call.options.reached = func(point string) {
				if point != "stopped" {
					return
				}
				hits++
				d.DesiredState, d.Faulted, d.Revision = "stopped", false, d.Revision+1
				if tc.advance {
					d.RepairRevision++
				}
				repairFaultJSON(t, c, repairFaultRecord, d)
				repairFaultJSON(t, c, "service/supervisor.json", repairFaultFailures(0, d.RepairRevision))
				repairFaultWrite(t, c, tc.damaged, []byte("{"))
				last = repairFaultTree(t, c)
			}
			got := call.run(t, c)
			if hits != 1 {
				t.Fatal("the last damaged record was not staged once")
			}
			repairFaultWant(t, got, tc.reason, "")
			if got != (FaultRepair{Reason: tc.reason, DesiredState: "stopped", StepsTaken: true, MayHaveChanged: true}) {
				t.Fatal("the damaged record refusal kept stale evidence")
			}
			repairFaultSame(t, last, repairFaultTree(t, c))
		})
	}
	// A changed record with a fault is answered before the records that are read
	// after it, so none of them can turn the answer into a failed write. The same
	// damage behind the record that was decided on is one.
	for _, tc := range []struct {
		name, record string
		failures     bool
	}{
		{"supervisor", "service/supervisor.json", false}, {"transition", repairFaultPending, false}, {"transition_failures", repairFaultPending, true},
		{"manifest", "manifest.json", false}, {"manifest_failures", "manifest.json", true}, {"journal", repairFaultJournal, false},
		{"run", "run/worker.json", false}, {"boot", "service/boot.json", false},
	} {
		for _, changed := range []bool{true, false} {
			t.Run(fmt.Sprintf("late_unreadable_%s_changed_%t", tc.name, changed), func(t *testing.T) {
				c, d := repairFaultCell(t, "running", !tc.failures)
				repairFaultUnpublished(t, c)
				want := FaultRepair{Reason: FaultWriteFailed, DesiredState: "running", Marked: !tc.failures, Failures: tc.failures, StepsTaken: true, MayHaveChanged: true}
				if changed {
					want.Reason, want.DesiredState = FaultOperationOpen, "stopped"
				}
				call, last := repairFaultPrograms(t, false), map[string]string{}
				call.options.reached = func(point string) {
					if point != "stopped" {
						return
					}
					if changed {
						d.DesiredState, d.Revision, d.RepairRevision = "stopped", d.Revision+2, d.RepairRevision+1
						repairFaultJSON(t, c, repairFaultRecord, d)
						if tc.failures {
							repairFaultJSON(t, c, "service/supervisor.json", repairFaultFailures(5, d.RepairRevision))
						}
					}
					repairFaultWrite(t, c, tc.record, []byte("{\n")) // no torn journal tail
					last = repairFaultTree(t, c)
				}
				got := call.run(t, c)
				repairFaultSame(t, last, repairFaultTree(t, c))
				if got != want {
					t.Fatalf("result = %+v", got)
				}
			})
		}
	}
	// A host lock that was replaced proves nothing about a host any more. What the
	// last read shows is still reported, and a fault in it is not cleared.
	for _, tc := range []struct {
		name   string
		clear  bool
		reason FaultRepairReason
	}{{"faulted", false, FaultOperationOpen}, {"clear", true, FaultNone}} {
		t.Run("late_host_lock_"+tc.name, func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			repairFaultUnpublished(t, c)
			call, last := repairFaultPrograms(t, false), map[string]string{}
			call.options.reached = func(point string) {
				if point != "stopped" {
					return
				}
				repairFaultRemove(t, c, ".service-host.lock")
				repairFaultWrite(t, c, ".service-host.lock", nil)
				d.DesiredState, d.Revision, d.Faulted = "stopped", d.Revision+1, !tc.clear
				repairFaultJSON(t, c, repairFaultRecord, d)
				last = repairFaultTree(t, c)
			}
			got := call.run(t, c)
			repairFaultSame(t, last, repairFaultTree(t, c))
			if got != (FaultRepair{Reason: tc.reason, DesiredState: "stopped", Marked: !tc.clear, StepsTaken: true, MayHaveChanged: true}) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	// The clearing write can fail on either side of the published record, and the
	// result shows what stands. A cancelled command says not_stopped for both.
	for _, published := range []bool{false, true} {
		for _, cancelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("late_failed_write_published_%t_cancelled_%t", published, cancelled), func(t *testing.T) {
				c, d := repairFaultCell(t, "running", true)
				call, record, original := repairFaultPrograms(t, false), repairFaultRead(t, c, repairFaultRecord), syncFile
				t.Cleanup(func() { syncFile = original })
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				call.options.reached = func(point string) {
					if point != "stopped" {
						return
					}
					if cancelled {
						cancel()
					}
					if !published {
						syncFile = func(*os.File) error { return syscall.ENOSPC }
					}
				}
				c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) {
					if stage == "descriptor" { // the retirement then finds no file
						repairFaultRemove(t, c, repairFaultPending)
					}
				}
				got := c.RepairFault(ctx, call.options)
				syncFile, c.observeServiceDescriptor = original, nil
				want := FaultRepair{Reason: FaultWriteFailed, DesiredState: "running", Marked: !published, StepsTaken: true, MayHaveChanged: true}
				if cancelled {
					want.Reason = FaultNotStopped
				}
				if got != want {
					t.Fatalf("result = %+v", got)
				}
				if published {
					repairFaultCleared(t, c, d)
					repairFaultWant(t, call.run(t, c), FaultNone, "")
					return
				}
				if !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) {
					t.Fatal("a failed write changed the service record")
				}
				call.options.reached = nil
				repairFaultWant(t, call.run(t, c), FaultRepaired, "")
				repairFaultCleared(t, c, d)
			})
		}
	}
	// Cancelled right after a finished record write was retired: that one change
	// stays reported, and with no fault the answer was complete already.
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancelled_retired_marked_%t", marked), func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			d := repairFaultSeed(t, c, marked, nil)
			repairFaultJSON(t, c, repairFaultPending, d)
			call, before := repairFaultPrograms(t, true), repairFaultTree(t, c)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			call.options.reached = func(point string) {
				if point == "retired" {
					cancel()
				}
				if point == "decided" {
					t.Error("a cancelled repair went on after the retirement")
				}
			}
			got := c.RepairFault(ctx, call.options)
			want := FaultRepair{Reason: FaultNotStopped, DesiredState: "running", Marked: marked, RecordWriteFinished: true, MayHaveChanged: true}
			if !marked {
				want.Reason = FaultNone
			}
			if got != want || ctx.Err() == nil || call.asked != 0 {
				t.Fatalf("result = %+v", got)
			}
			// Only the retired copy and its directory's time differ.
			repairFaultPresent(t, c, repairFaultPending, false)
			after := repairFaultTree(t, c)
			for _, name := range []string{repairFaultPending, "service"} {
				delete(before, name)
				delete(after, name)
			}
			repairFaultSame(t, before, after)
			call.options.reached = nil
			if !marked {
				repairFaultWant(t, call.run(t, c), FaultNone, "")
				return
			}
			repairFaultWant(t, call.run(t, c), FaultRepaired, "")
			repairFaultCleared(t, c, d)
		})
	}
	// Cancelled after the stop: nothing cuts the last hold, so it completes or
	// finds what it would have found.
	t.Run("cancelled_late", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		call := repairFaultPrograms(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call.options.reached = func(point string) {
			if point == "stopped" {
				cancel()
			}
		}
		if got := c.RepairFault(ctx, call.options); got != (FaultRepair{Reason: FaultRepaired, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true}) {
			t.Fatalf("result = %+v", got)
		}
		repairFaultCleared(t, c, d)
	})
	t.Run("cancelled_late_operation", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		repairFaultUnpublished(t, c)
		call, last := repairFaultPrograms(t, false), map[string]string{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call.options.reached = func(point string) {
			if point == "stopped" {
				cancel()
				repairFaultAppend(t, c, journalRecord(t, "checkpoint", "operation", "started"))
				last = repairFaultTree(t, c)
			}
		}
		got := c.RepairFault(ctx, call.options)
		repairFaultSame(t, last, repairFaultTree(t, c))
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("the late operation did not cancel the repair")
		}
		if got != (FaultRepair{Reason: FaultOperationOpen, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true, Unfinished: true}) {
			t.Fatalf("result = %+v", got)
		}
	})
	t.Run("late_damaged_record", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		repairFaultUnpublished(t, c)
		call := repairFaultPrograms(t, false)
		call.options.reached = func(point string) {
			if point == "stopped" {
				repairFaultWrite(t, c, repairFaultRecord, []byte("{"))
			}
		}
		if got := call.run(t, c); got != (FaultRepair{Reason: FaultWriteFailed, StepsTaken: true, MayHaveChanged: true}) {
			t.Fatalf("result = %+v", got)
		}
	})
	// The last hold checks the counters again, whatever the decision allowed. An
	// open operation comes before them; a cut write and a live program after.
	var child ProcessRecord
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Cell)
		reason FaultRepairReason
	}{
		{"alone", nil, FaultWriteFailed},
		{"write", func(t *testing.T, c *Cell) {
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("cannot read the fixture's service record")
			}
			repairFaultJSON(t, c, repairFaultPending, repairedDescriptor(d))
		}, FaultWriteFailed},
		{"live", func(t *testing.T, c *Cell) {
			child = signalSafetyChild(t)
			child.Root, child.Component = c.cfg.Root, "server"
			repairFaultJSON(t, c, "run/server.json", child)
		}, FaultWriteFailed},
		{"operation", func(t *testing.T, c *Cell) {
			repairFaultAppend(t, c, journalRecord(t, "checkpoint", "operation", "started"))
		}, FaultOperationOpen},
	} {
		t.Run("late_exhausted_revision_"+tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			repairFaultUnpublished(t, c)
			call, last := repairFaultPrograms(t, false), map[string]string{}
			call.options.reached = func(point string) {
				if point != "stopped" {
					return
				}
				repairFaultCounters(t, c, ^uint64(0), repairFaultRevision)
				if tc.change != nil {
					tc.change(t, c)
				}
				last = repairFaultTree(t, c)
			}
			got := call.run(t, c)
			if tc.name == "live" {
				requireSafetyChildAlive(t, child)
			}
			repairFaultSame(t, last, repairFaultTree(t, c))
			if got != (FaultRepair{Reason: tc.reason, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true, Unfinished: tc.name == "operation"}) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	// A repair revision that changed after the decision belongs to another
	// repair, so the whole command meets an exhausted one as a newer fault. The
	// last hold alone, given such a record as decided, refuses to write it.
	t.Run("late_exhausted_repair_revision_changed", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		repairFaultUnpublished(t, c)
		call, last := repairFaultPrograms(t, false), map[string]string{}
		call.options.reached = func(point string) {
			if point == "stopped" {
				repairFaultCounters(t, c, 9, ^uint64(0))
				last = repairFaultTree(t, c)
			}
		}
		got := call.run(t, c)
		repairFaultSame(t, last, repairFaultTree(t, c))
		repairFaultWant(t, got, FaultOperationOpen, "")
	})
	for _, counter := range repairFaultExhausted {
		t.Run("last_hold_exhausted_"+counter.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			repairFaultCounters(t, c, counter.revision, counter.repair)
			repairFaultUnpublished(t, c)
			host, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, ".service-host.lock")
			if err != nil {
				t.Fatal("cannot hold the fixture's host lock")
			}
			defer func() { _ = host.Close() }()
			decided, unreadable := c.readFaultRecords()
			if unreadable != "" {
				t.Fatal("cannot read the fixture's records")
			}
			before := repairFaultTree(t, c)
			last, result := c.clearServiceFault(host, decided)
			repairFaultSame(t, before, repairFaultTree(t, c))
			if result.reason != FaultWriteFailed || result.record != "" || result.unfinished || !reflect.DeepEqual(last, decided) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

// The journal keeps every acknowledged record. Only a last record that was
// never acknowledged goes, and the result says so.
func TestRepairFaultJournal(t *testing.T) {
	tail := []byte(`{"operation":"stop","step":"st`)
	type entryKind struct{ operation, step, state string }
	stopSuffix := []entryKind{
		{"stop", "operation", "started"},
		{"stop", "stop", "started"},
		{"stop", "stop", "done"},
		{"stop", "operation", "done"},
	}
	assertSuffix := func(t *testing.T, c *Cell, kept []byte, want []entryKind) {
		t.Helper()
		after := repairFaultRead(t, c, repairFaultJournal)
		if !bytes.HasPrefix(after, kept) {
			t.Fatal("repair changed the acknowledged journal prefix")
		}
		suffix := after[len(kept):]
		if len(suffix) == 0 && len(want) == 0 {
			return
		}
		if !bytes.HasSuffix(suffix, []byte("\n")) {
			t.Fatal("repair journal suffix is missing a complete entry")
		}
		lines := bytes.Split(bytes.TrimSuffix(suffix, []byte("\n")), []byte("\n"))
		if len(lines) != len(want) {
			t.Fatal("repair appended the wrong number of journal entries")
		}
		for i, line := range lines {
			var entry journalEntry
			if json.Unmarshal(line, &entry) != nil ||
				(entryKind{entry.Operation, entry.Step, entry.State}) != want[i] {
				t.Fatalf("repair appended an unexpected journal entry at position %d", i+1)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		pending []string // operation, step, state triples after the closed ones
		tail    []byte
	}{
		{name: "closed"},
		{name: "torn_tail", tail: tail},
		{name: "open_start", pending: []string{"start", "operation", "started", "start", "ports", "started"}},
		{name: "open_start_torn", pending: []string{"start", "operation", "started"}, tail: tail},
		{name: "open_stop", pending: []string{"stop", "operation", "started", "stop", "stop", "started"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := repairFaultCell(t, "stopped", true)
			for i := 0; i < len(tc.pending); i += 3 {
				repairFaultAppend(t, c, journalRecord(t, tc.pending[i], tc.pending[i+1], tc.pending[i+2]))
			}
			kept := repairFaultRead(t, c, repairFaultJournal)
			repairFaultAppend(t, c, tc.tail)
			got := repairFaultPrograms(t, false).run(t, c)
			repairFaultWant(t, got, FaultRepaired, "")
			if got.JournalTailDiscarded != (tc.tail != nil) {
				t.Fatalf("journal tail discarded = %t", got.JournalTailDiscarded)
			}
			after := repairFaultRead(t, c, repairFaultJournal)
			if !bytes.HasPrefix(after, kept) || len(after) == len(kept) {
				t.Fatal("the journal before the repair is not a prefix of the journal after it")
			}
			if progress, err := c.readJournal(t.Context()); err != nil || progress.pending != nil || progress.tornTail {
				t.Fatal("the repair left an operation open")
			}
			repairFaultCleared(t, c, d)
		})
	}
	for _, tc := range []struct {
		name, operation string
		want            []entryKind
	}{
		{"bare_tail_boot_settled", "", stopSuffix},
		{"start_boot_settled", "start", append([]entryKind{
			{"start", "revert_stop", "started"},
			{"start", "revert_stop", "done"},
			{"start", "operation", "done"},
		}, stopSuffix...)},
		{"stop_boot_settled", "stop", append([]entryKind{
			{"stop", "revert_stop", "started"},
			{"stop", "revert_stop", "done"},
			{"stop", "operation", "done"},
		}, stopSuffix...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := repairFaultCell(t, "stopped", true)
			call := repairFaultPrograms(t, false)
			var kept []byte
			hits := 0
			call.options.reached = func(point string) {
				if point != "boot_settled" {
					return
				}
				hits++
				progress, err := c.readJournal(t.Context())
				if err != nil || progress.pending != nil || progress.tornTail {
					t.Fatal("the fixture did not enter with a clean journal")
				}
				if tc.operation != "" {
					repairFaultAppend(t, c, journalRecord(t, tc.operation, "operation", "started"))
				}
				kept = repairFaultRead(t, c, repairFaultJournal)
				if tc.operation == "" {
					repairFaultAppend(t, c, tail)
				}
			}
			got := call.run(t, c)
			repairFaultWant(t, got, FaultRepaired, "")
			if hits != 1 || got.JournalTailDiscarded != (tc.operation == "") || call.asked != 0 {
				t.Fatal("the repair misreported the newly arrived journal work")
			}
			assertSuffix(t, c, kept, tc.want)
			progress, err := c.readJournal(t.Context())
			if err != nil || progress.pending != nil || progress.tornTail {
				t.Fatal("the later journal work did not settle")
			}
			for _, name := range []string{"run/postgres.json", "run/server.json", "run/worker.json", "pg/postmaster.pid"} {
				repairFaultPresent(t, c, name, false)
			}
			repairFaultCleared(t, c, d)
		})
	}
	t.Run("truncate_sync_failure", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		kept := repairFaultRead(t, c, repairFaultJournal)
		repairFaultAppend(t, c, tail)
		call := repairFaultPrograms(t, false)
		original := syncFile
		defer func() { syncFile = original }()
		syncs := 0
		syncFile = func(f *os.File) error {
			if f.Name() != c.path(repairFaultJournal) {
				return original(f)
			}
			syncs++
			if !bytes.Equal(repairFaultRead(t, c, repairFaultJournal), kept) {
				t.Error("the journal truncate had not happened before the sync")
			}
			return syscall.ENOSPC
		}
		got := call.run(t, c)
		syncFile = original
		if !got.JournalTailDiscarded || syncs != 1 {
			t.Fatal("the failed sync lost attribution for a successful truncate")
		}
		repairFaultWant(t, got, FaultWriteFailed, "")
		assertSuffix(t, c, kept, nil)
		if faulted, err := c.ServiceFaulted(); err != nil || !faulted {
			t.Fatal("the truncate sync failure lost the fault")
		}
		again := call.run(t, c)
		repairFaultWant(t, again, FaultRepaired, "")
		if again.JournalTailDiscarded {
			t.Fatal("the rerun misreported truncation or changed the acknowledged prefix")
		}
		assertSuffix(t, c, kept, stopSuffix)
		if progress, err := c.readJournal(t.Context()); err != nil || progress.pending != nil || progress.tornTail {
			t.Fatal("repair retry did not leave a settled journal")
		}
		repairFaultCleared(t, c, d)
	})
	// Each file sync fails once in turn, a journal append after half a record
	// as on a full disk. The fault stays until the record is published, and
	// one more run finishes.
	t.Run("full_disk", func(t *testing.T) {
		original := syncFile
		t.Cleanup(func() { syncFile = original })
		failures := map[FaultRepairReason]int{}
		for cut := 1; ; cut++ {
			c, d := repairFaultCell(t, "running", true)
			kept, call, syncs := repairFaultRead(t, c, repairFaultJournal), repairFaultPrograms(t, false), 0
			syncFile = func(f *os.File) error {
				if syncs++; syncs != cut {
					return original(f)
				}
				if f.Name() == c.path("journal", "operations.jsonl") {
					if info, err := f.Stat(); err != nil || f.Truncate(info.Size()-9) != nil {
						t.Error("cannot shorten the synthetic append")
					}
				}
				return syscall.ENOSPC
			}
			first := call.run(t, c)
			syncFile = original
			if syncs < cut {
				repairFaultWant(t, first, FaultRepaired, "")
				if cut < 8 || failures[FaultWriteFailed] != cut-1 {
					t.Fatalf("%d of %d failed syncs were reported as a failed write", failures[FaultWriteFailed], cut-1)
				}
				return
			}
			failures[first.Reason]++
			if faulted, err := c.ServiceFaulted(); err != nil || !faulted {
				t.Fatalf("sync %d: the fault went without its record", cut)
			}
			torn := !bytes.HasSuffix(repairFaultRead(t, c, repairFaultJournal), []byte("\n"))
			again := call.run(t, c)
			repairFaultWant(t, again, FaultRepaired, "")
			if again.JournalTailDiscarded != torn {
				t.Fatalf("sync %d: the rerun misreports the discarded tail", cut)
			}
			if !bytes.HasPrefix(repairFaultRead(t, c, repairFaultJournal), kept) {
				t.Fatalf("sync %d: an acknowledged record is gone", cut)
			}
			repairFaultCleared(t, c, d)
		}
	})
}

// The fault is cleared only over three programs that are proven stopped, and
// only a program this cell recorded is ever signalled.
func TestRepairFaultStopped(t *testing.T) {
	t.Run("late_live", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		child := signalSafetyChild(t)
		call, record := repairFaultPrograms(t, true), repairFaultRead(t, c, repairFaultRecord)
		call.options.reached = func(point string) {
			if point == "stopped" {
				late := child
				late.Root, late.Component = c.cfg.Root, "server"
				repairFaultJSON(t, c, "run/server.json", late)
			}
		}
		got := call.run(t, c)
		if !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) {
			t.Fatal("the repair cleared the fault over a live program")
		}
		repairFaultWant(t, got, FaultNotStopped, "")
		requireSafetyChildAlive(t, child)
	})
	for _, component := range []string{"server", "worker"} {
		t.Run("live_"+component, func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			child := signalSafetyChild(t)
			record := child
			record.Root, record.Component = c.cfg.Root, component
			repairFaultJSON(t, c, "run/"+component+".json", record)
			call := repairFaultPrograms(t, true)
			repairFaultWant(t, call.run(t, c), FaultRepaired, "")
			if _, alive, err := processIdentity(child.PID); err != nil || alive || call.asked != 1 {
				t.Fatal("the recorded program was not stopped with verified programs")
			}
			repairFaultCleared(t, c, d)
		})
	}
	// A start that was cut after the postmaster came up and before its record.
	for _, available := range []bool{true, false} {
		t.Run(fmt.Sprintf("interrupted_postgres_verified_%t", available), func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			child := signalSafetyChild(t)
			started, err := processStartedAt(child.PID)
			if err != nil {
				t.Fatal("cannot observe the synthetic postmaster")
			}
			repairFaultPostmaster(t, c, child.PID, started.Unix())
			for _, record := range [][]string{{"operation", "started"}, {"ports", "started"}, {"ports", "done"}, {"postgres", "started"}} {
				repairFaultAppend(t, c, journalRecord(t, "start", record[0], record[1]))
			}
			before, call := repairFaultTree(t, c), repairFaultPrograms(t, available)
			got := call.run(t, c)
			if !available {
				repairFaultSame(t, before, repairFaultTree(t, c))
				repairFaultWant(t, got, FaultBinariesUnavailable, "")
				requireSafetyChildAlive(t, child)
				return
			}
			repairFaultWant(t, got, FaultRepaired, "")
			if _, alive, err := processIdentity(child.PID); err != nil || alive {
				t.Fatal("the recovered postmaster was not stopped")
			}
			repairFaultPresent(t, c, "pg/called", true)
			repairFaultPresent(t, c, "run/postgres.json", true)
			repairFaultCleared(t, c, d)
		})
	}
	// Cancelled while the ordinary stop runs, before or after its last program
	// ended. The stop is cut either way, so the fault stays and the next run ends it.
	for _, stopped := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancelled_stopping_all_stopped_%t", stopped), func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			child := signalSafetyChild(t)
			started, err := processStartedAt(child.PID)
			if err != nil {
				t.Fatal("cannot observe the synthetic postmaster")
			}
			repairFaultPostmaster(t, c, child.PID, started.Unix())
			postgres := child
			postgres.Root, postgres.Component = c.cfg.Root, "postgres"
			repairFaultJSON(t, c, "run/postgres.json", postgres)
			kept, record := repairFaultRead(t, c, repairFaultJournal), repairFaultRead(t, c, repairFaultRecord)
			call := repairFaultPrograms(t, true)
			// It stops itself, for its PATH has no program to wait with, and only the
			// cancellation ends it.
			const wait = "kill -STOP $$\n: > \"$3/resumed\"\nexit 1\n"
			call.after = wait
			if !stopped {
				call.before = ": > \"$3/called\"\n" + wait // it signals nothing
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			waited := make(chan bool, 1)
			go func() {
				defer cancel()
				for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
					_, called := os.Lstat(c.path("pg", "called"))
					if _, alive, err := processIdentity(child.PID); called == nil && err == nil && alive == !stopped {
						waited <- true
						return
					}
				}
				waited <- false
			}()
			got := c.RepairFault(ctx, call.options)
			if !<-waited {
				t.Fatal("the stop was not cancelled at its point")
			}
			repairFaultPresent(t, c, "pg/resumed", false)
			if got != (FaultRepair{Reason: FaultNotStopped, DesiredState: "running", Marked: true, StepsTaken: true, MayHaveChanged: true}) {
				t.Fatalf("result = %+v", got)
			}
			if _, alive, err := processIdentity(child.PID); err != nil || alive == stopped {
				t.Fatal("the synthetic postmaster's state after the cancelled stop differs")
			}
			if stopped == (c.proveStopped(t.Context()) != nil) {
				t.Fatal("the proof of stopped programs differs")
			}
			if !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) || !bytes.HasPrefix(repairFaultRead(t, c, repairFaultJournal), kept) {
				t.Fatal("the cancelled stop changed the service record or an acknowledged journal record")
			}
			if progress, err := c.readJournal(t.Context()); err != nil || progress.pending == nil || progress.pending.Operation != "stop" {
				t.Fatal("the cancelled stop is not the open operation")
			}
			again := repairFaultPrograms(t, true)
			repairFaultWant(t, again.run(t, c), FaultRepaired, "")
			if _, alive, err := processIdentity(child.PID); err != nil || alive {
				t.Fatal("the next run left the synthetic postmaster")
			}
			repairFaultCleared(t, c, d)
		})
	}
	// Foreign processes behind this boot's records: refused, never signalled.
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *Cell, ProcessRecord)
	}{
		{"reused_pid", func(t *testing.T, c *Cell, child ProcessRecord) {
			boot, err := serviceBootID()
			if err != nil {
				t.Fatal("cannot read the boot identity")
			}
			repairFaultJSON(t, c, "run/server.json", ProcessRecord{PID: child.PID, StartTime: boot + ":7", Root: c.cfg.Root, Component: "server"})
		}},
		{"stale_postmaster", func(t *testing.T, c *Cell, child ProcessRecord) { repairFaultPostmaster(t, c, child.PID, 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := repairFaultCell(t, "running", true)
			child := signalSafetyChild(t)
			tc.prepare(t, c, child)
			call, record := repairFaultPrograms(t, true), repairFaultRead(t, c, repairFaultRecord)
			repairFaultWant(t, call.run(t, c), FaultNotStopped, "")
			requireSafetyChildAlive(t, child)
			repairFaultPresent(t, c, "pg/called", false)
			if call.asked != 0 || !bytes.Equal(record, repairFaultRead(t, c, repairFaultRecord)) {
				t.Fatal("a foreign process was treated as the cell's program")
			}
		})
	}
	t.Run("exited", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		child := signalSafetyChild(t)
		process, err := os.FindProcess(child.PID)
		if err != nil || process.Kill() != nil {
			t.Fatal("cannot end the synthetic program")
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, alive, err := processIdentity(child.PID); err == nil && !alive {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the synthetic program did not end")
			}
		}
		child.Root, child.Component = c.cfg.Root, "worker"
		repairFaultJSON(t, c, "run/worker.json", child)
		got := repairFaultPrograms(t, false).run(t, c)
		repairFaultWant(t, got, FaultRepaired, "")
		if got.StaleBootRecordsRemoved {
			t.Fatal("this boot's record was reported as an earlier boot's")
		}
		repairFaultCleared(t, c, d)
	})
}

// An earlier boot's records are removed after all of them are validated, and
// their PIDs are never signalled.
func TestRepairFaultBoot(t *testing.T) {
	seed := func(t *testing.T, c *Cell, pid int) {
		repairFaultJSON(t, c, "service/boot.json", serviceBootRecord{"lc_test", "linux:old-boot"})
		for _, component := range []string{"postgres", "server", "worker"} {
			repairFaultJSON(t, c, "run/"+component+".json", ProcessRecord{PID: pid, StartTime: "linux:old-boot:7", Root: c.cfg.Root, Component: component})
		}
		repairFaultPostmaster(t, c, pid, 1)
	}
	names := []string{"run/postgres.json", "run/server.json", "run/worker.json", "pg/postmaster.pid"}
	t.Run("reused_pid", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		child := signalSafetyChild(t)
		seed(t, c, child.PID)
		call := repairFaultPrograms(t, true)
		got := call.run(t, c)
		repairFaultWant(t, got, FaultRepaired, "")
		requireSafetyChildAlive(t, child)
		if !got.StaleBootRecordsRemoved || call.asked != 0 {
			t.Fatal("the earlier boot's records were not reported as removed")
		}
		for _, name := range names {
			repairFaultPresent(t, c, name, false)
		}
		repairFaultPresent(t, c, "pg/called", false)
		var record serviceBootRecord
		if boot, err := serviceBootID(); err != nil || readJSON(t.Context(), c.path("service", "boot.json"), &record) != nil || record.BootID != boot {
			t.Fatal("the current boot was not recorded")
		}
		repairFaultCleared(t, c, d)
	})
	t.Run("mixed_boot", func(t *testing.T) {
		c, _ := repairFaultCell(t, "running", true)
		child := signalSafetyChild(t)
		seed(t, c, child.PID)
		boot, err := serviceBootID()
		if err != nil {
			t.Fatal("cannot read the boot identity")
		}
		repairFaultJSON(t, c, "run/server.json", ProcessRecord{PID: child.PID, StartTime: boot + ":7", Root: c.cfg.Root, Component: "server"})
		before := repairFaultTree(t, c)
		got := repairFaultPrograms(t, true).run(t, c)
		repairFaultWant(t, got, FaultNotStopped, "")
		repairFaultSame(t, before, repairFaultTree(t, c))
		requireSafetyChildAlive(t, child)
		if got.StaleBootRecordsRemoved {
			t.Fatal("a refused reconciliation reported removed records")
		}
	})
	t.Run("no_boot_record", func(t *testing.T) {
		c, d := repairFaultCell(t, "running", true)
		repairFaultPresent(t, c, "service/boot.json", false)
		got := repairFaultPrograms(t, true).run(t, c)
		repairFaultWant(t, got, FaultRepaired, "")
		repairFaultPresent(t, c, "service/boot.json", true)
		if got.StaleBootRecordsRemoved {
			t.Fatal("a first boot record was reported as removed records")
		}
		repairFaultCleared(t, c, d)
	})
}
