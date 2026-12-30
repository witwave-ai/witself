package localcell

import (
	"context"
	"errors"
)

// ErrUpdateOpen says that an update of the installation has begun and has not
// ended.
var ErrUpdateOpen = errors.New("local cell update unfinished")

// updateLineAllows admits an effect that belongs to no update, as far as the
// operation journal is concerned: no update's line is open. It stands beside
// maintenanceFenceAllows, because an update has two times without the fence, one
// after its line opens and one before its line closes.
//
// The caller holds the operation lock and keeps it through the effect, so that
// no line can open between the look and the effect. A journal that cannot be
// read admits nothing. A torn last line opens nothing. Another open operation is
// the caller's own matter.
func (c *Cell) updateLineAllows(ctx context.Context) error {
	progress, err := c.readJournal(ctx)
	if err != nil {
		return err
	}
	if progress.pending != nil && progress.pending.Operation == "update" {
		return ErrUpdateOpen
	}
	return ctx.Err()
}
