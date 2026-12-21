//go:build !windows

package memorycurator

import "os"

func regularCuratorFile(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}
