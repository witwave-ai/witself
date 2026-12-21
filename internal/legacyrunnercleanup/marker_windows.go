package legacyrunnercleanup

import (
	"os"
	"syscall"
)

// Windows Lstat can defer the file ID lookup until SameFile. Stat a
// no-follow handle so a later rename cannot change the observed identity.
func lstatMarkerFile(path string) (os.FileInfo, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return file.Stat()
}

func plainMarkerEntry(info os.FileInfo) bool {
	// Reparse points can look like ordinary files and directories.
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && attributes != nil && attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
