package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const routeRestartNote = "witself: restart running AI clients of this account\n"

type guardServer struct {
	url, credential string
	requests        atomic.Int32
}

type guardPair struct {
	hosted, routed *guardServer
	lookups        atomic.Int32
}

// Count every request, including unexpected paths and rejected credentials.
// Never record the authorization header in diagnostics.
func newGuardPair(t *testing.T, cfg transcriptcapture.Config) *guardPair {
	t.Helper()
	start := func() *guardServer {
		s := &guardServer{credential: rand.Text()}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.requests.Add(1)
			if r.URL.Path == "/v1/version" {
				if r.Header.Get("Authorization") != "" {
					t.Error("probe carried credentials")
				}
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0"}`))
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+s.credential {
				t.Error("server received a foreign credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path != "/v1/self" {
				t.Error("unexpected request path")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(client.SelfDigest{
				SchemaVersion: "witself.v0", Identity: client.SelfIdentity{
					AccountID: cfg.AccountID, RealmID: "realm_guard", RealmName: cfg.Realm, AgentID: cfg.AgentID, AgentName: cfg.Agent,
				},
			})
		}))
		t.Cleanup(server.Close)
		s.url = server.URL
		return s
	}
	p := &guardPair{hosted: start(), routed: start()}
	connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
		p.lookups.Add(1)
		return "hosted", p.hosted.url, nil
	})
	return p
}

func (p *guardPair) require(t *testing.T, hosted, routed, lookups int32) {
	t.Helper()
	if h, r, d := p.hosted.requests.Load(), p.routed.requests.Load(), p.lookups.Load(); h != hosted || r != routed || d != lookups {
		t.Fatalf("hosted/local/directory calls = %d/%d/%d, want %d/%d/%d", h, r, d, hosted, routed, lookups)
	}
}

func (s *guardServer) route() *local.Route {
	return &local.Route{Kind: "local", Endpoint: s.url}
}

