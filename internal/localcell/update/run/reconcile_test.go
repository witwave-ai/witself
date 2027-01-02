package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestReplacedRelease(t *testing.T) {
	normalizeErr := errors.New("fixture normalization error")
	switchErr := errors.New("fixture switch error")
	const source = "fixture-source"
	for _, row := range []struct {
		name         string
		operation    update.NextOperation
		normalizeErr error
		switchErr    error
		want         string
		wantErr      error
		wantSwitch   bool
	}{
		{name: "absent", operation: update.NextNoOperation},
		{name: "closed", operation: update.NextClosedForward},
		{name: "open", operation: update.NextOpen, want: source, wantSwitch: true},
		{name: "normalize_error", operation: update.NextOpen, normalizeErr: normalizeErr, wantErr: normalizeErr},
		{name: "switch_error", operation: update.NextOpen, switchErr: switchErr, wantErr: switchErr, wantSwitch: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			var calls []string
			record := func(given context.Context, subject port.Subject, name string) {
				calls = append(calls, name)
				if given != ctx || subject != (port.Subject{}) {
					t.Errorf("%s did not receive the context and a zero subject", name)
				}
			}
			var local port.Local
			local.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
				record(ctx, subject, "normalize")
				return port.Opening{Operation: row.operation, Closed: row.operation == update.NextClosedForward}, row.normalizeErr
			}
			local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
				record(ctx, subject, "switch")
				return port.Switch{Source: source, Target: "fixture-target"}, row.switchErr
			}
			got, open, err := ReplacedRelease(ctx, local)
			wantCalls := []string{"normalize"}
			if row.wantSwitch {
				wantCalls = append(wantCalls, "switch")
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("release lookup calls = %v, want %v", calls, wantCalls)
			}
			if got != row.want || open != (row.want != "") || err != row.wantErr {
				t.Errorf("release lookup = %q, %t, %v, want %q, %t, %v", got, open, err, row.want, row.want != "", row.wantErr)
			}
		})
	}
}

type reconcileTestCell struct {
	*forwardTestCell
	stuckBackout, holdSettlement bool
}

func newReconcileAbort(t *testing.T) *reconcileTestCell {
	abort := settleTestAbort(t)
	abort.subject = port.Subject{ID: "operation", Generation: 7}
	abort.facts.Abort, abort.facts.Reserve = update.NextAbsent, update.NextExact
	abort.facts.Disposal, abort.facts.Programs, abort.facts.Candidate = update.NextNoDisposal, update.NextRestricted, update.NextDirty
	return &reconcileTestCell{forwardTestCell: &forwardTestCell{settleTestCell: abort}}
}

