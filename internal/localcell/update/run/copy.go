package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// CopySource records the start of copying, proves the cold copy, and checks
// room for staging. The caller took the outer holds on WORK and opened its one
// trust session and one command scope on OPERATION, and holds both throughout.
func CopySource(work context.Context, local port.Local, measure func(context.Context, uint64, bool) (uint64, uint64, error)) error {
	if err := work.Err(); err != nil {
		return err
	}
	if err := local.StartCopy(work); err != nil {
		return err
	}
	if err := work.Err(); err != nil {
		return err
	}
	if err := local.CheckCopyRoom(work, measure); err != nil {
		return err
	}
	if err := work.Err(); err != nil {
		return err
	}
	if err := local.CopyCold(work); err != nil {
		return err
	}
	if err := work.Err(); err != nil {
		return err
	}
	return local.CheckStageRoom(work, measure)
}
