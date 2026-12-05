//go:build linux || windows

package localcell

import (
	"context"
	"maps"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

const drillCopyFixturePayload = "pg/base/1/1259"

func drillCopyTestReservation(t *testing.T, prepare ...func(*drillReserveRun)) (*drillReserveRun, *drillCopyState) {
	t.Helper()
	r := drillReserveStart(t)
	for _, setup := range prepare {
		setup(r)
	}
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

// The valid control: one admitted reservation is copied, proved and published twice.
func TestDrillCopyRunValid(t *testing.T) {
	r, s := drillCopyTestReservation(t)
	kept, differed := drillCopyTestTree(t, s.source), 0
	mtimes := make(map[string]time.Time)
	for name, entry := range kept {
		if entry.mode.IsRegular() {
			info, err := s.source.Stat(name)
			drillAssert(t, err == nil, "valid copy fixture could not stat a kept file")
			mtimes[name] = info.ModTime()
		}
	}
	for _, entry := range s.inventory.Entries {
		if entry.Type != "file" {
			continue
		}
		slot, err := s.clone.ReadFile(entry.Path)
		drillAssert(t, err == nil, "valid copy fixture slot read failed")
		if string(slot) != kept[entry.Path].data {
			differed++
		}
	}
	drillAssert(t, differed != 0, "valid copy fixture has nothing to copy")
	result, err := r.c.runDrillCopy(r.ctx, s)
	if err != nil {
		drillCopyRefusal(t, err, "")
	}
	drillAssert(t, result == checkpointIntegrityVerified, "valid copy returned no verified result")
	drillAssert(t, s.record.State == "verified", "valid copy did not advance its held record")
	after := drillCopyTestTree(t, s.drill)
	record, err := drillParseRecord([]byte(after[drillRootRecordName].data))
	drillAssert(t, err == nil && record.State == "verified", "valid copy did not publish a verified record")
	_, staged := after[drillReservePending]
	drillAssert(t, !staged, "valid copy left its staged record name")
	for _, entry := range s.inventory.Entries {
		if entry.Type == "file" {
			drillAssert(t, after[drillReserveClone+"/"+entry.Path].data == kept[entry.Path].data, "valid copy left a slot that differs from its kept file")
		}
	}
	drillAssert(t, maps.Equal(kept, drillCopyTestTree(t, s.source)), "valid copy changed the kept checkpoint")
	for name, before := range mtimes {
		info, err := s.source.Stat(name)
		drillAssert(t, err == nil && info.ModTime().Equal(before), "valid copy changed a kept file modification time")
	}
}
