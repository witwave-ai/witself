package localcell

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) settleCommandUpdate(ctx context.Context, subject port.Subject, given update.NextFacts) (port.Settlement, error) {
	var settlement port.Settlement
	err := s.withCommandRead(ctx, func() error {
		var err error
		settlement, err = s.finishCommandUpdate(ctx, subject, given, processCensusProc{})
		return err
	})
	if err != nil {
		return port.Settlement{}, err
	}
	return settlement, nil
}

// finishCommandUpdate is the only maker of updateSettled. One reading under one
// uninterrupted hold, judged by NextUpdateStep, has then proved for a direction:
//   - no removal has begun, and the operation is open,
//   - this hold settled the complete prefix, and the exact fence is durable,
//   - the definite selection fits the events, forward exactly 18 of them,
//   - the admission covers the exclusion and the barriers now,
//   - the other terminal record is absent, this one is absent or exact,
//   - forward: no abort and no disposal, both moves, the manifest, the
//     reference and event 18 are durable,
//   - abort: the source in place, the departure and the complete disposal,
//   - the names are exact for a command, explained for a host or direct start,
//   - the reserve is gone.
func (s *updateCommandScope) finishCommandUpdate(ctx context.Context, named port.Subject, given update.NextFacts, census processCensusReader) (port.Settlement, error) {
	if given.Asker == update.NextCommand && s.store.heldByStartingHost() {
		return port.Settlement{}, errUpdateStartingHost
	}
	physical, err := s.observeCommandPhysical(ctx, named, given.Selection, port.Shortage{}, census)
	if err != nil {
		return port.Settlement{}, err
	}
	facts := physical.Facts
	facts.Selection, facts.Admission = given.Selection, given.Admission
	facts.Entry, facts.Binding, facts.Asker = given.Entry, given.Binding, given.Asker
	settlement := port.Settlement{Cause: physical.Cause}
	settlement.Step, settlement.Reason = update.NextUpdateStep(facts)
	direction := updateTerminalAborted
	if given.Selection == update.NextCommit {
		direction = updateTerminalCommitted
	}
	switch settlement.Step {
	case update.NextPublishForwardTerminal, update.NextPublishAbortTerminal, update.NextRemoveFence:
	case update.NextDisposeReserve:
		if direction == updateTerminalCommitted {
			break
		}
		return settlement, nil
	default:
		return settlement, nil
	}

	// The effects compare the preparation and the key with the store themselves.
	opening, err := s.store.cell.readUpdateOpening(ctx, s.store, s.opening)
	if err != nil {
		return port.Settlement{}, err
	}
	if err := ctx.Err(); err != nil {
		return port.Settlement{}, err
	}
	ctx = updateOperation(ctx)
	if settlement.Step == update.NextDisposeReserve {
		if err := s.store.disposeUpdateReserve(ctx, opening.subject.key); err != nil {
			return port.Settlement{}, err
		}
		settlement.Changed = true
		return settlement, nil
	}
	// Only the holder that removed the fence can write the closing line, and a
	// new reading has no facts without the fence. So both belong to one call.
	var step updateTerminalStep
	for range 2 {
		step, err = s.store.advanceUpdateTerminal(ctx, opening.prep, opening.subject, updateSettled{operationID: named.ID}, direction, &s.opening.removal)
		if err != nil {
			return port.Settlement{}, err
		}
		if step != updateTerminalFenceRemoved {
			break
		}
	}
	settlement.Changed, settlement.Closed = true, step == updateTerminalClosed
	return settlement, nil
}
