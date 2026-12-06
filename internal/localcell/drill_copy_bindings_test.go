//go:build linux || windows

package localcell

import (
	"errors"
	"maps"
	"os"
	"runtime"
	"syscall"
	"testing"
)

func drillCopyWindowsRenamePinned(err error) bool {
	// NTFS can report access denied (5) or sharing violation (32) for an open handle.
	return errors.Is(err, syscall.Errno(5)) || errors.Is(err, syscall.Errno(32))
}

func TestDrillCopyBindings(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		moveDrill    bool
		moveClone    bool
		afterCopied  bool
	}{
		{name: "source_digest", reason: "source_changed"},
		{name: "clone_before_run", reason: "target_moved", moveClone: true},
		{name: "drill_before_run", reason: "target_moved", moveDrill: true},
		{name: "clone_after_copied", reason: "target_moved", moveClone: true, afterCopied: true},
		{name: "drill_after_copied", reason: "target_moved", moveDrill: true, afterCopied: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			kept := drillCopyTestTree(t, s.source)
			want := s.record
			var reads, writes, syncs int
			var flipped bool
			drillCopySeam(t, &drillCopyWriteAt, func(f *os.File, data []byte, off int64) (int, error) {
				writes++
				return f.WriteAt(data, off)
			})
			var pinned bool
			move := func() {
				root, name := s.drill, drillReserveClone
				if row.moveDrill {
					root, name = s.recovery, s.record.DrillID
				}
				err := root.Rename(name, "aside")
				if pinned = row.moveDrill && runtime.GOOS == "windows"; pinned {
					// NTFS moves no directory while a handle below it is open, and the
					// copy holds the clone: there the file system keeps this binding.
					drillAssert(t, drillCopyWindowsRenamePinned(err), "binding fixture did not get a pinned-directory rename refusal")
					return
				}
				drillAssert(t, err == nil, "binding fixture did not move the bound directory")
				drillAssert(t, root.Mkdir(name, 0o700) == nil, "binding fixture did not replace the bound directory")
			}
			switch {
			case row.afterCopied:
				want.State = "copied"
				r.on["copy_copied"] = move
			case row.moveClone || row.moveDrill:
				move()
			default:
				drillCopySeam(t, &drillCopyReadAt, func(f *os.File, data []byte, off int64) (int, error) {
					n, err := f.ReadAt(data, off)
					reads++
					if n > 0 && reads == 1 {
						data[0] ^= 1
						flipped = true
					}
					return n, err
				})
				sync := drillCopyWriterSync
				drillCopySeam(t, &drillCopyWriterSync, func(f *os.File) error {
					syncs++
					return sync(f)
				})
			}

			result, err := r.c.runDrillCopy(r.ctx, s)
			if pinned {
				want.State = "verified"
				drillAssert(t, err == nil && result == checkpointIntegrityVerified, "copy refused a drill directory the file system kept in place")
				drillCopyAssertRecord(t, s, want)
				return
			}
			switch {
			case row.afterCopied:
				drillAssert(t, r.stages["copy_copied"] == 1 && writes > 0, "late binding fixture did not reach copied")
				drillAssert(t, r.stages["copy_proved"] == 0, "late binding refusal let the independent proof finish")
			case row.moveClone || row.moveDrill:
				drillAssert(t, writes == 0, "initial binding refusal reached a payload write")
			default:
				drillAssert(t, r.stages["copy_copied"] == 0, "copy published copied after the transfer digest differed")
				drillAssert(t, reads > 0 && writes > 0, "digest fixture did not exercise the transfer")
				drillAssert(t, flipped, "digest fixture did not flip a source byte")
				drillAssert(t, syncs == 0, "copy synced a slot before checking the transfer digest")
			}
			drillAssert(t, result == "", "copy binding refusal returned a result")
			drillCopyRefusal(t, err, row.reason)
			drillCopyAssertRecord(t, s, want)
			drillAssert(t, maps.Equal(kept, drillCopyTestTree(t, s.source)), "copy binding refusal changed the kept checkpoint")
		})
	}
}