func writeGuardAgent(t *testing.T, cfg transcriptcapture.Config, credential string) string {
	t.Helper()
	path, err := local.AgentTokenPath(cfg.Account, cfg.Realm, cfg.Agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(credential), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// breakGuardConfig makes the file with the local accounts unreadable.
func breakGuardConfig(t *testing.T) {
	t.Helper()
	path := filepath.Join(os.Getenv("WITSELF_HOME"), "config.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRouteGuardInstall(t *testing.T) {
	const dropped = "witself: this account has a local connection route; the endpoint saved by the earlier installation is not used\n"
	for _, tc := range []struct {
		name                 string
		savedFile, useHosted bool
	}{
		{"flag", false, false}, {"environment", false, false}, {"rebound", false, false},
		{"flag-pair", true, false}, {"environment-pair", true, true}, {"rebound-pair", true, true},
		{"new-route", false, false}, {"saved-file", true, true}, {"both-explicit", true, false},
		{"unchanged", true, true}, {"matching-route", false, false}, {"hosted", false, true},
		{"file-only", true, true}, {"file-only-managed", false, true}, {"endpoint-only", true, true},
		{"after-clear", false, true}, {"endpoint-beside-route", false, false},
		{"unreadable", true, true}, {"unreadable-file-only", true, true}, {"agent-only-default", true, true},
		{"empty-file", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
			t.Setenv("DSH_HOME", t.TempDir())
			t.Setenv("WITSELF_ACCOUNT", "")
			cfg := f.cfg
			cfg.AccountID = connectionRouteID
			p := newGuardPair(t, cfg)
			previous := cfg
			previous.Endpoint = p.hosted.url
			wantAccount := cfg.Account
			if tc.savedFile {
				previous.TokenFile = filepath.Join(f.root, "independent")
				if err := os.WriteFile(previous.TokenFile, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{cfg.Runtime, "--user-hooks"}
			route := p.routed.route()
			wantNote, wantEndpoint, wantFile := "", "", ""
			switch tc.name {
			case "flag", "flag-pair":
				previous.Account = "earlier"
				args = append(args, "--account", cfg.Account)
			case "environment":
				previous.Account = "earlier"
				t.Setenv("WITSELF_ACCOUNT", cfg.Account)
			case "environment-pair":
				previous.Account, wantAccount = "earlier", "earlier"
				t.Setenv("WITSELF_ACCOUNT", cfg.Account)
				wantEndpoint, wantFile = previous.Endpoint, previous.TokenFile
			case "rebound":
				previous.AccountID = "acc_earlier"
			case "rebound-pair":
				previous.AccountID = "acc_earlier"
				wantEndpoint, wantFile = previous.Endpoint, previous.TokenFile
			case "new-route":
				wantNote = dropped
			case "saved-file", "unchanged":
				if tc.name == "unchanged" {
					route = nil
				}
				wantEndpoint, wantFile = previous.Endpoint, previous.TokenFile
			case "both-explicit":
				previous.Account = "earlier"
				wantEndpoint, wantFile = p.routed.url, filepath.Join(f.root, "replacement")
				if err := os.WriteFile(wantFile, []byte(p.routed.credential), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--account", cfg.Account, "--endpoint", wantEndpoint, "--token-file", wantFile)
			case "file-only", "file-only-managed":
				route = nil
				wantEndpoint, wantFile = previous.Endpoint, filepath.Join(f.root, "replacement")
				if err := os.WriteFile(wantFile, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--token-file", wantFile)
			case "endpoint-beside-route":
				args = append(args, "--endpoint", p.routed.url+"/")
			case "after-clear":
				route = nil
				previous.Endpoint = p.routed.url
				args = append(args, "--endpoint=")
			case "endpoint-only":
				route = nil
				previous.Endpoint = p.routed.url
				wantEndpoint, wantFile = p.hosted.url, previous.TokenFile
				args = append(args, "--endpoint", wantEndpoint)
			case "matching-route":
				previous.Endpoint = p.routed.url
			case "hosted":
				route = nil
				wantEndpoint = p.hosted.url
			case "unreadable":
				wantEndpoint, wantFile = previous.Endpoint, previous.TokenFile
			case "unreadable-file-only":
				wantEndpoint, wantFile = previous.Endpoint, filepath.Join(f.root, "replacement")
				if err := os.WriteFile(wantFile, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--token-file", wantFile)
			case "empty-file":
				// Without the pair, its agent need not exist in the account.
				route = nil
				previous.Agent, previous.Endpoint = "agent-of-the-pair", p.routed.url
				args = append(args, "--token-file=")
			case "agent-only-default":
				// The environment names an account that has no local binding.
				previous.Account, wantAccount = "default", "default"
				t.Setenv("WITSELF_ACCOUNT", "elsewhere")
				wantEndpoint, wantFile = previous.Endpoint, previous.TokenFile
			}
			if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: route}, rand.Text()); err != nil {
				t.Fatal(err)
			}
			managed := p.routed
			if route == nil {
				managed = p.hosted
			}
			writeGuardAgent(t, cfg, managed.credential)
			switch tc.name {
			case "unreadable", "unreadable-file-only":
				breakGuardConfig(t)
			case "agent-only-default":
				if err := local.Delete(cfg.Account); err != nil {
					t.Fatal(err)
				}
			}
			if err := transcriptcapture.SaveConfig(previous); err != nil {
				t.Fatal(err)
			}
			binding, err := genericMCPBindingFromConfig(previous)
			if err != nil {
				t.Fatal(err)
			}
			if err := addGenericMCPUnchecked(f.cli, previous, binding); err != nil {
				t.Fatal(err)
			}
			if tc.name == "new-route" {
				defer assertHomeUnchanged(t, f.root)()
				_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
				p.require(t, 0, 0, 0)
				if code != 1 || !strings.Contains(stderr, "--endpoint=") {
					t.Fatal("a conflicting saved address must require an explicit reset")
				}
				return
			}
			if tc.name == "endpoint-only" || tc.name == "file-only-managed" {
				defer assertHomeUnchanged(t, f.witselfHome)()
				_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
				p.require(t, 0, 0, 0)
				need := "--token-file"
				if tc.name == "file-only-managed" {
					need = "--endpoint"
				}
				if code != 2 || !strings.Contains(stderr, need) {
					t.Fatalf("expected a refusal with recovery flags, exit %d", code)
				}
				return
			}
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			if tc.name == "after-clear" || tc.name == "empty-file" || tc.name == "hosted" {
				p.require(t, 1, 0, 1)
			} else if tc.useHosted {
				p.require(t, 1, 0, 0)
			} else {
				p.require(t, 0, 1, 0)
			}
			if code != 0 || strings.Count(stderr, dropped) != strings.Count(wantNote, dropped) {
				t.Fatalf("install exit %d or incorrect saved endpoint warning", code)
			}
			got, err := transcriptcapture.LoadConfig(cfg.Runtime)
			if err != nil || got.Account != wantAccount || got.AccountID != cfg.AccountID || got.Endpoint != wantEndpoint || got.TokenFile != wantFile {
				t.Fatal("wrong account or connection pair persisted")
			}
		})
	}
}

func TestRouteGuardMCPTools(t *testing.T) {
	for _, change := range []string{"set", "changed", "cleared", "rebound", "before-read"} {
		t.Run(change, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			t.Setenv("HOME", t.TempDir())
			p := newGuardPair(t, cfg)
			var before, after *local.Route
			start, next := p.hosted, p.routed
			switch change {
			case "changed":
				before = p.hosted.route()
				after = p.routed.route()
			case "cleared":
				before = p.routed.route()
				start, next = p.routed, p.hosted
			case "set", "before-read":
				after = p.routed.route()
			}
			if err := local.SetRoute(cfg.Account, before); err != nil {
				t.Fatal(err)
			}
			path := writeGuardAgent(t, cfg, start.credential)
			backend, err := newConfiguredMCPBackend(cfg, mcpProfileFull)
			if err != nil {
				t.Fatal(err)
			}
			session := mcpToolMatrixSession(t, backend, "", mcpServerOptions{Profile: mcpProfileFull}, mcpToolMatrixHooks{})
			if change == "rebound" {
				if err := local.Delete(cfg.Account); err != nil {
					t.Fatal(err)
				}
				if err := local.Save(cfg.Account, local.Account{ID: "acc_new"}, rand.Text()); err != nil {
					t.Fatal(err)
				}
			} else if err := local.SetRoute(cfg.Account, after); err != nil {
				t.Fatal(err)
			}
			if change == "before-read" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				writeGuardAgent(t, cfg, next.credential)
			}
			for _, row := range mcpToolMatrixRows() {
				t.Run(row.Tool, func(t *testing.T) {
					requireGuardToolRefusal(t, session, row)
					p.require(t, 0, 0, 0)
				})
			}
		})
	}
}

func requireGuardToolRefusal(t *testing.T, session *mcp.ClientSession, row mcpToolRow) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: row.Tool, Arguments: row.Args})
	if err != nil || result == nil || !result.IsError {
		t.Fatal("tool did not refuse a stale binding")
	}
	message := mcpAlignmentErrorText(result)
	// Outbound email carries its error in a structured envelope.
	var envelope mcpAgentEmailOutboundOutput
	if json.Unmarshal([]byte(message), &envelope) == nil && envelope.Error != nil {
		message = envelope.Error.Message
	}
	if message != curationRouteChangedMessage {
		t.Error("expected exact MCP restart refusal")
	}
}

