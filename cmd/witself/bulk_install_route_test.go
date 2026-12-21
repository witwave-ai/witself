package main

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func bulkRouteCatalog(t *testing.T) {
	t.Helper()
	restoreIntegrationCatalogHooks(t)
	t.Setenv("WITSELF_ACCOUNT", "")
	probeRuntimeForIntegrationCatalog = func(runtime string) integrationDetection {
		switch runtime {
		case transcriptcapture.RuntimeClaudeCode, transcriptcapture.RuntimeCodex, transcriptcapture.RuntimeCursor:
			return integrationDetection{State: integrationDetectionAvailable}
		}
		return integrationDetection{State: integrationDetectionNotFound}
	}
}

func bulkRouteResults(t *testing.T, args []string, wantCode int) bulkIntegrationReport {
	t.Helper()
	out, _, code := captureIntegrationsCLI(t, func() int {
		return installCmd(append(args, "--json"))
	})
	if code != wantCode {
		t.Fatalf("bulk install exit %d, want %d", code, wantCode)
	}
	var report bulkIntegrationReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("bulk install did not return a single JSON report: %v", err)
	}
	if report.Operation != "install" {
		t.Fatal("missing install operation")
	}
	return report
}

func TestBulkInstallRouteRefusals(t *testing.T) {
	bulkRouteCatalog(t)
	cfg := setupRouteRuntime(t)
	p := newGuardPair(t, cfg)
	if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.routed.credential)
	for _, runtime := range []string{transcriptcapture.RuntimeClaudeCode, transcriptcapture.RuntimeCodex, transcriptcapture.RuntimeCursor} {
		record := cfg
		record.Runtime = runtime
		if runtime != transcriptcapture.RuntimeClaudeCode {
			server := p.routed
			if runtime == transcriptcapture.RuntimeCursor {
				server = p.hosted
			}
			record.Endpoint = server.url
			record.TokenFile = filepath.Join(t.TempDir(), "external")
			if err := os.WriteFile(record.TokenFile, []byte(server.credential), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := transcriptcapture.SaveConfig(record); err != nil {
			t.Fatal(err)
		}
	}
	for _, selector := range []string{"claude,codex,cursor", "all"} {
		for _, dryRun := range []bool{false, true} {
			calls := 0
			installOneIntegration = func(args []string) int {
				calls++
				if args[0] != transcriptcapture.RuntimeCursor {
					t.Fatal("attempted an install after refusing its connection")
				}
				// A later runtime failure must not downgrade a usage refusal.
				return 1
			}
			args := []string{selector, "--endpoint", p.hosted.url}
			expect := "failed"
			if dryRun {
				args = append(args, "--dry-run")
				expect = "would refuse"
			}
			unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
			report := bulkRouteResults(t, args, 2)
			unchanged()
			p.require(t, 0, 0, 0)
			if report.DryRun != dryRun || (dryRun && (calls != 0 || report.Summary.Failed != 2 || report.Summary.Succeeded != 1)) ||
				(!dryRun && (calls != 1 || report.Summary.Failed != 3)) {
				t.Fatalf("%s dry-run=%v, installs=%d, summary=%+v", selector, dryRun, calls, report.Summary)
			}
			seen := map[string]bulkIntegrationResult{}
			for _, row := range report.Results {
				seen[row.Runtime] = row
			}
			if selector != "all" && (len(report.Results) != 3 || report.Results[0].Runtime != cfg.Runtime || report.Results[2].Runtime != transcriptcapture.RuntimeCursor) {
				t.Fatal("explicit targets missing or reordered")
			}
			if row := seen[cfg.Runtime]; row.Result != expect || !strings.Contains(row.Detail, "local connection route") {
				t.Fatal("missing routed-account refusal and reason")
			}
			if row := seen[transcriptcapture.RuntimeCodex]; row.Result != expect || !strings.Contains(row.Detail, "--token-file") {
				t.Fatal("missing saved-pair refusal and reason")
			}
		}
	}
}

func TestBulkInstallTokenScope(t *testing.T) {
	bulkRouteCatalog(t)
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	p := newGuardPair(t, cfg)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: p.routed.route()}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.routed.credential)
	file := filepath.Join(f.root, "external")
	if err := os.WriteFile(file, []byte(p.routed.credential), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := captureIntegrationsCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--agent", cfg.Agent})
	}); code != 0 {
		t.Fatalf("initial install exit %d", code)
	}
	stale := transcriptcapture.Config{
		Runtime: transcriptcapture.RuntimeClaudeCode, CaptureMode: cfg.CaptureMode, HookMode: cfg.HookMode,
		Account: cfg.Account, AccountID: cfg.AccountID, Realm: cfg.Realm, Agent: cfg.Agent,
		AgentID: cfg.AgentID, AgentName: cfg.AgentName, Location: cfg.Location, Endpoint: p.hosted.url,
	}
	if err := transcriptcapture.SaveConfig(stale); err != nil {
		t.Fatal(err)
	}
	foreignPath, err := transcriptcapture.ConfigPath(stale.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(foreignPath)
	if err != nil {
		t.Fatal(err)
	}
	requests := int32(1)
	for _, selector := range []string{"all", "claude,codex,cursor"} {
		args := []string{selector, "--user-hooks", "--token-file", file}
		unchanged := assertHomeUnchanged(t, f.witselfHome)
		report := bulkRouteResults(t, args, 2)
		unchanged()
		p.require(t, 0, requests, 0)
		if report.Summary.Failed != 3 {
			t.Fatal("missing endpoint must refuse every selected runtime")
		}
		for _, row := range report.Results {
			if row.Result == "failed" && !strings.Contains(row.Detail, "--token-file requires --endpoint") {
				t.Fatal("missing explicit endpoint requirement")
			}
		}
		// First use the installed route, then the endpoint persisted with the pair.
		args = append(args, "--endpoint", p.routed.url+"/")
		for _, dryRun := range []bool{true, false} {
			run := args
			if dryRun {
				run = append(run, "--dry-run")
			}
			unchanged = assertHomeUnchanged(t, f.witselfHome)
			report = bulkRouteResults(t, run, 0)
			if dryRun {
				unchanged()
			} else {
				requests++
			}
			p.require(t, 0, requests, 0)
			if report.Summary.Succeeded != 1 || report.Summary.Failed != 0 {
				t.Fatalf("wrong endpoint scope: %+v", report.Summary)
			}
			for _, row := range report.Results {
				if row.Runtime == stale.Runtime || row.Runtime == transcriptcapture.RuntimeCursor {
					if row.Result != "skipped" || !strings.Contains(row.Detail, "not installed for this endpoint") {
						t.Fatalf("token incorrectly targeted %s", row.Runtime)
					}
				}
			}
			if after, err := os.ReadFile(foreignPath); err != nil || string(before) != string(after) {
				t.Fatal("an unrelated installation changed")
			}
		}
		got, err := transcriptcapture.LoadConfig(cfg.Runtime)
		if err != nil || got.TokenFile != file || !sameEndpoint(got.Endpoint, p.routed.url) {
			t.Fatal("matching runtime did not receive the named file and endpoint")
		}
	}
	// Clearing a file must not rebind an unrelated installation either.
	for _, selector := range []string{"all", "claude,codex,cursor"} {
		unchanged := assertHomeUnchanged(t, f.witselfHome)
		bulkRouteResults(t, []string{selector, "--token-file=", "--endpoint="}, 2)
		unchanged()
		report := bulkRouteResults(t, []string{selector, "--user-hooks", "--token-file=", "--endpoint", p.routed.url}, 0)
		requests++
		p.require(t, 0, requests, 0)
		got, err := transcriptcapture.LoadConfig(cfg.Runtime)
		if err != nil || report.Summary.Succeeded != 1 || got.TokenFile != "" || got.Endpoint != "" {
			t.Fatal("clearing a saved pair did not restore just the matching route")
		}
		if after, err := os.ReadFile(foreignPath); err != nil || string(before) != string(after) {
			t.Fatal("clearing a file changed an unrelated installation")
		}
	}

}
