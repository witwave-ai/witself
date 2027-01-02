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
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

type acceptanceEndpointServer struct {
	url, subject, peer string
	requests, peers    atomic.Int32
}

func newAcceptanceEndpointServer(t *testing.T, cfg transcriptcapture.Config) *acceptanceEndpointServer {
	t.Helper()
	s := &acceptanceEndpointServer{subject: rand.Text(), peer: rand.Text()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.URL.Path == "/v1/version" {
			_, _ = w.Write([]byte(`{"schema_version":"witself.v0","version":"v0.0.1","commit":"0123456789abcdef0123456789abcdef01234567","date":"2026-01-01T00:00:00Z"}`))
			return
		}
		identity := client.SelfIdentity{AccountID: cfg.AccountID, RealmID: "realm_test", RealmName: cfg.Realm}
		switch r.Header.Get("Authorization") {
		case "Bearer " + s.subject:
			identity.AgentID, identity.AgentName = cfg.AgentID, cfg.AgentName
		case "Bearer " + s.peer:
			s.peers.Add(1)
			identity.AgentID, identity.AgentName = "agt_peer", "peer"
		default:
			t.Error("server received a foreign credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/self":
			_ = json.NewEncoder(w).Encode(client.SelfDigest{SchemaVersion: "witself.v0", Identity: identity})
		case "/v1/transcripts":
			_, _ = w.Write([]byte(`{"transcripts":[]}`))
		default:
			_, _ = w.Write([]byte(`{"memory":{"id":"mem_test"},"fact":{"id":"fct_test"},"request":{"id":"mcr_test"}}`))
		}
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func TestAcceptancePeerFileEndpoint(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv(fakeGenericLogEnv, filepath.Join(t.TempDir(), "invocations.jsonl"))
	t.Setenv("WITSELF_ACCOUNT", "")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	routed, hosted := newAcceptanceEndpointServer(t, cfg), newAcceptanceEndpointServer(t, cfg)
	connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) { return "hosted", hosted.url, nil })
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: &local.Route{Kind: "local", Endpoint: routed.url}}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, routed.subject)
	mustRun := func(t *testing.T, args ...string) {
		t.Helper()
		if _, stderr, code := capturePlanCLI(t, func() int { return run(args) }); code != 0 {
			t.Fatalf("%s exit %d: %s", args[0], code, stderr)
		}
	}
	mustRun(t, "install", cfg.Runtime, "--user-hooks")
	peerFile := filepath.Join(f.witselfHome, "peer")
	if err := os.WriteFile(peerFile, []byte(routed.peer), 0600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(f.witselfHome, "acceptance.json")
	prepare := []string{"memory", "acceptance", "prepare", "--runtime", cfg.Runtime, "--state", statePath}
	verify := []string{"memory", "acceptance", "verify", "--state", statePath, "--wait", "0s"}
	mustRun(t, append(prepare, "--peer-agent", "peer", "--peer-token-file", peerFile, "--rehearsal")...)
	if routed.peers.Load() == 0 || hosted.requests.Load() != 0 {
		t.Fatal("preparation did not use the local server exclusively")
	}

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	const field = "peer_token_endpoint"
	if string(state[field]) != `"`+routed.url+`"` {
		t.Error("prepared state did not record the subject endpoint")
	}
	writeState := func() {
		t.Helper()
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(t *testing.T, args []string) {
		t.Helper()
		before := routed.requests.Load()
		defer assertHomeUnchanged(t, f.root)()
		_, stderr, code := capturePlanCLI(t, func() int { return run(args) })
		if got := hosted.requests.Load(); got != 0 || routed.requests.Load() != before {
			t.Errorf("refusal made %d hosted and %d local requests", got, routed.requests.Load()-before)
		}
		if code == 0 || !strings.Contains(stderr, "witself memory acceptance prepare") {
			t.Error("missing refusal with prepare advice")
		}
	}

	t.Run("equivalent", func(t *testing.T) {
		state[field] = json.RawMessage(`"` + routed.url + `/"`)
		writeState()
		peers := routed.peers.Load()
		mustRun(t, prepare...)
		if routed.peers.Load() != peers+1 {
			t.Error("equivalent endpoint did not reach peer")
		}
	})
	t.Run("legacy", func(t *testing.T) {
		delete(state, field)
		writeState()
		refuse(t, verify)
		refuse(t, prepare)
	})
	if err := os.WriteFile(statePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, hosted.subject)
	mustRun(t, "account", "route", "clear", cfg.Account)
	t.Run("cleared", func(t *testing.T) {
		refuse(t, verify)
		refuse(t, prepare)
	})
	if err := os.Remove(peerFile); err != nil {
		t.Fatal(err)
	}
	t.Run("missing-file", func(t *testing.T) {
		refuse(t, verify)
		// Exercise the peer reader itself, independently of the earlier
		// subject check. A file read would fail with a missing-file error.
		subject := agentConnection{Endpoint: hosted.url}
		for _, prepared := range []string{"", routed.url} {
			unchanged := assertHomeUnchanged(t, f.root)
			_, _, err := acceptancePeerConnection(t.Context(), subject, cfg.Account, cfg.Realm, "peer", peerFile, prepared)
			unchanged()
			if err == nil || !strings.Contains(err.Error(), "witself memory acceptance prepare") {
				t.Error("peer reader did not reject a stale destination before reading the file")
			}
		}
	})
}