func TestRouteGuardPlanBilling(t *testing.T) {
	cfg := setupRouteRuntime(t)
	p := newGuardPair(t, cfg)
	if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
		t.Fatal(err)
	}
	path, err := local.TokenPath(cfg.Account)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(p.routed.credential), 0600); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"present", "missing"} {
		if state == "missing" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		for target, endpoint := range map[string]string{"hosted": p.hosted.url, "local": p.routed.url} {
			for _, command := range [][]string{
				{"plan", "status"},
				{"plan", "upgrade", "--reason", "test", "--dry-run", "standard"},
				{"plan", "downgrade", "--reason", "test", "--dry-run", "free"},
				{"plan", "cancel", "--dry-run"},
				{"billing", "show"}, {"billing", "invoices"}, {"billing", "payments"}, {"billing", "portal"},
				{"billing", "setup", "--reason", "test", "--dry-run"},
			} {
				t.Run(state+"/"+target+"/"+command[1], func(t *testing.T) {
					args := []string{command[0], command[1], "--account", cfg.Account, "--endpoint", endpoint}
					args = append(args, command[2:]...)
					stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
					prefix := "witself: "
					if command[0] == "billing" {
						prefix += "billing: "
					}
					if code != 1 || stdout != "" || stderr != prefix+"plan and billing commands are not available on a local connection route\n" {
						t.Errorf("expected exact refusal before credential read, got exit %d", code)
					}
					p.require(t, 0, 0, 0)
				})
			}
		}
	}
}

