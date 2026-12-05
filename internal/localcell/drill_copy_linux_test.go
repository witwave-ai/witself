package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
		drillCopyLinuxRefused(ctx, t, root, "absent", true, "existing writer created a missing file")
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
		drillCopyLinuxRefused(ctx, t, root, "fifo", false, "planted fifo returned a data handle")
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
	t.Run("lease_cut", func(t *testing.T) {
		dir, root := drillCopyLinuxRoot(t)
		drillCopyLinuxSlot(t, root, "slot", 0)
		lease := leaseTaken(t, leaseHolder(t, "kept", unix.F_RDLCK), filepath.Join(dir, "slot"))
		// The wait starts its pause before it asks whether the operation ended.
		// With the default first pause of one millisecond a stalled goroutine
		// finds both ready, and the pause may win: the end then comes back
		// from the next attempt as a plain context error, not as the typed cut.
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
		f, err := drillCopyOpen(waiting, root, "slot", true)
		if f != nil {
			_ = f.Close()
		}
		var cut *leaseWaitCut
		drillAssert(t, errors.As(err, &cut) && errors.Is(err, context.Canceled), "lease wait lost the typed operation cut")
		drillAssert(t, entered, "lease fixture never entered the operation wait")
		drillAssert(t, f == nil, "lease cut returned a data handle")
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
