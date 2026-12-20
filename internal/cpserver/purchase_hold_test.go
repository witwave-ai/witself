package cpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/billing"
	"github.com/witwave-ai/witself/internal/billing/fake"
	"github.com/witwave-ai/witself/internal/billing/lifecycle"
	"github.com/witwave-ai/witself/internal/plans"
)

// newPurchaseHoldMux mounts the control-plane routes over a MemStore and the
// interactive fake, with the new-purchases hold set as given. Requests are
// served in-process; nothing listens.
func newPurchaseHoldMux(t *testing.T, held bool) (*http.ServeMux, *lifecycle.MemStore) {
	t.Helper()
	catalog, err := plans.Load()
	if err != nil {
		t.Fatalf("plans.Load: %v", err)
	}
	ck := &clock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	providers := map[string]billing.Provider{
		"fake": fake.New(fake.Config{Prices: catalog.Prices(), Interactive: true, Now: ck.now}),
	}
	store := lifecycle.NewMemStore()
	manager, err := lifecycle.NewManager(lifecycle.Config{
		Catalog: catalog, Providers: providers, Default: "fake",
		Store: store, Applier: noopApplier{}, Now: ck.now,
		NewPurchasesHeld: held,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	mux := http.NewServeMux()
	if err := Register(mux, Config{
		Manager: manager, Catalog: catalog, Providers: providers,
		Authenticate: func(
			_ context.Context, _, _ string, permission AccountPermission,
		) (AccountAccess, bool, error) {
			return AccountAccess{ActorID: "opr_owner", Role: "account_owner", Permission: permission}, true, nil
		},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return mux, store
}

func purchaseHoldCall(
	t *testing.T,
	mux *http.ServeMux,
	path, body, idempotencyKey string,
) (int, http.Header, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer hold-fixture")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Witself-Email", "s@example.com")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return rec.Code, rec.Header(), doc
}

const (
	purchaseHoldPreviewBody = `{"operation":"plan_upgrade","plan":"standard","reason":"Move to Professional"}`
	purchaseHoldApplyBody   = `{"plan":"standard","reason":"Move to Professional","confirmed":true}`
)

// plan:upgrade refused by the hold is a 403 with its own exact code and
// text; billing:preview stays a 200 that reports the hold among violations.
func TestPurchaseHoldHTTPRefusesUpgradeAndReportsPreview(t *testing.T) {
	mux, store := newPurchaseHoldMux(t, true)

	status, header, doc := purchaseHoldCall(t, mux,
		"/v1/accounts/acct_1/plan:upgrade", purchaseHoldApplyBody, "http-hold-upgrade-0001")
	if status != http.StatusForbidden {
		t.Fatalf("held plan:upgrade status = %d %v; want 403", status, doc)
	}
	want := map[string]any{
		"schema_version": "witself.v0",
		"code":           "new_purchases_held",
		"error":          lifecycle.NewPurchasesHeldMessage,
		"retryable":      false,
	}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("held plan:upgrade body = %v; want exactly %v", doc, want)
	}
	if got := header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("held plan:upgrade content type = %q; want application/json", got)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("held plan:upgrade cache control = %q; want no-store", got)
	}
	if records, err := store.List(context.Background()); err != nil || len(records) != 0 {
		t.Fatalf("held plan:upgrade records = %+v, %v; want none", records, err)
	}

	status, _, doc = purchaseHoldCall(t, mux,
		"/v1/accounts/acct_1/billing:preview", purchaseHoldPreviewBody, "")
	if status != http.StatusOK || doc["allowed"] != false ||
		doc["operation"] != "plan_upgrade" || doc["plan"] != "standard" {
		t.Fatalf("held billing:preview = %d %v; want 200 and allowed false", status, doc)
	}
	if !reflect.DeepEqual(doc["violations"], []any{lifecycle.NewPurchasesHeldMessage}) {
		t.Fatalf("held billing:preview violations = %v; want the hold text", doc["violations"])
	}
}

// With the hold off, both routes answer as without the setting.
func TestPurchaseHoldHTTPOffAnswersAsToday(t *testing.T) {
	mux, _ := newPurchaseHoldMux(t, false)

	status, _, doc := purchaseHoldCall(t, mux,
		"/v1/accounts/acct_1/billing:preview", purchaseHoldPreviewBody, "")
	if status != http.StatusOK || doc["allowed"] != true ||
		!reflect.DeepEqual(doc["violations"], []any{}) {
		t.Fatalf("hold-off billing:preview = %d %v; want allowed with no violations", status, doc)
	}

	status, _, doc = purchaseHoldCall(t, mux,
		"/v1/accounts/acct_1/plan:upgrade", purchaseHoldApplyBody, "http-hold-upgrade-0002")
	if status != http.StatusOK || doc["kind"] != "action" || doc["url"] == nil ||
		doc["operation"] != "plan_upgrade" || doc["replayed"] != false {
		t.Fatalf("hold-off plan:upgrade = %d %v; want the checkout action", status, doc)
	}
}

// The mapping alone: the sentinel never falls into the generic refusal (409)
// or failure (500) branches.
func TestPurchaseHoldManagerErrorMapping(t *testing.T) {
	rec := httptest.NewRecorder()
	writeBillingMutationManagerError(rec, lifecycle.ErrNewPurchasesHeld)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mapped status = %d; want 403", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["code"] != "new_purchases_held" || doc["error"] != lifecycle.NewPurchasesHeldMessage ||
		doc["retryable"] != false || doc["schema_version"] != "witself.v0" || len(doc) != 4 {
		t.Fatalf("mapped body = %v; want the new_purchases_held document", doc)
	}
}
