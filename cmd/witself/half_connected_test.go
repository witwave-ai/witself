package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// halfConnectedFixture is GitHub Copilot or OpenClaw with a server and,
// for OpenClaw, an AGENTS.md of the user.
type halfConnectedFixture struct {
	portableProviderContract
	runtime          string
	configPath       string
	instructionsPath string
	journalPath      string
}

func setupHalfConnected(t *testing.T, runtime, version string) halfConnectedFixture {
	t.Helper()
	mine := map[string]any{"mine": map[string]any{"command": "/bin/true"}}
	if runtime == transcriptcapture.RuntimeCopilot {
		contract, path := setupCopilotVersionFixture(t, version, mine)
		root := filepath.Dir(path)
		// Copilot saves this server once in its own form.
		contract.provider.runProvider(t, "mcp", "add", "other", "--", "/bin/true")
		contract.provider.runProvider(t, "mcp", "remove", "other")
		return halfConnectedFixture{
			portableProviderContract: contract, runtime: runtime, configPath: path,
			instructionsPath: filepath.Join(root, "instructions", copilotMemoryRoutingRuleFile),
			journalPath:      copilotTransactionPath(root),
		}
	}
	contract, workspace := setupPortableOpenClaw(t, version)
	contract.provider.writeRawState(t, mine)
	fixture := halfConnectedFixture{
		portableProviderContract: contract, runtime: runtime, configPath: contract.provider.StatePath,
		instructionsPath: filepath.Join(workspace, "AGENTS.md"),
		journalPath:      openClawTransactionPath(os.Getenv("OPENCLAW_STATE_DIR")),
	}
	if err := os.WriteFile(fixture.instructionsPath, []byte("# Mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (fixture halfConnectedFixture) recordPath(t *testing.T) string {
	t.Helper()
	path, err := transcriptcapture.ConfigPath(fixture.runtime)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// files returns every file that connecting writes; a missing one is nil.
func (fixture halfConnectedFixture) files(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, path := range []string{fixture.configPath, fixture.instructionsPath, fixture.journalPath, fixture.recordPath(t)} {
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		files[path] = raw
	}
	var config any
	if err := json.Unmarshal(files[fixture.configPath], &config); err != nil {
		t.Fatal(err)
	}
	files[fixture.configPath] = []byte(mustJSON(t, config))
	return files
}

func (fixture halfConnectedFixture) assertFiles(t *testing.T, want map[string][]byte) {
	t.Helper()
	for path, raw := range fixture.files(t) {
		if !bytes.Equal(raw, want[path]) {
			t.Errorf("%s = %q, want %q", path, raw, want[path])
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (fixture halfConnectedFixture) install() int {
	return installCmd(fixture.installArgs(fixture.runtime))
}

func (fixture halfConnectedFixture) uninstall() int {
	return uninstallCmd([]string{fixture.runtime})
}

// editServers changes the servers in the file, as a user would.
func (fixture halfConnectedFixture) editServers(t *testing.T, change func(servers map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	servers := config
	if fixture.runtime == transcriptcapture.RuntimeCopilot {
		servers = config["mcpServers"].(map[string]any)
	}
	change(servers)
	writeJSONFile(t, fixture.configPath, config)
}

// removeServer runs the command that Witself's messages name.
func (fixture halfConnectedFixture) removeServer(t *testing.T) {
	t.Helper()
	fixture.editServers(t, func(servers map[string]any) {
		for name := range servers {
			if name == "witself" {
				fixture.provider.runProvider(t, "mcp", "unset", name)
			} else if name != "mine" {
				fixture.provider.runProvider(t, "mcp", "remove", name)
			}
			delete(servers, name)
		}
		servers["mine"] = map[string]any{"command": "/bin/true"}
	})
}

func forEachHalfConnected(t *testing.T, run func(t *testing.T, fixture halfConnectedFixture)) {
	for _, test := range []struct{ runtime, version string }{
		{transcriptcapture.RuntimeCopilot, "1.0.73"},
		{transcriptcapture.RuntimeCopilot, "1.0.129"},
		{transcriptcapture.RuntimeOpenClaw, "2026.7.1-2"},
		{transcriptcapture.RuntimeOpenClaw, "2026.9.5"},
		{transcriptcapture.RuntimeOpenClaw, "2026.12.20"},
	} {
		t.Run(test.runtime+"/"+test.version, func(t *testing.T) {
			run(t, setupHalfConnected(t, test.runtime, test.version))
		})
	}
}

// A check that fails after the server was added takes everything back at once.
func TestFailedConnectionIsTakenBackAtOnce(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		t.Setenv(fakeProviderAddedFieldsEnv, `{"laterField":true}`)
		if code, output := captureCommandError(t, fixture.install); code != 1 || !strings.Contains(output, "Witself took its new server back") ||
			strings.Contains(output, "undo the change") || strings.Contains(output, "preserving") {
			t.Fatalf("install code = %d: %s", code, output)
		}
		fixture.assertFiles(t, before)
		t.Setenv(fakeProviderAddedFieldsEnv, "")
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code after the failure = %d", code)
		}
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		fixture.assertFiles(t, before)
	})
}

// A server that is not what Witself added is never removed, and the message
// leads out of that state.
func TestFailedConnectionLeavesAnotherServerAlone(t *testing.T) {
	for _, field := range []string{`{"command":"/bin/echo"}`, `{"args":["/bin/echo"]}`, `{"env":{"A":"/bin/echo"}}`} {
		t.Run(field, func(t *testing.T) { testFailedConnectionLeavesAnotherServerAlone(t, field) })
	}
}

func testFailedConnectionLeavesAnotherServerAlone(t *testing.T, field string) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		t.Setenv(fakeProviderAddedFieldsEnv, field)
		if code, output := captureCommandError(t, fixture.install); code != 1 || !strings.Contains(output, "run `witself uninstall "+fixture.runtime+"`") {
			t.Fatalf("install code = %d: %s", code, output)
		} else if fixture.runtime == transcriptcapture.RuntimeOpenClaw && !strings.Contains(output, openClawRemovalCommands) {
			t.Fatalf("message = %s", output)
		}
		t.Setenv(fakeProviderAddedFieldsEnv, "")
		left := fixture.files(t)
		if !bytes.Contains(left[fixture.configPath], []byte("/bin/echo")) {
			t.Fatalf("servers = %s", left[fixture.configPath])
		}
		if code, output := captureCommandError(t, fixture.uninstall); code != 1 || !strings.Contains(output, "undo the change, or run") {
			t.Fatalf("uninstall code = %d: %s", code, output)
		}
		fixture.assertFiles(t, left)
		fixture.removeServer(t)
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code after the advice = %d", code)
		}
		after := fixture.files(t)
		for _, path := range []string{fixture.instructionsPath, fixture.journalPath, fixture.recordPath(t)} {
			if !bytes.Equal(after[path], before[path]) {
				t.Fatalf("%s = %q, want %q", path, after[path], before[path])
			}
		}
	})
}

