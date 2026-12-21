//go:build !windows

package legacyrunnercleanup

import "os"

func lstatMarkerFile(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

func plainMarkerEntry(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink == 0
}
