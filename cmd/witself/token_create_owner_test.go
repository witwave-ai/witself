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
)

func tokenIssuer(t *testing.T, input, fresh string) *guardServer {
	t.Helper()
	s := &guardServer{credential: input}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.Method == http.MethodGet && r.URL.Path == "/v1/self" && r.Header.Get("Authorization") == "Bearer "+fresh {
			_ = json.NewEncoder(w).Encode(map[string]any{"identity": map[string]string{
				"account_id": connectionRouteID, "realm_id": "realm_test", "realm_name": "default", "agent_id": "agt_fresh", "agent_name": "fresh",
			}})
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+input {
			t.Error("unexpected method or operator credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply := map[string]string{"token_id": "tok_created"}
		switch r.URL.Path {
		case "/v1/agents/agt_fresh/tokens":
			reply["agent_token"] = fresh
		case "/v1/agents/agt_fresh/curator-tokens":
			reply["agent_token"] = fresh
			reply["access_profile"] = "curator-preview"
			reply["expires_at"] = "2030-01-01T00:00:00Z"
		case "/v1/operators/self/tokens":
			reply["operator_token"] = fresh
		default:
			t.Error("unexpected issuer request")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func TestTokenCreateOutputOwner(t *testing.T) {
	for _, tc := range []struct {
		name, defaultKind, account, input, endpoint, out string
		operator                                         bool
		wantIssuer                                       string // empty means refusal
		wantLookup                                       bool
	}{
		{name: "P1", account: "hb", out: "la"},
		{name: "P2", defaultKind: "routed", input: "hb", endpoint: "hb", out: "la"},
		{name: "P2b", defaultKind: "routed", input: "hb", endpoint: "hb", out: "default"},
		{name: "P2d", defaultKind: "routed", input: "hb", out: "default"},
		{name: "P2e", defaultKind: "routed", input: "hb", endpoint: "hb", out: "default", operator: true},
		{name: "P4", account: "la", out: "hb"},
		{name: "same-server-other-name", account: "la", defaultKind: "routed", out: "default"},
		{name: "no-selected-account", input: "independent", endpoint: "hb", out: "hb"},
		{name: "unknown-owner", account: "la", out: "missing"},
		{name: "routed-foreign", account: "la", input: "independent", endpoint: "hb", out: "la"},
		{name: "hosted-foreign", account: "hb", endpoint: "la", out: "hb", wantLookup: true},
		{name: "saved-hosted-foreign", input: "hb", endpoint: "la", out: "hb", wantLookup: true},
		{name: "independent-foreign", account: "hb", input: "independent", endpoint: "la", out: "hb", wantLookup: true},
		{name: "own-storage-with-hosted-default", defaultKind: "hosted", input: "hb", endpoint: "hb", out: "hb", wantIssuer: "hb", wantLookup: true},
		{name: "routed-owner-hosted-default", defaultKind: "hosted", input: "la", endpoint: "la", out: "la", wantIssuer: "la"},
		{name: "hosted-owner-routed-default", defaultKind: "routed", input: "hb", endpoint: "hb", out: "hb", operator: true, wantIssuer: "hb", wantLookup: true},
		{name: "saved-no-endpoint", defaultKind: "routed", input: "hb", out: "hb", wantIssuer: "hb", wantLookup: true},
		{name: "saved-no-default", input: "la", out: "la", wantIssuer: "la"},
		{name: "hosted-own", account: "hb", out: "hb", wantIssuer: "hb", wantLookup: true},
		{name: "routed-own", account: "la", out: "la", wantIssuer: "la"},
		{name: "independent-matching", account: "hb", input: "independent", endpoint: "hb", out: "hb", wantIssuer: "hb", wantLookup: true},
		{name: "independent-outside", account: "la", input: "independent", endpoint: "hb", out: "outside", wantIssuer: "hb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WITSELF_HOME", t.TempDir())
			t.Setenv("DSH_HOME", t.TempDir())
			t.Setenv("WITSELF_ACCOUNT", "")
			fresh := rand.Text()
			hb, la := tokenIssuer(t, rand.Text(), fresh), tokenIssuer(t, rand.Text(), fresh)
			servers := map[string]*guardServer{"hb": hb, "la": la}
			if err := local.Save("hb", local.Account{ID: "acc_hb"}, hb.credential); err != nil {
				t.Fatal(err)
			}
			if err := local.Save("la", local.Account{ID: "acc_la", Route: la.route()}, la.credential); err != nil {
				t.Fatal(err)
			}
			if tc.defaultKind != "" {
				acct := local.Account{ID: "acc_default"}
				if tc.defaultKind == "routed" {
					acct.Route = la.route()
				}
				if err := local.Save("default", acct, rand.Text()); err != nil {
					t.Fatal(err)
				}
			}
			lookups := 0
			connectionRouteTestLocator(t, func(_ context.Context, _, id string) (string, string, error) {
				lookups++
				if id == "acc_default" && tc.defaultKind == "hosted" {
					return "default", la.url, nil
				}
				if id != "acc_hb" {
					t.Error("looked up the wrong account")
					return "", "", errors.New("unknown hosted account")
				}
				return "hosted", hb.url, nil
			})
			out, err := local.AgentTokenPath(tc.out, "default", "fresh")
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"token", "create", "--agent", "agt_fresh"}
			if tc.operator {
				out = managedOperatorTokenPath(tc.out, "spare")
				args = []string{"token", "create", "--operator", "--name", "spare"}
			}
			if tc.out == "outside" {
				out = filepath.Join(t.TempDir(), "new")
			}
			args = append(args, "--out", out)
			if tc.account != "" {
				args = append(args, "--account", tc.account)
			}
			if tc.endpoint != "" {
				args = append(args, "--endpoint", servers[tc.endpoint].url+"/")
			}
			if tc.input != "" {
				file, err := local.TokenPath(tc.input)
				if err != nil {
					t.Fatal(err)
				}
				if tc.input == "independent" {
					file = filepath.Join(t.TempDir(), "own")
					if err := os.WriteFile(file, []byte(servers[tc.endpoint].credential), 0600); err != nil {
						t.Fatal(err)
					}
				}
				args = append(args, "--token-file", file)
			}
			stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
			requests := hb.requests.Load() + la.requests.Load()
			if tc.wantIssuer == "" {
				want := "witself: --out belongs to --account " + tc.out + ". Rerun witself token create with --out FILE outside saved accounts\n"
				if code != 1 || stdout != "" || stderr != want || requests != 0 {
					t.Errorf("expected output refusal before minting, exit %d, requests %d", code, requests)
				}
				if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
					t.Error("refused output was written")
				}
			} else {
				if code != 0 || stdout != "" || requests != 1 || servers[tc.wantIssuer].requests.Load() != 1 {
					t.Errorf("expected one request to %s and file-only output, exit %d, requests %d", tc.wantIssuer, code, requests)
				}
				if data, err := os.ReadFile(out); err != nil || string(data) != fresh+"\n" || strings.Contains(stderr, "not saved") {
					t.Error("expected a saved credential without a skipped-save notice")
				}
			}
			if (lookups == 1) != tc.wantLookup || lookups > 1 {
				t.Errorf("unexpected directory lookup count %d", lookups)
			}
		})
	}
}

func TestTokenCreateSkippedSave(t *testing.T) {
	for _, kind := range []string{"operator", "agent"} {
		for _, mode := range []string{"automatic", "stdout", "outside", "independent", "matching"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				connectionRouteTestHome(t, nil)
				fresh := rand.Text()
				issuer := tokenIssuer(t, connectionRouteOwner, fresh)
				hosted := tokenIssuer(t, rand.Text(), rand.Text())
				connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
					if mode == "matching" {
						return "hosted", issuer.url, nil
					}
					return "hosted", hosted.url, nil
				})
				args := []string{"create", "--account", connectionRouteAccount, "--endpoint", issuer.url}
				if kind == "agent" {
					args = append(args, "--agent", "agt_fresh")
				} else {
					args = append(args, "--operator", "--name", "spare")
				}
				wantRequests := int32(1)
				switch mode {
				case "stdout":
					args = append(args, "--out", "-")
				case "outside":
					args = append(args, "--out", filepath.Join(t.TempDir(), "new"))
				case "matching":
					if kind == "agent" {
						wantRequests++ // Authenticate the minted agent before its automatic save.
					}
				case "independent":
					file := filepath.Join(t.TempDir(), "input")
					if err := os.WriteFile(file, []byte(issuer.credential), 0600); err != nil {
						t.Fatal(err)
					}
					args = append(args, "--token-file", file)
				}
				if mode != "matching" {
					defer assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))()
				}
				stdout, stderr, code := capturePlanCLI(t, func() int { return tokenCmd(args) })
				if code != 0 || issuer.requests.Load() != wantRequests || hosted.requests.Load() != 0 || strings.Contains(stderr, fresh) {
					t.Fatal("unexpected mint result")
				}
				if mode == "automatic" {
					want := "created " + kind + " token tok_created\nwitself: token was not saved in --account " + connectionRouteAccount + " because --endpoint is not that account's server. Use --out FILE outside saved accounts to keep it.\n"
					if stderr != want || stdout != fresh+"\n" {
						t.Error("expected one notice after creation and one credential on stdout")
					}
				} else if strings.Contains(stderr, "not saved") || (mode == "matching" && stdout != "") {
					t.Error("unexpected skipped-save notice")
				}
			})
		}
	}
}

