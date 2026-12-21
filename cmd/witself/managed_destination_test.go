package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/memorycurator"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func hostedInstallFixture(t *testing.T) (genericProviderTestFixture, *guardPair, string) {
	t.Helper()
	f, p := routeInstallFixture(t)
	if err := local.SetRoute(f.cfg.Account, nil); err != nil {
		t.Fatal(err)
	}
	return f, p, writeGuardAgent(t, f.cfg, p.hosted.credential)
}

func TestManagedInstallDestination(t *testing.T) {
	for _, tc := range []string{"cleared", "managed-file", "explicit", "new-route", "explicit-new-route", "new-install"} {
		t.Run(tc, func(t *testing.T) {
			f, p, file := hostedInstallFixture(t)
			cfg := f.cfg
			cfg.Endpoint = p.routed.url
			var hosted, routed, lookups int32 = 1, 0, 1
			if tc == "managed-file" {
				cfg.TokenFile = file
			}
			if tc == "new-route" || tc == "explicit-new-route" {
				cfg.Endpoint = p.hosted.url
				if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
					t.Fatal(err)
				}
				writeGuardAgent(t, cfg, p.routed.credential)
				hosted, routed, lookups = 0, 1, 0
			}
			if tc != "new-install" {
				saveInstallFixture(t, cfg)
			}
			args := []string{cfg.Runtime, "--user-hooks"}
			if tc == "explicit" || tc == "explicit-new-route" || tc == "new-install" {
				args = append(args, "--endpoint", cfg.Endpoint)
			}
			unchanged := assertHomeUnchanged(t, f.root)
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			unchanged()
			if code == 0 || !strings.Contains(stderr, "--endpoint=") || p.hosted.requests.Load() != 0 || p.routed.requests.Load() != 0 {
				t.Fatalf("expected refusal with --endpoint= before contact, exit %d, hosted/local requests %d/%d", code, p.hosted.requests.Load(), p.routed.requests.Load())
			}
			requireNamedReinstall(t, cfg, "--endpoint=")
			p.require(t, hosted, routed, 2*lookups)
		})
	}
}

func TestManagedInstalledConsumers(t *testing.T) {
	for _, source := range []string{"named", "file"} {
		t.Run(source, func(t *testing.T) {
			f, p, file := hostedInstallFixture(t)
			requireNamedReinstall(t, f.cfg, "--agent", f.cfg.Agent)
			cfg, err := transcriptcapture.LoadConfig(f.cfg.Runtime)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Endpoint = p.routed.url
			if source == "file" {
				cfg.TokenFile = file
			}
			if err := transcriptcapture.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
			p.require(t, 1, 0, 1)
			unchanged := assertHomeUnchanged(t, f.witselfHome)
			check := func(t *testing.T, err error) {
				t.Helper()
				unchanged()
				if err == nil || !strings.Contains(err.Error(), "--endpoint=") || p.routed.requests.Load() != 0 || p.hosted.requests.Load() != 1 {
					t.Errorf("expected reinstall advice before contact, hosted/local requests %d/%d", p.hosted.requests.Load(), p.routed.requests.Load())
				}
			}
			t.Run("verify", func(t *testing.T) {
				status := verifyInstalledIntegration(cfg.Runtime, integrationPlatformStatus{SupportedOnPlatform: true}, cfg)
				if status.State != integrationVerificationDrifted {
					t.Errorf("stale address reported %s", status.State)
				}
				check(t, errors.New(status.Message))
			})
			t.Run("hook", func(t *testing.T) {
				_, err := (&installedHydrationSource{cfg: cfg}).Self(t.Context(), client.SelfOptions{})
				check(t, err)
			})
			t.Run("capture", func(t *testing.T) {
				drain := captureDrain{cfg: cfg}
				err := drain.connect(t.Context())
				if err == nil {
					_, err = client.GetSelf(t.Context(), drain.conn.Endpoint, drain.conn.Token, client.SelfOptions{})
				}
				check(t, err)
			})
			t.Run("acceptance", func(t *testing.T) {
				_, _, err := acceptanceRuntimeConnection(t.Context(), cfg, acceptanceState{})
				check(t, err)
			})
			for _, profile := range []string{mcpProfileFull, mcpProfileReadOnly, mcpProfileCuratorPreview, mcpProfileCuratorApply} {
				t.Run(profile, func(t *testing.T) {
					for _, override := range []string{"", filepath.Join(f.root, "override")} {
						if override != "" {
							if err := os.WriteFile(override, []byte(rand.Text()), 0600); err != nil {
								t.Fatal(err)
							}
						}
						backend, err := newMCPServeBackend(cfg, profile, override)
						if err == nil {
							if isCuratorMCPProfile(profile) {
								_, err = backend.GetMemoryCurationPreflight(t.Context())
							} else {
								_, err = backend.Self(t.Context(), client.SelfOptions{})
							}
						}
						check(t, err)
					}
				})
			}
			requireNamedReinstall(t, cfg, "--endpoint=")
			if p.routed.requests.Load() != 0 || p.hosted.requests.Load() != 2 {
				t.Fatal("repair did not return to the hosted account")
			}
		})
	}
}

