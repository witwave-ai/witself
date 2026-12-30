package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

// handOver runs after the stop notification and its receiver have ended.
func handOver(ctx context.Context, stops <-chan os.Signal, host string, execute func(string, []string, []string) error) error {
	stopped := ctx.Err() != nil
	select {
	case <-stops:
		stopped = true
	default:
	}
	if stopped {
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var saved unix.Sigset_t
	if unix.PthreadSigmask(unix.SIG_SETMASK, &unix.Sigset_t{}, &saved) != nil {
		return trust.ReasonHandoverFailed
	}
	defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
	if protectDescriptors(unix.CloseRange) != nil {
		return trust.ReasonHandoverFailed
	}
	if restoreStopDefaults() != nil {
		return trust.ReasonHandoverFailed
	}
	_ = execute(host, os.Args, append(os.Environ(), handoverMarker+"=1"))
	return trust.ReasonHandoverFailed
}

// restoreStopDefaults lets the kernel itself end the process on a stop from here
// on. signal.Stop leaves Go's handler installed, and that handler ends the process
// only by raising the signal again. An execve that kills the thread in between
// would lose the stop.
func restoreStopDefaults() error {
	// Both Linux targets take a kernel action of 32 bytes. Zero is SIG_DFL.
	var action [4]uint64
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if _, _, errno := unix.RawSyscall6(unix.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&action)), 0, 8, 0, 0); errno != 0 {
			return errno
		}
	}
	// A handler runs with all signals blocked. This call returns after every
	// thread has taken it, and so after the handlers that were already running.
	// Only a binary with cgo cannot do this. The released host has none.
	if _, _, errno := syscall.AllThreadsSyscall(unix.SYS_GETPID, 0, 0, 0); errno != 0 && errno != syscall.ENOTSUP {
		return errno
	}
	return nil
}

func protectDescriptors(closeRange func(uint, uint, uint) error) error {
	err := closeRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC)
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fd, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			return err
		}
		if fd > 2 {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
				return err
			}
		}
	}
	return nil
}
