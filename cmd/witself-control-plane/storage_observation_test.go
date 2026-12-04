package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/blob/blobtest"
	"github.com/witwave-ai/witself/internal/cpserver"
)

// TestPlanLifecycleTickCarriesTheStorageClientsCounts: the control plane hands
// its registry's storage client to the tick, so the acknowledgement carries
// that client's counts, equal to the requests the store saw. Every server is
// on loopback.
func TestPlanLifecycleTickCarriesTheStorageClientsCounts(t *testing.T) {
	store := blobtest.New(t)
	target, err := url.Parse(store.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var seen atomic.Uint64
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)

	internal := "tick-" + t.Name()
	t.Setenv("WITSELF_CP_PLAN_LIFECYCLE_ENABLED", "true")
	t.Setenv("WITSELF_CP_BRIDGE_URL", "https://bridge.example.invalid")
	t.Setenv("WITSELF_CP_BRIDGE_TOKEN", internal)
	t.Setenv("WITSELF_CP_BILLING_PROVIDER", "")
	t.Setenv("WITSELF_CP_R2_ENDPOINT", front.URL)
	t.Setenv("WITSELF_CP_R2_BUCKET", "b")
	t.Setenv("WITSELF_CP_R2_ACCESS_KEY", "test-ak")
	t.Setenv("WITSELF_CP_R2_SECRET_KEY", "test-sk")
	mux := http.NewServeMux()
	if err := setupBilling(context.Background(), mux); err != nil {
		t.Fatalf("providerless setup = %v", err)
	}

	for tick := 1; tick <= 2; tick++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/plan-lifecycle:tick", strings.NewReader(`{"account_ids":[]}`))
		req.Header.Set("Authorization", "Bearer "+internal)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("tick %d = %d", tick, rec.Code)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if _, present := doc["stripe_observation"]; present {
			t.Fatalf("tick %d: a providerless control plane sent stripe_observation", tick)
		}
		raw, present := doc["storage_observation"]
		if !present {
			t.Fatalf("tick %d: the acknowledgement lacks storage_observation", tick)
		}
		var observation cpserver.StorageObservation
		if err := json.Unmarshal(raw, &observation); err != nil {
			t.Fatal(err)
		}
		requests := seen.Load()
		if requests == 0 {
			t.Fatalf("tick %d: the store saw no request; the test proves nothing", tick)
		}
		want := cpserver.StorageObservation{SchemaVersion: 1, Requests: requests, ObservedAt: observation.ObservedAt}
		if observation != want || observation.ObservedAt.IsZero() {
			t.Fatalf("tick %d: storage_observation = %+v, want %d requests and nothing else", tick, observation, requests)
		}
	}
}
