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
	for _, name := range []string{"success", "cut_after_copied", "ended_after_copy", "reservation_refused"} {
		t.Run(name, func(t *testing.T) {
			r, root := drillSequenceStart(t)
			owned := drillSequenceOwnership(t, r.lock)
			before := drillSequenceTree(t, root)
			fds := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
			ctx, allowance := r.ctx, r.allowance
			var lastRead *drillSequenceReadContext
			switch name {
			case "success":
			case "cut_after_copied":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				r.on["copy_copied"] = cancel
			case "ended_after_copy":
				operation, cancel := context.WithCancel(ctx)
				defer cancel()
				lastRead = &drillSequenceReadContext{Context: operation, cancel: cancel, endAt: 3}
				ctx = lastRead
				sync := drillRootSync
				drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
					err := sync(root)
					if r.stages["copy_record_renamed"] == 2 {
						drillAssert(t, err == nil, "verified publication fixture directory sync failed")
						lastRead.armed = true
					}
					return err
				})
			case "reservation_refused":
				allowance = 0
			default:
				drillAssert(t, false, "descriptor row is unknown")
			}
			id, result, err := r.c.reserveAndCopyDrillLocked(ctx, r.lock, r.id, r.operation, allowance)
			switch name {
			case "success":
				drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
				drillSequenceSucceeded(t, id, result, err)
			case "cut_after_copied":
				drillSequenceDurable(t, r, root, before, "copied", "", -1, false)
				drillSequenceRefused(t, id, result, err, "cancelled")
			case "ended_after_copy":
				drillSequenceDurable(t, r, root, before, "verified", "", -1, false)
				drillAssert(t, lastRead.armed, "last read fixture did not reach verified directory sync")
				drillSequenceRefused(t, id, result, err, "cancelled")
				drillAssert(t, lastRead.reads == lastRead.endAt, "last read fixture ended at the wrong context read")
			case "reservation_refused":
				drillAssert(t, maps.Equal(before, drillSequenceTree(t, root)), "descriptor reservation refusal changed recovery")
				drillAssert(t, id == "", "descriptor reservation refusal returned an identifier")
				drillAssert(t, result == "", "descriptor reservation refusal returned a result")
				drillStorageReason(t, err, "allowance_invalid", "descriptor reservation refusal changed its error")
				drillAssert(t, len(r.stages) == 0, "descriptor reservation refusal reached a stage")
			default:
				drillAssert(t, false, "descriptor row is unknown")
			}
			owned()
			message := "fresh copy did not balance held descriptors"
			if name == "ended_after_copy" {
				message = "ended copy did not balance held descriptors"
			}
			drillCopyAdmissionCheckDescriptors(t, r.c.cfg.Root, fds, message)
		})
	}
}

func TestDrillCopyCloseFailure(t *testing.T) {
	const closeFailurePanic = "close fault left the descriptor unsafe for later tests"
	for _, row := range []struct{ name, reason string }{
		{"published", "copy_io"},
		{"replaced", "record_publish"},
		{"published_ended", "copy_io"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var attempted bool
			// A failed or skipped leaf can strand a file object whose finalizer owns the closed number.
			// Registered first, so it runs last: no later cleanup can end the leaf and drop the panic.
			t.Cleanup(func() {
				if attempted && (t.Failed() || t.Skipped()) {
					panic(closeFailurePanic)
				}
			})
			r, root := drillSequenceStart(t)
			owned := drillSequenceOwnership(t, r.lock)
			before := drillSequenceTree(t, root)
			fds := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
			name := path.Join(drillSequenceID, drillRootRecordName)
			ctx := r.ctx
			var lastRead drillSequenceReadContext
			if row.name == "published_ended" {
				operation, cancel := context.WithCancel(ctx)
				defer cancel()
				lastRead = drillSequenceReadContext{Context: operation, cancel: cancel, endAt: 3}
				ctx = &lastRead
			}
			var replaced unix.Stat_t
			var sampled bool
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
				case "published", "published_ended":
					target = drillSequenceRecordIdentity(t, root, name)
				case "replaced":
					drillAssert(t, sampled, "close fault fixture did not inspect the replaced record before rename")
					target = replaced
				default:
					t.Fatal("close fault row is unknown")
				}
				if row.name == "published_ended" {
					lastRead.armed = true
				}
				drillSequenceCloseRecordFD(t, target, &attempted)
				return nil
			})
			id, result, err := r.c.reserveAndCopyDrillLocked(ctx, r.lock, r.id, r.operation, r.allowance)
			drillAssert(t, attempted, "close fault fixture did not close the identified descriptor")
			if row.name == "published_ended" {
				drillAssert(t, lastRead.armed, "close fault fixture did not arm the last context read")
				drillAssert(t, lastRead.reads > 0, "close fault fixture context was not read after arming")
			}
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

func drillSequenceCloseRecordFD(t *testing.T, identity unix.Stat_t, attempted *bool) {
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
	*attempted = true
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
