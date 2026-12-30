package hostentry

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// RestoreStopDefaults lets the kernel itself end the process on a stop from here
// on. signal.Stop leaves Go's handler installed, and that handler ends the process
// only by raising the signal again. An execve that kills the thread in between
// would lose the stop.
func RestoreStopDefaults() error {
	// Both Linux targets take a kernel action of 32 bytes. Zero is SIG_DFL.
	var action [4]uint64
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if _, _, errno := unix.RawSyscall6(unix.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&action)), 0, 8, 0, 0); errno != 0 {
			return errno
		}
	}
	// A handler runs with all signals blocked. This call returns after every
	// thread has taken it, and so after the handlers that were already running.
	// This syscall is unavailable with cgo. No released program enables cgo.
	// RestoreStopDefaults is for a process about to be replaced or to exit.
	if _, _, errno := syscall.AllThreadsSyscall(unix.SYS_GETPID, 0, 0, 0); errno != 0 && errno != syscall.ENOTSUP {
		return errno
	}
	return nil
}
