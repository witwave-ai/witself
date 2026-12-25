package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// nextWitselfExecutable makes the next connection store another command.
func nextWitselfExecutable(t *testing.T, fixture portableProviderContract) string {
	t.Helper()
	executable, err := os.ReadFile(fixture.witselfExecutable)
	if err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(filepath.Dir(fixture.witselfExecutable), "next-"+filepath.Base(fixture.witselfExecutable))
	if err := os.WriteFile(next, executable, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(witselfExecutableTestEnv, next)
	return next
}

var (
	openClawWithoutEnvironment = []string{"config", "unset", "mcp.servers.witself.env"}
	openClawWithoutArguments   = []string{"config", "set", "mcp.servers.witself.args", "[]", "--strict-json"}
)

// Witself was stopped between the writes that remove its entry from a small
// OpenClaw config. OpenClaw itself then still refuses to remove the rest.
func TestOpenClawInterruptedRemovalIsFinished(t *testing.T) {
	for _, version := range []string{"2026.7.1-2", "2026.9.5", "2026.12.20"} {
		for _, interrupted := range []string{"uninstall", "first connection", "replacement"} {
			for _, command := range []string{"uninstall", "install"} {
				t.Run(version+"/"+interrupted+"/"+command, func(t *testing.T) {
					fixture := setupHalfConnected(t, transcriptcapture.RuntimeOpenClaw, version)
					before := fixture.files(t)
					next := nextWitselfExecutable(t, fixture.portableProviderContract)
					// The environment is the larger part here, and the smallest
					// config cannot lose the arguments first.
					for _, test := range []struct {
						rest   string
						writes [][]string
					}{
						{"153", [][]string{openClawWithoutEnvironment}},
						{"153", [][]string{openClawWithoutEnvironment, openClawWithoutArguments}},
						{"493", [][]string{openClawWithoutArguments}},
					} {
						writes := test.writes
						t.Setenv(fakeProviderConfigBytesEnv, test.rest)
						t.Setenv(witselfExecutableTestEnv, fixture.witselfExecutable)
						if code := fixture.install(); code != 0 {
							t.Fatalf("install code = %d", code)
						}
						cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw)
						if err != nil {
							t.Fatal(err)
						}
						replacement := cfg
						replacement.MCPCommand = next
						switch interrupted {
						case "uninstall":
							_, err = beginOpenClawTransaction(openClawTransactionUninstall, &cfg, nil)
						case "first connection":
							_, err = beginOpenClawTransaction(openClawTransactionInstall, nil, &cfg)
						case "replacement":
							t.Setenv(witselfExecutableTestEnv, next)
							_, err = beginOpenClawTransaction(openClawTransactionInstall, &cfg, &replacement)
						}
						if err != nil {
							t.Fatal(err)
						}
						for _, write := range writes {
							fixture.provider.runProvider(t, write...)
						}
						if command == "install" {
							// After an interrupted uninstall the first run only finishes it.
							if code := fixture.install(); code != 0 && interrupted != "uninstall" {
								t.Fatalf("install code after %v = %d", writes, code)
							}
							if code := fixture.install(); code != 0 {
								t.Fatalf("second install code after %v = %d", writes, code)
							}
							if status := integrationVerification(t, fixture.runtime); status.State != integrationVerificationHealthy {
								t.Fatalf("verification after %v = %#v", writes, status)
							}
						}
						if code := fixture.uninstall(); code != 0 {
							t.Fatalf("uninstall code after %v = %d", writes, code)
						}
						fixture.assertFiles(t, before)
					}
				})
			}
		}
	}
}

