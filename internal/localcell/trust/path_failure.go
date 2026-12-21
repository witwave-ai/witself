package trust

import (
	"errors"
	"os"
	"runtime"
	"syscall"
)

// pathFailure classifies a failed observation. Only an error of the system
// itself can pass. Every other one describes the content: a nil error means the
// observation succeeded and its result violated the content check, and os.Root
// reports a link that leaves it without a system error.
func pathFailure(err error, invalid, retry Reason) Reason {
	var system syscall.Errno
	if !errors.As(err, &system) && !errors.Is(err, os.ErrClosed) {
		return invalid
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
		return invalid
	}
	if runtime.GOOS == "windows" {
		// Native equivalents in addition to the errno values used by os.Root.
		const (
			directory           = syscall.Errno(267)  // ERROR_DIRECTORY
			stoppedOnSymlink    = syscall.Errno(681)  // ERROR_STOPPED_ON_SYMLINK
			cantResolveFilename = syscall.Errno(1921) // ERROR_CANT_RESOLVE_FILENAME
		)
		if errors.Is(err, directory) || errors.Is(err, stoppedOnSymlink) || errors.Is(err, cantResolveFilename) {
			return invalid
		}
	}
	return retry
}

// The read-only host start check reports the existing refusal via reasonOf
// (errors.As). Activation needs the retry reason instead. Carry both fixed
// codes across the shared generation reads, never the underlying path error.
type unavailableObservation struct {
	retry, refusal Reason
}

func (e unavailableObservation) Error() string { return e.retry.Error() }
func (e unavailableObservation) Unwrap() error { return e.retry }
func (e unavailableObservation) As(target any) bool {
	if r, ok := target.(*Reason); ok {
		*r = e.refusal
		return true
	}
	return false
}

func activationFailure(err error) error {
	if e, ok := err.(unavailableObservation); ok {
		return e.retry
	}
	return err
}
