package localcell

import (
	"context"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const drillCopySupported = true

func drillCopyOpen(ctx context.Context, root *os.Root, name string, write bool) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var opened *os.File
	err := drillPlatformAt(root, name, func(dir int, last string) error {
		fd, err := unix.Openat(dir, last, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		anchor := os.NewFile(uintptr(fd), "drill copy anchor")
		defer func() { _ = anchor.Close() }()
		a, err := anchor.Stat()
		if err != nil || !a.Mode().IsRegular() || a.Mode().Perm()&0o077 != 0 {
			return unix.EINVAL
		}
		var parent unix.Stat_t
		if err := unix.Fstat(dir, &parent); err != nil {
			return err
		}
		stat, ok := a.Sys().(*syscall.Stat_t)
		if !ok || !drillCopySameDevice(stat, &parent) {
			return unix.EXDEV
		}
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_CLOEXEC
		if write {
			flags |= unix.O_WRONLY
		}
		next, err := waitOutLease(ctx, last, func(string) (os.FileInfo, error) {
			return anchor.Stat()
		}, func() (int, error) {
			if err := ctx.Err(); err != nil {
				return -1, err
			}
			return unix.Openat(dir, last, flags, 0)
		})
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(next), "drill copy file")
		b, err := f.Stat()
		if err != nil || !os.SameFile(a, b) || b.Mode().Perm()&0o077 != 0 {
			_ = f.Close()
			return unix.EINVAL
		}
		opened = f
		return nil
	})
	return opened, err
}

func drillCopySingleLink(f *os.File) bool {
	var st unix.Stat_t
	return unix.Fstat(int(f.Fd()), &st) == nil && st.Nlink == 1
}

func drillCopySameDevice(stat *syscall.Stat_t, parent *unix.Stat_t) bool {
	return uint64(stat.Dev) == uint64(parent.Dev)
}
