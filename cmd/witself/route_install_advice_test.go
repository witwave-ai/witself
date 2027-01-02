package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestInstallOtherTokenOwner(t *testing.T) {
	f, p := routeInstallFixture(t)
	args := []string{f.cfg.Runtime, "--user-hooks", "--agent", f.cfg.Agent}
	_, _, code := capturePlanCLI(t, func() int { return installCmd(args) })
	cfg, err := transcriptcapture.LoadConfig(f.cfg.Runtime)
	if code != 0 || err != nil {
		t.Fatalf("initial install exit %d", code)
	}
	p.require(t, 0, 1, 0)

	owner := cfg
	owner.Account = "other"
	if err := local.Save(owner.Account, local.Account{ID: "acc_other"}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	cfg.Endpoint = p.routed.url
	cfg.TokenFile = writeGuardAgent(t, owner, p.hosted.credential)
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	check := func(where, message string) {
		t.Helper()
		p.require(t, 0, 1, 0)
		if !strings.Contains(message, "--token-file=") || !strings.Contains(message, "--account "+owner.Account) ||
			strings.Contains(message, "install it again") {
			t.Errorf("%s did not explain how to drop the pair and select its owner", where)
		}
	}
	unchanged := assertHomeUnchanged(t, f.root)
	_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
	unchanged()
	check("install", stderr)
	if code != 2 {
		t.Errorf("install exit %d, want 2", code)
	}
	_, err = (&installedHydrationSource{cfg: cfg}).Self(t.Context(), client.SelfOptions{})
	unchanged()
	if err == nil {
		t.Fatal("hook accepted another account's file")
	}
	check("hook", err.Error())
	status := verifyInstalledIntegration(cfg.Runtime, integrationPlatformStatus{SupportedOnPlatform: true}, cfg)
	unchanged()
	check("verify", status.Message)
	if status.State != integrationVerificationDrifted {
		t.Error("verification missed a saved file belonging to another account")
	}
}

func TestInstallHostedTokenAdvice(t *testing.T) {
	f, p := routeInstallFixture(t)
	cfg := f.cfg
	if err := local.SetRoute(cfg.Account, nil); err != nil {
		t.Fatal(err)
	}
	file := writeGuardAgent(t, cfg, p.hosted.credential)
	defer assertHomeUnchanged(t, f.root)()
	_, stderr, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--endpoint", p.hosted.url, "--token-file", file})
	})
	p.require(t, 0, 0, 0)
	if code != 2 || !strings.Contains(stderr, "omit --token-file") || strings.Contains(stderr, "route") ||
		!strings.Contains(stderr, "--account "+cfg.Account) || strings.Contains(stderr, "keep") || !strings.Contains(stderr, "--endpoint=") {
		t.Fatalf("hosted account did not get endpoint and file guidance, exit %d", code)
	}
}

func TestBulkTokenFileAdvice(t *testing.T) {
	bulkRouteCatalog(t)
	f, p := routeInstallFixture(t)
	file := filepath.Join(f.root, "external")
	if err := os.WriteFile(file, []byte(p.hosted.credential), 0o600); err != nil {
		t.Fatal(err)
	}
	unchanged := assertHomeUnchanged(t, f.root)
	for _, selector := range []string{"codex,cursor", "all"} {
		report := bulkRouteResults(t, []string{selector, "--token-file", file}, 2)
		unchanged()
		p.require(t, 0, 0, 0)
		if report.Summary.Failed < 2 {
			t.Fatal("missing per-runtime refusal")
		}
		for _, row := range report.Results {
			if row.Result == "failed" && (!strings.Contains(row.Detail, "witself install "+row.Runtime) ||
				!strings.Contains(row.Detail, "--endpoint") || !strings.Contains(row.Detail, "--token-file")) {
				t.Errorf("%s did not name the single-runtime command for %s", selector, row.Runtime)
			}
		}
	}
}

