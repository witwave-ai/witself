package localcell

import "context"

// reserveAndCopyDrillLocked requires the caller's open operation lock for this cell
// and the existing maintenance and stopped-source clearance.
func (c *Cell) reserveAndCopyDrillLocked(ctx context.Context, lock *operationLock, checkpointID, op string, allowance uint64) (string, checkpointVerifyResult, error) {
	if !drillCopySupported {
		return "", "", drillCopyError{reason: "unsupported_fs"}
	}
	if lock == nil || len(lock.files) == 0 {
		return "", "", drillCopyError{reason: "lock_required"}
	}
	return c.reserveAndCopyDrillOperation(bindOperation(ctx), checkpointID, op, allowance)
}

func (c *Cell) reserveAndCopyDrillOperation(ctx context.Context, checkpointID, op string, allowance uint64) (string, checkpointVerifyResult, error) {
	if err := ctx.Err(); err != nil {
		return "", "", drillCopyCancelled(err)
	}
	drillID, err := c.reserveDrillLocked(ctx, checkpointID, op, allowance)
	if err != nil {
		return drillID, "", err
	}
	result, err := c.copyReservedDrillLocked(ctx, drillID, checkpointID, op, allowance)
	return drillID, result, err
}

func (c *Cell) copyReservedDrillLocked(ctx context.Context, drillID, checkpointID, op string, allowance uint64) (checkpointVerifyResult, error) {
	s, err := c.admitDrillCopy(ctx, drillID, checkpointID, op, allowance)
	if err != nil {
		return "", err
	}
	result, runErr := c.runDrillCopy(ctx, s)
	closeErr := s.close()
	if runErr != nil {
		return "", runErr
	}
	if closeErr != nil {
		return "", drillCopyError{reason: "copy_io"}
	}
	if err := ctx.Err(); err != nil {
		return "", drillCopyCancelled(err)
	}
	return result, nil
}
