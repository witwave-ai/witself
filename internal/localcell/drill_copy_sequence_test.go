//go:build linux || windows

package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const drillSequenceID = "drill_aaaaaaaaaaaaaaaa"

func drillSequenceStart(t *testing.T) (*drillReserveRun, *os.Root) {
	t.Helper()
	return drillSequenceStartWith(t, newCheckpointVerifyCase(t, false))
}

func drillSequenceStartWith(t *testing.T, v *checkpointVerifyCase) (*drillReserveRun, *os.Root) {
	t.Helper()
	r := drillReserveStartWith(t, v)
	drillReserveNewID = func() (string, error) { return drillSequenceID, nil }
	allocate := r.allocate
	r.allocate = func(f *os.File, offset, length uint64) error {
		drillAssert(t, r.allocated <= 1<<20, "sequence fixture allocation crossed its fence")
		return allocate(f, offset, length)
	}
	root, err := os.OpenRoot(r.c.recoveryDir())
	drillAssert(t, err == nil, "sequence fixture could not hold recovery")
	t.Cleanup(func() { drillAssert(t, root.Close() == nil, "sequence fixture could not close recovery") })
	return r, root
}

func drillSequenceOwnership(t *testing.T, lock *operationLock) func() {
	t.Helper()
	files := slices.Clone(lock.files)
	drillAssert(t, len(files) != 0, "sequence fixture lacks operation ownership")
	return func() {
		t.Helper()
		drillAssert(t, slices.Equal(lock.files, files), "sequence changed the caller's lock files")
		for _, file := range files {
			_, err := file.Stat()
			drillAssert(t, err == nil, "sequence closed one of the caller's lock files")
		}
	}
}

func drillSequenceRefused(t *testing.T, id string, result checkpointVerifyResult, err error, reason string) {
	t.Helper()
	drillAssert(t, id == drillSequenceID, "copy refusal lost the fresh identifier")
	drillAssert(t, result == "", "copy refusal returned a result")
	_, exact := err.(drillCopyError)
	drillAssert(t, exact, "copy did not return a closed refusal")
	drillCopyRefusal(t, err, reason)
}

func drillSequenceTree(t *testing.T, root *os.Root) map[string]retainedEntry {
	t.Helper()
	// The metadata pass also asserts that every regular file has one link.
	_ = drillCopyAdmissionSnapshot(t, root)
	return drillCopyTestTree(t, root)
}

func TestDrillCopy(t *testing.T) {
	for _, name := range []string{"no_lock", "closed_lock"} {
		t.Run(name, func(t *testing.T) {
			r, root := drillSequenceStart(t)
			lock := r.lock
			switch name {
			case "no_lock":
				lock = nil
			case "closed_lock":
				drillAssert(t, lock.Close() == nil, "sequence fixture could not close operation ownership")
			default:
				t.Fatal("sequence lock row is unknown")
			}
			before := drillSequenceTree(t, root)
			id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, lock, r.id, r.operation, r.allowance)
			drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "lock refusal changed recovery")
			drillAssert(t, len(r.stages) == 0, "lock refusal entered a reservation or copy stage")
			drillAssert(t, id == "", "lock refusal returned a drill")
			drillAssert(t, result == "", "lock refusal returned a result")
			drillCopyRefusal(t, err, "lock_required")
		})
	}
	t.Run("delete_excluded", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		before := drillSequenceTree(t, root)
		attempted := false
		r.on["copy_copied"] = func() {
			attempted = true
			atCopy := drillSequenceTree(t, root)
			err := r.c.DeleteCheckpoint(r.ctx, DeleteCheckpointOptions{CheckpointID: r.id})
			drillAssert(t, errors.Is(err, ErrLocked), "ordinary delete did not report operation ownership")
			drillAssert(t, maps.Equal(atCopy, drillSequenceTree(t, root)), "excluded delete changed recovery")
		}
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, attempted, "sequence did not reach the ordinary delete attempt")
		drillAssert(t, err == nil, "copy failed with an excluded delete")
		drillAssert(t, id == drillSequenceID, "copy returned a different reservation")
		drillAssert(t, result == checkpointIntegrityVerified, "copy did not return verified integrity")
		drillAssert(t, len(r.lock.files) != 0, "copy ended the caller's ownership")
		drillSequenceDurable(t, r, root, before, "verified", "", r.witness.Files, false)
	})
	t.Run("target_exists", testDrillSequenceTarget)
	t.Run("missing_custody", testDrillSequenceMissingCustody)
	t.Run("hardlink", testDrillSequenceHardlink)
	t.Run("short_copy", testDrillSequenceShortCopy)
	t.Run("reservation_cleanup_fails", testDrillSequenceReservationCleanup)
	t.Run("source_unchanged", func(t *testing.T) { testDrillSequenceSource(t, true) })
	t.Run("checkpoint_unchanged", func(t *testing.T) { testDrillSequenceSource(t, false) })
}

