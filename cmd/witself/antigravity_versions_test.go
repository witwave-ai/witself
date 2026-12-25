package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// installAntigravityVersionFixture connects the given version of the fake
// Antigravity for a user who already has a server of their own.
func installAntigravityVersionFixture(t *testing.T, version string) (portableProviderContract, transcriptcapture.Config) {
	t.Helper()
	fixture := setupPortableProviderContract(t, "antigravity")
	fixture.provider.useVersion(t, version)
	t.Setenv("ANTIGRAVITY_CLI_PATH", fixture.provider.Path)
	writeJSONFile(t, filepath.Join(fixture.home, ".gemini", "config", "mcp_config.json"), map[string]any{
		"mcpServers": map[string]any{"notes": map[string]any{"command": "/notes/server", "args": []string{"--book", "private"}}},
	})
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, cfg
}

// rewriteAntigravityServers saves the shared file as "agy mcp" 1.6.4 does:
// sorted keys, two spaces, every entry kept.
func rewriteAntigravityServers(t *testing.T, cfg transcriptcapture.Config, change func(name string, servers map[string]any)) {
	t.Helper()
	document := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)
	name, err := antigravityMCPServerName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	change(name, document["mcpServers"].(map[string]any))
	writeJSONFile(t, cfg.RuntimeMCPConfigPath, document)
}

func assertAntigravityRemoved(t *testing.T, cfg transcriptcapture.Config) {
	t.Helper()
	assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeAntigravity)
	if _, err := os.Lstat(cfg.RuntimePluginPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plugin remains after uninstall: %v", err)
	}
	if _, err := os.Lstat(antigravityTransactionPath(cfg.RuntimeConfigRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal remains after uninstall: %v", err)
	}
	servers := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)["mcpServers"].(map[string]any)
	if len(servers) != 1 || servers["notes"] == nil {
		t.Fatalf("servers after uninstall = %v", servers)
	}
}

// Antigravity drops a tool whose full name leaves this alphabet or is longer
// than 64 characters: "tool witself.self.show is not enabled for server …".
func TestAntigravityOffersOnlyUsableToolNames(t *testing.T) {
	const serverName = "ws-0123456789abcdef"
	usable := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	profiles, _ := mcpToolMatrixProfiles(t, transcriptcapture.RuntimeAntigravity, nil)
	offered := map[string]bool{}
	for tool := range profiles[mcpServerOptions{Profile: mcpProfileFull}] {
		full := "mcp_" + serverName + "_" + tool
		offered[full] = true
		if !usable.MatchString(full) {
			t.Errorf("Antigravity drops the tool %q", full)
		}
	}
	if len(offered) < 100 {
		t.Fatalf("server offers %d tools", len(offered))
	}
	instructions := antigravityMCPInstructions(mcpInstructions(transcriptcapture.RuntimeAntigravity, "witself_self_show", "witself_message_list"), serverName)
	named := regexp.MustCompile("`(mcp_" + serverName + "_witself[a-z0-9_.-]*[a-z0-9])`")
	for place, text := range map[string]string{
		"rule": antigravityRoutingInstructions(serverName), "server instructions": instructions,
	} {
		names := named.FindAllStringSubmatch(text, -1)
		if len(names) == 0 {
			t.Errorf("the %s name no tool", place)
		}
		for _, name := range names {
			if !offered[name[1]] {
				t.Errorf("the %s name %s, which the server does not offer", place, name[1])
			}
		}
	}
}

