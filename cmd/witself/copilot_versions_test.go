package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// setupCopilotVersionFixture prepares the given version of the fake Copilot for
// a user who already has these servers, written by hand.
func setupCopilotVersionFixture(t *testing.T, version string, servers map[string]any) (portableProviderContract, string) {
	t.Helper()
	fixture := setupPortableProviderContract(t, "copilot")
	fixture.provider.useVersion(t, version)
	t.Setenv("COPILOT_CLI_PATH", fixture.provider.Path)
	root := filepath.Join(fixture.home, ".copilot")
	t.Setenv("COPILOT_HOME", root)
	path := filepath.Join(root, "mcp-config.json")
	writeJSONFile(t, path, map[string]any{"mcpServers": servers})
	return fixture, path
}

func installCopilotVersionFixture(t *testing.T, version string, servers map[string]any) (portableProviderContract, transcriptcapture.Config, string) {
	t.Helper()
	fixture, _ := setupCopilotVersionFixture(t, version, servers)
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCopilot)
	if err != nil {
		t.Fatal(err)
	}
	name, err := copilotMCPServerName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, cfg, name
}

// copilotUserServers holds the entries that real Copilot 1.0.129 saved in
// another form, or skipped, when it added a server to a file written by hand.
func copilotUserServers() map[string]any {
	return map[string]any{
		"no-tools":      map[string]any{"type": "local", "command": "/bin/true", "args": []string{}},
		"no-args":       map[string]any{"type": "local", "command": "/bin/true", "tools": []string{"*"}},
		"no-type":       map[string]any{"command": "/bin/true", "args": []string{"a"}, "tools": []string{"*"}},
		"unknown-field": map[string]any{"type": "local", "command": "/bin/true", "args": []string{}, "tools": []string{"*"}, "zzz": map[string]any{"a": 1}},
		"t-shttp":       map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/mcp", "tools": []string{"*"}},
		"bad-type":      map[string]any{"type": "banana", "command": "/bin/true", "args": []string{}, "tools": []string{"*"}},
	}
}

func TestCopilotKeepsServersThatCopilotSavesInItsOwnForm(t *testing.T) {
	fixture, cfg, name := installCopilotVersionFixture(t, "1.0.129", copilotUserServers())
	if status := integrationVerification(t, transcriptcapture.RuntimeCopilot); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)); code != 0 {
		t.Fatalf("reconnect code = %d", code)
	}
	if code := uninstallCmd([]string{"copilot"}); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	servers := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)["mcpServers"].(map[string]any)
	if servers[name] != nil || len(servers) != len(copilotUserServers()) {
		t.Fatalf("servers after uninstall = %v", servers)
	}
}

func TestCopilotRefusesAChangedUserServer(t *testing.T) {
	fixture, path := setupCopilotVersionFixture(t, "1.0.129", copilotUserServers())
	cfg := copilotTestConfig()
	cfg.MCPCommand = fixture.witselfExecutable
	cfg.MCPEnvironment = map[string]string{"WITSELF_HOME": fixture.witselfHome}
	cfg.RuntimeCLICommand = fixture.provider.Path
	cfg.RuntimeConfigRoot, cfg.RuntimeMCPConfigPath = filepath.Dir(path), path
	for _, change := range []func(entry map[string]any){
		func(entry map[string]any) { entry["command"] = "/bin/false" },
		func(entry map[string]any) { entry["env"] = map[string]string{"A": "b"} },
	} {
		_, _, before, err := inspectCopilotMCPState(cfg.RuntimeCLICommand, cfg)
		if err != nil {
			t.Fatal(err)
		}
		document := readContractJSONObject(t, path)
		change(document["mcpServers"].(map[string]any)["no-type"].(map[string]any))
		writeJSONFile(t, path, document)
		_, _, after, err := inspectCopilotMCPState(cfg.RuntimeCLICommand, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyCopilotNonTargetPreservation(before, after); err == nil {
			t.Fatal("a changed server of the user passed as preserved")
		}
	}
}

func TestCopilotConnectionSurvivesACopilotUpdate(t *testing.T) {
	fixture, _, _ := installCopilotVersionFixture(t, "1.0.73", map[string]any{})
	fixture.provider.useVersion(t, "1.0.129")
	if status := integrationVerification(t, transcriptcapture.RuntimeCopilot); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)); code != 0 {
		t.Fatalf("reconnect code = %d", code)
	}
	if code := uninstallCmd([]string{"copilot"}); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
}

