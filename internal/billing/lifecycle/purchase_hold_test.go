package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/billing"
	"github.com/witwave-ai/witself/internal/billing/fake"
	"github.com/witwave-ai/witself/internal/plans"
)

// holdCountingProvider counts every provider call by kind so a held purchase
// can prove it reached nothing. failFirstSubscribe makes the first
// SubscribeIdempotent commit at the fake and then lose its response, which
// leaves an exact receipt pending for a later retry.
type holdCountingProvider struct {
	*fake.Fake
	failFirstSubscribe bool

	mu     sync.Mutex
	calls  map[string]int
	failed bool
}

func (p *holdCountingProvider) count(kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls[kind]++
}

func (p *holdCountingProvider) snapshot() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]int, len(p.calls))
	for kind, n := range p.calls {
		out[kind] = n
	}
	return out
}

func (p *holdCountingProvider) EnsureCustomer(ctx context.Context, accountID, email string) (string, error) {
	p.count("customer")
	return p.Fake.EnsureCustomer(ctx, accountID, email)
}

func (p *holdCountingProvider) SetupLink(ctx context.Context, customerID string) (billing.Action, error) {
	p.count("setup")
	return p.Fake.SetupLink(ctx, customerID)
}

func (p *holdCountingProvider) SetupLinkIdempotent(ctx context.Context, customerID, operationID string) (billing.Action, error) {
	p.count("setup")
	return p.Fake.SetupLinkIdempotent(ctx, customerID, operationID)
}

func (p *holdCountingProvider) PortalLink(ctx context.Context, customerID string) (string, error) {
	p.count("portal")
	return p.Fake.PortalLink(ctx, customerID)
}

func (p *holdCountingProvider) Subscribe(ctx context.Context, customerID, plan string) (billing.Action, error) {
	p.count("subscribe")
	return p.Fake.Subscribe(ctx, customerID, plan)
}

func (p *holdCountingProvider) SubscribeIdempotent(
	ctx context.Context,
	customerID, plan, operationID string,
) (billing.Action, error) {
	p.count("subscribe")
	action, err := p.Fake.SubscribeIdempotent(ctx, customerID, plan, operationID)
	p.mu.Lock()
	lose := p.failFirstSubscribe && !p.failed
	if lose {
		p.failed = true
	}
	p.mu.Unlock()
	if err != nil {
		return billing.Action{}, err
	}
	if lose {
		return billing.Action{}, context.DeadlineExceeded
	}
	return action, nil
}

func (p *holdCountingProvider) ScheduleDowngrade(ctx context.Context, customerID, plan string) (time.Time, error) {
	p.count("downgrade")
	return p.Fake.ScheduleDowngrade(ctx, customerID, plan)
}

func (p *holdCountingProvider) ScheduleDowngradeIdempotent(
	ctx context.Context,
	customerID, plan, operationID string,
) (time.Time, error) {
	p.count("downgrade")
	return p.Fake.ScheduleDowngradeIdempotent(ctx, customerID, plan, operationID)
}

func (p *holdCountingProvider) ScheduleDowngradeExactIdempotent(
	ctx context.Context,
	customerID, plan, operationID string,
) (billing.ScheduledDowngrade, error) {
	p.count("downgrade")
	return p.Fake.ScheduleDowngradeExactIdempotent(ctx, customerID, plan, operationID)
}

func (p *holdCountingProvider) PrepareDowngrade(
	ctx context.Context,
	customerID, plan string,
) (billing.ScheduledDowngrade, error) {
	p.count("downgrade")
	return p.Fake.PrepareDowngrade(ctx, customerID, plan)
}

func (p *holdCountingProvider) SchedulePreparedDowngradeIdempotent(
	ctx context.Context,
	customerID, plan, operationID string,
	prepared billing.ScheduledDowngrade,
) (billing.ScheduledDowngrade, error) {
	p.count("downgrade")
	return p.Fake.SchedulePreparedDowngradeIdempotent(ctx, customerID, plan, operationID, prepared)
}

func (p *holdCountingProvider) CancelPending(ctx context.Context, customerID string) error {
	p.count("cancel")
	return p.Fake.CancelPending(ctx, customerID)
}

func (p *holdCountingProvider) CancelPendingIdempotent(ctx context.Context, customerID, operationID string) error {
	p.count("cancel")
	return p.Fake.CancelPendingIdempotent(ctx, customerID, operationID)
}

func (p *holdCountingProvider) CancelPendingObjectIdempotent(
	ctx context.Context,
	customerID string,
	target billing.PendingCancellation,
	operationID string,
) error {
	p.count("cancel")
	return p.Fake.CancelPendingObjectIdempotent(ctx, customerID, target, operationID)
}

func (p *holdCountingProvider) PaymentMethodOnFile(ctx context.Context, customerID string) (*billing.PaymentMethod, error) {
	p.count("read")
	return p.Fake.PaymentMethodOnFile(ctx, customerID)
}

