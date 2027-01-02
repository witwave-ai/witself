package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	openClawCLIJSONLimit                = 1024 * 1024
	openClawCLIReadTimeout              = 45 * time.Second
	openClawCLIMutationTimeout          = 45 * time.Second
	openClawCLIWaitDelay                = 250 * time.Millisecond
	openClawMCPConnectTimeoutSeconds    = 60
	openClawMCPEnvironmentValueMaxBytes = 4096
	// openClawRedactedValue is what OpenClaw 2026.10.9 and newer print in place
	// of every environment value and of an argument that looks like a secret.
	openClawRedactedValue = "__OPENCLAW_REDACTED__"
	// openClawRemovalCommands removes the entry by hand. OpenClaw refuses the
	// first command alone when the entry is most of the config, see
	// removeOpenClawMCP.
	openClawRemovalCommands = "`openclaw mcp unset witself` (if OpenClaw refuses that, first run `openclaw config unset mcp.servers.witself.env` and `openclaw config unset mcp.servers.witself.args`, beginning with the longer value; if it refuses those too, " + openClawEditorAdvice + ")"
	// openClawEditorAdvice is the way out when OpenClaw refuses every command.
	openClawEditorAdvice = "delete `mcp.servers.witself` in an editor from its config file, openclaw.json or the one that OPENCLAW_CONFIG_PATH names"
	// openClawChangedServerAdvice says what helps when the entry was changed.
	// Witself never replaces or removes such an entry itself.
	openClawChangedServerAdvice    = "undo the change, or run " + openClawRemovalCommands + ", and try again"
	openClawUnrecordedServerAdvice = "if you do not need it, run " + openClawRemovalCommands + " and try again"
)

var openClawUnsupportedSelectorEnvironment = []string{
	"OPENCLAW_HOME",
	"OPENCLAW_WORKSPACE_DIR",
	"OPENCLAW_AGENT_DIR",
	"OPENCLAW_INCLUDE_ROOTS",
}

var errOpenClawNonStandardServer = errors.New("openclaw-managed mcp.servers.witself has a non-standard registration; refusing to modify it; " + openClawChangedServerAdvice)

// openClawEditorError is OpenClaw's refusal of every write that removes the
// entry. Its text ends with the whole way out. That is not "try again": after a
// failed connection, connecting again would only add the entry once more.
type openClawEditorError struct {
	err error
}

func (e *openClawEditorError) Error() string {
	return e.err.Error() + "; " + openClawEditorAdvice + ", and then run `witself uninstall openclaw`"
}

func (e *openClawEditorError) Unwrap() error { return e.err }

// openClawAdviceAfter returns advice, unless err already ends with its own.
func openClawAdviceAfter(err error, advice string) string {
	var editor *openClawEditorError
	if errors.As(err, &editor) {
		return ""
	}
	return "; " + advice
}

type openClawAgent struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace"`
	IsDefault bool   `json:"isDefault"`
}

type openClawMCPBinding struct {
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	Env            map[string]string `json:"env,omitempty"`
	ConnectTimeout int               `json:"connectTimeout,omitempty"`
}

type openClawMCPConfigSnapshot struct {
	targetExists bool
	target       string
	nonTarget    map[string]string
}

func validateOpenClawDefaultAgent(runtimeCLI string) (string, error) {
	agent, err := inspectOpenClawDefaultAgent(runtimeCLI)
	if err != nil {
		return "", err
	}
	return agent.Workspace, nil
}

func inspectOpenClawDefaultAgent(runtimeCLI string) (openClawAgent, error) {
	return inspectOpenClawDefaultAgentWithEnvironment(runtimeCLI, nil)
}

func inspectOpenClawDefaultAgentWithEnvironment(runtimeCLI string, environment map[string]string) (openClawAgent, error) {
	raw, err := openClawCLIJSONWithEnvironment(runtimeCLI, environment, "agents", "list", "--json")
	if err != nil {
		return openClawAgent{}, unavailableIntegrationTopology(fmt.Errorf("inspect OpenClaw agents: %w", err))
	}
	var agents []openClawAgent
	if err := json.Unmarshal(raw, &agents); err != nil {
		return openClawAgent{}, fmt.Errorf("parse OpenClaw agent list: %w", err)
	}
	if len(agents) != 1 {
		return openClawAgent{}, fmt.Errorf("openclaw has %d configured agents; Witself phase-1 integration requires exactly one default agent", len(agents))
	}
	agent := agents[0]
	workspace := strings.TrimSpace(agent.Workspace)
	if strings.TrimSpace(agent.ID) == "" || !agent.IsDefault || workspace == "" {
		return openClawAgent{}, errors.New("openclaw's sole agent is not an unambiguous default agent with a workspace")
	}
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return openClawAgent{}, fmt.Errorf("openclaw default workspace must be a clean absolute path, got %q", workspace)
	}
	agent.ID = strings.TrimSpace(agent.ID)
	agent.Workspace = workspace
	return agent, nil
}

func validateOpenClawInstalledTopology(cfg transcriptcapture.Config) error {
	agent, err := inspectOpenClawDefaultAgentWithEnvironment(cfg.RuntimeCLICommand, cfg.MCPEnvironment)
	if err != nil {
		return fmt.Errorf("openclaw topology no longer matches the installed single-agent binding: %w", err)
	}
	if agent.ID != cfg.RuntimeAgentID {
		return fmt.Errorf("openclaw default agent changed from installed %s to %s; refusing to expose the credential-bound MCP server", cfg.RuntimeAgentID, agent.ID)
	}
	if agent.Workspace != cfg.RuntimeWorkspace {
		return fmt.Errorf("openclaw default workspace changed from installed %s to %s; refusing to expose the credential-bound MCP server", cfg.RuntimeWorkspace, agent.Workspace)
	}
	return nil
}