// Without an interrupted transaction an entry that lacks a part is the user's
// own change.
func TestOpenClawEntryWithoutAPartIsNotARemainder(t *testing.T) {
	for _, write := range [][]string{openClawWithoutEnvironment, openClawWithoutArguments} {
		t.Run(write[2], func(t *testing.T) {
			fixture, _ := installOpenClawVersionFixture(t, "2026.12.20")
			fixture.provider.runProvider(t, write...)
			left, err := os.ReadFile(fixture.provider.StatePath)
			if err != nil {
				t.Fatal(err)
			}
			if code := uninstallCmd([]string{"openclaw"}); code != 1 {
				t.Fatalf("uninstall code = %d", code)
			}
			if after, err := os.ReadFile(fixture.provider.StatePath); err != nil || !bytes.Equal(after, left) {
				t.Fatalf("changed entry was touched: %s, %v", after, err)
			}
		})
	}
}

// The user gives the entry another command while Witself removes it in several
// writes. The entry is then the user's.
func TestOpenClawEntryEditedDuringItsRemovalIsKept(t *testing.T) {
	for _, moment := range []string{"refusal", "part"} {
		t.Run(moment, func(t *testing.T) {
			fixture := setupHalfConnected(t, transcriptcapture.RuntimeOpenClaw, "2026.12.20")
			t.Setenv(fakeProviderConfigBytesEnv, "493")
			if code := fixture.install(); code != 0 {
				t.Fatalf("install code = %d", code)
			}
			t.Setenv(fakeProviderEditedEnv, moment+":"+fixture.witselfExecutable+"-of-the-user")
			for range 2 {
				if code, output := captureCommandError(t, fixture.uninstall); code != 1 || !strings.Contains(output, "changed during") {
					t.Fatalf("uninstall code = %d: %s", code, output)
				}
				servers := fixture.files(t)[fixture.configPath]
				if !bytes.Contains(servers, []byte("-of-the-user")) || (moment == "refusal" && !bytes.Contains(servers, []byte("WITSELF_HOME"))) {
					t.Fatalf("servers = %s", servers)
				}
			}
		})
	}
}

