package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	cursorAgentHelp = "Usage: agent mcp [options] [command]\n\nManage MCP servers\n\nCommands:\n  enable <identifier>\n  disable <identifier>\n"
	grokAgentHelp   = "Manage MCP server configurations\n\nUsage: grok mcp [OPTIONS] <COMMAND>\n"
	grokOwnMCP      = "[mcp_servers.witself]\ncommand = \"witself\"\nenabled = true\n"
)

func TestCursorCLIIdentityFromHelp(t *testing.T) {
	for _, tc := range []struct {
		name string
		help string
		want cursorCLIIdentity
	}{
		{"Cursor CLI 2026.12.23", cursorAgentHelp, cursorCLICursor},
		{"Cursor CLI without a usage line", "Manage MCP servers\n", cursorCLICursor},
		{"Grok 2.0.25", grokAgentHelp, cursorCLIGrok},
		{"Grok with the Cursor sentence", "Manage MCP servers\n\nUsage:\n  /opt/bin/grok mcp <COMMAND>\n", cursorCLIGrok},
		{"desktop launcher", "Usage: cursor [options][paths...]\n", cursorCLIUnidentified},
		{"empty", "", cursorCLIUnidentified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cursorCLIIdentityFromHelp(tc.help); got != tc.want {
				t.Fatalf("identity = %d, want %d", got, tc.want)
			}
		})
	}
}