func validateOpenClawInstalledIntegration(cfg transcriptcapture.Config) error {
	if err := validateOpenClawInstalledTopology(cfg); err != nil {
		return err
	}
	expected, err := openClawMCPBindingFromConfig(cfg.MCPCommand, cfg)
	if err != nil {
		return fmt.Errorf("reconstruct installed OpenClaw MCP binding: %w", err)
	}
	current, exists, err := inspectOpenClawMCPWithEnvironment(cfg.RuntimeCLICommand, cfg.MCPEnvironment, expected)
	if err != nil {
		return fmt.Errorf("inspect installed OpenClaw MCP binding: %w", err)
	}
	if !exists {
		return incompleteIntegrationTopology(errors.New("installed OpenClaw MCP server witself is missing; run `witself install openclaw` again"))
	}
	if !equalOpenClawMCPBinding(current, expected) {
		return errors.New("installed OpenClaw MCP server witself does not match the persisted exact binding; " + openClawChangedServerAdvice)
	}
	return nil
}

func openClawCLIJSONWithEnvironment(runtimeCLI string, environment map[string]string, args ...string) ([]byte, error) {
	return openClawCLIJSONWithTimeout(runtimeCLI, environment, openClawCLIReadTimeout, args...)
}

func openClawCLIJSONWithTimeout(runtimeCLI string, environment map[string]string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := openClawCommandContext(ctx, runtimeCLI, environment, args...)
	cleanup, err := isolateProviderCLIWorkingDirectory(cmd, "OpenClaw")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	stdout := &antigravityValidationOutput{limit: openClawCLIJSONLimit}
	stderr := &antigravityValidationOutput{limit: genericProviderCLIOutputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("openclaw CLI timed out after %s: %w", timeout, ctx.Err())
		}
		message := openClawJSONErrorMessage(stdout.buffer.Bytes())
		if message == "" {
			message = strings.TrimSpace(stderr.String())
		}
		if message == "" {
			message = err.Error()
		}
		return nil, errors.New(message)
	}
	if stdout.truncated {
		return nil, fmt.Errorf("openclaw JSON output exceeds %d bytes", openClawCLIJSONLimit)
	}
	return append([]byte(nil), stdout.buffer.Bytes()...), nil
}

// openClawJSONErrorMessage returns the reason that a failed --json command
// prints, with OpenClaw's own advice. An OpenClaw update can make the config
// invalid, for example because of an entry that Witself added to an older one;
// OpenClaw's repair converts that entry.
func openClawJSONErrorMessage(raw []byte) string {
	var failure struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		RepairHint string `json:"repairHint"`
		Issues     []struct {
			Path    string `json:"path"`
			Message string `json:"message"`
		} `json:"issues"`
	}
	if json.Unmarshal(raw, &failure) != nil || failure.Error.Message == "" {
		return ""
	}
	message := failure.Error.Message
	for _, issue := range failure.Issues {
		message += "; " + issue.Path + ": " + issue.Message
	}
	if failure.RepairHint == "" && len(failure.Issues) > 0 {
		// Versions before 2026.12 give this advice only on standard error.
		failure.RepairHint = "Run `openclaw doctor --fix` to repair, then retry."
	}
	if failure.RepairHint != "" {
		message += "; " + failure.RepairHint
	}
	return message
}

func openClawCommandContext(ctx context.Context, runtimeCLI string, environment map[string]string, args ...string) *exec.Cmd {
	cmd := providerCommandContext(ctx, runtimeCLI, args...)
	cmd.WaitDelay = openClawCLIWaitDelay
	if environment == nil {
		return cmd
	}
	cmd.Env = openClawCommandEnvironment(os.Environ(), environment)
	return cmd
}

func openClawCommandEnvironment(inherited []string, environment map[string]string) []string {
	values := make(map[string]string, len(inherited))
	for _, entry := range inherited {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	pinnedKeys := append([]string{
		"WITSELF_HOME",
		"OPENCLAW_CONFIG_PATH",
		"OPENCLAW_STATE_DIR",
		"OPENCLAW_PROFILE",
	}, openClawUnsupportedSelectorEnvironment...)
	for inheritedKey := range values {
		for _, pinnedKey := range pinnedKeys {
			if strings.EqualFold(inheritedKey, pinnedKey) {
				delete(values, inheritedKey)
				break
			}
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys)+len(environment))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	overlayKeys := make([]string, 0, len(environment))
	for key := range environment {
		overlayKeys = append(overlayKeys, key)
	}
	sort.Strings(overlayKeys)
	for _, key := range overlayKeys {
		result = append(result, key+"="+environment[key])
	}
	return result
}

func captureOpenClawMCPEnvironment() (map[string]string, error) {
	for _, key := range openClawUnsupportedSelectorEnvironment {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return nil, fmt.Errorf("%s is not supported by the phase-1 OpenClaw integration; unset it before installing Witself", key)
		}
	}
	witselfHome, err := local.Home()
	if err != nil {
		return nil, fmt.Errorf("resolve WITSELF_HOME: %w", err)
	}
	if strings.TrimSpace(witselfHome) != witselfHome {
		return nil, errors.New("`WITSELF_HOME` must not have leading or trailing whitespace for OpenClaw integration")
	}
	witselfHome, err = cleanAbsoluteOpenClawEnvironmentPath("WITSELF_HOME", witselfHome)
	if err != nil {
		return nil, err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve default OpenClaw namespace: %w", err)
	}
	userHome, err = cleanAbsoluteOpenClawEnvironmentPath("HOME", userHome)
	if err != nil {
		return nil, err
	}
	// Persist the default namespace as explicit paths too. Otherwise a later
	// HOME change could make reinstall or uninstall operate on a different
	// OpenClaw profile even though no OPENCLAW_* selector was set originally.
	defaultStateDirectory := filepath.Join(userHome, ".openclaw")
	environment := map[string]string{
		"WITSELF_HOME":         witselfHome,
		"OPENCLAW_STATE_DIR":   defaultStateDirectory,
		"OPENCLAW_CONFIG_PATH": filepath.Join(defaultStateDirectory, "openclaw.json"),
	}
	for _, key := range []string{"OPENCLAW_CONFIG_PATH", "OPENCLAW_STATE_DIR"} {
		value := strings.TrimSpace(os.Getenv(key))
		if value == "" {
			continue
		}
		value, err = cleanAbsoluteOpenClawEnvironmentPath(key, value)
		if err != nil {
			return nil, err
		}
		environment[key] = value
	}
	if strings.TrimSpace(os.Getenv("OPENCLAW_CONFIG_PATH")) == "" {
		environment["OPENCLAW_CONFIG_PATH"] = filepath.Join(environment["OPENCLAW_STATE_DIR"], "openclaw.json")
	}
	if profile := strings.TrimSpace(os.Getenv("OPENCLAW_PROFILE")); profile != "" {
		if err := validateOpenClawProfile(profile); err != nil {
			return nil, err
		}
		if strings.TrimSpace(os.Getenv("OPENCLAW_STATE_DIR")) == "" {
			directoryName := ".openclaw"
			if !strings.EqualFold(profile, "default") {
				directoryName += "-" + profile
			}
			environment["OPENCLAW_STATE_DIR"] = filepath.Join(userHome, directoryName)
		}
		if strings.TrimSpace(os.Getenv("OPENCLAW_CONFIG_PATH")) == "" {
			environment["OPENCLAW_CONFIG_PATH"] = filepath.Join(environment["OPENCLAW_STATE_DIR"], "openclaw.json")
		}
		environment["OPENCLAW_PROFILE"] = profile
	}
	return environment, nil
}