func testDrillSequenceTarget(t *testing.T) {
	t.Run("extra", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		owned := drillSequenceOwnership(t, r.lock)
		before := drillSequenceTree(t, root)
		var planted map[string]retainedEntry
		r.on["reserve_done"] = func() {
			drillSequenceDurable(t, r, root, before, "reserved", "", 0, false)
			f := drillCopyFixtureCreate(t, root, path.Join(drillSequenceID, drillReservePending))
			drillAssert(t, f.Close() == nil, "extra pending fixture could not close")
			planted = drillSequenceTree(t, root)
		}
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, planted != nil, "extra pending fixture did not reach reservation completion")
		drillAssert(t, maps.Equal(planted, drillSequenceTree(t, root)), "reserved payload changed with an extra name")
		drillSequenceRefused(t, id, result, err, "target_exists")
		owned()
	})
	t.Run("existing_slots", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		owned := drillSequenceOwnership(t, r.lock)
		before := drillSequenceTree(t, root)
		r.on["reserve_done"] = func() {
			drillSequenceDurable(t, r, root, before, "reserved", "", 0, false)
		}
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, r.stages["reserve_done"] == 1, "existing slot fixture did not reach reservation completion")
		drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
		drillSequenceSucceeded(t, id, result, err)
		owned()
	})
}

func testDrillSequenceMissingCustody(t *testing.T) {
	r, root := drillSequenceStartWith(t, newCheckpointVerifyCase(t, true))
	owned := drillSequenceOwnership(t, r.lock)
	parts, err := credentialPathParts(credentialMigrator)
	drillAssert(t, err == nil, "missing custody fixture could not select its role")
	name := path.Join(parts...)
	size := *r.entry(name).Size
	leaf := path.Join(r.id, name)
	info, err := root.Lstat(leaf)
	drillAssert(t, err == nil && info.Mode().IsRegular() && info.Size() == size, "missing custody fixture could not inspect its synthetic leaf")
	drillAssert(t, root.Remove(leaf) == nil, "missing custody fixture could not omit its synthetic leaf")
	r.inventory.Entries = slices.DeleteFunc(r.inventory.Entries, func(entry checkpointInventoryEntry) bool { return entry.Path == name })
	r.witness.Files--
	r.witness.Bytes -= size
	r.inventorySeal()
	before := drillSequenceTree(t, root)
	writes := 0
	drillCopySeam(t, &drillCopyWriteAt, func(f *os.File, data []byte, offset int64) (int, error) {
		writes++
		return f.WriteAt(data, offset)
	})
	id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
	drillAssert(t, writes == 0, "missing custody reached the first payload write")
	drillSequenceDurable(t, r, root, before, "reserved", "", 0, false)
	drillSequenceRefused(t, id, result, err, "missing_custody")
	owned()
}

