package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// Only Codex provides the Windows transcript hook command contract.
func curatorTestRuntime(platform string) string {
	if platform == "windows" {
		return transcriptcapture.RuntimeCodex
	}
	return transcriptcapture.RuntimeClaudeCode
}

func TestCuratorRuntimeBindingForPlatform(t *testing.T) {
	for platform, want := range map[string]string{"darwin": "claude-code", "linux": "claude-code", "windows": "codex"} {
		if got := curatorTestRuntime(platform); got != want || !supportsTranscriptHooksForPlatform(got, platform) {
			t.Errorf("%s curator hook runtime = %q, want supported %q", platform, got, want)
		}
	}
}

// Native providers and detached continuations receive their own argv, so
// dispatch the test binary before testing parses flags such as --version.
func curatorTestExecutable(t *testing.T, role string) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CURATOR_TEST_PROCESS", role)
	if role == "continuation" {
		return path
	}

	// Keep --provider-path distinct from the CLI even though both run TestMain.
	name := "test-" + role
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	provider := filepath.Join(t.TempDir(), name)
	src, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(provider, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	t.Setenv("CURATOR_TEST_PROVIDER_PATH", provider)
	return provider
}

func TestMain(m *testing.M) {
	if code, ran := runTestProgram(); ran {
		os.Exit(code)
	}
	switch role := os.Getenv("CURATOR_TEST_PROCESS"); role {
	case "continuation":
		path := os.Getenv("AUTO_ARGS_FILE")
		args := strings.Join(os.Args[1:], "\n") + "\n"
		if err := os.WriteFile(path+".tmp", []byte(args), 0o600); err != nil || os.Rename(path+".tmp", path) != nil {
			os.Exit(1)
		}
	case "claude-code", "cursor":
		if want := os.Getenv("CURATOR_TEST_PROVIDER_PATH"); want == "" || os.Args[0] != want {
			os.Exit(1)
		}
		os.Exit(runCuratorTestProvider(role, os.Args[1:]))
	default:
		os.Exit(m.Run())
	}
}

func TestCuratorProviderRejectsCLIExecutable(t *testing.T) {
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"claude-code", "cursor"} {
		t.Run(role, func(t *testing.T) {
			if curatorTestExecutable(t, role) == cli {
				t.Fatal("provider path must differ from the CLI executable")
			}
			err := exec.CommandContext(t.Context(), cli, "--version").Run()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				t.Fatalf("CLI invoked as provider returned %v, want exit status 1", err)
			}
		})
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