func TestRouteGuardNotes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale []string
	}{
		{"none", nil},
		{"one", []string{"codex"}},
		{"several", []string{"codex", "claude-code", "grok-build"}},
		{"mixed", []string{"codex"}},
		{"matching", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			p := newGuardPair(t, cfg)
			save := func(runtime, account, endpoint, file string) {
				t.Helper()
				binding := cfg
				binding.Runtime, binding.Account, binding.Endpoint, binding.TokenFile = runtime, account, endpoint, file
				if tc.name == "mixed" {
					binding.HookMode = transcriptcapture.HookModeManaged
				}
				if err := transcriptcapture.SaveConfig(binding); err != nil {
					t.Fatal(err)
				}
			}
			for _, runtime := range tc.stale {
				save(runtime, cfg.Account, p.hosted.url, "")
			}
			switch tc.name {
			case "mixed":
				save("claude-code", "different", p.hosted.url, "")
				save("grok-build", cfg.Account, p.hosted.url, filepath.Join(t.TempDir(), "agent"))
				save("cursor", cfg.Account, "", "")
				path, err := transcriptcapture.ConfigPath("openclaw")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "matching":
				save("cursor", cfg.Account, p.routed.url, "")
			}
			for _, verb := range []string{"set", "clear"} {
				args := []string{verb}
				if verb == "set" {
					args = append(args, "--local-endpoint", p.routed.url)
				}
				args = append(args, cfg.Account)
				stdout, stderr, code := capturePlanCLI(t, func() int { return accountRouteCmd(args) })
				stale := tc.stale
				if verb == "clear" && tc.name == "matching" {
					stale = []string{"cursor"}
				}
				want, flag := "", " --endpoint="
				hooks := func(runtime string) string {
					if tc.name != "mixed" && supportsManagedHooks(runtime) {
						return " --user-hooks"
					}
					return ""
				}
				for _, runtime := range stale {
					want += "witself: the " + runtime + " integration keeps its own endpoint; run \"witself install " + runtime + " --account " + cfg.Account + " --realm " + cfg.Realm + " --agent " + cfg.Agent + hooks(runtime) + flag + "\" to use the new connection\n"
				}
				want += routeRestartNote
				out := "connection route set\n"
				if verb == "clear" {
					out = "connection route cleared\n"
				}
				if code != 0 || stdout != out || stderr != want {
					t.Errorf("%s returned wrong notes, output or exit code", verb)
				}
				p.require(t, 0, 1, 0)
			}
		})
	}
}

// An installation without a local account keeps its recorded name, also when
// the environment names another account: the name selects the vault key.
func TestRouteGuardInstallRepeat(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "elsewhere")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	p := newGuardPair(t, cfg)
	file := filepath.Join(f.root, "independent")
	if err := os.WriteFile(file, []byte(p.hosted.credential), 0600); err != nil {
		t.Fatal(err)
	}
	first := []string{cfg.Runtime, "--user-hooks", "--realm", cfg.Realm, "--agent", cfg.Agent, "--endpoint", p.hosted.url, "--token-file", file}
	for i, args := range [][]string{first, {cfg.Runtime, "--user-hooks"}} {
		if _, _, code := capturePlanCLI(t, func() int { return installCmd(args) }); code != 0 {
			t.Fatalf("installation %d exit %d", i+1, code)
		}
		got, err := transcriptcapture.LoadConfig(cfg.Runtime)
		if err != nil || got.Account != "default" || got.Endpoint != p.hosted.url || got.TokenFile != file {
			t.Fatalf("installation %d recorded another account or connection", i+1)
		}
	}
	// A name that the caller gives is another account, not the same record.
	if _, _, code := capturePlanCLI(t, func() int { return installCmd([]string{cfg.Runtime, "--user-hooks", "--account", "another"}) }); code == 0 {
		t.Fatal("a named account without credentials reused the saved pair")
	}
	p.require(t, 2, 0, 0)
}

// With a route, only its own address can be given without a token file.
func TestRouteGuardInstallOtherAddress(t *testing.T) {
	for _, tc := range []string{"spelling", "foreign"} {
		t.Run(tc, func(t *testing.T) {
			f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
			t.Setenv("DSH_HOME", t.TempDir())
			t.Setenv("WITSELF_ACCOUNT", "")
			cfg := f.cfg
			cfg.AccountID = connectionRouteID
			p := newGuardPair(t, cfg)
			endpoint := p.hosted.url
			if tc == "spelling" {
				endpoint = strings.Replace(p.routed.url, "127.0.0.1", "localhost", 1)
			}
			if endpoint == p.routed.url {
				t.Fatal("the address is the route's own")
			}
			if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: p.routed.route()}, rand.Text()); err != nil {
				t.Fatal(err)
			}
			writeGuardAgent(t, cfg, p.routed.credential)
			_, stderr, code := capturePlanCLI(t, func() int {
				return installCmd([]string{cfg.Runtime, "--user-hooks", "--account", cfg.Account, "--realm", cfg.Realm, "--agent", cfg.Agent, "--endpoint", endpoint})
			})
			if code != 2 || stderr != "witself: this account has a local connection route; omit --endpoint to use it, or also give --token-file with a token file that is not stored under a saved account\n" {
				t.Errorf("exit %d: %q", code, stderr)
			}
			p.require(t, 0, 0, 0)
			if _, err := transcriptcapture.LoadConfig(cfg.Runtime); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a record was saved: %v", err)
			}
		})
	}
}