// installAntigravityRuleOf0345 turns an installation into the one that Witself
// 0.0.345 leaves with an Antigravity before 1.4.1: a rule without a trigger
// that names dotted tools.
func installAntigravityRuleOf0345(t *testing.T, cfg transcriptcapture.Config) transcriptcapture.Config {
	t.Helper()
	current, err := verifiedAntigravitySourceBundle(cfg)
	if err != nil {
		t.Fatal(err)
	}
	serverName, err := antigravityMCPServerName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rule := strings.TrimPrefix(string(current.files["rules/witself.md"]), "---\ntrigger: always_on\n---\n\n")
	rule = regexp.MustCompile("mcp_"+serverName+"_witself[a-z_]+").ReplaceAllStringFunc(rule, func(name string) string {
		tool := strings.TrimPrefix(name, "mcp_"+serverName+"_")
		return "mcp_" + serverName + "_" + strings.ReplaceAll(tool, "_", ".")
	})
	old := antigravityPluginBundle{files: map[string][]byte{"plugin.json": current.files["plugin.json"], "rules/witself.md": []byte(rule)}}
	if err := installAntigravityBundleDirectory(cfg.RuntimePluginPath, old, &current); err != nil {
		t.Fatal(err)
	}
	if err := removeExactAntigravityBundleDirectory(cfg.RuntimePluginSource, current); err != nil {
		t.Fatal(err)
	}
	cfg.RuntimePluginDigest = old.digest()
	cfg.RuntimePluginSource = filepath.Join(filepath.Dir(cfg.RuntimePluginSource), cfg.RuntimePluginDigest)
	if err := installAntigravityBundleDirectory(cfg.RuntimePluginSource, old, nil); err != nil {
		t.Fatal(err)
	}
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAntigravityInstallationOf0345IsReportedReplacedAndRemoved(t *testing.T) {
	t.Run("reconnect", func(t *testing.T) {
		fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
		installAntigravityRuleOf0345(t, cfg)
		if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationIncomplete ||
			!strings.Contains(status.Message, "run `witself install antigravity` again") {
			t.Fatalf("verification of the old rule = %#v", status)
		}
		if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 0 {
			t.Fatalf("reconnect code = %d", code)
		}
		if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
			t.Fatalf("verification after reconnect = %#v", status)
		}
	})
	t.Run("uninstall", func(t *testing.T) {
		_, cfg := installAntigravityVersionFixture(t, "1.6.4")
		old := installAntigravityRuleOf0345(t, cfg)
		if code := uninstallCmd([]string{"antigravity"}); code != 0 {
			t.Fatalf("uninstall code = %d", code)
		}
		assertAntigravityRemoved(t, old)
	})
}

// "agy plugin uninstall" deletes the plugin directory and "agy mcp remove" the
// server entry. Witself's record stays, so both ways out must keep working.
func TestAntigravityMissingPiecesArePutBack(t *testing.T) {
	pluginUninstall := func(t *testing.T, cfg transcriptcapture.Config) {
		t.Helper()
		if err := os.RemoveAll(cfg.RuntimePluginPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg.RuntimeConfigRoot, "import_manifest.json"), []byte("{\n  \"imports\": null\n}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mcpRemove := func(t *testing.T, cfg transcriptcapture.Config) {
		t.Helper()
		rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { delete(servers, name) })
	}
	for _, test := range []struct {
		name   string
		remove []func(*testing.T, transcriptcapture.Config)
	}{
		{"agy plugin uninstall", []func(*testing.T, transcriptcapture.Config){pluginUninstall}},
		{"agy mcp remove", []func(*testing.T, transcriptcapture.Config){mcpRemove}},
		{"both", []func(*testing.T, transcriptcapture.Config){pluginUninstall, mcpRemove}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
			remove := func() {
				for _, step := range test.remove {
					step(t, cfg)
				}
				if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationIncomplete ||
					!strings.Contains(status.Message, "run `witself install antigravity` again") {
					t.Fatalf("verification = %#v", status)
				}
			}
			remove()
			if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 0 {
				t.Fatalf("reconnect code = %d", code)
			}
			if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
				t.Fatalf("verification after reconnect = %#v", status)
			}
			remove()
			if code := uninstallCmd([]string{"antigravity"}); code != 0 {
				t.Fatalf("uninstall code = %d", code)
			}
			assertAntigravityRemoved(t, cfg)
		})
	}

	// One piece is gone and the other was changed by someone else: nothing is
	// put back, and the change stays.
	t.Run("missing beside changed", func(t *testing.T) {
		fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
		rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) {
			servers[name].(map[string]any)["timeoutSeconds"] = 90
		})
		if err := os.RemoveAll(cfg.RuntimePluginPath); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(cfg.RuntimeMCPConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 1 {
			t.Fatalf("reconnect code = %d", code)
		}
		if code := uninstallCmd([]string{"antigravity"}); code != 1 {
			t.Fatalf("uninstall code = %d", code)
		}
		if after, err := os.ReadFile(cfg.RuntimeMCPConfigPath); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("changed entry was touched: %s, %v", after, err)
		}
		if _, err := os.Lstat(cfg.RuntimePluginPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plugin was put back beside a changed entry: %v", err)
		}
	})
}