func TestManagedAutomaticCuratorDestination(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	cfg, provider := setupAutomaticCuratorCLI(t, "")
	p := newGuardPair(t, cfg)
	cfg.Endpoint, cfg.TokenFile = p.routed.url, ""
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.hosted.credential)
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	store, err := memorycurator.DefaultAutoStore(cfg.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(memorycurator.AutoSettings{
		AccountID: cfg.AccountID, RealmID: cfg.RealmID, AgentID: cfg.AgentID,
		Provider: memorycurator.ProviderClaudeCode, ProviderPath: provider, ApplyPolicy: memorycurator.ApplyPolicyPreview,
		AllowTranscriptContent: true, Debounce: time.Second, MaxRuns: 1,
	}); err != nil {
		t.Fatal(err)
	}
	home, err := local.Home()
	if err != nil {
		t.Fatal(err)
	}
	defer assertHomeUnchanged(t, home)()
	_, stderr, code := runMemoryCuratorAutoCLI(t, []string{"wake", "--runtime", cfg.Runtime, "--json"})
	p.require(t, 0, 0, 1)
	if code == 0 || !strings.Contains(stderr, "--endpoint=") {
		t.Error("missing reinstall advice at automatic wake")
	}
}

func TestHostedFileDropsAddress(t *testing.T) {
	f, p, file := hostedInstallFixture(t)
	cfg := f.cfg
	cfg.Endpoint = p.routed.url
	saveInstallFixture(t, cfg)
	unchanged := assertHomeUnchanged(t, f.root)
	_, stderr, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--endpoint", p.routed.url, "--token-file", file})
	})
	unchanged()
	p.require(t, 0, 0, 0)
	flags := "--account " + cfg.Account + " --endpoint="
	if code == 0 || strings.Contains(stderr, "keep") || !strings.Contains(stderr, flags) || !strings.Contains(stderr, "omit --token-file") {
		t.Fatal("hosted recovery must remove both overrides")
	}
	requireNamedReinstall(t, cfg, strings.Fields(flags)...)
	p.require(t, 1, 0, 1)
}

func TestRebindEmptyEndpointInfersAgent(t *testing.T) {
	f, p := routeInstallFixture(t)
	old := f.cfg
	old.Account, old.AccountID, old.Agent, old.AgentName = "former", "acc_former", "old-agent", "old-agent"
	old.Endpoint = p.hosted.url
	saveInstallFixture(t, old)
	requireNamedReinstall(t, f.cfg, "--account", f.cfg.Account, "--endpoint=")
	p.require(t, 0, 1, 0)
}

