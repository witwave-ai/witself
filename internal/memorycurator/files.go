package memorycurator

import (
	"errors"
	"fmt"
	"io"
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

// readPrivateFile binds the read to the regular file observed by lstatCuratorFile.
func readPrivateFile(path, kind string, named os.FileInfo) ([]byte, error) {
	if !regularCuratorFile(named) {
		return nil, fmt.Errorf("%s %s is not a regular file", kind, path)
	}
	if !privateFileModeForPlatform(runtime.GOOS, named.Mode()) {
		return nil, fmt.Errorf("%s %s is accessible by group or other users", kind, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !regularCuratorFile(opened) || !os.SameFile(named, opened) || !privateFileModeForPlatform(runtime.GOOS, opened.Mode()) {
		return nil, fmt.Errorf("%s %s changed while opening", kind, path)
	}
	return io.ReadAll(file)
}

func syncDirectory(path string) error {
	// Automation may have no wake directory or no previous state to restore.
	return flushDirectory(runtime.GOOS, path, true)
}

func syncDirectoryForPlatform(platform, path string) error {
	return flushDirectory(platform, path, false)
}

var syncOpenedDirectory = (*os.File).Sync

func flushDirectory(platform, path string, allowMissing bool) error {
	if platform == "windows" {
		return nil // File data is flushed; directory fsync has no portable Windows API.
	}
	directory, err := os.Open(path)
	if allowMissing && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return syncOpenedDirectory(directory)
}