func (c *reconcileTestCell) callsForRun() reconcileCalls {
	judge := func(image port.Switch) (update.HandoffSelection, error) {
		if image.Subject != c.subject || image.Count+1 != uint64(c.facts.Events) {
			c.t.Errorf("unexpected image for the judge: %+v", image)
		}
		return update.HandoffSelection{}, c.record(c.ctx, "image")
	}
	abort := func(name string, effect func(), steps ...update.NextStep) func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error {
		return func(ctx context.Context, subject port.Subject, given func(port.Switch) (update.HandoffSelection, error)) error {
			if subject != c.subject {
				c.t.Errorf("%s got subject %+v, want %+v", name, subject, c.subject)
			}
			if len(c.trace) != 0 && c.trace[len(c.trace)-1] != "pass" {
				c.t.Errorf("%s followed a call other than Forward", name)
			}
			if _, err := given(port.Switch{Subject: subject, Count: uint64(c.facts.Events) - 1}); err != nil {
				return err
			}
			next, _ := update.NextUpdateStep(c.facts)
			for _, step := range steps {
				if next == step {
					effect()
					return c.record(ctx, name)
				}
			}
			return c.record(ctx, "wrong step")
		}
	}
	calls := reconcileCalls{
		forwardCalls: forwardCalls{
			Normalize: c.normalizeStep,
			Forward: func(ctx context.Context, subject port.Subject, facts update.NextFacts, shortage port.Shortage,
				given func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				forced := c.forced
				if forced != nil && facts.Selection == "" {
					c.forwarded = *forced
					return c.forwarded, c.record(ctx, "pass")
				}
				if forced == nil && facts.Selection != update.NextCommit {
					step, reason := update.NextUpdateStep(c.facts)
					c.forced = &port.Forwarded{Step: step, Reason: reason}
				}
				res, err := c.forwardStep(ctx, subject, facts, shortage, given)
				c.forced = forced
				return res, err
			},
			Judge: judge,
			settleCalls: settleCalls{Observe: c.observe, Settle: func(ctx context.Context, subject port.Subject, facts update.NextFacts) (port.Settlement, error) {
				if c.holdSettlement {
					c.answer = port.Settlement{Step: update.NextHold}
					return c.answer, c.record(ctx, "judge")
				}
				return c.settleStep(ctx, subject, facts)
			}},
		},
		ObserveClosed: func(ctx context.Context, subject port.Subject) (update.NextFacts, error) {
			if subject != c.subject || subject.Generation != 0 {
				c.t.Errorf("ObserveClosed got subject %+v, want %+v", subject, c.subject)
			}
			c.shown = update.NextFacts{Selection: c.facts.Selection, Admission: c.facts.Admission,
				Entry: c.facts.Entry, Binding: c.facts.Binding, Asker: c.facts.Asker}
			return c.shown, c.record(ctx, "closed")
		},
		DecideAbort: abort("decision", func() { c.facts.Abort = update.NextExact }, update.NextRecordAbort),
		BackOut: abort("backout", func() {
			if !c.stuckBackout {
				c.facts.Programs, c.facts.Candidate, c.facts.Disposal = update.NextDeparted, update.NextNoCandidate, update.NextDisposalComplete
			}
		}, update.NextEndRestricted, update.NextEndPrivatePG, update.NextPublishDisposal, update.NextRemoveCandidate,
			update.NextSyncDisposal, update.NextCompleteDisposal, update.NextSettleRemainder),
		DisposeAbortReserve: abort("dispose", func() { c.facts.Reserve = update.NextAbsent }, update.NextDisposeReserve),
	}
	if c.facts.Asker == update.NextCommand {
		calls.Entry = func(ctx context.Context, side update.ProjectionSide) error { return c.project(ctx, side, c.entry) }
		calls.Binding = func(ctx context.Context, side update.ProjectionSide) error { return c.project(ctx, side, c.binding) }
	}
	return calls
}

func (c *reconcileTestCell) reconcile() (Reconciled, error) {
	c.trace, c.rounds, c.observedAt = nil, 0, 0
	c.callLimit = 80
	c.opening, c.forwarded, c.answer = port.Opening{}, port.Forwarded{}, port.Settlement{}
	if c.facts.Operation == update.NextClosedAbort || c.facts.Operation == update.NextClosedForward {
		c.subject.Generation = 0
	}
	return reconcile(c.ctx, c.callsForRun())
}

func (c *reconcileTestCell) assertClosed(result Reconciled, err error) {
	c.t.Helper()
	if err != nil || !result.Settlement.Closed || result.Settlement != c.answer ||
		result.Opening != c.opening || result.Forwarded != c.forwarded || result.Selection != c.facts.Selection {
		c.t.Errorf("reconcile ended with %+v and %v, want the last answers and a closed update", result, err)
	}
}

const (
	reconcileRead    = "read normalized observe image pass"
	reconcileDecide  = reconcileRead + " image decision "
	reconcileBackOut = reconcileRead + " image backout "
	reconcileDispose = reconcileRead + " image dispose "
	reconcileWrite   = reconcileRead + " observe judge entry:source:write observe judge binding:source:write observe"
	reconcileClose   = reconcileRead + " observe entry:source:sync binding:source:sync terminal observe close"
	reconcileWhole   = reconcileDecide + reconcileBackOut + reconcileWrite + " judge " + reconcileDispose + reconcileClose
)

func TestReconcileWholeAbort(t *testing.T) {
	c := newReconcileAbort(t)
	result, err := c.reconcile()
	c.wantTrace(reconcileWhole)
	c.assertClosed(result, err)
	if c.rounds != 5 || c.facts.Operation != update.NextClosedAbort {
		t.Errorf("whole abort ended in %d rounds at %s", c.rounds, c.facts.Operation)
	}
}

