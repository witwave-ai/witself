//go:build linux || windows

package localcell

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

type drillCopyAdmissionRun struct {
	*drillReserveRun
	drillID string
}

func drillCopyAdmissionStart(t *testing.T) drillCopyAdmissionRun {
	t.Helper()
	r := drillReserveStart(t)
	id, err := r.reserve()
	drillAssert(t, err == nil, "admission fixture reservation failed")
	return drillCopyAdmissionRun{r, id}
}

func (r drillCopyAdmissionRun) admit() (*drillCopyState, error) {
	return r.c.admitDrillCopy(r.ctx, r.drillID, r.id, r.operation, r.allowance)
}

func (r drillCopyAdmissionRun) retrySteps() int {
	// One record, witness, inventory, manifest and allowance open, plus
	// a source read and a clone allocation check for every payload file.
	return 5 + 2*r.witness.Files
}

func (r drillCopyAdmissionRun) atRetry(step int, plant func()) func() int {
	calls := 0
	ops := &checkpointOperations{now: func() time.Time {
		calls++
		if calls == step {
			plant()
		}
		return time.Now()
	}}
	if r.c.checkpointTest != nil {
		// A row may choose which refusals admission waits out.
		ops.transient = r.c.checkpointTest.transient
	}
	r.c.checkpointTest = ops
	return func() int { return calls }
}

func drillCopyAdmissionDescriptors(t *testing.T, root string, first bool) int {
	t.Helper()
	if runtime.GOOS != "linux" {
		return 0
	}
	if first {
		previousGCPercent := debug.SetGCPercent(-1)
		t.Cleanup(func() { debug.SetGCPercent(previousGCPercent) })
	}
	const empty = "admission fixture has no cell descriptor"
	root, err := filepath.EvalSymlinks(root)
	if first && errors.Is(err, os.ErrNotExist) {
		t.Fatal(empty)
	}
	drillAssert(t, err == nil, "admission fixture could not resolve cell root")
	entries, err := os.ReadDir("/proc/self/fd")
	drillAssert(t, err == nil, "admission fixture could not count descriptors")
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		drillAssert(t, err == nil, "admission fixture could not read descriptor link")
		if target == root || strings.HasPrefix(target, root+string(filepath.Separator)) {
			count++
		}
	}
	drillAssert(t, !first || count > 0, empty)
	return count
}

func drillCopyAdmissionRefused(t *testing.T, err error, want string) {
	t.Helper()
	var refusal drillCopyError
	drillAssert(t, errors.As(err, &refusal) && refusal.reason == want, "admission did not refuse with "+want)
	drillAssert(t, err.Error() == "drill copy refused", "admission refusal text changed")
	drillAssert(t, errors.Unwrap(err) == nil, "admission refusal retained a cause")
}

func drillCopyAdmissionClose(t *testing.T, state *drillCopyState) {
	t.Helper()
	if state != nil {
		drillAssert(t, state.close() == nil, "admission fixture could not close returned state")
	}
}

func TestDrillCopyAdmissionBindings(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		pinned       bool
	}{
		{"source_moved", "target_moved", false},
		{"drill_moved", "target_moved", true},
		{"clone_moved", "target_moved", false},
		{"recovery_moved", "boundary_refused", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			recovery := r.c.recoveryDir()
			var moved string
			switch row.name {
			case "source_moved":
				moved = filepath.Join(recovery, r.id)
			case "drill_moved":
				moved = filepath.Join(recovery, r.drillID)
			case "clone_moved":
				moved = filepath.Join(recovery, r.drillID, drillReserveClone)
			case "recovery_moved":
				moved = recovery
			default:
				t.Fatal("admission binding row has no plant")
			}
			pinned := row.pinned && runtime.GOOS == "windows"
			var before map[string]retainedEntry
			r.atRetry(r.retrySteps(), func() {
				parent, err := os.OpenRoot(filepath.Dir(moved))
				drillAssert(t, err == nil, "admission fixture could not open rename parent")
				name := filepath.Base(moved)
				err = parent.Rename(name, name+"-aside")
				drillAssert(t, parent.Close() == nil, "admission fixture could not close rename parent")
				if pinned {
					// A handle below these directories keeps the NTFS name pinned.
					drillAssert(t, err != nil, "admission fixture moved a pinned directory")
				} else {
					drillAssert(t, err == nil, "admission fixture could not move held directory")
					drillAssert(t, testMkdir(moved, 0o700) == nil, "admission fixture could not replace held directory")
				}
				before = checkpointTreeState(t, r.c)
			})

			descriptors := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
			state, err := r.admit()
			drillCopyAdmissionClose(t, state)

			drillAssert(t, before != nil, "admission did not reach the allowance retry")
			if pinned {
				drillAssert(t, err == nil, "admission refused a pinned directory")
				drillAssert(t, state != nil, "admission lost the pinned directory state")
			} else {
				drillCopyAdmissionRefused(t, err, row.reason)
				drillAssert(t, state == nil, "admission refusal returned held state")
			}
			drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "admission changed the recovery tree")
			drillAssert(t, descriptors == drillCopyAdmissionDescriptors(t, r.c.cfg.Root, false), "admission left a descriptor open")
		})
	}
}