func legacyOpenClawDefaultEnvironmentCanMigrate(previous, desired map[string]string) bool {
	if len(previous) != 1 || previous["WITSELF_HOME"] == "" || len(desired) != 3 {
		return false
	}
	return previous["WITSELF_HOME"] == desired["WITSELF_HOME"] &&
		desired["OPENCLAW_STATE_DIR"] != "" &&
		desired["OPENCLAW_CONFIG_PATH"] == filepath.Join(desired["OPENCLAW_STATE_DIR"], "openclaw.json") &&
		desired["OPENCLAW_PROFILE"] == ""
}

func cleanAbsoluteOpenClawEnvironmentPath(key, value string) (string, error) {
	if value == "~" || strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", key, err)
		}
		if value == "~" {
			value = home
		} else {
			value = filepath.Join(home, strings.TrimPrefix(value, "~/"))
		}
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", key, err)
	}
	absolute = filepath.Clean(absolute)
	if len(absolute) > openClawMCPEnvironmentValueMaxBytes || strings.ContainsAny(absolute, "\x00\r\n") {
		return "", fmt.Errorf("%s resolves to an invalid path", key)
	}
	return absolute, nil
}

func validateOpenClawProfile(profile string) error {
	if len(profile) == 0 || len(profile) > 64 || !isOpenClawProfileLetterOrDigit(profile[0]) {
		return errors.New("`OPENCLAW_PROFILE` must start with an ASCII letter or digit and contain at most 64 letters, digits, hyphens, or underscores")
	}
	for _, value := range []byte(profile) {
		if !isOpenClawProfileLetterOrDigit(value) && value != '-' && value != '_' {
			return errors.New("`OPENCLAW_PROFILE` must start with an ASCII letter or digit and contain at most 64 letters, digits, hyphens, or underscores")
		}
	}
	return nil
}

func isOpenClawProfileLetterOrDigit(value byte) bool {
	return (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z') || (value >= '0' && value <= '9')
}

func openClawMCPBindingFromServeArgs(serveArgs []string) (openClawMCPBinding, error) {
	environment, err := captureOpenClawMCPEnvironment()
	if err != nil {
		return openClawMCPBinding{}, err
	}
	return openClawMCPBindingFromServeArgsAndEnvironment(serveArgs, environment)
}

func openClawMCPBindingFromServeArgsAndEnvironment(serveArgs []string, environment map[string]string) (openClawMCPBinding, error) {
	return openClawMCPBindingFromServeArgsEnvironmentAndTimeout(serveArgs, environment, openClawMCPConnectTimeoutSeconds)
}

func openClawMCPBindingFromServeArgsEnvironmentAndTimeout(serveArgs []string, environment map[string]string, connectTimeout int) (openClawMCPBinding, error) {
	if len(serveArgs) == 0 || !filepath.IsAbs(serveArgs[0]) || filepath.Clean(serveArgs[0]) != serveArgs[0] {
		return openClawMCPBinding{}, errors.New("openclaw MCP command must use a clean absolute executable path")
	}
	if err := validateOpenClawBindingEnvironment(environment, true); err != nil {
		return openClawMCPBinding{}, err
	}
	if connectTimeout <= 0 || connectTimeout > 3600 {
		return openClawMCPBinding{}, errors.New("openclaw MCP connect timeout must be between 1 and 3600 seconds")
	}
	return openClawMCPBinding{
		Command: serveArgs[0], Args: append([]string(nil), serveArgs[1:]...),
		Env: cloneOpenClawEnvironment(environment), ConnectTimeout: connectTimeout,
	}, nil
}

func inspectOpenClawMCPWithEnvironment(runtimeCLI string, environment map[string]string, candidates ...openClawMCPBinding) (openClawMCPBinding, bool, error) {
	binding, exists, _, err := inspectOpenClawMCPState(runtimeCLI, environment, candidates...)
	return binding, exists, err
}

// inspectOpenClawMCPState reads the servers as OpenClaw lists them. A hidden
// value never equals a real one, so an entry with hidden values counts as
// foreign until OpenClaw confirms that it stores exactly one of the candidates.
func inspectOpenClawMCPState(runtimeCLI string, environment map[string]string, candidates ...openClawMCPBinding) (openClawMCPBinding, bool, openClawMCPConfigSnapshot, error) {
	binding, exists, snapshot, err := listOpenClawMCPState(runtimeCLI, environment)
	if err != nil || !exists {
		return binding, exists, snapshot, err
	}
	for _, candidate := range candidates {
		if !openClawMCPBindingHides(binding, candidate) {
			continue
		}
		stored, err := openClawStoresMCPBinding(runtimeCLI, environment, candidate)
		if err != nil {
			return openClawMCPBinding{}, false, snapshot, err
		}
		if stored {
			return candidate, true, snapshot, nil
		}
	}
	return binding, exists, snapshot, nil
}

// openClawMCPBindingHides reports whether listed shows candidate with at least
// one value hidden and every visible value equal.
func openClawMCPBindingHides(listed, candidate openClawMCPBinding) bool {
	if len(listed.Args) != len(candidate.Args) {
		return false
	}
	hidden := false
	revealed := listed
	revealed.Args = append([]string(nil), listed.Args...)
	for index, value := range revealed.Args {
		if value == openClawRedactedValue {
			hidden, revealed.Args[index] = true, candidate.Args[index]
		}
	}
	revealed.Env = cloneOpenClawEnvironment(listed.Env)
	for key, value := range revealed.Env {
		if expected, exists := candidate.Env[key]; exists && value == openClawRedactedValue {
			hidden, revealed.Env[key] = true, expected
		}
	}
	return hidden && equalOpenClawMCPBinding(revealed, candidate)
}

// openClawStoresMCPBinding asks OpenClaw to replace the entry with candidate on
// the condition that it already is exactly candidate. That can never change the
// config: OpenClaw answers "No change", or it declines. Every OpenClaw that
// hides values knows this condition, which came with 2026.9.1.
func openClawStoresMCPBinding(runtimeCLI string, environment map[string]string, candidate openClawMCPBinding) (bool, error) {
	fields := map[string]any{
		"command": candidate.Command, "args": candidate.Args,
		"connectionTimeoutMs": candidate.ConnectTimeout * 1000,
	}
	if len(candidate.Env) != 0 {
		fields["env"] = candidate.Env
	}
	entry, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	_, err = openClawCLIJSONWithEnvironment(runtimeCLI, environment, "config", "set", "mcp.servers.witself", string(entry),
		"--strict-json", "--expect-current-json", string(entry))
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "expectation did not match") {
		return false, nil
	}
	return false, fmt.Errorf("compare OpenClaw-managed mcp.servers.witself: %w", err)
}

