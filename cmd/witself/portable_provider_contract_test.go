package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

type portableProviderContract struct {
	home              string
	witselfHome       string
	witselfExecutable string
	tokenPath         string
	endpoint          string
	provider          fakeProviderCLI
}

func setupPortableProviderContract(t *testing.T, kind string) portableProviderContract {
	t.Helper()
	clearProviderCLIPathOverridesForTest(t)
	home := t.TempDir()
	if canonical, err := filepath.EvalSymlinks(home); err == nil {
		home = canonical
	}
	witselfHome := filepath.Join(home, ".witself")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WITSELF_HOME", witselfHome)
	t.Setenv("WITSELF_ACCOUNT", "")
	t.Setenv("WITSELF_REALM", "")
	t.Setenv("WITSELF_AGENT", "")
	t.Setenv("WITSELF_LOCATION", "")
	witselfExecutable := genericProviderContractWitselfExecutable(t)

	provider := buildFakeProviderCLI(t, home)
	isolateProviderDiscoveryPATHForTest(t)
	provider.useKind(t, kind)
	tokenPath := filepath.Join(home, "agent.token")
	if err := os.WriteFile(tokenPath, []byte("agent-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/self" || request.Header.Get("Authorization") != "Bearer agent-token" {
			http.NotFound(writer, request)
			return
		}
		_, _ = fmt.Fprint(writer, `{"schema_version":"witself.v0","identity":{"account_id":"acc_contract","realm_id":"realm_contract","realm_name":"default","agent_id":"agent_contract","agent_name":"provider-contract-bot"},"primary_facts":[],"salient_memories":[],"index":{"kinds":[],"tags":[],"counts":{}},"elided":false}`)
	}))
	t.Cleanup(server.Close)
	return portableProviderContract{
		home: home, witselfHome: witselfHome, witselfExecutable: witselfExecutable,
		tokenPath: tokenPath, endpoint: server.URL, provider: provider,
	}
}

func (fixture portableProviderContract) installArgs(runtimeName string) []string {
	return []string{
		runtimeName,
		"--account", "default",
		"--realm", "default",
		"--agent", "provider-contract-bot",
		"--location", "home",
		"--endpoint", fixture.endpoint,
		"--token-file", fixture.tokenPath,
	}
}

