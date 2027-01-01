package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestFinishStage(t *testing.T) {
	replaced := StageTargetResult{
		Generation:  trust.Generation{Name: "target-generation"},
		Publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchReplaced},
	}
	standing := StageTargetResult{Generation: replaced.Generation, AlreadyStaged: true}
	notReplaced := StageTargetResult{Publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchNotReplaced}}
	unproved := StageTargetResult{Publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchUnproved}}
	stageFailure := errors.New("stage failed")
	stepFailure := errors.New("step failed")
	steps := []string{"FinishCopy", "CheckMigrationRoom", "CheckColdSource"}
	for _, row := range []struct {
		name         string
		answer       StageTargetResult
		stageErr     error
		failAt       string
		cancelBefore bool
		cancelAt     string
		wantCalls    int
		wantErr      error
	}{
		{name: "replaced", answer: replaced, wantCalls: 3},
		{name: "already_staged", answer: standing, wantCalls: 3},
		{name: "stage_error", stageErr: stageFailure, wantErr: stageFailure},
		{name: "proved_stage_error", answer: replaced, stageErr: stageFailure, wantErr: stageFailure},
		{name: "not_replaced", answer: notReplaced, wantErr: errStageUnproved},
		{name: "unproved", answer: unproved, wantErr: errStageUnproved},
		{name: "finish_copy_error", answer: replaced, failAt: "FinishCopy", wantCalls: 1, wantErr: stepFailure},
		{name: "migration_room_error", answer: replaced, failAt: "CheckMigrationRoom", wantCalls: 2, wantErr: stepFailure},
		{name: "cold_source_error", answer: replaced, failAt: "CheckColdSource", wantCalls: 3, wantErr: stepFailure},
		{name: "canceled_before_finish_copy", answer: replaced, cancelBefore: true, wantErr: context.Canceled},
		{name: "canceled_in_finish_copy", answer: replaced, cancelAt: "FinishCopy", wantCalls: 1, wantErr: context.Canceled},
		{name: "canceled_in_migration_room", answer: replaced, cancelAt: "CheckMigrationRoom", wantCalls: 2, wantErr: context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.cancelBefore {
				cancel()
			}
			var calls []string
			record := func(ctx context.Context, name string) error {
				calls = append(calls, name)
				if ctx != work {
					t.Errorf("%s did not receive WORK", name)
				}
				if name == row.cancelAt {
					cancel()
				}
				if name == row.failAt {
					return stepFailure
				}
				return nil
			}
			local := port.Local{
				FinishCopy: func(ctx context.Context, name string) error {
					if name != row.answer.Generation.Name {
						t.Errorf("FinishCopy generation = %q, want %q", name, row.answer.Generation.Name)
					}
					return record(ctx, "FinishCopy")
				},
				CheckMigrationRoom: func(ctx context.Context) error { return record(ctx, "CheckMigrationRoom") },
				CheckColdSource:    func(ctx context.Context) error { return record(ctx, "CheckColdSource") },
			}
			got, err := finishStage(work, local, row.answer, row.stageErr)
			if err != row.wantErr {
				t.Errorf("finishStage error = %v, want %v", err, row.wantErr)
			}
			if !reflect.DeepEqual(got, row.answer) {
				t.Error("finishStage changed the staging answer")
			}
			if want := steps[:row.wantCalls]; !slices.Equal(calls, want) {
				t.Errorf("finishStage calls = %v, want %v", calls, want)
			}
		})
	}
}

func TestStageCandidateSelection(t *testing.T) {
	selectionFailure := errors.New("selection failed")
	anchor := &trust.HandoffAnchor{}
	for _, row := range []struct {
		name            string
		cancelBefore    bool
		cancelInReading bool
		anchor          *trust.HandoffAnchor
		selectionErr    error
		wantReads       int
		wantErr         error
	}{
		{name: "canceled_before_selection", cancelBefore: true, anchor: anchor, wantErr: context.Canceled},
		{name: "selection_error", anchor: anchor, selectionErr: selectionFailure, wantReads: 1, wantErr: selectionFailure},
		{name: "missing_anchor", wantReads: 1, wantErr: errStageAnchor},
		{name: "canceled_during_selection", cancelInReading: true, anchor: anchor, wantReads: 1, wantErr: context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.cancelBefore {
				cancel()
			}
			request := StageTargetRequest{First: trust.UpdateObservation{Root: "first-observation"}}
			var reads int
			session := trust.UpdateSession{
				ReadUpdateSelection: func(got trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
					reads++
					if !reflect.DeepEqual(got, request.First) {
						t.Error("ReadUpdateSelection did not receive the first observation")
					}
					if row.cancelInReading {
						cancel()
					}
					return trust.UpdateSelectionInput{TargetAnchor: row.anchor}, row.selectionErr
				},
			}
			got, err := StageCandidate(work, session, port.Local{}, request)
			if err != row.wantErr {
				t.Errorf("StageCandidate error = %v, want %v", err, row.wantErr)
			}
			if reads != row.wantReads {
				t.Errorf("ReadUpdateSelection calls = %d, want %d", reads, row.wantReads)
			}
			if !reflect.DeepEqual(got, StageTargetResult{}) {
				t.Error("StageCandidate returned a staging answer without a selection")
			}
		})
	}
}
