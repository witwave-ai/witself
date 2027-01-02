package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestQuiesceUpdate(t *testing.T) {
	steps := []string{"Begin", "Revalidate", "Quiesce"}
	refused := &update.Refusal{Token: update.ResultNotUpdated, Reason: update.ReasonStepFailed}
	changed := errors.New("the installation's journal changed")
	for _, row := range []struct {
		name, failAt, endAt string
		fail                error
		calls               int
		token               update.ResultToken
		reason              update.ResultReason
	}{
		{name: "all_good", calls: 3},
		{name: "begin_error", failAt: "Begin", fail: refused, calls: 1, token: update.ResultNotUpdated, reason: update.ReasonStepFailed},
		{name: "revalidate_error", failAt: "Revalidate", fail: changed, calls: 2, token: update.ResultUnfinished, reason: update.ReasonLockLost},
		{name: "quiesce_error", failAt: "Quiesce", fail: refused, calls: 3, token: update.ResultNotUpdated, reason: update.ReasonStepFailed},
		{name: "begin_ends_work", endAt: "Begin", calls: 1, token: update.ResultNotUpdated, reason: update.ReasonStopped},
		{name: "revalidate_ends_work", endAt: "Revalidate", calls: 2, token: update.ResultNotUpdated, reason: update.ReasonStopped},
		{name: "quiesce_ends_work", endAt: "Quiesce", calls: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, endWork := context.WithCancel(t.Context())
			defer endWork()
			journal := trust.HandoffJournal{Version: 2, Revision: 53, Generations: map[string]trust.HandoffRecord{"observed": {State: "activated"}}}
			var calls []string
			step := func(name string) error {
				calls = append(calls, name)
				if name == row.endAt {
					endWork()
				}
				if name == row.failAt {
					return row.fail
				}
				return nil
			}
			member := func(name string) func(context.Context) error {
				return func(ctx context.Context) error {
					if ctx != work {
						t.Errorf("%s did not receive WORK", name)
					}
					return step(name)
				}
			}
			err := quiesceUpdate(work, port.Local{Begin: member("Begin"), Quiesce: member("Quiesce")}, func(got trust.HandoffJournal) error {
				if !reflect.DeepEqual(got, journal) {
					t.Error("Revalidate did not receive the observed journal")
				}
				return step("Revalidate")
			}, journal)
			if want := steps[:row.calls]; !slices.Equal(calls, want) {
				t.Errorf("calls = %v, want %v", calls, want)
			}
			if row.token == "" {
				if err != nil {
					t.Errorf("quiesceUpdate = %v, want success", err)
				}
				return
			}
			refusal, ok := err.(*update.Refusal)
			if !ok || refusal.Token != row.token || refusal.Reason != row.reason {
				t.Fatalf("quiesceUpdate = %v, want %s: %s", err, row.token, row.reason)
			}
			if row.fail == refused && refusal != refused {
				t.Errorf("the refusal of %s did not pass unchanged", row.failAt)
			}
			if row.fail == changed && !errors.Is(err, changed) {
				t.Error("the answer lost the cause of Revalidate")
			}
			if row.endAt != "" && !errors.Is(err, context.Canceled) {
				t.Error("the answer lost the canceled WORK cause")
			}
		})
	}
}
