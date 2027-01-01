package update

import (
	"strings"
	"testing"
)

func stageClaimFixture(location StageLocation) StageClaim {
	document := strings.Repeat("a", 64)
	return StageClaim{
		Installation: "cell-1", Operation: "update-origin", Maintenance: 2,
		Generation: "stable-7-" + document[:16], Document: document, Location: location,
	}
}

func stageTicketFixture(claims ...StageClaim) *StageTicket {
	return &StageTicket{ID: "ticket-1", Operation: "update-later", Digest: strings.Repeat("b", 64), Claims: claims}
}

type stageDecision struct {
	form StageForm
	step StageStep
}

func assertStageDecision(t *testing.T, member StageMember, observation StageObservation, abort bool, want stageDecision) {
	t.Helper()
	form, step := ClassifyStageClaim(member, observation, abort)
	if form != want.form || step != want.step {
		t.Fatalf("form and step = %v, %v; want %v, %v", form, step, want.form, want.step)
	}
}

func assertStageDecisions(t *testing.T, member StageMember, observation StageObservation, want stageDecision) {
	t.Helper()
	assertStageDecision(t, member, observation, false, want)
	if want.step != StageRefuse {
		want.step = StageKeep
	}
	assertStageDecision(t, member, observation, true, want)
}

func TestStageClaimObservationMatrix(t *testing.T) {
	builder := stageClaimFixture(StageBuilder)
	introduced := stageClaimFixture(StageIntroduced)
	ticket := stageTicketFixture(builder)
	refuse := stageDecision{StageUnexplained, StageRefuse}
	type positionPair struct{ original, slot StageObject }
	type outcomes [2]stageDecision
	absent := positionPair{StageAbsent, StageAbsent}
	original := positionPair{StageWhole, StageAbsent}
	partialOriginal := positionPair{StagePartial, StageAbsent}
	whole := positionPair{StageAbsent, StageWhole}
	partial := positionPair{StageAbsent, StagePartial}
	kinds := map[string]StageObject{
		"unknown": StageUnknown, "absent": StageAbsent, "whole": StageWhole,
		"partial": StagePartial, "unsealed": StageUnsealed, "foreign": StageForeign,
	}
	for _, row := range []struct {
		name   string
		member StageMember
		want   map[positionPair]outcomes
	}{
		{"visible", StageMember{Claims: ticket.Claims, Ticket: ticket}, map[positionPair]outcomes{
			absent:          {{StageWA, StageSettle}, {StageWS, StageSettle}},
			original:        {{StageWT, StageSettle}, {StageWT, StageSettle}},
			partialOriginal: {{StageWT, StageSettle}, {StageWT, StageSettle}},
			whole:           {{StageWX, StageSettle}, {StageWX, StageSettle}},
			partial:         {{StageWX, StageSettle}, {StageWX, StageSettle}},
		}},
		{"durable", StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true}, map[positionPair]outcomes{
			absent:          {{StageWA, StageSync}, {StageWS, StageConsume}},
			original:        {{StageWT, StageMove}, {StageWT, StageMove}},
			partialOriginal: {{StageWT, StageMove}, {StageWT, StageMove}},
			whole:           {{StageWX, StageSync}, {StageWX, StageDelete}},
			partial:         {{StageWX, StageSync}, {StageWX, StageDelete}},
		}},
		{"absence_mark", StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true, Absent: true}, map[positionPair]outcomes{
			absent: {{StageWA, StageSync}, {StageWS, StageConsume}},
		}},
		{"claims_removed", StageMember{Ticket: ticket, TicketDurable: true, Absent: true}, map[positionPair]outcomes{
			absent: {{StageWA, StageSync}, {StageWS, StageConsume}},
		}},
		{"consumed_mark", StageMember{Ticket: ticket, TicketDurable: true, Absent: true, Consumed: true}, map[positionPair]outcomes{
			absent: {{StageWA, StageSync}, {StageWC, StageRetire}},
		}},
		{"retiring", StageMember{Ticket: ticket, TicketDurable: true, Retiring: true}, map[positionPair]outcomes{
			absent: {{StageWA, StageSync}, {StageWC, StageRetire}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for oldName, oldKind := range kinds {
				for slotName, slotKind := range kinds {
					t.Run(oldName+"_at_original/"+slotName+"_at_ticket", func(t *testing.T) {
						for _, syncs := range []struct {
							name      string
							old, slot bool
						}{
							{"no_sync", false, false}, {"original_only", true, false},
							{"ticket_only", false, true}, {"both_synced", true, true},
						} {
							t.Run(syncs.name, func(t *testing.T) {
								obs := StageObservation{Kind: oldKind, TicketKind: slotKind, Object: builder.Object(),
									StageTicketID: ticket.ID, Digest: ticket.Digest, OriginalSynced: syncs.old, TicketSynced: syncs.slot}
								want := refuse
								if pair, ok := row.want[positionPair{oldKind, slotKind}]; ok {
									want = pair[0]
									if syncs.old && syncs.slot {
										want = pair[1]
									}
								}
								assertStageDecisions(t, row.member, obs, want)
							})
						}
					})
				}
			}
		})
	}
	for _, row := range []struct {
		name                         string
		claim                        StageClaim
		kind                         StageObject
		originalSynced, ticketSynced bool
		want                         stageDecision
	}{
		{"private_partial", builder, StagePartial, false, false, stageDecision{StageWB, StageIssue}},
		{"private_whole", builder, StageWhole, false, false, stageDecision{StageWB, StageIssue}},
		{"private_unsealed_introduction", builder, StageUnsealed, false, false, refuse},
		{"introduced_partial", introduced, StagePartial, false, false, refuse},
		{"introduced_unsealed", introduced, StageUnsealed, false, false, stageDecision{StageWR, StageIssue}},
		{"introduced_whole", introduced, StageWhole, false, false, stageDecision{StageWR, StageIssue}},
		{"empty_unsynced", introduced, StageAbsent, false, false, stageDecision{StageOutside, StageSync}},
		{"empty_original_synced", introduced, StageAbsent, true, false, stageDecision{StageOutside, StageSync}},
		{"empty_ticket_synced", introduced, StageAbsent, false, true, stageDecision{StageOutside, StageSync}},
		{"empty_synced", introduced, StageAbsent, true, true, stageDecision{StageOutside, StageConsume}},
	} {
		t.Run(row.name, func(t *testing.T) {
			observation := StageObservation{Kind: row.kind, TicketKind: StageAbsent, Object: row.claim.Object(),
				Digest: ticket.Digest, OriginalSynced: row.originalSynced, TicketSynced: row.ticketSynced}
			assertStageDecisions(t, StageMember{Claims: []StageClaim{row.claim}}, observation, row.want)
		})
	}
}