// Hooks refuse an integration whose endpoint no longer fits the account, so
// the check of installed integrations must not call it healthy.
func TestRouteGuardVerify(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	p := newGuardPair(t, cfg)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.hosted.credential)
	if _, stderr, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--account", cfg.Account, "--realm", cfg.Realm, "--agent", cfg.Agent, "--endpoint", p.hosted.url})
	}); code != 0 {
		t.Fatalf("install exit %d: %s", code, stderr)
	}
	verify := func() integrationVerificationStatus {
		t.Helper()
		installed, err := transcriptcapture.LoadConfig(cfg.Runtime)
		if err != nil || installed.Endpoint != p.hosted.url {
			t.Fatalf("no record with its own endpoint: %v", err)
		}
		return verifyInstalledIntegration(cfg.Runtime, integrationPlatformStatus{SupportedOnPlatform: true, SupportLevel: integrationPlatformNative}, installed)
	}
	if got := verify(); got.State != integrationVerificationHealthy {
		t.Fatalf("after installation: %s %q", got.State, got.Message)
	}
	if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
		t.Fatal(err)
	}
	if got := verify(); got.State != integrationVerificationDrifted || got.Message != errInstalledEndpoint.Error() {
		t.Errorf("beside a route: %s %q", got.State, got.Message)
	}
	// A forgotten account must produce the same reason as the hook.
	if err := local.Delete(cfg.Account); err != nil {
		t.Fatal(err)
	}
	_, _, missing := local.ResolveAccount(cfg.Account)
	if got := verify(); missing == nil || got.State != integrationVerificationDrifted || got.Message != missing.Error() {
		t.Errorf("without the account: %s %q", got.State, got.Message)
	}
	p.require(t, 1, 0, 2)
}

// Records and accounts written by older versions can lack the account ID.
// That is no sign of a changed account.
func TestRouteGuardMissingAccountID(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, stored string
		changed                bool
	}{
		{"record", "", "acc_route", false}, {"account", "acc_route", "", false},
		{"same", "acc_route", "acc_route", false}, {"other", "acc_earlier", "acc_route", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			cfg.AccountID, cfg.Endpoint = tc.recorded, "https://saved.invalid"
			if err := local.Delete(cfg.Account); err != nil {
				t.Fatal(err)
			}
			if err := local.Save(cfg.Account, local.Account{ID: tc.stored}, rand.Text()); err != nil {
				t.Fatal(err)
			}
			if _, err := installedEndpointAccount(cfg); errors.Is(err, errInstalledEndpoint) != tc.changed || (!tc.changed && err != nil) {
				t.Errorf("use: %v", err)
			}
			endpoint, _, _ := savedInstallConnection(cfg, cfg.Account, nil, "")
			if (endpoint == "") != tc.changed {
				t.Errorf("installing again: endpoint %q", endpoint)
			}
		})
	}
}

// An MCP server whose account is gone still starts, and each tool says why.
func TestRouteGuardMCPWithoutAccount(t *testing.T) {
	cfg := setupRouteRuntime(t)
	cfg.Endpoint = "https://saved.invalid"
	if err := local.Delete(cfg.Account); err != nil {
		t.Fatal(err)
	}
	_, _, want := local.ResolveAccount(cfg.Account)
	backend, err := newConfiguredMCPBackend(cfg, mcpProfileFull)
	if want == nil || err != nil {
		t.Fatalf("lookup %v; start %v", want, err)
	}
	if _, err := backend.Self(t.Context(), client.SelfOptions{}); err == nil || err.Error() != want.Error() {
		t.Errorf("wrong refusal: %v", err)
	}
	cfg.Endpoint = ""
	if _, err := newConfiguredMCPBackend(cfg, mcpProfileFull); err == nil || err.Error() != want.Error() {
		t.Errorf("without its own endpoint: %v", err)
	}
}