func TestAntigravityRefusalsSayWhatToDo(t *testing.T) {
	for _, test := range []struct {
		name  string
		drift func(t *testing.T, cfg transcriptcapture.Config, serverName string)
		want  string
	}{
		// "agy mcp disable" adds exactly this field; "enable" removes it.
		{"server turned off", func(t *testing.T, cfg transcriptcapture.Config, _ string) {
			t.Helper()
			rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) {
				servers[name].(map[string]any)["disabled"] = true
			})
		}, "run `agy mcp enable <server>`"},
		{"entry changed", func(t *testing.T, cfg transcriptcapture.Config, _ string) {
			t.Helper()
			rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) {
				servers[name].(map[string]any)["env"] = map[string]any{"WITSELF_HOME": "/someone/else"}
			})
		}, "remove the entry with `agy mcp remove <server>`"},
		{"file with a comment", func(t *testing.T, cfg transcriptcapture.Config, _ string) {
			t.Helper()
			raw, err := os.ReadFile(cfg.RuntimeMCPConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg.RuntimeMCPConfigPath, append([]byte("// my servers\n"), raw...), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "take out comments and trailing commas"},
		{"writable by others", func(t *testing.T, cfg transcriptcapture.Config, _ string) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("Windows has no Unix file mode")
			}
			if err := os.Chmod(cfg.RuntimeMCPConfigPath, 0o666); err != nil {
				t.Fatal(err)
			}
		}, "run `chmod 600 <file>`"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
			serverName, err := antigravityMCPServerName(cfg)
			if err != nil {
				t.Fatal(err)
			}
			test.drift(t, cfg, serverName)
			before, err := os.ReadFile(cfg.RuntimeMCPConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.NewReplacer("<server>", serverName, "<file>", cfg.RuntimeMCPConfigPath).Replace(test.want)
			if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationDrifted || !strings.Contains(status.Message, want) {
				t.Fatalf("verification = %#v, want %q", status, want)
			}
			if err := preflightAntigravityInstall(cfg, &cfg); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("install refusal = %v, want %q", err, want)
			}
			if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 1 {
				t.Fatalf("install code = %d", code)
			}
			if code := uninstallCmd([]string{"antigravity"}); code != 1 {
				t.Fatalf("uninstall code = %d", code)
			}
			if after, err := os.ReadFile(cfg.RuntimeMCPConfigPath); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("refused file was touched: %s, %v", after, err)
			}
		})
	}
}

// "agy mcp add" of versions 1.1.16 to 1.5.28 saved the file with mode 0644.
func TestAntigravityAcceptsTheFileModeOfOlderVersions(t *testing.T) {
	_, cfg := installAntigravityVersionFixture(t, "1.6.4")
	rewriteAntigravityServers(t, cfg, func(_ string, servers map[string]any) {
		servers["other"] = map[string]any{"command": "/bin/true", "disabled": false}
	})
	if err := os.Chmod(cfg.RuntimeMCPConfigPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
	if code := uninstallCmd([]string{"antigravity"}); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	servers := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)["mcpServers"].(map[string]any)
	assertJSONEquivalent(t, servers["other"], map[string]any{"command": "/bin/true", "disabled": false})
}

