package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

// Both servers can report the same account ID. Only the hosted directory
// determines whether the new credential belongs under the local name.
func TestHostedTokenCreateDestination(t *testing.T) {
	for _, kind := range []string{"agent", "operator"} {
		for _, dest := range []string{"stdout", "out", "saved-out", "matching"} {
			t.Run(kind+"/"+dest, func(t *testing.T) {
				connectionRouteTestHome(t, nil)
				fresh := rand.Text()
				other := fileOwnerServer(t, fresh)
				var requests atomic.Int32
				issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					switch r.URL.Path {
					case "/v1/agents/agt_fresh/tokens", "/v1/operators/self/tokens":
						w.WriteHeader(http.StatusCreated)
						_ = json.NewEncoder(w).Encode(map[string]string{"agent_token": fresh, "operator_token": fresh})
					case "/v1/self":
						_ = json.NewEncoder(w).Encode(client.SelfDigest{SchemaVersion: "witself.v0", Identity: client.SelfIdentity{
							AccountID: connectionRouteID, RealmID: "realm_guard", RealmName: "default", AgentID: "agt_fresh", AgentName: "fresh",
						}})
					default:
						t.Error("unexpected request to issuer")
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				t.Cleanup(issuer.Close)
				hosted := other.url
				if dest == "matching" {
					hosted = issuer.URL
				}
				connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
					return "hosted", hosted, nil
				})
				args := []string{"create", "--account", connectionRouteAccount, "--endpoint", issuer.URL + "/"}
				saved, err := local.AgentTokenPath(connectionRouteAccount, "default", "fresh")
				if err != nil {
					t.Fatal(err)
				}
				if kind == "agent" {
					args = append(args, "--agent", "agt_fresh")
				} else {
					args = append(args, "--operator", "--name", "spare")
					saved = managedOperatorTokenPath(connectionRouteAccount, "spare")
				}
				out := saved
				if dest == "out" {
					out = filepath.Join(t.TempDir(), "new")
				}
				if dest == "out" || dest == "saved-out" {
					args = append(args, "--out", out)
				}

				unchanged := assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))
				stdout, stderr, code := capturePlanCLI(t, func() int { return tokenCmd(args) })
				if dest != "matching" {
					unchanged()
					if kind == "agent" {
						// A later command must not forward the new credential to the hosted server.
						_, _, _ = capturePlanCLI(t, func() int {
							return selfShow([]string{"--account", connectionRouteAccount, "--agent", "fresh"})
						})
					}
				}
				if n := other.requests.Load(); n != 0 {
					t.Errorf("wrong server received %d requests", n)
				}
				if dest == "saved-out" {
					if code != 1 || stdout != "" || !strings.Contains(stderr, "witself token create with --out FILE") || !strings.Contains(stderr, connectionRouteAccount) || requests.Load() != 0 {
						t.Errorf("expected refusal before minting, exit %d, requests %d", code, requests.Load())
					}
					return
				}
				wantRequests := int32(1)
				if dest == "matching" && kind == "agent" {
					wantRequests++
				}
				if code != 0 || requests.Load() != wantRequests {
					t.Errorf("exit %d, issuer requests %d, want success with %d requests", code, requests.Load(), wantRequests)
				}
				if dest == "stdout" {
					if stdout != fresh+"\n" {
						t.Error("expected the new credential once on stdout")
					}
				} else if data, err := os.ReadFile(out); err != nil || strings.TrimSpace(string(data)) != fresh || stdout != "" {
					t.Error("expected the new credential only at its selected destination")
				}
			})
		}
	}
}
