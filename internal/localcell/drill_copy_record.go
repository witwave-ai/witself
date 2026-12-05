package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
)

var (
	drillCopyRecordWrite func(*os.File, []byte) (int, error)
	drillCopyRecordSync  = (*os.File).Sync
	drillCopyRenameFault func(*os.Root) error
)

func drillCopySameName(ctx context.Context, root *os.Root, name string, expected *os.File) bool {
	read, err := drillCopyOpen(ctx, root, name, false)
	if err != nil {
		return false
	}
	info, err := read.Stat()
	matches := drillReserveSame(expected, info, err)
	return read.Close() == nil && matches && ctx.Err() == nil
}

func (c *Cell) checkCopyRecord(ctx context.Context, s *drillCopyState) error {
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return err
	}
	if !drillCopySameName(ctx, s.drill, drillRootRecordName, s.recordFile) {
		return drillCopyRecordFailure(ctx, nil)
	}
	return nil
}

func drillCopyRecordFailure(ctx context.Context, err error) error {
	return drillCopyFailure(ctx, err, "record_publish")
}

func (c *Cell) publishDrillCopyRecord(ctx context.Context, s *drillCopyState, nextState string) error {
	next, err := drillAdvance(s.record, s.op, nextState)
	if err != nil {
		return drillCopyFailure(ctx, err, "record_state")
	}
	data, err := json.Marshal(next)
	if err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return err
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	staged, err := drillPlatformCreate(c, s.recovery, s.drill, s.record.DrillID, drillReservePending)
	if err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	stagedClosed := false
	defer func() {
		if !stagedClosed {
			_ = staged.Close()
		}
	}()
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	var n int
	if write := drillCopyRecordWrite; write != nil {
		n, err = write(staged, data)
	} else {
		n, err = staged.Write(data)
	}
	if err != nil || n != len(data) {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := drillCopyRecordSync(staged); err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	c.drillRootStage("copy_record_staged")
	if !drillCopySameName(ctx, s.drill, drillReservePending, staged) ||
		!drillCopySameName(ctx, s.drill, drillRootRecordName, s.recordFile) {
		return drillCopyRecordFailure(ctx, nil)
	}
	if drillCopyRenameFault != nil {
		if err := drillCopyRenameFault(s.drill); err != nil {
			return drillCopyRecordFailure(ctx, err)
		}
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := s.drill.Rename(drillReservePending, drillRootRecordName); err != nil {
		return drillCopyRecordFailure(ctx, err)
	}

	c.drillRootStage("copy_record_renamed")
	published, reopenErr := drillCopyOpen(ctx, s.drill, drillRootRecordName, false)
	matched := false
	if reopenErr == nil {
		info, err := published.Stat()
		matched = drillReserveSame(staged, info, err)
	}
	writerClose := staged.Close()
	stagedClosed = true
	directorySync := drillRootSync(s.drill)
	if reopenErr != nil || !matched || writerClose != nil || directorySync != nil || ctx.Err() != nil {
		if published != nil {
			_ = published.Close()
		}
		return drillCopyRecordFailure(ctx, errors.Join(reopenErr, writerClose, directorySync))
	}
	if err := s.recordFile.Close(); err != nil {
		_ = published.Close()
		return drillCopyRecordFailure(ctx, err)
	}
	s.recordFile, s.record = published, next
	return nil
}
