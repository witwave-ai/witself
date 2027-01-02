package transcriptcapture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"
)

// absolutePath returns a Unix path as an absolute path of this system.
func absolutePath(path string) string {
	if goruntime.GOOS == "windows" {
		return filepath.FromSlash("C:" + path)
	}
	return path
}

func TestSupportedRuntimesOrderAndMutationIsolation(t *testing.T) {
	want := []string{
		RuntimeCodex,
		RuntimeClaudeCode,
		RuntimeGrokBuild,
		RuntimeCursor,
		RuntimeOpenClaw,
		RuntimeAntigravity,
		RuntimeCopilot,
		RuntimeDSH,
	}

	got := SupportedRuntimes()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SupportedRuntimes() = %v, want %v", got, want)
	}

	got[0] = "mutated"
	got = append(got, "extra")
	if len(got) != len(want)+1 {
		t.Fatalf("caller append length = %d, want %d", len(got), len(want)+1)
	}
	if fresh := SupportedRuntimes(); !reflect.DeepEqual(fresh, want) {
		t.Fatalf("SupportedRuntimes() after caller mutation = %v, want %v", fresh, want)
	}
}

func TestGenericHookModeNoneMatchesNativeWindowsContract(t *testing.T) {
	for _, test := range []struct {
		platform string
		runtime  string
		wantErr  bool
	}{
		{"windows", RuntimeClaudeCode, false},
		{"windows", RuntimeGrokBuild, false},
		{"windows", RuntimeCodex, true},
		{"windows", RuntimeCursor, true},
		{"darwin", RuntimeClaudeCode, true},
		{"linux", RuntimeGrokBuild, true},
	} {
		t.Run(test.platform+"/"+test.runtime, func(t *testing.T) {
			err := validateGenericHookModeForPlatform(test.platform, test.runtime, HookModeNone)
			if (err != nil) != test.wantErr {
				t.Fatalf("validation error = %v, want error %t", err, test.wantErr)
			}
		})
	}
}