func TestReconcileAbortStates(t *testing.T) {
	rightNames := func(f *update.NextFacts) { f.Entry, f.Binding = update.NextOriginal, update.NextOriginal }
	writeAndClose := reconcileWrite + " terminal observe close"
	rows := []struct {
		name string
		step update.NextStep
		seed func(*update.NextFacts)
		want string
	}{
		{"decision", update.NextRecordAbort, func(f *update.NextFacts) { f.Abort, f.Disposal = update.NextAbsent, update.NextNoDisposal }, reconcileDecide + reconcileBackOut + writeAndClose},
		{"restricted", update.NextEndRestricted, func(f *update.NextFacts) { f.Programs, f.Disposal = update.NextRestricted, update.NextNoDisposal }, reconcileBackOut + writeAndClose},
		{"private_pg", update.NextEndPrivatePG, func(f *update.NextFacts) { f.Programs, f.Disposal = update.NextPrivatePG, update.NextNoDisposal }, reconcileBackOut + writeAndClose},
		{"publish_disposal", update.NextPublishDisposal, func(f *update.NextFacts) { f.Disposal = update.NextNoDisposal }, reconcileBackOut + writeAndClose},
		{"remove_candidate", update.NextRemoveCandidate, func(f *update.NextFacts) { f.Disposal, f.Candidate = update.NextDisposalTicket, update.NextDirty }, reconcileBackOut + writeAndClose},
		{"sync_disposal", update.NextSyncDisposal, func(f *update.NextFacts) { f.Disposal = update.NextDisposalRemoved }, reconcileBackOut + writeAndClose},
		{"complete_disposal", update.NextCompleteDisposal, func(f *update.NextFacts) { f.Disposal = update.NextDisposalDurable }, reconcileBackOut + writeAndClose},
		{"settle_remainder", update.NextSettleRemainder, func(f *update.NextFacts) { f.Disposal = update.NextDisposalRemainder }, reconcileBackOut + writeAndClose},
		{"dispose_reserve", update.NextDisposeReserve, func(f *update.NextFacts) { rightNames(f); f.Reserve = update.NextExact }, reconcileDispose + reconcileClose},
		{"entry", update.NextWriteEntry, func(*update.NextFacts) {}, writeAndClose},
		{"binding", update.NextWriteBinding, func(f *update.NextFacts) { f.Entry = update.NextOriginal }, reconcileRead + " observe entry:source:sync judge binding:source:write observe terminal observe close"},
		{"publish_terminal", update.NextPublishAbortTerminal, rightNames, reconcileClose},
		{"remove_fence", update.NextRemoveFence, func(f *update.NextFacts) { rightNames(f); f.TerminalAbort = update.NextExact }, reconcileRead + " observe entry:source:sync binding:source:sync close"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			c := newReconcileAbort(t)
			f := &c.facts
			f.Abort, f.Disposal, f.Programs, f.Candidate, f.Reserve = update.NextExact, update.NextDisposalComplete, update.NextDeparted, update.NextNoCandidate, update.NextAbsent
			row.seed(f)
			if step, _ := update.NextUpdateStep(*f); step != row.step {
				t.Fatalf("fixture step = %v, want %v", step, row.step)
			}
			result, err := c.reconcile()
			c.wantTrace(row.want)
			c.assertClosed(result, err)
		})
	}
	for _, row := range []struct {
		name      string
		selection update.NextSelection
		count     update.NextCount
	}{
		{"untouched", update.NextUntouched, 1},
		{"prestaged", update.NextPrestaged, 10},
		{"staged", update.NextStaged, 17},
		{"discarded", update.NextDiscarded, 17},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newReconcileAbort(t)
			c.facts.Selection, c.facts.Events = row.selection, row.count
			result, err := c.reconcile()
			c.wantTrace(reconcileWhole)
			c.assertClosed(result, err)
		})
	}
}

func TestReconcileLeavesOtherDirections(t *testing.T) {
	for _, row := range []struct {
		name      string
		selection update.NextSelection
		step      update.NextStep
		held      bool
	}{
		{"commit", update.NextCommit, update.NextEndRestricted, false},
		{"intent", update.NextIntent, update.NextRecordAbort, false},
		{"other", update.NextOtherSelection, update.NextRecordAbort, false},
		{"empty", "", update.NextRecordAbort, false},
		{"held", update.NextStaged, update.NextRecordAbort, true},
		{"outside_table", update.NextStaged, update.NextReleaseReserve, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newReconcileAbort(t)
			c.facts.Selection = row.selection
			c.forced = &port.Forwarded{Step: row.step, Held: row.held}
			result, err := c.reconcile()
			want := reconcileRead
			if row.selection == "" {
				want = "read normalized observe pass"
			}
			c.wantTrace(want)
			if err != nil || result.Forwarded != *c.forced || result.Selection != row.selection || c.facts.Abort != update.NextAbsent {
				t.Errorf("reconcile changed a held result: %+v, %v", result, err)
			}
		})
	}
}

