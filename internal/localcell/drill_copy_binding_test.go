//go:build linux || windows

package localcell

import (
	"context"
	"maps"
	"os"
	"runtime"
	"syscall"
	"testing"
)

func drillCopyTestReservation(t *testing.T) (*drillReserveRun, *drillCopyState) {
	t.Helper()
	r := drillReserveStart(t)
	allocate := r.allocate
	r.allocate = func(f *os.File, offset, length uint64) error {
		drillAssert(t, r.allocated <= 1<<20, "copy fixture allocation crossed its fence")
		return allocate(f, offset, length)
	}
	id, err := r.reserve()
	drillAssert(t, err == nil, "copy fixture reservation failed")
	s, err := r.c.admitDrillCopy(r.ctx, id, r.id, r.operation, r.allowance)
	drillAssert(t, err == nil, "copy fixture admission failed")
	drillAssert(t, s != nil, "copy fixture admission lost its state")
	t.Cleanup(func() { drillAssert(t, s.close() == nil, "copy fixture state close failed") })
	return r, s
}

func TestDrillCopyWriterOpen(t *testing.T) {
	full := error(syscall.ENOSPC)
	if runtime.GOOS == "windows" {
		full = syscall.Errno(112) // ERROR_DISK_FULL
	}
	for _, row := range []struct {
		name, want string
		fail       func(context.CancelFunc) error
	}{
		{"cut", "cancelled", func(cancel context.CancelFunc) error { cancel(); return context.Canceled }},
		{"capacity", "storage_exhausted", func(context.CancelFunc) error { return full }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			before, metadata := drillCopyTestTree(t, s.recovery), drillCopyAdmissionSnapshot(t, s.recovery)
			ctx, cancel := context.WithCancel(r.ctx)
			defer cancel()
			opens, writes := 0, 0
			drillCopySeam(t, &drillCopyWriterOpened, func(*os.File) error {
				opens++
				return row.fail(cancel)
			})
			drillCopySeam(t, &drillCopyWriteAt, func(*os.File, []byte, int64) (int, error) {
				writes++
				return 0, nil
			})
			result, err := r.c.runDrillCopy(ctx, s)
			drillAssert(t, opens == 1, "copy writer open was not observed once")
			drillAssert(t, writes == 0, "copy writer open refusal reached a write")
			drillAssert(t, result == "", "copy writer open refusal returned a result")
			drillCopyRefusal(t, err, row.want)
			drillAssert(t, s.record.State == "reserved", "copy writer open refusal advanced the record")
			drillAssert(t, maps.Equal(before, drillCopyTestTree(t, s.recovery)), "copy writer open changed recovery bytes")
			drillAssert(t, maps.Equal(metadata, drillCopyAdmissionSnapshot(t, s.recovery)), "copy writer open changed recovery metadata")
		})
	}
}
