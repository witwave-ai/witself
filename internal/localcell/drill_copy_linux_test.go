package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDrillCopyLinux(t *testing.T) {
	drillAssert(t, drillCopySupported, "Linux adapter did not advertise copy support")
	ctx := context.Background()
	t.Run("in_place", func(t *testing.T) {
		_, root := drillCopyLinuxRoot(t)
		const size = 64<<10 + 19
		anchor := drillCopyLinuxSlot(t, root, "slot", size)
		writer, err := drillCopyOpen(ctx, root, "slot", true)
		drillAssert(t, err == nil && writer != nil, "existing slot writer open failed")
		defer func() { _ = writer.Close() }()
		info, err := writer.Stat()
		drillAssert(t, err == nil && info.Size() == size, "reserved writer length changed before writing")
		drillAssert(t, drillPlatformVerify(anchor, size) == nil, "reserved allocation changed before writing")
		drillAssert(t, drillReserveSame(anchor, info, err), "reserved writer identity changed")
		payload := bytes.Repeat([]byte{31}, size)
		n, err := writer.WriteAt(payload, 0)
		drillAssert(t, err == nil && n == size && writer.Sync() == nil, "positional fixture write or sync failed")
		read, err := drillCopyOpen(ctx, root, "slot", false)
		drillAssert(t, err == nil && read != nil, "written slot reopen failed")
		defer func() { _ = read.Close() }()
		info, err = read.Stat()
		drillAssert(t, drillReserveSame(writer, info, err), "reopened writer identity differs")
		drillAssert(t, writer.Close() == nil, "existing slot writer close failed")
		data, err := io.ReadAll(read)
		drillAssert(t, err == nil && bytes.Equal(data, payload), "reopened slot bytes differed")
		drillAssert(t, drillPlatformVerify(read, size) == nil, "reopened slot allocation proof failed")
	})
	t.Run("missing", func(t *testing.T) {
		_, root := drillCopyLinuxRoot(t)
		f, openErr := drillCopyOpen(ctx, root, "absent", true)
		if f != nil {
			_ = f.Close()
		}
		drillAssert(t, f == nil, "existing writer created a missing file")
		drillAssert(t, errors.Is(openErr, fs.ErrNotExist), "missing slot did not return a not-exist error")
		names, err := drillRootNames(root)
		drillAssert(t, err == nil && len(names) == 0, "missing fixture name appeared")
	})
	t.Run("link", func(t *testing.T) {
		for _, row := range []struct{ name, part, target, open string }{
			{"final", "link", "private/slot", "link"},
			{"intermediate", "link", "private", "link/slot"},
		} {
			t.Run(row.name, func(t *testing.T) {
				_, root := drillCopyLinuxRoot(t)
				drillAssert(t, drillPlatformMkdir(nil, root, root, "", "private") == nil, "link referent directory creation failed")
				safe := drillCopyLinuxSlot(t, root, "private/slot", 4096)
				drillAssert(t, root.Symlink(row.target, row.part) == nil, "fixture symbolic link creation failed")
				drillCopyLinuxRefused(ctx, t, root, row.open, true, "planted symbolic link returned a writer")
				var data [1]byte
				n, err := safe.ReadAt(data[:], 0)
				drillAssert(t, err == nil && n == 1 && data[0] == 0, "symbolic link referent bytes changed")
				drillAssert(t, drillPlatformVerify(safe, 4096) == nil, "symbolic link referent allocation changed")
			})
		}
	})
	t.Run("special", func(t *testing.T) {
		dir, root := drillCopyLinuxRoot(t)
		drillAssert(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600) == nil, "fixture fifo creation failed")
		type result struct {
			opened bool
			err    error
		}
		done := make(chan result, 1)
		go func() {
			f, err := drillCopyOpen(ctx, root, "fifo", false)
			if f != nil {
				_ = f.Close()
			}
			done <- result{f != nil, err}
		}()
		bound := 10 * leaseWait.longest
		select {
		case got := <-done:
			drillAssert(t, !got.opened, "planted fifo returned a data handle")
			drillAssert(t, errors.Is(got.err, unix.EINVAL), "planted fifo was not refused as irregular")
		case <-time.After(bound):
			// Hold both ends open so a blocking read-open can finish even
			// if its goroutine has yet to enter the system call.
			wake, err := root.OpenFile("fifo", os.O_RDWR|unix.O_NONBLOCK, 0)
			drillAssert(t, err == nil, "cannot release the blocked FIFO fixture open")
			defer func() { _ = wake.Close() }()
			select {
			case <-done:
			case <-time.After(bound):
			}
			t.Fatal("drill copy anchor open blocked on the FIFO")
		}
	})
	t.Run("moved", func(t *testing.T) {
		dir, root := drillCopyLinuxRoot(t)
		drillCopyLinuxSlot(t, root, "slot", 0)
		drillCopyLinuxSlot(t, root, "replacement", 0)
		lease := leaseTaken(t, leaseHolder(t, "kept", unix.F_RDLCK), filepath.Join(dir, "slot"))
		swapped := false
		swap := drillCopyLinuxAtWait{Context: ctx, wait: func() {
			if !swapped {
				// Done is evaluated only after the first ordinary open hits the
				// lease, with the metadata anchor still open.
				drillAssert(t, root.Rename("slot", "previous") == nil, "held slot move failed")
				drillAssert(t, root.Rename("replacement", "slot") == nil, "replacement slot move failed")
				swapped = true
			}
		}}
		drillCopyLinuxRefused(swap, t, root, "slot", true, "replacement slot returned a data writer")
		drillAssert(t, swapped, "writer returned before the held swap")
		lease.release()
	})
	t.Run("device", func(t *testing.T) {
		parent := unix.Stat_t{Dev: 17}
		drillAssert(t, drillCopySameDevice(&syscall.Stat_t{Dev: 17}, &parent), "same-device metadata was refused")
		drillAssert(t, !drillCopySameDevice(&syscall.Stat_t{Dev: 19}, &parent), "cross-device metadata was accepted")
		_, root := drillCopyLinuxRoot(t)
		drillAssert(t, root.WriteFile("slot", nil, 0o600) == nil, "same-device fixture creation failed")
		f, err := drillCopyOpen(ctx, root, "slot", false)
		if f != nil {
			defer func() { _ = f.Close() }()
		}
		drillAssert(t, err == nil, "copy adapter refused a file on the held root's device")
		drillAssert(t, f != nil, "same-device copy open returned no handle")
	})
	t.Run("private", func(t *testing.T) {
		_, root := drillCopyLinuxRoot(t)
		drillCopyLinuxSlot(t, root, "slot", 0)
		drillAssert(t, root.Chmod("slot", 0o640) == nil, "nonprivate fixture chmod failed")
		drillCopyLinuxRefused(ctx, t, root, "slot", true, "nonprivate fixture returned a writer")
	})
	t.Run("link_count", func(t *testing.T) {
		_, root := drillCopyLinuxRoot(t)
		original := drillCopyLinuxSlot(t, root, "one", 0)
		drillAssert(t, drillCopySingleLink(original), "single fixture link failed proof")
		drillAssert(t, root.Link("one", "two") == nil, "fixture hard-link creation failed")
		alias, err := drillCopyOpen(ctx, root, "two", false)
		drillAssert(t, err == nil && alias != nil, "hard-link fixture open failed")
		defer func() { _ = alias.Close() }()
		info, err := alias.Stat()
		drillAssert(t, drillReserveSame(original, info, err), "hard-link fixture identities differed")
		drillAssert(t, !drillCopySingleLink(alias), "native hard-link alias count was accepted")
		drillAssert(t, !drillCopySingleLink(original), "native hard-link original count was accepted")
	})
	t.Run("between", func(t *testing.T) {
		between := func(t *testing.T, change func(*os.Root)) (bool, error) {
			t.Helper()
			root, lease := drillCopyLinuxLeasedSlot(t)
			entered := false
			wait := drillCopyLinuxAtWait{Context: ctx, wait: func() {
				if !entered {
					entered = true
					change(root)
					lease.release()
				}
			}}
			return drillCopyLinuxCheckRetry(wait, t, root, &entered)
		}
		t.Run("private", func(t *testing.T) {
			opened, err := between(t, func(root *os.Root) {
				drillAssert(t, root.Chmod("slot", 0o640) == nil, "anchored slot chmod failed")
			})
			drillAssert(t, !opened, "slot made nonprivate between opens returned a writer")
			drillAssert(t, errors.Is(err, unix.EINVAL), "slot made nonprivate between opens was not refused as invalid")
		})
		t.Run("link", func(t *testing.T) {
			opened, err := between(t, func(root *os.Root) {
				drillAssert(t, root.Rename("slot", "previous") == nil, "anchored slot move failed")
				drillAssert(t, root.Symlink("previous", "slot") == nil, "link plant failed")
			})
			drillAssert(t, !opened, "link planted between opens returned a writer")
			drillAssert(t, errors.Is(err, unix.ELOOP), "link planted between opens was not refused as a link")
		})
		t.Run("context", func(t *testing.T) {
			root, lease := drillCopyLinuxLeasedSlot(t)
			entered := false
			wait := drillCopyLinuxEndedAtWait{
				drillCopyLinuxAtWait: drillCopyLinuxAtWait{Context: ctx, wait: func() {
					entered = true
					lease.release()
				}},
				entered: &entered,
			}
			opened, err := drillCopyLinuxCheckRetry(wait, t, root, &entered)
			drillAssert(t, !opened, "retry after the operation ended returned a writer")
			drillAssert(t, errors.Is(err, context.Canceled), "retry after the operation ended lost the context error")
		})
	})
	t.Run("flags", func(t *testing.T) {
		_, root := drillCopyLinuxRoot(t)
		drillCopyLinuxSlot(t, root, "slot", 0)
		for _, row := range []struct {
			write bool
			mode  int
		}{{false, unix.O_RDONLY}, {true, unix.O_WRONLY}} {
			f, err := drillCopyOpen(ctx, root, "slot", row.write)
			drillAssert(t, err == nil, "data descriptor open failed")
			drillAssert(t, f != nil, "data descriptor open returned no handle")
			defer func() { _ = f.Close() }()
			flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
			drillAssert(t, err == nil, "cannot inspect data descriptor access flags")
			drillAssert(t, flags&unix.O_ACCMODE == row.mode, "data descriptor has the wrong access mode")
			flags, err = unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
			drillAssert(t, err == nil, "cannot inspect data descriptor inheritance flag")
			drillAssert(t, flags&unix.FD_CLOEXEC != 0, "data descriptor is inherited across exec")
		}
	})
	t.Run("descriptors", func(t *testing.T) {
		root, _ := drillCopyLinuxLeasedSlot(t)
		replacement := drillCopyLinuxSlot(t, root, "replacement", 0)
		info, err := replacement.Stat()
		drillAssert(t, err == nil, "cannot identify the replacement fixture")
		previousGCPercent := debug.SetGCPercent(-1)
		t.Cleanup(func() { debug.SetGCPercent(previousGCPercent) })
		before := drillCopyLinuxDescriptors(t, info)
		drillAssert(t, before > 0, "descriptor census did not see the held replacement")
		entered := false
		wait := drillCopyLinuxAtWait{Context: ctx, wait: func() {
			if !entered {
				drillAssert(t, root.Rename("slot", "previous") == nil, "held descriptor fixture move failed")
				drillAssert(t, root.Rename("replacement", "slot") == nil, "descriptor replacement fixture move failed")
				entered = true
			}
		}}
		opened, err := drillCopyLinuxCheckRetry(wait, t, root, &entered)
		drillAssert(t, !opened, "descriptor replacement returned a writer")
		drillAssert(t, errors.Is(err, unix.EINVAL), "descriptor replacement was not refused as invalid")
		drillAssert(t, drillCopyLinuxDescriptors(t, info) == before, "refused replacement left a data descriptor open")
	})
	t.Run("group_readable", func(t *testing.T) {
		dir, root := drillCopyLinuxRoot(t)
		slot := drillCopyLinuxSlot(t, root, "slot", 0)
		drillAssert(t, slot.Chmod(0o640) == nil, "cannot make the slot group-readable")
		lease := leaseTaken(t, leaseHolder(t, "lets_go", unix.F_RDLCK), filepath.Join(dir, "slot"))
		f, openErr := drillCopyOpen(ctx, root, "slot", true)
		if f != nil {
			_ = f.Close()
		}
		drillAssert(t, !lease.broken(), "group-readable slot broke the lease before refusal")
		drillAssert(t, f == nil, "group-readable slot returned a writer")
		drillAssert(t, errors.Is(openErr, unix.EINVAL), "group-readable slot was not refused as invalid")
	})
	t.Run("lease_cut", func(t *testing.T) {
		dir, root := drillCopyLinuxRoot(t)
		drillCopyLinuxSlot(t, root, "slot", 0)
		lease := leaseTaken(t, leaseHolder(t, "kept", unix.F_RDLCK), filepath.Join(dir, "slot"))
		// The wait starts its pause before it asks whether the operation ended.
		// With the default first pause of one millisecond a stalled goroutine
		// finds both ready, and the pause may win: the end then comes back
		// from the next attempt as a plain context error, not as the typed cut.
		leaseWait.ceiling = 2 * time.Second
		leaseWait.first = leaseWait.ceiling / 2
		leaseWait.longest = leaseWait.first
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		entered := false
		waiting := drillCopyLinuxAtWait{Context: ctx, wait: func() { entered = true; cancel() }}
		// Keep cancellation independent of the adapter's context threading
		// even if the wait drops the operation context altogether.
		timer := time.AfterFunc(leaseWait.ceiling/2, cancel)
		defer timer.Stop()
		started := time.Now()
		f, err := drillCopyOpen(waiting, root, "slot", true)
		elapsed := time.Since(started)
		if f != nil {
			_ = f.Close()
		}
		var cut *leaseWaitCut
		drillAssert(t, errors.As(err, &cut), "lease wait lost the typed operation cut")
		drillAssert(t, errors.Is(err, context.Canceled), "lease cut lost the cancellation cause")
		drillAssert(t, entered, "lease fixture never entered the operation wait")
		drillAssert(t, f == nil, "lease cut returned a data handle")
		drillAssert(t, elapsed < leaseWait.first, "lease wait slept through its first pause before returning the cut")
		lease.release()
	})
}