func testDrillSequenceHardlink(t *testing.T) {
	t.Run("planted", func(t *testing.T) {
		const other = "pg/base/1/1260"
		v := newCheckpointVerifyCase(t, false, func(c *Cell) {
			checkpointWrite(t, c, other, "distinct relation bytes!")
		})
		r, root := drillSequenceStartWith(t, v)
		owned := drillSequenceOwnership(t, r.lock)
		before := drillSequenceTree(t, root)
		kept := path.Join(r.id, other)
		payload := path.Join(r.id, drillCopyFixturePayload)
		slot := path.Join(drillSequenceID, drillReserveClone, drillCopyFixturePayload)
		parked := path.Join(drillSequenceID, "parked")
		drillAssert(t, before[kept].size == before[payload].size, "hard link fixture needs two equal size leaves")
		drillAssert(t, before[kept].data != before[payload].data, "hard link fixture needs distinct leaf bytes")
		written := 0
		for _, entry := range r.inventory.Entries {
			if entry.Path == drillCopyFixturePayload {
				break
			}
			if entry.Type == "file" {
				written++
			}
		}
		drillAssert(t, written > 0 && written < r.witness.Files, "hard link fixture needs an earlier copied slot")
		var planted map[string]retainedEntry
		r.stages = drillRootStages(r.c, func(stage string, count int) {
			if stage != "copy_file_closed" || count != written {
				return
			}
			drillSequenceDurable(t, r, root, before, "reserved", "", written, false)
			drillAssert(t, root.Rename(slot, parked) == nil, "hard link fixture could not park its inspected slot")
			drillAssert(t, root.Link(kept, slot) == nil, "hard link fixture could not link its other kept leaf")
			planted = drillCopyTestTree(t, root)
			drillAssert(t, drillSequenceSameFile(t, root, kept, slot), "hard link fixture did not create shared identity")
		})
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, planted != nil, "hard link fixture did not reach its plant stage")
		drillAssert(t, maps.Equal(planted, drillCopyTestTree(t, root)), "hard link refusal changed its planted tree")
		drillAssert(t, drillSequenceSameFile(t, root, kept, slot), "hard link refusal changed the inspected alias")
		drillAssert(t, root.Remove(slot) == nil, "hard link fixture could not remove the inspected alias")
		drillAssert(t, root.Rename(parked, slot) == nil, "hard link fixture could not restore the parked slot")
		drillSequenceDurable(t, r, root, before, "reserved", "", written, false)
		drillSequenceRefused(t, id, result, err, "target_alias")
		owned()
	})
	t.Run("independent", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		owned := drillSequenceOwnership(t, r.lock)
		before := drillSequenceTree(t, root)
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		kept := path.Join(r.id, drillCopyFixturePayload)
		slot := path.Join(drillSequenceID, drillReserveClone, drillCopyFixturePayload)
		drillAssert(t, !drillSequenceSameFile(t, root, kept, slot), "kept leaf and clone slot share identity")
		drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
		drillSequenceSucceeded(t, id, result, err)
		owned()
	})
}

func drillSequenceSameFile(t *testing.T, root *os.Root, kept, slot string) bool {
	t.Helper()
	f, err := drillPlatformOpen(root, kept, false)
	drillAssert(t, err == nil, "identity fixture could not hold the kept leaf")
	defer func() { drillAssert(t, f.Close() == nil, "identity fixture could not close the kept leaf") }()
	clone, err := drillPlatformOpen(root, slot, false)
	drillAssert(t, err == nil, "identity fixture could not hold the clone leaf")
	defer func() { drillAssert(t, clone.Close() == nil, "identity fixture could not close the clone leaf") }()
	info, err := clone.Stat()
	drillAssert(t, err == nil, "identity fixture could not stat the clone leaf")
	return drillReserveSame(f, info, err)
}