func TestCopilotConfigRequiresAndRoundTripsOwnedUserBinding(t *testing.T) {
	witselfHome := filepath.Join(t.TempDir(), ".witself")
	t.Setenv("WITSELF_HOME", witselfHome)
	loc, err := EnsureLocation("home")
	if err != nil {
		t.Fatal(err)
	}
	configRoot := absolutePath("/Users/test/.copilot")
	cfg := Config{
		Runtime:              RuntimeCopilot,
		RuntimeVersion:       "1.0.73",
		RuntimeCLICommand:    absolutePath("/opt/homebrew/bin/copilot"),
		MCPCommand:           absolutePath("/opt/homebrew/bin/witself"),
		MCPEnvironment:       map[string]string{"WITSELF_HOME": witselfHome},
		RuntimeConfigRoot:    configRoot,
		RuntimeMCPConfigPath: filepath.Join(configRoot, "mcp-config.json"),
		CaptureMode:          ModeRaw,
		HookMode:             HookModeNone,
		Account:              "default",
		Realm:                "default",
		Agent:                "copilot-test-bot",
		AgentID:              "agent_copilot",
		AgentName:            "copilot-test-bot",
		Location:             loc,
	}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig("github-copilot")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Runtime != RuntimeCopilot || loaded.HookMode != HookModeNone ||
		loaded.RuntimeCLICommand != cfg.RuntimeCLICommand || loaded.MCPCommand != cfg.MCPCommand ||
		loaded.MCPEnvironment["WITSELF_HOME"] != witselfHome || loaded.RuntimeConfigRoot != configRoot ||
		loaded.RuntimeMCPConfigPath != cfg.RuntimeMCPConfigPath {
		t.Fatalf("Copilot config = %#v", loaded)
	}

	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"hooks", func(value *Config) { value.HookMode = HookModeUser }, "hook_mode must be none"},
		{"missing CLI", func(value *Config) { value.RuntimeCLICommand = "" }, "runtime_cli_command is required"},
		{"missing MCP command", func(value *Config) { value.MCPCommand = "" }, "mcp_command is required"},
		{"extra env", func(value *Config) { value.MCPEnvironment["PATH"] = "/bin" }, "only WITSELF_HOME"},
		{"relative home", func(value *Config) { value.MCPEnvironment["WITSELF_HOME"] = "relative" }, "clean absolute"},
		{"config path", func(value *Config) { value.RuntimeMCPConfigPath = filepath.Join(configRoot, "other.json") }, "canonical Copilot MCP config"},
		{"workspace", func(value *Config) { value.RuntimeWorkspace = absolutePath("/tmp/work") }, "not supported"},
		{"plugin", func(value *Config) { value.RuntimePluginPath = absolutePath("/tmp/plugin") }, "not supported"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := cfg
			candidate.MCPEnvironment = map[string]string{"WITSELF_HOME": witselfHome}
			test.edit(&candidate)
			if err := SaveConfig(candidate); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDSHRuntimeAliasesAndRuntimeListError(t *testing.T) {
	for _, alias := range []string{"dsh", "DSH", " dsh ", "deepseek", "deepseek-harness"} {
		got, err := NormalizeRuntime(alias)
		if err != nil || got != RuntimeDSH {
			t.Fatalf("NormalizeRuntime(%q) = %q, %v; want %q", alias, got, err, RuntimeDSH)
		}
	}
	_, err := NormalizeRuntime("not-a-runtime")
	if err == nil {
		t.Fatal("NormalizeRuntime accepted an unknown runtime")
	}
	for _, runtime := range SupportedRuntimes() {
		if !strings.Contains(err.Error(), runtime) {
			t.Fatalf("runtime list error %q omits %q", err.Error(), runtime)
		}
	}
}

func TestDSHConfigRequiresAndRoundTripsOwnedPatchBinding(t *testing.T) {
	witselfHome := filepath.Join(t.TempDir(), ".witself")
	t.Setenv("WITSELF_HOME", witselfHome)
	loc, err := EnsureLocation("home")
	if err != nil {
		t.Fatal(err)
	}
	configRoot := absolutePath("/Users/test/.dsh")
	cfg := Config{
		Runtime:              RuntimeDSH,
		RuntimeVersion:       "0.1.5-rc.1",
		RuntimeCLICommand:    absolutePath("/opt/homebrew/bin/dsh"),
		MCPCommand:           absolutePath("/opt/homebrew/bin/witself"),
		MCPEnvironment:       map[string]string{"DSH_HOME": configRoot, "WITSELF_HOME": witselfHome},
		RuntimeConfigRoot:    configRoot,
		RuntimeMCPConfigPath: filepath.Join(configRoot, "cordis.patch.yml"),
		CaptureMode:          ModeRaw,
		HookMode:             HookModeNone,
		Account:              "default",
		Realm:                "default",
		Agent:                "dsh-test-bot",
		AgentID:              "agent_dsh",
		AgentName:            "dsh-test-bot",
		Location:             loc,
	}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig("deepseek-harness")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Runtime != RuntimeDSH || loaded.HookMode != HookModeNone ||
		loaded.RuntimeCLICommand != cfg.RuntimeCLICommand || loaded.MCPCommand != cfg.MCPCommand ||
		loaded.MCPEnvironment["WITSELF_HOME"] != witselfHome || loaded.RuntimeConfigRoot != configRoot ||
		loaded.RuntimeMCPConfigPath != cfg.RuntimeMCPConfigPath {
		t.Fatalf("dsh config = %#v", loaded)
	}

	// The claude-code hook bridge is user-scoped, so a binding that owns
	// transcript hooks must round-trip alongside the legacy hook-free one.
	hooked := cfg
	hooked.HookMode = HookModeUser
	hooked.HookConfigPath = filepath.Join(configRoot, "hooks.json")
	if err := SaveConfig(hooked); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig(RuntimeDSH)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.HookMode != HookModeUser || loaded.HookConfigPath != hooked.HookConfigPath {
		t.Fatalf("dsh user-hook config = %#v", loaded)
	}
	// The compatibility capability is persisted only on the new dedicated layout.
	hooked.HookConfigPath = filepath.Join(configRoot, DSHDedicatedHooksFilename)
	hooked.DSHLegacyHookBridge = true
	if err := SaveConfig(hooked); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig(RuntimeDSH)
	if err != nil || !loaded.DSHLegacyHookBridge {
		t.Fatal("dedicated compatibility flag did not round trip")
	}
	for _, mutation := range []func(*Config){
		func(c *Config) { c.HookMode = HookModeNone },
		func(c *Config) { c.Runtime = RuntimeClaudeCode },
		func(c *Config) { c.HookConfigPath = filepath.Join(configRoot, "hooks.json") },
		func(c *Config) { c.HookConfigPath = "" },
	} {
		candidate := hooked
		candidate.SchemaVersion = SchemaVersion
		mutation(&candidate)
		if err := SaveConfig(candidate); err == nil {
			t.Fatal("invalid compatibility capability accepted on save")
		}
		path, err := ConfigPath(RuntimeDSH)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(candidate)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(RuntimeDSH); err == nil {
			t.Fatal("invalid compatibility capability accepted on load")
		}
	}

	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"managed hooks", func(value *Config) { value.HookMode = HookModeManaged }, "hook_mode must be none or user"},
		{"missing CLI", func(value *Config) { value.RuntimeCLICommand = "" }, "runtime_cli_command is required"},
		{"missing MCP command", func(value *Config) { value.MCPCommand = "" }, "mcp_command is required"},
		{"missing root", func(value *Config) { value.RuntimeConfigRoot = "" }, "runtime_config_root is required"},
		{"extra env", func(value *Config) { value.MCPEnvironment["PATH"] = "/bin" }, "exactly DSH_HOME and WITSELF_HOME"},
		{"relative home", func(value *Config) { value.MCPEnvironment["WITSELF_HOME"] = "relative" }, "clean absolute"},
		{"missing dsh home", func(value *Config) { delete(value.MCPEnvironment, "DSH_HOME") }, "exactly DSH_HOME and WITSELF_HOME"},
		{"foreign dsh home", func(value *Config) {
			value.MCPEnvironment["DSH_HOME"] = absolutePath("/Users/other/.dsh")
		}, "must equal runtime_config_root"},
		{"patch path", func(value *Config) {
			value.RuntimeMCPConfigPath = filepath.Join(configRoot, "settings.yaml")
		}, "canonical DeepSeek Harness home patch file"},
		{"workspace", func(value *Config) { value.RuntimeWorkspace = absolutePath("/tmp/work") }, "not supported"},
		{"plugin", func(value *Config) { value.RuntimePluginPath = absolutePath("/tmp/plugin") }, "not supported"},
		{"connect timeout", func(value *Config) { value.MCPConnectTimeoutSeconds = 30 }, "not supported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := cfg
			candidate.MCPEnvironment = map[string]string{"DSH_HOME": configRoot, "WITSELF_HOME": witselfHome}
			test.edit(&candidate)
			if err := SaveConfig(candidate); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDSHHookSettingsPathFollowsConfigRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", "")
	path, err := hookSettingsPath(RuntimeDSH)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".dsh", "hooks.json"); path != want {
		t.Fatalf("default hooks path = %q, want %q", path, want)
	}
	root := filepath.Join(t.TempDir(), "dsh-home")
	t.Setenv("DSH_HOME", root)
	path, err = hookSettingsPath(RuntimeDSH)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "hooks.json"); path != want {
		t.Fatalf("overridden hooks path = %q, want %q", path, want)
	}
}

