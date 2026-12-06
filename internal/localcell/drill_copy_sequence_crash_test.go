//go:build linux || windows

package localcell

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"testing"
	"time"
)

type drillSequenceCut struct {
	stage, published, pending string
	written                   int
	partial                   bool
}

var drillSequenceCuts = map[string]drillSequenceCut{
	"reserved_partial": {"partial", "reserved", "", 0, true},
	"reserved_synced":  {"synced", "reserved", "", 1, false},
	"copied":           {"copied", "copied", "", -1, false},
	"verified":         {"verified", "verified", "", -1, false},
	"copied_pending":   {"copied_pending", "reserved", "copied", -1, false},
	"verified_pending": {"verified_pending", "copied", "verified", -1, false},
}

func drillSequenceRecord(t *testing.T, r *drillReserveRun, state string) string {
	t.Helper()
	w := r.witness
	expect := drillRecord{Format: drillFormat, DrillID: drillSequenceID, OperationID: r.operation, State: state,
		Binding: drillBinding{InstallationID: w.InstallationID, CheckpointID: r.id, InventorySHA256: w.InventorySHA256,
			LayoutVersion: w.LayoutVersion, PrincipalLayoutVersion: w.PrincipalLayoutVersion, SchemaVersion: w.SchemaVersion, PostgresMajor: w.PostgresMajor}}
	data, err := json.Marshal(expect)
	drillAssert(t, err == nil, "copy durable record expectation did not encode")
	return string(data)
}

func drillSequenceDurable(t *testing.T, r *drillReserveRun, root *os.Root, before map[string]retainedEntry, published, pending string, written int, partial bool) {
	t.Helper()
	after := drillSequenceTree(t, root)
	take := func(name string) retainedEntry {
		key := path.Join(drillSequenceID, name)
		entry, ok := after[key]
		drillAssert(t, ok, "copy durable state omitted an expected name")
		delete(after, key)
		return entry
	}
	drillAssert(t, take(".").mode.IsDir(), "copy durable drill has the wrong type")
	drillAssert(t, take(drillReserveClone).mode.IsDir(), "copy durable clone has the wrong type")
	allowance := take(drillReserveAllowance)
	drillAssert(t, allowance.mode.IsRegular(), "copy durable allowance has the wrong type")
	drillAssert(t, allowance.size == int64(r.allowance), "copy durable allowance has the wrong size")
	drillAssert(t, allowance.data == strings.Repeat("\x00", int(r.allowance)), "copy durable allowance bytes changed")
	checkRecord := func(name, state string) {
		entry := take(name)
		drillAssert(t, entry.mode.IsRegular(), "copy durable record has the wrong type")
		drillAssert(t, entry.data == drillSequenceRecord(t, r, state), "copy durable record was not the expected whole record")
	}
	checkRecord(drillRootRecordName, published)
	if pending != "" {
		checkRecord(drillReservePending, pending)
	}
	files := 0
	for _, item := range r.inventory.Entries {
		slot := take(path.Join(drillReserveClone, item.Path))
		if item.Type == "dir" {
			drillAssert(t, slot.mode.IsDir(), "copy durable clone directory has the wrong type")
			continue
		}
		drillAssert(t, slot.mode.IsRegular(), "copy durable slot has the wrong type")
		drillAssert(t, slot.size == *item.Size, "copy durable slot has the wrong size")
		kept := before[path.Join(r.id, item.Path)].data
		want := strings.Repeat("\x00", len(kept))
		switch {
		case written < 0 || files < written:
			want = kept
		case partial && files == 0:
			drillAssert(t, len(kept) > 1 && kept[0] != 0, "copy interruption fixture lacks distinguishable bytes")
			want = kept[:1] + want[1:]
		}
		drillAssert(t, slot.data == want, "copy durable slot differs from the expected byte range")
		files++
	}
	drillAssert(t, maps.Equal(before, after), "copy durable state changed the kept tree or added an unexpected name")
}