func testDrillSequenceShortCopy(t *testing.T) {
	r, root := drillSequenceStart(t)
	owned := drillSequenceOwnership(t, r.lock)
	before := drillSequenceTree(t, root)
	var damaged map[string]retainedEntry
	r.on["copy_copied"] = func() {
		drillSequenceDurable(t, r, root, before, "copied", "", -1, false)
		slot := path.Join(drillSequenceID, drillReserveClone, drillCopyFixturePayload)
		damaged = drillSequenceTree(t, root)
		entry := damaged[slot]
		data := []byte(entry.data)
		last := len(data) - 1
		drillAssert(t, last > 0 && data[last] != 0, "short copy fixture needs a nonzero tail byte")
		f, err := drillCopyOpen(r.ctx, root, slot, true)
		drillAssert(t, err == nil, "short copy fixture could not open its copied slot")
		n, err := f.WriteAt([]byte{0}, int64(last))
		drillAssert(t, err == nil && n == 1, "short copy fixture could not zero its tail byte")
		drillAssert(t, f.Sync() == nil, "short copy fixture could not sync its damaged slot")
		drillAssert(t, drillPlatformVerify(f, uint64(len(data))) == nil, "short copy fixture lost allocation or changed length")
		drillAssert(t, f.Close() == nil, "short copy fixture could not close its damaged slot")
		data[last] = 0
		entry.data = string(data)
		damaged[slot] = entry
	}
	id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
	drillAssert(t, damaged != nil, "short copy fixture did not reach copied publication")
	drillAssert(t, maps.Equal(damaged, drillSequenceTree(t, root)), "corrupt slot advanced past the copied record")
	drillSequenceRefused(t, id, result, err, "copy_mismatch")
	owned()
}

func drillSequenceSucceeded(t *testing.T, id string, result checkpointVerifyResult, err error) {
	t.Helper()
	drillAssert(t, err == nil, "fresh copy refused a valid reservation")
	drillAssert(t, id == drillSequenceID, "fresh copy returned a different identifier")
	drillAssert(t, result == checkpointIntegrityVerified, "fresh copy returned no verified result")
}

func testDrillSequenceReservationCleanup(t *testing.T) {
	r, root := drillSequenceStart(t)
	owned := drillSequenceOwnership(t, r.lock)
	before := drillSequenceTree(t, root)
	allocate, sync := r.allocate, drillRootSync
	cause := drillStorageError{reason: "storage_exhausted"}
	r.fault(cause)
	drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
		if r.stages["sweep"] > 0 {
			return errors.New("drill reserve fixture sync refused")
		}
		return sync(root)
	})
	id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
	r.allocate, drillRootSync = allocate, sync
	drillAssert(t, id == drillSequenceID, "reservation cleanup failure lost the fresh identifier")
	drillAssert(t, result == "", "reservation cleanup failure returned a result")
	drillAssert(t, err == error(drillCleanupError{cause: cause}), "reservation cleanup refusal changed its type or reason")
	drillAssert(t, err.Error() == "drill storage refused; cleanup incomplete", "reservation cleanup refusal text changed")
	drillStorageReason(t, errors.Unwrap(err), "storage_exhausted", "reservation cleanup cause changed its refusal")
	drillAssert(t, errors.Unwrap(errors.Unwrap(err)) == nil, "reservation cleanup carried a file error")
	for stage := range r.stages {
		drillAssert(t, !strings.HasPrefix(stage, "copy_"), "reservation cleanup failure entered a copy stage")
	}
	after := drillSequenceTree(t, root)
	drillAssert(t, after[id].mode.IsDir(), "reservation cleanup did not retain its drill directory")
	recordName := path.Join(id, drillRootRecordName)
	record := after[recordName]
	drillAssert(t, record.mode.IsRegular(), "reservation cleanup did not retain a regular record")
	drillAssert(t, record.data == drillSequenceRecord(t, r, "reserved"), "reservation cleanup did not retain a whole reserved record")
	delete(after, id)
	delete(after, recordName)
	drillAssert(t, maps.Equal(before, after), "reservation cleanup changed kept state or retained extra names")
	drillAssert(t, r.c.deleteDrillLocked(id) == nil, "reservation cleanup could not delete its exact drill")
	drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "reservation cleanup did not return to the original tree")
	owned()
}

