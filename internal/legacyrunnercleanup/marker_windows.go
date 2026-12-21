package legacyrunnercleanup

import (
	"os"
	"syscall"
)

func plainMarkerEntry(info os.FileInfo) bool {
	// Reparse points can look like ordinary files and directories.
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && attributes != nil && attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