func TestBulkManagedFileAdvice(t *testing.T) {
	bulkRouteCatalog(t)
	f, p := routeInstallFixture(t)
	file := writeGuardAgent(t, f.cfg, p.routed.credential)
	unchanged := assertHomeUnchanged(t, f.root)
	for _, selector := range []string{"codex,cursor", "all"} {
		report := bulkRouteResults(t, []string{selector, "--token-file", file}, 2)
		unchanged()
		p.require(t, 0, 0, 0)
		if report.Summary.Failed == 0 {
			t.Fatal("missing managed-file refusal")
		}
		for _, row := range report.Results {
			if row.Result == "failed" && (!strings.Contains(row.Detail, "witself install "+row.Runtime) ||
				!strings.Contains(row.Detail, "--account "+f.cfg.Account) || !strings.Contains(row.Detail, "omit --token-file")) {
				t.Errorf("missing single-runtime recovery for %s", row.Runtime)
			}
		}
	}
}

func TestBulkClearSavedPair(t *testing.T) {
	// Windows refuses Cursor, so Claude Code is the second program there.
	second, secondCLIEnv, selectors := transcriptcapture.RuntimeCursor, "CURSOR_CLI_PATH", []string{"codex,cursor", "all"}
	if runtime.GOOS == "windows" {
		second, secondCLIEnv, selectors[0] = transcriptcapture.RuntimeClaudeCode, "CLAUDE_CLI_PATH", "codex,claude"
	}
	for _, selector := range selectors {
		t.Run(selector, func(t *testing.T) {
			bulkRouteCatalog(t)
			if runtime.GOOS == "windows" {
				integrationCatalogGOOS = runtime.GOOS // the catalog must agree with the real installs
			}
			probeRuntimeForIntegrationCatalog = func(runtime string) integrationDetection {
				if runtime == transcriptcapture.RuntimeCodex || runtime == second {
					return integrationDetection{State: integrationDetectionAvailable}
				}
				return integrationDetection{State: integrationDetectionNotFound}
			}
			f, routed := routeInstallFixture(t)
			t.Setenv(fakeGenericRuntimeEnv, "")
			other := f.cfg
			other.Runtime, other.Account, other.AccountID = second, "hosted", "acc_hosted"
			if !supportsTranscriptHooks(second) {
				other.HookMode = transcriptcapture.HookModeNone
			}
			hosted := newGuardPair(t, other)
			if err := local.Save(other.Account, local.Account{ID: other.AccountID}, rand.Text()); err != nil {
				t.Fatal(err)
			}
			writeGuardAgent(t, other, hosted.hosted.credential)

			// Each old pair points away from both accounts' current addresses.
			records := []transcriptcapture.Config{f.cfg, other}
			previous := []*guardServer{routed.hosted, hosted.routed}
			cliEnvs := []string{"CODEX_CLI_PATH", secondCLIEnv}
			for i, cfg := range records {
				cli := copyGenericProviderFixture(t, filepath.Join(f.root, cfg.Runtime))
				t.Setenv(cliEnvs[i], cli)
				if err := configureGenericProviderBinding(&cfg, cli, f.witself); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(cfg.RuntimeConfigRoot, 0o700); err != nil {
					t.Fatal(err)
				}
				cfg.Endpoint, cfg.TokenFile = previous[i].url, filepath.Join(f.root, cfg.Runtime+".file")
				if err := os.WriteFile(cfg.TokenFile, []byte(previous[i].credential), 0o600); err != nil {
					t.Fatal(err)
				}
				saveInstallFixture(t, cfg)
			}

			args := []string{selector, "--token-file="}
			if selector == "all" || supportsTranscriptHooks(second) {
				args = append(args, "--user-hooks")
			}
			unchanged := assertHomeUnchanged(t, f.witselfHome)
			preview := bulkRouteResults(t, append(args, "--dry-run"), 0)
			unchanged()
			routed.require(t, 0, 0, 0)
			hosted.require(t, 0, 0, 0)
			report := bulkRouteResults(t, args, 0)
			routed.require(t, 0, 1, 0)
			hosted.require(t, 1, 0, 1)
			if preview.Summary.Succeeded != 2 || report.Summary.Succeeded != 2 {
				t.Fatal("preview and apply must both clear two pairs")
			}
			for _, cfg := range records {
				got, err := transcriptcapture.LoadConfig(cfg.Runtime)
				if err != nil || got.Account != cfg.Account || got.AccountID != cfg.AccountID || got.Endpoint != "" || got.TokenFile != "" {
					t.Errorf("%s did not return to its saved account", cfg.Runtime)
				}
			}
		})
	}
}
