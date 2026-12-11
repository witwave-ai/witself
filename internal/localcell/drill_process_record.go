package localcell

import (
	"context"
	"encoding/json"
)

type drillProcessStepKind uint8

const (
	drillProcessArm drillProcessStepKind = iota + 1
	drillProcessLaunch
	drillProcessStop
)

type drillProcessStep struct {
	kind     drillProcessStepKind
	evidence drillLaunchEvidence
	proof    drillStopProof
}

func drillProduceArm(s *drillCopyState, intent drillLaunchEvidence) (drillRecord, error) {
	return drillArm(s.record, s.op, intent)
}

func drillProduceLaunch(s *drillCopyState, claim drillLaunchEvidence) (drillRecord, error) {
	return drillRecordLaunch(s.record, s.op, claim)
}

func drillProduceStop(s *drillCopyState, proof drillStopProof) (drillRecord, error) {
	return drillRecordStopped(s.record, s.op, proof)
}

// The caller retains its lock and guard. Pending files survive a failed publication.
func (c *Cell) publishDrillProcessRecord(ctx context.Context, s *drillCopyState, step drillProcessStep) error {
	if ctx == nil || c == nil || s == nil ||
		s.recordFile == nil || s.drill == nil || s.recovery == nil || s.held == nil || s.source == nil || s.clone == nil {
		return drillCopyError{reason: "record_publish"}
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	var next drillRecord
	var err error
	switch step.kind {
	case drillProcessArm:
		next, err = drillProduceArm(s, step.evidence)
	case drillProcessLaunch:
		next, err = drillProduceLaunch(s, step.evidence)
	case drillProcessStop:
		next, err = drillProduceStop(s, step.proof)
	default:
		return drillCopyError{reason: "record_state"}
	}
	if err != nil {
		return drillCopyFailure(ctx, err, "record_state")
	}
	data, err := json.Marshal(next)
	if err != nil || len(data) > drillMaxBytes {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := c.checkCopyRecord(ctx, s); err != nil {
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
	c.drillRootStage("process_record_staged")
	if drillCopyRenameFault != nil {
		if err := drillCopyRenameFault(s.drill); err != nil {
			return drillCopyRecordFailure(ctx, err)
		}
	}
	if !drillCopySameName(ctx, s.drill, drillReservePending, staged) ||
		!drillCopySameName(ctx, s.drill, drillRootRecordName, s.recordFile) {
		return drillCopyRecordFailure(ctx, nil)
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := s.drill.Rename(drillReservePending, drillRootRecordName); err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	c.drillRootStage("process_record_renamed")
	published, err := drillCopyOpen(ctx, s.drill, drillRootRecordName, false)
	if err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	retained := false
	defer func() {
		if !retained {
			_ = published.Close()
		}
	}()
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	info, err := published.Stat()
	if !drillReserveSame(staged, info, err) {
		return drillCopyRecordFailure(ctx, err)
	}
	got, err := drillReadHeldRecord(ctx, published)
	if err != nil || got != next || !drillCopySameName(ctx, s.drill, drillRootRecordName, published) {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	err = staged.Close()
	stagedClosed = true
	if err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := drillRootSync(s.drill); err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := s.recordFile.Close(); err != nil {
		return drillCopyRecordFailure(ctx, err)
	}
	s.recordFile, s.record = published, next
	retained = true
	return nil
}