func assertCustodyDecision(t *testing.T, m StageMember, obs StageObservation, abort bool, want stageDecision) {
	t.Helper()
	if m.Ticket != nil {
		obs.Object, obs.StageTicketID, m.TicketDurable = m.Ticket.Claims[0].Object(), m.Ticket.ID, true
	} else if len(m.Claims) != 0 {
		obs.Object = m.Claims[0].Object()
	}
	assertStageDecision(t, m, obs, abort, want)
}

func TestStageClaimCustody(t *testing.T) {
	original := stageClaimFixture(StageBuilder)
	later := original
	later.Operation, later.Maintenance = "update-later", original.Maintenance+1
	ticket := stageTicketFixture(original)
	whole := StageObservation{Kind: StageWhole, TicketKind: StageAbsent, Object: original.Object(), Digest: ticket.Digest}
	absent := StageObservation{Kind: StageAbsent, TicketKind: StageAbsent, Object: original.Object(), OriginalSynced: true, TicketSynced: true}
	refuse := stageDecision{StageUnexplained, StageRefuse}
	t.Run("later_claim_cannot_replace_origin", func(t *testing.T) {
		assertCustodyDecision(t, StageMember{Claims: []StageClaim{later}, Ticket: ticket}, whole, false, refuse)
	})
	t.Run("same_release_private_builders_are_separate", func(t *testing.T) {
		for _, claim := range []StageClaim{original, later} {
			assertCustodyDecision(t, StageMember{Claims: []StageClaim{claim}}, whole, false, stageDecision{StageWB, StageIssue})
		}
		combined := stageTicketFixture(original, later)
		combined.Operation = "update-third"
		assertCustodyDecision(t, StageMember{Claims: combined.Claims, Ticket: combined}, whole, false, refuse)
	})
	t.Run("whole_component_document_digest_binds_claim", func(t *testing.T) {
		altered := original
		altered.Document = original.Document[:16] + strings.Repeat("c", 48)
		assertCustodyDecision(t, StageMember{Claims: []StageClaim{altered}, Ticket: ticket}, whole, false, refuse)
	})
	t.Run("unsupported_claim_cannot_explain_present_object", func(t *testing.T) {
		invalid := original
		invalid.Location = 0
		assertCustodyDecision(t, StageMember{Claims: []StageClaim{invalid}}, whole, false, refuse)
	})
	t.Run("issue_requires_measured_object", func(t *testing.T) {
		seen := whole
		seen.Digest = ""
		assertCustodyDecision(t, StageMember{Claims: []StageClaim{original}}, seen, false, refuse)
	})
	t.Run("ticket_never_backed_by_claims", func(t *testing.T) {
		assertCustodyDecision(t, StageMember{Ticket: ticket}, absent, false, refuse)
	})
	t.Run("needed_claim_cannot_be_consumed", func(t *testing.T) {
		seen := absent
		seen.Needed = true
		member := StageMember{Claims: []StageClaim{original}}
		assertCustodyDecision(t, member, seen, false, stageDecision{StageOutside, StageKeep})
		member.Ticket, member.Absent = ticket, true
		assertCustodyDecision(t, member, seen, false, refuse)
	})
	t.Run("after_first_claim_removal_ticket_keeps_authority", func(t *testing.T) {
		first, second := stageClaimFixture(StageIntroduced), stageClaimFixture(StageIntroduced)
		second.Operation, second.Maintenance = "update-other", first.Maintenance+1
		introduction := stageTicketFixture(first, second)
		member := StageMember{Claims: []StageClaim{second}, Ticket: introduction, Absent: true}
		assertCustodyDecision(t, member, absent, false, stageDecision{StageWS, StageConsume})
		member.Absent = false
		assertCustodyDecision(t, member, absent, false, refuse)
	})
	t.Run("consumed_mark_cannot_override_live_claim", func(t *testing.T) {
		member := StageMember{Claims: []StageClaim{original}, Ticket: ticket, Absent: true, Consumed: true}
		assertCustodyDecision(t, member, absent, false, refuse)
	})
	t.Run("consumed_mark_requires_absence_mark", func(t *testing.T) {
		assertCustodyDecision(t, StageMember{Ticket: ticket, Consumed: true}, absent, false, refuse)
	})
	t.Run("absence_mark_requires_ticket", func(t *testing.T) {
		assertCustodyDecision(t, StageMember{Absent: true}, absent, false, refuse)
	})
	t.Run("retiring_name_requires_ticket", func(t *testing.T) {
		assertCustodyDecision(t, StageMember{Retiring: true}, absent, false, refuse)
	})
	t.Run("whole_object_requires_exact_digest", func(t *testing.T) {
		member := StageMember{Claims: []StageClaim{original}, Ticket: ticket}
		seen := whole
		seen.Digest = strings.Repeat("c", 64)
		assertCustodyDecision(t, member, seen, false, refuse)
	})
	t.Run("wrong_ticket_cannot_authorize_move", func(t *testing.T) {
		member := StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true}
		seen := whole
		seen.StageTicketID = "ticket-2"
		assertStageDecision(t, member, seen, false, refuse)
	})
	t.Run("wrong_object_cannot_authorize_consumption", func(t *testing.T) {
		member := StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true}
		seen := absent
		seen.Object, seen.StageTicketID = later.Object(), ticket.ID
		assertStageDecision(t, member, seen, false, refuse)
	})
	t.Run("wrong_object_cannot_authorize_issue", func(t *testing.T) {
		seen := whole
		seen.Object = later.Object()
		assertStageDecision(t, StageMember{Claims: ticket.Claims}, seen, false, refuse)
	})
	t.Run("untransferred_claim_for_same_introduced_generation_refuses", func(t *testing.T) {
		first, second := stageClaimFixture(StageIntroduced), stageClaimFixture(StageIntroduced)
		second.Operation, second.Maintenance = "update-other", first.Maintenance+1
		member := StageMember{Claims: []StageClaim{first, second}}
		assertCustodyDecision(t, member, whole, false, refuse)
		member.Ticket = stageTicketFixture(first)
		assertCustodyDecision(t, member, whole, false, refuse)
		member.Ticket = stageTicketFixture(first, second)
		assertCustodyDecision(t, member, whole, false, stageDecision{StageWT, StageMove})
	})
	t.Run("ticket_place_belongs_to_issuer", func(t *testing.T) {
		if ticket.SweepPlace() != "update-later/sweep/ticket-1" {
			t.Fatal("ticket place does not use its issuing operation and ticket ID")
		}
	})
	t.Run("staged_or_faulted_row_retains_folder", func(t *testing.T) {
		seen := whole
		seen.Retained = true
		claim := stageClaimFixture(StageIntroduced)
		member := StageMember{Claims: []StageClaim{claim}}
		assertCustodyDecision(t, member, seen, false, stageDecision{StageOutside, StageKeep})
		member.Ticket = stageTicketFixture(claim)
		assertCustodyDecision(t, member, seen, false, refuse)
	})
}

