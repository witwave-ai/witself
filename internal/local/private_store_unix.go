//go:build !windows

package local

import (
	"errors"
	"os"
	"syscall"
)

// The POSIX half of the seam for the key store and the secret journal. Modes
// decide here; the path of a checked object is needed on Windows only.

func privateStoreFile(_ string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm() == 0o600
}

func privateStoreDirectory(_ string, info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm() == 0o700
}

func makePrivateStoreHome(home string) error               { return os.MkdirAll(home, 0o700) }
func checkPrivateStoreVolume(_ string) error               { return nil }
func makePrivateStoreDirectory(path string) error          { return os.Mkdir(path, 0o700) }
func restrictPrivateStoreDirectory(path string) error      { return os.Chmod(path, 0o700) }
func removePrivateStoreDirectory(path string) error        { return os.Remove(path) }
func leftoverStoreDirectory(_ string) bool                 { return false }
func openPrivateStoreFile(path string) (*os.File, error)   { return os.Open(path) }
func replacePrivateStoreFile(temporary, path string) error { return os.Rename(temporary, path) }
func openPrivateStoreLock(path string) (*os.File, error) {
	file, _, err := openLocalLockFileNoFollow(path, false)
	return file, err
}

func isDirectoryNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}