// writeFakeAgent writes a command that answers only `mcp --help`.
func writeFakeAgent(t *testing.T, path, help string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n[ \"$1 $2\" = 'mcp --help' ] || exit 9\ncat <<'HELP'\n" + help + "HELP\n"
	writeTestProgram(t, path, script)
}

func TestCursorDetectionReportsGrokAsNotFound(t *testing.T) {
	skipRefusedRuntime(t, transcriptcapture.RuntimeCursor)
	for _, tc := range []struct {
		name  string
		files map[string]string // path below HOME: help output
		found string
		state string
	}{
		{name: "only Grok", files: map[string]string{".local/bin/cursor-agent": grokAgentHelp}, state: integrationDetectionNotFound},
		{name: "Grok and the desktop launcher", files: map[string]string{
			".local/bin/cursor-agent": grokAgentHelp, "path/cursor": "launcher\n",
		}, state: integrationDetectionNotFound},
		{name: "only the desktop launcher", files: map[string]string{"path/cursor": "launcher\n"}, state: integrationDetectionError},
		{name: "Grok first and the Cursor CLI later", files: map[string]string{
			"path/cursor-agent": grokAgentHelp, ".local/bin/cursor-agent": cursorAgentHelp,
		}, found: ".local/bin/cursor-agent", state: integrationDetectionAvailable},
		{name: "Grok and a broken cursor-agent", files: map[string]string{
			"path/cursor-agent": grokAgentHelp, ".local/bin/cursor-agent": "broken\n",
		}, state: integrationDetectionError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setTestHome(t, home)
			t.Setenv("PATH", filepath.Join(home, "path")+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
			t.Setenv("CURSOR_CLI_PATH", "")
			for name, help := range tc.files {
				writeFakeAgent(t, filepath.Join(home, name), help)
			}
			got, err := findRuntimeCLI(transcriptcapture.RuntimeCursor)
			if tc.found != "" {
				if err != nil || got != filepath.Join(home, tc.found) {
					t.Fatalf("selection = %q, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), cursorDesktopAppHint) {
				t.Fatalf("selection error does not say what the desktop app needs: %v", err)
			}
			if isGrok := errors.Is(err, errCursorCLIIsGrok); isGrok != (tc.state == integrationDetectionNotFound) {
				t.Fatalf("selection error = %v", err)
			}
			if detection := probeIntegrationRuntime(transcriptcapture.RuntimeCursor); detection.State != tc.state {
				t.Fatalf("detection = %#v, want %s", detection, tc.state)
			}
		})
	}
}

func TestCursorCommandsExplainThatCursorAgentIsGrok(t *testing.T) {
	skipRefusedRuntime(t, transcriptcapture.RuntimeCursor)
	restoreIntegrationCatalogHooks(t)
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("WITSELF_HOME", filepath.Join(home, ".witself"))
	t.Setenv("PATH", "/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("CURSOR_CLI_PATH", "")
	t.Setenv("CURSOR_CONFIG_DIR", "")
	tokenPath := filepath.Join(home, "agent.token")
	if err := os.WriteFile(tokenPath, []byte("agent-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(home, ".local", "bin", "cursor-agent")
	writeFakeAgent(t, command, grokAgentHelp)
	want := cursorCLIIsGrokError(command).Error()
	for _, part := range []string{"cursor-agent command here is Grok Build", "`witself install grok` connects the Grok Build terminal"} {
		if !strings.Contains(want, part) {
			t.Fatalf("message %q does not contain %q", want, part)
		}
	}

	// Leave every other tool out, whatever this machine has installed.
	probeRuntimeForIntegrationCatalog = func(runtimeName string) integrationDetection {
		if runtimeName == transcriptcapture.RuntimeCursor {
			return probeIntegrationRuntime(runtimeName)
		}
		return integrationDetection{State: integrationDetectionNotFound, Message: "no executable"}
	}
	stdout, stderr, code := captureIntegrationsCLI(t, func() int { return integrationsCmd(nil) })
	if code != 0 || stderr != "" || !strings.Contains(stdout, "\ncursor not found: "+want+"\n") ||
		strings.Contains(stdout, "no executable") || !strings.Contains(stdout, "0 need attention") {
		t.Fatalf("integrations = %d, stderr %q:\n%s", code, stderr, stdout)
	}
	stdout, stderr, code = captureIntegrationsCLI(t, func() int { return integrationsCmd([]string{"--json"}) })
	var report integrationsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || code != 0 {
		t.Fatalf("integrations --json = %d, %v, stderr %q", code, err, stderr)
	}
	for _, status := range report.Runtimes {
		if status.Runtime == transcriptcapture.RuntimeCursor &&
			(status.Detection.State != integrationDetectionNotFound || status.Detection.Message != want) {
			t.Fatalf("JSON detection = %#v", status.Detection)
		}
	}

	_, stderr, code = captureIntegrationsCLI(t, func() int {
		return installCmd([]string{"cursor", "--agent", "scott", "--endpoint", "https://127.0.0.1:1", "--token-file", tokenPath})
	})
	if code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("install cursor = %d, stderr %q", code, stderr)
	}
	stdout, _, _ = captureIntegrationsCLI(t, func() int { return installAllCmd([]string{"--agent", "scott", "--json"}) })
	var bulk bulkIntegrationReport
	if err := json.Unmarshal([]byte(stdout), &bulk); err != nil {
		t.Fatal(err)
	}
	for _, result := range bulk.Results {
		detail := ""
		if result.Runtime == transcriptcapture.RuntimeCursor {
			detail = want
		}
		if result.Result != "not detected" || result.Detail != detail {
			t.Fatalf("install all result = %#v, want detail %q", result, detail)
		}
	}
}

// An installed Cursor integration that cannot be refreshed must not look like
// one that was, and the command its detail names must work.
func TestInstallAllReportsInstalledCursorThatIsNowGrok(t *testing.T) {
	skipRefusedRuntime(t, transcriptcapture.RuntimeCursor)
	restoreIntegrationCatalogHooks(t)
	fixture := setupRollbackIntegrationFixture(t, "scott")
	fixture.runtimeCLI = filepath.Join(fixture.home, "bin", "cursor-agent")
	if err := os.MkdirAll(filepath.Dir(fixture.runtimeCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	setupCursorRollbackCLI(t, fixture, filepath.Join(fixture.home, ".cursor"))
	t.Setenv("PATH", "/usr/bin"+string(os.PathListSeparator)+"/bin")
	if code := installCmd([]string{
		"cursor", "--account", "default", "--realm", "default", "--agent", "scott", "--location", "home",
		"--endpoint", fixture.serverURL, "--token-file", fixture.tokenPath,
	}); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	rulePath, err := cursorMemoryRoutingPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulePath, []byte(olderCursorRule(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFakeAgent(t, fixture.runtimeCLI, grokAgentHelp)

	// Grok succeeds, so only Cursor decides the exit code.
	probeRuntimeForIntegrationCatalog = func(runtimeName string) integrationDetection {
		switch runtimeName {
		case transcriptcapture.RuntimeCursor:
			return probeIntegrationRuntime(runtimeName)
		case transcriptcapture.RuntimeGrokBuild:
			return integrationDetection{State: integrationDetectionAvailable, Executable: "/bin/grok"}
		}
		return integrationDetection{State: integrationDetectionNotFound, Message: "no executable"}
	}
	installOneIntegration = func([]string) int { return 0 }
	stdout, stderr, code := captureIntegrationsCLI(t, func() int { return installAllCmd([]string{"--json"}) })
	var bulk bulkIntegrationReport
	if err := json.Unmarshal([]byte(stdout), &bulk); err != nil {
		t.Fatalf("install all = %q, %q, %v", stdout, stderr, err)
	}
	if code != 1 || bulk.Summary.Succeeded != 1 || bulk.Summary.Failed != 1 {
		t.Fatalf("install all = %d, %#v, stderr %q", code, bulk.Summary, stderr)
	}
	for _, result := range bulk.Results {
		if result.Runtime != transcriptcapture.RuntimeCursor {
			continue
		}
		for _, want := range []string{
			"`witself install cursor --routing-only`", "`witself uninstall cursor`", cursorCLIIsGrokError(fixture.runtimeCLI).Error(),
		} {
			if result.Result != "failed" || !strings.Contains(result.Detail, want) {
				t.Fatalf("Cursor result = %#v, want failed with %q", result, want)
			}
		}
	}

	if code := installCmd([]string{"cursor", "--routing-only"}); code != 0 {
		t.Fatalf("install cursor --routing-only = %d", code)
	}
	if raw, err := os.ReadFile(rulePath); err != nil || !bytes.Contains(raw, []byte(cursorMemoryRoutingGrokNote)) {
		t.Fatalf("the rule was not refreshed: %v", err)
	}
}

// After an upgrade the installed rule is older than the program, and --verify
// must name the command that ends its failure.
func TestIntegrationsVerifyNamesTheCursorRuleRefresh(t *testing.T) {
	skipRefusedRuntime(t, transcriptcapture.RuntimeCursor)
	restoreIntegrationCatalogHooks(t)
	fixture := setupRollbackIntegrationFixture(t, "scott")
	fixture.runtimeCLI = filepath.Join(fixture.home, "cursor-agent")
	setupCursorRollbackCLI(t, fixture, filepath.Join(fixture.home, ".cursor"))
	probeRuntimeForIntegrationCatalog = func(string) integrationDetection {
		return integrationDetection{State: integrationDetectionNotFound}
	}
	if code := installCmd([]string{
		"cursor", "--account", "default", "--realm", "default", "--agent", "scott", "--location", "home",
		"--endpoint", fixture.serverURL, "--token-file", fixture.tokenPath,
	}); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	rulePath, err := cursorMemoryRoutingPath()
	if err != nil {
		t.Fatal(err)
	}
	const refresh = "`witself install cursor --routing-only`"
	verify := func() (string, int) {
		stdout, _, code := captureIntegrationsCLI(t, func() int { return integrationsCmd([]string{"--verify"}) })
		return stdout, code
	}
	for _, lose := range []func() error{
		func() error { return os.WriteFile(rulePath, []byte(olderCursorRule(t)), 0o600) },
		func() error { return os.Remove(rulePath) },
	} {
		if err := lose(); err != nil {
			t.Fatal(err)
		}
		if stdout, code := verify(); code != 1 || !strings.Contains(stdout, "cursor verification incomplete: ") || !strings.Contains(stdout, refresh) {
			t.Fatalf("verify = %d, want 1 and %s:\n%s", code, refresh, stdout)
		}
		if code := installCmd([]string{"cursor", "--routing-only"}); code != 0 {
			t.Fatalf("install cursor --routing-only = %d", code)
		}
		if stdout, code := verify(); code != 0 || !strings.Contains(stdout, "1 healthy") || strings.Contains(stdout, refresh) {
			t.Fatalf("verify after the refresh = %d:\n%s", code, stdout)
		}
	}

	// The refresh does not restore hooks.
	if err := os.Remove(filepath.Join(fixture.home, ".cursor", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	if stdout, code := verify(); code != 1 || !strings.Contains(stdout, "hooks are missing or stale") || strings.Contains(stdout, refresh) {
		t.Fatalf("verify without hooks = %d:\n%s", code, stdout)
	}
}

func TestIntegrationsLeavesOutTheGrokNoteWhenGrokIsConnected(t *testing.T) {
	const note = "cursor not found: the note"
	for _, tc := range []struct {
		name, grok, cursor string
		want               bool
	}{
		{"nothing connected", integrationStateNotInstalled, integrationStateNotInstalled, true},
		{"unreadable Grok record", integrationStateError, integrationStateNotInstalled, true},
		{"only Grok connected", integrationStateInstalled, integrationStateNotInstalled, false},
		{"both connected", integrationStateInstalled, integrationStateInstalled, true},
		{"Grok connected and an unreadable Cursor record", integrationStateInstalled, integrationStateError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var table bytes.Buffer
			writeIntegrationsTable(&table, integrationsReport{Runtimes: []integrationRuntimeStatus{
				{
					Runtime:     transcriptcapture.RuntimeCursor,
					Detection:   integrationDetection{State: integrationDetectionNotFound, Message: "the note", explain: true},
					Integration: integrationBindingStatus{State: tc.cursor},
				},
				{Runtime: transcriptcapture.RuntimeGrokBuild, Integration: integrationBindingStatus{State: tc.grok}},
			}})
			if got := strings.Contains(table.String(), note); got != tc.want {
				t.Fatalf("note shown = %t, want %t:\n%s", got, tc.want, table.String())
			}
		})
	}
}

func TestCursorUninstallOfAnOldRecordSaysThatItNeedsTheCLI(t *testing.T) {
	for _, tc := range []struct {
		name, help, cause string
	}{
		{"no CLI", "", "no cursor executable with MCP support was found"},
		{"Grok", grokAgentHelp, errCursorCLIIsGrok.Error()},
		{"unidentified", "broken\n", errRuntimeCLICapability.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := setupRollbackIntegrationFixture(t, "scott")
			bin := filepath.Join(fixture.home, ".local", "bin")
			t.Setenv("PATH", strings.Join([]string{bin, "/usr/bin", "/bin"}, string(os.PathListSeparator)))
			t.Setenv("CURSOR_CLI_PATH", "")
			t.Setenv("CURSOR_CONFIG_DIR", "")
			saveCursorRollbackBinding(t, fixture, "scott")
			if tc.help != "" {
				writeFakeAgent(t, filepath.Join(bin, "cursor-agent"), tc.help)
			}
			_, stderr, code := captureIntegrationsCLI(t, func() int { return uninstallCmd([]string{"cursor"}) })
			for _, want := range []string{
				"did not save the path of the Cursor CLI", "https://cursor.com/install", "run `witself uninstall cursor` again", tc.cause,
			} {
				if code != 1 || !strings.Contains(stderr, want) {
					t.Fatalf("uninstall = %d, want 1 and %q: %s", code, want, stderr)
				}
			}
			if strings.Contains(stderr, "`witself install") {
				t.Fatalf("the refusal also gives install instructions: %s", stderr)
			}
			if _, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCursor); err != nil {
				t.Fatalf("the refused uninstall changed the record: %v", err)
			}
		})
	}
}

func TestCursorWindowsLimitNamesTheProduct(t *testing.T) {
	const sentence = "Witself has not been tested with the native Windows version of the Cursor CLI or desktop app"
	if reason := integrationPlatformSupport(transcriptcapture.RuntimeCursor, "windows").Reason; !strings.Contains(reason, sentence) {
		t.Errorf("platform reason = %q, want %q", reason, sentence)
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(readme)), " "), sentence) {
		t.Errorf("README does not contain %q", sentence)
	}
}

func writeGrokOwnMCP(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".grok", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(grokOwnMCP), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Each case switches the recorded command from the Cursor CLI to Grok and then
// takes one of the paths that enable or disable the Witself server.
func TestCursorNeverChangesApprovalThroughGrok(t *testing.T) {
	saveInstalled := func(t *testing.T, cfg transcriptcapture.Config) {
		t.Helper()
		if err := transcriptcapture.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name        string
		installed   bool
		run         func(t *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error
		wantError   bool
		wantBinding bool
	}{
		{name: "register", wantError: true, run: func(_ *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error {
			return registerGenericMCP(fixture.cli, cfg, nil)
		}},
		{name: "unregister", installed: true, run: func(_ *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error {
			return unregisterGenericMCP(fixture.cli, cfg)
		}},
		{name: "restore a removed binding", wantBinding: true, run: func(_ *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error {
			return restoreGenericMCPBinding(fixture.cli, &cfg, &cfg)
		}},
		{name: "recover an interrupted uninstall", installed: true, wantBinding: true, run: func(t *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error {
			_, _, before, err := inspectGenericMCP(cfg)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := beginGenericProviderUninstallTransaction(cfg, cfg, before)
			if err != nil {
				t.Fatal(err)
			}
			if err := removeGenericMCPUnchecked(fixture.cli, cfg); err != nil {
				t.Fatal(err)
			}
			return restoreGenericProviderTransactionPreimage(journal)
		}},
		{name: "recover an interrupted install", wantBinding: true, run: func(t *testing.T, fixture genericProviderTestFixture, cfg transcriptcapture.Config) error {
			skipRefusedRuntime(t, transcriptcapture.RuntimeCursor) // the recovery also checks Cursor's hooks
			before, err := prepareGenericMCPInstallSnapshot(fixture.cli, cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := beginGenericProviderInstallTransaction(nil, nil, cfg, cfg, before); err != nil {
				t.Fatal(err)
			}
			saveInstalled(t, cfg)
			return recoverGenericProviderTransaction(transcriptcapture.RuntimeCursor)
		}},
		{name: "legacy register", wantError: true, run: func(_ *testing.T, fixture genericProviderTestFixture, _ transcriptcapture.Config) error {
			return registerMCP(transcriptcapture.RuntimeCursor, fixture.cli, fixture.witself, "default", "default", "provider-test-bot", "home")
		}},
		{name: "legacy unregister", installed: true, run: func(_ *testing.T, fixture genericProviderTestFixture, _ transcriptcapture.Config) error {
			return unregisterMCP(transcriptcapture.RuntimeCursor, fixture.cli)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCursor)
			fixture.seedNonTargetConfig(t)
			cfg := genericTransactionConfig(fixture)
			if tc.installed {
				if err := registerGenericMCP(fixture.cli, cfg, nil); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(fixture.logPath); err != nil {
					t.Fatal(err)
				}
			}
			grokConfig := writeGrokOwnMCP(t)
			t.Setenv(fakeCursorIsGrokEnv, "1")
			err := tc.run(t, fixture, cfg)
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v, want error %t", err, tc.wantError)
			}
			if tc.wantError && !errors.Is(err, errCursorCLIIsGrok) {
				t.Fatalf("error does not say that the command is Grok: %v", err)
			}
			if raw, readErr := os.ReadFile(grokConfig); readErr != nil || string(raw) != grokOwnMCP {
				t.Fatalf("Grok's own registration changed: %q, %v", raw, readErr)
			}
			for _, call := range fixture.invocations(t) {
				if strings.Join(call.Args, " ") != "mcp --help" {
					t.Fatalf("Grok was asked to run %q", call.Args)
				}
			}
			if _, exists, _, inspectErr := inspectGenericMCP(cfg); inspectErr != nil || exists != tc.wantBinding {
				t.Fatalf("Cursor's file has the entry: %t, %v; want %t", exists, inspectErr, tc.wantBinding)
			}
		})
	}
}

const cursorApprovalCommand = "`cursor-agent mcp enable witself`"

// A command that does not identify itself can be a Cursor CLI whose probe timed
// out. Its approval then stays missing, so a rollback or recovery that puts the
// entry back must say how to approve it.
func TestCursorRecoveryNamesTheMissingApproval(t *testing.T) {
	const (
		identified = iota
		unidentified
		missing
		grok
	)
	register := func(t *testing.T, cfg transcriptcapture.Config) {
		t.Helper()
		if err := registerGenericMCP(cfg.RuntimeCLICommand, cfg, nil); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func(t *testing.T, cfg transcriptcapture.Config) genericMCPConfigSnapshot {
		t.Helper()
		_, _, before, err := inspectGenericMCP(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return before
	}
	for _, path := range []struct {
		name        string
		prepare     func(t *testing.T, cfg transcriptcapture.Config)
		run         func(cfg transcriptcapture.Config) error
		fails       bool // without a Cursor CLI
		wantBinding bool
	}{
		{name: "rolled-back uninstall", wantBinding: true, run: func(cfg transcriptcapture.Config) error {
			return restoreGenericMCPBinding(cfg.RuntimeCLICommand, &cfg, &cfg)
		}},
		{name: "rolled-back first install", prepare: register, run: func(cfg transcriptcapture.Config) error {
			return restoreGenericMCPBinding(cfg.RuntimeCLICommand, nil, &cfg)
		}},
		{name: "failed reinstall", wantBinding: true, fails: true, prepare: register, run: func(cfg transcriptcapture.Config) error {
			next := cfg
			next.Agent = "another-bot"
			return registerGenericMCP(cfg.RuntimeCLICommand, next, &cfg)
		}},
		{name: "recovered uninstall", wantBinding: true, prepare: func(t *testing.T, cfg transcriptcapture.Config) {
			skipRefusedRuntime(t, transcriptcapture.RuntimeCursor) // the recovery also checks Cursor's hooks
			register(t, cfg)
			if err := transcriptcapture.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
			saved, err := transcriptcapture.LoadConfig(cfg.Runtime)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := beginGenericProviderUninstallTransaction(saved, cfg, snapshot(t, cfg)); err != nil {
				t.Fatal(err)
			}
			if err := removeGenericMCPUnchecked(cfg.RuntimeCLICommand, cfg); err != nil {
				t.Fatal(err)
			}
		}, run: func(cfg transcriptcapture.Config) error { return recoverGenericProviderTransaction(cfg.Runtime) }},
		{name: "recovered install", wantBinding: true, prepare: func(t *testing.T, cfg transcriptcapture.Config) {
			skipRefusedRuntime(t, transcriptcapture.RuntimeCursor) // the recovery also checks Cursor's hooks
			if _, err := beginGenericProviderInstallTransaction(nil, nil, cfg, cfg, snapshot(t, cfg)); err != nil {
				t.Fatal(err)
			}
			if err := transcriptcapture.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
		}, run: func(cfg transcriptcapture.Config) error { return recoverGenericProviderTransaction(cfg.Runtime) }},
	} {
		for state, name := range []string{"identified", "unidentified", "missing", "Grok"} {
			t.Run(path.name+"/"+name, func(t *testing.T) {
				fixture := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCursor)
				fixture.seedNonTargetConfig(t)
				cfg := genericTransactionConfig(fixture)
				cfg.RuntimeCLICommand = filepath.Join(fixture.root, "bin", filepath.Base(fixture.cli))
				if err := os.Mkdir(filepath.Dir(cfg.RuntimeCLICommand), 0o700); err != nil {
					t.Fatal(err)
				}
				copyGenericProviderFixture(t, cfg.RuntimeCLICommand)
				if path.prepare != nil {
					path.prepare(t, cfg)
				}
				switch state {
				case unidentified:
					t.Setenv(fakeGenericLargeOutputEnv, "1")
				case missing:
					if err := os.Remove(cfg.RuntimeCLICommand); err != nil {
						t.Fatal(err)
					}
				case grok:
					writeGrokOwnMCP(t)
					t.Setenv(fakeCursorIsGrokEnv, "1")
				}
				var err error
				_, stderr, _ := captureIntegrationsCLI(t, func() int { err = path.run(cfg); return 0 })
				if wantError := path.fails && state != identified; (err != nil) != wantError {
					t.Fatalf("error = %v, want error %t", err, wantError)
				}
				if want := path.wantBinding && state == unidentified; strings.Contains(stderr, cursorApprovalCommand) != want {
					t.Fatalf("names the approval command = %t, want %t: %q", !want, want, stderr)
				}
				if _, exists, _, err := inspectGenericMCP(cfg); err != nil || exists != path.wantBinding {
					t.Fatalf("Cursor's file has the entry: %t, %v; want %t", exists, err, path.wantBinding)
				}
			})
		}
	}
}

func TestCursorUninstallWorksWithoutTheRecordedCLI(t *testing.T) {
	skipRefusedRuntime(t, transcriptcapture.RuntimeCursor)
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		lose  func(t *testing.T, cli string)
		warns bool // the rolled-back uninstall names the approval command
	}{
		{name: "missing", lose: func(t *testing.T, cli string) { must(t, os.Remove(cli)) }},
		{name: "now Grok", lose: func(t *testing.T, cli string) {
			copyGenericProviderFixture(t, cli)
			t.Setenv(fakeCursorIsGrokEnv, "1")
		}},
		{name: "not executable", warns: true, lose: func(t *testing.T, cli string) { must(t, os.Chmod(cli, 0o600)) }},
		{name: "directory", warns: true, lose: func(t *testing.T, cli string) {
			must(t, os.Remove(cli))
			must(t, os.Mkdir(cli, 0o700))
		}},
		{name: "symlink loop", warns: true, lose: func(t *testing.T, cli string) {
			must(t, os.Remove(cli))
			must(t, os.Symlink(cli, cli))
		}},
		{name: "below a file", warns: true, lose: func(t *testing.T, cli string) {
			must(t, os.RemoveAll(filepath.Dir(cli)))
			must(t, os.WriteFile(filepath.Dir(cli), nil, 0o600))
		}},
		{name: "unreadable parent", warns: true, lose: func(t *testing.T, cli string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every directory")
			}
			must(t, os.Chmod(filepath.Dir(cli), 0))
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(cli), 0o700) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := setupRollbackIntegrationFixture(t, "scott")
			cursorHome := filepath.Join(fixture.home, ".cursor")
			fixture.runtimeCLI = filepath.Join(fixture.home, "first", "cursor-agent")
			if err := os.MkdirAll(filepath.Dir(fixture.runtimeCLI), 0o700); err != nil {
				t.Fatal(err)
			}
			setupCursorRollbackCLI(t, fixture, cursorHome)
			install := []string{
				"cursor", "--account", "default", "--realm", "default", "--agent", "scott",
				"--location", "home", "--capture", "raw", "--endpoint", fixture.serverURL,
				"--token-file", fixture.tokenPath,
			}
			for name, raw := range map[string]string{
				"mcp.json":        `{"mcpServers":{"existing":{"command":"existing-mcp"}},"other":true}`,
				"hooks.json":      `{"version":1,"hooks":{"stop":[{"command":"existing-hook"}]}}`,
				"cli-config.json": `{"permissions":{"allow":["Shell(ls)"],"deny":[]}}`,
			} {
				if err := os.MkdirAll(cursorHome, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cursorHome, name), []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if code := installCmd(install); code != 0 {
				t.Fatalf("install code = %d", code)
			}
			rulePath, err := cursorMemoryRoutingPath()
			if err != nil {
				t.Fatal(err)
			}
			paths := []string{rulePath}
			for _, name := range []string{"mcp.json", "hooks.json", "cli-config.json"} {
				paths = append(paths, filepath.Join(cursorHome, name))
			}
			installed := map[string][]byte{}
			for _, path := range paths {
				raw, err := os.ReadFile(path)
				if err != nil || !bytes.Contains(raw, []byte("itself")) {
					t.Fatalf("installed %s = %q, %v", path, raw, err)
				}
				installed[path] = raw
			}
			requireInstalled := func(when string) {
				t.Helper()
				for path, want := range installed {
					if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
						t.Fatalf("%s: %s = %q, %v; want %q", when, path, got, err, want)
					}
				}
			}

			grokConfig := writeGrokOwnMCP(t)
			tc.lose(t, fixture.runtimeCLI)
			if err := os.WriteFile(fixture.mcpLogPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			// The ownership checks and the rollback do not depend on the CLI.
			mcpPath := filepath.Join(cursorHome, "mcp.json")
			changed := bytes.Replace(installed[mcpPath], []byte(`"scott"`), []byte(`"someone-else"`), 1)
			if err := os.WriteFile(mcpPath, changed, 0o600); err != nil {
				t.Fatal(err)
			}
			if code := uninstallCmd([]string{"cursor"}); code != 1 {
				t.Fatalf("uninstall of a changed entry = %d, want 1", code)
			}
			if got, err := os.ReadFile(mcpPath); err != nil || !bytes.Equal(got, changed) {
				t.Fatalf("refused uninstall changed the entry: %q, %v", got, err)
			}
			if err := os.WriteFile(mcpPath, installed[mcpPath], 0o600); err != nil {
				t.Fatal(err)
			}
			originalRemove := removeRuntimeIntegrationConfig
			removeRuntimeIntegrationConfig = func(string) error { return os.ErrPermission }
			t.Cleanup(func() { removeRuntimeIntegrationConfig = originalRemove })
			_, stderr, code := captureIntegrationsCLI(t, func() int { return uninstallCmd([]string{"cursor"}) })
			if code != 1 || strings.Contains(stderr, cursorApprovalCommand) != tc.warns {
				t.Fatalf("failing uninstall = %d, want 1; names the approval command = %t, want %t: %s", code, !tc.warns, tc.warns, stderr)
			}
			requireInstalled("after the rolled-back uninstall")
			removeRuntimeIntegrationConfig = originalRemove

			if code := uninstallCmd([]string{"cursor"}); code != 0 {
				t.Fatalf("uninstall code = %d", code)
			}
			if _, err := os.Stat(rulePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rule remains: %v", err)
			}
			for _, path := range paths[1:] {
				raw, err := os.ReadFile(path)
				if err != nil || bytes.Contains(raw, []byte("itself")) {
					t.Fatalf("Witself remains in %s: %q, %v", path, raw, err)
				}
			}
			for path, want := range map[string]string{
				paths[1]: "existing-mcp", paths[2]: "existing-hook", paths[3]: "Shell(ls)",
			} {
				if raw, err := os.ReadFile(path); err != nil || !bytes.Contains(raw, []byte(want)) {
					t.Fatalf("user content %q is gone from %s: %q, %v", want, path, raw, err)
				}
			}
			if _, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCursor); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("integration record remains: %v", err)
			}
			log, err := os.ReadFile(fixture.mcpLogPath)
			if err != nil || strings.Contains(string(log), "able witself") {
				t.Fatalf("approval commands ran: %q, %v", log, err)
			}
			if raw, err := os.ReadFile(grokConfig); err != nil || string(raw) != grokOwnMCP {
				t.Fatalf("Grok's own registration changed: %q, %v", raw, err)
			}

			fixture.runtimeCLI = filepath.Join(fixture.home, "second", "cursor-agent")
			if err := os.MkdirAll(filepath.Dir(fixture.runtimeCLI), 0o700); err != nil {
				t.Fatal(err)
			}
			setupCursorRollbackCLI(t, fixture, cursorHome)
			if code := installCmd(install); code != 0 {
				t.Fatalf("install with the new path = %d", code)
			}
			cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCursor)
			if err != nil || cfg.RuntimeCLICommand != fixture.runtimeCLI {
				t.Fatalf("new record = %q, %v", cfg.RuntimeCLICommand, err)
			}
		})
	}
}

func TestCursorRuleYieldsToGrokInstructions(t *testing.T) {
	_, body, found := strings.Cut(string(cursorMemoryRoutingBlock), "alwaysApply: true\n---\n")
	if !found {
		t.Fatal("Cursor rule has no frontmatter")
	}
	paragraph, _, _ := strings.Cut(body, "\n\n")
	for _, want := range []string{
		"Grok Build terminal session", "managed Witself section of Grok's own `AGENTS.md` is also loaded",
		"follow that section and ignore this rule",
	} {
		if !strings.Contains(paragraph, want) {
			t.Errorf("first paragraph of the rule does not contain %q: %q", want, paragraph)
		}
	}
	// Grok passes both texts to its model without file names, so the paragraph
	// names the heading that the model can see.
	heading, _, _ := strings.Cut(strings.TrimPrefix(grokMemoryRoutingInstructions, "## "), "\n")
	if heading == "" || !strings.Contains(paragraph, `"`+heading+`"`) {
		t.Errorf("first paragraph of the rule does not name Grok's heading %q: %q", heading, paragraph)
	}
}

// olderCursorRule is the managed rule as releases before the Grok paragraph
// wrote it.
func olderCursorRule(t *testing.T) string {
	t.Helper()
	older := strings.Replace(string(cursorMemoryRoutingBlock), cursorMemoryRoutingGrokNote+"\n\n", "", 1)
	if older == string(cursorMemoryRoutingBlock) {
		t.Fatal("the current rule has no Grok paragraph")
	}
	return older + "\n"
}

func TestGrokCompatibilityWarningMatchesTheRuleOnDisk(t *testing.T) {
	const (
		yields  = "the rule tells Grok to follow the Witself section of its own AGENTS.md instead"
		refresh = "`witself install cursor --routing-only`"
	)
	for _, tc := range []struct {
		name string
		rule string // empty: no file
		want string
		not  string
	}{
		{"current", string(cursorMemoryRoutingBlock) + "\n", yields, refresh},
		{"older", olderCursorRule(t), refresh, yields},
		{"unreadable", "", refresh, yields},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), cursorMemoryRoutingRuleFile)
			if tc.rule != "" {
				if err := os.WriteFile(path, []byte(tc.rule), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var warnings bytes.Buffer
			writeGrokCompatibilityWarnings(&warnings, grokCompatibilityReport{CursorRules: []string{path}})
			if got := warnings.String(); !strings.Contains(got, path) || !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) {
				t.Fatalf("warning = %q, want %q and not %q", got, tc.want, tc.not)
			}
		})
	}
}

func TestGrokCompatibilityWarnsAboutWitselfCursorRule(t *testing.T) {
	const rule = "/home/test/.cursor/rules/witself-memory-routing.mdc"
	for _, tc := range []struct {
		name         string
		instructions string
		want         []string
	}{
		{"loaded", `,"projectInstructions":[{"path":"/home/test/.grok/AGENTS.md","scope":"global","fileType":"agents_md","sizeBytes":3,"approxTokens":0},{"path":"` + rule + `","scope":"global","fileType":"rule"}]`, []string{rule}},
		{"loaded beside unknown entries", `,"projectInstructions":["text",7,null,{"path":9},{"path":"` + rule + `"}]`, []string{rule}},
		{"disabled by rules=false", `,"projectInstructions":[{"path":"` + rule + `","vendor":"cursor","compatibilityStatus":"disabled"}]`, nil},
		{"enabled", `,"projectInstructions":[{"path":"` + rule + `","vendor":"cursor","compatibilityStatus":"enabled"}]`, []string{rule}},
		{"another Cursor rule", `,"projectInstructions":[{"path":"/home/test/.cursor/rules/mine.mdc"}]`, nil},
		{"missing", ``, nil},
		{"null", `,"projectInstructions":null`, nil},
		{"object", `,"projectInstructions":{"path":"` + rule + `"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := parseGrokCompatibilityInspection([]byte(`{"grokVersion":"2.0.25","hooks":[],"mcpServers":[]` + tc.instructions + `}`))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(report.CursorRules, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("Cursor rules = %q, want %q", report.CursorRules, tc.want)
			}
			if err := validateGrokCompatibilityReport(report, "/bin/witself"); err != nil {
				t.Fatalf("the rule blocked the install: %v", err)
			}
			var warnings bytes.Buffer
			writeGrokCompatibilityWarnings(&warnings, report)
			if len(tc.want) == 0 {
				if warnings.Len() != 0 {
					t.Fatalf("unexpected warning: %s", warnings.String())
				}
				return
			}
			for _, want := range []string{rule, "rules=false under [compat.cursor]", "affects all Cursor rules"} {
				if !strings.Contains(warnings.String(), want) {
					t.Errorf("warning does not contain %q: %s", want, warnings.String())
				}
			}
		})
	}
}
