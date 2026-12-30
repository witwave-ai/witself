//go:build !windows

package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// These journal-specific seams retain the existing POSIX operations.
type accountProvisionDirectoryPins struct{}

func (*accountProvisionDirectoryPins) close() error { return nil }
func pinAccountProvisionDirectories(_, _ string, _ bool) (*accountProvisionDirectoryPins, error) {
	return &accountProvisionDirectoryPins{}, nil
}
func pinAccountProvisionCredentialDirectories(_, _ string) (*accountProvisionDirectoryPins, error) {
	return &accountProvisionDirectoryPins{}, nil
}
func accountProvisionHome(home string) (string, error) { return home, nil }
func openAccountProvisionPrivateFile(path string, create bool) (*os.File, bool, error) {
	return openLocalLockFileNoFollow(path, create)
}
func createAccountProvisionPrivateTemp(directory, pattern string) (*os.File, error) {
	return os.CreateTemp(directory, pattern)
}
func prepareAccountProvisionPrivateTemp(file *os.File) error { return file.Chmod(0o600) }
func validateAccountProvisionPrivateFileHandle(_ *os.File, _ string, _ os.FileInfo) error {
	return nil
}
func validateAccountProvisionPrivatePath(_ string, _ os.FileInfo) error { return nil }
func removeAccountProvisionPrivateFile(path string, _ os.FileInfo) error {
	return os.Remove(path)
}

// AvailableAccountProvisionName keeps ordinary availability semantics on POSIX.
func AvailableAccountProvisionName(name string) error { return Available(name) }

func accountProvisionJournalDirectories(home, directory string) []string {
	journal := filepath.Join(home, "journal")
	if directory != filepath.Join(journal, "account-provision") {
		return []string{directory}
	}
	return []string{home, journal, directory}
}

func ensureAccountProvisionJournalDirectories(home, directory string) error {
	if err := ensureAccountProvisionHome(home); err != nil {
		return err
	}
	for _, path := range accountProvisionJournalDirectories(home, directory) {
		if err := ensurePrivateProvisionPath(path, path != home); err != nil {
			return err
		}
	}
	return nil
}

// A pre-existing home needs no sync of its parent, which may be inaccessible.
// Sync each missing ancestor as it is created, before creating its child.
func ensureAccountProvisionHome(directory string) error {
	info, err := os.Stat(directory)
	if err == nil && info.IsDir() {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return ErrAccountProvisionJournalStorage
	}

	// Retain the path as MkdirAll does, including any symlink/.. pairs.
	path := strings.TrimRight(directory, string(filepath.Separator))
	parent := "."
	if separator := strings.LastIndexByte(path, filepath.Separator); separator >= 0 {
		parent = path[:separator+1]
	}
	if err := ensureAccountProvisionHome(parent); err != nil {
		return err
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
			return ErrAccountProvisionJournalStorage
		}
		return nil
	}
	if syncAccountProvisionParentDirectory(parent) != nil {
		return ErrAccountProvisionJournalStorage
	}
	return nil
}

func ensurePrivateProvisionPath(path string, syncExisting bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		mkdirErr := os.Mkdir(path, 0o700)
		if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
			return ErrAccountProvisionJournalStorage
		}
		syncExisting = syncExisting || mkdirErr == nil
		info, err = os.Lstat(path)
	}
	if err != nil {
		return ErrAccountProvisionJournalStorage
	}
	if !privateAccountProvisionJournalDirectory(info) {
		return ErrAccountProvisionJournalUnsafe
	}
	if syncExisting && syncAccountProvisionParentDirectory(filepath.Dir(path)) != nil {
		return ErrAccountProvisionJournalStorage
	}
	return nil
}

func validateAccountProvisionJournalDirectories(home, directory string) error {
	for _, path := range accountProvisionJournalDirectories(home, directory) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !privateAccountProvisionJournalDirectory(info) {
			return ErrAccountProvisionJournalUnsafe
		}
	}
	return nil
}

func privateAccountProvisionJournalDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&os.ModeSymlink == 0 &&
		info.Mode().Perm() == 0o700
}

func privateRegularAccountProvisionJournalFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 &&
		info.Mode().Perm() == 0o600
}

func syncAccountProvisionJournalDirectory(directory string) error {
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		_ = dir.Close()
		return err
	}
	return dir.Close()
}

var syncAccountProvisionParentDirectory = syncAccountProvisionJournalDirectory

func ensurePrivateProvisionDirectory(home, directory string) error {
	relative, err := filepath.Rel(home, directory)
	if err != nil || relative == "." || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ErrAccountProvisionJournalUnsafe
	}
	current := home
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		if err := ensurePrivateProvisionPath(current, true); err != nil {
			return err
		}
	}
	return nil
}

func syncAccountProvisionLockPublication(file *os.File, directory string, created bool) error {
	if !created {
		return nil
	}
	if err := file.Sync(); err != nil {
		return ErrAccountProvisionJournalStorage
	}
	if err := syncAccountProvisionJournalDirectory(directory); err != nil {
		return ErrAccountProvisionJournalStorage
	}
	return nil
}
