package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// recoveryWhileWorking checks for a stop before each effect. A step that has
// begun continues on the operation context it was given.
func recoveryWhileWorking(work context.Context, recovery port.Recovery) port.Recovery {
	checked := recovery
	checked.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
		if err := work.Err(); err != nil {
			return port.Opening{}, err
		}
		return recovery.Normalize(ctx, subject)
	}
	checked.Forward = func(ctx context.Context, subject port.Subject, facts update.NextFacts, shortage port.Shortage, judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		if err := work.Err(); err != nil {
			return port.Forwarded{}, err
		}
		return recovery.Forward(ctx, subject, facts, shortage, judge)
	}
	checked.Settle = func(ctx context.Context, subject port.Subject, facts update.NextFacts) (port.Settlement, error) {
		if err := work.Err(); err != nil {
			return port.Settlement{}, err
		}
		return recovery.Settle(ctx, subject, facts)
	}
	checked.DecideAbort = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
		if err := work.Err(); err != nil {
			return err
		}
		return recovery.DecideAbort(ctx, subject, judge)
	}
	checked.BackOut = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
		if err := work.Err(); err != nil {
			return err
		}
		return recovery.BackOut(ctx, subject, judge)
	}
	checked.DisposeAbortReserve = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
		if err := work.Err(); err != nil {
			return err
		}
		return recovery.DisposeAbortReserve(ctx, subject, judge)
	}
	checked.ReadTargetVersions = func(ctx context.Context) (port.Versions, error) {
		if err := work.Err(); err != nil {
			return port.Versions{}, err
		}
		return recovery.ReadTargetVersions(ctx)
	}
	return checked
}

func canContinueStart(result Reconciled) bool {
	opening := result.Opening
	switch {
	case result.Settlement.Closed:
		return true
	case opening.Closed && opening.Prefix == update.NextExact:
		return true
	case opening.Mark == update.NextAbsent && opening.Fence == update.NextFenceAbsent &&
		(opening.Operation == update.NextNoOperation || opening.Operation == update.NextTornOpener):
		return true
	default:
		return false
	}
}
