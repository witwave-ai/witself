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

func TestStageClaimObservationMatrix(t *testing.T) {
	builder := stageClaimFixture(StageBuilder)
	introduced := stageClaimFixture(StageIntroduced)
	claims := []StageClaim{builder}
	ticket := stageTicketFixture(builder)
	observations := [9]struct {
		name string
		seen StageObservation
	}{
		{"unknown", StageObservation{Kind: StageUnknown}},
		{"absent", StageObservation{Kind: StageAbsent}},
		{"absent_synced", StageObservation{Kind: StageAbsentSynced}},
		{"whole", StageObservation{Kind: StageWhole, Digest: ticket.Digest}},
		{"partial", StageObservation{Kind: StagePartial, Digest: ticket.Digest}},
		{"whole_at_ticket", StageObservation{Kind: StageWhole, AtTicket: true}},
		{"remainder_at_ticket", StageObservation{Kind: StagePartial, AtTicket: true}},
		{"absent_at_ticket", StageObservation{Kind: StageAbsent, AtTicket: true}},
		{"foreign", StageObservation{Kind: StageForeign}},
	}
	refuse := stageDecision{StageUnexplained, StageRefuse}
	outside := stageDecision{StageOutside, StageKeep}
	sync := stageDecision{StageOutside, StageSync}
	consume := stageDecision{StageOutside, StageConsume}
	ws := stageDecision{StageWS, StageConsume}
	wc := stageDecision{StageWC, StageRetire}
	wp := stageDecision{StageWP, StageSweep}
	wt := stageDecision{StageWT, StageDelete}
	wx := stageDecision{StageWX, StageDelete}
	for _, row := range []struct {
		name   string
		member StageMember
		want   [9]stageDecision
	}{
		{"builder", StageMember{Claims: claims}, [9]stageDecision{refuse, sync, consume, {StageWB, StageIssue}, {StageWB, StageIssue}, refuse, refuse, refuse, refuse}},
		{"introduced", StageMember{Claims: []StageClaim{introduced}}, [9]stageDecision{refuse, sync, consume, {StageWR, StageIssue}, refuse, refuse, refuse, refuse, refuse}},
		{"ticket", StageMember{Claims: claims, Ticket: ticket}, [9]stageDecision{refuse, {StageWA, StageSync}, ws, wt, wt, wx, wx, refuse, refuse}},
		{"absence_mark", StageMember{Claims: claims, Ticket: ticket, Absent: true}, [9]stageDecision{refuse, ws, ws, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"claims_removed", StageMember{Ticket: ticket, Absent: true}, [9]stageDecision{refuse, ws, ws, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"consumed_mark", StageMember{Ticket: ticket, Absent: true, Consumed: true}, [9]stageDecision{refuse, wc, wc, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"retiring", StageMember{Ticket: ticket, Retiring: true}, [9]stageDecision{refuse, wc, wc, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"temporary", StageMember{Temporary: true}, [9]stageDecision{refuse, outside, outside, wp, wp, refuse, refuse, refuse, refuse}},
		{"unexplained", StageMember{Invalid: true}, [9]stageDecision{refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"no_member", StageMember{}, [9]stageDecision{refuse, outside, outside, refuse, refuse, refuse, refuse, refuse, refuse}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for i, observation := range observations {
				t.Run(observation.name, func(t *testing.T) {
					t.Run("staging", func(t *testing.T) {
						assertStageDecision(t, row.member, observation.seen, false, row.want[i])
					})
					t.Run("abort", func(t *testing.T) {
						want := row.want[i]
						if want.step != StageRefuse {
							want.step = StageKeep
						}
						assertStageDecision(t, row.member, observation.seen, true, want)
					})
				})
			}
		})
	}
}

func TestStageClaimCustody(t *testing.T) {
	original := stageClaimFixture(StageBuilder)
	later := original
	later.Operation, later.Maintenance = "update-later", original.Maintenance+1
	ticket := stageTicketFixture(original)
	whole := StageObservation{Kind: StageWhole, Digest: ticket.Digest}
	absent := StageObservation{Kind: StageAbsentSynced}
	refuse := stageDecision{StageUnexplained, StageRefuse}
	t.Run("later_claim_cannot_replace_origin", func(t *testing.T) {
		assertStageDecision(t, StageMember{Claims: []StageClaim{later}, Ticket: ticket}, whole, false, refuse)
	})
	t.Run("same_release_private_builders_are_separate", func(t *testing.T) {
		for _, claim := range []StageClaim{original, later} {
			assertStageDecision(t, StageMember{Claims: []StageClaim{claim}}, whole, false, stageDecision{StageWB, StageIssue})
		}
		combined := stageTicketFixture(original, later)
		combined.Operation = "update-third"
		assertStageDecision(t, StageMember{Claims: combined.Claims, Ticket: combined}, whole, false, refuse)
	})
	t.Run("whole_component_document_digest_binds_claim", func(t *testing.T) {
		altered := original
		altered.Document = original.Document[:16] + strings.Repeat("c", 48)
		assertStageDecision(t, StageMember{Claims: []StageClaim{altered}, Ticket: ticket}, whole, false, refuse)
	})
	t.Run("unsupported_claim_cannot_explain_present_object", func(t *testing.T) {
		invalid := original
		invalid.Location = 0
		assertStageDecision(t, StageMember{Claims: []StageClaim{invalid}}, whole, false, refuse)
	})
	t.Run("issue_requires_measured_object", func(t *testing.T) {
		assertStageDecision(t, StageMember{Claims: []StageClaim{original}}, StageObservation{Kind: StageWhole}, false, refuse)
	})
	t.Run("ticket_never_backed_by_claims", func(t *testing.T) {
		assertStageDecision(t, StageMember{Ticket: ticket}, absent, false, refuse)
	})
	t.Run("needed_claim_cannot_be_consumed", func(t *testing.T) {
		seen := absent
		seen.Needed = true
		member := StageMember{Claims: []StageClaim{original}}
		assertStageDecision(t, member, seen, false, stageDecision{StageOutside, StageKeep})
		member.Ticket, member.Absent = ticket, true
		assertStageDecision(t, member, seen, false, refuse)
	})
	t.Run("after_first_claim_removal_ticket_keeps_authority", func(t *testing.T) {
		first, second := stageClaimFixture(StageIntroduced), stageClaimFixture(StageIntroduced)
		second.Operation, second.Maintenance = "update-other", first.Maintenance+1
		introduction := stageTicketFixture(first, second)
		member := StageMember{Claims: []StageClaim{second}, Ticket: introduction, Absent: true}
		assertStageDecision(t, member, absent, false, stageDecision{StageWS, StageConsume})
		member.Absent = false
		assertStageDecision(t, member, absent, false, refuse)
	})
	t.Run("consumed_mark_cannot_override_live_claim", func(t *testing.T) {
		member := StageMember{Claims: []StageClaim{original}, Ticket: ticket, Absent: true, Consumed: true}
		assertStageDecision(t, member, absent, false, refuse)
	})
	t.Run("consumed_mark_requires_absence_mark", func(t *testing.T) {
		assertStageDecision(t, StageMember{Ticket: ticket, Consumed: true}, absent, false, refuse)
	})
	t.Run("absence_mark_requires_ticket", func(t *testing.T) {
		assertStageDecision(t, StageMember{Absent: true}, absent, false, refuse)
	})
	t.Run("retiring_name_requires_ticket", func(t *testing.T) {
		assertStageDecision(t, StageMember{Retiring: true}, absent, false, refuse)
	})
	t.Run("whole_object_requires_exact_digest", func(t *testing.T) {
		member := StageMember{Claims: []StageClaim{original}, Ticket: ticket}
		seen := StageObservation{Kind: StageWhole, Digest: strings.Repeat("c", 64)}
		assertStageDecision(t, member, seen, false, refuse)
	})
	t.Run("partial_object_requires_ticket_attribution", func(t *testing.T) {
		member := StageMember{Claims: []StageClaim{original}, Ticket: ticket}
		seen := StageObservation{Kind: StagePartial, Digest: strings.Repeat("c", 64)}
		assertStageDecision(t, member, seen, false, refuse)
	})
	t.Run("untransferred_claim_for_same_introduced_generation_refuses", func(t *testing.T) {
		first, second := stageClaimFixture(StageIntroduced), stageClaimFixture(StageIntroduced)
		second.Operation, second.Maintenance = "update-other", first.Maintenance+1
		member := StageMember{Claims: []StageClaim{first, second}}
		assertStageDecision(t, member, whole, false, refuse)
		member.Ticket = stageTicketFixture(first)
		assertStageDecision(t, member, whole, false, refuse)
		member.Ticket = stageTicketFixture(first, second)
		assertStageDecision(t, member, whole, false, stageDecision{StageWT, StageDelete})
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
		assertStageDecision(t, member, seen, false, stageDecision{StageOutside, StageKeep})
		member.Ticket = stageTicketFixture(claim)
		assertStageDecision(t, member, seen, false, refuse)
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
		want   stageDecision
	}{
		{"owned_file", temporary, StageWhole, stageDecision{StageWP, StageDelete}},
		{"absent", temporary, StageAbsent, stageDecision{StageWP, StageSync}},
		{"absent_synced", temporary, StageAbsentSynced, stageDecision{StageWP, StageKeep}},
		{"partial", temporary, StagePartial, refuse},
		{"foreign", temporary, StageForeign, refuse},
		{"unexpected_name", StageMember{}, StageAbsent, refuse},
		{"claimed", StageMember{Temporary: true, Claims: []StageClaim{claim}}, StageWhole, refuse},
		{"ticketed", StageMember{Temporary: true, Ticket: stageTicketFixture(claim)}, StageWhole, refuse},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertStageDecision(t, row.member, StageObservation{Kind: row.kind, PayloadTemporary: true}, false, row.want)
		})
	}
}
