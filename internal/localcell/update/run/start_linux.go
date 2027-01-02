package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// RecoverStart finishes or aborts the one open update of a starting host.
// Call it inside WithStartingUpdate nested inside trust.WithUpdateHost, with
// both callbacks opened on operation and the caller retaining the holds.
func RecoverStart(work, operation context.Context, recovery port.Recovery, observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, generation trust.Generation) (done bool, err error) {
	session := trust.UpdateSession{
		Observe: func() (trust.UpdateObservation, error) {
			return observation, nil
		},
		SettleHandoff: trust.UpdateObservation.SettleHandoff,
		ObserveNames:  trust.UpdateObservation.ObserveNames,
		Revalidate:    revalidate,
		ReadUpdateSelection: func(trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
			return trust.UpdateSelectionInput{Generation: generation}, nil
		},
	}
	local := port.Local{Recovery: recoveryWhileWorking(work, recovery)}
	var targetErr error
	calls, observeClosed := commandForwardCalls(local, session, update.NextHost, func(ctx context.Context) (ProgramLines, error) {
		lines, err := local.ReadTargetVersions(ctx)
		return ProgramLines(lines), err
	}, &targetErr)
	result, err := reconcile(operation, reconcileCalls{
		forwardCalls: calls, ObserveClosed: observeClosed,
		DecideAbort: local.DecideAbort, BackOut: local.BackOut, DisposeAbortReserve: local.DisposeAbortReserve,
	})
	result.Target = targetErr
	if err != nil {
		return false, err
	}
	return canContinueStart(result), nil
}
