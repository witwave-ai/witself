package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func installOpenClawVersionFixture(t *testing.T, version string) (portableProviderContract, transcriptcapture.Config) {
	t.Helper()
	fixture, _ := setupPortableOpenClaw(t, version)
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	cfg, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, cfg
}

// changeOpenClawServer edits Witself's entry as a user would in the config.
func changeOpenClawServer(t *testing.T, fixture portableProviderContract, change func(server map[string]any)) []byte {
	t.Helper()
	var servers map[string]any
	raw, err := json.Marshal(fixture.provider.readRawState(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &servers); err != nil {
		t.Fatal(err)
	}
	change(servers["witself"].(map[string]any))
	fixture.provider.writeRawState(t, servers)
	changed, err := os.ReadFile(fixture.provider.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

func TestOpenClawAcceptsOnlyTheRealEntryForms(t *testing.T) {
	const command = `"command":"/bin/sh","args":["mcp","serve"],"env":{}`
	for _, test := range []struct {
		name, version, entry string
		seconds              int
	}{
		{"until 2026.7", "2026.7.1-2", `{` + command + `,"connectTimeout":60}`, 60},
		{"since 2026.8", "2026.12.20", `{` + command + `,"connectionTimeoutMs":60000}`, 60},
		{"both names", "2026.7.1-2", `{` + command + `,"connectTimeout":60,"connectionTimeoutMs":60000}`, 0},
		{"no whole seconds", "2026.12.20", `{` + command + `,"connectionTimeoutMs":60001}`, 0},
		{"no time", "2026.12.20", `{` + command + `,"connectionTimeoutMs":0}`, 0},
		{"text", "2026.12.20", `{` + command + `,"connectionTimeoutMs":"60000"}`, 0},
		{"another timeout", "2026.12.20", `{` + command + `,"requestTimeoutMs":60000}`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, _ := setupPortableOpenClaw(t, test.version)
			entry := strings.ReplaceAll(test.entry, `"/bin/sh"`, mustJSON(t, fixture.witselfExecutable))
			fixture.provider.writeRawState(t, map[string]any{"witself": json.RawMessage(entry)})
			binding, exists, err := inspectOpenClawMCPWithEnvironment(fixture.provider.Path, nil)
			if test.seconds == 0 {
				if err == nil || !strings.Contains(err.Error(), "non-standard registration") {
					t.Fatalf("inspect = %#v, %t, %v", binding, exists, err)
				}
				return
			}
			if err != nil || !exists || binding.ConnectTimeout != test.seconds {
				t.Fatalf("inspect = %#v, %t, %v", binding, exists, err)
			}
		})
	}
}

// Newer OpenClaw versions hide every environment value. An entry with another
// value looks the same in the list, and is still refused.
func TestOpenClawHiddenValuesAreProvenNotAssumed(t *testing.T) {
	for _, rest := range []string{"153", "493", "1406"} {
		t.Run(rest, func(t *testing.T) { testOpenClawHiddenValuesAreProvenNotAssumed(t, rest) })
	}
}

func testOpenClawHiddenValuesAreProvenNotAssumed(t *testing.T, rest string) {
	t.Setenv(fakeProviderConfigBytesEnv, rest)
	fixture, _ := installOpenClawVersionFixture(t, "2026.12.20")
	if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
	before := changeOpenClawServer(t, fixture, func(server map[string]any) {
		server["env"].(map[string]any)["WITSELF_HOME"] = t.TempDir()
	})
	const advice = "run `openclaw mcp unset witself`"
	if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationDrifted || !strings.Contains(status.Message, advice) {
		t.Fatalf("verification of a changed entry = %#v", status)
	}
	message := ""
	for command, run := range map[string]func() int{
		"install":   func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)) },
		"uninstall": func() int { return uninstallCmd([]string{"openclaw"}) },
	} {
		code, output := captureCommandError(t, run)
		if code != 1 || !strings.Contains(output, advice) {
			t.Fatalf("%s code = %d: %s", command, code, output)
		}
		message = output
	}
	if after, err := os.ReadFile(fixture.provider.StatePath); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("changed entry was touched: %s, %v", after, err)
	}
	// The advice works.
	followOpenClawAdvice(t, fixture, message)
	if code := uninstallCmd([]string{"openclaw"}); code != 0 {
		t.Fatalf("uninstall code after the advice = %d", code)
	}
	// So does the advice for an entry without a record.
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
		t.Fatalf("install code = %d", code)
	}
	path, err := transcriptcapture.ConfigPath(transcriptcapture.RuntimeOpenClaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)) })
	if code != 1 || !strings.Contains(output, "without a Witself integration record") {
		t.Fatalf("install without a record code = %d: %s", code, output)
	}
	followOpenClawAdvice(t, fixture, output)
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
		t.Fatalf("install code after the advice = %d", code)
	}
}