// Between the writes Witself compares only what the list shows of the command,
// the arguments and the environment. The documentation must not promise more.
func TestOpenClawRemovalNoticesOnlyWhatItsDocsSay(t *testing.T) {
	docs, err := os.ReadFile(commandSurfaceDoc)
	if err != nil {
		t.Fatal(err)
	}
	const limit = "An added field, another timeout or another hidden value is not noticed between these writes and goes with the entry."
	if !strings.Contains(strings.Join(strings.Fields(string(docs)), " "), limit) {
		t.Fatalf("%s lacks %q", commandSurfaceDoc, limit)
	}
	const otherHome = `{"env":{"WITSELF_HOME":"/of/the/user"}}`
	for _, test := range []struct {
		name, version, edit string
		noticed             bool
	}{
		{"command", "2026.12.20", `{"command":"/of/the/user"}`, true},
		{"arguments", "2026.12.20", `{"args":["/of/the/user"]}`, true},
		{"visible value", "2026.9.5", otherHome, true},
		{"hidden value", "2026.12.20", otherHome, false},
		{"timeout", "2026.12.20", `{"connectionTimeoutMs":90000}`, false},
		{"added field", "2026.12.20", `{"toolFilter":{"include":["/of/the/user"]}}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := setupHalfConnected(t, transcriptcapture.RuntimeOpenClaw, test.version)
			t.Setenv(fakeProviderConfigBytesEnv, "493")
			if code := fixture.install(); code != 0 {
				t.Fatalf("install code = %d", code)
			}
			t.Setenv(fakeProviderEditedEnv, "refusal:"+test.edit)
			code, output := captureCommandError(t, fixture.uninstall)
			servers := fixture.files(t)[fixture.configPath]
			if noticed := code == 1 && strings.Contains(output, "changed during its removal"); noticed != test.noticed || !noticed && code != 0 ||
				bytes.Contains(servers, []byte("witself")) != noticed || bytes.Contains(servers, []byte("/of/the/user")) != noticed {
				t.Fatalf("uninstall code = %d: %s; servers = %s", code, output, servers)
			}
		})
	}
}

// Only OpenClaw's refusal of a big change makes Witself remove the entry in
// parts.
func TestOpenClawEntryStaysWholeAfterAnotherFailure(t *testing.T) {
	fixture := setupHalfConnected(t, transcriptcapture.RuntimeOpenClaw, "2026.12.20")
	if code := fixture.install(); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	connected := fixture.files(t)
	// The fake cannot read this size and fails every write.
	t.Setenv(fakeProviderConfigBytesEnv, "unreadable")
	calls := len(fixture.provider.invocations(t))
	if code := fixture.uninstall(); code != 1 {
		t.Fatalf("uninstall code = %d", code)
	}
	for _, invocation := range fixture.provider.invocations(t)[calls:] {
		if command := strings.Join(invocation.Args, " "); strings.HasPrefix(command, "config unset") || command == strings.Join(openClawWithoutArguments, " ") {
			t.Fatalf("uninstall ran %q", command)
		}
	}
	fixture.assertFiles(t, connected)
}

// The arguments with two names of 30 characters, the environment and the rest
// of the smallest config have nearly the same size, so the order counts.
func TestOpenClawEntryWithLongNamesIsRemovedFromASmallConfig(t *testing.T) {
	fixture, _ := setupPortableOpenClaw(t, "2026.7.1-2")
	t.Setenv(fakeProviderConfigBytesEnv, "153")
	for _, length := range []int{12, 30, 64} {
		name := strings.Repeat("n", length)
		binding := openClawMCPBinding{
			Command: "/usr/local/bin/witself", ConnectTimeout: 60,
			Args: []string{"mcp", "serve", "--runtime", "openclaw", "--account", "own", "--realm", "default", "--agent", name, "--location", name},
			Env: map[string]string{
				"OPENCLAW_CONFIG_PATH": "/home/customer/.openclaw/openclaw.json", "OPENCLAW_STATE_DIR": "/home/customer/.openclaw",
				"WITSELF_HOME": "/home/customer/.witself",
			},
		}
		fixture.provider.writeRawState(t, map[string]any{"witself": map[string]any{
			"command": binding.Command, "args": binding.Args, "env": binding.Env, "connectTimeout": binding.ConnectTimeout,
		}})
		if touched, err := unregisterOpenClawMCPWithSnapshot(fixture.provider.Path, &binding, nil); err != nil || !touched {
			t.Fatalf("remove with names of %d characters = %t, %v", length, touched, err)
		}
		if state := fixture.provider.readRawState(t); len(state) != 0 {
			t.Fatalf("servers = %v", state)
		}
	}
}

// With long paths and long names together the smallest config cannot lose a whole
// part of the entry in one write. Every state between the writes can be finished.
func TestOpenClawEntryWithLongPathsAndNamesIsRemovedFromASmallConfig(t *testing.T) {
	fixture, _ := setupPortableOpenClaw(t, "2026.12.20")
	t.Setenv(fakeProviderConfigBytesEnv, "153")
	for _, test := range []struct{ home, name int }{{55, 40}, {15, 128}, {85, 64}, {250, 12}, {250, 64}} {
		home, name := "/"+strings.Repeat("h", test.home-1), strings.Repeat("n", test.name)
		complete := openClawMCPBinding{
			Command: "/usr/local/bin/witself", ConnectTimeout: 60,
			Args: []string{"mcp", "serve", "--runtime", "openclaw", "--account", "default", "--realm", "default", "--agent", name, "--location", name},
			Env: map[string]string{
				"OPENCLAW_CONFIG_PATH": home + "/.openclaw/openclaw.json", "OPENCLAW_STATE_DIR": home + "/.openclaw",
				"WITSELF_HOME": home + "/.witself",
			},
		}
		forms := append([]openClawMCPBinding{complete}, openClawMCPRemainders(complete)...)
		starts := forms[:1]
		if test.home == 85 {
			starts = forms
		}
		for _, start := range starts {
			fixture.provider.writeRawState(t, map[string]any{"witself": map[string]any{
				"command": start.Command, "args": start.Args, "env": start.Env, "connectionTimeoutMs": 60000,
			}})
			if touched, err := unregisterOpenClawMCPForms(fixture.provider.Path, complete.Env, forms, nil); err != nil || !touched {
				t.Fatalf("remove %d arguments and %d values with home %d and names %d = %t, %v", len(start.Args), len(start.Env), test.home, test.name, touched, err)
			}
			if state := fixture.provider.readRawState(t); len(state) != 0 {
				t.Fatalf("servers = %v", state)
			}
		}
		// Only what a removal leaves counts as its remainder.
		edited := complete
		edited.Args = complete.Args[:10]
		if containsOpenClawMCPBinding(forms, edited) {
			t.Fatal("an entry without its location counts as a remainder")
		}
	}
}

// When OpenClaw refuses every write, each message names the editor, and removing
// the entry there lets the next uninstall finish.
func TestOpenClawEntryThatCannotShrinkNamesTheEditor(t *testing.T) {
	fixture := setupHalfConnected(t, transcriptcapture.RuntimeOpenClaw, "2026.12.20")
	before := fixture.files(t)
	if code := fixture.install(); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeProviderConfigBytesEnv, "refuse")
	assertAdvice := func(run func() int) {
		t.Helper()
		if code, output := captureCommandError(t, run); code != 1 || !strings.Contains(output, openClawEditorAdvice) {
			t.Fatalf("code = %d: %s", code, output)
		}
	}
	assertAdvice(fixture.uninstall)
	// Nothing changed, so that uninstall ended. An interrupted one says the same.
	if _, err := beginOpenClawTransaction(openClawTransactionUninstall, &cfg, nil); err != nil {
		t.Fatal(err)
	}
	assertAdvice(fixture.uninstall)
	assertAdvice(fixture.install)
	fixture.editServers(t, func(servers map[string]any) { delete(servers, "witself") })
	if code := fixture.uninstall(); code != 0 {
		t.Fatalf("uninstall code after the advice = %d", code)
	}
	fixture.assertFiles(t, before)
}

// The command stays until the last write. When it alone is longer than the rest
// of the config, that write is refused, and the message names the editor.
func TestOpenClawEntryWithAVeryLongCommandNamesTheEditor(t *testing.T) {
	fixture, _ := setupPortableOpenClaw(t, "2026.12.20")
	t.Setenv(fakeProviderConfigBytesEnv, "153")
	binding := openClawMCPBinding{
		Command: "/" + strings.Repeat("c", 600), ConnectTimeout: 60, Args: []string{"mcp", "serve"},
		Env: map[string]string{"WITSELF_HOME": "/home/customer/.witself"},
	}
	fixture.provider.writeRawState(t, map[string]any{"witself": map[string]any{
		"command": binding.Command, "args": binding.Args, "env": binding.Env, "connectionTimeoutMs": 60000,
	}})
	if _, err := unregisterOpenClawMCPWithSnapshot(fixture.provider.Path, &binding, nil); err == nil || !strings.Contains(err.Error(), openClawEditorAdvice) {
		t.Fatalf("error = %v", err)
	}
	left := binding
	left.Args, left.Env = []string{}, nil
	if stored := fixture.provider.readRawState(t)["witself"]; !openClawMCPDefinitionShows(stored, left) {
		t.Fatalf("entry = %s", stored)
	}
}

// followOpenClawAdvice does what the message says: the first command, and if
// OpenClaw refuses it, the others before it.
func followOpenClawAdvice(t *testing.T, fixture portableProviderContract, message string) {
	t.Helper()
	var commands [][]string
	for _, match := range regexp.MustCompile("`openclaw ([^`]+)`").FindAllStringSubmatch(message, -1) {
		commands = append(commands, strings.Fields(match[1]))
	}
	if len(commands) == 0 {
		t.Fatalf("no command in %q", message)
	}
	if exec.Command(fixture.provider.Path, commands[0]...).Run() == nil {
		return
	}
	for _, command := range append(commands[1:], commands[0]) {
		fixture.provider.runProvider(t, command...)
	}
}

// reconnect connects as another agent. That changes the arguments of the server,
// and for GitHub Copilot also its name.
func (fixture halfConnectedFixture) reconnect(t *testing.T) int {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(writer, `{"schema_version":"witself.v0","identity":{"account_id":"acc_contract","realm_id":"realm_contract","realm_name":"default","agent_id":"agent_other","agent_name":"other-bot"},"primary_facts":[],"salient_memories":[],"index":{"kinds":[],"tags":[],"counts":{}},"elided":false}`)
	}))
	t.Cleanup(server.Close)
	return installCmd(append(fixture.installArgs(fixture.runtime), "--agent", "other-bot", "--endpoint", server.URL))
}

