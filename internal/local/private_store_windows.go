//go:build windows

package local

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"golang.org/x/sys/windows"
)

// The Windows half of the seam for the key store and the secret journal. Go
// reports 0777 and 0666 here, so the access list of the open object decides: only
// the user, SYSTEM and Administrators, and nothing inherited, as for signup.

const (
	privateStoreCheckAccess = windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES
	privateStoreRetryDelay  = 25 * time.Millisecond
	privateStoreRetryLimit  = 2 * time.Second
	maxLeftoverStoreEntries = 1000
)

// openPrivateStoreObject opens the named object itself, never a link's target.
// It shares deletion: otherwise a reader would keep another process from
// removing or replacing the name that it reads.
func openPrivateStoreObject(path string, access uint32) (*os.File, error) {
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(pointer, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func openPrivateStoreFile(path string) (*os.File, error) {
	return openPrivateStoreObject(path, windows.GENERIC_READ)
}
func openPrivateStoreLock(path string) (*os.File, error) {
	return openPrivateStoreObject(path, windows.GENERIC_READ|windows.GENERIC_WRITE)
}

func privateStoreFile(path string, info os.FileInfo) bool {
	return privateStoreObject(path, info, false)
}
func privateStoreDirectory(path string, info os.FileInfo) bool {
	return privateStoreObject(path, info, true)
}

// privateStoreObject compares info with the open object at once. That also
// fixes the identity of info: Go reads the identity behind an os.Lstat result
// at its first comparison, and a late first comparison describes whatever has
// taken the name by then. So check every os.Lstat result directly.
func privateStoreObject(path string, info os.FileInfo, directory bool) bool {
	file, err := openPrivateStoreObject(path, privateStoreCheckAccess)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	return validateAccountProvisionWindowsPrivateHandle(file, path, info, directory) == nil
}

// checkPrivateStoreVolume refuses all but a local NTFS volume; its flush asks.
// Without access lists a new file is not private, and it would stay behind.
func checkPrivateStoreVolume(path string) error { return syncAccountProvisionJournalDirectory(path) }

// makePrivateStoreHome refuses a home that is a link, has no drive letter or is
// off a local NTFS volume, before any private folder is made in it.
func makePrivateStoreHome(home string) error {
	if _, err := accountProvisionHome(home); err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return checkPrivateStoreVolume(home)
}

// The handle of the creation does not share deletion, so it is closed at once.
func makePrivateStoreDirectory(path string) error {
	directory, err := createAccountProvisionWindowsPrivateDirectory(path)
	if err != nil {
		return err
	}
	return directory.Close()
}

// restrictPrivateStoreDirectory is the chmod of a folder below keys or journal,
// where earlier releases left folders with inherited rights. It sets the list
// through the handle it checked; SetSecurityInfo and SetNamedSecurityInfo would
// change what lies below as well. A link, a folder of somebody else and one with
// a file or a link below it stay as they are, and the check that follows every
// call refuses them.
func restrictPrivateStoreDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil || privateStoreDirectory(path, info) {
		return err
	}
	directory, err := openPrivateStoreObject(path, privateStoreCheckAccess|windows.WRITE_DAC)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if !trustedStoreDirectory(directory, info) || !leftoverStoreDirectory(path) {
		return nil
	}
	descriptor, err := accountProvisionWindowsDescriptor()
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(descriptor)
	return windows.SetKernelObjectSecurity(windows.Handle(directory.Fd()),
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, descriptor)
}

// trustedStoreDirectory says whether the open object is the real folder of info,
// still has its name, and belongs to the user, SYSTEM or Administrators.
func trustedStoreDirectory(directory *os.File, info os.FileInfo) bool {
	defer runtime.KeepAlive(directory)
	if validateAccountProvisionDirectoryPin(accountProvisionDirectoryPin{path: directory.Name(), file: directory, info: info}) != nil {
		return false
	}
	user, userErr := accountProvisionWindowsUser()
	principals, principalsErr := accountProvisionWindowsPrincipals(user)
	descriptor, err := windows.GetSecurityInfo(windows.Handle(directory.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if userErr != nil || principalsErr != nil || err != nil {
		return false
	}
	owner, _, err := descriptor.Owner()
	return err == nil && owner != nil && slices.ContainsFunc(principals, owner.Equals)
}

// leftoverStoreDirectory says whether path and all below it are real folders of
// a trusted owner. Earlier releases left such folders without a record. One file,
// one link or a tree beyond the bound, and the answer is no.
func leftoverStoreDirectory(path string) bool {
	left := maxLeftoverStoreEntries
	return leftoverStoreTree(path, &left)
}

func leftoverStoreTree(path string, left *int) bool {
	directory, err := openPrivateStoreObject(path, privateStoreCheckAccess|windows.FILE_LIST_DIRECTORY)
	if err != nil {
		return false
	}
	defer func() { _ = directory.Close() }()
	info, err := directory.Stat()
	if err != nil || !trustedStoreDirectory(directory, info) {
		return false
	}
	names, err := directory.Readdirnames(*left + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(names) > *left {
		return false
	}
	*left -= len(names)
	return !slices.ContainsFunc(names, func(name string) bool {
		return !leftoverStoreTree(filepath.Join(path, name), left)
	})
}

// os.Root asks for the POSIX form of the rename, which works while readers that
// share deletion hold the old file. os.Rename does not.
func replacePrivateStoreFile(temporary, path string) error {
	directory, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return retryPrivateStoreChange(func() error {
		return directory.Rename(filepath.Base(temporary), filepath.Base(path))
	})
}

// Another process that flushes the same folder does not share its deletion.
func removePrivateStoreDirectory(path string) error {
	return retryPrivateStoreChange(func() error { return os.Remove(path) })
}

// retryPrivateStoreChange gives a handle that does not share deletion, such as
// one of os.Open, a short time to close. Any other error returns at once.
func retryPrivateStoreChange(change func() error) error {
	deadline := time.Now().Add(privateStoreRetryLimit)
	for {
		err := change()
		busy := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
		if !busy || time.Now().After(deadline) {
			return err
		}
		time.Sleep(privateStoreRetryDelay)
	}
}

func isDirectoryNotEmpty(err error) bool { return errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) }
