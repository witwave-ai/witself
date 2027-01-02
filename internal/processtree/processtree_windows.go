//go:build windows

// Package processtree starts a client and ends it together with what it started.
package processtree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

const endTimeout = 5 * time.Second

// CommandContext is exec.CommandContext for a client that npm can have installed
// as a .cmd file, which starts the real program: the arguments arrive unchanged,
// and the end of ctx ends also everything that the program started.
func CommandContext(ctx context.Context, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	useBatchCommandLine(cmd, args)
	cmd.Cancel = func() error {
		// The full path keeps a taskkill.exe in PATH or in the current folder out.
		system, err := windows.GetSystemDirectory()
		if err != nil {
			return cmd.Process.Kill()
		}
		return endTree(cmd.Process, filepath.Join(system, "taskkill.exe"), endTimeout)
	}
	return cmd
}

// endTree ends the process and everything it started. The process itself ends
// also when taskkill fails or takes too long.
func endTree(process *os.Process, taskkill string, timeout time.Duration) error {
	// Until the handle is closed, Windows gives the number to no other program.
	err := process.WithHandle(func(uintptr) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		_ = exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(process.Pid)).Run()
	})
	if err != nil {
		return os.ErrProcessDone // it ended by itself, which is no error
	}
	_ = process.Kill()
	return nil
}
