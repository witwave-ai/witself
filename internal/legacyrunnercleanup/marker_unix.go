//go:build !windows

package legacyrunnercleanup

import "os"

func plainMarkerEntry(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink == 0
}