// setupPortableOpenClaw prepares the given version of the fake OpenClaw and
// returns the workspace of its only agent.
func setupPortableOpenClaw(t *testing.T, version string) (portableProviderContract, string) {
	t.Helper()
	fixture := setupPortableProviderContract(t, "openclaw")
	fixture.provider.useVersion(t, version)
	workspace := filepath.Join(fixture.home, "openclaw-workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeProviderWorkspaceEnv, workspace)
	t.Setenv("OPENCLAW_CLI_PATH", fixture.provider.Path)
	fixture.provider.StatePath = filepath.Join(fixture.home, "openclaw-state", "openclaw.json")
	t.Setenv("OPENCLAW_STATE_DIR", filepath.Dir(fixture.provider.StatePath))
	t.Setenv("OPENCLAW_CONFIG_PATH", fixture.provider.StatePath)
	t.Setenv("OPENCLAW_PROFILE", "contract")
	for _, key := range openClawUnsupportedSelectorEnvironment {
		t.Setenv(key, "")
	}
	return fixture, workspace
}

func TestProviderIntegrationContractOpenClaw(t *testing.T) {
	for _, version := range []string{"2026.7.1-2", "2026.9.5", "2026.12.20"} {
		t.Run(version, func(t *testing.T) { testProviderIntegrationContractOpenClaw(t, version) })
	}
}

func testProviderIntegrationContractOpenClaw(t *testing.T, version string) {
	fixture, workspace := setupPortableOpenClaw(t, version)
	instructionsPath := filepath.Join(workspace, "AGENTS.md")
	originalInstructions := []byte("# User-owned OpenClaw guidance\n")
	if err := os.WriteFile(instructionsPath, originalInstructions, 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := map[string]any{"command": "foreign-provider", "args": []string{"serve"}}
	fixture.provider.writeRawState(t, map[string]any{"sibling": sibling})

	installArgs := fixture.installArgs(transcriptcapture.RuntimeOpenClaw)
	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateOpenClawInstalledIntegration(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeCLICommand != fixture.provider.Path || cfg.RuntimeWorkspace != workspace ||
		cfg.RuntimeVersion != version || cfg.RuntimeAgentID != "main" || cfg.HookMode != transcriptcapture.HookModeNone ||
		cfg.MCPEnvironment["WITSELF_HOME"] != fixture.witselfHome {
		t.Fatalf("persisted OpenClaw binding = %#v", cfg)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeOpenClaw, integrationVerificationHealthy)
	state := fixture.provider.readRawState(t)
	assertJSONEquivalent(t, state["sibling"], sibling)
	var installedBinding openClawMCPBinding
	if err := json.Unmarshal(state["witself"], &installedBinding); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		ConnectionTimeoutMs int `json:"connectionTimeoutMs"`
	}
	if err := json.Unmarshal(state["witself"], &stored); err != nil {
		t.Fatal(err)
	}
	if version != "2026.7.1-2" {
		installedBinding.ConnectTimeout = stored.ConnectionTimeoutMs / 1000
	}
	expectedBinding, err := openClawMCPBindingFromConfig(cfg.MCPCommand, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !equalOpenClawMCPBinding(installedBinding, expectedBinding) {
		t.Fatalf("installed OpenClaw MCP binding = %#v, want %#v", installedBinding, expectedBinding)
	}
	installedInstructions, err := os.ReadFile(instructionsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installedInstructions, openClawMemoryRoutingBlock) ||
		!bytes.HasSuffix(installedInstructions, originalInstructions) {
		t.Fatalf("installed OpenClaw instructions = %q", installedInstructions)
	}

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("reinstall code = %d", code)
	}
	reinstalledState := fixture.provider.readRawState(t)
	assertJSONEquivalent(t, reinstalledState["sibling"], sibling)
	assertJSONEquivalent(t, reinstalledState["witself"], state["witself"])
	if current, err := os.ReadFile(instructionsPath); err != nil || !bytes.Equal(current, installedInstructions) {
		t.Fatalf("reinstall changed OpenClaw instructions: %q, %v", current, err)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeOpenClaw, integrationVerificationHealthy)

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "uninstall", transcriptcapture.RuntimeOpenClaw); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	state = fixture.provider.readRawState(t)
	if _, exists := state["witself"]; exists {
		t.Fatal("managed OpenClaw MCP binding remains after uninstall")
	}
	assertJSONEquivalent(t, state["sibling"], sibling)
	if current, err := os.ReadFile(instructionsPath); err != nil || !bytes.Equal(current, originalInstructions) {
		t.Fatalf("OpenClaw uninstall changed user instructions: %q, %v", current, err)
	}
	assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeOpenClaw)
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeOpenClaw, integrationVerificationNotInstalled)
	assertProviderMutationCounts(t, fixture.provider, "add", 1, "unset", 1)
}

func TestProviderIntegrationContractAntigravity(t *testing.T) {
	for _, version := range []string{"1.1.5", "1.6.4"} {
		t.Run(version, func(t *testing.T) { testProviderIntegrationContractAntigravity(t, version) })
	}
}