func TestRouteGuardClearAdvice(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "absent")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	p := newGuardPair(t, cfg)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: p.routed.route()}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, p.hosted.credential)
	second := cfg
	second.Agent = "second"
	writeGuardAgent(t, second, rand.Text())
	previous := cfg
	previous.Endpoint = p.routed.url
	if err := transcriptcapture.SaveConfig(previous); err != nil {
		t.Fatal(err)
	}
	binding, err := genericMCPBindingFromConfig(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := addGenericMCPUnchecked(f.cli, previous, binding); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := capturePlanCLI(t, func() int { return accountRouteCmd([]string{"clear", cfg.Account}) })
	_, command, found := strings.Cut(stderr, `run "witself install `)
	command, _, closed := strings.Cut(command, `"`)
	if code != 0 || !found || !closed {
		t.Fatal("no command for the integration")
	}
	// The command names everything that a variable could otherwise replace.
	t.Setenv("WITSELF_AGENT", "second")
	t.Setenv("WITSELF_REALM", "elsewhere")
	if _, _, code := capturePlanCLI(t, func() int { return installCmd(strings.Fields(command)) }); code != 0 {
		t.Fatalf("the printed command %q ended with %d", command, code)
	}
	got, err := transcriptcapture.LoadConfig(cfg.Runtime)
	if err != nil || got.Account != cfg.Account || got.Agent != cfg.Agent || got.Endpoint != "" || got.HookMode != previous.HookMode {
		t.Fatal("the printed command changed the account, the agent or the hooks, or kept the endpoint")
	}
	p.require(t, 1, 0, 1)
}