func TestAntigravityVerifyReportsAPluginTurnedOff(t *testing.T) {
	fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
	name := filepath.Base(cfg.RuntimePluginPath)
	settings := filepath.Join(cfg.RuntimeConfigRoot, "config.json")
	// The bytes that "agy plugin disable" and "enable" 1.6.4 write.
	write := func(enabled bool) {
		t.Helper()
		raw, err := json.MarshalIndent(map[string]any{"plugins": map[string]any{name: map[string]any{"enabled": enabled}}}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settings, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(false)
	if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationIncomplete ||
		!strings.Contains(status.Message, "run `agy plugin enable "+name+"`") {
		t.Fatalf("verification of a plugin that is off = %#v", status)
	}
	write(true)
	if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
		t.Fatalf("verification of a plugin that is on = %#v", status)
	}
	write(false)
	// Connecting again does not turn on what the user turned off, and says so.
	if code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)) }); code != 0 ||
		!strings.Contains(output, "run `agy plugin enable "+name+"`") {
		t.Fatalf("reconnect code = %d: %s", code, output)
	}
	if code := uninstallCmd([]string{"antigravity"}); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	assertAntigravityRemoved(t, cfg)
}

// An interrupted first install is taken back by uninstall, and that is no
// failure.
func TestAntigravityInterruptedInstallCanBeRemoved(t *testing.T) {
	_, cfg := installAntigravityVersionFixture(t, "1.6.4")
	if _, err := beginAntigravityTransaction(antigravityTransactionInstall, nil, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(cfg.RuntimePluginPath); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := captureIntegrationsCLI(t, func() int { return uninstallCmd([]string{"antigravity"}) })
	if code != 0 || !strings.Contains(stdout, "recovered and removed interrupted antigravity install") || strings.Contains(stderr, "no changes made") {
		t.Fatalf("uninstall code = %d: %s%s", code, stdout, stderr)
	}
	assertAntigravityRemoved(t, cfg)
}

// Without Witself's record its plugin and server entry are not claimed, and the
// messages name the thing and the command that removes it.
func TestAntigravityUnrecordedPiecesSayWhatToDo(t *testing.T) {
	fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
	serverName, err := antigravityMCPServerName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path, err := transcriptcapture.ConfigPath(cfg.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	refused := func(wants ...string) {
		t.Helper()
		code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)) })
		if code != 1 {
			t.Fatalf("install code = %d: %s", code, output)
		}
		for _, want := range wants {
			if !strings.Contains(output, want) {
				t.Fatalf("message %q lacks %q", output, want)
			}
		}
	}
	refused(serverName, cfg.RuntimeMCPConfigPath, "run `agy mcp remove "+serverName+"`")
	rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { delete(servers, name) })
	refused(cfg.RuntimePluginPath, "run `agy plugin uninstall "+filepath.Base(cfg.RuntimePluginPath)+"`")
	// What "agy plugin uninstall" does.
	if err := os.RemoveAll(cfg.RuntimePluginPath); err != nil {
		t.Fatal(err)
	}
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 0 {
		t.Fatalf("install code after the advice = %d", code)
	}
}

func TestAntigravityChangedPluginSaysWhatToDo(t *testing.T) {
	fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
	rule := filepath.Join(cfg.RuntimePluginPath, "rules", "witself.md")
	raw, err := os.ReadFile(rule)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rule, append(raw, "\nMy own line.\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	advice := "`agy plugin uninstall " + filepath.Base(cfg.RuntimePluginPath) + "`"
	if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationDrifted || !strings.Contains(status.Message, advice) {
		t.Fatalf("verification = %#v", status)
	}
	for command, run := range map[string]func() int{
		"install":   func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)) },
		"uninstall": func() int { return uninstallCmd([]string{"antigravity"}) },
	} {
		if code, output := captureCommandError(t, run); code != 1 || !strings.Contains(output, advice) {
			t.Fatalf("%s code = %d: %s", command, code, output)
		}
	}
	// What "agy plugin uninstall" does.
	if err := os.RemoveAll(cfg.RuntimePluginPath); err != nil {
		t.Fatal(err)
	}
	if code := uninstallCmd([]string{"antigravity"}); code != 0 {
		t.Fatalf("uninstall code after the advice = %d", code)
	}
	assertAntigravityRemoved(t, cfg)
}