func testProviderIntegrationContractAntigravity(t *testing.T, version string) {
	fixture := setupPortableProviderContract(t, "antigravity")
	fixture.provider.useVersion(t, version)
	t.Setenv("ANTIGRAVITY_CLI_PATH", fixture.provider.Path)
	configRoot := filepath.Join(fixture.home, ".gemini", "config")
	if err := os.MkdirAll(configRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	sibling := antigravityMCPServer{
		Command: "foreign-provider",
		Args:    []string{"serve"},
		Env:     map[string]string{"FOREIGN": "preserved"},
	}
	initial := map[string]any{
		"providerSettings": map[string]any{"enabled": true, "revision": 7},
		"mcpServers":       map[string]any{"sibling": sibling},
	}
	writeJSONFile(t, filepath.Join(configRoot, "mcp_config.json"), initial)
	unrelatedPlugin := filepath.Join(configRoot, "plugins", "user-owned")
	if err := os.MkdirAll(unrelatedPlugin, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelatedPluginFile := filepath.Join(unrelatedPlugin, "plugin.json")
	if err := os.WriteFile(unrelatedPluginFile, []byte(`{"name":"user-owned"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	installArgs := fixture.installArgs(transcriptcapture.RuntimeAntigravity)
	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateAntigravityInstalledTopology(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeCLICommand != fixture.provider.Path || cfg.RuntimeConfigRoot != configRoot ||
		cfg.RuntimeVersion != version || cfg.HookMode != transcriptcapture.HookModeNone ||
		cfg.MCPEnvironment["WITSELF_HOME"] != fixture.witselfHome {
		t.Fatalf("persisted Antigravity binding = %#v", cfg)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeAntigravity, integrationVerificationHealthy)
	serverName, err := antigravityMCPServerName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	installedMCP := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)
	servers := installedMCP["mcpServers"].(map[string]any)
	assertJSONEquivalent(t, servers["sibling"], sibling)
	if _, exists := servers[serverName]; !exists {
		t.Fatalf("managed Antigravity MCP server %s is missing", serverName)
	}
	assertJSONEquivalent(t, installedMCP["providerSettings"], initial["providerSettings"])
	installedMCPRaw, err := os.ReadFile(cfg.RuntimeMCPConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	installedRule, err := os.ReadFile(filepath.Join(cfg.RuntimePluginPath, "rules", "witself.md"))
	if err != nil {
		t.Fatal(err)
	}

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("reinstall code = %d", code)
	}
	if current, err := os.ReadFile(cfg.RuntimeMCPConfigPath); err != nil || !bytes.Equal(current, installedMCPRaw) {
		t.Fatalf("reinstall changed Antigravity MCP registry: %q, %v", current, err)
	}
	if current, err := os.ReadFile(filepath.Join(cfg.RuntimePluginPath, "rules", "witself.md")); err != nil ||
		!bytes.Equal(current, installedRule) {
		t.Fatalf("reinstall changed Antigravity rule: %q, %v", current, err)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeAntigravity, integrationVerificationHealthy)

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "uninstall", transcriptcapture.RuntimeAntigravity); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	uninstalledMCP := readContractJSONObject(t, cfg.RuntimeMCPConfigPath)
	uninstalledServers := uninstalledMCP["mcpServers"].(map[string]any)
	if _, exists := uninstalledServers[serverName]; exists {
		t.Fatal("managed Antigravity MCP server remains after uninstall")
	}
	assertJSONEquivalent(t, uninstalledServers["sibling"], sibling)
	assertJSONEquivalent(t, uninstalledMCP["providerSettings"], initial["providerSettings"])
	if _, err := os.Stat(unrelatedPluginFile); err != nil {
		t.Fatalf("Antigravity uninstall changed unrelated plugin: %v", err)
	}
	if _, err := os.Lstat(cfg.RuntimePluginPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed Antigravity plugin remains after uninstall: %v", err)
	}
	assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeAntigravity)
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeAntigravity, integrationVerificationNotInstalled)
	assertProviderInvocation(t, fixture.provider, []string{"plugin", "validate"}, 2)
}

func TestProviderIntegrationContractCopilot(t *testing.T) {
	for _, version := range []string{"1.0.73", "1.0.129"} {
		t.Run(version, func(t *testing.T) { testProviderIntegrationContractCopilot(t, version) })
	}
}

func testProviderIntegrationContractCopilot(t *testing.T, version string) {
	fixture := setupPortableProviderContract(t, "copilot")
	fixture.provider.useVersion(t, version)
	t.Setenv("COPILOT_CLI_PATH", fixture.provider.Path)
	copilotHome := filepath.Join(fixture.home, ".copilot-contract")
	t.Setenv("COPILOT_HOME", copilotHome)
	configPath := filepath.Join(copilotHome, "mcp-config.json")
	sibling := map[string]any{"type": "http", "url": "https://example.test/mcp"}
	// Copilot adds the default of a missing field whenever it saves the file.
	savedSibling := map[string]any{"type": "http", "url": "https://example.test/mcp", "tools": []string{"*"}}
	initial := map[string]any{
		"registryMetadata": map[string]any{"owner": "user", "revision": 7},
		"mcpServers":       map[string]any{"sibling": sibling},
	}
	writeJSONFile(t, configPath, initial)
	instructionsDirectory := filepath.Join(copilotHome, "instructions")
	if err := os.MkdirAll(instructionsDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	siblingInstruction := filepath.Join(instructionsDirectory, "user-owned.instructions.md")
	siblingInstructionRaw := []byte("# User-owned Copilot instruction\n")
	if err := os.WriteFile(siblingInstruction, siblingInstructionRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	installArgs := fixture.installArgs(transcriptcapture.RuntimeCopilot)
	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCopilot)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateCopilotInstalledTopology(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeCLICommand != fixture.provider.Path || cfg.RuntimeConfigRoot != copilotHome ||
		cfg.RuntimeMCPConfigPath != configPath || cfg.HookMode != transcriptcapture.HookModeNone ||
		cfg.RuntimeVersion != version || cfg.MCPEnvironment["WITSELF_HOME"] != fixture.witselfHome {
		t.Fatalf("persisted Copilot binding = %#v", cfg)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeCopilot, integrationVerificationHealthy)
	serverName, expectedBinding, err := copilotMCPBindingFromConfig(cfg.MCPCommand, cfg)
	if err != nil {
		t.Fatal(err)
	}
	installedMCP := readContractJSONObject(t, configPath)
	servers := installedMCP["mcpServers"].(map[string]any)
	assertJSONEquivalent(t, servers["sibling"], savedSibling)
	var installedBinding copilotMCPBinding
	bindingRaw, err := json.Marshal(servers[serverName])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bindingRaw, &installedBinding); err != nil {
		t.Fatal(err)
	}
	if !equalCopilotMCPBinding(installedBinding, expectedBinding) {
		t.Fatalf("installed Copilot MCP binding = %#v, want %#v", installedBinding, expectedBinding)
	}
	assertJSONEquivalent(t, installedMCP["registryMetadata"], initial["registryMetadata"])
	managedInstructions := filepath.Join(instructionsDirectory, copilotMemoryRoutingRuleFile)
	installedInstructions, err := os.ReadFile(managedInstructions)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installedInstructions, append(bytes.Clone(copilotMemoryRoutingBlock), '\n')) {
		t.Fatal("installed Copilot instructions do not match the exact managed block")
	}

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("reinstall code = %d", code)
	}
	reinstalledMCP := readContractJSONObject(t, configPath)
	assertJSONEquivalent(t, reinstalledMCP, installedMCP)
	if current, err := os.ReadFile(managedInstructions); err != nil || !bytes.Equal(current, installedInstructions) {
		t.Fatalf("reinstall changed Copilot instructions: %q, %v", current, err)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeCopilot, integrationVerificationHealthy)

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "uninstall", transcriptcapture.RuntimeCopilot); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	uninstalledMCP := readContractJSONObject(t, configPath)
	uninstalledServers := uninstalledMCP["mcpServers"].(map[string]any)
	if _, exists := uninstalledServers[serverName]; exists {
		t.Fatal("managed Copilot MCP server remains after uninstall")
	}
	assertJSONEquivalent(t, uninstalledServers["sibling"], savedSibling)
	assertJSONEquivalent(t, uninstalledMCP["registryMetadata"], initial["registryMetadata"])
	if _, err := os.Stat(managedInstructions); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed Copilot instructions remain after uninstall: %v", err)
	}
	if current, err := os.ReadFile(siblingInstruction); err != nil || !bytes.Equal(current, siblingInstructionRaw) {
		t.Fatalf("Copilot uninstall changed sibling instruction: %q, %v", current, err)
	}
	assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeCopilot)
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeCopilot, integrationVerificationNotInstalled)
	assertProviderMutationCounts(t, fixture.provider, "add", 1, "remove", 1)
}

func TestProviderIntegrationContractDSH(t *testing.T) {
	fixture := setupPortableProviderContract(t, "dsh")
	t.Setenv("DSH_CLI_PATH", fixture.provider.Path)
	dshHome := filepath.Join(fixture.home, ".dsh-contract")
	t.Setenv("DSH_HOME", dshHome)
	patchPath := filepath.Join(dshHome, dshPatchFileName)
	// A freshly generated patch file plus a foreign row and a `!!js` tagged
	// value. All of it must survive install, reinstall, and uninstall.
	foreignPatch := "# dsh home patch\n" +
		"- insert:\n" +
		"    - id: operator-plugin\n" +
		"      name: '@operator/plugin'\n" +
		"      config:\n" +
		"        factory: !!js/function >\n" +
		"          function () { return 1 }\n"
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	// dsh generates this file itself, so start from a provider-typical mode and
	// require install to tighten it end to end.
	if err := os.WriteFile(patchPath, []byte(foreignPatch), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(patchPath, 0o644); err != nil {
		t.Fatal(err)
	}
	agentsPath := filepath.Join(dshHome, dshMemoryRoutingFile)
	foreignInstructions := []byte("# Operator dsh guidance\n")
	if err := os.WriteFile(agentsPath, foreignInstructions, 0o600); err != nil {
		t.Fatal(err)
	}
	// A hook the operator configured for their own tooling must survive both
	// install and uninstall untouched.
	foreignHook := `{"hooks":{"Stop":[{"matcher":"*","hooks":[{"type":"command","command":"operator-notify"}]}]}}`
	if err := os.WriteFile(filepath.Join(dshHome, dshHookConfigFileName), []byte(foreignHook+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	installArgs := fixture.installArgs(transcriptcapture.RuntimeDSH)
	hooks := supportsTranscriptHooks(transcriptcapture.RuntimeDSH)
	if !hooks {
		if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", append(installArgs, "--user-hooks")...); code != 2 {
			t.Fatalf("install with unsupported hooks code = %d, want 2", code)
		}
		assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeDSH)
	}
	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	if info, err := os.Lstat(patchPath); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("patch file permissions after install = %04o, want 0600", info.Mode().Perm())
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeDSH)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateDSHInstalledTopology(cfg); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(dshHome, transcriptcapture.DSHDedicatedHooksFilename)
	recordedHookPath := ""
	if hooks {
		recordedHookPath = hookPath
	}
	if cfg.RuntimeCLICommand != fixture.provider.Path || cfg.RuntimeConfigRoot != dshHome ||
		cfg.RuntimeMCPConfigPath != patchPath || cfg.HookMode != hookModeOfInstall(transcriptcapture.RuntimeDSH) ||
		cfg.HookConfigPath != recordedHookPath || cfg.RuntimeVersion != "0.1.5-rc.1" ||
		cfg.MCPEnvironment["WITSELF_HOME"] != fixture.witselfHome {
		t.Fatalf("persisted dsh binding = %#v", cfg)
	}
	if hooks {
		assertDSHOwnedHookSet(t, hookPath)
	} else if _, err := os.Lstat(hookPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install wrote unsupported hooks: %v", err)
	}
	if cfg.DSHLegacyHookBridge {
		t.Fatal("fresh install mounted unrelated legacy hooks")
	}
	if current, err := os.ReadFile(filepath.Join(dshHome, dshHookConfigFileName)); err != nil || string(current) != foreignHook+"\n" {
		t.Fatal("fresh install changed unrelated hooks")
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeDSH, integrationVerificationHealthy)
	expectedBlock, err := dshManagedPatchBlock(cfg)
	if err != nil {
		t.Fatal(err)
	}
	installedPatch, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installedPatch, append(append([]byte(nil), foreignPatch...), append(bytes.Clone(expectedBlock), '\n')...)) {
		t.Fatalf("installed dsh patch file = %q", installedPatch)
	}
	installedInstructions, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installedInstructions, dshMemoryRoutingBlock) ||
		!bytes.Contains(installedInstructions, foreignInstructions) {
		t.Fatalf("installed dsh instructions = %q", installedInstructions)
	}

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "install", installArgs...); code != 0 {
		t.Fatalf("reinstall code = %d", code)
	}
	if current, err := os.ReadFile(patchPath); err != nil || !bytes.Equal(current, installedPatch) {
		t.Fatalf("reinstall changed the dsh patch file: %q, %v", current, err)
	}
	if current, err := os.ReadFile(agentsPath); err != nil || !bytes.Equal(current, installedInstructions) {
		t.Fatalf("reinstall changed the dsh instructions: %q, %v", current, err)
	}
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeDSH, integrationVerificationHealthy)

	if code := runGenericProviderContractCLI(t, fixture.witselfExecutable, "uninstall", transcriptcapture.RuntimeDSH); code != 0 {
		t.Fatalf("uninstall code = %d", code)
	}
	if current, err := os.ReadFile(patchPath); err != nil || string(current) != foreignPatch {
		t.Fatalf("uninstall did not restore the foreign dsh patch rows exactly: %q, %v", current, err)
	}
	if current, err := os.ReadFile(agentsPath); err != nil || !bytes.Equal(current, foreignInstructions) {
		t.Fatalf("uninstall did not restore the shared dsh instructions exactly: %q, %v", current, err)
	}
	if _, err := os.Lstat(hookPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dedicated hooks survived uninstall")
	}
	assertDSHHooksRemoved(t, filepath.Join(dshHome, dshHookConfigFileName))
	assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeDSH)
	assertPortableProviderVerification(t, fixture, transcriptcapture.RuntimeDSH, integrationVerificationNotInstalled)
	// dsh has no `mcp add` surface; Witself owns the patch file directly, so the
	// only provider invocations are read-only probes.
	assertProviderMutationCounts(t, fixture.provider, "add", 0, "remove", 0)
}

// assertDSHOwnedHookSet proves install wrote exactly the five claude-code
// shaped events the harness bridge offers, without foreign commands.
func assertDSHOwnedHookSet(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("installed dsh hooks are not valid JSON: %v\n%s", err, raw)
	}
	owned := map[string]string{}
	foreign := 0
	for event, groups := range document.Hooks {
		for _, group := range groups {
			for _, handler := range group.Hooks {
				if !strings.Contains(handler.Command, " transcript hook --runtime dsh ") {
					foreign++
					continue
				}
				if handler.Type != "command" {
					t.Fatalf("owned dsh %s handler type = %q", event, handler.Type)
				}
				owned[event] = handler.Command
			}
		}
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"} {
		if owned[event] == "" {
			t.Fatalf("installed dsh hooks omit %s:\n%s", event, raw)
		}
		delete(owned, event)
	}
	if len(owned) != 0 {
		t.Fatalf("installed dsh hooks carry unexpected events %v:\n%s", owned, raw)
	}
	if foreign != 0 {
		t.Fatal("dedicated hook document contains foreign handlers")
	}
}

// assertDSHHooksRemoved proves uninstall withdrew every owned handler while
// leaving the operator's file and their own handler intact.
func assertDSHHooksRemoved(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("uninstall must leave the operator's dsh hook file in place: %v", err)
	}
	if strings.Contains(string(raw), " transcript hook --runtime dsh ") {
		t.Fatalf("uninstall left owned dsh handlers behind:\n%s", raw)
	}
	if !strings.Contains(string(raw), "operator-notify") {
		t.Fatalf("uninstall did not preserve the operator's own dsh hook:\n%s", raw)
	}
}

func assertPortableProviderVerification(
	t *testing.T,
	fixture portableProviderContract,
	runtimeName string,
	wantState string,
) {
	t.Helper()
	var report integrationsReport
	if strings.TrimSpace(os.Getenv(installedCommandAcceptanceBinaryEnv)) == "" {
		report = collectIntegrationsReportWithVerification(true)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		command := exec.CommandContext(
			ctx,
			fixture.witselfExecutable,
			"integrations", "--verify", "--json",
		)
		command.Env = os.Environ()
		var stdout, stderr bytes.Buffer
		command.Stdout = &stdout
		command.Stderr = &stderr
		if err := command.Run(); err != nil {
			if ctx.Err() != nil {
				t.Fatalf("installed Witself integrations verification timed out: %v\nstderr:\n%s", ctx.Err(), stderr.String())
			}
			t.Fatalf("installed Witself integrations verification failed: %v\nstdout:\n%s\nstderr:\n%s",
				err, stdout.String(), stderr.String())
		}
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("decode installed Witself integrations verification: %v\nstdout:\n%s\nstderr:\n%s",
				err, stdout.String(), stderr.String())
		}
	}
	if report.SchemaVersion != integrationsSchemaVersion {
		t.Fatalf("integrations schema_version = %q, want %q", report.SchemaVersion, integrationsSchemaVersion)
	}
	for _, status := range report.Runtimes {
		if status.Runtime != runtimeName {
			continue
		}
		if status.Verification == nil || status.Verification.State != wantState {
			t.Fatalf("%s integrations verification = %#v, want %q", runtimeName, status.Verification, wantState)
		}
		return
	}
	t.Fatalf("integrations verification omitted runtime %s", runtimeName)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readContractJSONObject(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func assertJSONEquivalent(t *testing.T, actual, expected any) {
	t.Helper()
	normalize := func(value any) any {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	if left, right := normalize(actual), normalize(expected); !reflect.DeepEqual(left, right) {
		t.Fatalf("JSON differs:\nactual:   %#v\nexpected: %#v", left, right)
	}
}

func assertIntegrationConfigAbsent(t *testing.T, runtimeName string) {
	t.Helper()
	if _, err := transcriptcapture.LoadConfig(runtimeName); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s integration config remains: %v", runtimeName, err)
	}
}

func assertProviderMutationCounts(
	t *testing.T,
	provider fakeProviderCLI,
	addOperation string,
	wantAdds int,
	removeOperation string,
	wantRemoves int,
) {
	t.Helper()
	adds := 0
	removes := 0
	for _, call := range provider.invocations(t) {
		if len(call.Args) < 2 || call.Args[0] != "mcp" {
			continue
		}
		switch {
		case call.Args[1] == addOperation && (len(call.Args) != 3 || call.Args[2] != "--help"):
			adds++
		case call.Args[1] == removeOperation:
			removes++
		}
	}
	if adds != wantAdds || removes != wantRemoves {
		t.Fatalf("provider mutation calls: %s=%d want %d, %s=%d want %d",
			addOperation, adds, wantAdds, removeOperation, removes, wantRemoves)
	}
}

func assertProviderInvocation(t *testing.T, provider fakeProviderCLI, prefix []string, want int) {
	t.Helper()
	count := 0
	for _, call := range provider.invocations(t) {
		if len(call.Args) >= len(prefix) && strings.Join(call.Args[:len(prefix)], "\x00") == strings.Join(prefix, "\x00") {
			count++
		}
	}
	if count != want {
		t.Fatalf("provider invocation prefix %v count = %d, want %d", prefix, count, want)
	}
}