func TestReconcileForward(t *testing.T) {
	c := &reconcileTestCell{forwardTestCell: newForwardTestCell(t)}
	c.facts.Programs, c.facts.PGLaunchedHere, c.facts.SQL = update.NextPrivatePG, update.NextExact, update.NextAbsent
	result, err := c.reconcile()
	c.wantTrace(forwardFirst + "commit" + forwardSync + "record" + forwardAgain + "end" + forwardAgain + forwardFromSettings + forwardNames + forwardClose)
	c.assertClosed(result, err)
	c.wantClosed(result.ForwardResult, err)
}

func TestReconcileAbortSettlementAndLimit(t *testing.T) {
	t.Run("settlement_hold", func(t *testing.T) {
		c := newReconcileAbort(t)
		c.facts.Abort, c.facts.Disposal, c.facts.Programs, c.facts.Candidate = update.NextExact, update.NextDisposalComplete, update.NextDeparted, update.NextNoCandidate
		c.holdSettlement = true
		result, err := c.reconcile()
		c.wantTrace(reconcileRead + " observe judge")
		if err != nil || result.Settlement != c.answer || result.Settlement.Step != update.NextHold {
			t.Errorf("reconcile ended at %+v with %v, want settlement hold", result, err)
		}
	})
	t.Run("stuck_backout", func(t *testing.T) {
		c := newReconcileAbort(t)
		c.facts.Abort, c.stuckBackout = update.NextExact, true
		result, err := c.reconcile()
		c.wantTrace(strings.TrimSpace(strings.Repeat(reconcileBackOut, 5)))
		if err == nil || err.Error() != "update reconciliation did not end" || result.Opening != c.opening || result.Forwarded != c.forwarded {
			t.Errorf("reconcile ended at %+v with %v, want the round limit and last answers", result, err)
		}
	})
}

func TestReconcileClosedNames(t *testing.T) {
	for _, direction := range settleTestDirections {
		for _, row := range []struct {
			name                                   string
			entryRight, bindingRight, bindingError bool
			want                                   string
		}{
			{"both_lag", false, false, false, "closed judge entry:SIDE:write closed judge binding:SIDE:write closed judge"},
			{"binding_lags", true, false, false, "closed entry:SIDE:sync judge binding:SIDE:write closed judge"},
			{"entry_lags", false, true, false, "closed judge entry:SIDE:write closed binding:SIDE:sync judge"},
			{"both_right", true, true, false, "closed entry:SIDE:sync binding:SIDE:sync judge"},
			{"binding_fails", false, false, true, "closed judge entry:SIDE:write closed judge binding:SIDE:write"},
		} {
			t.Run(direction.name+"/"+row.name, func(t *testing.T) {
				state := direction.cell(t)
				if state.facts.Selection == update.NextCommit {
					state.closed(update.NextClosedForward)
				} else {
					state.closed(update.NextClosedAbort)
				}
				state.subject.ID = "operation"
				c := &reconcileTestCell{forwardTestCell: &forwardTestCell{settleTestCell: state}}
				c.facts.Entry, c.facts.Binding = direction.lags, direction.lags
				if row.entryRight {
					c.facts.Entry = direction.right
				}
				if row.bindingRight {
					c.facts.Binding = direction.right
				}
				want := "read normalized " + strings.ReplaceAll(row.want, "SIDE", direction.side)
				if row.bindingError {
					c.cutCall = len(strings.Fields(want))
				}
				result, err := c.reconcile()
				c.wantTrace(want)
				if result.Selection != c.facts.Selection || result.NamesMoved != (!row.entryRight || !row.bindingRight) ||
					(result.Settlement != c.answer && !row.bindingError) || (row.bindingError && err != errSettleTestCut) || (!row.bindingError && err != nil) {
					t.Errorf("closed reconcile result %+v and %v", result, err)
				}
			})
		}
	}
}

