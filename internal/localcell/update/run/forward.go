package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// ForwardResult holds the last answers from normalization, forwarding and settlement.
// Target reports a failure to read or bind the target's programs.
type ForwardResult struct {
	Opening    port.Opening
	Forwarded  port.Forwarded
	Settlement port.Settlement
	Target     error
}

type forwardCalls struct {
	Normalize func(context.Context, port.Subject) (port.Opening, error)
	Forward   func(context.Context, port.Subject, update.NextFacts, port.Shortage, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error)
	Judge     func(port.Switch) (update.HandoffSelection, error)
	settleCalls
}

// Eleven effects, two extra rounds for each of seven possible shortages, and
// one round to hand over to settlement.
const forwardRoundLimit = 26

// The original command calls forward after the health gate, which can write
// event 17 itself. A later command writes it here with new holds. A starting host
// or a direct start supplies its own readings and has no writers for the names.
func forward(ctx context.Context, calls forwardCalls) (ForwardResult, error) {
	var result ForwardResult
	var shortage port.Shortage
	var reserveAsked bool
	for range forwardRoundLimit {
		var err error
		result.Opening, _, err = normalize(ctx, calls.Normalize, nil)
		if err != nil || result.Opening.Operation != update.NextOpen {
			return result, err
		}
		facts, err := calls.Observe(ctx)
		if err != nil {
			return result, err
		}
		subject := result.Opening.Subject
		result.Forwarded, err = calls.Forward(ctx, subject, facts, shortage, calls.Judge)
		if err != nil || result.Forwarded.Held {
			return result, err
		}
		if result.Forwarded.Shortage != (port.Shortage{}) {
			if reserveAsked {
				result.Forwarded.Held = true
				return result, nil
			}
			shortage, reserveAsked = result.Forwarded.Shortage, true
			continue
		}
		// The cell releases nothing when the room has come back by itself. The
		// waiting step is due again then, as after a release.
		if result.Forwarded.Changed || result.Forwarded.Step == update.NextReleaseReserve && facts.Selection == update.NextCommit {
			shortage = port.Shortage{}
			if result.Forwarded.Step != update.NextReleaseReserve {
				reserveAsked = false
			}
			continue
		}
		switch result.Forwarded.Step {
		case update.NextDisposeReserve, update.NextPublishForwardTerminal, update.NextRemoveFence, update.NextWriteEntry, update.NextWriteBinding:
			if facts.Selection == update.NextCommit {
				result.Settlement, err = settle(ctx, calls.settleCalls, subject)
			}
		}
		return result, err
	}
	return result, errors.New("update forward did not end")
}
