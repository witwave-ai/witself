package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
)

const hostedOperatorRealm = "realm_aaaaaaaaaaaaaaaa"

func TestHostedOperatorRefusesLocalRoute(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
		t.Error("routed account consulted the directory")
		return "", server.URL, nil
	})

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"realm-delete", []string{"realm", "delete", "--account", connectionRouteAccount, "--control-plane", server.URL, "--yes", hostedOperatorRealm}},
		{"change-email", []string{"account", "change-email", "--account", connectionRouteAccount, "--endpoint", server.URL, "--new-email", "new@example.org"}},
		{"change-email-code", []string{"account", "change-email", "--endpoint", server.URL, "--new-email", "new@example.org", "--code", "123456"}},
		{"resend-verification", []string{"account", "resend-verification", "--account", connectionRouteAccount, "--endpoint", server.URL}},
		{"close", []string{"account", "close", "--account", connectionRouteAccount, "--endpoint", server.URL, "--yes"}},
		{"close-unconfirmed", []string{"account", "close", "--endpoint", server.URL}},
		{"alias-request", []string{"realm", "email-alias", "request", "--account", connectionRouteAccount, "--endpoint", server.URL, "--realm", hostedOperatorRealm, "--alias", "acme"}},
		{"alias-list", []string{"realm", "email-alias", "list", "--endpoint", server.URL, "--realm", hostedOperatorRealm}},
		{"domain-request", []string{"email-domain", "request", "--account", connectionRouteAccount, "--endpoint", server.URL, "--domain", "agents.example.org"}},
		{"domain-list", []string{"email-domain", "list", "--endpoint", server.URL}},
		{"recover", []string{"account", "recover", "--endpoint", server.URL}},
		{"recover-code", []string{"account", "recover", "--account", connectionRouteAccount, "--endpoint", server.URL, "--code", "123456"}},
		{"recover-id-name", []string{"account", "recover", "--endpoint", server.URL, "--id", connectionRouteID, "--name", "default", "--code", "123456"}},
	} {
		for _, credential := range []string{"present", "missing"} {
			t.Run(tc.name+"/"+credential, func(t *testing.T) {
				name := "default"
				if slices.Contains(tc.args, "--account") {
					name = connectionRouteAccount
				}
				connectionRouteTestNamedHome(t, name, &local.Route{Kind: "local", Endpoint: server.URL})
				home, err := local.Home()
				if err != nil {
					t.Fatal(err)
				}
				config := filepath.Join(home, "config.json")
				before, err := os.ReadFile(config)
				if err != nil {
					t.Fatal(err)
				}
				path, err := local.TokenPath(name)
				if err != nil {
					t.Fatal(err)
				}
				tokenBefore, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				// An early credential read would now return a file error instead of the refusal.
				if credential == "missing" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}

				requests.Store(0)
				stdout, stderr, code := capturePlanCLI(t, func() int { return run(tc.args) })
				if code != 1 {
					t.Errorf("got exit %d, want 1", code)
				}
				if stdout != "" {
					t.Error("route refusal wrote to stdout")
				}
				if stderr != "witself: this command is not available on a local connection route\n" {
					t.Error("stderr did not match the fixed route refusal")
				}
				if got := requests.Load(); got != 0 {
					t.Errorf("HTTP request count = %d, want 0", got)
				}
				if after, err := os.ReadFile(config); err != nil || !bytes.Equal(after, before) {
					t.Error("configuration changed after refusal")
				}
				got, err := os.ReadFile(path)
				if credential == "missing" {
					if !errors.Is(err, os.ErrNotExist) {
						t.Error("missing operator file did not stay absent")
					}
				} else if err != nil || !bytes.Equal(got, tokenBefore) {
					t.Error("operator file changed after refusal")
				}
			})
		}
	}
}

