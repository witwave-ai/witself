//go:build linux || windows

package localcell

import (
	"context"
	"os"
	"testing"
)

// Cancel after the selected Err call has sampled the context. This leaves
// cancellation visible to the next check even when that check is removed.
type drillCopyCutContext struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
	beforeErr func()
	afterErr  func()
}

func (c *drillCopyCutContext) Err() error {
	if c.beforeErr != nil {
		c.beforeErr()
	}
	err := c.Context.Err()
	if c.remaining > 0 {
		c.remaining--
		if c.remaining == 0 {
			c.cancel()
		}
	}
	if c.afterErr != nil {
		c.afterErr()
	}
	return err
}

func TestDrillCopyOrder(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(*testing.T, *drillReserveRun, *drillCopyState)
	}{
		{"close_before_copied", func(t *testing.T, r *drillReserveRun, s *drillCopyState) {
			reserved := s.record
			var wantCloses, closes int
			var order []string
			for _, entry := range s.inventory.Entries {
				if entry.Type == "file" {
					wantCloses++
					order = append(order, "copy_before_writer", "copy_before_write_pair", "copy_file_synced", "copy_file_closed")
				}
			}
			order = append(order, "copy_record_staged", "copy_record_renamed", "copy_copied",
				"copy_proved", "copy_record_staged", "copy_record_renamed")
			countStage := r.c.drillRootTest.stage
			r.c.drillRootTest.stage = func(stage string) {
				drillAssert(t, len(order) > 0 && order[0] == stage, "order observed a call outside the expected sequence")
				order = order[1:]
				countStage(stage)
			}
			drillCopySeam(t, &drillCopyWriterClose, func(writer *os.File) error {
				closes++
				err := writer.Close()
				drillAssert(t, err == nil, "order fixture could not close the writer")
				drillAssert(t, s.record == reserved, "order advanced the held record before the writer close result")
				disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
				drillAssert(t, err == nil && disk == reserved, "order advanced the disk record before the writer close result")
				return nil
			})
			result, err := r.c.runDrillCopy(r.ctx, s)
			drillAssert(t, len(order) == 0, "order did not observe every expected call")
			drillAssert(t, wantCloses > 0 && closes == wantCloses, "order did not check every writer close")
			drillAssert(t, err == nil && result == checkpointIntegrityVerified, "order control did not complete the copy")
			reserved.State = "verified"
			drillCopyAssertRecord(t, s, reserved)
		}},
		{"cut_after_verified", func(t *testing.T, r *drillReserveRun, s *drillCopyState) {
			inner, cancel := context.WithCancel(r.ctx)
			t.Cleanup(cancel)
			ctx := &drillCopyCutContext{Context: inner, cancel: cancel}
			sync := drillRootSync
			var publications int
			drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
				err := sync(root)
				if publications++; publications == 2 {
					// The publication's own context check sees success.
					// The call returning the copy result must see the cut.
					ctx.remaining = 1
				}
				return err
			})
			verified := s.record
			verified.State = "verified"
			result, err := r.c.runDrillCopy(ctx, s)
			drillAssert(t, publications == 2 && inner.Err() == context.Canceled, "order fixture did not cut after both publications")
			drillCopyAssertRecord(t, s, verified)
			drillAssert(t, result == "", "order returned a result after the final cut")
			drillCopyRefusal(t, err, "cancelled")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			row.run(t, r, s)
		})
	}
}
