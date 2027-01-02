package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// Reconciled holds the last answers from recovery. NamesMoved reports a
// successful change to a closed update's entry or binding.
type Reconciled struct {
	ForwardResult
	Selection  update.NextSelection
	NamesMoved bool
}

// ReplacedRelease names the source generation of the one open update.
func ReplacedRelease(ctx context.Context, local port.Local) (name string, open bool, err error) {
	opening, err := local.Normalize(ctx, port.Subject{})
	if err != nil || opening.Operation != update.NextOpen {
		return "", false, err
	}
	seen, err := local.ReadSwitch(ctx, port.Subject{})
	if err != nil {
		return "", false, err
	}
	return seen.Source, true, nil
}

type reconcileCalls struct {
	forwardCalls
	ObserveClosed       func(context.Context, port.Subject) (update.NextFacts, error)
	DecideAbort         func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error
	BackOut             func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error
	DisposeAbortReserve func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error
}

// Decision, backout, names with reserve due, reserve disposal, and closing.
const reconcileRoundLimit = 5

// reconcile runs on the operation context and stops at the first error. A
// later command starts with fresh holds. A discard or a failed update driver
// uses its own hold to recover from what it last published. A starting host
// or direct start supplies its own asker and omits the name writers. Forward
// owns the recovery start. Each round reads what stands before taking a step.
func reconcile(ctx context.Context, calls reconcileCalls) (Reconciled, error) {
	var result Reconciled
	var facts update.NextFacts
	observe := calls.Observe
	calls.Observe = func(ctx context.Context) (update.NextFacts, error) {
		var err error
		facts, err = observe(ctx)
		if err == nil || facts.Selection != "" {
			result.Selection = facts.Selection
		}
		return facts, err
	}
	for range reconcileRoundLimit {
		round, err := forward(ctx, calls.forwardCalls)
		if err == nil || round.Opening != (port.Opening{}) {
			result.Opening = round.Opening
		}
		if err == nil || round.Forwarded != (port.Forwarded{}) {
			result.Forwarded = round.Forwarded
		}
		if round.Settlement != (port.Settlement{}) {
			result.Settlement = round.Settlement
		}
		if err != nil || round.Forwarded.Held {
			return result, err
		}
		subject := round.Opening.Subject
		if round.Opening.Closed {
			if round.Opening.Prefix != update.NextExact {
				return result, nil
			}
			movedOn := errors.New("update handoff moved on")
			calls.Observe = func(ctx context.Context) (update.NextFacts, error) {
				var err error
				facts, err = calls.ObserveClosed(ctx, subject)
				if err == nil || facts.Selection != "" {
					result.Selection = facts.Selection
				}
				if err == nil && facts.Selection == update.NextOtherSelection {
					err = movedOn
				}
				return facts, err
			}
			track := func(write func(context.Context, update.ProjectionSide) error, version *update.NextVersion) func(context.Context, update.ProjectionSide) error {
				return func(ctx context.Context, side update.ProjectionSide) error {
					err := write(ctx, side)
					want := update.NextOriginal
					if side == update.ProjectionTarget {
						want = update.NextResult
					}
					result.NamesMoved = result.NamesMoved || err == nil && *version != want
					return err
				}
			}
			calls.Entry = track(calls.Entry, &facts.Entry)
			calls.Binding = track(calls.Binding, &facts.Binding)
			answer, err := settle(ctx, calls.settleCalls, subject)
			if err == nil {
				result.Settlement = answer
			}
			if err == movedOn {
				err = nil
			}
			return result, err
		}
		switch facts.Selection {
		case update.NextUntouched, update.NextPrestaged, update.NextStaged, update.NextDiscarded:
		default:
			return result, nil
		}
		switch round.Forwarded.Step {
		case update.NextRecordAbort:
			err = calls.DecideAbort(ctx, subject, calls.Judge)
		case update.NextEndRestricted, update.NextEndPrivatePG, update.NextPublishDisposal, update.NextRemoveCandidate,
			update.NextSyncDisposal, update.NextCompleteDisposal, update.NextSettleRemainder:
			err = calls.BackOut(ctx, subject, calls.Judge)
		case update.NextDisposeReserve:
			err = calls.DisposeAbortReserve(ctx, subject, calls.Judge)
		case update.NextWriteEntry, update.NextWriteBinding, update.NextPublishAbortTerminal, update.NextRemoveFence:
			answer, settleErr := settle(ctx, calls.settleCalls, subject)
			if settleErr != nil {
				return result, settleErr
			}
			result.Settlement = answer
			if answer.Closed || answer.Step != update.NextDisposeReserve {
				return result, nil
			}
		default:
			return result, nil
		}
		if err != nil {
			return result, err
		}
	}
	return result, errors.New("update reconciliation did not end")
}