func TestHostedOperatorRequests(t *testing.T) {
	const (
		accountPath = "/v1/accounts/" + connectionRouteID
		realmPath   = accountPath + "/realms/" + hostedOperatorRealm
		aliasPath   = realmPath + "/email-alias-requests"
		domainPath  = accountPath + "/email-domain-requests"
		closeReply  = `{"schema_version":"witself.v0","account_id":"` + connectionRouteID + `","status":"closed"}`
	)
	for _, tc := range []struct {
		name    string
		args    []string
		request string
		reply   string
		rawFlag string
	}{
		{"realm-delete", []string{"realm", "delete", "--yes"},
			"POST " + realmPath + ":close", `{"account_id":"` + connectionRouteID + `","realm_id":"` + hostedOperatorRealm + `","complete":true}`, ""},
		{"change-email", []string{"account", "change-email", "--new-email", "new@example.org"},
			"POST " + accountPath + ":change-email", `{}`, ""},
		{"change-email-code", []string{"account", "change-email", "--new-email", "new@example.org", "--code", "123456"},
			"POST " + accountPath + ":change-email", `{"email":"new@example.org"}`, ""},
		{"resend-verification", []string{"account", "resend-verification"},
			"POST " + accountPath + ":resend-verification", `{"email":"new@example.org","verification_email_sent":true}`, ""},
		{"close", []string{"account", "close", "--yes"}, "POST " + accountPath + ":close", closeReply, "--account"},
		{"alias-request", []string{"realm", "email-alias", "request", "--realm", hostedOperatorRealm, "--alias", "acme"},
			"POST " + aliasPath, `{"request":{"alias":"acme","status":"pending_review"}}`, "--account-id"},
		{"alias-list", []string{"realm", "email-alias", "list", "--realm", hostedOperatorRealm},
			"GET " + aliasPath, `{"requests":[]}`, "--account-id"},
		{"domain-request", []string{"email-domain", "request", "--domain", "agents.example.org"},
			"POST " + domainPath, `{"request":{"domain":"agents.example.org","state":"pending_verification"}}`, "--account-id"},
		{"domain-list", []string{"email-domain", "list"}, "GET " + domainPath, `{"requests":[]}`, "--account-id"},
	} {
		for _, mode := range []string{"hosted", "raw"} {
			if mode == "raw" && tc.rawFlag == "" && tc.name != "realm-delete" {
				continue
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				connectionRouteTestHome(t, nil)
				args := slices.Clone(tc.args)
				wantToken, wantRequest := connectionRouteOwner, tc.request
				var requests atomic.Int32
				if mode == "raw" {
					wantToken = "synthetic-explicit-operator"
					path := filepath.Join(t.TempDir(), "explicit")
					if err := os.WriteFile(path, []byte(wantToken+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					args = append(args, "--token-file", path)
					if tc.rawFlag != "" {
						args = append(args, tc.rawFlag, connectionRouteID)
					} else {
						wantRequest = "DELETE /v1/realms/" + hostedOperatorRealm
					}
				} else {
					args = append(args, "--account", connectionRouteAccount)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.Method+" "+r.URL.RequestURI() != wantRequest {
						t.Error("unexpected method or request URL")
					}
					if r.Header.Get("Authorization") != "Bearer "+wantToken {
						t.Error("wrong operator credential")
					}
					_, _ = w.Write([]byte(tc.reply))
				}))
				t.Cleanup(server.Close)
				if mode == "raw" {
					route := &local.Route{Kind: "local", Endpoint: server.URL + "/local"}
					if err := local.Save("default", local.Account{ID: "acc_default", Route: route}, connectionRouteOwner); err != nil {
						t.Fatal(err)
					}
				}
				flag := "--endpoint"
				if tc.name == "realm-delete" && mode == "hosted" {
					flag = "--control-plane"
				}
				args = append(args, flag, server.URL)
				if tc.name == "realm-delete" {
					args = append(args, hostedOperatorRealm)
				}
				_, _, code := capturePlanCLI(t, func() int { return run(args) })
				if code != 0 || requests.Load() != 1 {
					t.Errorf("got exit %d and %d requests, want exit 0 and one request", code, requests.Load())
				}
			})
		}
	}
}

// Two names can bind one account, one hosted and one with a local route.
// Recovery by id must never replace the token of the local server.
func TestHostedRecoveryKeepsLocalToken(t *testing.T) {
	const recovered = "synthetic-recovered-operator"
	for _, hostedName := range []string{"another", "zulu", ""} {
		t.Run("hosted-"+hostedName, func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.RequestURI() {
				case "POST /v1/accounts/" + connectionRouteID + ":recover":
					_, _ = w.Write([]byte(`{"account_id":"` + connectionRouteID + `","bootstrap_token":"synthetic-bootstrap","cell":{"endpoint":"` + server.URL + `"}}`))
				case "POST /v1/auth/bootstrap":
					_, _ = w.Write([]byte(`{"operator_token":"` + recovered + `"}`))
				default:
					t.Error("unexpected method or request URL")
				}
			}))
			t.Cleanup(server.Close)
			// Map order decides which name is seen first, so repeat the choice.
			for range 12 {
				connectionRouteTestNamedHome(t, "local-server", &local.Route{Kind: "local", Endpoint: server.URL})
				if hostedName != "" {
					if err := local.Save(hostedName, local.Account{ID: connectionRouteID}, connectionRouteOwner); err != nil {
						t.Fatal(err)
					}
				}
				stdout, _, code := capturePlanCLI(t, func() int {
					return run([]string{"account", "recover", "--endpoint", server.URL, "--id", connectionRouteID, "--code", "123456"})
				})
				if code != 0 {
					t.Fatalf("recovery by id ended with %d, want 0", code)
				}
				if _, _, token, err := local.Resolve("local-server"); err != nil || token != connectionRouteOwner {
					t.Fatal("recovery replaced the token of the local server")
				}
				if hostedName == "" {
					if stdout != recovered+"\n" {
						t.Fatal("the only copy of the recovered token was not printed")
					}
				} else if _, _, token, err := local.Resolve(hostedName); err != nil || token != recovered || stdout != "" {
					t.Fatal("recovery did not refresh the hosted name")
				}
			}
		})
	}
}

func TestHostedOperatorCloseRequiresConfirmation(t *testing.T) {
	connectionRouteTestHome(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unconfirmed close made an HTTP request")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return run([]string{"account", "close", "--account", connectionRouteAccount, "--endpoint", server.URL})
	})
	const want = "witself: closing " + connectionRouteID + " is permanent — its credentials will be revoked and the account will be retired.\n" +
		"    Nothing has changed yet; re-run with --yes to confirm.\n"
	if code != 2 || stdout != "" || stderr != want {
		t.Error("hosted close confirmation changed")
	}
}