// leaveHalfConnected writes what Witself 0.0.345 left behind when its check
// after "mcp add" failed: the server, the instructions, the record and a
// transaction journal whose copy of the record has an empty schema_version.
func leaveHalfConnected(t *testing.T, fixture halfConnectedFixture) {
	t.Helper()
	if code := fixture.install(); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	connected := map[string][]byte{}
	for _, path := range []string{fixture.configPath, fixture.instructionsPath, fixture.recordPath(t)} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		connected[path] = raw
	}
	desired, err := transcriptcapture.LoadConfig(fixture.runtime)
	if err != nil {
		t.Fatal(err)
	}
	if code := fixture.uninstall(); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	desired.SchemaVersion = ""
	if fixture.runtime == transcriptcapture.RuntimeCopilot {
		_, err = beginCopilotTransaction(copilotTransactionInstall, nil, &desired)
	} else {
		_, err = beginOpenClawTransaction(openClawTransactionInstall, nil, &desired)
	}
	if err != nil {
		t.Fatal(err)
	}
	for path, raw := range connected {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if journal, err := os.ReadFile(fixture.journalPath); err != nil || !bytes.Contains(journal, []byte(`"schema_version": "",`)) {
		t.Fatalf("journal = %s, %v", journal, err)
	}
}

func TestHalfConnectedInstallationCanBeRemoved(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		leaveHalfConnected(t, fixture)
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		fixture.assertFiles(t, before)
	})
}

func TestHalfConnectedInstallationCanBeCompleted(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		leaveHalfConnected(t, fixture)
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code = %d", code)
		}
		if status := integrationVerification(t, fixture.runtime); status.State != integrationVerificationHealthy {
			t.Fatalf("verification = %#v", status)
		}
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		fixture.assertFiles(t, before)
	})
}