func TestReconcileClosedRefusals(t *testing.T) {
	t.Run("pending_fence", func(t *testing.T) {
		c := newReconcileAbort(t)
		c.facts.Operation, c.facts.Prefix = update.NextClosedAbort, update.NextPending
		c.facts.Entry, c.facts.Binding = update.NextOriginal, update.NextOriginal
		calls := c.callsForRun()
		want := port.Opening{Subject: port.Subject{ID: "operation"}, Closed: true, Fence: update.NextFenceForeign, Prefix: update.NextPending}
		c.subject = want.Subject
		calls.Normalize = func(ctx context.Context, _ port.Subject) (port.Opening, error) { return want, c.record(ctx, "read") }
		result, err := reconcile(c.ctx, calls)
		c.wantTrace("read read")
		if err != nil || result.Opening != want || result.Selection != "" || result.NamesMoved {
			t.Errorf("pending close yielded %+v with %v", result, err)
		}
	})
	t.Run("journal_moved", func(t *testing.T) {
		c := newReconcileAbort(t)
		c.closed(update.NextClosedAbort)
		c.facts.Selection = update.NextOtherSelection
		result, err := c.reconcile()
		c.wantTrace("read normalized closed")
		if err != nil || result.Selection != update.NextOtherSelection || result.Settlement != (port.Settlement{}) || result.NamesMoved {
			t.Errorf("closed foreign journal yielded %+v with %v", result, err)
		}
	})
}

func TestReconcileHostThenCommand(t *testing.T) {
	c := newReconcileAbort(t)
	c.facts.Asker = update.NextHost
	result, err := c.reconcile()
	c.wantTrace(reconcileDecide + reconcileBackOut + reconcileDispose + reconcileRead + " observe terminal observe close")
	c.assertClosed(result, err)
	result, err = c.reconcile()
	c.wantTrace("read normalized closed judge")
	if err != nil || result.Settlement.Step != update.NextWriteEntry || result.NamesMoved {
		t.Errorf("later host yielded %+v with %v", result, err)
	}
	c.facts.Asker = update.NextCommand
	result, err = c.reconcile()
	c.wantTrace("read normalized closed judge entry:source:write closed judge binding:source:write closed judge")
	if err != nil || result.Settlement.Step != update.NextDone || !result.NamesMoved {
		t.Errorf("later command yielded %+v with %v", result, err)
	}
}

func TestReconcileNothingOpen(t *testing.T) {
	for _, row := range []struct {
		name      string
		operation update.NextOperation
		mark      update.NextProof
	}{
		{"none", update.NextNoOperation, update.NextAbsent},
		{"torn", update.NextTornOpener, update.NextAbsent},
		{"foreign", update.NextForeign, update.NextAbsent},
		{"removal", "", update.NextExact},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newReconcileAbort(t)
			c.facts.Operation, c.facts.Mark = row.operation, row.mark
			result, err := c.reconcile()
			c.wantTrace("read")
			if err != nil || result.Opening != c.opening || result.Opening.Operation != row.operation ||
				result.Opening.Mark != row.mark || result.Forwarded != (port.Forwarded{}) || result.Selection != "" {
				t.Errorf("reconcile without an update yielded %+v with %v", result, err)
			}
		})
	}
}

func TestReconcileErrors(t *testing.T) {
	trace := strings.Fields(reconcileWhole)
	for i, call := range trace {
		t.Run(fmt.Sprintf("%d_%s", i+1, call), func(t *testing.T) {
			c := newReconcileAbort(t)
			c.cutCall = i + 1
			result, err := c.reconcile()
			c.wantTrace(strings.Join(trace[:i+1], " "))
			if err != errSettleTestCut || result.Opening != c.opening ||
				c.forwarded != (port.Forwarded{}) && result.Forwarded != c.forwarded || result.Settlement.Closed {
				t.Errorf("failure lost the last answers or error: %+v, %v", result, err)
			}
			if wantRead := i >= 2; (result.Selection == update.NextStaged) != wantRead || !wantRead && result.Selection != "" {
				t.Errorf("failure left the selection %q", result.Selection)
			}
			if i >= len(strings.Fields(reconcileDecide+reconcileBackOut+reconcileWrite+" judge")) && result.Settlement.Step != update.NextDisposeReserve {
				t.Errorf("failure lost the last settlement: %+v", result.Settlement)
			}
		})
	}
}