func (p *holdCountingProvider) ListInvoices(ctx context.Context, customerID string) ([]billing.Invoice, error) {
	p.count("read")
	return p.Fake.ListInvoices(ctx, customerID)
}

func (p *holdCountingProvider) ListPayments(ctx context.Context, customerID string) ([]billing.Payment, error) {
	p.count("read")
	return p.Fake.ListPayments(ctx, customerID)
}

func (p *holdCountingProvider) NextCharge(ctx context.Context, customerID string) (*billing.UpcomingCharge, error) {
	p.count("read")
	return p.Fake.NextCharge(ctx, customerID)
}

// holdWorld is one hermetic billing world: a store, a counting provider and a
// clock that any number of managers share, so a test can create state with
// the hold off and then act on it with the hold on, exactly as a restart with
// a new setting would.
type holdWorld struct {
	t        *testing.T
	catalog  *plans.Catalog
	clock    *clock
	store    *MemStore
	fake     *fake.Fake
	provider *holdCountingProvider
}

func newHoldWorld(t *testing.T, interactive, failFirstSubscribe bool) *holdWorld {
	t.Helper()
	catalog, err := plans.Load()
	if err != nil {
		t.Fatal(err)
	}
	ck := &clock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	base := fake.New(fake.Config{
		Prices: catalog.Prices(), Interactive: interactive, Now: ck.now,
	})
	return &holdWorld{
		t: t, catalog: catalog, clock: ck, store: NewMemStore(), fake: base,
		provider: &holdCountingProvider{
			Fake: base, failFirstSubscribe: failFirstSubscribe,
			calls: map[string]int{},
		},
	}
}

func (w *holdWorld) manager(held bool) *Manager {
	w.t.Helper()
	return w.managerWith(held, w.provider)
}