// The list omits "type" for a local server. The file never does, and every
// other difference is still refused.
func TestCopilotAcceptsOnlyTheRealListForm(t *testing.T) {
	const entry = `{"tools":["*"],"type":"local","command":<command>,"args":<args>,"env":<env>}`
	for _, test := range []struct {
		name, file, list, want string
	}{
		{"list of 1.0.73", entry, `{"tools":["*"],"type":"local","command":<command>,"args":<args>,"env":<env>,"source":"user","enabled":true}`, ""},
		{"list of 1.0.129", entry, `{"tools":["*"],"source":"user","command":<command>,"args":<args>,"env":<env>,"enabled":true}`, ""},
		{"file without type", `{"tools":["*"],"command":<command>,"args":<args>,"env":<env>}`, `{"tools":["*"],"source":"user","command":<command>,"args":<args>,"env":<env>,"enabled":true}`, `required field "type" is missing`},
		{"list with another type", entry, `{"tools":["*"],"type":"http","source":"user","command":<command>,"args":<args>,"env":<env>,"enabled":true}`, "unsupported MCP type"},
		{"list with an unknown field", entry, `{"tools":["*"],"source":"user","command":<command>,"args":<args>,"env":<env>,"enabled":true,"cwd":"/tmp"}`, `non-standard field "cwd"`},
		{"list of a workspace server", entry, `{"tools":["*"],"source":"workspace","command":<command>,"args":<args>,"env":<env>,"enabled":true}`, "is not the user registry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := configuredCopilotTestConfig(t)
			fixture := installCopilotCLIFixture(t)
			name, binding, err := copilotMCPBindingFromConfig(cfg.MCPCommand, cfg)
			if err != nil {
				t.Fatal(err)
			}
			form := func(text string) []byte {
				t.Helper()
				for placeholder, value := range map[string]any{"<command>": binding.Command, "<args>": binding.Args, "<env>": binding.Env} {
					text = strings.ReplaceAll(text, placeholder, mustJSON(t, value))
				}
				return []byte(text)
			}
			fixture.setRaw(t, name, form(test.file))
			fixture.listOverrides[name] = form(test.list)
			_, exists, err := inspectCopilotMCP(cfg.RuntimeCLICommand, cfg)
			if test.want == "" {
				if err != nil || !exists {
					t.Fatalf("inspect = %t, %v", exists, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("inspect = %t, %v; want %q", exists, err, test.want)
			}
		})
	}
}

// A list that Copilot printed before it failed can hold values of the user.
func TestCopilotFailureDoesNotShowTheList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Copilot is a shell script")
	}
	cli := filepath.Join(t.TempDir(), "copilot")
	for _, test := range []struct{ script, want string }{
		{"echo '{\"TOKEN\":\"value of the user\"}'; echo 'Error: no answer' >&2; exit 1", "Error: no answer"},
		{"echo '{\"TOKEN\":\"value of the user\"}'; exit 1", "GitHub Copilot gave no reason: exit status 1"},
		{"echo '{\"TOKEN\":\"value of the user\"}'; /bin/sleep 5 &\nexit 0", "GitHub Copilot gave no reason: " + exec.ErrWaitDelay.Error()},
	} {
		if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+test.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := runCopilotCLICommand(cli, t.TempDir(), copilotCLITestTimeout, "mcp", "list", "--json"); err == nil || err.Error() != test.want {
			t.Fatalf("error = %v, want %q", err, test.want)
		}
	}
}