func TestReconcileKeepsOpeningOnLaterReadError(t *testing.T) {
	c := newReconcileAbort(t)
	calls := c.callsForRun()
	normalize := calls.Normalize
	calls.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
		if c.facts.Abort == update.NextExact {
			c.cutCall = len(c.trace) + 1
			return port.Opening{}, c.record(ctx, "read")
		}
		return normalize(ctx, subject)
	}
	result, err := reconcile(c.ctx, calls)
	c.wantTrace(reconcileDecide + "read")
	if err != errSettleTestCut || result.Opening != c.opening || result.Forwarded != c.forwarded || result.Selection != update.NextStaged {
		t.Errorf("later read failure lost the last answers: %+v, %v", result, err)
	}
}

// A reading that fails has no facts to give, as the real one. The selection that
// was read before it stays in the answer.
func TestReconcileKeepsSelectionOnEmptyReading(t *testing.T) {
	empty := func(c *reconcileTestCell, ctx context.Context, call string) (update.NextFacts, error) {
		c.cutCall = len(c.trace) + 1
		return update.NextFacts{}, c.record(ctx, call)
	}
	t.Run("open", func(t *testing.T) {
		c := newReconcileAbort(t)
		calls := c.callsForRun()
		observe := calls.Observe
		calls.Observe = func(ctx context.Context) (update.NextFacts, error) {
			if c.facts.Abort == update.NextExact {
				return empty(c, ctx, "observe")
			}
			return observe(ctx)
		}
		result, err := reconcile(c.ctx, calls)
		c.wantTrace(reconcileDecide + "read normalized observe")
		if err != errSettleTestCut || result.Selection != update.NextStaged {
			t.Errorf("empty open reading left %+v with %v", result, err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		c := newReconcileAbort(t)
		c.closed(update.NextClosedAbort)
		c.subject.Generation = 0
		calls := c.callsForRun()
		observe := calls.ObserveClosed
		calls.ObserveClosed = func(ctx context.Context, subject port.Subject) (update.NextFacts, error) {
			if slices.Contains(c.trace, "entry:source:write") {
				return empty(c, ctx, "closed")
			}
			return observe(ctx, subject)
		}
		result, err := reconcile(c.ctx, calls)
		c.wantTrace("read normalized closed judge entry:source:write closed")
		if err != errSettleTestCut || result.Selection != update.NextStaged || !result.NamesMoved {
			t.Errorf("empty closed reading left %+v with %v", result, err)
		}
	})
}

func TestReconcileReturnsLatestForwardAnswer(t *testing.T) {
	c := newReconcileAbort(t)
	calls := c.callsForRun()
	forwardStep := calls.Forward
	calls.Forward = func(ctx context.Context, subject port.Subject, facts update.NextFacts, shortage port.Shortage,
		judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		if c.facts.Abort == update.NextExact {
			return port.Forwarded{}, c.record(ctx, "pass")
		}
		return forwardStep(ctx, subject, facts, shortage, judge)
	}
	result, err := reconcile(c.ctx, calls)
	c.wantTrace(reconcileDecide + "read normalized observe pass")
	if err != nil || result.Forwarded != (port.Forwarded{}) || result.Selection != update.NextStaged {
		t.Errorf("latest forward answer was replaced by an earlier round: %+v, %v", result, err)
	}
}

func TestReconcileClosedErrors(t *testing.T) {
	trace := strings.Fields("read normalized closed judge entry:source:write closed judge binding:source:write closed judge")
	for i, call := range trace {
		t.Run(fmt.Sprintf("%d_%s", i+1, call), func(t *testing.T) {
			c := newReconcileAbort(t)
			c.closed(update.NextClosedAbort)
			c.cutCall = i + 1
			result, err := c.reconcile()
			c.wantTrace(strings.Join(trace[:i+1], " "))
			wantSelection := update.NextSelection("")
			if i >= 2 {
				wantSelection = update.NextStaged
			}
			if err != errSettleTestCut || result.Opening != c.opening || result.Selection != wantSelection ||
				result.NamesMoved != (i >= 5) || result.Settlement != (port.Settlement{}) {
				t.Errorf("failed closed reconcile lost the last answers: %+v, %v", result, err)
			}
		})
	}
}