// managerWith is manager with another provider registered under the same
// name, for a row that needs a capability the counting provider lacks.
func (w *holdWorld) managerWith(held bool, provider billing.Provider) *Manager {
	w.t.Helper()
	manager, err := NewManager(Config{
		Catalog:          w.catalog,
		Providers:        map[string]billing.Provider{"fake": provider},
		Default:          "fake",
		Store:            w.store,
		Applier:          &recApplier{},
		Now:              w.clock.now,
		NewPurchasesHeld: held,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return manager
}

func (w *holdWorld) record(accountID string) Record {
	w.t.Helper()
	r, ok, err := w.store.Get(context.Background(), accountID)
	if err != nil || !ok {
		w.t.Fatalf("record %s ok=%v err=%v", accountID, ok, err)
	}
	return r
}

var holdActor = BillingActor{ID: "usr_owner_hold", Role: "owner"}

func holdUpgrade(plan, key string) BillingMutationCommand {
	return BillingMutationCommand{
		Operation: BillingMutationUpgrade, Plan: plan,
		Reason: "Change the hosted plan", Confirmed: true, IdempotencyKey: key,
	}
}

func holdPreview(operation BillingMutationOperation, plan string) BillingMutationCommand {
	return BillingMutationCommand{
		Operation: operation, Plan: plan, Reason: "Change the hosted plan",
	}
}

// holdErr is a comparable projection of an error: its text and the sentinels
// the HTTP layer branches on.
type holdErr struct {
	Text    string
	Refusal bool
	Held    bool
}

func projectHoldErr(err error) holdErr {
	if err == nil {
		return holdErr{}
	}
	return holdErr{
		Text:    err.Error(),
		Refusal: errors.Is(err, ErrRefusal),
		Held:    errors.Is(err, ErrNewPurchasesHeld),
	}
}

// requireHoldOffEqualsOn runs the same scenario in two fresh worlds, one acting
// with the hold off and one with it on, and requires identical observations.
func requireHoldOffEqualsOn[T any](t *testing.T, label string, scenario func(held bool) T) T {
	t.Helper()
	off := scenario(false)
	on := scenario(true)
	if !reflect.DeepEqual(off, on) {
		t.Fatalf("%s: hold on differs from hold off\noff: %+v\non:  %+v", label, off, on)
	}
	return on
}

// With the field explicitly false, a self-serve upgrade from the free
// plan previews as allowed and executes exactly as without the setting.
func TestNewPurchasesHeldFalseKeepsSelfServeUpgrade(t *testing.T) {
	ctx := context.Background()
	w := newHoldWorld(t, false, false)
	manager := w.manager(false)
	preview, err := manager.PreviewBillingMutation(ctx, "acct_hold_off", "owner@example.com",
		holdPreview(BillingMutationUpgrade, "standard"))
	if err != nil || !preview.Allowed || len(preview.Violations) != 0 ||
		preview.approval.ExecutionClass != BillingMutationExecutionUpgradeSelfServe ||
		preview.purchaseHeld {
		t.Fatalf("hold-off preview = %+v, %v; want an allowed self-serve approval", preview, err)
	}
	execution, err := manager.ExecuteBillingMutation(ctx, "acct_hold_off", "owner@example.com",
		holdActor, holdUpgrade("standard", "hold-off-upgrade-0001"))
	if err != nil || execution.Outcome.Kind != "done" || execution.Outcome.Plan != "standard" {
		t.Fatalf("hold-off upgrade = %+v, %v; want done on standard", execution, err)
	}
	if calls := w.provider.snapshot(); calls["customer"] != 1 || calls["subscribe"] != 1 {
		t.Fatalf("hold-off provider calls = %v; want one customer and one subscribe", calls)
	}
	if r := w.record("acct_hold_off"); r.Entitled != "standard" || r.Pending != nil {
		t.Fatalf("hold-off record = %+v; want entitled standard, nothing pending", r)
	}
}

// The hold turns the self-serve preview into exactly one violation, the
// constant text, with no approval and no effect.
func TestNewPurchasesHeldPreviewRefusesSelfServeUpgrade(t *testing.T) {
	ctx := context.Background()
	w := newHoldWorld(t, true, false)
	preview, err := w.manager(true).PreviewBillingMutation(ctx, "acct_hold_preview",
		"owner@example.com", holdPreview(BillingMutationUpgrade, "standard"))
	if err != nil {
		t.Fatalf("held preview error = %v; want a refused preview", err)
	}
	if preview.Allowed {
		t.Fatalf("held preview allowed = true; want false: %+v", preview)
	}
	if !reflect.DeepEqual(preview.Violations, []string{NewPurchasesHeldMessage}) {
		t.Fatalf("held preview violations = %q; want exactly the hold text", preview.Violations)
	}
	if preview.approval != (billingMutationApproval{}) || !preview.purchaseHeld ||
		len(preview.Effects) != 0 {
		t.Fatalf("held preview = %+v; want no approval, no effect, and the hold marked", preview)
	}
	if calls := w.provider.snapshot(); len(calls) != 0 {
		t.Fatalf("held preview provider calls = %v; want none", calls)
	}
}

// Executing a self-serve purchase under the hold returns the sentinel
// with no receipt, no account claim, no record change and no provider call.
func TestNewPurchasesHeldExecuteRefusesBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	for _, interactive := range []bool{false, true} {
		w := newHoldWorld(t, interactive, false)
		manager := w.manager(true)
		command := holdUpgrade("standard", "held-upgrade-key-0001")
		_, err := manager.ExecuteBillingMutation(ctx, "acct_hold_exec", "owner@example.com",
			holdActor, command)
		if !errors.Is(err, ErrNewPurchasesHeld) {
			t.Fatalf("interactive=%v held execute error = %v; want ErrNewPurchasesHeld", interactive, err)
		}
		if calls := w.provider.snapshot(); len(calls) != 0 {
			t.Fatalf("interactive=%v held execute provider calls = %v; want none of any kind", interactive, calls)
		}
		operationID := billingMutationOperationID("acct_hold_exec", command.IdempotencyKey)
		if _, ok, err := w.store.GetBillingMutation(ctx, operationID); err != nil || ok {
			t.Fatalf("interactive=%v held execute receipt exists=%v err=%v; want none", interactive, ok, err)
		}
		if lane, ok, err := w.store.GetBillingMutationAccount(ctx, "acct_hold_exec"); err != nil || ok {
			t.Fatalf("interactive=%v held execute account claim = %+v exists=%v err=%v; want none",
				interactive, lane, ok, err)
		}
		if records, err := w.store.List(ctx); err != nil || len(records) != 0 {
			t.Fatalf("interactive=%v held execute records = %+v, %v; want none (no pending change)",
				interactive, records, err)
		}
		pending, err := w.store.PendingBillingMutations(ctx, billingMutationPendingShardCount)
		if err != nil || pending.Scanned != 0 || len(pending.Receipts) != 0 {
			t.Fatalf("interactive=%v held execute pending index = %+v, %v; want empty", interactive, pending, err)
		}
	}

	// An account that already holds a record (here: a billing customer from a
	// payment-method setup) keeps that record byte-for-byte.
	w := newHoldWorld(t, false, false)
	manager := w.manager(true)
	if _, err := manager.ExecuteBillingMutation(ctx, "acct_hold_existing", "owner@example.com",
		holdActor, BillingMutationCommand{
			Operation: BillingMutationSetup, Reason: "Add a card", Confirmed: true,
			IdempotencyKey: "held-setup-key-00001",
		}); err != nil {
		t.Fatalf("setup under hold = %v; want success", err)
	}
	before := w.record("acct_hold_existing")
	callsBefore := w.provider.snapshot()
	_, err := manager.ExecuteBillingMutation(ctx, "acct_hold_existing", "owner@example.com",
		holdActor, holdUpgrade("standard", "held-upgrade-key-0002"))
	if !errors.Is(err, ErrNewPurchasesHeld) {
		t.Fatalf("held execute on an existing record error = %v; want ErrNewPurchasesHeld", err)
	}
	if after := w.record("acct_hold_existing"); !reflect.DeepEqual(before, after) || after.Pending != nil {
		t.Fatalf("held execute changed the record\nbefore: %+v\nafter:  %+v", before, after)
	}
	if calls := w.provider.snapshot(); !reflect.DeepEqual(callsBefore, calls) {
		t.Fatalf("held execute provider calls = %v; want unchanged from %v", calls, callsBefore)
	}
}

type holdPrecedenceObservation struct {
	Preview   BillingMutationPreview
	PreviewE  holdErr
	Execution BillingMutationExecution
	ExecuteE  holdErr
	Pending   *Pending
	Entitled  string
	Calls     map[string]int
}

// Every case the preview decides before the self-serve purchase reads
// exactly as without the hold, and never as the hold.
func TestNewPurchasesHeldKeepsEarlierUpgradeCases(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		onPlan   string // "" stays on the free plan
		target   string
		wantText string
		check    func(t *testing.T, got holdPrecedenceObservation)
	}{
		{name: "unknown plan", target: "platinum", wantText: `unknown plan "platinum"`},
		{name: "already on the plan", target: "free", wantText: "already on the free plan"},
		{name: "already on a paid plan", onPlan: "standard", target: "standard",
			wantText: "already on the standard plan"},
		{name: "not an upgrade", onPlan: "standard", target: "free",
			wantText: "free is not an upgrade from standard"},
		{name: "plan not available", target: "enterprise", check: func(t *testing.T, got holdPrecedenceObservation) {
			if !got.Preview.Allowed ||
				got.Preview.approval.ExecutionClass != BillingMutationExecutionUpgradeContact ||
				got.ExecuteE != (holdErr{}) || got.Execution.Outcome.Kind != "contact" ||
				got.Pending == nil || got.Pending.Kind != PendingContact || got.Pending.Plan != "enterprise" {
				t.Fatalf("contact path under the hold = %+v; want the contact request recorded", got)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := requireHoldOffEqualsOn(t, tc.name, func(held bool) holdPrecedenceObservation {
				w := newHoldWorld(t, false, false)
				if tc.onPlan != "" {
					if _, err := w.manager(false).ExecuteBillingMutation(ctx, "acct_hold_order",
						"owner@example.com", holdActor, holdUpgrade(tc.onPlan, "seed-upgrade-key-0001")); err != nil {
						t.Fatalf("seed upgrade to %s: %v", tc.onPlan, err)
					}
				}
				manager := w.manager(held)
				preview, previewErr := manager.PreviewBillingMutation(ctx, "acct_hold_order",
					"owner@example.com", holdPreview(BillingMutationUpgrade, tc.target))
				execution, executeErr := manager.ExecuteBillingMutation(ctx, "acct_hold_order",
					"owner@example.com", holdActor, holdUpgrade(tc.target, "order-upgrade-key-0001"))
				out := holdPrecedenceObservation{
					Preview: preview, PreviewE: projectHoldErr(previewErr),
					Execution: execution, ExecuteE: projectHoldErr(executeErr),
					Entitled: plans.Free, Calls: w.provider.snapshot(),
				}
				if r, ok, err := w.store.Get(ctx, "acct_hold_order"); err != nil {
					t.Fatal(err)
				} else if ok {
					out.Pending, out.Entitled = r.Pending, r.Entitled
				}
				return out
			})
			for _, text := range append(append([]string{}, got.Preview.Violations...), got.ExecuteE.Text) {
				if strings.Contains(text, NewPurchasesHeldMessage) {
					t.Fatalf("%s reads as the hold: %+v", tc.name, got)
				}
			}
			if got.ExecuteE.Held || got.Preview.purchaseHeld {
				t.Fatalf("%s was classified as held: %+v", tc.name, got)
			}
			if tc.wantText != "" {
				if got.Preview.Allowed || !reflect.DeepEqual(got.Preview.Violations, []string{tc.wantText}) ||
					!got.ExecuteE.Refusal || !strings.HasSuffix(got.ExecuteE.Text, ": "+tc.wantText) {
					t.Fatalf("%s under the hold = %+v; want the refusal %q", tc.name, got, tc.wantText)
				}
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

type holdRetryObservation struct {
	Execution BillingMutationExecution
	Err       holdErr
	Status    BillingMutationStatus
	Result    *BillingMutationResult
	Calls     map[string]int
	Entitled  string
	Pending   *Pending
}

// A receipt stored before the hold is retried exactly as without it.
func TestNewPurchasesHeldLeavesStoredReceiptRetry(t *testing.T) {
	ctx := context.Background()
	got := requireHoldOffEqualsOn(t, "stored receipt retry", func(held bool) holdRetryObservation {
		w := newHoldWorld(t, true, true)
		command := holdUpgrade("standard", "pending-upgrade-key-0001")
		if _, err := w.manager(false).ExecuteBillingMutation(ctx, "acct_hold_retry",
			"owner@example.com", holdActor, command); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("first upgrade error = %v; want the lost provider response", err)
		}
		operationID := billingMutationOperationID("acct_hold_retry", command.IdempotencyKey)
		if stored, ok, err := w.store.GetBillingMutation(ctx, operationID); err != nil || !ok ||
			stored.Status != BillingMutationPending {
			t.Fatalf("receipt before the hold = %+v ok=%v err=%v; want pending", stored, ok, err)
		}
		w.clock.t = w.clock.t.Add(time.Minute)
		execution, err := w.manager(held).ExecuteBillingMutation(ctx, "acct_hold_retry",
			"owner@example.com", holdActor, command)
		stored, _, getErr := w.store.GetBillingMutation(ctx, operationID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		r := w.record("acct_hold_retry")
		return holdRetryObservation{
			Execution: execution, Err: projectHoldErr(err),
			Status: stored.Status, Result: stored.Result, Calls: w.provider.snapshot(),
			Entitled: r.Entitled, Pending: r.Pending,
		}
	})
	if got.Err != (holdErr{}) || got.Execution.Outcome.Kind != "action" ||
		got.Status != BillingMutationCompleted || got.Calls["subscribe"] != 2 {
		t.Fatalf("stored receipt retry under the hold = %+v; want the completed checkout action", got)
	}
}

type holdPathObservation struct {
	Value any
	Err   holdErr
	Calls map[string]int
	Rec   Record
}

// Every path an existing subscriber uses behaves under the hold exactly
// as without it.
func TestNewPurchasesHeldLeavesExistingSubscriberPaths(t *testing.T) {
	ctx := context.Background()
	const account = "acct_hold_paths"
	const email = "owner@example.com"
	observe := func(w *holdWorld, value any, err error) holdPathObservation {
		r, _, getErr := w.store.Get(ctx, account)
		if getErr != nil {
			t.Fatal(getErr)
		}
		return holdPathObservation{Value: value, Err: projectHoldErr(err), Calls: w.provider.snapshot(), Rec: r}
	}
	// startCheckout leaves an interactive checkout pending, started before the hold.
	startCheckout := func(w *holdWorld) {
		out, err := w.manager(false).ExecuteBillingMutation(ctx, account, email, holdActor,
			holdUpgrade("standard", "checkout-upgrade-key-0001"))
		if err != nil || out.Outcome.Kind != "action" {
			t.Fatalf("checkout before the hold = %+v, %v; want a pending action", out, err)
		}
	}

	t.Run("setup preview and execute", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "setup", func(held bool) holdPathObservation {
			w := newHoldWorld(t, true, false)
			m := w.manager(held)
			preview, err := m.PreviewBillingMutation(ctx, account, email, holdPreview(BillingMutationSetup, ""))
			if err != nil || !preview.Allowed {
				t.Fatalf("setup preview = %+v, %v; want allowed", preview, err)
			}
			out, err := m.ExecuteBillingMutation(ctx, account, email, holdActor, BillingMutationCommand{
				Operation: BillingMutationSetup, Reason: "Add a card", Confirmed: true,
				IdempotencyKey: "setup-hold-key-000001",
			})
			return observe(w, []any{preview, out}, err)
		})
		if got.Err != (holdErr{}) || got.Calls["setup"] != 1 {
			t.Fatalf("setup under the hold = %+v; want one provider setup", got)
		}
	})

	t.Run("downgrade", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "downgrade", func(held bool) holdPathObservation {
			w := newHoldWorld(t, false, false)
			if _, err := w.manager(false).ExecuteBillingMutation(ctx, account, email, holdActor,
				holdUpgrade("standard", "seed-upgrade-key-0002")); err != nil {
				t.Fatalf("seed upgrade: %v", err)
			}
			out, err := w.manager(held).ExecuteBillingMutation(ctx, account, email, holdActor,
				BillingMutationCommand{
					Operation: BillingMutationDowngrade, Plan: "free", Reason: "Back to Personal",
					Confirmed: true, IdempotencyKey: "downgrade-hold-key-0001",
				})
			return observe(w, out, err)
		})
		if got.Err != (holdErr{}) || got.Value.(BillingMutationExecution).Outcome.Kind != "scheduled" {
			t.Fatalf("downgrade under the hold = %+v; want scheduled", got)
		}
	})

	t.Run("cancel pending", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "cancel", func(held bool) holdPathObservation {
			w := newHoldWorld(t, true, false)
			startCheckout(w)
			out, err := w.manager(held).ExecuteBillingMutation(ctx, account, email, holdActor,
				BillingMutationCommand{
					Operation: BillingMutationCancel, Reason: "Abandon the checkout",
					Confirmed: true, IdempotencyKey: "cancel-hold-key-00001",
				})
			return observe(w, out, err)
		})
		if got.Err != (holdErr{}) || got.Value.(BillingMutationExecution).Outcome.Kind != "cancelled" ||
			got.Rec.Pending != nil {
			t.Fatalf("cancel under the hold = %+v; want cancelled, nothing pending", got)
		}
	})

	t.Run("portal link", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "portal", func(held bool) holdPathObservation {
			w := newHoldWorld(t, false, false)
			if _, err := w.manager(false).ExecuteBillingMutation(ctx, account, email, holdActor,
				holdUpgrade("standard", "seed-upgrade-key-0003")); err != nil {
				t.Fatalf("seed upgrade: %v", err)
			}
			url, err := w.manager(held).CreateBillingPortal(ctx, account, email)
			return observe(w, url, err)
		})
		if got.Err != (holdErr{}) || got.Value.(string) == "" || got.Calls["portal"] != 1 {
			t.Fatalf("portal under the hold = %+v; want a portal URL", got)
		}
	})

	t.Run("checkout completed event", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "checkout completed", func(held bool) holdPathObservation {
			w := newHoldWorld(t, true, false)
			startCheckout(w)
			events, err := w.fake.Complete(w.record(account).CustomerID)
			if err != nil || len(events) != 1 {
				t.Fatalf("complete checkout = %+v, %v", events, err)
			}
			w.clock.t = w.clock.t.Add(time.Minute)
			err = w.manager(held).OnEvents(ctx, "fake", events)
			return observe(w, nil, err)
		})
		if got.Err != (holdErr{}) || got.Rec.Entitled != "standard" || got.Rec.Applied != "standard" ||
			got.Rec.Pending != nil {
			t.Fatalf("checkout completion under the hold = %+v; want standard entitled and applied", got)
		}
	})

	t.Run("reconcile pending upgrade", func(t *testing.T) {
		got := requireHoldOffEqualsOn(t, "reconcile", func(held bool) holdPathObservation {
			// An ambiguous purchase receipt (provider response lost) stored
			// before the hold. Receipt recovery replays it into an unfinished
			// checkout, which the account and fleet reconcilers then visit.
			w := newHoldWorld(t, true, true)
			command := holdUpgrade("standard", "reconcile-upgrade-key-01")
			if _, err := w.manager(false).ExecuteBillingMutation(ctx, account, email, holdActor,
				command); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("ambiguous upgrade error = %v; want the lost provider response", err)
			}
			w.clock.t = w.clock.t.Add(time.Minute)
			m := w.manager(held)
			summary, err := m.ReconcileBillingMutations(ctx)
			if err != nil {
				return observe(w, summary, err)
			}
			accountErr := m.ReconcileAccount(ctx, account)
			fleetErr := m.Reconcile(ctx)
			stored, _, getErr := w.store.GetBillingMutation(ctx,
				billingMutationOperationID(account, command.IdempotencyKey))
			if getErr != nil {
				t.Fatal(getErr)
			}
			return observe(w, []any{summary, projectHoldErr(accountErr), projectHoldErr(fleetErr),
				stored.Status, stored.Result}, nil)
		})
		values := got.Value.([]any)
		summary := values[0].(BillingMutationReconcileSummary)
		if got.Err != (holdErr{}) || summary.Completed != 1 || summary.Failed != 0 ||
			got.Calls["subscribe"] != 2 || values[3] != BillingMutationCompleted ||
			got.Rec.Pending == nil || got.Rec.Pending.Kind != PendingUpgrade {
			t.Fatalf("reconcile under the hold = %+v; want the pending purchase recovered", got)
		}
	})
}