type drillCopyLinuxAtWait struct {
	context.Context
	wait func()
}

func (ctx drillCopyLinuxAtWait) Done() <-chan struct{} {
	ctx.wait()
	return ctx.Context.Done()
}

// The retry must check Err even when Done never closes.
type drillCopyLinuxEndedAtWait struct {
	drillCopyLinuxAtWait
	entered *bool
}

func (ctx drillCopyLinuxEndedAtWait) Err() error {
	if *ctx.entered {
		return context.Canceled
	}
	return ctx.Context.Err()
}

func drillCopyLinuxLeasedSlot(t *testing.T) (*os.Root, *writerLease) {
	t.Helper()
	dir, root := drillCopyLinuxRoot(t)
	drillCopyLinuxSlot(t, root, "slot", 0)
	return root, leaseTaken(t, leaseHolder(t, "kept", unix.F_RDLCK), filepath.Join(dir, "slot"))
}

func drillCopyLinuxCheckRetry(ctx context.Context, t *testing.T, root *os.Root, entered *bool) (bool, error) {
	t.Helper()
	f, err := drillCopyOpen(ctx, root, "slot", true)
	if f != nil {
		_ = f.Close()
	}
	drillAssert(t, *entered, "copy open never entered the lease wait")
	return f != nil, err
}

