package memorycurator

import (
	"errors"
	"os"
	"runtime"
)

// Windows access is controlled by ACLs. Go's read-only projection cannot
// establish Unix permissions. Callers still validate file type and identity.
func fileModeMatchesPlatform(platform string, mode, expected os.FileMode) bool {
	return platform == "windows" || mode.Perm() == expected.Perm()
}

func privateFileModeForPlatform(platform string, mode os.FileMode) bool {
	return fileModeMatchesPlatform(platform, mode&0o077, 0)
}

func syncDirectory(path string) error {
	// Automation may have no wake directory or no previous state to restore.
	err := syncDirectoryForPlatform(runtime.GOOS, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func syncDirectoryForPlatform(platform, path string) error {
	if platform == "windows" {
		return nil // File data is flushed; directory fsync has no portable Windows API.
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}
