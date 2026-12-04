package cpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/billing"
	"github.com/witwave-ai/witself/internal/billing/fake"
	"github.com/witwave-ai/witself/internal/billing/lifecycle"
	"github.com/witwave-ai/witself/internal/blob"
	"github.com/witwave-ai/witself/internal/plans"
)

// storageFixtureCounts has a distinct value in every count, so a count sent
// under another name cannot match the contract fixture.
var storageFixtureCounts = blob.Counts{
	Requests:             28,
	RetriesNotSent:       3,
	RetriesNoResponse:    2,
	FailuresExhausted:    1,
	FailuresWriteUnknown: 4,
	FailuresCallerEnded:  5,
	FailuresOther:        6,
}

// TestStorageObservationV1ContractFixture: the Go side of the contract the
// Worker's tests read (internal/cpserver/testdata/storage-observation-v1.json).
func TestStorageObservationV1ContractFixture(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	got, err := json.Marshal(NewStorageObservation(storageFixtureCounts, now))
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/storage-observation-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may end the fixture's one line with CRLF.
	fixture = bytes.ReplaceAll(fixture, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(append(got, '\n'), fixture) {
		t.Fatalf("observation differs from the schema 1 contract fixture: %s", got)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(fixture, &doc); err != nil {
		t.Fatal(err)
	}
	keys := func(raw json.RawMessage) []string {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(m))
	}
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		want []string
	}{
		{"top level", fixture, []string{"attempt_retries", "observed_at", "request_failures", "requests", "schema_version"}},
		{"attempt_retries", doc["attempt_retries"], []string{"no_response", "not_sent"}},
		{"request_failures", doc["request_failures"], []string{"caller_ended", "exhausted", "other", "write_unknown"}},
	} {
		if got := keys(tc.raw); !slices.Equal(got, tc.want) {
			t.Errorf("%s keys = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
	// The observation time is the snapshot's own and always UTC.
	local := time.FixedZone("fixture", -7*60*60)
	if got := NewStorageObservation(blob.Counts{}, now.In(local)).ObservedAt; got != now || got.Location() != time.UTC {
		t.Errorf("observed_at = %v, want %v in UTC", got, now)
	}
}

// storageTickServer registers the routes for provider ("" or "stripe") with
// counts as the storage snapshot source (nil: no storage client), and returns
// a function that runs one authorized tick and returns its body.
func storageTickServer(t *testing.T, provider string, counts func() blob.Counts) (*PlanLifecycleObserver, func() []byte) {
	t.Helper()
	catalog, err := plans.Load()
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]billing.Provider{}
	if provider != "" {
		providers[provider] = fake.New(fake.Config{Prices: catalog.Prices()})
	}
	manager, err := lifecycle.NewManager(lifecycle.Config{
		Catalog: catalog, Providers: providers, Default: provider,
		Store: lifecycle.NewMemStore(), Applier: noopApplier{},
	})
	if err != nil {
		t.Fatal(err)
	}
	internal := "tick-" + t.Name()
	observer := NewPlanLifecycleObserver(provider != "")
	mux := http.NewServeMux()
	if err := Register(mux, Config{
		Manager: manager, Catalog: catalog, Providers: providers, LifecycleObserver: observer,
		Authenticate: func(context.Context, string, string, AccountPermission) (AccountAccess, bool, error) {
			return AccountAccess{}, false, nil
		},
		InternalAuthenticate: func(_ context.Context, presented string) (bool, error) { return presented == internal, nil },
		StorageCounts:        counts,
	}); err != nil {
		t.Fatal(err)
	}
	return observer, func() []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/plan-lifecycle:tick", strings.NewReader(`{"account_ids":[]}`))
		req.Header.Set("Authorization", "Bearer "+internal)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("tick = %d", rec.Code)
		}
		return rec.Body.Bytes()
	}
}