// prepareAntigravityUpgrade stages the next connection, which has another command.
func prepareAntigravityUpgrade(t *testing.T, home string, previous transcriptcapture.Config) (transcriptcapture.Config, antigravityPluginBundle) {
	t.Helper()
	desired := previous
	desired.MCPCommand = filepath.Join(home, "witself-upgrade")
	if err := os.WriteFile(desired.MCPCommand, []byte("upgrade preview\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bundle, err := antigravityBundleFromConfig(desired)
	if err != nil {
		t.Fatal(err)
	}
	desired.RuntimePluginDigest = bundle.digest()
	desired.RuntimePluginSource = filepath.Join(
		desired.MCPEnvironment["WITSELF_HOME"], "integrations", "antigravity", "bundles", desired.RuntimePluginDigest,
	)
	if err := stageAntigravitySourceBundle(desired); err != nil {
		t.Fatal(err)
	}
	return desired, bundle
}

// The entry of an earlier connection is gone while the next one is interrupted: a
// recovery was stopped after it took the new entry out, or the user removed it.
// Nothing of the user is in its place, so both commands go on by themselves.
func TestAntigravityInterruptedReconnectionWithoutItsEntryGoesOn(t *testing.T) {
	for _, plugin := range []string{"previous", "desired", "missing"} {
		for _, command := range []string{"install", "uninstall"} {
			t.Run(plugin+"/"+command, func(t *testing.T) {
				fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
				next, nextBundle := prepareAntigravityUpgrade(t, fixture.home, cfg)
				previousBundle, err := antigravityBundleFromConfig(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := beginAntigravityTransaction(antigravityTransactionInstall, &cfg, &next); err != nil {
					t.Fatal(err)
				}
				switch plugin {
				case "desired":
					err = installAntigravityBundleDirectory(cfg.RuntimePluginPath, nextBundle, &previousBundle)
				case "missing":
					err = os.RemoveAll(cfg.RuntimePluginPath)
				}
				if err != nil {
					t.Fatal(err)
				}
				rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { delete(servers, name) })
				if command == "install" {
					if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)); code != 0 {
						t.Fatalf("install code = %d", code)
					}
					if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
						t.Fatalf("verification = %#v", status)
					}
				}
				if code := uninstallCmd([]string{"antigravity"}); code != 0 {
					t.Fatalf("uninstall code = %d", code)
				}
				assertAntigravityRemoved(t, cfg)
			})
		}
	}
}

