//go:build !windows

package local

import (
	"os"
	"path/filepath"
	"syscall"
)

// The POSIX half of the seam for config.json, the saved token and a recovery
// file that the person names. A new file is private by its mode in any folder.

func keepsPrivateFiles(_ string) bool                { return false } // os.CreateTemp is enough.
func makeTokenFolders(directory string) error        { return os.MkdirAll(directory, 0o700) }
func openSettingsFile(path string) (*os.File, error) { return os.Open(path) }
func closedStoreFile(path string, info os.FileInfo) bool {
	return privateStoreFile(path, info)
}

// keepFileOwner gives file the owner and the group of old. Where the system
// refuses that, file stays as it is.
func keepFileOwner(file *os.File, old os.FileInfo) {
	if stat, ok := old.Sys().(*syscall.Stat_t); ok {
		_ = file.Chown(int(stat.Uid), int(stat.Gid))
	}
}

func pinRecoveryFolders(_ string) (*accountProvisionDirectoryPins, error) {
	return &accountProvisionDirectoryPins{}, nil
}

// checkRecoveryFolders refuses a folder whose path leads through a link.
func checkRecoveryFolders(directory string) error {
	resolved, err := filepath.EvalSymlinks(directory)
	if err == nil && filepath.Clean(resolved) != directory {
		return ErrAccountProvisionJournalUnsafe
	}
	return err
}
