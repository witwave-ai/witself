package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// Exercise commands through the HTTP request. Count even requests rejected
// for using a different credential, and never log the authorization header.
func fileOwnerServer(t *testing.T, credential string) *guardServer {
	t.Helper()
	s := &guardServer{credential: credential}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+s.credential {
			t.Error("wrong credential for this server")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/realms", "/v1/transcripts":
			_, _ = w.Write([]byte("{}"))
		case "/v1/self":
			_, _ = w.Write([]byte(`{"identity":{"account_id":"acc_owner","realm_name":"default","agent_name":"worker"}}`))
		case "/v1/operators/self/tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"operator_token": rand.Text()})
		default:
			t.Error("unexpected request path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func TestCommandPairWithoutHome(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE", "WITSELF_HOME", "WITSELF_ACCOUNT", "WITSELF_ENDPOINT", "WITSELF_TOKEN_FILE", "WITSELF_TOKEN", "WITSELF_AGENT", "WITSELF_REALM"} {
		t.Setenv(name, "")
	}
	if _, err := local.Home(); err == nil {
		t.Fatal("test requires an unavailable state directory")
	}
	issuer := fileOwnerServer(t, rand.Text())
	file := filepath.Join(t.TempDir(), "independent")
	if err := os.WriteFile(file, []byte(issuer.credential), 0600); err != nil {
		t.Fatal(err)
	}
	connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
		t.Error("independent pair attempted a directory lookup")
		return "", "", errors.New("unexpected lookup")
	})
	for _, command := range []string{"realm list", "self show", "transcript list"} {
		for _, source := range []string{"flags", "environment"} {
			t.Run(command+"/"+source, func(t *testing.T) {
				args := strings.Fields(command)
				if source == "flags" {
					args = append(args, "--endpoint", issuer.url, "--token-file", file)
				} else {
					t.Setenv("WITSELF_ENDPOINT", issuer.url)
					t.Setenv("WITSELF_TOKEN_FILE", file)
				}
				before := issuer.requests.Load()
				_, _, code := capturePlanCLI(t, func() int { return run(args) })
				if code != 0 || issuer.requests.Load() != before+1 {
					t.Fatalf("independent pair without a home failed, exit %d", code)
				}
			})
		}
	}
}

// The default account goes to the other server. An omitted account must
// select the file's owner even when the default itself has a route.
func fileOwnerFixture(t *testing.T, kind string) (home string, issuer, other *guardServer) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WITSELF_HOME", filepath.Join(home, "state"))
	t.Setenv("DSH_HOME", filepath.Join(home, "legacy"))
	for _, name := range []string{"WITSELF_ACCOUNT", "WITSELF_ENDPOINT", "WITSELF_TOKEN", "WITSELF_TOKEN_FILE", "WITSELF_REALM", "WITSELF_AGENT"} {
		t.Setenv(name, "")
	}
	issuer, other = fileOwnerServer(t, rand.Text()), fileOwnerServer(t, rand.Text())
	owner := local.Account{ID: "acc_owner"}
	if kind == "routed" {
		owner.Route = issuer.route()
	}
	if err := local.Save("owner", owner, issuer.credential); err != nil {
		t.Fatal(err)
	}
	if err := local.Save("default", local.Account{ID: "acc_other", Route: other.route()}, other.credential); err != nil {
		t.Fatal(err)
	}
	connectionRouteTestLocator(t, func(_ context.Context, _, id string) (string, string, error) {
		if id != owner.ID || owner.Route != nil {
			t.Error("unexpected directory lookup")
			return "", "", errors.New("unknown hosted account")
		}
		return "hosted", issuer.url, nil
	})
	return home, issuer, other
}

