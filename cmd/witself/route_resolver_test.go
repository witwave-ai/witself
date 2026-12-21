package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func routedResolverFixture(t *testing.T) (*guardPair, string, string) {
	t.Helper()
	p := newGuardPair(t, transcriptcapture.Config{})
	managed := connectionRouteTestHome(t, p.routed.route())
	own := filepath.Join(t.TempDir(), "independent")
	if err := os.WriteFile(own, []byte(p.hosted.credential), 0600); err != nil {
		t.Fatal(err)
	}
	return p, managed, own
}

func TestRoutedTokenCreate(t *testing.T) {
	for _, tc := range []string{"operator", "agent", "output-only", "input-only", "managed-input", "managed-output", "environment"} {
		t.Run(tc, func(t *testing.T) {
			p, managed, own := routedResolverFixture(t)
			dest := filepath.Join(os.Getenv("WITSELF_HOME"), "new")
			args := []string{"token", "create", "--account", connectionRouteAccount, "--endpoint", p.hosted.url}
			if tc == "agent" {
				args = append(args, "--agent", "agt_worker")
			} else {
				args = append(args, "--operator", "--name", "spare")
			}
			switch tc {
			case "output-only":
				args = append(args, "--out", dest)
			case "input-only":
				args = append(args, "--token-file", own)
			case "managed-input":
				args = append(args, "--token-file", managed, "--out", dest)
			case "managed-output":
				args = append(args, "--token-file", own, "--out", managedOperatorTokenPath(connectionRouteAccount, "new"))
			case "environment":
				t.Setenv("WITSELF_ACCOUNT", connectionRouteAccount)
				t.Setenv("WITSELF_ENDPOINT", p.hosted.url)
				args = []string{"token", "create", "--operator", "--name", "spare"}
				requireSavedOperatorRequest(t, p, args)
				return
			}
			unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
			stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
			unchanged()
			p.require(t, 0, 0, 0)
			want := "this account is routed to " + p.routed.url + "; to create a token on another server, use --token-file and --out"
			if tc == "managed-input" || tc == "managed-output" {
				want = "--account " + connectionRouteAccount
			}
			if code != 1 || stdout != "" || !strings.Contains(stderr, want) {
				t.Errorf("expected token creation refusal, exit %d", code)
			}
		})
	}
}