func TestCopilotServerTurnedOffCanBeRepairedAndRemoved(t *testing.T) {
	fixture, _, name := installCopilotVersionFixture(t, "1.0.129", map[string]any{})
	fixture.provider.runProvider(t, "mcp", "disable", name)
	status := integrationVerification(t, transcriptcapture.RuntimeCopilot)
	if status.State != integrationVerificationIncomplete || !strings.Contains(status.Message, "run `copilot mcp enable "+name+"`") {
		t.Fatalf("verification of a server that is off = %#v", status)
	}
	// Connecting again does not turn on what the user turned off, and says so.
	code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)) })
	if code != 0 || !strings.Contains(output, "is turned off in GitHub Copilot") {
		t.Fatalf("reconnect code = %d: %s", code, output)
	}
	fixture.provider.runProvider(t, "mcp", "enable", name)
	if status := integrationVerification(t, transcriptcapture.RuntimeCopilot); status.State != integrationVerificationHealthy {
		t.Fatalf("verification after enable = %#v", status)
	}
	fixture.provider.runProvider(t, "mcp", "disable", name)
	if code := uninstallCmd([]string{"copilot"}); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
}

func TestCopilotRefusalsSayWhatToDo(t *testing.T) {
	t.Run("entry changed", func(t *testing.T) {
		fixture, cfg, name := installCopilotVersionFixture(t, "1.0.129", map[string]any{})
		document := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)
		document["mcpServers"].(map[string]any)[name].(map[string]any)["args"] = []string{"mcp", "serve", "--runtime", "copilot", "--agent", "other"}
		writeJSONFile(t, cfg.RuntimeMCPConfigPath, document)
		before, err := os.ReadFile(cfg.RuntimeMCPConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		advice := "run `copilot mcp remove " + name + "`"
		if status := integrationVerification(t, transcriptcapture.RuntimeCopilot); status.State != integrationVerificationDrifted || !strings.Contains(status.Message, advice) {
			t.Fatalf("verification = %#v", status)
		}
		for command, run := range map[string]func() int{
			"install":   func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)) },
			"uninstall": func() int { return uninstallCmd([]string{"copilot"}) },
		} {
			if code, output := captureCommandError(t, run); code != 1 || !strings.Contains(output, advice) {
				t.Fatalf("%s code = %d: %s", command, code, output)
			}
		}
		if after, err := os.ReadFile(cfg.RuntimeMCPConfigPath); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("changed entry was touched: %s, %v", after, err)
		}
		// The advice works.
		fixture.provider.runProvider(t, "mcp", "remove", name)
		if code := uninstallCmd([]string{"copilot"}); code != 0 {
			t.Fatalf("uninstall code after the advice = %d", code)
		}
	})
	t.Run("instructions changed", func(t *testing.T) {
		fixture, cfg, _ := installCopilotVersionFixture(t, "1.0.129", map[string]any{})
		path := filepath.Join(cfg.RuntimeConfigRoot, "instructions", copilotMemoryRoutingRuleFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := append(append([]byte{}, raw...), "\nMy own line.\n"...)
		if err := os.WriteFile(path, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		for command, run := range map[string]func() int{
			"install":   func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)) },
			"uninstall": func() int { return uninstallCmd([]string{"copilot"}) },
		} {
			if code, output := captureCommandError(t, run); code != 1 || !strings.Contains(output, path) ||
				!strings.Contains(output, "move that content to another file, or delete this file") {
				t.Fatalf("%s code = %d: %s", command, code, output)
			}
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, changed) {
			t.Fatalf("changed file was touched: %s, %v", after, err)
		}
		// Both parts of the advice work.
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)); code != 0 {
			t.Fatalf("install code after the advice = %d", code)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if code := uninstallCmd([]string{"copilot"}); code != 0 {
			t.Fatalf("uninstall code after the advice = %d", code)
		}
	})
	t.Run("file with a comment", func(t *testing.T) {
		fixture, path := setupCopilotVersionFixture(t, "1.0.129", map[string]any{})
		commented := []byte("// my servers\n{\"mcpServers\": {}}\n")
		if err := os.WriteFile(path, commented, 0o600); err != nil {
			t.Fatal(err)
		}
		code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeCopilot)) })
		if code != 1 || !strings.Contains(output, "take out comments and trailing commas") {
			t.Fatalf("install code = %d: %s", code, output)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, commented) {
			t.Fatalf("file after a refused install = %s, %v", after, err)
		}
		assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeCopilot)
	})
}
