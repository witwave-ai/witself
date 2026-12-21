package memorycurator

import (
	"os"
	"syscall"
)

func regularCuratorFile(info os.FileInfo) bool {
	// Some reparse tags still project a regular Go file mode.
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return info.Mode().IsRegular() && ok && attributes != nil && attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
