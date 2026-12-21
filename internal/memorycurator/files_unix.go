//go:build !windows

package memorycurator

import "os"

func lstatCuratorFile(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

func regularCuratorFile(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}
