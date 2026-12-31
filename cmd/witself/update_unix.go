//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	witself "github.com/witwave-ai/witself"
)

// installerOwns recognizes the relative ws link that install.sh makes.
func installerOwns(path string) bool {
	link, err := os.Readlink(filepath.Join(filepath.Dir(path), "ws"))
	return err == nil && link == "witself" && filepath.Base(path) == "witself"
}

func installerProcess(ctx context.Context, environ []string) (*exec.Cmd, error) {
	command := exec.CommandContext(ctx, "/bin/sh", "-s", "witself")
	command.Env = environ
	command.Stdin = strings.NewReader(witself.InstallSh)
	return command, nil
}