func TestOperatorIgnoresEnvironment(t *testing.T) {
	for _, kind := range []string{"hosted", "routed"} {
		t.Run(kind, func(t *testing.T) {
			home, issuer, other := fileOwnerFixture(t, kind)
			file := filepath.Join(home, "independent")
			if err := os.WriteFile(file, []byte(other.credential), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WITSELF_ACCOUNT", "owner")
			t.Setenv("WITSELF_ENDPOINT", other.url)
			for _, source := range []string{"endpoint", "inline", "file"} {
				t.Run(source, func(t *testing.T) {
					switch source {
					case "inline":
						t.Setenv("WITSELF_TOKEN", other.credential)
					case "file":
						t.Setenv("WITSELF_TOKEN_FILE", file)
					}
					for _, args := range [][]string{{"realm", "list"}, {"token", "create", "--operator", "--out", filepath.Join(home, source)}} {
						before := issuer.requests.Load()
						_, _, code := capturePlanCLI(t, func() int { return run(args) })
						if code != 0 || issuer.requests.Load() != before+1 || other.requests.Load() != 0 {
							t.Fatalf("%s did not use only the saved operator, exit %d", args[0], code)
						}
					}
				})
			}
		})
	}
}

func TestSavedTokenFileOwner(t *testing.T) {
	for _, kind := range []string{"hosted", "routed"} {
		t.Run(kind, func(t *testing.T) {
			home, issuer, other := fileOwnerFixture(t, kind)
			cfg := transcriptcapture.Config{
				Runtime: transcriptcapture.RuntimeClaudeCode, CaptureMode: transcriptcapture.ModeMessages, HookMode: transcriptcapture.HookModeUser,
				Account: "owner", AccountID: "acc_owner", Realm: "default", Agent: "worker", AgentID: "agt_worker", AgentName: "worker",
				Location: transcriptcapture.Location{ID: "loc_test"},
			}
			if err := transcriptcapture.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
			// The named operator is different from the credential in the supplied file.
			operator, err := local.TokenPath(cfg.Account)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(operator, []byte(rand.Text()), 0600); err != nil {
				t.Fatal(err)
			}
			file := writeGuardAgent(t, cfg, issuer.credential)
			for _, command := range []string{"realm list", "self show", "transcript list", "transcript list env", "token create --operator"} {
				for _, selection := range []string{"implicit", "matching", "foreign", "other-flag", "other-env"} {
					t.Run(command+"/"+selection, func(t *testing.T) {
						args := strings.Fields(command)
						fromEnv := strings.HasSuffix(command, " env")
						if fromEnv {
							args = args[:2]
							t.Setenv("WITSELF_TOKEN_FILE", file)
						} else {
							args = append(args, "--token-file", file)
						}
						refuse := true
						switch selection {
						case "implicit":
							refuse = false
						case "matching":
							refuse = false
							args = append(args, "--endpoint", issuer.url+"/")
						case "foreign":
							if fromEnv {
								t.Setenv("WITSELF_ENDPOINT", other.url)
							} else {
								args = append(args, "--endpoint", other.url)
							}
						case "other-flag":
							args = append(args, "--account", "default", "--endpoint", issuer.url)
						case "other-env":
							t.Setenv("WITSELF_ACCOUNT", "default")
							args = append(args, "--endpoint", issuer.url)
						}
						unchanged := assertHomeUnchanged(t, home)
						before := issuer.requests.Load()
						stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
						unchanged()
						if other.requests.Load() != 0 {
							t.Fatal("foreign server received a request")
						}
						if refuse {
							if code != 1 || stdout != "" || !strings.Contains(stderr, "--account owner") || issuer.requests.Load() != before {
								t.Fatalf("expected a refusal naming the file owner before any request, exit %d", code)
							}
						} else if code != 0 || issuer.requests.Load() != before+1 {
							t.Fatalf("file owner did not receive exactly one request, exit %d", code)
						}
					})
				}
			}
		})
	}
}

func TestMissingInstalledTokenFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := setupRouteRuntime(t)
	p := newGuardPair(t, cfg)
	cfg.Endpoint = p.hosted.url
	cfg.TokenFile = filepath.Join(os.Getenv("WITSELF_HOME"), "missing")
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
	_, err := connectInstalledAgent(t.Context(), cfg, nil)
	unchanged()
	p.require(t, 0, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "--token-file=") {
		t.Fatal("missing installed file did not explain how to clear the saved pair")
	}
}

func TestMissingMCPOverrideFile(t *testing.T) {
	f := newCurationRouteFixture(t)
	f.setRoute(t, 0)
	missing := filepath.Join(t.TempDir(), "missing")
	backend, err := newMCPServeBackend(f.cfg, mcpProfileCuratorPreview, missing)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
	_, err = backend.connectRoute(t.Context())
	unchanged()
	f.requireRequests(t, "missing override", 0, 0, 0)
	if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "--token-file=") {
		t.Fatal("MCP override received saved-pair recovery advice")
	}
}

// An ignored environment override now reaches the account's operator API.
// The refusal fixture accepts only agent requests, so serve that API here.
func requireSavedOperatorRequest(t *testing.T, p *guardPair, args []string) {
	t.Helper()
	issuer := fileOwnerServer(t, connectionRouteOwner)
	if err := local.SetRoute(connectionRouteAccount, issuer.route()); err != nil {
		t.Fatal(err)
	}
	_, _, code := capturePlanCLI(t, func() int { return run(args) })
	p.require(t, 0, 0, 0)
	if code != 0 || issuer.requests.Load() != 1 {
		t.Fatalf("expected one saved operator request, exit %d", code)
	}
}