// listOpenClawMCPServers returns the listed text of witself, if it exists, and
// a snapshot of all servers.
func listOpenClawMCPServers(runtimeCLI string, environment map[string]string) (json.RawMessage, openClawMCPConfigSnapshot, error) {
	raw, err := openClawCLIJSONWithEnvironment(runtimeCLI, environment, "mcp", "list", "--json")
	if err != nil {
		return nil, openClawMCPConfigSnapshot{}, fmt.Errorf("list OpenClaw MCP servers: %w", err)
	}
	if err := rejectDuplicateJSONKeys(raw); err != nil {
		return nil, openClawMCPConfigSnapshot{}, fmt.Errorf("parse OpenClaw MCP server list: %w", err)
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
		if err == nil {
			err = errors.New("root must be a JSON object")
		}
		return nil, openClawMCPConfigSnapshot{}, fmt.Errorf("parse OpenClaw MCP server list: %w", err)
	}
	snapshot := openClawMCPConfigSnapshot{nonTarget: map[string]string{}}
	for name, rawDefinition := range servers {
		if name != "witself" && strings.EqualFold(name, "witself") {
			return nil, openClawMCPConfigSnapshot{}, fmt.Errorf("OpenClaw MCP server %q collides case-insensitively with witself", name)
		}
		canonical, canonicalErr := canonicalCopilotJSON(rawDefinition)
		if canonicalErr != nil {
			return nil, openClawMCPConfigSnapshot{}, fmt.Errorf("parse OpenClaw MCP server %s: %w", name, canonicalErr)
		}
		if name == "witself" {
			snapshot.targetExists = true
			snapshot.target = canonical
		} else {
			snapshot.nonTarget[name] = canonical
		}
	}
	return servers["witself"], snapshot, nil
}

// openClawMCPDefinitionShows reports whether a listed server has the command,
// arguments and environment of binding, as far as OpenClaw shows them. Other
// fields do not count.
func openClawMCPDefinitionShows(definition json.RawMessage, binding openClawMCPBinding) bool {
	var fields struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	if json.Unmarshal(definition, &fields) != nil {
		return false
	}
	listed := openClawMCPBinding{Command: fields.Command, Args: fields.Args, Env: fields.Env, ConnectTimeout: binding.ConnectTimeout}
	return equalOpenClawMCPBinding(listed, binding) || openClawMCPBindingHides(listed, binding)
}