// The user's own servers may have changed since the interruption.
func TestHalfConnectedInstallationIgnoresOtherServers(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		for _, command := range []func() int{fixture.uninstall, fixture.install} {
			before := fixture.files(t)
			leaveHalfConnected(t, fixture)
			later := map[string]any{"type": "http", "url": "https://example.test/mcp", "tools": []any{"*"}}
			fixture.editServers(t, func(servers map[string]any) { servers["later"] = later })
			if code := command(); code != 0 {
				t.Fatalf("code = %d", code)
			}
			fixture.editServers(t, func(servers map[string]any) {
				if !reflect.DeepEqual(servers["later"], later) {
					t.Fatalf("servers = %v", servers)
				}
				delete(servers, "later")
			})
			if _, err := os.Stat(fixture.recordPath(t)); err == nil {
				if code := fixture.uninstall(); code != 0 {
					t.Fatalf("uninstall code = %d", code)
				}
			}
			fixture.assertFiles(t, before)
		}
	})
}

// A part that the user changed is kept, and nothing else is removed.
func TestHalfConnectedInstallationKeepsChangedParts(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		leaveHalfConnected(t, fixture)
		fixture.editServers(t, func(servers map[string]any) {
			for name, server := range servers {
				if name != "mine" {
					server.(map[string]any)["env"].(map[string]any)["WITSELF_HOME"] = filepath.Join(fixture.home, "elsewhere")
				}
			}
		})
		left := fixture.files(t)
		for _, command := range []func() int{fixture.uninstall, fixture.install} {
			if code, output := captureCommandError(t, command); code != 1 || !strings.Contains(output, "undo the change, or run") {
				t.Fatalf("code = %d: %s", code, output)
			}
			fixture.assertFiles(t, left)
		}
		// Witself does not add the server again only to remove it.
		fixture.removeServer(t)
		adds := len(fixture.provider.invocations(t))
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code after the advice = %d", code)
		}
		for _, invocation := range fixture.provider.invocations(t)[adds:] {
			if len(invocation.Args) > 2 && invocation.Args[1] == "add" && invocation.Args[2] != "--help" {
				t.Fatalf("uninstall ran %v", invocation.Args)
			}
		}
		after := fixture.files(t)
		if after[fixture.journalPath] != nil || after[fixture.recordPath(t)] != nil || !bytes.Equal(after[fixture.instructionsPath], before[fixture.instructionsPath]) {
			t.Fatalf("files after uninstall = %q", after)
		}
	})
}

func TestHalfConnectedInstallationKeepsChangedInstructions(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		leaveHalfConnected(t, fixture)
		raw, err := os.ReadFile(fixture.instructionsPath)
		if err != nil {
			t.Fatal(err)
		}
		// Without its end marker the managed part has no known end.
		changed := bytes.Replace(raw, []byte("<!-- END WITSELF"), []byte("<!-- WITSELF"), 1)
		if bytes.Equal(changed, raw) {
			t.Fatal("instructions have no end marker")
		}
		if err := os.WriteFile(fixture.instructionsPath, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		left := fixture.files(t)
		if code := fixture.uninstall(); code != 1 {
			t.Fatalf("uninstall code = %d", code)
		}
		fixture.assertFiles(t, left)
	})
}

// A file that changed between the failed check and the removal is left alone.
func TestCopilotFailedConnectionLeavesAChangedFileAlone(t *testing.T) {
	fixture := setupHalfConnected(t, transcriptcapture.RuntimeCopilot, "1.0.129")
	run, added := runCopilotCLI, false
	t.Cleanup(func() { runCopilotCLI = run })
	runCopilotCLI = func(cli, root string, timeout time.Duration, args ...string) ([]byte, error) {
		output, err := run(cli, root, timeout, args...)
		command := strings.Join(args, " ")
		if strings.HasPrefix(command, "mcp add witself-managed-") {
			added = true
		} else if added && command == "mcp list --json" {
			fixture.editServers(t, func(servers map[string]any) { servers["later"] = map[string]any{"command": "/bin/true"} })
			return nil, errors.New("simulated failure")
		}
		return output, err
	}
	if code, output := captureCommandError(t, fixture.install); code != 1 || !strings.Contains(output, "changed meanwhile") {
		t.Fatalf("install code = %d: %s", code, output)
	}
	runCopilotCLI = run
	if config := fixture.files(t)[fixture.configPath]; !bytes.Contains(config, []byte("witself-managed-")) || !bytes.Contains(config, []byte("later")) {
		t.Fatalf("servers = %s", config)
	}
	if code := fixture.uninstall(); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
}