// A part that changed since an interruption stops the recovery. The message
// names a way out, and that way works for connecting and for uninstalling.
func TestAntigravityInterruptedChangesSayWhatToDo(t *testing.T) {
	const (
		removePlugin = "`agy plugin uninstall <plugin>`"
		removeEntry  = "undo that change, or remove the entry with `agy mcp remove <server>`, and try again"
		undo         = "undo that change, or remove the entry"
		enable       = "run `agy mcp enable <server>` and try again"
		changeMode   = "run `chmod 600 <file>` and try again"
	)
	for _, test := range []struct{ interrupted, changed, want string }{
		{"first connection", "rule", removePlugin},
		{"first connection", "entry", removeEntry},
		{"reconnection", "rule", removePlugin},
		{"reconnection", "entry", removeEntry},
		{"reconnection", "entry that is undone", undo},
		{"reconnection", "disabled", enable},
		{"reconnection", "mode", changeMode},
		{"removal", "rule", removePlugin},
		{"removal", "entry", removeEntry},
	} {
		for _, command := range []string{"install", "uninstall"} {
			t.Run(test.interrupted+"/"+test.changed+"/"+command, func(t *testing.T) {
				if test.changed == "mode" && runtime.GOOS == "windows" {
					t.Skip("Windows files have no such mode")
				}
				fixture, cfg := installAntigravityVersionFixture(t, "1.6.4")
				previous, desired, operation := &cfg, &cfg, antigravityTransactionInstall
				switch test.interrupted {
				case "first connection":
					previous = nil
				case "reconnection":
					next, _ := prepareAntigravityUpgrade(t, fixture.home, cfg)
					desired = &next
				case "removal":
					operation, desired = antigravityTransactionUninstall, nil
				}
				if _, err := beginAntigravityTransaction(operation, previous, desired); err != nil {
					t.Fatal(err)
				}
				serverName, err := antigravityMCPServerName(cfg)
				if err != nil {
					t.Fatal(err)
				}
				rule := filepath.Join(cfg.RuntimePluginPath, "rules", "witself.md")
				original, err := os.ReadFile(rule)
				if err != nil {
					t.Fatal(err)
				}
				setHome := func(home string) {
					rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) {
						servers[name].(map[string]any)["env"].(map[string]any)["WITSELF_HOME"] = home
					})
				}
				switch test.changed {
				case "rule":
					err = os.WriteFile(rule, append(append([]byte{}, original...), "\nMy own line.\n"...), 0o600)
				case "disabled":
					rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { servers[name].(map[string]any)["disabled"] = true })
				case "mode":
					err = os.Chmod(cfg.RuntimeMCPConfigPath, 0o666)
				default:
					setHome("/someone/else")
				}
				if err != nil {
					t.Fatal(err)
				}
				files := func() string {
					t.Helper()
					var text strings.Builder
					for _, path := range []string{rule, cfg.RuntimeMCPConfigPath, antigravityTransactionPath(cfg.RuntimeConfigRoot)} {
						raw, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						text.Write(raw)
					}
					return text.String()
				}
				left := files()
				want := strings.NewReplacer("<plugin>", filepath.Base(cfg.RuntimePluginPath), "<server>", serverName, "<file>", cfg.RuntimeMCPConfigPath).Replace(test.want)
				install := func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeAntigravity)) }
				uninstall := func() int { return uninstallCmd([]string{"antigravity"}) }
				for name, run := range map[string]func() int{"install": install, "uninstall": uninstall} {
					code, output := captureCommandError(t, run)
					if code != 1 || !strings.Contains(output, want) {
						t.Fatalf("%s code = %d: %s", name, code, output)
					}
					if files() != left {
						t.Fatalf("%s touched a changed part", name)
					}
				}
				switch test.want {
				case removePlugin: // What "agy plugin uninstall" does.
					err = os.RemoveAll(cfg.RuntimePluginPath)
				case removeEntry: // What "agy mcp remove" does.
					rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { delete(servers, name) })
				case enable: // What "agy mcp enable" does.
					rewriteAntigravityServers(t, cfg, func(name string, servers map[string]any) { delete(servers[name].(map[string]any), "disabled") })
				case changeMode:
					err = os.Chmod(cfg.RuntimeMCPConfigPath, 0o600)
				case undo:
					setHome(cfg.MCPEnvironment["WITSELF_HOME"])
				}
				if err != nil {
					t.Fatal(err)
				}
				if command == "install" {
					if code := install(); code != 0 {
						t.Fatalf("install code after the advice = %d", code)
					}
					if status := integrationVerification(t, transcriptcapture.RuntimeAntigravity); status.State != integrationVerificationHealthy {
						t.Fatalf("verification after the advice = %#v", status)
					}
				}
				if code := uninstall(); code != 0 {
					t.Fatalf("uninstall code after the advice = %d", code)
				}
				assertAntigravityRemoved(t, cfg)
			})
		}
	}
}
