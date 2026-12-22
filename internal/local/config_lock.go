package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const configLockFile = "config.lock"

var configLockWait = 10 * time.Second

// ErrSettingsLock marks a refusal to proceed without the settings lock.
var ErrSettingsLock = errors.New("the settings lock")

// A recovery code may already be spent. Saves without a resumable record
// must still proceed if the settings lock fails.
func lockConfig(createHome bool) func() {
	unlock, err := requireConfigLock(createHome)
	if err != nil {
		return func() {}
	}
	return unlock
}

// requireConfigLock serializes the whole read-modify-write, including related
// token changes. Take existing journal locks first. Never wait for one here.
func requireConfigLock(createHome bool) (func(), error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	lockPath := filepath.Join(dir, configLockFile)
	unavailable := func(cause error) error {
		//nolint:revive,staticcheck // Keep the final period on the user-facing retry instruction.
		return fmt.Errorf("%w cannot be opened: %s: %w; nothing was deleted. If no witself command is running, remove that file and try again.", ErrSettingsLock, lockPath, cause)
	}
	// Only Save and Delete can write a first config in a missing home.
	if createHome {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, unavailable(err)
		}
	}
	// Follow directory links as config.json does, but never a lock-file link.
	file, _, err := openLocalLockFileNoFollow(lockPath, true)
	if err != nil {
		return nil, unavailable(err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		_ = file.Close()
		return nil, unavailable(err)
	}

	deadline := time.Now().Add(configLockWait)
	delay := time.Millisecond
	for {
		locked, err := tryLockLocalFile(file)
		if locked {
			return func() {
				_ = unlockLocalFile(file)
				_ = file.Close()
			}, nil
		}
		left := time.Until(deadline)
		if err != nil || left <= 0 {
			_ = file.Close()
			if err != nil {
				return nil, unavailable(err)
			}
			//nolint:revive,staticcheck // Keep the final period on the user-facing retry instruction.
			return nil, fmt.Errorf("another witself command holds %w; nothing was deleted. Try again.", ErrSettingsLock)
		}
		time.Sleep(min(delay, left))
		delay = min(2*delay, 50*time.Millisecond)
	}
}
