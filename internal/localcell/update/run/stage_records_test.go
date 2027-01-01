package run

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestRecordStageStep(t *testing.T) {
	const name = "record-name"
	claim := update.StageClaim{Operation: "claim-operation", Generation: "claim-generation", Location: update.StageBuilder}
	otherClaim := update.StageClaim{Operation: "other-operation", Generation: "other-generation", Location: update.StageIntroduced}
	claims := []update.StageClaim{claim, otherClaim}
	ticket := &update.StageTicket{ID: "ticket-id", Claims: claims}
	observation := update.StageObservation{
		Object: "observed-object", StageTicketID: "observed-id", Digest: "observed-digest",
		Kind: update.StagePartial, TicketKind: update.StageAbsent, OriginalSynced: true,
	}
	settled := update.StageMember{Ticket: ticket, Claims: claims, TicketDurable: true, Absent: true}
	type recordCall struct {
		method      string
		name        string
		claim       update.StageClaim
		claims      []update.StageClaim
		observation update.StageObservation
	}
	for _, row := range []struct {
		name   string
		step   update.StageStep
		member update.StageMember
		call   recordCall
		result update.StageMember
	}{
		{name: "refuse", step: update.StageRefuse},
		{name: "keep", step: update.StageKeep},
		{name: "issue", step: update.StageIssue, member: update.StageMember{Claims: claims},
			call: recordCall{method: "issue", claims: claims, observation: observation}},
		{name: "delete", step: update.StageDelete},
		{name: "sync", step: update.StageSync},
		{name: "consume-claim", step: update.StageConsume, member: update.StageMember{Claims: claims[:1]},
			call: recordCall{method: "consume", claim: claim, observation: observation}},
		{name: "consume-ticket", step: update.StageConsume, member: update.StageMember{Ticket: ticket, Claims: claims[:1]},
			call: recordCall{method: "advance", name: ticket.ID, observation: observation}},
		{name: "consume-no-claim", step: update.StageConsume},
		{name: "consume-two-claims", step: update.StageConsume, member: update.StageMember{Claims: claims}},
		{name: "retire-ticket", step: update.StageRetire, member: update.StageMember{Ticket: ticket},
			call: recordCall{method: "advance", name: ticket.ID, observation: observation}},
		{name: "retire-no-ticket", step: update.StageRetire},
		{name: "sweep", step: update.StageSweep, member: update.StageMember{Temporary: true},
			call: recordCall{method: "sweep", name: name, observation: observation}},
		{name: "settle", step: update.StageSettle, member: update.StageMember{Ticket: ticket},
			call: recordCall{method: "settle", name: name}, result: settled},
		{name: "settle-undurable", step: update.StageSettle, member: update.StageMember{Ticket: ticket},
			call: recordCall{method: "settle", name: name}, result: update.StageMember{Ticket: ticket, Claims: claims}},
		{name: "move", step: update.StageMove},
		{name: "unknown", step: update.StageMove + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := func(t *testing.T, replyErr error, wantErr error) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var calls []recordCall
				record := func(callCtx context.Context, call recordCall) error {
					if callCtx != ctx {
						t.Error("record member received a different context")
					}
					calls = append(calls, call)
					return replyErr
				}
				local := port.Local{
					WriteStageClaim: func(ctx context.Context, claim update.StageClaim) error {
						return record(ctx, recordCall{method: "write", claim: claim})
					},
					IssueStageTicket: func(ctx context.Context, claims []update.StageClaim, observation update.StageObservation) error {
						return record(ctx, recordCall{method: "issue", claims: claims, observation: observation})
					},
					SettleStageTicket: func(ctx context.Context, name string) (update.StageMember, error) {
						return row.result, record(ctx, recordCall{method: "settle", name: name})
					},
					SweepStageRecord: func(ctx context.Context, name string, observation update.StageObservation) error {
						return record(ctx, recordCall{method: "sweep", name: name, observation: observation})
					},
					ConsumeStageClaim: func(ctx context.Context, claim update.StageClaim, observation update.StageObservation) error {
						return record(ctx, recordCall{method: "consume", claim: claim, observation: observation})
					},
					AdvanceStageTicket: func(ctx context.Context, name string, observation update.StageObservation) error {
						return record(ctx, recordCall{method: "advance", name: name, observation: observation})
					},
				}
				member, err := recordStageStep(ctx, local, name, row.member, observation, row.step)
				var wantCalls []recordCall
				if row.call.method != "" {
					wantCalls = []recordCall{row.call}
				}
				if len(calls) != len(wantCalls) {
					t.Fatalf("record member call count = %d, want %d", len(calls), len(wantCalls))
				}
				if !reflect.DeepEqual(calls, wantCalls) {
					t.Errorf("record member calls = %+v, want %+v", calls, wantCalls)
				}
				if !reflect.DeepEqual(member, row.result) {
					t.Errorf("returned member = %+v, want %+v", member, row.result)
				}
				if err != wantErr {
					t.Errorf("returned error = %v, want exact error %v", err, wantErr)
				}
			}
			if row.call.method == "" {
				check(t, nil, errStageRecordStep)
				return
			}
			t.Run("success", func(t *testing.T) { check(t, nil, nil) })
			t.Run("error", func(t *testing.T) {
				failure := errors.New("stage record member failed")
				check(t, failure, failure)
			})
		})
	}
}