func TestRouteGuardSavedName(t *testing.T) {
	const saved = "https://saved.invalid"
	for _, tc := range []struct {
		name, recorded, file, requested string
		flags                           []string
		given                           string // value of --token-file
		known                           []string
		broken                          bool
		endpoint, wantFile              string
		account                         bool
	}{
		{name: "pair", recorded: "default", file: "/f", requested: "default", known: []string{"default"}, endpoint: saved, wantFile: "/f"},
		{name: "pair-environment", recorded: "default", file: "/f", requested: "elsewhere", known: []string{"default", "elsewhere"}, endpoint: saved, wantFile: "/f"},
		{name: "pair-flag", recorded: "default", file: "/f", requested: "elsewhere", flags: []string{"account"}},
		{name: "pair-same-flag", recorded: "default", file: "/f", requested: "default", flags: []string{"account"}, endpoint: saved, wantFile: "/f"},
		{name: "pair-unreadable", recorded: "default", file: "/f", requested: "default", broken: true, endpoint: saved, wantFile: "/f"},
		{name: "pair-empty-file", recorded: "default", file: "/f", requested: "default", flags: []string{"token-file"}, known: []string{"default"}},
		{name: "pair-new-file", recorded: "default", file: "/f", requested: "default", flags: []string{"token-file"}, given: "/g", endpoint: saved, wantFile: "/f"},
		{name: "endpoint", recorded: "default", requested: "default", known: []string{"default"}, endpoint: saved, account: true},
		{name: "endpoint-environment", recorded: "default", requested: "elsewhere", known: []string{"default", "elsewhere"}},
		{name: "endpoint-named", recorded: "default", requested: "default", flags: []string{"endpoint"}, known: []string{"default"}},
		{name: "endpoint-unknown", recorded: "default", requested: "default"},
		{name: "endpoint-unreadable", recorded: "default", requested: "default", known: []string{"default"}, broken: true},
		{name: "endpoint-unknown-new-file", recorded: "default", requested: "elsewhere", flags: []string{"token-file"}, given: "/g", endpoint: saved},
		{name: "endpoint-flag-new-file", recorded: "default", requested: "elsewhere", flags: []string{"account", "token-file"}, given: "/g"},
		{name: "endpoint-known-new-file", recorded: "default", requested: "elsewhere", flags: []string{"token-file"}, given: "/g", known: []string{"elsewhere"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WITSELF_HOME", t.TempDir())
			t.Setenv("DSH_HOME", t.TempDir())
			for _, name := range append([]string{"unrelated"}, tc.known...) {
				if err := local.Save(name, local.Account{ID: connectionRouteID}, rand.Text()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.broken {
				breakGuardConfig(t)
			}
			flags := map[string]bool{}
			for _, name := range tc.flags {
				flags[name] = true
			}
			previous := transcriptcapture.Config{Account: tc.recorded, Endpoint: saved, TokenFile: tc.file}
			endpoint, file, acct := savedInstallConnection(previous, tc.requested, flags, tc.given)
			if endpoint != tc.endpoint || file != tc.wantFile || (acct != nil) != tc.account {
				t.Fatalf("endpoint %q, file %q, account %t", endpoint, file, acct != nil)
			}
		})
	}
}

// An integration with an endpoint of its own reads the agent token by name.
// After the account or its route changed, that token belongs to another
// server, also when the person follows the documented order.
func TestRouteGuardInstalledEndpoint(t *testing.T) {
	for _, change := range []string{"none", "same", "route", "id", "cleared"} {
		t.Run(change, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			t.Setenv("HOME", t.TempDir())
			p := newGuardPair(t, cfg)
			cfg.Endpoint, cfg.RealmID = p.hosted.url, "realm_guard"
			if change == "cleared" {
				if err := local.SetRoute(cfg.Account, p.hosted.route()); err != nil {
					t.Fatal(err)
				}
			}
			writeGuardAgent(t, cfg, p.hosted.credential)
			running, err := newConfiguredMCPBackend(cfg, mcpProfileFull)
			if err != nil {
				t.Fatal(err)
			}
			served := false
			switch change {
			case "none":
				served = true
			case "same":
				// The route has the saved address, in another spelling.
				cfg.Endpoint += "/"
				if err := local.SetRoute(cfg.Account, p.hosted.route()); err != nil {
					t.Fatal(err)
				}
				served = true
				if running, err = newConfiguredMCPBackend(cfg, mcpProfileFull); err != nil {
					t.Fatal(err)
				}
			case "route":
				if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
					t.Fatal(err)
				}
			case "id":
				if err := local.Delete(cfg.Account); err != nil {
					t.Fatal(err)
				}
				if err := local.Save(cfg.Account, local.Account{ID: "acc_replacement"}, rand.Text()); err != nil {
					t.Fatal(err)
				}
			case "cleared":
				if err := local.SetRoute(cfg.Account, nil); err != nil {
					t.Fatal(err)
				}
			}
			if !served {
				writeGuardAgent(t, cfg, p.routed.credential)
			}
			restarted, err := newConfiguredMCPBackend(cfg, mcpProfileFull)
			if err != nil {
				t.Fatal(err)
			}
			var want, lookups int32
			for name, self := range map[string]func() error{
				"hook": func() error {
					_, err := (&installedHydrationSource{cfg: cfg}).Self(t.Context(), client.SelfOptions{})
					return err
				},
				"running":   func() error { _, err := running.Self(t.Context(), client.SelfOptions{}); return err },
				"restarted": func() error { _, err := restarted.Self(t.Context(), client.SelfOptions{}); return err },
				"accept": func() error {
					_, _, err := acceptanceRuntimeConnection(t.Context(), cfg, acceptanceState{})
					return err
				},
				"upload": func() error {
					drain := &captureDrain{cfg: cfg}
					err := drain.connect(t.Context())
					if err == nil {
						_, err = client.GetSelf(t.Context(), drain.conn.Endpoint, drain.conn.Token, client.SelfOptions{})
					}
					return err
				},
				"curation": func() error {
					_, err := installedEndpointAccount(cfg)
					if err == nil {
						_, err = client.GetSelf(t.Context(), p.hosted.url, p.hosted.credential, client.SelfOptions{})
					}
					return err
				},
			} {
				// Only the running MCP server knows that a route was there.
				if change == "cleared" && name != "running" {
					continue
				}
				err := self()
				if served {
					want++
				}
				switch {
				case served && err != nil:
					t.Errorf("%s: %v", name, err)
				case change == "cleared" && !errors.Is(err, errMCPRouteChanged):
					t.Errorf("%s: wrong refusal: %v", name, err)
				case !served && change != "cleared" && !errors.Is(err, errInstalledEndpoint):
					t.Errorf("%s: wrong refusal: %v", name, err)
				}
				if change == "none" && name != "curation" {
					lookups++
				}
				p.require(t, want, 0, lookups)
			}
		})
	}
}

