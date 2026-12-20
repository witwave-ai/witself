package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func requireNamedReinstall(t *testing.T, cfg transcriptcapture.Config, flags ...string) {
	t.Helper()
	args := append([]string{cfg.Runtime, "--user-hooks"}, flags...)
	_, _, code := capturePlanCLI(t, func() int { return installCmd(args) })
	got, err := transcriptcapture.LoadConfig(cfg.Runtime)
	if code != 0 || err != nil || got.Account != cfg.Account || got.AccountID != cfg.AccountID ||
		got.Agent != cfg.Agent || got.Endpoint != "" || got.TokenFile != "" {
		t.Fatalf("advised reinstall did not restore the named connection, exit %d", code)
	}
}

func TestInstallSameAccountPairAdvice(t *testing.T) {
	for _, tc := range []string{"routed", "hosted", "route-only", "clear-with-conflict"} {
		t.Run(tc, func(t *testing.T) {
			bulkRouteCatalog(t)
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			issuer, old := p.routed, p.hosted
			if tc == "hosted" {
				if err := local.SetRoute(cfg.Account, nil); err != nil {
					t.Fatal(err)
				}
				issuer, old = p.hosted, p.routed
			}
			managed := writeGuardAgent(t, cfg, issuer.credential)
			cfg.Endpoint, cfg.TokenFile = old.url, filepath.Join(f.root, "independent")
			if err := os.WriteFile(cfg.TokenFile, []byte(old.credential), 0600); err != nil {
				t.Fatal(err)
			}
			saveInstallFixture(t, cfg)
			args := []string{cfg.Runtime, "--user-hooks", "--account", cfg.Account, "--endpoint", issuer.url}
			switch tc {
			case "route-only":
			case "clear-with-conflict":
				args[len(args)-1] = old.url
				args = append(args, "--token-file=")
			default:
				args = append(args, "--token-file", managed)
			}
			unchanged := assertHomeUnchanged(t, f.root)
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			unchanged()
			p.require(t, 0, 0, 0)
			want := "--account " + cfg.Account + " --token-file="
			if code != 2 || !strings.Contains(stderr, want) || strings.Contains(stderr, "omit --token-file") {
				t.Fatalf("missing instructions to clear the same account's pair, exit %d", code)
			}
			if tc == "routed" {
				for _, selector := range []string{"codex,cursor", "all"} {
					report := bulkRouteResults(t, []string{selector, "--token-file", managed, "--dry-run"}, 2)
					unchanged()
					p.require(t, 0, 0, 0)
					found := false
					for _, row := range report.Results {
						if row.Runtime == cfg.Runtime {
							found = row.Result == "would refuse" && strings.Contains(row.Detail, want)
						}
					}
					if !found {
						t.Fatal("bulk refusal omitted the installed runtime's clearing advice")
					}
				}
			}
			start := strings.Index(stderr, want)
			requireNamedReinstall(t, cfg, strings.Fields(stderr[start:start+len(want)])...)
			if tc == "hosted" {
				p.require(t, 1, 0, 1)
			} else {
				p.require(t, 0, 1, 0)
			}
		})
	}
}

