package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// settleCalls holds what settle needs from the cell and from the trust side.
// Observe reads Selection, Admission, Entry, Binding and Asker freshly under the
// same holds. Entry and Binding bring one name to the given side and sync it.
// Only a command has these two.
type settleCalls struct {
	Settle         func(context.Context, port.Subject, update.NextFacts) (port.Settlement, error)
	Observe        func(context.Context) (update.NextFacts, error)
	Entry, Binding func(context.Context, update.ProjectionSide) error
}

// settle calls the held step again after each effect, until the update is closed
// or the step belongs to somebody else. That step goes back to the caller.
//
// A host closes an open update although explained names lag. It never writes one.
// After a host's terminal record or after its closing a command still corrects the
// entry and then the binding. A closing by a host says nothing about the names.
// A name that is due on a closed update is no failure of a host's run. Its caller
// leaves the name to the next command.
// A missing entry is written only on an open update and only by a command, when the
// judge asks for it. On a closed update it is damage, and Settle answers hold.
func settle(ctx context.Context, calls settleCalls, subject port.Subject) (port.Settlement, error) {
	var entrySettled, bindingSettled bool
	// Allow the entry, the binding, the reserve, the terminal record, and the
	// fence with the closing line.
	for range 5 {
		facts, err := calls.Observe(ctx)
		if err != nil {
			return port.Settlement{}, err
		}
		side, want := update.ProjectionSource, update.NextOriginal
		if facts.Selection == update.NextCommit {
			side, want = update.ProjectionTarget, update.NextResult
		}
		// A journal that was refused selects no side, and the writer would refuse ours.
		writes := facts.Asker == update.NextCommand && facts.Selection != "" && facts.Selection != update.NextOtherSelection
		// A name that reads right may still lack the sync of its folder.
		if writes {
			if !entrySettled && facts.Entry == want {
				if err := calls.Entry(ctx, side); err != nil {
					return port.Settlement{}, err
				}
				entrySettled = true
			}
			if entrySettled && !bindingSettled && facts.Binding == want {
				if err := calls.Binding(ctx, side); err != nil {
					return port.Settlement{}, err
				}
				bindingSettled = true
			}
		}
		settlement, err := calls.Settle(ctx, subject, facts)
		if err != nil {
			return port.Settlement{}, err
		}
		// Settle has asked the removal mark last, so a write follows it at once.
		switch {
		case settlement.Changed && !settlement.Closed:
		case settlement.Step == update.NextWriteEntry && writes && facts.Entry != want:
			if err := calls.Entry(ctx, side); err != nil {
				return port.Settlement{}, err
			}
			entrySettled = true
		case settlement.Step == update.NextWriteBinding && writes && facts.Binding != want:
			if err := calls.Binding(ctx, side); err != nil {
				return port.Settlement{}, err
			}
			bindingSettled = true
		default:
			return settlement, nil
		}
	}
	return port.Settlement{}, errors.New("update settlement did not end")
}
