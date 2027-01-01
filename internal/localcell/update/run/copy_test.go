package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestCopySource(t *testing.T) {
	steps := []string{"StartCopy", "CheckCopyRoom", "CopyCold", "CheckStageRoom"}
	marked := errors.New("copy step failed")
	for _, row := range []struct {
		name         string
		failAt       string
		cancelBefore bool
		cancelAt     string
		wantCalls    int
		wantErr      error
	}{
		{name: "success", wantCalls: 4},
		{name: "start_error", failAt: "StartCopy", wantCalls: 1, wantErr: marked},
		{name: "copy_room_error", failAt: "CheckCopyRoom", wantCalls: 2, wantErr: marked},
		{name: "copy_error", failAt: "CopyCold", wantCalls: 3, wantErr: marked},
		{name: "stage_room_error", failAt: "CheckStageRoom", wantCalls: 4, wantErr: marked},
		{name: "canceled_before_start", cancelBefore: true, wantErr: context.Canceled},
		{name: "canceled_after_start", cancelAt: "StartCopy", wantCalls: 1, wantErr: context.Canceled},
		{name: "canceled_after_copy_room", cancelAt: "CheckCopyRoom", wantCalls: 2, wantErr: context.Canceled},
		{name: "canceled_after_copy", cancelAt: "CopyCold", wantCalls: 3, wantErr: context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.cancelBefore {
				cancel()
			}
			var calls []string
			var contexts []context.Context
			record := func(name string) func(context.Context) error {
				return func(ctx context.Context) error {
					calls = append(calls, name)
					contexts = append(contexts, ctx)
					if name == row.cancelAt {
						cancel()
					}
					if name == row.failAt {
						return marked
					}
					return nil
				}
			}
			measure := func(context.Context, uint64, bool) (uint64, uint64, error) {
				t.Error("CopySource called the room measurement directly")
				return 0, 0, nil
			}
			recordRoom := func(name string) func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error {
				step := record(name)
				return func(ctx context.Context, got func(context.Context, uint64, bool) (uint64, uint64, error)) error {
					if reflect.ValueOf(got).Pointer() != reflect.ValueOf(measure).Pointer() {
						t.Errorf("%s did not receive the room measurement", name)
					}
					return step(ctx)
				}
			}
			local := port.Local{
				StartCopy:      record("StartCopy"),
				CheckCopyRoom:  recordRoom("CheckCopyRoom"),
				CopyCold:       record("CopyCold"),
				CheckStageRoom: recordRoom("CheckStageRoom"),
			}
			err := CopySource(work, local, measure)
			if want := steps[:row.wantCalls]; !slices.Equal(calls, want) {
				t.Errorf("copy calls = %v, want %v", calls, want)
			}
			for i, ctx := range contexts {
				if ctx != work {
					t.Errorf("%s did not receive WORK", calls[i])
				}
			}
			if err != row.wantErr {
				t.Errorf("CopySource error = %v, want %v", err, row.wantErr)
			}
		})
	}
}