func TestConfigScopeIDsAreOptionalAndRoundTrip(t *testing.T) {
	t.Setenv("WITSELF_HOME", filepath.Join(t.TempDir(), ".witself"))
	loc, err := EnsureLocation("home")
	if err != nil {
		t.Fatal(err)
	}
	legacy := Config{
		Runtime: RuntimeCodex, CaptureMode: ModeRaw,
		Account: "default", Realm: "default", Agent: "scott",
		AgentID: "agt_1", AgentName: "scott", Location: loc,
	}
	if err := SaveConfig(legacy); err != nil {
		t.Fatal(err)
	}
	path, err := ConfigPath(RuntimeCodex)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"account_id"`) || strings.Contains(string(raw), `"realm_id"`) {
		t.Fatalf("optional ids unexpectedly appeared in legacy-compatible config: %s", raw)
	}
	loaded, err := LoadConfig(RuntimeCodex)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AccountID != "" || loaded.RealmID != "" || loaded.AgentID != "agt_1" {
		t.Fatalf("legacy-compatible config = %#v", loaded)
	}

	loaded.AccountID = "acc_1"
	loaded.RealmID = "rlm_1"
	if err := SaveConfig(loaded); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig(RuntimeCodex)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AccountID != "acc_1" || loaded.RealmID != "rlm_1" || loaded.AgentID != "agt_1" {
		t.Fatalf("scoped config = %#v", loaded)
	}
}

func TestOpenClawConfigRequiresAndRoundTripsNoHookBinding(t *testing.T) {
	t.Setenv("WITSELF_HOME", filepath.Join(t.TempDir(), ".witself"))
	loc, err := EnsureLocation("home")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Runtime: RuntimeOpenClaw, RuntimeCLICommand: absolutePath("/usr/local/bin/openclaw"),
		MCPCommand: absolutePath("/usr/local/bin/witself"),
		MCPEnvironment: map[string]string{
			"WITSELF_HOME":         absolutePath("/Users/test/.witself"),
			"OPENCLAW_CONFIG_PATH": absolutePath("/Users/test/.openclaw/openclaw.json"),
			"OPENCLAW_STATE_DIR":   absolutePath("/Users/test/.openclaw"),
			"OPENCLAW_PROFILE":     "work",
		},
		MCPConnectTimeoutSeconds: 60,
		RuntimeWorkspace:         absolutePath("/Users/test/.openclaw/workspace"), RuntimeAgentID: "main",
		CaptureMode: ModeMessages, HookMode: HookModeNone,
		Account: "default", Realm: "default", Agent: "scott",
		AgentID: "agt_1", AgentName: "scott", Location: loc,
	}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(RuntimeOpenClaw)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Runtime != RuntimeOpenClaw || loaded.HookMode != HookModeNone || loaded.RuntimeCLICommand != cfg.RuntimeCLICommand || loaded.MCPCommand != cfg.MCPCommand || loaded.RuntimeWorkspace != cfg.RuntimeWorkspace || loaded.RuntimeAgentID != cfg.RuntimeAgentID ||
		len(loaded.MCPEnvironment) != len(cfg.MCPEnvironment) || loaded.MCPEnvironment["WITSELF_HOME"] != cfg.MCPEnvironment["WITSELF_HOME"] ||
		loaded.MCPEnvironment["OPENCLAW_CONFIG_PATH"] != cfg.MCPEnvironment["OPENCLAW_CONFIG_PATH"] || loaded.MCPEnvironment["OPENCLAW_STATE_DIR"] != cfg.MCPEnvironment["OPENCLAW_STATE_DIR"] ||
		loaded.MCPEnvironment["OPENCLAW_PROFILE"] != cfg.MCPEnvironment["OPENCLAW_PROFILE"] || loaded.MCPConnectTimeoutSeconds != cfg.MCPConnectTimeoutSeconds {
		t.Fatalf("OpenClaw config = %#v", loaded)
	}
	cfg.MCPCommand = ""
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "mcp_command is required") {
		t.Fatalf("missing MCP command error = %v", err)
	}
	cfg.MCPCommand = "relative/witself"
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "clean absolute") {
		t.Fatalf("relative MCP command error = %v", err)
	}
	cfg.MCPCommand = absolutePath("/usr/local/bin/witself")
	cfg.RuntimeWorkspace = ""
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "runtime_workspace is required") {
		t.Fatalf("missing runtime workspace error = %v", err)
	}
	cfg.RuntimeWorkspace = absolutePath("/Users/test/.openclaw/workspace")
	cfg.HookMode = HookModeUser
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "hook_mode must be none") {
		t.Fatalf("OpenClaw user hook mode error = %v", err)
	}
	cfg.HookMode = HookModeNone
	cfg.MCPEnvironment = map[string]string{"OPENCLAW_STATE_DIR": absolutePath("/Users/test/.openclaw")}
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "WITSELF_HOME is required") {
		t.Fatalf("missing WITSELF_HOME environment error = %v", err)
	}
	cfg.MCPEnvironment = map[string]string{"WITSELF_HOME": absolutePath("/Users/test/.witself"), "OPENAI_API_KEY": "secret"}
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "is not allowed") {
		t.Fatalf("foreign environment key error = %v", err)
	}
	cfg.MCPEnvironment = map[string]string{"WITSELF_HOME": "relative/.witself"}
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "clean absolute") {
		t.Fatalf("relative WITSELF_HOME error = %v", err)
	}
	cfg.MCPEnvironment = map[string]string{"WITSELF_HOME": absolutePath("/Users/test/.witself")}
	cfg.MCPConnectTimeoutSeconds = 0
	if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "mcp_connect_timeout_seconds") {
		t.Fatalf("missing MCP connect timeout error = %v", err)
	}
	cfg.MCPConnectTimeoutSeconds = 60
	for _, profile := range []string{"-work", "work.profile", "work profile", strings.Repeat("a", 65)} {
		cfg.MCPEnvironment = map[string]string{
			"WITSELF_HOME": absolutePath("/Users/test/.witself"), "OPENCLAW_STATE_DIR": absolutePath("/Users/test/.openclaw-work"),
			"OPENCLAW_CONFIG_PATH": absolutePath("/Users/test/.openclaw-work/openclaw.json"), "OPENCLAW_PROFILE": profile,
		}
		if err := SaveConfig(cfg); err == nil || !strings.Contains(err.Error(), "OPENCLAW_PROFILE is invalid") {
			t.Errorf("profile %q validation error = %v", profile, err)
		}
	}
}

func TestAntigravityConfigRequiresAndRoundTripsOwnedPluginBinding(t *testing.T) {
	witselfHome := filepath.Join(t.TempDir(), ".witself")
	t.Setenv("WITSELF_HOME", witselfHome)
	loc, err := EnsureLocation("home")
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	configRoot := absolutePath("/Users/test/.gemini/config")
	cfg := Config{
		Runtime: RuntimeAntigravity, RuntimeVersion: "1.1.1",
		RuntimeCLICommand:    absolutePath("/Users/test/.local/bin/agy"),
		MCPCommand:           absolutePath("/usr/local/bin/witself"),
		MCPEnvironment:       map[string]string{"WITSELF_HOME": witselfHome},
		RuntimeConfigRoot:    configRoot,
		RuntimeMCPConfigPath: filepath.Join(configRoot, "mcp_config.json"),
		RuntimePluginPath:    filepath.Join(configRoot, "plugins", "witself-managed-0123456789abcdef01234567"),
		RuntimePluginSource: filepath.Join(
			witselfHome, "integrations", RuntimeAntigravity, "bundles", digest,
		),
		RuntimePluginDigest: digest,
		CaptureMode:         ModeRaw,
		HookMode:            HookModeNone,
		Account:             "default", Realm: "default", Agent: "scott",
		AgentID: "agt_1", AgentName: "scott", Location: loc,
	}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig("agy")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Runtime != RuntimeAntigravity || loaded.HookMode != HookModeNone ||
		loaded.RuntimeCLICommand != cfg.RuntimeCLICommand || loaded.MCPCommand != cfg.MCPCommand ||
		loaded.MCPEnvironment["WITSELF_HOME"] != witselfHome || loaded.RuntimeConfigRoot != configRoot ||
		loaded.RuntimeMCPConfigPath != cfg.RuntimeMCPConfigPath ||
		loaded.RuntimePluginPath != cfg.RuntimePluginPath || loaded.RuntimePluginSource != cfg.RuntimePluginSource ||
		loaded.RuntimePluginDigest != digest {
		t.Fatalf("Antigravity config = %#v", loaded)
	}
	configPath, err := ConfigPath(RuntimeAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	aliasRaw := strings.Replace(string(raw), `"runtime": "antigravity"`, `"runtime": "agy"`, 1)
	if aliasRaw == string(raw) {
		t.Fatal("could not rewrite stored runtime alias")
	}
	if err := os.WriteFile(configPath, []byte(aliasRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	aliased, err := LoadConfig(RuntimeAntigravity)
	if err != nil || aliased.Runtime != RuntimeAntigravity {
		t.Fatalf("stored alias did not canonicalize: runtime=%q err=%v", aliased.Runtime, err)
	}
	mismatchRaw := strings.Replace(aliasRaw, `"runtime": "agy"`, `"runtime": "codex"`, 1)
	if err := os.WriteFile(configPath, []byte(mismatchRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(RuntimeAntigravity); err == nil || !strings.Contains(err.Error(), "does not match requested runtime") {
		t.Fatalf("stored runtime mismatch error = %v", err)
	}

	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"hooks", func(value *Config) { value.HookMode = HookModeUser }, "hook_mode must be none"},
		{"relative CLI", func(value *Config) { value.RuntimeCLICommand = "agy" }, "clean absolute"},
		{"extra env", func(value *Config) { value.MCPEnvironment["PATH"] = "/bin" }, "only WITSELF_HOME"},
		{"MCP config path", func(value *Config) { value.RuntimeMCPConfigPath = filepath.Join(configRoot, "other.json") }, "canonical Antigravity MCP config"},
		{"plugin path", func(value *Config) { value.RuntimePluginPath = filepath.Join(configRoot, "plugins", "other") }, "collision-resistant Witself-managed plugin"},
		{"digest", func(value *Config) { value.RuntimePluginDigest = "ABC" }, "lowercase SHA-256"},
		{"source", func(value *Config) { value.RuntimePluginSource = filepath.Join(witselfHome, "other") }, "digest-addressed"},
		{"workspace", func(value *Config) { value.RuntimeWorkspace = absolutePath("/tmp/work") }, "not supported"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := cfg
			candidate.MCPEnvironment = map[string]string{"WITSELF_HOME": witselfHome}
			test.edit(&candidate)
			if err := SaveConfig(candidate); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v, want %q", err, test.want)
			}
		})
	}
}
