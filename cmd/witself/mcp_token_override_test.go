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

// Pin actual provider state, including the MCP registration inspected by serve.
func saveOverrideIntegration(t *testing.T, cfg transcriptcapture.Config) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "provider"))
	t.Setenv(fakeGenericRuntimeEnv, cfg.Runtime)
	t.Setenv(fakeGenericStateEnv, filepath.Join(root, "state"))
	t.Setenv(fakeGenericLogEnv, filepath.Join(root, "log"))
	cli := genericProviderFixtureExecutable(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := configureGenericProviderBinding(&cfg, cli, executable); err != nil {
		t.Fatal(err)
	}
	binding, err := genericMCPBindingFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := addGenericMCPUnchecked(cli, cfg, binding); err != nil {
		t.Fatal(err)
	}
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

// Give stdio an immediate EOF. Curator startup still performs its real HTTP
// preflight, so both the credential and its destination are observable.
func serveWithCuratorFile(t *testing.T, runtime, file string) (string, int) {
	t.Helper()
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = input
	defer func() {
		os.Stdin = old
		_ = input.Close()
	}()
	_, stderr, code := captureIntegrationsCLI(t, func() int {
		return mcpCmd([]string{"serve", "--runtime", runtime, "--profile", mcpProfileCuratorPreview, "--token-file", file})
	})
	return strings.TrimSpace(stderr), code
}

func TestMCPTokenOverrideRefusals(t *testing.T) {
	for _, reason := range []string{"endpoint", "saved-managed-file", "account-id", "forgotten", "managed-override"} {
		t.Run(reason, func(t *testing.T) {
			f := newCurationRouteFixture(t)
			f.setRoute(t, 1)
			cfg := f.cfg
			file := filepath.Join(t.TempDir(), "curator")
			managed, err := local.AgentTokenPath(cfg.Account, cfg.Realm, cfg.Agent)
			if err != nil {
				t.Fatal(err)
			}
			want := errInstalledEndpoint
			switch reason {
			case "endpoint":
				cfg.Endpoint = f.endpoints[0]
			case "saved-managed-file":
				cfg.Endpoint, cfg.TokenFile = f.endpoints[0], managed
				want = errors.New("token file for --account " + cfg.Account + ": " + errInstalledEndpoint.Error())
			case "account-id":
				cfg.AccountID = "acc_before"
			case "forgotten":
				cfg.Endpoint = f.endpoints[0]
				if err := local.Delete(cfg.Account); err != nil {
					t.Fatal(err)
				}
				_, _, want = local.ResolveAccount(cfg.Account)
			case "managed-override":
				if err := os.Symlink(managed, file); err != nil {
					t.Fatal(err)
				}
				want = errors.New("this token file belongs to a saved account. Use --token-file FILE with a separate curator token in a file outside the saved-account folders. " +
					"For example, run witself token create --account ACCOUNT --agent AGENT_ID --profile curator-preview --name curator --ttl 30m --out FILE")
			}
			if reason != "managed-override" {
				if err := os.WriteFile(file, []byte(rand.Text()), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			saveOverrideIntegration(t, cfg)
			home, err := local.Home()
			if err != nil {
				t.Fatal(err)
			}
			defer assertHomeUnchanged(t, home)()
			stderr, code := serveWithCuratorFile(t, cfg.Runtime, file)
			if code != 1 || want == nil || stderr != "witself mcp: "+want.Error() {
				t.Error("expected the original binding or token-file refusal before preflight")
			}
			f.requireRequests(t, reason, 0, 0, 0)
		})
	}
}

func TestMCPRoutedCuratorOverride(t *testing.T) {
	cfg := offlineReadMCPConfig(t)
	saveOverrideIntegration(t, cfg)
	credential := rand.Text()
	file := filepath.Join(t.TempDir(), "curator")
	if err := os.WriteFile(file, []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}
	var routed, foreign atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		foreign.Add(1)
	}))
	defer other.Close()
	route := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routed.Add(1)
		if r.URL.Path != "/v1/memory-curation-preflight" || r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("expected the separate curator credential on the route preflight")
		}
		_ = json.NewEncoder(w).Encode(client.MemoryCurationPreflight{
			Principal: client.MemoryCurationPreflightPrincipal{
				AccountID: cfg.AccountID, RealmID: cfg.RealmID, AgentID: cfg.AgentID, AgentName: cfg.AgentName,
			},
			Credential: client.MemoryCurationPreflightCredential{AccessProfile: mcpProfileCuratorPreview},
		})
	}))
	defer route.Close()
	offlineReadMCPIsolation(t, route.URL, other.URL)
	if err := local.SetRoute(cfg.Account, &local.Route{Kind: "local", Endpoint: route.URL}); err != nil {
		t.Fatal(err)
	}
	if _, code := serveWithCuratorFile(t, cfg.Runtime, file); code != 0 || routed.Load() != 1 || foreign.Load() != 0 {
		t.Fatalf("curator startup exit %d, route requests %d, other requests %d", code, routed.Load(), foreign.Load())
	}

	backend, err := newMCPServeBackend(cfg, mcpProfileCuratorPreview, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.SetRoute(cfg.Account, &local.Route{Kind: "local", Endpoint: other.URL}); err != nil {
		t.Fatal(err)
	}
	home, err := local.Home()
	if err != nil {
		t.Fatal(err)
	}
	defer assertHomeUnchanged(t, home)()
	_, err = backend.GetMemoryCurationPreflight(t.Context())
	if !errors.Is(err, errMCPRouteChanged) || routed.Load() != 1 || foreign.Load() != 0 {
		t.Error("route change should stop the running curator before any further request")
	}
}

func TestMCPTokenOverrideFileReplaced(t *testing.T) {
	f := newCurationRouteFixture(t)
	f.setRoute(t, 1)
	file := filepath.Join(t.TempDir(), "curator")
	if err := os.WriteFile(file, []byte(rand.Text()), 0o600); err != nil {
		t.Fatal(err)
	}
	backend, err := newMCPServeBackend(f.cfg, mcpProfileCuratorPreview, file)
	if err != nil {
		t.Fatal(err)
	}
	managed, err := local.AgentTokenPath(f.cfg.Account, f.cfg.Realm, f.cfg.Agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(managed, file); err != nil {
		t.Fatal(err)
	}
	home, err := local.Home()
	if err != nil {
		t.Fatal(err)
	}
	defer assertHomeUnchanged(t, home)()
	if _, err := backend.GetMemoryCurationPreflight(t.Context()); !errors.Is(err, errSavedAccountTokenFile) {
		t.Error("running curator accepted a link to a managed credential")
	}
	f.requireRequests(t, "replaced credential", 0, 0, 0)
}
