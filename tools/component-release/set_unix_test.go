//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSetInputFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	commandFileCheck(t, syscall.Mkfifo(path, 0600))
	if _, _, ok := readBoundedInput(path, 1<<20); ok {
		t.Fatal("named pipe accepted as a regular input")
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatal("input pipe changed")
	}
}
