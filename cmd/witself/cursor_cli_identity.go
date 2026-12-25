package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Grok Build 2 installs a cursor-agent command that runs Grok when that name is
// free. Its `mcp disable witself` changes Grok's own registration, so Witself
// must know which program answers before it asks for a change.
type cursorCLIIdentity uint8

const (
	cursorCLIUnidentified cursorCLIIdentity = iota
	cursorCLICursor
	cursorCLIGrok
)

var errCursorCLIIsGrok = errors.New("the cursor-agent command here is Grok Build, not the Cursor CLI")

// cursorDesktopAppHint: Witself approves its MCP server for the desktop app
// through the Cursor CLI, so `witself install cursor` needs that CLI.
const cursorDesktopAppHint = "to connect the desktop app, install the Cursor CLI (https://cursor.com/install), then run `witself install cursor`"

func cursorCLIIsGrokError(path string) error {
	return fmt.Errorf("%w (%s); `witself install grok` connects the Grok Build terminal; %s", errCursorCLIIsGrok, path, cursorDesktopAppHint)
}

// cursorCLIIdentityFromHelp decides from the output of `mcp --help`.
func cursorCLIIdentityFromHelp(help string) cursorCLIIdentity {
	if _, usage, found := strings.Cut(strings.ToLower(help), "usage:"); found {
		if words := strings.Fields(usage); len(words) != 0 &&
			strings.TrimSuffix(filepath.Base(words[0]), ".exe") == "grok" {
			return cursorCLIGrok
		}
	}
	if strings.Contains(help, "Manage MCP servers") {
		return cursorCLICursor
	}
	return cursorCLIUnidentified
}

func identifyCursorCLI(path string) cursorCLIIdentity {
	output, err := runLegacyProviderCLI(path, runtimeCLICapabilityProbeTimeout, "mcp", "--help")
	identity := cursorCLIIdentityFromHelp(string(output))
	if err != nil && identity == cursorCLICursor {
		return cursorCLIUnidentified
	}
	return identity
}

// requireCursorCLI runs immediately before every command that changes Cursor's
// approval of the Witself MCP server. Its error matches os.ErrNotExist when the
// command is missing and errCursorCLIIsGrok when it is Grok Build.
func requireCursorCLI(path string) error {
	switch identifyCursorCLI(path) {
	case cursorCLICursor:
		return nil
	case cursorCLIGrok:
		return cursorCLIIsGrokError(path)
	default:
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the Cursor CLI is missing: %w", err)
		}
		return fmt.Errorf("%q could not be identified as the Cursor CLI", path)
	}
}

// warnCursorApprovalNotRestored follows a rollback or recovery that put Cursor's
// entry back and could not approve it. A missing CLI and Grok Build cannot
// approve anything; any other failure can come from a working Cursor CLI, for
// example one whose identity check timed out.
func warnCursorApprovalNotRestored(err error) {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errCursorCLIIsGrok) {
		return
	}
	fmt.Fprintf(os.Stderr, "witself: warning: %v; Cursor may not have approved the restored Witself MCP server: run `cursor-agent mcp enable witself`\n", err)
}
