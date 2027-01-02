package run

import (
	"errors"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// endingOpen is an update that the last normalization has found open.
func endingOpen(id string) port.Opening {
	return port.Opening{Subject: port.Subject{ID: id, Generation: 7}, Mark: update.NextAbsent, Operation: update.NextOpen}
}

// endingOpening is a reading without an open update that the run may continue.
func endingOpening(mark update.NextProof, operation update.NextOperation) Reconciled {
	return Reconciled{ForwardResult: ForwardResult{Opening: port.Opening{Mark: mark, Operation: operation}}}
}

func endingClosed() Reconciled {
	return Reconciled{ForwardResult: ForwardResult{Opening: port.Opening{
		Subject: port.Subject{ID: "a"}, Mark: update.NextAbsent, Closed: true,
	}}}
}

func TestEndingOperationAndCause(t *testing.T) {
	failure := errors.New("fixture run error")
	open := Reconciled{ForwardResult: ForwardResult{Opening: endingOpen("a")}}
	moved, later := endingClosed(), endingClosed()
	moved.NamesMoved, later.Selection = true, update.NextOtherSelection
	discarded := DiscardResult{Opening: endingOpen("d"), Read: update.DiscardReadHappened}
	for _, row := range []struct {
		name      string
		started   string
		discard   DiscardResult
		result    Reconciled
		cause     error
		operation string
		reason    update.ResultReason // Of a cause that the function makes itself.
	}{
		{name: "open", result: open, operation: "a"},
		{name: "closed", result: endingClosed(), reason: update.ReasonNothingPending},
		{name: "idle", result: endingOpening(update.NextAbsent, update.NextNoOperation), reason: update.ReasonNothingPending},
		{name: "absent_log", result: endingOpening(update.NextAbsent, ""), reason: update.ReasonNothingPending},
		{name: "foreign", result: endingOpening(update.NextAbsent, update.NextForeign), reason: update.ReasonNothingPending},
		{name: "torn_opener", result: endingOpening(update.NextAbsent, update.NextTornOpener), reason: update.ReasonNothingPending},
		{name: "removal_mark", result: endingOpening(update.NextExact, ""), reason: update.ReasonCellDiffers},
		{name: "other_mark", result: endingOpening(update.NextOther, "")},
		{name: "unread_mark"},
		{name: "names_moved", result: moved, reason: update.ReasonNothingPending},
		{name: "later_selection", result: later, reason: update.ReasonNothingPending},
		{name: "error_closed", result: endingClosed(), cause: failure},
		{name: "error_open", result: open, cause: failure, operation: "a"},
		{name: "discard_open", discard: discarded, cause: failure, operation: "d"},
		{name: "discard_closed", discard: DiscardResult{Opening: endingClosed().Opening}, cause: failure},
		{name: "started", started: "s", operation: "s"},
		{name: "started_open", started: "s", result: open, operation: "a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := EndingOf(update.ResultApply, row.started, row.discard, row.result, false, row.cause)
			if got.Operation != row.operation {
				t.Errorf("operation = %q, want %q", got.Operation, row.operation)
			}
			if row.reason == "" {
				if got.Cause != row.cause {
					t.Errorf("cause = %v, want the given %v", got.Cause, row.cause)
				}
				return
			}
			refusal, ok := got.Cause.(*update.Refusal)
			if !ok || *refusal != (update.Refusal{Token: update.ResultRefused, Reason: row.reason}) {
				t.Errorf("cause = %v, want refused, %s", got.Cause, row.reason)
			}
		})
	}
}

func TestEndingFlags(t *testing.T) {
	failure := errors.New("fixture settlement error")
	step := func(forwarded port.Forwarded, settlement update.NextStep) Reconciled {
		return Reconciled{ForwardResult: ForwardResult{Opening: endingOpen("a"), Forwarded: forwarded, Settlement: port.Settlement{Step: settlement}}}
	}
	for _, row := range []struct {
		name     string
		command  update.ResultCommand
		read     update.DiscardReadback
		result   Reconciled
		canceled bool
		cause    error
		want     Ending
	}{
		{name: "apply", command: update.ResultApply, want: Ending{Command: update.ResultApply, Operation: "a"}},
		{name: "discard", command: update.ResultDiscard, want: Ending{Command: update.ResultDiscard, Operation: "a"}},
		{name: "canceled", command: update.ResultApply, canceled: true, want: Ending{Command: update.ResultApply, Operation: "a", Canceled: true}},
		{name: "discard_unknown", read: update.DiscardReadUnknown, want: Ending{Operation: "a"}},
		{name: "discard_still_bound", read: update.DiscardReadStillBound, want: Ending{Operation: "a"}},
		{name: "discard_happened", read: update.DiscardReadHappened, want: Ending{Operation: "a", Discarded: true}},
		{name: "discard_happened_error", read: update.DiscardReadHappened, cause: failure, want: Ending{Operation: "a", Discarded: true, Cause: failure}},
		{name: "held", result: step(port.Forwarded{Held: true}, 0), want: Ending{Operation: "a", Held: true}},
		{name: "forward_holds", result: step(port.Forwarded{Step: update.NextHold}, 0), want: Ending{Operation: "a", Held: true}},
		{name: "settlement_holds", result: step(port.Forwarded{}, update.NextHold), want: Ending{Operation: "a", Held: true}},
		{name: "other_steps", result: step(port.Forwarded{Step: update.NextRemoveFence}, update.NextRemoveFence), want: Ending{Operation: "a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.result == (Reconciled{}) {
				row.result = step(port.Forwarded{}, 0)
			}
			if got := EndingOf(row.command, "", DiscardResult{Read: row.read}, row.result, row.canceled, row.cause); got != row.want {
				t.Errorf("ending = %+v, want %+v", got, row.want)
			}
		})
	}
}
