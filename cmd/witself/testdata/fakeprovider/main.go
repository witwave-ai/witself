// fakeprovider is a host-native test double for provider CLIs.
//
// It intentionally has no shell dependency so integration lifecycle tests can
// run unchanged on Windows, macOS, and Linux. Every invocation is appended as
// one JSON record. The small state file models a provider-owned MCP registry so
// tests can verify that Witself removes and replaces only its own entry.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

const (
	logEnv         = "WITSELF_FAKE_PROVIDER_LOG"
	stateEnv       = "WITSELF_FAKE_PROVIDER_STATE"
	failNextAddEnv = "WITSELF_FAKE_PROVIDER_FAIL_NEXT_MCP_ADD"
	kindEnv        = "WITSELF_FAKE_PROVIDER_KIND"
	versionEnv     = "WITSELF_FAKE_PROVIDER_VERSION"
	configBytesEnv = "WITSELF_FAKE_PROVIDER_CONFIG_BYTES"
	// addedFieldsEnv holds fields, as JSON, that "mcp add" of Copilot or OpenClaw
	// stores besides or instead of its own. No version does that today; a later
	// one could store more, and another program can write at the same moment.
	addedFieldsEnv = "WITSELF_FAKE_PROVIDER_ADDED_FIELDS"
	// gatewayEnv says that OpenClaw's gateway is running. It writes the config, and
	// a command prints less of a refusal.
	gatewayEnv = "WITSELF_FAKE_PROVIDER_GATEWAY"
	// editedCommandEnv is the command that a user gives Witself's OpenClaw entry
	// right after OpenClaw refused a write ("refusal:<command>"), refused to remove
	// a part ("part refusal:<command>") or removed one ("part:<command>"). It can
	// also be other fields, as JSON.
	editedCommandEnv = "WITSELF_FAKE_PROVIDER_EDITED_COMMAND"
	workspaceEnv     = "WITSELF_FAKE_PROVIDER_WORKSPACE"
	cwdArtifactEnv   = "WITSELF_FAKE_PROVIDER_CWD_ARTIFACT"
)

type invocation struct {
	Args             []string `json:"args"`
	WorkingDirectory string   `json:"working_directory"`
}

