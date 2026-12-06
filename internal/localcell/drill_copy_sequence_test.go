//go:build linux || windows

package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"runtime"
	"testing"
	"time"
)

const drillSequenceID = "drill_aaaaaaaaaaaaaaaa"

func drillSequenceStart(t *testing.T) (*drillReserveRun, *os.Root) {
	t.Helper()
	r := drillReserveStart(t)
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
}