func TestTokenCreateOutputBindingChange(t *testing.T) {
	for _, kind := range []string{"operator", "agent"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			connectionRouteTestHome(t, nil)
			fresh := rand.Text()
			newRoute := tokenIssuer(t, rand.Text(), rand.Text())
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if err := local.SetRoute(connectionRouteAccount, newRoute.route()); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{"agent_token": fresh, "operator_token": fresh})
			}))
			t.Cleanup(issuer.Close)
			connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
				return "hosted", issuer.URL, nil
			})
			out, err := local.AgentTokenPath(connectionRouteAccount, "default", "fresh")
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--agent", "agt_fresh"}
			if kind == "operator" {
				args = []string{"--operator"}
				out = managedOperatorTokenPath(connectionRouteAccount, "spare")
			}
			args = append(args, "--account", connectionRouteAccount, "--out", out)
			stdout, stderr, code := capturePlanCLI(t, func() int { return tokenCreate(args) })
			if code != 1 || stdout != fresh+"\n" || !strings.Contains(stderr, errConnectionChanged.Error()) || newRoute.requests.Load() != 0 {
				t.Error("expected the one-time fallback after a change of server")
			}
			if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
				t.Error("credential saved after the destination changed")
			}
		})
	}
}

func TestTokenFileDocumentation(t *testing.T) {
	raw, err := os.ReadFile(commandSurfaceDoc)
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, tc := range []struct{ heading, phrase string }{
		{"## Environment Variables", "Commands that accept a saved file also accept a link to it under the same rules"},
		{"## Environment Variables", "piped through `/dev/stdin` or `/dev/fd/N` counts as your own independent file"},
		{"### `witself token create`", "uses the account that owns a saved `--token-file`"},
		{"### `witself token create`", "With or without `--endpoint`, an `--out` path in saved account storage must belong to that account"},
		{"### `witself token create`", "the server issuing the token must match its local route or hosted directory address"},
		{"### `witself token create`", "Missing parent folders are made only after the server has created the token."},
		{"### `witself token create`", "for example a missing parent folder that cannot be made, a link to a missing file that cannot be created or, on Windows, a folder that does not allow new files. The CLI then prints the token once on stdout and exits 1"},
		{"### `witself auth login`", "Some problems show only when the token is written, for example a link to a missing file that cannot be created or, on Windows, a folder that does not allow new files."},
		{"### `witself account create`", "Some problems show only when the file is written, as with [`witself auth login`](#witself-auth-login); the account exists by then."},
	} {
		section := dsrRunbookSection(t, commandSurfaceDoc, doc, tc.heading)
		if !strings.Contains(strings.Join(strings.Fields(section), " "), tc.phrase) {
			t.Errorf("%s lacks %q", tc.heading, tc.phrase)
		}
	}
}

func TestTokenCreateOutputLinkChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Dir(connectionRouteTestHome(t, nil))
	file := filepath.Join(t.TempDir(), "input")
	input, fresh := rand.Text(), rand.Text()
	if err := os.WriteFile(file, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(t.TempDir(), "output")
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The caller selected an independent path. Its previously absent
		// parent now points inside another account.
		if err := os.Symlink(dir, parent); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"operator_token": fresh})
	}))
	t.Cleanup(issuer.Close)
	out := filepath.Join(parent, "spare")
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return tokenCreate([]string{"--endpoint", issuer.URL, "--token-file", file, "--operator", "--out", out})
	})
	if code != 1 || stdout != fresh+"\n" || !strings.Contains(stderr, "output path changed") {
		t.Error("expected the one-time fallback after the output link changed")
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		t.Error("credential written through a new link into saved storage")
	}
}
