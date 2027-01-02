package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// Reconcile recovers an update inside the caller's command holds. Open session
// with operation so its checks can finish after the command's work has ended.
func Reconcile(operation context.Context, local port.Local, session trust.UpdateSession) (Reconciled, error) {
	var targetErr error
	calls, observeClosed := commandForwardCalls(local, session, update.NextCommand, func(ctx context.Context) (ProgramLines, error) {
		lines, err := local.ReadTargetVersions(ctx)
		return ProgramLines(lines), err
	}, &targetErr)
	result, err := reconcile(operation, reconcileCalls{
		forwardCalls: calls, ObserveClosed: observeClosed,
		DecideAbort: local.DecideAbort, BackOut: local.BackOut, DisposeAbortReserve: local.DisposeAbortReserve,
	})
	result.Target = targetErr
	return result, err
}
