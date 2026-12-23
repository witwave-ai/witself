//go:build windows

package dashboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

func releaseRegistryInstance(ctx context.Context, entry RegistryEntry, remove func() error) (bool, error) {
	matched, first := WithRegistryInstance(ctx, entry, remove)
	if !matched || first == nil {
		return matched, first
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	path, err := RegistryPath(entry.AgentID)
	if err != nil || !registryRemoveSharingViolation(path, first) {
		return true, first
	}

	// Give claim waits their own timer even if the caller's Done lags its
	// deadline. WithDeadline defers to the parent for a strictly later time.
	if caller, ok := ctx.Deadline(); ok && caller.Before(deadline) {
		deadline = caller
	}
	retry, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for time.Now().Before(deadline) {
		select {
		case <-retry.Done():
		case <-time.After(min(10*time.Millisecond, time.Until(deadline))):
		}
		// The tick can win a tie or arrive before the deadline timer runs.
		if retry.Err() != nil || !time.Now().Before(deadline) {
			break
		}
		matched, err := WithRegistryInstance(retry, entry, func() error {
			// Reacquiring the lock and rereading may consume the remainder.
			if !time.Now().Before(deadline) {
				return first
			}
			return remove()
		})
		if !matched && err != nil && err == retry.Err() {
			break
		}
		if !matched || !registryRemoveSharingViolation(path, err) {
			return matched, err
		}
	}
	if ctx.Err() == context.Canceled {
		return true, context.Canceled
	}
	return true, first
}

func registryRemoveSharingViolation(path string, err error) bool {
	var pe *os.PathError
	return errors.As(err, &pe) && pe.Op == "remove" && pe.Path == path &&
		errors.Is(pe.Err, windows.ERROR_SHARING_VIOLATION)
}

// lockRegistryClaim takes a blocking exclusive byte-range lock. CreateFile
// opens the final path component itself rather than following a reparse point,
// and omitting FILE_SHARE_DELETE keeps that identity stable for the lifetime of
// the handle. Other dashboard processes may still open the file and block in
// LockFileEx, preserving the Unix flock serialization contract.
func lockRegistryClaim(path string) (func(), error) {
	return lockRegistryClaimContext(context.Background(), path)
}

func lockRegistryClaimContext(ctx context.Context, path string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	pathPointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		pathPointer,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}

	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("dashboard: inspect registry claim lock %s: %w", path, err)
	}
	if information.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("dashboard: registry claim lock %s is a reparse point or directory", path)
	}

	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("dashboard: adopt registry claim lock %s", path)
	}
	overlapped := &windows.Overlapped{}
	for {
		err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			_ = file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := validateLockedRegistryFile(path, file); err != nil {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, overlapped)
		_ = file.Close()
		return nil, err
	}
	return func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, overlapped)
		_ = file.Close()
	}, nil
}

// pidRunning checks a process handle without sending a signal. A zero-timeout
// wait distinguishes a live process from an exited one; access denied still
// proves existence for protected processes, while unexpected probe failures are
// left unknown rather than being misreported as dead.
func pidRunning(pid int) (running, known bool) {
	if pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return false, false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_ACCESS_DENIED):
			return true, true
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
			return false, true
		default:
			return false, false
		}
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	result, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return false, false
	}
	switch result {
	case windows.WAIT_OBJECT_0:
		return false, true
	case uint32(windows.WAIT_TIMEOUT):
		return true, true
	default:
		return false, false
	}
}