// listOpenClawMCPState reads witself as Witself's own form of a server. The
// snapshot is also valid when it is another form.
func listOpenClawMCPState(runtimeCLI string, environment map[string]string) (openClawMCPBinding, bool, openClawMCPConfigSnapshot, error) {
	definition, snapshot, err := listOpenClawMCPServers(runtimeCLI, environment)
	if err != nil || !snapshot.targetExists {
		return openClawMCPBinding{}, false, snapshot, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(definition, &fields); err != nil {
		return openClawMCPBinding{}, false, snapshot, fmt.Errorf("parse OpenClaw-managed mcp.servers.witself registration: %w", err)
	}
	for field := range fields {
		switch field {
		case "command", "args", "env", "connectTimeout", "connectionTimeoutMs":
		default:
			return openClawMCPBinding{}, false, snapshot, errOpenClawNonStandardServer
		}
	}
	if fields["command"] == nil || fields["args"] == nil ||
		(fields["connectTimeout"] != nil && fields["connectionTimeoutMs"] != nil) {
		return openClawMCPBinding{}, false, snapshot, errOpenClawNonStandardServer
	}
	var binding openClawMCPBinding
	if err := json.Unmarshal(definition, &binding); err != nil {
		return openClawMCPBinding{}, false, snapshot, fmt.Errorf("parse OpenClaw-managed mcp.servers.witself registration: %w", err)
	}
	// Since 2026.8.1 OpenClaw stores connectTimeout, in seconds, under this name.
	if raw := fields["connectionTimeoutMs"]; raw != nil {
		milliseconds := 0
		if err := json.Unmarshal(raw, &milliseconds); err != nil || milliseconds <= 0 || milliseconds%1000 != 0 {
			return openClawMCPBinding{}, false, snapshot, errOpenClawNonStandardServer
		}
		binding.ConnectTimeout = milliseconds / 1000
	}
	if strings.TrimSpace(binding.Command) == "" || binding.Args == nil || !filepath.IsAbs(binding.Command) || filepath.Clean(binding.Command) != binding.Command {
		return openClawMCPBinding{}, false, snapshot, errors.New("openclaw-managed mcp.servers.witself has an incomplete registration; refusing to modify it; " + openClawChangedServerAdvice)
	}
	visible := map[string]string{}
	for key, value := range binding.Env {
		if value != openClawRedactedValue {
			visible[key] = value
		}
	}
	if err := validateOpenClawBindingEnvironment(visible, false); err != nil {
		return openClawMCPBinding{}, false, snapshot, fmt.Errorf("%w: %w", errOpenClawNonStandardServer, err)
	}
	return binding, true, snapshot, nil
}

func equalOpenClawMCPConfigSnapshot(left, right openClawMCPConfigSnapshot) bool {
	return left.targetExists == right.targetExists && left.target == right.target &&
		equalCopilotSemanticFields(left.nonTarget, right.nonTarget)
}

func verifyOpenClawNonTargetPreservation(before, after openClawMCPConfigSnapshot) error {
	if !equalCopilotSemanticFields(before.nonTarget, after.nonTarget) {
		return errors.New("OpenClaw changed sibling MCP servers during the Witself mutation")
	}
	return nil
}

func equalOpenClawMCPBinding(left, right openClawMCPBinding) bool {
	if left.Command != right.Command || left.ConnectTimeout != right.ConnectTimeout || len(left.Args) != len(right.Args) || !equalOpenClawMCPEnvironment(left.Env, right.Env) {
		return false
	}
	for index := range left.Args {
		if left.Args[index] != right.Args[index] {
			return false
		}
	}
	return true
}

// announceOpenClawChange explains the silence that follows. OpenClaw starts anew
// for each of the commands, and stopping between two of them leaves a part.
func announceOpenClawChange() {
	if !suppressIntegrationSuccessOutput {
		fmt.Println("changing OpenClaw's config; this can take a minute, do not interrupt it")
	}
}

func containsOpenClawMCPBinding(bindings []openClawMCPBinding, binding openClawMCPBinding) bool {
	return slices.ContainsFunc(bindings, func(candidate openClawMCPBinding) bool {
		return equalOpenClawMCPBinding(candidate, binding)
	})
}

func equalOpenClawMCPEnvironment(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func cloneOpenClawEnvironment(environment map[string]string) map[string]string {
	cloned := make(map[string]string, len(environment))
	for key, value := range environment {
		cloned[key] = value
	}
	return cloned
}

func validateOpenClawBindingEnvironment(environment map[string]string, requireWitselfHome bool) error {
	if requireWitselfHome && strings.TrimSpace(environment["WITSELF_HOME"]) == "" {
		return errors.New("openclaw MCP environment requires WITSELF_HOME")
	}
	for key, value := range environment {
		switch key {
		case "WITSELF_HOME", "OPENCLAW_CONFIG_PATH", "OPENCLAW_STATE_DIR":
			if value == "" || len(value) > openClawMCPEnvironmentValueMaxBytes || strings.ContainsAny(value, "\x00\r\n") || !filepath.IsAbs(value) || filepath.Clean(value) != value {
				return fmt.Errorf("openclaw MCP environment %s must be a clean absolute path", key)
			}
		case "OPENCLAW_PROFILE":
			if err := validateOpenClawProfile(value); err != nil {
				return err
			}
		default:
			return fmt.Errorf("openclaw MCP environment key %q is not allowed", key)
		}
	}
	return nil
}

func openClawMCPBindingFromConfig(executable string, cfg transcriptcapture.Config) (openClawMCPBinding, error) {
	if strings.TrimSpace(cfg.MCPCommand) != "" {
		executable = strings.TrimSpace(cfg.MCPCommand)
	}
	account := strings.TrimSpace(cfg.Account)
	if account == "" {
		account = "default"
	}
	realm := strings.TrimSpace(cfg.Realm)
	if realm == "" {
		realm = "default"
	}
	agent := strings.TrimSpace(cfg.Agent)
	if agent == "" {
		agent = strings.TrimSpace(cfg.AgentName)
	}
	if agent == "" {
		return openClawMCPBinding{}, errors.New("installed OpenClaw integration has no agent name")
	}
	return openClawMCPBindingFromServeArgsEnvironmentAndTimeout(runtimeMCPServeArgs(
		transcriptcapture.RuntimeOpenClaw,
		executable,
		account,
		realm,
		agent,
		cfg.Location.Name,
	), cfg.MCPEnvironment, cfg.MCPConnectTimeoutSeconds)
}

type openClawMCPInstallPlan struct {
	desired          openClawMCPBinding
	expected         openClawMCPConfigSnapshot
	registerRequired bool
}

// prepareOpenClawMCPInstallPlan permits replacement only when the live
// definition exactly matches the prior durable integration. The returned plan
// fences register against the exact expected post-prepare state: either the
// desired binding is already owned by the same durable config, or the name must
// remain absent until this process invokes the provider CLI.
func prepareOpenClawMCPInstallPlan(runtimeCLI, executable string, desired transcriptcapture.Config, previous *transcriptcapture.Config) (openClawMCPInstallPlan, bool, error) {
	desiredBinding, err := openClawMCPBindingFromConfig(executable, desired)
	if err != nil {
		return openClawMCPInstallPlan{}, false, err
	}
	candidates := []openClawMCPBinding{desiredBinding}
	var previousBinding openClawMCPBinding
	if previous != nil {
		previousBinding, err = openClawMCPBindingFromConfig(executable, *previous)
		if err != nil {
			return openClawMCPInstallPlan{}, false, err
		}
		candidates = append(candidates, previousBinding)
	}
	current, exists, currentSnapshot, err := inspectOpenClawMCPState(runtimeCLI, desired.MCPEnvironment, candidates...)
	if err != nil {
		return openClawMCPInstallPlan{}, false, err
	}
	plan := openClawMCPInstallPlan{
		desired: desiredBinding, expected: currentSnapshot, registerRequired: true,
	}
	if !exists {
		return plan, false, nil
	}
	if previous == nil {
		return openClawMCPInstallPlan{}, false, errors.New("openclaw-managed mcp.servers.witself exists without a Witself integration record; refusing to claim or replace it; " + openClawUnrecordedServerAdvice)
	}
	if equalOpenClawMCPBinding(current, desiredBinding) {
		if !equalOpenClawMCPBinding(previousBinding, desiredBinding) {
			return openClawMCPInstallPlan{}, false, errors.New("openclaw-managed mcp.servers.witself matches the requested binding but not the prior durable integration; refusing to claim an unjournaled interrupted rebind")
		}
		plan.registerRequired = false
		return plan, false, nil
	}
	if !equalOpenClawMCPBinding(current, previousBinding) {
		return openClawMCPInstallPlan{}, false, errors.New("openclaw-managed mcp.servers.witself differs from both the prior and requested bindings; refusing to replace it; " + openClawChangedServerAdvice)
	}
	touched, err := unregisterOpenClawMCPWithSnapshot(runtimeCLI, &previousBinding, &currentSnapshot)
	if err != nil {
		return openClawMCPInstallPlan{}, touched, err
	}
	_, exists, expected, err := inspectOpenClawMCPState(runtimeCLI, desired.MCPEnvironment)
	if err != nil {
		return openClawMCPInstallPlan{}, touched, err
	}
	if exists {
		return openClawMCPInstallPlan{}, touched, &providerMutationUncertainError{err: errors.New("OpenClaw MCP binding reappeared after removal; refusing unsafe recovery")}
	}
	plan.expected = expected
	return plan, touched, nil
}

func registerOpenClawMCP(runtimeCLI string, serveArgs []string) error {
	desired, err := openClawMCPBindingFromServeArgs(serveArgs)
	if err != nil {
		return err
	}
	return registerOpenClawMCPBinding(runtimeCLI, desired)
}

func registerOpenClawMCPBinding(runtimeCLI string, desired openClawMCPBinding) error {
	current, exists, snapshot, err := inspectOpenClawMCPState(runtimeCLI, desired.Env, desired)
	if err != nil {
		return err
	}
	if exists {
		if equalOpenClawMCPBinding(current, desired) {
			return nil
		}
		return errors.New("openclaw-managed mcp.servers.witself has a foreign registration; refusing to replace it")
	}
	_, err = registerOpenClawMCPBindingWithPlan(runtimeCLI, openClawMCPInstallPlan{
		desired: desired, expected: snapshot, registerRequired: true,
	})
	return err
}

func registerOpenClawMCPBindingWithPlan(runtimeCLI string, plan openClawMCPInstallPlan) (bool, error) {
	desired := plan.desired
	if err := validateOpenClawBindingEnvironment(desired.Env, true); err != nil {
		return false, err
	}
	if desired.ConnectTimeout <= 0 {
		return false, errors.New("openclaw MCP connect timeout must be positive")
	}
	current, exists, before, err := inspectOpenClawMCPState(runtimeCLI, desired.Env, desired)
	if err != nil {
		return false, err
	}
	if !equalOpenClawMCPConfigSnapshot(plan.expected, before) {
		return false, &providerPreflightChangedError{err: errors.New("OpenClaw MCP registry changed after preflight; refusing to claim, replace, or remove it")}
	}
	if !plan.registerRequired {
		if !exists || !equalOpenClawMCPBinding(current, desired) {
			return false, &providerPreflightChangedError{err: errors.New("OpenClaw MCP binding changed after preflight; refusing to claim, replace, or remove it")}
		}
		return false, nil
	}
	if exists {
		return false, &providerPreflightChangedError{err: errors.New("OpenClaw MCP binding appeared after preflight; refusing to claim, replace, or remove it")}
	}
	args := []string{
		"mcp", "add", "witself", "--command", desired.Command, "--no-probe",
		"--connect-timeout", strconv.Itoa(desired.ConnectTimeout),
	}
	keys := make([]string, 0, len(desired.Env))
	for key := range desired.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--env", key+"="+desired.Env[key])
	}
	for _, value := range desired.Args {
		args = append(args, "--arg", value)
	}
	ctx, cancel := context.WithTimeout(context.Background(), openClawCLIMutationTimeout)
	defer cancel()
	output, err := runOpenClawMutationCommand(ctx, runtimeCLI, desired.Env, args...)
	if err != nil {
		if ctx.Err() != nil {
			return false, &providerMutationUncertainError{err: fmt.Errorf("add OpenClaw MCP server timed out after %s: %w", openClawCLIMutationTimeout, ctx.Err())}
		}
		if _, _, after, inspectErr := inspectOpenClawMCPState(runtimeCLI, desired.Env); inspectErr == nil && equalOpenClawMCPConfigSnapshot(before, after) {
			return false, fmt.Errorf("add OpenClaw MCP server: %w: %s", err, strings.TrimSpace(string(output)))
		}
		return false, &providerMutationUncertainError{err: fmt.Errorf("add OpenClaw MCP server failed and its post-state could not be proven: %w: %s; run `witself uninstall openclaw` to remove what Witself wrote", err, strings.TrimSpace(string(output)))}
	}
	if after, err := verifyOpenClawMCPAdd(runtimeCLI, desired, before); err != nil {
		reason := strings.TrimSuffix(err.Error(), "; "+openClawChangedServerAdvice)
		if takeBackErr := takeBackOpenClawMCPAdd(runtimeCLI, desired, after); takeBackErr != nil {
			return true, &providerMutationUncertainError{err: fmt.Errorf("%s; Witself could not take its new server back: %w%s", reason, takeBackErr,
				openClawAdviceAfter(takeBackErr, "run `witself uninstall openclaw`; if that refuses, run "+openClawRemovalCommands+" and then `witself uninstall openclaw`"))}
		}
		return false, fmt.Errorf("%s; Witself took its new server back; try again, and update Witself if that fails too", reason)
	}
	return true, nil
}

// verifyOpenClawMCPAdd checks what a successful `openclaw mcp add` left behind.
func verifyOpenClawMCPAdd(runtimeCLI string, desired openClawMCPBinding, before openClawMCPConfigSnapshot) (openClawMCPConfigSnapshot, error) {
	current, exists, after, err := inspectOpenClawMCPState(runtimeCLI, desired.Env, desired)
	if err != nil {
		return after, fmt.Errorf("verify OpenClaw MCP registration: %w", err)
	}
	if !exists || !equalOpenClawMCPBinding(current, desired) {
		return after, errors.New("openclaw did not retain the exact Witself stdio MCP registration after a successful add")
	}
	return after, verifyOpenClawNonTargetPreservation(before, after)
}

// takeBackOpenClawMCPAdd removes the server that a successful `openclaw mcp add`
// has just written. The name was free before that command, so a listed server
// that starts exactly Witself's command is Witself's own write, even in a form
// that this version cannot read. Any other server is left alone, and so is one
// that changed since verified, the state that the failed check saw.
func takeBackOpenClawMCPAdd(runtimeCLI string, desired openClawMCPBinding, verified openClawMCPConfigSnapshot) error {
	definition, before, err := listOpenClawMCPServers(runtimeCLI, desired.Env)
	if err != nil {
		return err
	}
	if verified.targetExists && verified.target != before.target {
		return errors.New("the stored server changed meanwhile")
	}
	if !openClawMCPDefinitionShows(definition, desired) {
		return errors.New("the stored server is not the one that Witself added")
	}
	if err := removeOpenClawMCP(runtimeCLI, desired.Env, desired); err != nil {
		return fmt.Errorf("remove it: %w", err)
	}
	_, after, err := listOpenClawMCPServers(runtimeCLI, desired.Env)
	if err != nil {
		return err
	}
	if after.targetExists {
		return errors.New("OpenClaw still lists it after a successful removal")
	}
	return verifyOpenClawNonTargetPreservation(before, after)
}

func unregisterOpenClawMCP(runtimeCLI string, expected *openClawMCPBinding) error {
	_, err := unregisterOpenClawMCPWithMutation(runtimeCLI, expected)
	return err
}

func unregisterOpenClawMCPWithMutation(runtimeCLI string, expected *openClawMCPBinding) (bool, error) {
	return unregisterOpenClawMCPWithSnapshot(runtimeCLI, expected, nil)
}

func unregisterOpenClawMCPWithSnapshot(runtimeCLI string, expected *openClawMCPBinding, expectedSnapshot *openClawMCPConfigSnapshot) (bool, error) {
	if expected == nil {
		return unregisterOpenClawMCPForms(runtimeCLI, nil, nil, expectedSnapshot)
	}
	return unregisterOpenClawMCPForms(runtimeCLI, expected.Env, []openClawMCPBinding{*expected}, expectedSnapshot)
}

// unregisterOpenClawMCPForms removes the entry if it is exactly one of forms.
func unregisterOpenClawMCPForms(runtimeCLI string, environment map[string]string, forms []openClawMCPBinding, expectedSnapshot *openClawMCPConfigSnapshot) (bool, error) {
	current, exists, before, err := inspectOpenClawMCPState(runtimeCLI, environment, forms...)
	if err != nil {
		return false, err
	}
	if expectedSnapshot != nil && !equalOpenClawMCPConfigSnapshot(*expectedSnapshot, before) {
		return false, &providerPreflightChangedError{err: errors.New("OpenClaw MCP registry changed after preflight; refusing to remove it")}
	}
	if !exists {
		return false, nil
	}
	if !containsOpenClawMCPBinding(forms, current) {
		return false, errors.New("openclaw-managed mcp.servers.witself does not match the installed binding; refusing to remove it; " + openClawChangedServerAdvice)
	}
	if err := removeOpenClawMCP(runtimeCLI, environment, current); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, &providerMutationUncertainError{err: fmt.Errorf("remove OpenClaw MCP server timed out after %s: %w", openClawCLIMutationTimeout, err)}
		}
		afterBinding, afterExists, after, inspectErr := inspectOpenClawMCPState(runtimeCLI, environment, forms...)
		if inspectErr == nil && afterExists && equalOpenClawMCPBinding(afterBinding, current) &&
			equalOpenClawMCPConfigSnapshot(before, after) {
			return false, fmt.Errorf("remove OpenClaw MCP server: %w", err)
		}
		return false, &providerMutationUncertainError{err: fmt.Errorf("remove OpenClaw MCP server failed and its post-state could not be proven: %w%s", err,
			openClawAdviceAfter(err, "run `witself uninstall openclaw` to go on"))}
	}
	if _, exists, after, err := inspectOpenClawMCPState(runtimeCLI, environment); err != nil {
		return true, &providerMutationUncertainError{err: fmt.Errorf("verify OpenClaw MCP removal: %w", err)}
	} else if exists {
		return true, &providerMutationUncertainError{err: errors.New("openclaw retained or replaced the Witself MCP registration after a successful removal")}
	} else if err := verifyOpenClawNonTargetPreservation(before, after); err != nil {
		return true, &providerMutationUncertainError{err: err}
	}
	return true, nil
}