func decodeMembers(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestPlanLifecycleTickCarriesStorageObservation: with a storage snapshot
// source the acknowledgement carries storage_observation, taken at the end of
// the tick, with or without a payment provider; without one it carries none.
// Every field the acknowledgement had before keeps its exact bytes.
func TestPlanLifecycleTickCarriesStorageObservation(t *testing.T) {
	observedAt := regexp.MustCompile(`"observed_at":"[^"]*"`)
	for _, provider := range []string{"", "stripe"} {
		t.Run("provider="+provider, func(t *testing.T) {
			_, tickWithout := storageTickServer(t, provider, nil)
			var observer *PlanLifecycleObserver
			calls := 0
			observer, tickWith := storageTickServer(t, provider, func() blob.Counts {
				calls++
				if status := observer.Snapshot(); status.Running || status.Runs != uint64(calls) || status.LastCompletedAt == nil {
					t.Errorf("snapshot source called before the end of tick %d: %+v", calls, status)
				}
				counts := storageFixtureCounts
				counts.Requests += uint64(calls)
				return counts
			})
			for tick := 1; tick <= 2; tick++ {
				before := time.Now().UTC()
				with, without := decodeMembers(t, tickWith()), decodeMembers(t, tickWithout())
				after := time.Now().UTC()
				if calls != tick {
					t.Fatalf("snapshot source called %d times in %d ticks", calls, tick)
				}
				wantKeys := []string{"plan_lifecycle", "schema_version"}
				if provider == "stripe" {
					wantKeys = append(wantKeys, "stripe_observation")
				}
				gotWithout := slices.Sorted(maps.Keys(without))
				if !slices.Equal(gotWithout, wantKeys) {
					t.Fatalf("acknowledgement without a source has keys %v, want %v", gotWithout, wantKeys)
				}
				gotWith := slices.Sorted(maps.Keys(with))
				wantWith := append(slices.Clone(wantKeys), "storage_observation")
				slices.Sort(wantWith)
				if !slices.Equal(gotWith, wantWith) {
					t.Fatalf("acknowledgement with a source has keys %v, want %v", gotWith, wantWith)
				}
				for _, key := range wantKeys {
					a := observedAt.ReplaceAll(with[key], []byte(`"observed_at":""`))
					b := observedAt.ReplaceAll(without[key], []byte(`"observed_at":""`))
					if !bytes.Equal(a, b) {
						t.Errorf("%s changed beside storage_observation:\n with    %s\n without %s", key, with[key], without[key])
					}
				}
				if bytes.Contains(with["stripe_observation"], []byte("storage")) || bytes.Contains(with["plan_lifecycle"], []byte("storage")) {
					t.Errorf("storage counts were sent inside another field")
				}
				var got StorageObservation
				if err := json.Unmarshal(with["storage_observation"], &got); err != nil {
					t.Fatal(err)
				}
				want := NewStorageObservation(storageFixtureCounts, got.ObservedAt)
				want.Requests += uint64(tick)
				if got != want {
					t.Errorf("storage_observation = %+v, want %+v", got, want)
				}
				if got.ObservedAt.Before(before) || got.ObservedAt.After(after) || got.ObservedAt.Location() != time.UTC {
					t.Errorf("observed_at %v is not the tick's own time in UTC (%v to %v)", got.ObservedAt, before, after)
				}
			}
		})
	}
}

// TestStorageObservationNeedsAnAuthorizedTick: an unauthorized tick neither
// reads the counts nor carries them.
func TestStorageObservationNeedsAnAuthorizedTick(t *testing.T) {
	called := false
	catalog, err := plans.Load()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := lifecycle.NewManager(lifecycle.Config{
		Catalog: catalog, Store: lifecycle.NewMemStore(), Applier: noopApplier{},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := Register(mux, Config{
		Manager: manager, Catalog: catalog, LifecycleObserver: NewPlanLifecycleObserver(false),
		Authenticate: func(context.Context, string, string, AccountPermission) (AccountAccess, bool, error) {
			return AccountAccess{}, false, nil
		},
		InternalAuthenticate: func(context.Context, string) (bool, error) { return false, nil },
		StorageCounts:        func() blob.Counts { called = true; return storageFixtureCounts },
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/plan-lifecycle:tick", strings.NewReader(`{"account_ids":[]}`)))
	if rec.Code != http.StatusUnauthorized || called || strings.Contains(rec.Body.String(), "storage") {
		t.Fatalf("unauthorized tick = %d, counts read %v, body %q", rec.Code, called, rec.Body.String())
	}
}
