//go:build !windows

// Package processtree starts a client and ends it together with what it started.
package processtree

import (
	"context"
	"os/exec"
)

// CommandContext is exec.CommandContext here: a stop ends the program itself.
func CommandContext(ctx context.Context, program string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, program, args...)
}