// Count only handles to the replacement, so unrelated descriptors can change.
func drillCopyLinuxDescriptors(t *testing.T, target os.FileInfo) int {
	t.Helper()
	const directory = "/proc/self/fd"
	entries, err := os.ReadDir(directory)
	drillAssert(t, err == nil, "cannot enumerate the fixture process descriptors")
	count := 0
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(directory, entry.Name()))
		// ReadDir closes its own descriptor before returning.
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		drillAssert(t, err == nil, "cannot inspect the fixture process descriptor")
		if os.SameFile(info, target) {
			count++
		}
	}
	return count
}

func drillCopyLinuxRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	dir, volume := t.TempDir(), unix.Statfs_t{}
	drillAssert(t, unix.Statfs(dir, &volume) == nil && volume.Type == unix.EXT4_SUPER_MAGIC, "the reservation rows need an ext4 temporary directory")
	root, err := os.OpenRoot(dir)
	drillAssert(t, err == nil, "cannot hold the drill copy fixture root")
	t.Cleanup(func() { _ = root.Close() })
	return dir, root
}

func drillCopyLinuxSlot(t *testing.T, root *os.Root, name string, size uint64) *os.File {
	t.Helper()
	f, err := drillPlatformCreate(nil, root, root, "", name)
	drillAssert(t, err == nil, "fixture slot creation failed")
	if size != 0 {
		drillAssert(t, drillPlatformAllocate(f, 0, size) == nil, "fixture slot allocation failed")
	}
	drillAssert(t, f.Sync() == nil && f.Close() == nil, "fixture slot sync or close failed")
	f, err = drillCopyOpen(context.Background(), root, name, false)
	drillAssert(t, err == nil && f != nil, "fixture slot read open failed")
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func drillCopyLinuxRefused(ctx context.Context, t *testing.T, root *os.Root, name string, write bool, message string) {
	t.Helper()
	f, err := drillCopyOpen(ctx, root, name, write)
	if f != nil {
		_ = f.Close()
	}
	drillAssert(t, f == nil && err != nil, message)
}
