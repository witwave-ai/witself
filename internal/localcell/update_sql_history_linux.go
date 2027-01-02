package localcell

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// readUpdateFinalSQL reads the final of one departed, permitted PostgreSQL start.
func (s updateStore) readUpdateFinalSQL(ctx context.Context, key updateTxnKey, attempt string) (update.SQLEvidence, error) {
	return s.useUpdateSQL(ctx, key, update.SQLStart{}, true, nil, nil, attempt)
}
