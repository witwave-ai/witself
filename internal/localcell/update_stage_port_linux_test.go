//go:build linux

package localcell

import (
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestCommandUpdateSpentStageRecords(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	ctx := t.Context()
	store := stageClaimTestNew(t)
	scope := updateCommandScope{store: &store, ctx: ctx}
	local := port.Local{WriteStageClaim: scope.writeCommandStageClaim, IssueStageTicket: scope.issueCommandStageTicket}

	claims := make([]update.StageClaim, 2)
	for i := range claims {
		claims[i] = stageClaimTestPrepare(t, &store, update.StageBuilder)
		if err := local.WriteStageClaim(ctx, claims[i]); err != nil {
			t.Fatalf("write builder claim %d: %v", i+1, err)
		}
	}
	issuer := stageClaimTestPrepare(t, &store, update.StageBuilder)
	observations := []update.StageObservation{
		{Object: claims[0].Object(), Kind: update.StageWhole, TicketKind: update.StageAbsent, Digest: update.Digest([]byte("first tree"))},
		{Object: claims[1].Object(), Kind: update.StagePartial, TicketKind: update.StageAbsent, Digest: update.Digest([]byte("second tree"))},
	}
	closedScope := updateCommandScope{store: &store, ctx: ctx, closed: true}
	closed := port.Local{WriteStageClaim: closedScope.writeCommandStageClaim, IssueStageTicket: closedScope.issueCommandStageTicket}
	t.Run("closed-write", func(t *testing.T) {
		before := updateHoldTree(t, store.cell)
		if err := closed.WriteStageClaim(ctx, issuer); err != errUpdateCommandUnavailable {
			t.Fatalf("closed claim writer returned %v", err)
		}
		updateHoldUnchanged(t, store.cell, before)
	})
	t.Run("closed-issue", func(t *testing.T) {
		before := updateHoldTree(t, store.cell)
		if err := closed.IssueStageTicket(ctx, claims[:1], observations[0]); err != errUpdateCommandUnavailable {
			t.Fatalf("closed ticket issuer returned %v", err)
		}
		updateHoldUnchanged(t, store.cell, before)
	})

	t.Run("issuer", func(t *testing.T) {
		for i, claim := range claims {
			member := stageClaimTestRead(t, store, claim)
			if !slices.Equal(member.Claims, []update.StageClaim{claim}) || member.Ticket != nil {
				t.Fatalf("builder claim %d was not stored exactly once", i+1)
			}
			if err := local.IssueStageTicket(ctx, []update.StageClaim{claim}, observations[i]); err != nil {
				t.Fatalf("issue ticket %d: %v", i+1, err)
			}
		}
		var firstID string
		for i, claim := range claims {
			member := stageClaimTestRead(t, store, claim)
			ticket := member.Ticket
			if ticket == nil || !ticket.Valid() || !slices.Equal(ticket.Claims, []update.StageClaim{claim}) ||
				!slices.Equal(member.Claims, ticket.Claims) || ticket.Operation != issuer.Operation ||
				ticket.Digest != observations[i].Digest || member.TicketDurable {
				t.Fatalf("ticket %d does not bind the given claim and observation to the issuing operation", i+1)
			}
			if ticket.ID == firstID {
				t.Fatal("both tickets used the same identifier")
			}
			firstID = ticket.ID
		}
	})
}
