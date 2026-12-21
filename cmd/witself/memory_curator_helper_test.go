package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// Native providers and detached continuations receive their own argv, so
// dispatch the test binary before testing parses flags such as --version.
func curatorTestExecutable(t *testing.T, role string) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CURATOR_TEST_PROCESS", role)
	return path
}

func TestMain(m *testing.M) {
	switch role := os.Getenv("CURATOR_TEST_PROCESS"); role {
	case "continuation":
		path := os.Getenv("AUTO_ARGS_FILE")
		args := strings.Join(os.Args[1:], "\n") + "\n"
		if err := os.WriteFile(path+".tmp", []byte(args), 0o600); err != nil || os.Rename(path+".tmp", path) != nil {
			os.Exit(1)
		}
	case "claude-code", "cursor":
		os.Exit(runCuratorTestProvider(role, os.Args[1:]))
	default:
		os.Exit(m.Run())
	}
}

func runCuratorTestProvider(role string, args []string) int {
	if len(args) == 1 {
		switch args[0] {
		case "--version":
			if role == "cursor" {
				fmt.Println("2099.01.01")
			} else {
				fmt.Println("99.0.0 (Claude Code)")
			}
			return 0
		case "--help":
			if role == "cursor" {
				fmt.Println("--print --mode plan")
			} else {
				fmt.Println("--print --input-format --output-format --safe-mode --no-session-persistence --disable-slash-commands --strict-mcp-config --mcp-config --tools --permission-mode --no-chrome --model")
			}
			return 0
		}
	}
	if role == "cursor" {
		return 91
	}
	if path := os.Getenv("NATIVE_CLI_ARGS_LOG"); path != "" {
		if err := os.WriteFile(path, []byte(strings.Join(args, "\n")+"\n"), 0o600); err != nil {
			return 1
		}
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil || os.WriteFile(os.Getenv("NATIVE_CLI_PROMPT_LOG"), prompt, 0o600) != nil {
			return 1
		}
	}
	fmt.Print("{\"schema\":\"witself.memory-plan.v1\",\"draft_revision\":1,\"actions\":[]}")
	return 0
}