func TestDrillCopySequenceChild(t *testing.T) {
	dir := os.Getenv("WITSELF_DRILL_COPY_CELL")
	if dir == "" {
		return
	}
	args := strings.Fields(os.Getenv("WITSELF_DRILL_COPY_CUT"))
	drillAssert(t, len(args) == 2, "copy child received an incomplete fixture")
	cut, ok := drillSequenceCuts[args[1]]
	drillAssert(t, ok, "copy child received an unknown cut")
	c, err := New(Config{Root: dir})
	drillAssert(t, err == nil, "copy child could not open its fixture")
	lock, err := c.own(t.Context(), false)
	drillAssert(t, err == nil, "copy child could not own its fixture")
	t.Cleanup(func() { _ = lock.Close() })
	drillReserveNewID = func() (string, error) { return drillSequenceID, nil }
	var allocated uint64
	drillCopySeam(t, &drillReserveAllocate, func(f *os.File, offset, length uint64) error {
		allocated += length
		drillAssert(t, allocated <= 1<<20, "copy child allocation crossed its fence")
		return drillPlatformAllocate(f, offset, length)
	})
	interrupt := func() {
		fmt.Println("drill-cut")
		drillReserveKill()
		t.Fatal("copy child did not stop at the interruption")
	}
	stages := drillRootStages(c, func(stage string, count int) {
		switch {
		case stage == "copy_copied" && cut.stage == "copied",
			stage == "copy_record_staged" && count == 1 && cut.stage == "copied_pending",
			stage == "copy_record_staged" && count == 2 && cut.stage == "verified_pending":
			interrupt()
		}
	})
	switch cut.stage {
	case "partial":
		drillCopySeam(t, &drillCopyWriteAt, func(f *os.File, data []byte, off int64) (int, error) {
			drillAssert(t, len(data) > 1 && off == 0, "copy child did not reach the first partial write")
			n, err := f.WriteAt(data[:1], off)
			drillAssert(t, n == 1 && err == nil, "copy child could not write its partial slot")
			interrupt()
			return n, err
		})
	case "synced":
		sync := drillCopyWriterSync
		drillCopySeam(t, &drillCopyWriterSync, func(f *os.File) error {
			err := sync(f)
			drillAssert(t, err == nil, "copy child could not sync its slot")
			interrupt()
			return err
		})
	case "verified":
		sync := drillRootSync
		drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
			err := sync(root)
			if stages["copy_record_renamed"] == 2 {
				drillAssert(t, err == nil, "copy child could not sync its verified publication")
				interrupt()
			}
			return err
		})
	case "copied", "copied_pending", "verified_pending":
	default:
		t.Fatal("copy child cut has no interruption site")
	}
	_, result, _ := c.reserveAndCopyDrillLocked(t.Context(), lock, args[0], "op_reserve", 200<<10)
	drillAssert(t, result == "", "copy child crossed its interruption with a result")
	t.Fatal("copy child missed its interruption")
}

func drillSequenceInterrupt(t *testing.T, r *drillReserveRun, name string) {
	t.Helper()
	bound := 8 * r.c.cfg.Timeout
	if deadline, ok := t.Deadline(); ok {
		bound = min(bound, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	cover := t.TempDir()
	args := []string{"-test.run=^TestDrillCopySequenceChild$", "-test.count=1"}
	if testing.CoverMode() != "" {
		args = append(args, "-test.gocoverdir="+cover)
	}
	child := exec.CommandContext(ctx, os.Args[0], args...)
	child.Env = []string{"GOCOVERDIR=" + cover, "WITSELF_DRILL_COPY_CELL=" + r.c.cfg.Root, "WITSELF_DRILL_COPY_CUT=" + r.id + " " + name}
	if runtime.GOOS == "windows" {
		for _, key := range []string{"SystemRoot", "TEMP", "TMP"} {
			child.Env = append(child.Env, key+"="+os.Getenv(key))
		}
	}
	out, err := child.Output()
	drillAssert(t, ctx.Err() == nil, "copy child outlived its watchdog")
	drillAssert(t, drillReserveKilled(err), "copy child did not exit at its interruption")
	drillAssert(t, strings.TrimSpace(string(out)) == "drill-cut", "copy child did not mark only the interruption")
}

func TestDrillCopyCrash(t *testing.T) {
	for _, name := range []string{"reserved_partial", "reserved_synced", "copied", "verified", "copied_pending", "verified_pending"} {
		t.Run(name, func(t *testing.T) {
			cut, ok := drillSequenceCuts[name]
			drillAssert(t, ok, "copy crash row has no expected cut")
			for _, op := range []struct{ name, id string }{{"repeat", "op_reserve"}, {"new", "op_fresh"}} {
				t.Run(op.name, func(t *testing.T) {
					r, root := drillSequenceStart(t)
					before := drillSequenceTree(t, root)
					drillAssert(t, r.lock.Close() == nil, "copy crash parent could not release ownership")
					drillSequenceInterrupt(t, r, name)
					drillSequenceDurable(t, r, root, before, cut.published, cut.pending, cut.written, cut.partial)
					interrupted := drillSequenceTree(t, root)
					lock, err := r.c.own(r.ctx, false)
					drillAssert(t, err == nil, "copy crash parent could not reacquire ownership")
					t.Cleanup(func() { _ = lock.Close() })
					id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, lock, r.id, op.id, r.allowance)
					drillAssert(t, maps.Equal(interrupted, drillSequenceTree(t, root)), "fresh copy changed interrupted recovery")
					drillAssert(t, id == "", "fresh copy returned an existing drill")
					drillAssert(t, result == "", "fresh copy returned a result across an interruption")
					drillStorageReason(t, err, "drill_outstanding", "fresh copy did not preserve the reservation refusal")
					drillAssert(t, r.c.deleteDrillLocked(drillSequenceID) == nil, "exact deletion failed for the interrupted drill")
					drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "exact deletion changed retained recovery")
				})
			}
		})
	}
}
