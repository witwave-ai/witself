package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func readPhysical(ctx context.Context, read func(context.Context, port.Subject, update.NextSelection, port.Shortage) (port.Physical, error), subject port.Subject, carried update.NextFacts, shortage port.Shortage) (port.Physical, error) {
	physical, err := read(ctx, subject, carried.Selection, shortage)
	if err != nil {
		return port.Physical{}, err
	}
	physical.Facts.Selection = carried.Selection
	physical.Facts.Admission = carried.Admission
	physical.Facts.Entry = carried.Entry
	physical.Facts.Binding = carried.Binding
	physical.Facts.Asker = carried.Asker
	return physical, nil
}