// A new connection failed over an earlier one, and the tool still stores
// servers in a form that this Witself does not know. Uninstall adds nothing.
func TestFailedReconnectionCanBeRemoved(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code = %d", code)
		}
		t.Setenv(fakeProviderAddedFieldsEnv, `{"laterField":true}`)
		if code := fixture.reconnect(t); code != 1 {
			t.Fatalf("reconnect code = %d", code)
		}
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		fixture.assertFiles(t, before)
	})
}

// A connection over an earlier one was interrupted. Whichever of the two servers
// and records is there, uninstall removes it, and a server that the user changed
// stops the removal before anything is gone.
func TestInterruptedReconnectionCanBeRemoved(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code = %d", code)
		}
		previous, err := transcriptcapture.LoadConfig(fixture.runtime)
		if err != nil {
			t.Fatal(err)
		}
		earlier := fixture.files(t)
		if code := fixture.reconnect(t); code != 0 {
			t.Fatalf("reconnect code = %d", code)
		}
		desired, err := transcriptcapture.LoadConfig(fixture.runtime)
		if err != nil {
			t.Fatal(err)
		}
		later := fixture.files(t)
		servers := map[string][]byte{"earlier": earlier[fixture.configPath], "later": later[fixture.configPath], "none": before[fixture.configPath]}
		if fixture.runtime == transcriptcapture.RuntimeCopilot {
			var both, other map[string]map[string]any
			if err := errors.Join(json.Unmarshal(servers["earlier"], &both), json.Unmarshal(servers["later"], &other)); err != nil {
				t.Fatal(err)
			}
			maps.Copy(both["mcpServers"], other["mcpServers"])
			if len(both["mcpServers"]) != 3 {
				t.Fatalf("servers = %v", both)
			}
			servers["both"] = []byte(mustJSON(t, both))
		}
		interrupt := func(config, record []byte) {
			t.Helper()
			for path, raw := range map[string][]byte{
				fixture.configPath: config, fixture.recordPath(t): record, fixture.instructionsPath: later[fixture.instructionsPath],
			} {
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, raw, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if fixture.runtime == transcriptcapture.RuntimeCopilot {
				_, err = beginCopilotTransaction(copilotTransactionInstall, &previous, &desired)
			} else {
				_, err = beginOpenClawTransaction(openClawTransactionInstall, &previous, &desired)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		for name, config := range servers {
			for _, record := range []map[string][]byte{earlier, later} {
				interrupt(config, record[fixture.recordPath(t)])
				if code := fixture.uninstall(); code != 0 {
					t.Fatalf("uninstall code with server %q = %d", name, code)
				}
				fixture.assertFiles(t, before)
			}
			if name == "none" {
				continue
			}
			interrupt(config, earlier[fixture.recordPath(t)])
			fixture.editServers(t, func(servers map[string]any) {
				changed := false
				for name, server := range servers {
					if name != "mine" && !changed {
						server.(map[string]any)["command"], changed = "/bin/echo", true
					}
				}
			})
			left := fixture.files(t)
			if code, output := captureCommandError(t, fixture.uninstall); code != 1 || !strings.Contains(output, "undo the change, or run") {
				t.Fatalf("uninstall code with changed server %q = %d: %s", name, code, output)
			}
			fixture.assertFiles(t, left)
			if err := os.Remove(fixture.journalPath); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Uninstall removed the record of a failed reconnection and was then stopped
// before it cleared the journal. Connecting names the command that clears it.
func TestRemovalOfAFailedReconnectionStoppedLateHasAWayOut(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code = %d", code)
		}
		t.Setenv(fakeProviderAddedFieldsEnv, `{"laterField":true}`)
		if code := fixture.reconnect(t); code != 1 {
			t.Fatalf("reconnect code = %d", code)
		}
		t.Setenv(fakeProviderAddedFieldsEnv, "")
		journal := fixture.files(t)[fixture.journalPath]
		if journal == nil {
			t.Fatal("the failed reconnection left no journal")
		}
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		if err := os.WriteFile(fixture.journalPath, journal, 0o600); err != nil {
			t.Fatal(err)
		}
		advice, home := "run `witself uninstall "+fixture.runtime+"` and try again", os.Getenv("WITSELF_HOME")
		if code, output := captureCommandError(t, fixture.install); code != 1 || !strings.Contains(output, advice) {
			t.Fatalf("install code = %d: %s", code, output)
		}
		// With another WITSELF_HOME the record only seems to be gone, so the
		// message names the folder and not that command.
		t.Setenv("WITSELF_HOME", filepath.Join(t.TempDir(), "other"))
		if code, output := captureCommandError(t, fixture.install); code != 1 || strings.Contains(output, advice) || !strings.Contains(output, "set WITSELF_HOME to "+home) {
			t.Fatalf("install code with another WITSELF_HOME = %d: %s", code, output)
		}
		t.Setenv("WITSELF_HOME", home)
		if code := fixture.uninstall(); code != 0 {
			t.Fatalf("uninstall code after the advice = %d", code)
		}
		fixture.assertFiles(t, before)
		if code := fixture.install(); code != 0 {
			t.Fatalf("install code after the advice = %d", code)
		}
	})
}

// The journal is in the tool's folder, Witself's record in WITSELF_HOME. With
// another WITSELF_HOME nothing may be finished: the record would stay, or a
// second one would be written, while Witself reports that all is done.
func TestInterruptedChangeNeedsItsWitselfHome(t *testing.T) {
	forEachHalfConnected(t, func(t *testing.T, fixture halfConnectedFixture) {
		before := fixture.files(t)
		first := os.Getenv("WITSELF_HOME")
		for _, kind := range []string{"first connection", "reconnection", "removal"} {
			if code := fixture.install(); code != 0 {
				t.Fatalf("install code = %d", code)
			}
			record, err := transcriptcapture.LoadConfig(fixture.runtime)
			if err != nil {
				t.Fatal(err)
			}
			operation, previous, desired := "install", &record, &record
			switch kind {
			case "first connection":
				previous = nil
			case "removal":
				operation, desired = "uninstall", nil
			}
			if fixture.runtime == transcriptcapture.RuntimeCopilot {
				_, err = beginCopilotTransaction(operation, previous, desired)
			} else {
				_, err = beginOpenClawTransaction(operation, previous, desired)
			}
			if err != nil {
				t.Fatal(err)
			}
			left := fixture.files(t)
			for command, run := range map[string]func() int{"uninstall": fixture.uninstall, "install": fixture.install} {
				t.Setenv("WITSELF_HOME", filepath.Join(t.TempDir(), "other"))
				code, output := captureCommandError(t, run)
				if code != 1 || !strings.Contains(output, "set WITSELF_HOME to "+first+" and try again") {
					t.Fatalf("%s after an interrupted %s with another WITSELF_HOME: code = %d: %s", command, kind, code, output)
				}
				assertIntegrationConfigAbsent(t, fixture.runtime)
				t.Setenv("WITSELF_HOME", first)
				fixture.assertFiles(t, left)
			}
			// Another spelling of the same folder is accepted.
			if link := filepath.Join(t.TempDir(), "link"); os.Symlink(first, link) == nil {
				t.Setenv("WITSELF_HOME", link)
			}
			if code := fixture.uninstall(); code != 0 {
				t.Fatalf("uninstall code after an interrupted %s = %d", kind, code)
			}
			t.Setenv("WITSELF_HOME", first)
			fixture.assertFiles(t, before)
		}
	})
}
