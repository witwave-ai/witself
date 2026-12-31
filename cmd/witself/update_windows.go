package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	witself "github.com/witwave-ai/witself"
)

// The script comes from standard input, as in the documented installation, so
// no script file is written and no execution policy is changed.
const installerCommand = `& ([scriptblock]::Create([Console]::In.ReadToEnd())) -NoPathUpdate`

// installerOwns recognizes the pair of equal programs that install.ps1 makes.
func installerOwns(path string) bool {
	base := filepath.Base(path)
	if !strings.EqualFold(base, "witself.exe") && !strings.EqualFold(base, "ws.exe") {
		return false
	}
	dir := filepath.Dir(path)
	primary, err := os.ReadFile(filepath.Join(dir, "witself.exe"))
	if err != nil {
		return false
	}
	alias, err := os.ReadFile(filepath.Join(dir, "ws.exe"))
	return err == nil && bytes.Equal(primary, alias)
}

func installerProcess(ctx context.Context, environ []string) (*exec.Cmd, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	powershell := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	command := exec.CommandContext(ctx, powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", installerCommand)
	command.Env = environ
	command.Stdin = strings.NewReader(witself.InstallPS1)
	return command, nil
}
