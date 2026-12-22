package trust

import (
	"os"
	"syscall"
)

func openTrustInput(path string) (*os.File, error) { return os.Open(path) }

func trustInputSafe(info os.FileInfo) bool {
	if info == nil || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && attributes != nil && attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