type registry struct {
	Servers     map[string][]string          `json:"servers"`
	Environment map[string]map[string]string `json:"environment,omitempty"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if err := appendInvocation(args); err != nil {
		return err
	}
	switch os.Getenv(kindEnv) {
	case "openclaw":
		return runOpenClaw(args)
	case "antigravity":
		return runAntigravity(args)
	case "copilot":
		return runCopilot(args)
	case "dsh":
		return runDSH(args)
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("codex-cli 1.2.3")
		return nil
	}
	if equalArgs(args, "mcp", "--help") {
		fmt.Println("Manage MCP servers")
		return nil
	}
	if len(args) == 3 && args[0] == "mcp" && (args[1] == "enable" || args[1] == "disable") {
		return nil
	}
	if len(args) >= 3 && args[0] == "mcp" && args[1] == "add" && args[2] == "--help" {
		return nil
	}
	if len(args) == 3 && args[0] == "mcp" && args[1] == "remove" {
		return updateRegistry(func(state *registry) {
			delete(state.Servers, args[2])
			delete(state.Environment, args[2])
		})
	}
	if len(args) >= 5 && args[0] == "mcp" && args[1] == "add" {
		separator := -1
		environment := map[string]string{}
		for index, arg := range args {
			if arg == "--" {
				separator = index
			}
			if arg == "--env" && index+1 < len(args) {
				key, value, ok := strings.Cut(args[index+1], "=")
				if !ok {
					return errors.New("invalid --env assignment")
				}
				environment[key] = value
			}
		}
		if separator < 0 || separator+1 >= len(args) {
			return errors.New("missing MCP command separator")
		}
		failed, err := consumeFailNextAdd()
		if err != nil {
			return err
		}
		if failed {
			return errors.New("forced one-shot MCP add failure")
		}
		return updateRegistry(func(state *registry) {
			state.Servers[args[2]] = append([]string(nil), args[separator+1:]...)
			state.Environment[args[2]] = environment
		})
	}
	return nil
}

// runOpenClaw answers as OpenClaw 2026.7.1-2, 2026.9.5 or 2026.12.20. They
// differ in the name of the stored connect timeout, in hiding environment values
// and in the conditional "config set"; the messages are the real ones.
func runOpenClaw(args []string) error {
	version := providerVersion("2026.7.1-2")
	renamedTimeout := openClawAtLeast(version, 2026, 8, 1)
	conditionalSet := openClawAtLeast(version, 2026, 9, 1)
	hidesValues := openClawAtLeast(version, 2026, 10, 9)
	if equalArgs(args, "--version") {
		fmt.Printf("OpenClaw %s (0790d9f)\n", version)
		return nil
	}
	state, err := readRawState()
	if err != nil {
		return err
	}
	server, _ := state["witself"].(map[string]any)
	if equalArgs(args, "doctor", "--fix") {
		if seconds, exists := server["connectTimeout"].(float64); renamedTimeout && exists {
			delete(server, "connectTimeout")
			server["connectionTimeoutMs"] = seconds * 1000
		}
		return writeRawState(state)
	}
	if equalArgs(args, "mcp", "add", "--help") {
		return nil
	}
	if _, exists := server["connectTimeout"]; renamedTimeout && exists {
		if args[len(args)-1] == "--json" {
			hint := ""
			if hidesValues {
				hint = `"repairHint":"Run ` + "`openclaw doctor --fix`" + ` to repair, then retry.",`
			}
			fmt.Println(`{"ok":false,"error":{"type":"cli_error","message":"OpenClaw config is invalid: ~/.openclaw/openclaw.json"},` +
				hint + `"issues":[{"path":"mcp.servers.witself","message":"Unrecognized key: \"connectTimeout\""}]}`)
			os.Exit(1)
		}
		return errors.New("OpenClaw config is invalid\nFile: ~/.openclaw/openclaw.json\nProblem:\n" +
			"  - openclaw.json:2 \u2014 mcp.servers.witself: Unrecognized key: \"connectTimeout\"\n\n" +
			"Run \"openclaw doctor --fix\" to repair the config, then retry.")
	}
	switch {
	case equalArgs(args, "agents", "list", "--json"):
		workspace := os.Getenv(workspaceEnv)
		if workspace == "" {
			return errors.New(workspaceEnv + " is required")
		}
		return json.NewEncoder(os.Stdout).Encode([]map[string]any{{
			"id": "main", "workspace": workspace, "isDefault": true,
		}})
	case equalArgs(args, "mcp", "list", "--json"):
		for _, raw := range state {
			listed, _ := raw.(map[string]any)
			if environment, ok := listed["env"].(map[string]any); ok && hidesValues {
				for key := range environment {
					environment[key] = "__OPENCLAW_REDACTED__"
				}
			}
		}
		return json.NewEncoder(os.Stdout).Encode(state)
	case len(args) == 7 && args[0] == "config" && args[1] == "set" && args[2] == "mcp.servers.witself" &&
		args[4] == "--strict-json" && args[5] == "--expect-current-json":
		if !conditionalSet {
			return errors.New("OpenClaw does not recognize option \"--expect-current-json\".\nTry: openclaw config set --help")
		}
		var next, expected any
		if err := errors.Join(json.Unmarshal([]byte(args[3]), &next), json.Unmarshal([]byte(args[6]), &expected)); err != nil {
			return err
		}
		if !reflect.DeepEqual(state["witself"], expected) {
			if hidesValues {
				return errors.New("Config change declined (conditional config set expectation did not match the authored config). No settings were saved. Review the current config and any conditional expectations before retrying.")
			}
			return errors.New("The config file changed while this command was writing (conditional config set expectation did not match the authored config), so nothing was changed. Re-run the same command to pick up the new file and try again.")
		}
		if reflect.DeepEqual(next, expected) {
			fmt.Println("No change")
			return nil
		}
		state["witself"] = next
		return writeOpenClawState(state)
	case len(args) == 3 && args[0] == "config" && args[1] == "unset" && strings.HasPrefix(args[2], "mcp.servers.witself."):
		target := server
		path := strings.Split(strings.TrimPrefix(args[2], "mcp.servers.witself."), ".")
		for _, key := range path[:len(path)-1] {
			target, _ = target[key].(map[string]any)
		}
		if _, exists := target[path[len(path)-1]]; !exists {
			return fmt.Errorf("Config path not found: %s", args[2])
		}
		delete(target, path[len(path)-1])
		return writeOpenClawPart(state)
	case len(args) == 5 && args[0] == "config" && args[1] == "set" && args[2] == "mcp.servers.witself.args" && args[4] == "--strict-json":
		arguments := []string{}
		if err := json.Unmarshal([]byte(args[3]), &arguments); err != nil {
			return err
		}
		server["args"] = arguments
		return writeOpenClawPart(state)
	case len(args) >= 3 && args[0] == "mcp" && args[1] == "add" && args[2] == "witself":
		if _, exists := state["witself"]; exists {
			return errors.New("witself already exists")
		}
		binding := map[string]any{"args": []string{}, "env": map[string]string{}}
		arguments := binding["args"].([]string)
		environment := binding["env"].(map[string]string)
		for index := 3; index < len(args); {
			switch args[index] {
			case "--no-probe":
				index++
			case "--command":
				if index+1 >= len(args) {
					return errors.New("missing --command value")
				}
				binding["command"] = args[index+1]
				index += 2
			case "--connect-timeout":
				if index+1 >= len(args) {
					return errors.New("missing --connect-timeout value")
				}
				value, err := strconv.Atoi(args[index+1])
				if err != nil {
					return err
				}
				if renamedTimeout {
					binding["connectionTimeoutMs"] = value * 1000
				} else {
					binding["connectTimeout"] = value
				}
				index += 2
			case "--env":
				if index+1 >= len(args) {
					return errors.New("missing --env value")
				}
				key, value, ok := strings.Cut(args[index+1], "=")
				if !ok {
					return errors.New("invalid --env assignment")
				}
				environment[key] = value
				index += 2
			case "--arg":
				if index+1 >= len(args) {
					return errors.New("missing --arg value")
				}
				arguments = append(arguments, args[index+1])
				index += 2
			default:
				return fmt.Errorf("unexpected OpenClaw add argument %q", args[index])
			}
		}
		if binding["command"] == nil {
			return errors.New("missing OpenClaw MCP command")
		}
		binding["args"] = arguments
		if len(environment) == 0 {
			delete(binding, "env")
		}
		for field, value := range addedFields() {
			binding[field] = value
		}
		state["witself"] = binding
		return writeRawState(state)
	case equalArgs(args, "mcp", "unset", "witself"):
		if _, exists := state["witself"]; !exists {
			return errors.New(`No MCP server named "witself" in ~/.openclaw/openclaw.json. Run openclaw mcp list to see configured servers.`)
		}
		delete(state, "witself")
		return writeOpenClawState(state)
	default:
		return fmt.Errorf("unexpected OpenClaw command: %v", args)
	}
}

func openClawAtLeast(version string, minimum ...int) bool {
	parts := strings.Split(strings.SplitN(version, "-", 2)[0], ".")
	for index, want := range minimum {
		if have, err := strconv.Atoi(parts[index]); err != nil || have != want {
			return err == nil && have > want
		}
	}
	return true
}

func writeOpenClawPart(state map[string]any) error {
	if err := writeOpenClawState(state); err != nil {
		return errors.Join(err, editOpenClawEntry("part refusal"))
	}
	return editOpenClawEntry("part")
}

func editOpenClawEntry(moment string) error {
	edit, ok := strings.CutPrefix(os.Getenv(editedCommandEnv), moment+":")
	if !ok {
		return nil
	}
	state, err := readRawState()
	if err != nil {
		return err
	}
	fields := map[string]any{"command": edit}
	if strings.HasPrefix(edit, "{") {
		fields = map[string]any{}
		if err := json.Unmarshal([]byte(edit), &fields); err != nil {
			return err
		}
	}
	entry := state["witself"].(map[string]any)
	for field, value := range fields {
		stored, _ := entry[field].(map[string]any)
		if part, ok := value.(map[string]any); ok && stored != nil {
			for key, value := range part {
				stored[key] = value
			}
			continue
		}
		entry[field] = value
	}
	return writeRawState(state)
}

// writeOpenClawState saves the servers unless the config shrinks by over half.
// Every version refuses that for a config of 512 bytes or more. The rest of the
// config has 1406 bytes, as after OpenClaw's own setup, or what a test says. With
// "refuse" it refuses every write.
func writeOpenClawState(state map[string]any) error {
	rest := 1406
	if value := os.Getenv(configBytesEnv); value == "refuse" {
		return errors.New("Config write rejected: ~/.openclaw/openclaw.json (size-drop:600->200).")
	} else if value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		rest = parsed
	}
	size := func(state map[string]any) (int, error) {
		if len(state) == 0 {
			return rest, nil
		}
		raw, err := json.MarshalIndent(map[string]any{"mcp": map[string]any{"servers": state}}, "", "  ")
		return rest + len(raw), err
	}
	current, err := readRawState()
	if err != nil {
		return err
	}
	before, err := size(current)
	if err != nil {
		return err
	}
	after, err := size(state)
	if err != nil {
		return err
	}
	if before >= 512 && after*2 < before {
		if err := editOpenClawEntry("refusal"); err != nil {
			return err
		}
		if os.Getenv(gatewayEnv) != "" {
			return errors.New("Gateway owning ~/.openclaw on local port 18999 could not complete config.patch for MCP configuration: Error: OpenClaw blocked this config update because it looked like it could overwrite or remove existing settings. Your current config was left unchanged. Correct the proposed update so it preserves existing settings, then retry.")
		}
		return fmt.Errorf("Config write rejected: ~/.openclaw/openclaw.json (size-drop:%d->%d). Rejected payload saved to ~/.openclaw/openclaw.json.rejected.2026-12-25T12-43-38-681Z.\n[openclaw] The CLI command failed.", before, after)
	}
	return writeRawState(state)
}

func addedFields() map[string]any {
	fields := map[string]any{}
	if value := os.Getenv(addedFieldsEnv); value != "" {
		if err := json.Unmarshal([]byte(value), &fields); err != nil {
			panic(err)
		}
	}
	return fields
}

// providerVersion is the version form a test asked for. Every form other than
// the oldest one is copied from what that version of the real program prints
// and writes.
func providerVersion(oldest string) string {
	if version := os.Getenv(versionEnv); version != "" {
		return version
	}
	return oldest
}

func runAntigravity(args []string) error {
	version := providerVersion("1.1.5")
	switch {
	case equalArgs(args, "--version"):
		if version == "1.1.5" {
			fmt.Println("agy version 1.1.5")
		} else {
			fmt.Println(version)
		}
		return nil
	case len(args) == 3 && args[0] == "plugin" && args[1] == "validate":
		for _, relative := range []string{"plugin.json", filepath.Join("rules", "witself.md")} {
			info, err := os.Stat(filepath.Join(args[2], relative))
			if err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("missing plugin file %s", relative)
			}
		}
		if _, err := os.Lstat(filepath.Join(args[2], "mcp_config.json")); !errors.Is(err, os.ErrNotExist) {
			return errors.New("rules-only plugin unexpectedly contains mcp_config.json")
		}
		if version == "1.1.5" {
			fmt.Println("Plugin validation passed")
			return nil
		}
		return validateAntigravityPlugin(args[2])
	default:
		return fmt.Errorf("unexpected Antigravity command: %v", args)
	}
}

// validateAntigravityPlugin answers as "agy plugin validate" 1.6.4 does for a
// plugin that holds one rule. Versions since 1.4.1 refuse a rule without a
// trigger.
func validateAntigravityPlugin(directory string) error {
	var manifest struct {
		Name string `json:"name"`
	}
	raw, err := os.ReadFile(filepath.Join(directory, "plugin.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	rule, err := os.ReadFile(filepath.Join(directory, "rules", "witself.md"))
	if err != nil {
		return err
	}
	rules := 0
	if frontmatter, ok := strings.CutPrefix(string(rule), "---\n"); ok {
		frontmatter, _, _ = strings.Cut(frontmatter, "\n---\n")
		for _, trigger := range []string{"always_on", "model_decision", "glob", "manual"} {
			if frontmatter == "trigger: "+trigger {
				rules = 1
			}
		}
	}
	fmt.Printf("Validating %s (%s)\n\n", manifest.Name, filepath.Join(directory, "plugin.json"))
	if rules == 0 {
		fmt.Println("  \u2717 rules/witself.md: no valid trigger in the frontmatter, so the rule never applies. Set trigger to always_on, model_decision, glob, manual")
	}
	fmt.Println("  \u26a0 plugin.json: no version: the plugin marketplace in Antigravity doesn't list a plugin without one. Add a \"version\", such as \"1.0.0\"")
	fmt.Println("  \u00b7 plugin.json: no logo: the plugin shows a generic icon. Add \"logo\": \"assets/logo.svg\" (a .png, .svg, .jpg, .jpeg or .webp file inside the plugin)")
	fmt.Printf("\n  skills 0 \u00b7 agents 0 \u00b7 rules %d \u00b7 hooks 0 \u00b7 mcpServers 0 \u00b7 sidecars 0 \u00b7 themes 0\n\n", rules)
	if rules == 0 {
		return errors.New("Error: validation failed: 1 error, 1 warning")
	}
	fmt.Println("\u2714 Validation passed with 1 warning")
	return nil
}

// runDSH models the two dsh contracts the preview integration relies on: the
// version probe and the composed-profile dump. The dump is produced by reading
// the home-level patch file the installer owns, so a test can prove that the
// managed block actually reaches a composed profile.
func runDSH(args []string) error {
	root := os.Getenv("DSH_HOME")
	if root == "" {
		return errors.New("DSH_HOME is required")
	}
	switch {
	case equalArgs(args, "--version"):
		fmt.Println("0.1.5-rc.1")
		return nil
	case equalArgs(args, "--profile", "headless", "--dump-config"):
		raw, err := os.ReadFile(filepath.Join(root, "cordis.patch.yml"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Print(composedDSHTree(string(raw)))
		return nil
	}
	return fmt.Errorf("unsupported dsh invocation %q", strings.Join(args, " "))
}

// This synthetic provider implements only literal top-level insert lists.
// Preserve full rows and inert !!js bytes so boundary checks see config fields.
func composedDSHTree(document string) string {
	var result strings.Builder
	inserting := false
	for _, line := range strings.Split(document, "\n") {
		if line == "- insert:" {
			inserting = true
			continue
		}
		if strings.HasPrefix(line, "- ") {
			inserting = false
		}
		if inserting && strings.HasPrefix(line, "    ") {
			result.WriteString(strings.TrimPrefix(line, "    ") + "\n")
		}
	}
	if result.Len() == 0 {
		return "[]\n"
	}
	return result.String()
}

// runCopilot answers as Copilot 1.0.73, the oldest supported version, or as
// 1.0.129. The newer one leaves "type" out of its list for local servers, warns
// about an invalid entry instead of failing, and can turn a server off.
func runCopilot(args []string) error {
	root := os.Getenv("COPILOT_HOME")
	if root == "" {
		return errors.New("COPILOT_HOME is required")
	}
	configPath := filepath.Join(root, "mcp-config.json")
	settingsPath := filepath.Join(root, "settings.json")
	version := providerVersion("1.0.73")
	oldest := version == "1.0.73"
	switch {
	case equalArgs(args, "--version"):
		fmt.Printf("GitHub Copilot CLI %s.\nRun 'copilot update' to check for updates.\n", version)
		return nil
	case equalArgs(args, "mcp", "add", "--help"):
		return nil
	case oldest && len(args) == 3 && args[0] == "mcp" && (args[1] == "disable" || args[1] == "enable"):
		return errors.New("error: too many arguments for 'mcp'. Expected 0 arguments but got 2.")
	}
	document, err := readCopilotDocument(configPath)
	if err != nil {
		return err
	}
	servers := document["mcpServers"].(map[string]any)
	valid, err := normalizeCopilotServers(configPath, servers, oldest)
	if err != nil {
		return err
	}
	disabled, err := readCopilotDisabled(settingsPath)
	if err != nil {
		return err
	}
	switch {
	case equalArgs(args, "mcp", "list", "--json"):
		listed := map[string]any{}
		for name := range valid {
			decorated := cloneAnyMap(servers[name].(map[string]any))
			decorated["source"] = "user"
			decorated["enabled"] = !disabled[name]
			if kind := decorated["type"]; !oldest && (kind == "local" || kind == "stdio") {
				delete(decorated, "type")
			}
			listed[name] = decorated
		}
		if !oldest {
			listed["computer-use"] = map[string]any{
				"tools": []string{"*"}, "command": filepath.Join(root, "computer-use-mcp"), "args": []string{},
				"cwd": "${PLUGIN_ROOT}", "sourcePlugin": "computer-use", "source": "builtin",
				"isDefaultServer": true, "enabled": false,
			}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"mcpServers": listed})
	case len(args) == 3 && args[0] == "mcp" && (args[1] == "disable" || args[1] == "enable"):
		if !valid[args[2]] {
			return fmt.Errorf("Error: Server %q not found.", args[2])
		}
		disabled[args[2]] = args[1] == "disable"
		if err := writeCopilotDisabled(settingsPath, disabled); err != nil {
			return err
		}
		fmt.Printf("%sd MCP server %q.\n", strings.ToUpper(args[1][:1])+args[1][1:], args[2])
		return nil
	case len(args) >= 3 && args[0] == "mcp" && args[1] == "add":
		name := args[2]
		if _, exists := servers[name]; exists {
			return fmt.Errorf("Error: Server %q already exists. To update it, remove it first:\n  copilot mcp remove %s", name, name)
		}
		binding := map[string]any{"type": "local", "tools": []string{"*"}}
		environment := map[string]string{}
		index := 3
		for index < len(args) && args[index] != "--" {
			if index+1 >= len(args) {
				return errors.New("missing Copilot add option value")
			}
			switch args[index] {
			case "--tools":
				binding["tools"] = []string{args[index+1]}
			case "--env":
				key, value, ok := strings.Cut(args[index+1], "=")
				if !ok {
					return errors.New("invalid Copilot --env assignment")
				}
				environment[key] = value
				binding["env"] = environment
			default:
				return fmt.Errorf("unexpected Copilot add option %q", args[index])
			}
			index += 2
		}
		if index+1 >= len(args) || args[index] != "--" {
			return errors.New("missing Copilot command separator")
		}
		binding["command"] = args[index+1]
		binding["args"] = append([]string{}, args[index+2:]...)
		for field, value := range addedFields() {
			binding[field] = value
		}
		servers[name] = binding
		if err := writeCopilotDocument(configPath, document); err != nil {
			return err
		}
		fmt.Printf("Added server %q\n", name)
		return nil
	case len(args) == 3 && args[0] == "mcp" && args[1] == "remove":
		if !valid[args[2]] {
			return fmt.Errorf("Error: Server %q not found.", args[2])
		}
		delete(servers, args[2])
		if disabled[args[2]] {
			delete(disabled, args[2])
			if err := writeCopilotDisabled(settingsPath, disabled); err != nil {
				return err
			}
		}
		if err := writeCopilotDocument(configPath, document); err != nil {
			return err
		}
		fmt.Printf("Removed server %q\n", args[2])
		return nil
	default:
		return fmt.Errorf("unexpected Copilot command: %v", args)
	}
}

// normalizeCopilotServers changes each entry as Copilot does when it reads the
// file. "mcp add" and "mcp remove" save the entries in this form. It returns the
// names of the valid ones; Copilot keeps an invalid entry as it is.
func normalizeCopilotServers(configPath string, servers map[string]any, oldest bool) (map[string]bool, error) {
	known := []string{"tools", "type", "command", "args", "env", "url", "headers", "cwd", "timeout", "deferTools"}
	if !oldest {
		known = append(known, "disableToolCache", "slowConnectionThresholdMs", "workspaceIndependent")
	}
	for field := range addedFields() {
		known = append(known, field)
	}
	valid := map[string]bool{}
	for name, raw := range servers {
		entry, _ := raw.(map[string]any)
		normalized := map[string]any{}
		for _, field := range known {
			if value, exists := entry[field]; exists {
				normalized[field] = value
			}
		}
		if !oldest && normalized["type"] == "streamable-http" {
			normalized["type"] = "http"
		}
		switch normalized["type"] {
		case nil, "local", "stdio", "http", "sse":
		default:
			if oldest {
				return nil, fmt.Errorf("Error: Failed to read configuration from %s: Error: mcpServers.%s.type: Invalid literal value", configPath, name)
			}
			fmt.Fprintf(os.Stderr, "Warning: MCP config %q: Skipping invalid MCP server %q: type: Invalid literal value\n", configPath, name)
			continue
		}
		if normalized["tools"] == nil {
			normalized["tools"] = []string{"*"}
		}
		if normalized["command"] != nil && normalized["args"] == nil {
			normalized["args"] = []string{}
		}
		servers[name] = normalized
		valid[name] = true
	}
	return valid, nil
}

func readCopilotDisabled(path string) (map[string]bool, error) {
	disabled := map[string]bool{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return disabled, nil
	}
	if err != nil {
		return nil, err
	}
	var settings struct {
		Disabled []string `json:"disabledMcpServers"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, err
	}
	for _, name := range settings.Disabled {
		disabled[name] = true
	}
	return disabled, nil
}