type holdLegacyObservation struct {
	Outcome Outcome
	Err     holdErr
	Calls   map[string]int
	Kind    PendingKind
	Plan    string
	Records int
}

// The exported RequestUpgrade holds a self-serve purchase before any
// provider call or record write, and keeps its contact path.
func TestNewPurchasesHeldExportedRequestUpgrade(t *testing.T) {
	ctx := context.Background()
	w := newHoldWorld(t, false, false)
	_, err := w.manager(true).RequestUpgrade(ctx, "acct_hold_legacy", "owner@example.com", "standard")
	if !errors.Is(err, ErrNewPurchasesHeld) {
		t.Fatalf("held RequestUpgrade error = %v; want ErrNewPurchasesHeld", err)
	}
	if calls := w.provider.snapshot(); len(calls) != 0 {
		t.Fatalf("held RequestUpgrade provider calls = %v; want none of any kind", calls)
	}
	if records, err := w.store.List(ctx); err != nil || len(records) != 0 {
		t.Fatalf("held RequestUpgrade records = %+v, %v; want none written", records, err)
	}

	got := requireHoldOffEqualsOn(t, "RequestUpgrade contact", func(held bool) holdLegacyObservation {
		w := newHoldWorld(t, false, false)
		out, err := w.manager(held).RequestUpgrade(ctx, "acct_hold_legacy", "owner@example.com", "enterprise")
		obs := holdLegacyObservation{Outcome: out, Err: projectHoldErr(err), Calls: w.provider.snapshot()}
		records, listErr := w.store.List(ctx)
		if listErr != nil {
			t.Fatal(listErr)
		}
		obs.Records = len(records)
		if len(records) == 1 && records[0].Pending != nil {
			obs.Kind, obs.Plan = records[0].Pending.Kind, records[0].Pending.Plan
		}
		return obs
	})
	if got.Err != (holdErr{}) || got.Outcome.Kind != "contact" || got.Kind != PendingContact ||
		got.Plan != "enterprise" || len(got.Calls) != 0 {
		t.Fatalf("RequestUpgrade contact path under the hold = %+v; want the contact request", got)
	}
}

