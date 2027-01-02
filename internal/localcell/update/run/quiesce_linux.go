package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// quiesceUpdate writes the first event, the fence and the events 2 to 8 of an
// open update. Quiesce compares the saved journal with the prepared one, and
// revalidate compares the installation's journal with the saved one. After an
// error the caller reads the facts again and aborts.
func quiesceUpdate(work context.Context, local port.Local, revalidate func(trust.HandoffJournal) error, journal trust.HandoffJournal) error {
	if err := local.Begin(work); err != nil {
		return err
	}
	if err := work.Err(); err != nil {
		return &update.Refusal{Token: update.ResultNotUpdated, Reason: update.ReasonStopped, Cause: err}
	}
	if err := revalidate(journal); err != nil {
		return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: err}
	}
	if err := work.Err(); err != nil {
		return &update.Refusal{Token: update.ResultNotUpdated, Reason: update.ReasonStopped, Cause: err}
	}
	return local.Quiesce(work)
}
