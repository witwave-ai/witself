//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/unix"
)

// askTokenOutput asks for the right to write the file, or to make an absent one.
func askTokenOutput(out string, absent bool) error {
	path, right := out, uint32(unix.W_OK)
	if absent {
		// Not filepath.Dir, which would clean "missing/.." away.
		path, _ = filepath.Split(out)
		path += "."
		if runtime.GOOS == "darwin" {
			// _WRITE_OK of sys/unistd.h. For a folder, W_OK asks macOS for the right
			// to add files and folders, and an access list can allow files alone.
			right = 1 << 10
		}
	}
	// Access asks the kernel, which knows access lists and immutable files. The
	// second question is for a process that runs with another effective user.
	// Where Linux cannot answer it, x/sys looks at the mode alone.
	err := unix.Access(path, right)
	if err == unix.EACCES {
		err = unix.Faccessat(unix.AT_FDCWD, path, right, unix.AT_EACCESS)
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: out, Err: err}
	}
	return nil
}
