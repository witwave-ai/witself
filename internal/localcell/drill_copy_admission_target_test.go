//go:build linux || windows

package localcell

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDrillCopyAdmissionTarget(t *testing.T) {
	for _, row := range []struct{ name, reason string }{
		{"target_exists", "target_exists"},
		{"clone_length_short", "target_shape"},
		{"clone_length_long", "target_shape"},
		{"clone_unallocated", "allocation_unproved"},
		{"clone_multilink", "target_alias"},
		{"allowance_unallocated", "allocation_unproved"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			writes := 0
			drillCopySeam(t, &drillCopyWriteAt, func(f *os.File, data []byte, offset int64) (int, error) {
				writes++
				return f.WriteAt(data, offset)
			})
			clone := r.drillPath(drillReserveClone + "/" + drillCopyAdmissionPayload)
			size := *r.entry(drillCopyAdmissionPayload).Size
			r.refuse(1, func() {
				switch row.name {
				case "target_exists":
					drillAssert(t, testWriteFile(r.drillPath("extra"), nil, 0o600) == nil, "admission fixture could not add drill child")
				case "clone_length_short":
					drillAssert(t, os.Truncate(clone, size-1) == nil, "admission fixture could not shorten clone leaf")
				case "clone_length_long":
					drillAssert(t, os.Truncate(clone, size+1) == nil, "admission fixture could not lengthen clone leaf")
				case "clone_unallocated":
					drillCopyAdmissionHole(t, clone, uint64(size))
				case "clone_multilink":
					alias := filepath.Join(r.c.recoveryDir(), "clone-alias")
					drillAssert(t, os.Link(clone, alias) == nil, "admission fixture could not alias clone leaf")
				case "allowance_unallocated":
					drillCopyAdmissionHole(t, r.drillPath(drillReserveAllowance), r.allowance)
				default:
					t.Fatal("admission target row has no plant")
				}
			}, row.reason, 0)
			drillAssert(t, writes == 0, "admission target preflight reached a payload write")
		})
	}
}

func drillCopyAdmissionHole(t *testing.T, name string, size uint64) {
	t.Helper()
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	drillAssert(t, err == nil, "admission fixture could not open allocation leaf")
	plantErr := drillReserveSparse(t)(f, 0, size)
	closeErr := f.Close()
	drillAssert(t, plantErr == nil && closeErr == nil, "admission fixture could not plant an allocation hole")
}

func TestDrillCopyAdmissionCloneTree(t *testing.T) {
	for _, name := range []string{"clone_extra", "clone_missing", "clone_kind"} {
		t.Run(name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			clone := r.drillPath(drillReserveClone)
			leaf := filepath.Join(clone, drillCopyAdmissionPayload)
			switch name {
			case "clone_extra":
				drillAssert(t, testWriteFile(filepath.Join(clone, "pg", "extra"), nil, 0o600) == nil, "admission fixture could not add clone leaf")
			case "clone_missing", "clone_kind":
				drillAssert(t, os.Remove(leaf) == nil, "admission fixture could not remove clone leaf")
			default:
				t.Fatal("admission clone row has no plant")
			}
			if name != "clone_kind" {
				r.checkTree(clone, r.planned(), false)
				return
			}
			drillAssert(t, testMkdir(leaf, 0o700) == nil, "admission fixture could not replace clone leaf with a directory")
			r.checkReadOnly(func() {
				f, err := os.Open(leaf)
				drillAssert(t, err == nil, "admission fixture could not open clone directory")
				defer func() { drillAssert(t, f.Close() == nil, "admission fixture could not close clone directory") }()
				info, err := f.Stat()
				drillAssert(t, err == nil, "admission fixture could not stat clone directory")
				drillCopyAdmissionRefused(t, drillCopyCheckFile(r.ctx, f, info.Size(), false), "target_shape")
			})
		})
	}
}