func TestStageUnsealedIntroductionCustody(t *testing.T) {
	claim := stageClaimFixture(StageIntroduced)
	ticket := stageTicketFixture(claim)
	observation := StageObservation{Kind: StageUnsealed, TicketKind: StageAbsent, Object: claim.Object(), Digest: ticket.Digest}
	member := StageMember{Claims: []StageClaim{claim}}
	refuse := stageDecision{StageUnexplained, StageRefuse}
	assertStageDecision(t, StageMember{}, observation, false, refuse)
	assertStageDecision(t, member, observation, true, stageDecision{StageWR, StageKeep})
	member.Ticket = ticket
	observation.StageTicketID = ticket.ID
	assertStageDecision(t, member, observation, false, stageDecision{StageWT, StageSettle})
	member.TicketDurable = true
	assertStageDecision(t, member, observation, false, stageDecision{StageWT, StageMove})
	t.Run("wrong_digest", func(t *testing.T) {
		changed := observation
		changed.Digest = strings.Repeat("c", 64)
		assertStageDecision(t, member, changed, false, refuse)
	})
	t.Run("incomplete_final_name", func(t *testing.T) {
		changed := observation
		changed.Kind = StagePartial
		assertStageDecision(t, member, changed, false, refuse)
	})
}

func TestStageClaimAbortDisposition(t *testing.T) {
	claim := stageClaimFixture(StageIntroduced)
	seen := StageObservation{Kind: StageAbsent, TicketKind: StageAbsent, Object: claim.Object(),
		OriginalSynced: true, TicketSynced: true}
	member := StageMember{Claims: []StageClaim{claim}}
	keep := stageDecision{StageOutside, StageKeep}
	refuse := stageDecision{StageUnexplained, StageRefuse}
	for _, row := range []struct {
		name   string
		change func(*StageObservation)
		want   stageDecision
	}{
		{"own_empty", func(*StageObservation) {}, keep},
		{"original_unsynced", func(o *StageObservation) { o.OriginalSynced = false }, keep},
		{"ticket_unsynced", func(o *StageObservation) { o.TicketSynced = false }, keep},
		{"unknown_original", func(o *StageObservation) { o.Kind = StageUnknown }, refuse},
		{"unknown_ticket_place", func(o *StageObservation) { o.TicketKind = StageUnknown }, refuse},
		{"occupied_original", func(o *StageObservation) { o.Kind, o.Digest = StageWhole, claim.Document }, stageDecision{StageWR, StageKeep}},
		{"occupied_ticket_place", func(o *StageObservation) { o.TicketKind = StageWhole }, refuse},
	} {
		t.Run(row.name, func(t *testing.T) {
			obs := seen
			row.change(&obs)
			assertStageDecision(t, member, obs, true, row.want)
		})
	}
	t.Run("builder_claim_survives", func(t *testing.T) {
		builder := stageClaimFixture(StageBuilder)
		obs := seen
		obs.Object = builder.Object()
		assertStageDecision(t, StageMember{Claims: []StageClaim{builder}}, obs, true, keep)
	})
	t.Run("ticket_controls_own_claim", func(t *testing.T) {
		ticket := stageTicketFixture(claim)
		obs := seen
		obs.StageTicketID = ticket.ID
		assertStageDecision(t, StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true}, obs, true,
			stageDecision{StageWS, StageKeep})
	})
}