// removeOpenClawMCP removes the entry, which is stored. OpenClaw refuses a write
// that shrinks a config of 512 bytes or more by over half, and removing the
// entry does that when the config holds little else. The entry then first loses
// its environment and its arguments, beginning with the larger of the two, while
// the config still holds the most beside it. If OpenClaw refuses even that, less
// of the same part goes first. Between the writes the entry is one of
// openClawMCPRemainders.
func removeOpenClawMCP(runtimeCLI string, environment map[string]string, stored openClawMCPBinding) error {
	mutate := func(args ...string) (refused bool, err error) {
		ctx, cancel := context.WithTimeout(context.Background(), openClawCLIMutationTimeout)
		defer cancel()
		output, err := runOpenClawMutationCommand(ctx, runtimeCLI, environment, args...)
		if err == nil {
			return false, nil
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return openClawRefusesShrinking(string(output)), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	// Each write takes seconds. What the next one removes must still have Witself's
	// command, arguments and environment, as far as the list shows them. Another
	// change made in these seconds is not noticed.
	verify := func() error {
		definition, _, err := listOpenClawMCPServers(runtimeCLI, environment)
		if err == nil && !openClawMCPDefinitionShows(definition, stored) {
			err = errors.New("the stored server changed during its removal")
		}
		return err
	}
	refused, err := mutate("mcp", "unset", "witself")
	for refused && len(stored.Args)+len(stored.Env) != 0 {
		if err := verify(); err != nil {
			return err
		}
		larger := openClawMCPSmallerArguments
		if openClawConfigBytes(stored.Env) > openClawConfigBytes(stored.Args) {
			larger = openClawMCPSmallerEnvironment
		}
		for index, step := range larger(stored) {
			if index > 0 {
				if err := verify(); err != nil {
					return err
				}
			}
			if refused, err = mutate(step.command...); err == nil {
				stored = step.left
			}
			if !refused {
				break
			}
		}
		if refused {
			break
		}
		if err != nil {
			return err
		}
		if err := verify(); err != nil {
			return err
		}
		refused, err = mutate("mcp", "unset", "witself")
	}
	if refused {
		return &openClawEditorError{err: err}
	}
	return err
}

// openClawRefusesShrinking recognizes OpenClaw's refusal of a write that removes
// too much. A running gateway writes the config itself, and the command then
// prints only this part of the gateway's answer.
func openClawRefusesShrinking(output string) bool {
	return strings.Contains(output, "(size-drop:") || strings.Contains(output, "OpenClaw blocked this config update")
}

// openClawConfigBytes is the size of a part of the entry in OpenClaw's config.
func openClawConfigBytes(part any) int {
	raw, _ := json.MarshalIndent(part, "        ", "  ")
	return len(raw)
}

// openClawMCPRemoval is one write that makes the entry smaller.
type openClawMCPRemoval struct {
	left    openClawMCPBinding
	command []string
}

// openClawMCPSmallerEnvironment returns the writes that take the environment
// from entry: all of it, or only its longest value.
func openClawMCPSmallerEnvironment(entry openClawMCPBinding) []openClawMCPRemoval {
	if len(entry.Env) == 0 {
		return nil
	}
	without := entry
	without.Env = nil
	removals := []openClawMCPRemoval{{without, []string{"config", "unset", "mcp.servers.witself.env"}}}
	if len(entry.Env) > 1 {
		longest := ""
		for key, value := range entry.Env {
			if size, most := len(key)+len(value), len(longest)+len(entry.Env[longest]); size > most || size == most && key < longest {
				longest = key
			}
		}
		without.Env = cloneOpenClawEnvironment(entry.Env)
		delete(without.Env, longest)
		removals = append(removals, openClawMCPRemoval{without, []string{"config", "unset", "mcp.servers.witself.env." + longest}})
	}
	return removals
}

// openClawMCPSmallerArguments returns the writes that take the arguments from
// entry: all of them, or only the second half. The list itself stays, because an
// entry without one is not of Witself's form.
func openClawMCPSmallerArguments(entry openClawMCPBinding) []openClawMCPRemoval {
	var removals []openClawMCPRemoval
	for _, count := range slices.Compact([]int{0, len(entry.Args) / 2}) {
		if count < len(entry.Args) {
			less := entry
			less.Args = append([]string{}, entry.Args[:count]...)
			raw, _ := json.Marshal(less.Args)
			removals = append(removals, openClawMCPRemoval{less, []string{"config", "set", "mcp.servers.witself.args", string(raw), "--strict-json"}})
		}
	}
	return removals
}

// openClawMCPRemainders returns what an interrupted removeOpenClawMCP can leave
// of complete. Only the recovery of an interrupted transaction accepts them.
func openClawMCPRemainders(complete openClawMCPBinding) []openClawMCPBinding {
	remainders := []openClawMCPBinding{complete}
	for index := 0; index < len(remainders); index++ {
		for _, removal := range append(openClawMCPSmallerEnvironment(remainders[index]), openClawMCPSmallerArguments(remainders[index])...) {
			if !containsOpenClawMCPBinding(remainders, removal.left) {
				remainders = append(remainders, removal.left)
			}
		}
	}
	return remainders[1:]
}

func runOpenClawMutationCommand(
	ctx context.Context,
	runtimeCLI string,
	environment map[string]string,
	args ...string,
) ([]byte, error) {
	cmd := openClawCommandContext(ctx, runtimeCLI, environment, args...)
	cleanup, err := isolateProviderCLIWorkingDirectory(cmd, "OpenClaw")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	output := &antigravityValidationOutput{limit: genericProviderCLIOutputLimit}
	cmd.Stdout = output
	cmd.Stderr = output
	err = cmd.Run()
	return []byte(output.String()), err
}