// holdCallDelta is the provider calls made between two snapshots, by kind.
func holdCallDelta(before, after map[string]int) map[string]int {
	delta := map[string]int{}
	for kind, n := range after {
		if d := n - before[kind]; d != 0 {
			delta[kind] = d
		}
	}
	for kind, n := range before {
		if _, ok := after[kind]; !ok {
			delta[kind] = -n
		}
	}
	return delta
}

// holdReceiptWithoutPendingUpgrade leaves, with the hold off, the state a
// failure between the receipt write and the claim's write leaves behind: an
// approved self-serve upgrade receipt still pending, and an account record
// that carries no pending upgrade for it. The provider response of the first
// attempt is lost so the receipt stays pending; the record's pending upgrade
// is then removed through the store, the way a claim write that never landed
// would leave it.
func holdReceiptWithoutPendingUpgrade(
	t *testing.T, w *holdWorld, accountID string, command BillingMutationCommand,
) string {
	t.Helper()
	ctx := context.Background()
	if _, err := w.manager(false).ExecuteBillingMutation(ctx, accountID,
		"owner@example.com", holdActor, command); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first upgrade error = %v; want the lost provider response", err)
	}
	operationID := billingMutationOperationID(accountID, command.IdempotencyKey)
	stored, ok, err := w.store.GetBillingMutation(ctx, operationID)
	if err != nil || !ok || stored.Status != BillingMutationPending ||
		stored.ExecutionClass != BillingMutationExecutionUpgradeSelfServe {
		t.Fatalf("receipt before the hold = %+v ok=%v err=%v; want a pending self-serve upgrade",
			stored, ok, err)
	}
	r := w.record(accountID)
	if r.Pending == nil || r.Pending.Kind != PendingUpgrade || r.Pending.OperationID != operationID {
		t.Fatalf("record before the fault = %+v; want the receipt's pending upgrade", r)
	}
	r.Pending = nil
	if err := w.store.Put(ctx, r); err != nil {
		t.Fatalf("remove the pending upgrade: %v", err)
	}
	if r := w.record(accountID); r.Pending != nil || r.Entitled != plans.Free {
		t.Fatalf("record after the fault = %+v; want free with nothing pending", r)
	}
	w.clock.t = w.clock.t.Add(time.Minute)
	return operationID
}