func TestRoutedTokenCreateDestinations(t *testing.T) {
	start := func(credential string, calls *atomic.Int32) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+credential || r.URL.Path != "/v1/operators/self/tokens" {
				t.Error("wrong issuer or credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"operator_token": rand.Text()})
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	var routed, other atomic.Int32
	route, own := start(connectionRouteOwner, &routed), rand.Text()
	foreign := start(own, &other)
	connectionRouteTestHome(t, &local.Route{Kind: "local", Endpoint: route})
	args := []string{"--account", connectionRouteAccount, "--operator", "--name", "spare", "--endpoint", route + "/"}
	_, _, code := capturePlanCLI(t, func() int { return tokenCreate(args) })
	if _, err := os.Stat(managedOperatorTokenPath(connectionRouteAccount, "spare")); code != 0 || err != nil || routed.Load() != 1 || other.Load() != 0 {
		t.Fatal("equivalent route did not use the managed destination")
	}
	file := filepath.Join(t.TempDir(), "operator")
	if err := os.WriteFile(file, []byte(own), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "new")
	unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
	_, _, code = capturePlanCLI(t, func() int {
		return tokenCreate([]string{"--account", connectionRouteAccount, "--operator", "--endpoint", foreign, "--token-file", file, "--out", dest})
	})
	unchanged()
	if _, err := os.Stat(dest); code != 0 || err != nil || routed.Load() != 1 || other.Load() != 1 {
		t.Fatal("independent input and output did not use only the named server")
	}
}

func TestRoutedCommandOverrides(t *testing.T) {
	for _, command := range []string{"realm", "transcript", "self"} {
		for _, tc := range []string{"foreign", "managed-file", "other-name", "file-only", "env-endpoint", "env-inline", "env-file", "env-managed-file"} {
			if command == "self" && strings.HasPrefix(tc, "env-") {
				continue // Direct agent commands only take explicit connection flags.
			}
			t.Run(command+"/"+tc, func(t *testing.T) {
				p, managed, own := routedResolverFixture(t)
				args := []string{command, "list"}
				if command == "self" {
					args = []string{"self", "show", "--agent", "worker"}
				}
				want := "account " + connectionRouteAccount + " is routed to " + p.routed.url + "; drop --endpoint (or WITSELF_ENDPOINT), or give a token file for that server"
				var sources []string
				setSource := func(name, value string) {
					t.Setenv(name, value)
					sources = append(sources, name)
				}
				if strings.HasPrefix(tc, "env-") {
					setSource("WITSELF_ACCOUNT", connectionRouteAccount)
				} else {
					args = append(args, "--account", connectionRouteAccount)
				}
				const missing = "give --endpoint for that token"
				switch tc {
				case "foreign":
					args = append(args, "--endpoint", p.hosted.url)
				case "managed-file":
					args = append(args, "--endpoint", p.hosted.url, "--token-file", managed)
				case "other-name":
					if err := local.Save("other", local.Account{ID: "acc_other", Route: p.hosted.route()}, rand.Text()); err != nil {
						t.Fatal(err)
					}
					args[len(args)-1] = "other"
					args = append(args, "--endpoint", p.hosted.url, "--token-file", managed)
				case "file-only":
					args = append(args, "--token-file", own)
					want = missing
				case "env-endpoint":
					setSource("WITSELF_ENDPOINT", p.hosted.url)
				case "env-inline":
					setSource("WITSELF_TOKEN", p.hosted.credential)
					want = missing
				case "env-file":
					setSource("WITSELF_TOKEN_FILE", own)
					want = missing
				case "env-managed-file":
					setSource("WITSELF_TOKEN_FILE", managed)
					setSource("WITSELF_ENDPOINT", p.hosted.url)
				}
				if command == "realm" && strings.HasPrefix(tc, "env-") {
					requireSavedOperatorRequest(t, p, args)
					return
				}
				if tc == "managed-file" || tc == "other-name" || tc == "env-managed-file" {
					want = "--account " + connectionRouteAccount
				}
				unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
				stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
				unchanged()
				p.require(t, 0, 0, 0)
				if code != 1 || stdout != "" || !strings.Contains(stderr, want) || strings.Contains(stderr, p.hosted.credential) {
					t.Fatalf("wrong refusal, exit %d", code)
				}
				for _, source := range sources {
					if !strings.Contains(stderr, "from "+source) {
						t.Error("missing environment source in refusal")
					}
				}
			})
		}
	}
}

func TestRoutedCommandIndependentPair(t *testing.T) {
	p, _, own := routedResolverFixture(t)
	t.Setenv("WITSELF_ACCOUNT", connectionRouteAccount)
	t.Setenv("WITSELF_ENDPOINT", p.hosted.url)
	inline := rand.Text()
	t.Setenv("WITSELF_TOKEN", inline)
	ep, tok, err := connect(t.Context(), "", "", "")
	if err != nil || ep != p.routed.url || tok != connectionRouteOwner {
		t.Fatal("operator did not use the saved account and route")
	}
	unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
	_, _, err = connect(t.Context(), "", "", own)
	unchanged()
	if err == nil || !strings.Contains(err.Error(), "--endpoint") {
		t.Fatal("operator must require an explicit endpoint with an independent file")
	}
	for file, want := range map[string]string{"": inline, own: p.hosted.credential} {
		ep, tok, err := connectDomain(t.Context(), "", "", file)
		if err != nil || ep != p.hosted.url || tok != want {
			t.Fatal("independent credential and endpoint were not honored")
		}
	}
	p.require(t, 0, 0, 0)
}

func TestMissingAgentTokenFile(t *testing.T) {
	p, _, file := routedResolverFixture(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return run([]string{"self", "show", "--account", connectionRouteAccount, "--endpoint", p.routed.url, "--token-file", file})
	})
	unchanged()
	p.require(t, 0, 0, 0)
	_, readErr := os.ReadFile(file)
	if readErr == nil || code != 1 || stdout != "" || stderr != "witself: "+readErr.Error()+"\n" {
		t.Fatal("a direct file read failure must give the plain error")
	}
}