func TestOpenClawConnectionSurvivesAnOpenClawUpdate(t *testing.T) {
	for _, version := range []string{"2026.9.5", "2026.12.20"} {
		t.Run(version, func(t *testing.T) {
			fixture, _ := installOpenClawVersionFixture(t, "2026.7.1-2")
			fixture.provider.useVersion(t, version)
			// The new version refuses its config until its own repair has run.
			const advice = "Run `openclaw doctor --fix` to repair, then retry."
			if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); !strings.Contains(status.Message, advice) {
				t.Fatalf("verification before the repair = %#v", status)
			}
			if code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)) }); code != 1 || !strings.Contains(output, advice) {
				t.Fatalf("reconnect before the repair code = %d: %s", code, output)
			}
			fixture.provider.runProvider(t, "doctor", "--fix")
			if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationHealthy {
				t.Fatalf("verification = %#v", status)
			}
			if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
				t.Fatalf("reconnect code = %d", code)
			}
			if code := uninstallCmd([]string{"openclaw"}); code != 0 {
				t.Fatalf("uninstall code = %d", code)
			}
		})
	}
}

// OpenClaw that was installed but never set up has a config of 153 to 493 bytes
// beside Witself's entry, and rejects removing that entry in one write. A
// running gateway makes it say so in other words.
func TestOpenClawEntryIsRemovedFromASmallConfig(t *testing.T) {
	for _, test := range []struct{ version, rest, gateway string }{
		{"2026.7.1-2", "153", ""}, {"2026.7.1-2", "493", ""},
		{"2026.9.5", "153", ""}, {"2026.9.5", "493", ""},
		{"2026.12.20", "153", ""}, {"2026.12.20", "493", ""},
		{"2026.12.20", "153", "running"}, {"2026.12.20", "493", "running"},
	} {
		t.Run(test.version+"/"+test.rest+test.gateway, func(t *testing.T) {
			fixture, _ := setupPortableOpenClaw(t, test.version)
			t.Setenv(fakeProviderConfigBytesEnv, test.rest)
			t.Setenv(fakeProviderGatewayEnv, test.gateway)
			if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
				t.Fatalf("install code = %d", code)
			}
			if code := installCmd(append(fixture.installArgs(transcriptcapture.RuntimeOpenClaw), "--location", "work")); code != 0 {
				t.Fatalf("reconnect code = %d", code)
			}
			if code := uninstallCmd([]string{"openclaw"}); code != 0 {
				t.Fatalf("uninstall code = %d", code)
			}
			if state := fixture.provider.readRawState(t); len(state) != 0 {
				t.Fatalf("servers after uninstall = %v", state)
			}
			assertIntegrationConfigAbsent(t, transcriptcapture.RuntimeOpenClaw)
		})
	}
}

func TestOpenClawMissingEntryIsPutBack(t *testing.T) {
	fixture, _ := installOpenClawVersionFixture(t, "2026.12.20")
	fixture.provider.runProvider(t, "mcp", "unset", "witself")
	if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationIncomplete || !strings.Contains(status.Message, "run `witself install openclaw` again") {
		t.Fatalf("verification = %#v", status)
	}
	if code := installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)); code != 0 {
		t.Fatalf("reconnect code = %d", code)
	}
	if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
}

// A failure after the entry was replaced puts the earlier entry back, also when
// OpenClaw hides the values that tell the two apart.
func TestOpenClawFailedReplacementRestoresTheEarlierEntry(t *testing.T) {
	fixture, cfg := installOpenClawVersionFixture(t, "2026.12.20")
	before, err := os.ReadFile(fixture.provider.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	nextWitselfExecutable(t, fixture)
	originalFinalize := finalizeRuntimeIntegrationConfig
	finalizeRuntimeIntegrationConfig = func(transcriptcapture.Config) error { return errors.New("simulated full disk") }
	t.Cleanup(func() { finalizeRuntimeIntegrationConfig = originalFinalize })
	if code, output := captureCommandError(t, func() int { return installCmd(fixture.installArgs(transcriptcapture.RuntimeOpenClaw)) }); code != 1 || strings.Contains(output, "warning") {
		t.Fatalf("replacement code = %d: %s", code, output)
	}
	if after, err := os.ReadFile(fixture.provider.StatePath); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("servers after a failed replacement = %s, %v", after, err)
	}
	loaded, err := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw)
	if err != nil || loaded.MCPCommand != cfg.MCPCommand {
		t.Fatalf("record after a failed replacement = %#v, %v", loaded, err)
	}
	if status := integrationVerification(t, transcriptcapture.RuntimeOpenClaw); status.State != integrationVerificationHealthy {
		t.Fatalf("verification = %#v", status)
	}
}
