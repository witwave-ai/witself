//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
)

// The version probe changes both the binding and its credential. A check
// limited to the time spent reading the credential would miss this change.
func TestInstallExplicitEndpointWindow(t *testing.T) {
	f, p := routeInstallFixture(t)
	cfg := f.cfg
	release, err := acquireRuntimeIntegrationOperationLock(cfg.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	release()
	configPath := filepath.Join(f.witselfHome, "config.json")
	replacement := filepath.Join(f.root, "next.json")
	next, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, next, 0600); err != nil {
		t.Fatal(err)
	}
	path := writeGuardAgent(t, cfg, p.routed.credential)
	replacementFile := filepath.Join(f.root, "next-agent")
	if err := os.WriteFile(replacementFile, []byte(p.routed.credential), 0600); err != nil {
		t.Fatal(err)
	}
	// Expect precisely the provider's two changes and no install writes.
	defer assertHomeUnchanged(t, f.witselfHome)()
	before, err := json.Marshal(local.Config{Accounts: map[string]local.Account{cfg.Account: {ID: cfg.AccountID}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, before, 0600); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.hosted.credential)
	cli := filepath.Join(f.root, "probe.sh")
	script := fmt.Sprintf("#!/bin/bash\nunset ${!WITSELF_@}\numask 022\ncp '%s' '%s' && cp '%s' '%s'\n", replacement, configPath, replacementFile, path)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_CLI_PATH", cli)
	_, stderr, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--account", cfg.Account, "--agent", cfg.Agent, "--endpoint", p.hosted.url})
	})
	p.require(t, 0, 0, 1)
	if code != 1 || !strings.Contains(stderr, errConnectionChanged.Error()) {
		t.Fatalf("expected changed binding refusal, exit %d", code)
	}
}