func testDrillSequenceSource(t *testing.T, liveFirst bool) {
	t.Helper()
	r, root := drillSequenceStart(t)
	owned := drillSequenceOwnership(t, r.lock)
	before := drillSequenceTree(t, root)
	pg, err := os.OpenRoot(r.c.path("pg"))
	drillAssert(t, err == nil, "source fixture could not hold its live data directory")
	defer func() { drillAssert(t, pg.Close() == nil, "source fixture could not close its live directory") }()
	leaf := strings.TrimPrefix(drillCopyFixturePayload, "pg/")
	original := drillCopyFixtureBytes(t, pg, leaf)
	drillAssert(t, len(original) > 0, "source fixture needs a live payload byte")
	f, err := drillCopyOpen(r.ctx, pg, leaf, true)
	drillAssert(t, err == nil, "source fixture could not open its synthetic live payload")
	n, err := f.WriteAt([]byte{original[0] ^ 1}, 0)
	drillAssert(t, err == nil && n == 1, "source fixture could not distinguish live and kept bytes")
	drillAssert(t, f.Close() == nil, "source fixture could not close its synthetic writer")
	live := drillSequenceTree(t, pg)
	drillAssert(t, live[leaf].data != before[path.Join(r.id, drillCopyFixturePayload)].data,
		"source fixture still has identical live and kept payloads")
	kept, err := drillReserveRoot(root, r.id)
	drillAssert(t, err == nil, "source fixture could not hold its kept checkpoint")
	defer func() { drillAssert(t, kept.Close() == nil, "source fixture could not close its kept checkpoint") }()
	keptBefore := drillSequenceTree(t, kept)
	id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
	if liveFirst {
		drillAssert(t, maps.Equal(live, drillSequenceTree(t, pg)), "copy changed the live fixture bytes")
	} else {
		drillAssert(t, maps.Equal(keptBefore, drillSequenceTree(t, kept)), "copy changed the kept fixture bytes")
	}
	drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
	drillSequenceSucceeded(t, id, result, err)
	owned()
}

// Done is observed only after the real blocked open enters its wait.
type drillSequenceWaitContext struct {
	context.Context
	onWait func()
}

func (c *drillSequenceWaitContext) Done() <-chan struct{} {
	if c.onWait != nil {
		c.onWait()
		c.onWait = nil
	}
	return c.Context.Done()
}

