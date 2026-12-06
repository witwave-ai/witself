package localcell

import (
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDrillCopyDescriptors(t *testing.T) {
	for _, name := range []string{"success", "cut_after_copied", "reservation_refused"} {
		t.Run(name, func(t *testing.T) {
			r, root := drillSequenceStart(t)
			owned := drillSequenceOwnership(t, r.lock)
			before := drillSequenceTree(t, root)
			fds := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
			ctx, allowance := r.ctx, r.allowance
			switch name {
			case "success":
			case "cut_after_copied":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				r.on["copy_copied"] = cancel
			case "reservation_refused":
				allowance = 0
			default:
				t.Fatal("descriptor row is unknown")
			}
			id, result, err := r.c.reserveAndCopyDrillLocked(ctx, r.lock, r.id, r.operation, allowance)
			switch name {
			case "success":
				drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
				drillSequenceSucceeded(t, id, result, err)
			case "cut_after_copied":
				drillSequenceDurable(t, r, root, before, "copied", "", -1, false)
				drillSequenceRefused(t, id, result, err, "cancelled")
			case "reservation_refused":
				drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "descriptor reservation refusal changed recovery")
				drillAssert(t, id == "", "descriptor reservation refusal returned an identifier")
				drillAssert(t, result == "", "descriptor reservation refusal returned a result")
				drillStorageReason(t, err, "allowance_invalid", "descriptor reservation refusal changed its error")
				drillAssert(t, len(r.stages) == 0, "descriptor reservation refusal reached a stage")
			default:
				t.Fatal("descriptor row is unknown")
			}
			owned()
			drillCopyAdmissionCheckDescriptors(t, r.c.cfg.Root, fds, "fresh copy did not balance held descriptors")
		})
	}
}

func TestDrillCopyCloseFailure(t *testing.T) {
	for _, row := range []struct{ name, reason string }{{"published", "copy_io"}, {"replaced", "record_publish"}} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillSequenceStart(t)
			owned := drillSequenceOwnership(t, r.lock)
			before := drillSequenceTree(t, root)
			fds := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
			name := path.Join(drillSequenceID, drillRootRecordName)
			var replaced unix.Stat_t
			var sampled, closed bool
			r.stages = drillRootStages(r.c, func(stage string, count int) {
				if row.name == "replaced" && stage == "copy_record_staged" && count == 2 {
					replaced = drillSequenceRecordIdentity(t, root, name)
					sampled = true
				}
			})
			sync := drillRootSync
			drillCopySeam(t, &drillRootSync, func(dir *os.Root) error {
				err := sync(dir)
				if r.stages["copy_record_renamed"] != 2 {
					return err
				}
				drillAssert(t, err == nil, "close fault fixture could not sync the verified publication")
				var target unix.Stat_t
				switch row.name {
				case "published":
					target = drillSequenceRecordIdentity(t, root, name)
				case "replaced":
					drillAssert(t, sampled, "close fault fixture did not inspect the replaced record before rename")
					target = replaced
				default:
					t.Fatal("close fault row is unknown")
				}
				drillSequenceCloseRecordFD(t, target)
				closed = true
				return nil
			})
			id, result, err := r.c.reserveAndCopyDrillLocked(r.ctx, r.lock, r.id, r.operation, r.allowance)
			drillAssert(t, closed, "close fault fixture did not close the identified descriptor")
			drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
			owned()
			drillCopyAdmissionCheckDescriptors(t, r.c.cfg.Root, fds, "close fault did not balance held descriptors")
			drillSequenceRefused(t, id, result, err, row.reason)
		})
	}
}

func drillSequenceRecordIdentity(t *testing.T, root *os.Root, name string) unix.Stat_t {
	t.Helper()
	f, err := drillPlatformOpen(root, name, false)
	drillAssert(t, err == nil, "close fault fixture could not hold the record identity")
	var identity unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &identity)
	drillAssert(t, f.Close() == nil, "close fault fixture could not close its identity reader")
	drillAssert(t, err == nil, "close fault fixture could not read its record identity")
	return identity
}

func drillSequenceCloseRecordFD(t *testing.T, identity unix.Stat_t) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	drillAssert(t, err == nil, "close fault fixture could not enumerate held descriptors")
	target := -1
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		drillAssert(t, err == nil, "close fault fixture found an invalid descriptor entry")
		var open unix.Stat_t
		err = unix.Fstat(fd, &open)
		if err == unix.EBADF { // The enumeration itself can leave a closed entry in the list.
			continue
		}
		drillAssert(t, err == nil, "close fault fixture could not stat a descriptor")
		if open.Dev == identity.Dev && open.Ino == identity.Ino {
			drillAssert(t, target < 0, "close fault fixture found more than one record descriptor")
			target = fd
		}
	}
	drillAssert(t, target >= 0, "close fault fixture did not find the held record descriptor")
	drillAssert(t, unix.Close(target) == nil, "close fault fixture could not close the matched record descriptor")
}

func drillSequenceBlock(t *testing.T, r *drillReserveRun, name string, writer bool) func() {
	t.Helper()
	bounded := leaseWait
	bounded.ceiling = 4 * bounded.longest
	drillCopySeam(t, &leaseWait, bounded)
	f, err := os.Open(r.c.path("recovery", drillSequenceID, filepath.FromSlash(name)))
	drillAssert(t, err == nil, "operation cut could not open its lease fixture")
	release := func() { _ = f.Close() }
	t.Cleanup(release)
	kind := unix.F_WRLCK
	if writer {
		kind = unix.F_RDLCK
	}
	_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, kind)
	drillAssert(t, err == nil, "operation cut could not take its fixture lease")
	return release
}
