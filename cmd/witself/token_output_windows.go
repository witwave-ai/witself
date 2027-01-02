//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

// askTokenOutput opens an existing file and changes nothing in it. What a folder
// allows, only the write can say.
func askTokenOutput(out string, absent bool) error {
	if absent {
		info, err := os.Stat(filepath.Dir(out))
		if err == nil && !info.IsDir() {
			err = &os.PathError{Op: "open", Path: out, Err: syscall.ENOTDIR}
		}
		return err
	}
	file, err := os.OpenFile(out, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return file.Close()
}
