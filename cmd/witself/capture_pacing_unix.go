//go:build !windows

package main

import "os"

func lstatCapturePacing(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}