func TestMCPManagedOverrideRepair(t *testing.T) {
	for _, profile := range []string{mcpProfileFull, mcpProfileReadOnly} {
		t.Run(profile, func(t *testing.T) {
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			file := writeGuardAgent(t, cfg, p.routed.credential)
			cfg.Endpoint, cfg.TokenFile = p.hosted.url, filepath.Join(f.root, "independent")
			if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0600); err != nil {
				t.Fatal(err)
			}
			saveInstallFixture(t, cfg)
			unchanged := assertHomeUnchanged(t, f.root)
			_, err := newMCPServeBackend(cfg, profile, file)
			unchanged()
			p.require(t, 0, 0, 0)
			if err == nil {
				t.Fatal("managed override accepted")
			}
			_, command, ok := strings.Cut(err.Error(), "witself install ")
			command, _, _ = strings.Cut(command, ".")
			if !ok || !strings.Contains(command, "--token-file=") || !strings.Contains(err.Error(), "restart") {
				t.Fatal("override refusal omitted reinstall and restart steps")
			}
			_, _, code := capturePlanCLI(t, func() int { return installCmd(strings.Fields(command)) })
			got, err := transcriptcapture.LoadConfig(cfg.Runtime)
			if code != 0 || err != nil || got.Endpoint != "" || got.TokenFile != "" || got.HookMode != cfg.HookMode {
				t.Fatalf("advised reinstall exit %d", code)
			}
			restarted, err := newMCPServeBackend(got, profile, "")
			if err == nil {
				_, err = restarted.Self(t.Context(), client.SelfOptions{})
			}
			if err != nil {
				t.Fatal("restart after clearing pair failed")
			}
			p.require(t, 0, 2, 0)
		})
	}
}

func TestManagedDirectoryRecovery(t *testing.T) {
	for _, command := range []string{"saved-file", "install", "reset", "independent"} {
		t.Run(command, func(t *testing.T) {
			f, p, file := hostedInstallFixture(t)
			cfg := f.cfg
			cfg.Endpoint = p.hosted.url
			saveInstallFixture(t, cfg)
			original := connectionLocate
			connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
				return "", "", errors.New("offline")
			})
			args := []string{"install", cfg.Runtime, "--user-hooks"}
			if command == "reset" {
				args = append(args, "--endpoint=")
			}
			if command == "saved-file" {
				args = []string{"self", "show", "--token-file", file}
			}
			unchanged := assertHomeUnchanged(t, f.root)
			_, stderr, code := capturePlanCLI(t, func() int { return run(args) })
			unchanged()
			p.require(t, 0, 0, 0)
			for _, want := range []string{"directory", "confirm where", "token", "again", "--endpoint URL --token-file FILE", "outside saved-account"} {
				if code == 0 || !strings.Contains(stderr, want) {
					t.Fatalf("missing directory recovery %q, exit %d", want, code)
				}
			}
			if command == "independent" {
				path := filepath.Join(f.root, "independent")
				if err := os.WriteFile(path, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--endpoint", p.hosted.url, "--token-file", path)
			} else {
				connectionLocate = original
			}
			_, _, code = capturePlanCLI(t, func() int { return run(args) })
			if code != 0 || p.hosted.requests.Load() != 1 || p.routed.requests.Load() != 0 {
				t.Fatalf("directory recovery exit %d", code)
			}
		})
	}
}

// A managed override refusal must point back to a usable binding even if
// the previous installation recorded an address from another server.
func TestManagedRouteFileRepair(t *testing.T) {
	f, p := routeInstallFixture(t)
	cfg := f.cfg
	cfg.Endpoint = p.hosted.url
	file := writeGuardAgent(t, cfg, p.routed.credential)
	saveInstallFixture(t, cfg)
	unchanged := assertHomeUnchanged(t, f.root)
	_, stderr, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--endpoint", cfg.Endpoint, "--token-file", file})
	})
	unchanged()
	p.require(t, 0, 0, 0)
	if code == 0 || !strings.Contains(stderr, "--endpoint=") || !strings.Contains(stderr, "omit --token-file") {
		t.Fatal("managed file advice would keep the conflicting address")
	}
	requireNamedReinstall(t, cfg, "--account", cfg.Account, "--endpoint=")
	p.require(t, 0, 1, 0)
}