func TestInstallOldAccountFileAdvice(t *testing.T) {
	for _, recovery := range []string{"create", "independent"} {
		t.Run(recovery, func(t *testing.T) {
			bulkRouteCatalog(t)
			f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
			t.Setenv("DSH_HOME", t.TempDir())
			cfg := f.cfg
			probeRuntimeForIntegrationCatalog = func(runtime string) integrationDetection {
				if runtime == cfg.Runtime {
					return integrationDetection{State: integrationDetectionAvailable}
				}
				return integrationDetection{State: integrationDetectionNotFound}
			}
			cfg.AccountID = connectionRouteID
			p := newGuardPair(t, cfg)
			operator, agent := rand.Text(), rand.Text()
			var calls atomic.Int32
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/"+cfg.AgentID+"/tokens" && r.Header.Get("Authorization") == "Bearer "+operator:
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]string{"agent_token": agent, "agent_name": cfg.Agent})
				case r.Method == http.MethodGet && r.URL.Path == "/v1/self" && r.Header.Get("Authorization") == "Bearer "+agent:
					_ = json.NewEncoder(w).Encode(client.SelfDigest{SchemaVersion: "witself.v0", Identity: client.SelfIdentity{
						AccountID: cfg.AccountID, RealmID: "realm_guard", RealmName: cfg.Realm, AgentID: cfg.AgentID, AgentName: cfg.Agent,
					}})
				default:
					t.Error("unexpected request or credential")
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer issuer.Close()
			if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: &local.Route{Kind: "local", Endpoint: issuer.URL}}, operator); err != nil {
				t.Fatal(err)
			}
			cfg.Endpoint = p.hosted.url
			cfg.TokenFile = filepath.Join(f.witselfHome, "tokens", "accounts", cfg.Account, "custom")
			if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0600); err != nil {
				t.Fatal(err)
			}
			saveInstallFixture(t, cfg)
			unchanged := assertHomeUnchanged(t, f.root)
			args := []string{cfg.Runtime, "--user-hooks"}
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			unchanged()
			p.require(t, 0, 0, 0)
			if code != 1 || calls.Load() != 0 || !strings.Contains(stderr, cfg.Agent) || !strings.Contains(stderr, "no longer used") ||
				!strings.Contains(stderr, "outside saved-account storage") || !strings.Contains(stderr, "--endpoint URL --token-file FILE") ||
				!strings.Contains(stderr, "witself token create --account "+cfg.Account+" --agent "+cfg.AgentID) {
				t.Fatalf("missing recovery for the old account file, exit %d", code)
			}
			for _, flags := range [][]string{{"--dry-run"}, nil} {
				report := bulkRouteResults(t, append([]string{"all", "--user-hooks"}, flags...), 1)
				unchanged()
				p.require(t, 0, 0, 0)
				if calls.Load() != 0 || report.Summary.Failed != 1 || !strings.Contains(report.Results[0].Detail, "witself token create") {
					t.Fatal("bulk install did not explain the missing file")
				}
			}
			if recovery == "create" {
				_, command, _ := strings.Cut(stderr, "witself ")
				command, _, _ = strings.Cut(command, ". ")
				_, _, code = capturePlanCLI(t, func() int { return run(strings.Fields(command)) })
				if code != 0 || calls.Load() != 2 {
					t.Fatal("printed command did not create the agent's file")
				}
				requireNamedReinstall(t, cfg, "--endpoint=")
				p.require(t, 0, 0, 0)
				if calls.Load() != 3 {
					t.Fatal("reinstall did not use the newly created file")
				}
				return
			}
			file := filepath.Join(f.root, "replacement")
			if err := os.WriteFile(file, []byte(p.routed.credential), 0600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--endpoint", p.routed.url, "--token-file", file)
			_, _, code = capturePlanCLI(t, func() int { return installCmd(args) })
			got, err := transcriptcapture.LoadConfig(cfg.Runtime)
			p.require(t, 0, 1, 0)
			if code != 0 || calls.Load() != 0 || err != nil || got.Endpoint != p.routed.url || got.TokenFile != file {
				t.Fatal("replacement pair was not installed")
			}
		})
	}
}

func TestUnreadablePairAdvice(t *testing.T) {
	for _, kind := range []string{"directory", "permission"} {
		t.Run(kind, func(t *testing.T) {
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			cfg.Endpoint, cfg.TokenFile = p.hosted.url, t.TempDir()
			if kind == "permission" {
				cfg.TokenFile = filepath.Join(cfg.TokenFile, "unreadable")
				if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0000); err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadFile(cfg.TokenFile); !errors.Is(err, os.ErrPermission) {
					t.Skip("process can read a mode-zero file")
				}
			}
			saveInstallFixture(t, cfg)
			unchanged := assertHomeUnchanged(t, f.root)
			for _, direct := range []bool{false, true} {
				args := []string{cfg.Runtime, "--user-hooks"}
				var override string
				if direct {
					override = cfg.TokenFile
					args = append(args, "--endpoint", cfg.Endpoint, "--token-file", override)
				}
				_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
				unchanged()
				p.require(t, 0, 0, 0)
				if code == 0 || strings.Contains(stderr, "--token-file=") == direct || (direct && !strings.Contains(stderr, cfg.TokenFile)) {
					t.Errorf("wrong install advice for direct=%v, exit %d", direct, code)
				}
				var err error
				if direct {
					_, err = connectInstalledAgent(t.Context(), cfg, nil, override)
				} else {
					_, err = (&installedHydrationSource{cfg: cfg}).Self(t.Context(), client.SelfOptions{})
				}
				unchanged()
				p.require(t, 0, 0, 0)
				if err == nil || strings.Contains(err.Error(), "--token-file=") == direct {
					t.Errorf("wrong connection advice for direct=%v", direct)
				}
			}
			requireNamedReinstall(t, cfg, "--token-file=")
			p.require(t, 0, 1, 0)
		})
	}
}