// A record's endpoint and token file are only ever used together, behind the
// check for a changed account. A new caller must not pass them on by itself.
func TestRouteGuardInstalledConnectionContract(t *testing.T) {
	files := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, entry.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name, _ := call.Fun.(*ast.Ident)
				if name == nil || !strings.HasPrefix(name.Name, "connect") {
					return true
				}
				for _, arg := range call.Args {
					if field, ok := arg.(*ast.SelectorExpr); ok && field.Sel.Name == "TokenFile" {
						found = append(found, fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	if len(found) != 1 || found[0] != "connectInstalledAgent" {
		t.Errorf("a saved token file is passed on in %q", found)
	}
}

// The acceptance check reads the peer's token by name, so the peer's account
// and not the integration decides which server may see it.
func TestRouteGuardAcceptancePeer(t *testing.T) {
	for _, tc := range []string{"same", "same-pair", "route", "foreign-pair", "foreign-account", "own-file"} {
		t.Run(tc, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			p := newGuardPair(t, cfg)
			peer := cfg
			peer.Agent = "peer"
			subject := agentConnection{Endpoint: p.hosted.url, AccountID: cfg.AccountID}
			file := ""
			switch tc {
			case "same":
				writeGuardAgent(t, peer, p.hosted.credential)
			case "same-pair":
				// The integration has its own file for the same server.
				writeGuardAgent(t, peer, p.hosted.credential)
				cfg.Endpoint, cfg.TokenFile = p.hosted.url, filepath.Join(t.TempDir(), "subject")
				cfg.RealmID = "realm_guard"
				cfg.Agent = "" // a token file can stand without a requested name
				if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
				var err error
				if subject, _, err = acceptanceRuntimeConnection(t.Context(), cfg, acceptanceState{}); err != nil {
					t.Fatal(err)
				}
				if subject.AgentName != cfg.AgentName {
					t.Errorf("connected as %q", subject.AgentName)
				}
			case "foreign-account":
				writeGuardAgent(t, peer, p.hosted.credential)
				subject.AccountID = "acc_elsewhere"
			case "route":
				if err := local.SetRoute(cfg.Account, p.routed.route()); err != nil {
					t.Fatal(err)
				}
				writeGuardAgent(t, peer, p.routed.credential)
			case "foreign-pair":
				writeGuardAgent(t, peer, p.hosted.credential)
				subject.Endpoint, subject.AccountID = p.routed.url, "acc_elsewhere"
			case "own-file":
				file = filepath.Join(t.TempDir(), "peer")
				if err := os.WriteFile(file, []byte(p.hosted.credential), 0600); err != nil {
					t.Fatal(err)
				}
			}
			p.hosted.requests.Store(0)
			_, _, err := acceptancePeerConnection(t.Context(), subject, cfg.Account, cfg.Realm, "peer", file, subject.Endpoint)
			refused := err != nil && strings.Contains(err.Error(), "use --peer-token-file")
			switch tc {
			case "same", "same-pair":
				p.require(t, 1, 0, 1)
			case "own-file":
				p.require(t, 1, 0, 0)
			default:
				if !refused {
					t.Errorf("wrong refusal: %v", err)
				}
				if p.hosted.requests.Load() != 0 || p.routed.requests.Load() != 0 {
					t.Error("the peer's token was sent")
				}
			}
			if refused != (tc == "route" || strings.HasPrefix(tc, "foreign")) {
				t.Errorf("refused %t: %v", refused, err)
			}
		})
	}
}

// The name gets a route while the server makes the new token.
func TestRouteGuardTokenCreate(t *testing.T) {
	for _, kind := range []string{"agent", "operator"} {
		t.Run(kind, func(t *testing.T) {
			cfg := setupRouteRuntime(t)
			fresh := rand.Text()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					if err := local.SetRoute(cfg.Account, &local.Route{Kind: "local", Endpoint: "http://127.0.0.1:1"}); err != nil {
						t.Error(err)
					}
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"agent_token": fresh, "operator_token": fresh, "token_id": "tok_1", "agent_name": cfg.Agent, "operator_id": "opr_1"})
					return
				}
				_ = json.NewEncoder(w).Encode(client.SelfDigest{SchemaVersion: "witself.v0", Identity: client.SelfIdentity{
					AccountID: cfg.AccountID, RealmID: "realm_guard", RealmName: cfg.Realm, AgentID: cfg.AgentID, AgentName: cfg.Agent,
				}})
			}))
			t.Cleanup(server.Close)
			connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) { return "hosted", server.URL, nil })
			args := []string{"create", "--account", cfg.Account, "--agent", cfg.AgentID}
			path, err := local.AgentTokenPath(cfg.Account, cfg.Realm, cfg.Agent)
			if kind == "operator" {
				args = []string{"create", "--account", cfg.Account, "--operator", "--name", "spare"}
				path, err = managedOperatorTokenPath(cfg.Account, "spare"), nil
			}
			if err != nil || path == "" {
				t.Fatal("no managed path")
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			stdout, stderr, code := capturePlanCLI(t, func() int { return tokenCmd(args) })
			if code != 1 || strings.TrimSpace(stdout) != fresh || !strings.Contains(stderr, errConnectionChanged.Error()) {
				t.Errorf("exit %d, or the only copy of the token was not returned, or no reason was given", code)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Error("a hosted token was stored under a name with a route")
			}
		})
	}
}
