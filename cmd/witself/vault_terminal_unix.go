//go:build !windows

package main

import (
	"os"

	"github.com/charmbracelet/x/term"
)

// openTerminalFiles opens the controlling terminal to read from and to write to.
func openTerminalFiles() (in, out *os.File, err error) {
	file, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	return file, file, err
}

// readHiddenLine reads one line without showing it.
func readHiddenLine(in *os.File) ([]byte, error) { return term.ReadPassword(in.Fd()) }