type holdReceiptRecoveryObservation struct {
	Value    any
	Err      holdErr
	Status   BillingMutationStatus
	Result   *BillingMutationResult
	Delta    map[string]int // provider calls made by the recovery alone
	Entitled string
	Pending  *Pending
}

// A receipt approved before the hold still executes when its account record
// carries no pending upgrade (a crash or store failure after the receipt was
// stored and before the claim's write). No live pending upgrade returns early
// here, so the recovery reaches the claim's hold guard, which must leave every
// receipt execution alone: the exact retry and the receipt reconciler each
// reach the provider once and record the pending upgrade again.
func TestNewPurchasesHeldLeavesReceiptWhoseRecordLostItsPendingUpgrade(t *testing.T) {
	ctx := context.Background()
	const account = "acct_hold_lost_pending"
	command := holdUpgrade("standard", "lost-pending-upgrade-key-01")
	operationID := billingMutationOperationID(account, command.IdempotencyKey)
	for _, path := range []struct {
		name    string
		recover func(m *Manager) (any, error)
	}{
		{name: "exact retry", recover: func(m *Manager) (any, error) {
			return m.ExecuteBillingMutation(ctx, account, "owner@example.com", holdActor, command)
		}},
		{name: "receipt reconciler", recover: func(m *Manager) (any, error) {
			return m.ReconcileBillingMutations(ctx)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			scenario := func(held bool) holdReceiptRecoveryObservation {
				w := newHoldWorld(t, true, true)
				holdReceiptWithoutPendingUpgrade(t, w, account, command)
				before := w.provider.snapshot()
				value, err := path.recover(w.manager(held))
				stored, _, getErr := w.store.GetBillingMutation(ctx, operationID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				r := w.record(account)
				return holdReceiptRecoveryObservation{
					Value: value, Err: projectHoldErr(err),
					Status: stored.Status, Result: stored.Result,
					Delta:    holdCallDelta(before, w.provider.snapshot()),
					Entitled: r.Entitled, Pending: r.Pending,
				}
			}
			got := scenario(true)
			if got.Err.Held {
				t.Fatalf("%s under the hold was refused by the hold: %+v", path.name, got)
			}
			if got.Err != (holdErr{}) || got.Status != BillingMutationCompleted ||
				got.Result == nil || got.Result.Kind != BillingMutationResultAction {
				t.Fatalf("%s under the hold = %+v; want the receipt completed with the checkout action",
					path.name, got)
			}
			switch value := got.Value.(type) {
			case BillingMutationExecution:
				if value.Outcome.Kind != "action" || value.Outcome.Plan != "standard" {
					t.Fatalf("exact retry under the hold = %+v; want the standard checkout action", value)
				}
			case BillingMutationReconcileSummary:
				if value.Completed != 1 || value.Failed != 0 {
					t.Fatalf("receipt reconciler under the hold = %+v; want one completed, none failed", value)
				}
			default:
				t.Fatalf("%s returned %T", path.name, got.Value)
			}
			if !reflect.DeepEqual(got.Delta, map[string]int{"subscribe": 1}) {
				t.Fatalf("%s under the hold made provider calls %v; want exactly one subscribe",
					path.name, got.Delta)
			}
			if got.Entitled != plans.Free || got.Pending == nil || got.Pending.Kind != PendingUpgrade ||
				got.Pending.Plan != "standard" || got.Pending.OperationID != operationID ||
				got.Pending.URL == "" {
				t.Fatalf("%s under the hold left entitled %q pending %+v; want the receipt's pending upgrade",
					path.name, got.Entitled, got.Pending)
			}
			if off := scenario(false); !reflect.DeepEqual(off, got) {
				t.Fatalf("%s: hold on differs from hold off\noff: %+v\non:  %+v", path.name, off, got)
			}
		})
	}
}

// holdTransitionGuardProvider mirrors the Stripe adapter's paid-to-paid guard:
// it can start a subscription only for an account that has none, so a paid
// account's upgrade is routed to a contact request.
type holdTransitionGuardProvider struct {
	*holdCountingProvider
}

func (holdTransitionGuardProvider) SupportsUpgradeTransition(current, _ string) bool {
	return current == "" || current == plans.Free
}

// A target the provider routes to a contact request (a paid account's upgrade
// the provider cannot switch in place) keeps the contact path under the hold,
// and never reads as the hold.
func TestNewPurchasesHeldKeepsProviderRoutedContact(t *testing.T) {
	ctx := context.Background()
	const account = "acct_hold_routed"
	const email = "owner@example.com"
	got := requireHoldOffEqualsOn(t, "provider-routed contact", func(held bool) holdPrecedenceObservation {
		w := newHoldWorld(t, false, false)
		guarded := holdTransitionGuardProvider{holdCountingProvider: w.provider}
		if _, err := w.managerWith(false, guarded).ExecuteBillingMutation(ctx, account, email,
			holdActor, holdUpgrade("standard", "seed-upgrade-key-0004")); err != nil {
			t.Fatalf("seed upgrade to standard: %v", err)
		}
		manager := w.managerWith(held, guarded)
		preview, previewErr := manager.PreviewBillingMutation(ctx, account, email,
			holdPreview(BillingMutationUpgrade, "team"))
		execution, executeErr := manager.ExecuteBillingMutation(ctx, account, email, holdActor,
			holdUpgrade("team", "routed-upgrade-key-0001"))
		r := w.record(account)
		return holdPrecedenceObservation{
			Preview: preview, PreviewE: projectHoldErr(previewErr),
			Execution: execution, ExecuteE: projectHoldErr(executeErr),
			Pending: r.Pending, Entitled: r.Entitled, Calls: w.provider.snapshot(),
		}
	})
	if got.Preview.purchaseHeld || got.ExecuteE.Held {
		t.Fatalf("provider-routed contact was classified as held: %+v", got)
	}
	for _, text := range append(append([]string{}, got.Preview.Violations...), got.ExecuteE.Text) {
		if strings.Contains(text, NewPurchasesHeldMessage) {
			t.Fatalf("provider-routed contact reads as the hold: %+v", got)
		}
	}
	if !got.Preview.Allowed || got.PreviewE != (holdErr{}) ||
		got.Preview.approval.ExecutionClass != BillingMutationExecutionUpgradeContact ||
		got.ExecuteE != (holdErr{}) || got.Execution.Outcome.Kind != "contact" ||
		got.Pending == nil || got.Pending.Kind != PendingContact || got.Pending.Plan != "team" ||
		got.Entitled != "standard" || got.Calls["subscribe"] != 1 {
		t.Fatalf("provider-routed contact under the hold = %+v; want the contact request recorded", got)
	}
}
