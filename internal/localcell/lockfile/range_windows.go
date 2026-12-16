//go:build windows

package lockfile

import (
	"os"
	"syscall"
	"unsafe"
)

const (
	windowsRangeFailImmediately = 0x00000001
	windowsRangeExclusive       = 0x00000002
	windowsRangeLockViolation   = syscall.Errno(33)
)

var (
	windowsRangeKernel32 = syscall.NewLazyDLL("kernel32.dll")
	windowsLockFileEx    = windowsRangeKernel32.NewProc("LockFileEx")
	windowsUnlockFileEx  = windowsRangeKernel32.NewProc("UnlockFileEx")
)

func lockWindowsRange(file *os.File) error {
	return callWindowsRange(file, true)
}

func unlockWindowsRange(file *os.File) error {
	return callWindowsRange(file, false)
}

// The caller holds a validated synchronous file through acquisition and release.
func callWindowsRange(file *os.File, acquiring bool) error {
	if file == nil {
		return ErrUnsafe
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return ErrUnsafe
	}
	proc := windowsUnlockFileEx
	if acquiring {
		proc = windowsLockFileEx
	}
	if proc.Find() != nil {
		return ErrUnsafe
	}

	result := ErrUnsafe
	if err := conn.Control(func(handle uintptr) {
		var offset syscall.Overlapped
		var ok uintptr
		var lastErr error
		// LazyProc.Call keeps the pointer alive when converted in the call arguments.
		if acquiring {
			ok, _, lastErr = proc.Call(handle, windowsRangeExclusive|windowsRangeFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
		} else {
			ok, _, lastErr = proc.Call(handle, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
		}
		result = windowsRangeResult(uint32(ok), lastErr, acquiring)
	}); err != nil {
		return ErrUnsafe
	}
	return result
}

func windowsRangeResult(ok uint32, lastErr error, acquiring bool) error {
	if ok != 0 {
		return nil
	}
	if acquiring && lastErr == windowsRangeLockViolation {
		return ErrBusy
	}
	return ErrUnsafe
}
