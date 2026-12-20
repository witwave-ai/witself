package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

func TestMCPCuratorTokenFileAdvice(t *testing.T) {
	cfg := offlineReadMCPConfig(t)
	cfg.Account = "curator"
	saveOverrideIntegration(t, cfg)
	operator, curator := rand.Text(), rand.Text()
	var created, preflight, foreign atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		foreign.Add(1)
	}))
	defer other.Close()
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/agents/" + cfg.AgentID + "/curator-tokens":
			created.Add(1)
			var body struct {
				Profile string `json:"access_profile"`
			}
			if r.Header.Get("Authorization") != "Bearer "+operator || json.NewDecoder(r.Body).Decode(&body) != nil || body.Profile != mcpProfileCuratorPreview {
				t.Error("wrong operator or profile for curator token creation")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(client.CuratorTokenResult{
				AgentToken: curator, TokenID: "tok_curator", AgentID: cfg.AgentID, AgentName: cfg.AgentName,
				AccessProfile: body.Profile, ExpiresAt: time.Now().Add(30 * time.Minute),
			})
		case "/v1/memory-curation-preflight":
			preflight.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+curator {
				t.Error("preflight did not use the newly issued credential")
			}
			_ = json.NewEncoder(w).Encode(client.MemoryCurationPreflight{
				Principal: client.MemoryCurationPreflightPrincipal{
					AccountID: cfg.AccountID, RealmID: cfg.RealmID, AgentID: cfg.AgentID, AgentName: cfg.AgentName,
				},
				Credential: client.MemoryCurationPreflightCredential{AccessProfile: mcpProfileCuratorPreview},
			})
		default:
			t.Error("unexpected request to issuer")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer issuer.Close()
	offlineReadMCPIsolation(t, issuer.URL, other.URL)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: &local.Route{Kind: "local", Endpoint: issuer.URL}}, operator); err != nil {
		t.Fatal(err)
	}
	owner := cfg
	owner.Account = "other"
	if err := local.Save(owner.Account, local.Account{ID: "acc_other", Route: &local.Route{Kind: "local", Endpoint: other.URL}}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	managed := writeGuardAgent(t, owner, rand.Text())
	home, err := local.Home()
	if err != nil {
		t.Fatal(err)
	}
	unchanged := assertHomeUnchanged(t, filepath.Dir(home))
	stderr, code := serveWithCuratorFile(t, cfg.Runtime, managed)
	unchanged()
	if code != 1 || created.Load() != 0 || preflight.Load() != 0 || foreign.Load() != 0 {
		t.Fatal("expected refusal before any requests")
	}
	advice, example, ok := strings.Cut(stderr, "witself token create ")
	if !ok || !strings.Contains(advice, "separate curator token") || !strings.Contains(advice, "outside the saved-account folders") ||
		!strings.Contains(advice, "--token-file FILE") || strings.Contains(advice, "omit --token-file") ||
		!strings.Contains(example, "--profile curator-preview") || !strings.Contains(example, "--out FILE") {
		t.Fatal("expected directions to create and pass a separate curator-preview file")
	}

	file := filepath.Join(t.TempDir(), "curator")
	args := strings.Fields(example)
	for i, arg := range args {
		switch arg {
		case "ACCOUNT":
			args[i] = cfg.Account
		case "AGENT_ID":
			args[i] = cfg.AgentID
		case "FILE":
			args[i] = file
		}
	}
	_, _, code = captureIntegrationsCLI(t, func() int { return tokenCreate(args) })
	if code != 0 || created.Load() != 1 || preflight.Load() != 0 || foreign.Load() != 0 {
		t.Fatal("the suggested token create command failed")
	}
	_, code = serveWithCuratorFile(t, cfg.Runtime, file)
	if code != 0 || created.Load() != 1 || preflight.Load() != 1 || foreign.Load() != 0 {
		t.Fatal("expected one curator preflight at the issuer")
	}
}
