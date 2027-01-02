//go:build !windows

package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
func accountProvisionHome(home string) (string, error) {
	home = filepath.Clean(home)
	_, _ = os.Stat(home + "/.") // Mount a dormant automount before its entry is judged.
	return home, nil
}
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
func validateAccountProvisionClosedFileHandle(_ *os.File, _ string, _ os.FileInfo) error {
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

var openAccountProvisionHomeParent = func(path string) (*os.File, error) {
	return os.Open(path + string(filepath.Separator) + ".")
}
var syncAccountProvisionHomeParent = (*os.File).Sync
var accountProvisionDirectoryDevice = func(info os.FileInfo) uint64 {
	return uint64(info.Sys().(*syscall.Stat_t).Dev)
}

// Sync each parent before descending, including the parent of a directory
// that a previous attempt may have created without syncing it.
func ensureAccountProvisionHome(directory string) (err error) {
	// Entering the directory mounts a dormant automount: its entry alone would
	// have the device of the parent, whose flush such a file system refuses.
	info, err := os.Stat(directory + "/.")
	exists := err == nil && info.IsDir()
	if !exists && !errors.Is(err, os.ErrNotExist) {
		return ErrAccountProvisionJournalStorage
	}

	parent := filepath.Dir(directory)
	if exists {
		if directory == string(filepath.Separator) {
			return nil
		}
		parent = directory + "/.." // Let the kernel resolve links before "..".
	} else if parent != directory && ensureAccountProvisionHome(parent) != nil {
		return ErrAccountProvisionJournalStorage
	}
	file, err := openAccountProvisionHomeParent(parent)
	if err != nil {
		if exists && errors.Is(err, os.ErrPermission) {
			return nil
		}
		return ErrAccountProvisionJournalStorage
	}
	defer func() {
		if closeErr := file.Close(); err == nil && closeErr != nil {
			err = ErrAccountProvisionJournalStorage
		}
	}()
	if exists {
		parentInfo, err := file.Stat()
		if err != nil {
			return ErrAccountProvisionJournalStorage
		}
		if accountProvisionDirectoryDevice(info) != accountProvisionDirectoryDevice(parentInfo) {
			return nil
		}
	} else if os.Mkdir(directory, 0o700) != nil {
		if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
			return ErrAccountProvisionJournalStorage
		}
	}
	if syncAccountProvisionHomeParent(file) != nil {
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