func writeCopilotDisabled(path string, disabled map[string]bool) error {
	names := []string{}
	for name, off := range disabled {
		if off {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	settings := map[string]any{}
	if len(names) > 0 {
		settings["disabledMcpServers"] = names
	}
	return writeCopilotDocument(path, settings)
}

func equalArgs(actual []string, expected ...string) bool {
	if len(actual) != len(expected) {
		return false
	}
	for index := range actual {
		if actual[index] != expected[index] {
			return false
		}
	}
	return true
}

// openClawConfigPath is the config that OpenClaw uses: the one that is selected,
// or else its default one, for which stateEnv stands here, so that no test comes
// near a real one. The fake keeps only the servers in it.
func openClawConfigPath() (string, error) {
	if path := os.Getenv("OPENCLAW_CONFIG_PATH"); path != "" {
		return path, nil
	}
	if path := os.Getenv(stateEnv); path != "" {
		return path, nil
	}
	return "", errors.New(stateEnv + " is required")
}

func readRawState() (map[string]any, error) {
	path, err := openClawConfigPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if state == nil {
		state = map[string]any{}
	}
	return state, nil
}

func writeRawState(state map[string]any) error {
	path, err := openClawConfigPath()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

func readCopilotDocument(path string) (map[string]any, error) {
	document := map[string]any{}
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, &document); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	servers, ok := document["mcpServers"].(map[string]any)
	if !ok {
		servers = map[string]any{}
		document["mcpServers"] = servers
	}
	return document, nil
}

func writeCopilotDocument(path string, document map[string]any) error {
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func cloneAnyMap(input map[string]any) map[string]any {
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func consumeFailNextAdd() (bool, error) {
	path := os.Getenv(failNextAddEnv)
	if path == "" {
		return false, nil
	}
	if err := os.Remove(path); err == nil {
		return true, nil
	} else if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else {
		return false, err
	}
}

func appendInvocation(args []string) error {
	path := os.Getenv(logEnv)
	if path == "" {
		return errors.New(logEnv + " is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	workingDirectory, err := os.Getwd()
	if err != nil {
		return err
	}
	if artifact := os.Getenv(cwdArtifactEnv); artifact != "" {
		if filepath.Base(artifact) != artifact {
			return errors.New(cwdArtifactEnv + " must be a base name")
		}
		if err := os.WriteFile(filepath.Join(workingDirectory, artifact), []byte("provider side effect\n"), 0o600); err != nil {
			return err
		}
	}
	return json.NewEncoder(file).Encode(invocation{
		Args:             append([]string(nil), args...),
		WorkingDirectory: workingDirectory,
	})
}

func updateRegistry(update func(*registry)) error {
	path := os.Getenv(stateEnv)
	if path == "" {
		return errors.New(stateEnv + " is required")
	}
	state := registry{Servers: map[string][]string{}, Environment: map[string]map[string]string{}}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if state.Servers == nil {
		state.Servers = map[string][]string{}
	}
	if state.Environment == nil {
		state.Environment = map[string]map[string]string{}
	}
	update(&state)
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return writeCodexConfig(state)
}

func writeCodexConfig(state registry) error {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		return nil
	}
	path := filepath.Join(root, "config.toml")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	names := make([]string, 0, len(state.Servers))
	for name := range state.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	var out strings.Builder
	for _, name := range names {
		command := state.Servers[name]
		if len(command) == 0 {
			continue
		}
		fmt.Fprintf(&out, "[mcp_servers.%s]\n", name)
		fmt.Fprintf(&out, "command = %s\n", strconv.Quote(command[0]))
		out.WriteString("args = [")
		for index, arg := range command[1:] {
			if index != 0 {
				out.WriteString(", ")
			}
			out.WriteString(strconv.Quote(arg))
		}
		out.WriteString("]\n")
		if environment := state.Environment[name]; len(environment) != 0 {
			keys := make([]string, 0, len(environment))
			for key := range environment {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			out.WriteString("env = { ")
			for index, key := range keys {
				if index != 0 {
					out.WriteString(", ")
				}
				fmt.Fprintf(&out, "%s = %s", key, strconv.Quote(environment[key]))
			}
			out.WriteString(" }\n")
		}
		out.WriteByte('\n')
	}
	return os.WriteFile(path, []byte(out.String()), 0o600)
}
