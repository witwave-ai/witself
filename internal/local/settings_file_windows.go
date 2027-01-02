//go:build windows

package local

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// The Windows half of the seam for config.json, the saved token and a recovery
// file that the person names. This program did not make all of their folders.

// keepsPrivateFiles says whether a new file in the folder can have an access
// list of its own: the folder is no link and lies on a local NTFS volume.
func keepsPrivateFiles(directory string) bool {
	pin, err := openAccountProvisionDirectoryPin(directory, false)
	if err != nil {
		return false
	}
	defer func() { _ = pin.file.Close() }()
	_, err = accountProvisionNTFSVolume(pin.file)
	return err == nil
}

// keepFileOwner has nothing to do: the access list of a new file names its person.
func keepFileOwner(*os.File, os.FileInfo) {}

// makeTokenFolders makes the missing ones of tokens, accounts and the folder of
// the account private, because signup checks them. Where Windows refuses that,
// such as on a volume without access lists, they are ordinary folders.
func makeTokenFolders(directory string) error {
	accounts := filepath.Dir(directory)
	for _, path := range []string{filepath.Dir(accounts), accounts, directory} {
		if err := makePrivateStoreDirectory(path); err != nil && !errors.Is(err, os.ErrExist) {
			break
		}
	}
	return os.MkdirAll(directory, 0o700)
}

// openSettingsFile follows a link as os.Open does. It shares deletion, so that
// another command can replace the file meanwhile.
func openSettingsFile(path string) (*os.File, error) {
	pointer, err := windows.UTF16PtrFromString(path)
	handle := windows.InvalidHandle
	if err == nil {
		handle, err = windows.CreateFile(pointer, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// closedStoreFile is privateStoreFile with the weaker rule for a file that this
// program did not just make.
func closedStoreFile(path string, info os.FileInfo) bool {
	file, err := openPrivateStoreObject(path, privateStoreCheckAccess)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	return validateAccountProvisionClosedFileHandle(file, path, info) == nil
}

// checkRecoveryFolders does not compare texts as on Unix: the typed path can have
// other letter case and short names.
func checkRecoveryFolders(directory string) error {
	folders, err := pinRecoveryFolders(directory)
	if err != nil {
		return err
	}
	return folders.close()
}

// pinRecoveryFolders opens the folder and each one above it up to the drive, and
// refuses a link or junction. Nobody can replace one of them until they close.
func pinRecoveryFolders(directory string) (*accountProvisionDirectoryPins, error) {
	folders := &accountProvisionDirectoryPins{}
	var err error
	for path, below := directory, ""; err == nil && path != below; path, below = filepath.Dir(path), path {
		var pin accountProvisionDirectoryPin
		if pin, err = openAccountProvisionDirectoryPin(path, false); err == nil {
			folders.directories = append(folders.directories, pin)
		}
	}
	// A folder above could have been a link when the one below was opened.
	for _, pin := range folders.directories {
		err = errors.Join(err, validateAccountProvisionDirectoryPin(pin))
	}
	if err != nil {
		_ = folders.close()
		return nil, err
	}
	return folders, nil
}