func TestStagePayloadTemporary(t *testing.T) {
	temporary := StageMember{Temporary: true}
	claim := stageClaimFixture(StageIntroduced)
	refuse := stageDecision{StageUnexplained, StageRefuse}
	for _, row := range []struct {
		name   string
		member StageMember
		kind   StageObject
		synced bool
		want   stageDecision
	}{
		{"owned_file", temporary, StageWhole, false, stageDecision{StageWP, StageDelete}},
		{"absent", temporary, StageAbsent, false, stageDecision{StageWP, StageSync}},
		{"absent_synced", temporary, StageAbsent, true, stageDecision{StageWP, StageKeep}},
		{"partial", temporary, StagePartial, false, refuse},
		{"foreign", temporary, StageForeign, false, refuse},
		{"unexpected_name", StageMember{}, StageAbsent, false, refuse},
		{"claimed", StageMember{Temporary: true, Claims: []StageClaim{claim}}, StageWhole, false, refuse},
		{"ticketed", StageMember{Temporary: true, Ticket: stageTicketFixture(claim)}, StageWhole, false, refuse},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertStageDecisions(t, row.member, StageObservation{Kind: row.kind, OriginalSynced: row.synced, PayloadTemporary: true}, row.want)
		})
	}
	t.Run("private_temporary", func(t *testing.T) {
		assertStageDecisions(t, temporary, StageObservation{Kind: StageWhole}, stageDecision{StageWP, StageSweep})
	})
}
