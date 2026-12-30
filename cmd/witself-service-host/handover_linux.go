package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell/hostentry"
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
	if hostentry.RestoreStopDefaults() != nil {
		return trust.ReasonHandoverFailed
	}
	_ = execute(host, os.Args, append(os.Environ(), handoverMarker+"=1"))
	return trust.ReasonHandoverFailed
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
