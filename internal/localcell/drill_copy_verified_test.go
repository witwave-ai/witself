//go:build linux || windows

package localcell

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"syscall"
	"testing"
)

func TestDrillCopyVerifiedRefusal(t *testing.T) {
	for _, row := range []struct {
		name, disk string
		failSync   bool
	}{
		{"record_sync_verified", "copied", true},
		{"dir_sync_verified", "verified", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			kept := drillCopyTestTree(t, s.source)
			copied := s.record
			copied.State = "copied"
			var proved, fileSyncs, dirSyncs int
			r.on["copy_proved"] = func() {
				proved++
				drillAssert(t, s.record == copied, "clone proof did not hold the copied record")
				disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
				drillAssert(t, err == nil && disk == copied, "clone proof did not see the copied record on disk")
			}
			fileSync, dirSync := drillCopyRecordSync, drillRootSync
			drillCopySeam(t, &drillCopyRecordSync, func(f *os.File) error {
				fileSyncs++
				err := fileSync(f)
				if row.failSync && fileSyncs == 2 && err == nil {
					return syscall.EIO
				}
				return err
			})
			drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
				dirSyncs++
				if !row.failSync && dirSyncs == 2 {
					return syscall.EIO
				}
				return dirSync(root)
			})
			result, err := r.c.runDrillCopy(r.ctx, s)
			drillAssert(t, result == "", "refused verified publication returned a result")
			drillCopyRefusal(t, err, "record_publish")
			drillAssert(t, proved == 1 && fileSyncs == 2, "verified publication did not follow the clone proof")
			drillAssert(t, s.record == copied, "refused verified publication advanced the held record")
			wantDisk := copied
			wantDisk.State = row.disk
			disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
			drillAssert(t, err == nil && disk == wantDisk, "refused verified publication left the wrong disk record")
			if row.failSync {
				drillAssert(t, dirSyncs == 1, "refused verified record sync reached the directory sync")
				wantDisk.State = "verified"
				pending, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillReservePending))
				drillAssert(t, err == nil && pending == wantDisk, "refused verified record sync lost its pending record")
			} else {
				drillAssert(t, dirSyncs == 2, "verified directory sync did not reach the injected failure")
				_, err := s.drill.Lstat(drillReservePending)
				drillAssert(t, errors.Is(err, fs.ErrNotExist), "the verified rename left its staging name")
			}
			drillAssert(t, maps.Equal(kept, drillCopyTestTree(t, s.source)), "verified publication changed the kept checkpoint")
		})
	}
}