func TestDrillCopyContext(t *testing.T) {
	t.Run("ended_at_entry", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		owned := drillSequenceOwnership(t, r.lock)
		before := drillSequenceTree(t, root)
		r.cancellable()()
		id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "ended entry changed the recovery tree")
		drillAssert(t, len(r.stages) == 0, "ended entry reached a reservation or copy stage")
		drillAssert(t, id == "", "ended entry returned a drill identifier")
		drillAssert(t, result == "", "ended entry returned a result")
		drillCopyRefusal(t, err, "cancelled")
		owned()
	})
	t.Run("step_deadline", func(t *testing.T) {
		r, root := drillSequenceStart(t)
		before := drillSequenceTree(t, root)
		op, stop := context.WithTimeout(r.ctx, r.c.cfg.Timeout)
		defer stop()
		step := &drillSequenceWaitContext{Context: op}
		stepExpired := false
		r.on["reserve_done"] = func() {
			short, end := context.WithTimeout(op, r.c.cfg.Timeout/100)
			defer end()
			step.Context = short
			<-short.Done()
			stepExpired = short.Err() == context.DeadlineExceeded && op.Err() == nil
		}
		id, result, err := r.c.reserveAndCopyDrillLocked(withBindOperation(step, op), r.lock, r.id, r.operation, r.allowance)
		drillAssert(t, stepExpired, "step deadline did not end the shorter context alone")
		drillAssert(t, err == nil, "step deadline refused the carried copy")
		drillAssert(t, id == drillSequenceID, "step deadline copy returned a different drill")
		drillAssert(t, result == checkpointIntegrityVerified, "step deadline copy returned no verified result")
		drillSequenceDurable(t, r, root, before, "verified", "", r.witness.Files, false)
	})

	for _, row := range []struct {
		name    string
		written int
	}{{"operation_cut_before", 0}, {"operation_cut_after", 1}} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillSequenceStart(t)
			before := drillSequenceTree(t, root)
			op, cancel := context.WithCancel(r.ctx)
			defer cancel()
			ctx := &drillSequenceWaitContext{Context: op}
			hit := false
			release := func() {}
			arm := func(name string, writer bool) {
				release = drillSequenceBlock(t, r, name, writer)
				ctx.onWait = func() { hit = true; cancel() }
			}
			var ops checkpointOperations
			if r.c.checkpointTest != nil {
				ops = *r.c.checkpointTest
			}
			if runtime.GOOS == "windows" {
				ops.sleep = func(ctx context.Context, _ time.Duration) {
					// The retry engine has already classified the sharing refusal.
					// A detached caller spends the retry budget without delivering a cut.
					select {
					case <-ctx.Done():
					default:
					}
				}
			}
			switch row.name {
			case "operation_cut_before":
				beforeStep := ops.beforeStep
				ops.beforeStep = func(step, name string) {
					if beforeStep != nil {
						beforeStep(step, name)
					}
					if step == "copy_source" {
						arm(drillRootRecordName, false)
					}
				}
			case "operation_cut_after":
				var first, second string
				for _, entry := range r.inventory.Entries {
					if entry.Type == "file" {
						if first != "" {
							second = path.Join(drillReserveClone, entry.Path)
							break
						}
						first = entry.Path
					}
				}
				drillAssert(t, second != "", "operation cut fixture needs two payload slots")
				drillRootStages(r.c, func(stage string, count int) {
					if stage == "copy_before_writer" && count == 2 {
						arm(second, true)
					}
				})
			default:
				t.Fatal("sequence context row is unknown")
			}
			r.c.checkpointTest = &ops
			id, result, err := r.c.reserveAndCopyDrillLocked(ctx, r.lock, r.id, r.operation, r.allowance)
			release()
			drillSequenceDurable(t, r, root, before, "reserved", "", row.written, false)
			drillAssert(t, hit, "the bound copy open did not observe the operation cut")
			drillAssert(t, id == drillSequenceID, "operation cut lost the fresh drill identifier")
			drillAssert(t, result == "", "operation cut returned a result")
			drillCopyRefusal(t, err, "cancelled")
			drillAssert(t, len(r.lock.files) != 0, "operation cut released the caller's ownership")
		})
	}
	t.Run("ended_in_copy", func(t *testing.T) { testDrillSequenceLastRead(t, 2) })
	t.Run("ended_after_copy", func(t *testing.T) { testDrillSequenceLastRead(t, 3) })
}

type drillSequenceReadContext struct {
	context.Context
	cancel       context.CancelFunc
	armed        bool
	reads, endAt int
}

func (ctx *drillSequenceReadContext) Err() error {
	if ctx.armed {
		ctx.reads++
		if ctx.reads == ctx.endAt {
			ctx.cancel()
		}
	}
	return ctx.Context.Err()
}

func testDrillSequenceLastRead(t *testing.T, endAt int) {
	t.Helper()
	r, root := drillSequenceStart(t)
	owned := drillSequenceOwnership(t, r.lock)
	before := drillSequenceTree(t, root)
	operation, cancel := context.WithCancel(r.ctx)
	defer cancel()
	// After the verified directory sync: publishDrillCopyRecord, runDrillCopy,
	// then copyReservedDrillLocked each reads the operation context once.
	ctx := &drillSequenceReadContext{Context: operation, cancel: cancel, endAt: endAt}
	sync := drillRootSync
	drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
		err := sync(root)
		if r.stages["copy_record_renamed"] == 2 {
			drillAssert(t, err == nil, "verified publication fixture directory sync failed")
			ctx.armed = true
		}
		return err
	})
	id, result, err := r.c.reserveAndCopyDrillLocked(ctx, r.lock, r.id, r.operation, r.allowance)
	drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
	drillAssert(t, ctx.armed, "last read fixture did not reach verified directory sync")
	drillSequenceRefused(t, id, result, err, "cancelled")
	drillAssert(t, ctx.reads == endAt, "last read fixture ended at the wrong context read")
	owned()
}
