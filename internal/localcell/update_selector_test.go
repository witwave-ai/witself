package localcell

import (
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// The fixture supplies separate snapshots for the previous and observed journal.
func updateTxnObserve(input *updateTxnInput, state updateTxnRowState) {
	intent := input.preparation.expected
	old := intent.handoff.old
	staged := old
	staged.revision = 21
	staged.rows.target = updateTxnRow{id: intent.handoff.target, state: updateTxnRowStaged}
	selection := updateTxnSelection{journal: staged, previous: old}
	if state != updateTxnRowStaged {
		binding := updateTxnBinding{
			intent: "intent", key: intent.key, health: updateTxnLink{id: "event-16", revision: 16}, data: "staged-data",
			healthProof: "proof-16",
		}
		activating := staged
		activating.revision = 22
		activating.rows.target.state = updateTxnRowActivating
		activating.rows.target.binding = binding
		selection = updateTxnSelection{journal: activating, previous: staged, binding: binding}
		switch state {
		case updateTxnRowFaulted:
			selection.previous, selection.journal.revision = activating, 23
			selection.journal.rows.target.state = updateTxnRowFaulted
			selection.settlement = updateTxnExplicitDiscard
		case updateTxnRowActivated:
			selection.previous, selection.journal.revision = activating, 23
			selection.journal.rows.source.state = updateTxnRowSuperseded
			selection.journal.rows.target.state = updateTxnRowActivated
			selection.journal.rows.target.receipt = "target-receipt"
			selection.receipt = "target-receipt"
			selection.settlement = updateTxnDefinitiveCommit
		}
	}
	input.selection = selection
	input.exclusion.journalRevision = selection.journal.revision
}

func TestUpdateTxnSelector(t *testing.T) {
	provisional := updateTxnFixture(14)
	updateTxnWant(t, updateTxnEvaluate(provisional), updateTxnAbort, updateActivated, updateTxnSelectedSource)
	updateTxnObserve(&provisional, updateTxnRowStaged)
	updateTxnWant(t, updateTxnEvaluate(provisional), updateTxnAbort, updateActivated, updateTxnSelectedSource)
	t.Run("already staged at preparation", func(t *testing.T) {
		input := provisional
		input.preparation.expected.handoff.old = input.selection.journal
		input.preparation.expected.handoff.limit = 24
		input.preparation.observed = input.preparation.expected
		input.selection.previous = updateTxnProjection{}
		updateTxnWant(t, updateTxnEvaluate(input), updateTxnAbort, updateActivated, updateTxnSelectedSource)
	})
	t.Run("prior update binding on stable source", func(t *testing.T) {
		input := updateTxnFixture(2)
		intent := &input.preparation.expected
		intent.handoff.old.rows.source.binding = updateTxnBinding{
			intent: "earlier-intent", key: updateTxnKey{installation: "installation", operation: "earlier-operation", generation: 6},
			health: updateTxnLink{id: "earlier-health", revision: 16}, data: "source-data",
		}
		input.preparation.observed = *intent
		input.selection.journal = intent.handoff.old
		updateTxnWant(t, updateTxnEvaluate(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)
	})

	for _, row := range []struct {
		name  string
		alias func(updateTxnBinding) string
	}{
		{"role_binding_intent", func(binding updateTxnBinding) string { return binding.intent }},
		{"role_binding_health", func(binding updateTxnBinding) string { return binding.health.id }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(2)
			prior := &input.preparation.expected.handoff.old.rows.source.binding
			*prior = updateTxnBinding{
				intent: "earlier-intent", key: updateTxnKey{installation: "installation", operation: "earlier-operation", generation: 6},
				health: updateTxnLink{id: "earlier-health", revision: 16}, healthProof: "earlier-proof", data: "source-data",
			}
			input.preparation.observed = input.preparation.expected
			input.selection.journal = input.preparation.expected.handoff.old
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)

			prior.healthProof = row.alias(*prior)
			input.preparation.observed.handoff.old.rows.source.binding = *prior
			input.selection.journal.rows.source.binding = *prior
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, "", updateTxnInvalidPreparation)

			activeInput := updateTxnFixture(16)
			updateTxnObserve(&activeInput, updateTxnRowActivated)
			active := activeInput.selection.journal.rows.target.binding
			if !updateTxnValidBinding(active) {
				t.Fatal("valid active binding refused")
			}
			active.healthProof = row.alias(active)
			if updateTxnValidBinding(active) {
				t.Fatal("active binding accepted a reused health proof")
			}
		})
	}

	for _, row := range []struct {
		name  string
		state updateTxnRowState
	}{
		{"premature activation", updateTxnRowActivating},
		{"premature fault", updateTxnRowFaulted},
		{"premature commit", updateTxnRowActivated},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(15)
			updateTxnObserve(&input, row.state)
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateActivated, updateTxnUnsettledSelection)
		})
	}

	pending := updateTxnFixture(16)
	updateTxnObserve(&pending, updateTxnRowActivating)
	updateTxnWant(t, updateTxnEvaluate(pending), updateTxnHold, updateHealthVerified, updateTxnPendingSwitch)
	pendingWithoutExclusion := pending
	pendingWithoutExclusion.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluate(pendingWithoutExclusion), updateTxnHold, updateHealthVerified, updateTxnPendingSwitch)

	discarded := updateTxnFixture(16)
	updateTxnObserve(&discarded, updateTxnRowFaulted)
	updateTxnWant(t, updateTxnEvaluate(discarded), updateTxnAbort, updateHealthVerified, updateTxnSelectedSource)
	discardedWithoutExclusion := discarded
	discardedWithoutExclusion.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluate(discardedWithoutExclusion), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	for _, row := range []struct {
		name   string
		change func(*updateTxnSelection)
	}{
		{"missing binding observation", func(s *updateTxnSelection) { s.binding = updateTxnBinding{} }},
		{"mismatched operation binding", func(s *updateTxnSelection) { s.binding.key.operation = "other-operation" }},
		{"mismatched health binding", func(s *updateTxnSelection) { s.binding.health.id = "other-health" }},
		{"unbound fault", func(s *updateTxnSelection) { s.journal.rows.target.binding = updateTxnBinding{} }},
		{"fault without definitive discard", func(s *updateTxnSelection) { s.settlement = updateTxnNoSettlement }},
		{"discard lacks activating predecessor", func(s *updateTxnSelection) { s.previous = updateTxnProjection{} }},
		{"unrelated faulted entry", func(s *updateTxnSelection) { s.journal.rows.target.id.entry = "other-target-entry" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := discarded
			row.change(&input.selection)
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}

	committed := updateTxnFixture(16)
	updateTxnObserve(&committed, updateTxnRowActivated)
	committed.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluate(committed), updateTxnRollForward, updateHealthVerified, updateTxnClosedCommit)
	t.Run("health_proof_reference", func(t *testing.T) {
		rows := []struct {
			input   updateTxnInput
			outcome updateTxnOutcome
			reason  updateTxnReason
		}{
			{committed, updateTxnRollForward, updateTxnClosedCommit},
			{discarded, updateTxnAbort, updateTxnSelectedSource},
			{pending, updateTxnHold, updateTxnPendingSwitch},
		}
		for _, row := range rows {
			updateTxnWant(t, updateTxnEvaluate(row.input), row.outcome, updateHealthVerified, row.reason)

			changed := row.input
			// The completed event link and all switch bindings remain unchanged.
			changed.progress.entries[15].proof = "unused-health-proof"
			updateTxnWant(t, updateTxnEvaluate(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

			missing := row.input
			missing.progress.entries[15].proof = ""
			updateTxnWant(t, updateTxnEvaluate(missing), updateTxnHold, updateActivated, updateTxnInvalidProgress)

			missing = row.input
			missing.selection.binding.healthProof = ""
			updateTxnWant(t, updateTxnEvaluate(missing), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

			drift := row.input
			drift.selection.binding.healthProof = "unused-health-proof"
			updateTxnWant(t, updateTxnEvaluate(drift), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

			drift = row.input
			drift.selection.journal.rows.target.binding.healthProof = "unused-health-proof"
			updateTxnWant(t, updateTxnEvaluate(drift), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

			if row.input.selection.settlement != updateTxnNoSettlement {
				drift = row.input
				drift.selection.previous.rows.target.binding.healthProof = "unused-health-proof"
				updateTxnWant(t, updateTxnEvaluate(drift), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			}
		}
	})
	for _, row := range []struct {
		name    string
		state   updateTxnRowState
		outcome updateTxnOutcome
		reason  updateTxnReason
	}{
		{"role_closed", updateTxnRowActivated, updateTxnRollForward, updateTxnClosedCommit},
		{"role_discard", updateTxnRowFaulted, updateTxnAbort, updateTxnSelectedSource},
		{"role_pending", updateTxnRowActivating, updateTxnHold, updateTxnPendingSwitch},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(16)
			updateTxnObserve(&input, row.state)
			updateTxnWant(t, updateTxnEvaluate(input), row.outcome, updateHealthVerified, row.reason)

			health := &input.progress.entries[16-1]
			health.proof = health.link.id
			input.selection.binding.healthProof = health.proof
			input.selection.journal.rows.target.binding.healthProof = health.proof
			if row.state != updateTxnRowActivating {
				input.selection.previous.rows.target.binding.healthProof = health.proof
			}
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateActivated, updateTxnInvalidProgress)
		})
	}

	t.Run("stale observed global revision", func(t *testing.T) {
		input := committed
		input.selection.journal.revision--
		updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
	for _, row := range []struct {
		name   string
		change func(*updateTxnSelection)
	}{
		{"old projection", func(s *updateTxnSelection) { s.journal = provisional.preparation.expected.handoff.old }},
		{"mixed projection", func(s *updateTxnSelection) { s.journal.rows.source.state = updateTxnRowActivated }},
		{"unrelated rows revision", func(s *updateTxnSelection) { s.journal.rows.other = "changed-other-rows" }},
		{"unrelated change before activation", func(s *updateTxnSelection) { s.previous.rows.other = "changed-other-rows" }},
		{"replaced source receipt", func(s *updateTxnSelection) { s.journal.rows.source.receipt = "other-source-receipt" }},
		{"replaced target receipt", func(s *updateTxnSelection) { s.journal.rows.target.receipt = "other-target-receipt" }},
		{"mismatched target data", func(s *updateTxnSelection) { s.journal.rows.target.binding.data = "other-data" }},
		{"missing independent receipt", func(s *updateTxnSelection) { s.receipt = "" }},
		{"unconfirmed settlement", func(s *updateTxnSelection) { s.settlement = updateTxnNoSettlement }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := committed
			row.change(&input.selection)
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	t.Run("committed marker alone does not switch", func(t *testing.T) {
		input := updateTxnFixture(18)
		updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, updateCommitted, updateTxnUnsettledSelection)
	})
	for _, row := range []struct {
		name   string
		change func(*updateTxnHandoffPlan)
	}{
		{"missing headroom", func(plan *updateTxnHandoffPlan) { plan.limit = 0 }},
		{"insufficient headroom", func(plan *updateTxnHandoffPlan) { plan.limit = 22 }},
		{"overflowing headroom", func(plan *updateTxnHandoffPlan) { plan.old.revision = math.MaxUint64 - 2 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := pending
			row.change(&input.preparation.expected.handoff)
			input.preparation.observed = input.preparation.expected
			updateTxnWant(t, updateTxnEvaluate(input), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}
	t.Run("last representable revision", func(t *testing.T) {
		input := committed
		input.preparation.expected.handoff.old.revision = math.MaxUint64 - 3
		input.preparation.expected.handoff.limit = math.MaxUint64
		input.preparation.observed = input.preparation.expected
		input.selection.previous.revision = math.MaxUint64 - 1
		input.selection.journal.revision = math.MaxUint64
		updateTxnWant(t, updateTxnEvaluate(input), updateTxnRollForward, updateHealthVerified, updateTxnClosedCommit)
	})
}

func updateTxnPublicationFixture(kind updateTxnPublicationKind) (updateTxnPublicationCut, updateTxnPublicationObservation, updateTxnPublicationObservation) {
	key := updateTxnKey{installation: "installation", operation: "operation", generation: 7}
	cut := updateTxnPublicationCut{version: 1, kind: kind, intent: "intent", key: key, parent: "parent", object: "object"}
	switch kind {
	case updateTxnPublishIntent:
		cut.next = updateTxnLink{id: "intent", revision: 1}
	case updateTxnAppendEvidence:
		cut.previous = updateTxnLink{id: "event-2", revision: 2}
		cut.next = updateTxnLink{id: "event-3", revision: 3}
	case updateTxnPublishCommitEvidence:
		cut.previous = updateTxnLink{id: "event-16", revision: 16}
		cut.next = updateTxnLink{id: "commit-evidence", revision: 17}
		cut.binding = updateTxnBinding{intent: "intent", key: key, health: cut.previous, healthProof: "proof-16", data: "staged-data"}
	}
	old := updateTxnPublicationObservation{
		cut: cut, effect: updateTxnNoEffect, view: updateTxnViewOld,
		reopened: cut.previous, proof: updateTxnPublicationProof{reopened: true},
	}
	landed := updateTxnPublicationObservation{
		cut: cut, effect: updateTxnFullEffect, view: updateTxnViewNew, reopened: cut.next,
		proof: updateTxnPublicationProof{
			fullWrite: true, fileSync: true, closed: true, replaced: true, parentOpened: true, parentSync: true, reopened: true,
		},
	}
	return cut, old, landed
}

func updateTxnWantPublication(t *testing.T, got updateTxnPublicationResult, class updateTxnPublicationClass, failure updateTxnFailure) {
	t.Helper()
	if got != (updateTxnPublicationResult{class: class, primary: failure}) {
		t.Fatalf("publication (class %d, primary %d), want (%d, %d)", got.class, got.primary, class, failure)
	}
}

func TestUpdateTxnPublication(t *testing.T) {
	control, _, visible := updateTxnPublicationFixture(updateTxnAppendEvidence)
	visible.proof.parentSync = false
	if got := updateTxnClassifyPublication(control, visible, updateTxnParentSyncFailed); got != (updateTxnPublicationResult{
		class: updateTxnInconclusive, primary: updateTxnParentSyncFailed,
	}) {
		t.Fatal("visible-only publication without parent sync must remain uncertain and retain its failure")
	}

	for _, row := range []struct {
		name string
		kind updateTxnPublicationKind
	}{
		{"intent", updateTxnPublishIntent},
		{"append", updateTxnAppendEvidence},
		{"commit evidence", updateTxnPublishCommitEvidence},
	} {
		t.Run(row.name, func(t *testing.T) {
			cut, old, landed := updateTxnPublicationFixture(row.kind)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, updateTxnWriteFailed), updateTxnDefinitelyOld, updateTxnWriteFailed)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, 0), updateTxnDefinitelyNew, 0)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, updateTxnAcknowledgementLost), updateTxnDefinitelyNew, updateTxnAcknowledgementLost)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationObservation{}, updateTxnReopenFailed),
				updateTxnInconclusive, updateTxnReopenFailed)
			for _, check := range []struct {
				name   string
				change func(*updateTxnPublicationObservation)
			}{
				{"mixed effect", func(v *updateTxnPublicationObservation) { v.effect = updateTxnNoEffect }},
				{"old reopen", func(v *updateTxnPublicationObservation) { v.reopened = cut.previous }},
				{"partial write", func(v *updateTxnPublicationObservation) { v.proof.partial = true }},
				{"missing full write", func(v *updateTxnPublicationObservation) { v.proof.fullWrite = false }},
				{"landed without file sync", func(v *updateTxnPublicationObservation) { v.proof.fileSync = false }},
				{"landed without close", func(v *updateTxnPublicationObservation) { v.proof.closed = false }},
				{"no replacement", func(v *updateTxnPublicationObservation) { v.proof.replaced = false }},
				{"no opened parent", func(v *updateTxnPublicationObservation) { v.proof.parentOpened = false }},
				{"landed without parent sync", func(v *updateTxnPublicationObservation) { v.proof.parentSync = false }},
				{"no validated reopen", func(v *updateTxnPublicationObservation) { v.proof.reopened = false }},
				{"wrong parent", func(v *updateTxnPublicationObservation) { v.cut.parent = "other-parent" }},
				{"wrong object", func(v *updateTxnPublicationObservation) { v.cut.object = "other-object" }},
				{"wrong intent", func(v *updateTxnPublicationObservation) { v.cut.intent = "other-intent" }},
				{"wrong generation", func(v *updateTxnPublicationObservation) { v.cut.key.generation++ }},
				{"wrong predecessor", func(v *updateTxnPublicationObservation) { v.cut.previous.id = "other-predecessor" }},
				{"skipped successor", func(v *updateTxnPublicationObservation) { v.cut.next.revision++ }},
				{"wrong successor", func(v *updateTxnPublicationObservation) { v.cut.next.id = "other-successor" }},
				{"unknown version", func(v *updateTxnPublicationObservation) { v.cut.version++ }},
				{"unknown cut", func(v *updateTxnPublicationObservation) { v.cut.kind = 0 }},
			} {
				t.Run(check.name, func(t *testing.T) {
					changed := landed
					check.change(&changed)
					updateTxnWantPublication(t, updateTxnClassifyPublication(cut, changed, updateTxnReopenFailed),
						updateTxnInconclusive, updateTxnReopenFailed)
				})
			}
			noProof := old
			noProof.effect = 0
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, noProof, updateTxnReplaceFailed),
				updateTxnInconclusive, updateTxnReplaceFailed)
			wrongCut := landed
			wrongCut.cut.object = "other-object"
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, wrongCut, updateTxnCloseFailed),
				updateTxnInconclusive, updateTxnCloseFailed)
			unsynced := landed
			unsynced.proof.closed = false
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, unsynced, updateTxnCloseFailed),
				updateTxnInconclusive, updateTxnCloseFailed)
			unopened := landed
			unopened.proof.parentOpened = false
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, unopened, updateTxnParentOpenFailed),
				updateTxnInconclusive, updateTxnParentOpenFailed)
			for range 2 {
				updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, updateTxnCloseFailed),
					updateTxnDefinitelyNew, updateTxnCloseFailed)
			}
			equalInvalid := landed
			equalInvalid.cut.key.generation = 0
			updateTxnWantPublication(t, updateTxnClassifyPublication(equalInvalid.cut, equalInvalid, updateTxnSyncFailed),
				updateTxnInconclusive, updateTxnSyncFailed)
		})
	}
	t.Run("commit publication must link to prior completed health", func(t *testing.T) {
		cut, _, landed := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
		cut.binding.health.revision++
		landed.cut = cut
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, 0), updateTxnInconclusive, 0)
	})
	t.Run("health_completion_revision", func(t *testing.T) {
		cut, old, landed := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
		primary := updateTxnCloseFailed
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, primary), updateTxnDefinitelyNew, primary)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, primary), updateTxnDefinitelyOld, primary)

		earlier := cut
		earlier.binding.health.revision = 15
		landed.cut = earlier
		old.cut = earlier
		updateTxnWantPublication(t, updateTxnClassifyPublication(earlier, landed, primary), updateTxnInconclusive, primary)
		updateTxnWantPublication(t, updateTxnClassifyPublication(earlier, old, primary), updateTxnInconclusive, primary)

		for _, row := range []struct {
			name   string
			change func(*updateTxnPublicationCut)
		}{
			{"conflicting health link", func(v *updateTxnPublicationCut) { v.binding.health.id = "other-health" }},
			{"missing health proof", func(v *updateTxnPublicationCut) { v.binding.healthProof = "" }},
			{"health aliases successor", func(v *updateTxnPublicationCut) { v.binding.health.id = v.next.id }},
			{"health and predecessor alias intent", func(v *updateTxnPublicationCut) {
				v.previous.id = v.intent
				v.binding.health.id = v.intent
			}},
			{"successor reuses predecessor", func(v *updateTxnPublicationCut) { v.next.id = v.previous.id }},
			{"later predecessor", func(v *updateTxnPublicationCut) {
				v.previous.revision++
				v.next.revision++
				v.binding.health = v.previous
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				invalid := cut
				row.change(&invalid)
				landed.cut, landed.reopened = invalid, invalid.next
				old.cut, old.reopened = invalid, invalid.previous
				updateTxnWantPublication(t, updateTxnClassifyPublication(invalid, landed, primary), updateTxnInconclusive, primary)
				updateTxnWantPublication(t, updateTxnClassifyPublication(invalid, old, primary), updateTxnInconclusive, primary)
			})
		}
	})
	for _, row := range []struct {
		name  string
		alias func(updateTxnPublicationCut) string
	}{
		{"role_commit_intent", func(cut updateTxnPublicationCut) string { return cut.intent }},
		{"role_commit_previous", func(cut updateTxnPublicationCut) string { return cut.previous.id }},
		{"role_commit_next", func(cut updateTxnPublicationCut) string { return cut.next.id }},
	} {
		t.Run(row.name, func(t *testing.T) {
			cut, old, landed := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
			primary := updateTxnCloseFailed
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, primary), updateTxnDefinitelyOld, primary)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, primary), updateTxnDefinitelyNew, primary)

			cut.binding.healthProof = row.alias(cut)
			old.cut, landed.cut = cut, cut
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, primary), updateTxnInconclusive, primary)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, primary), updateTxnInconclusive, primary)
		})
	}

	t.Run("append respects bounded chain", func(t *testing.T) {
		cut, old, landed := updateTxnPublicationFixture(updateTxnAppendEvidence)
		cut.previous.revision = 17
		cut.next.revision = 18
		landed.cut, landed.reopened = cut, cut.next
		old.cut, old.reopened = cut, cut.previous
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, 0), updateTxnDefinitelyNew, 0)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, 0), updateTxnDefinitelyOld, 0)

		cut.previous.revision++
		cut.next.revision++
		landed.cut, landed.reopened = cut, cut.next
		old.cut, old.reopened = cut, cut.previous
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, landed, 0), updateTxnInconclusive, 0)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, old, 0), updateTxnInconclusive, 0)
	})
}

func TestUpdateTxnUnwired(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("cannot list Local Cell source")
	}
	sources := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal("cannot read Local Cell production source")
		}
		sources[name] = string(source)
	}
	for _, file := range []struct {
		name, identifier string
	}{
		{"update_transaction.go", "updateTxnEvaluate"},
		{"update_selector.go", "updateTxnSelect"},
	} {
		parsed, err := parser.ParseFile(token.NewFileSet(), file.name, sources[file.name], 0)
		if err != nil {
			t.Fatalf("%s must be valid production source", file.name)
		}
		found := false
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == file.identifier {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s lacks its private evaluator declaration", file.name)
		}
		sources["ordinary_reference.go"] = "package localcell\nfunc ordinaryReference() { _ = " + file.identifier + " }\n"
		violations := updateFoundationViolations(sources)
		delete(sources, "ordinary_reference.go")
		want := "ordinary_reference.go: ordinaryReference references update helper " + file.identifier
		if !slices.Contains(violations, want) {
			t.Fatalf("%s ordinary-reference fixture failed to flag the evaluator", file.name)
		}

		original := sources[file.name]
		sources[file.name] = original + "\nfunc UpdateTxnFixtureExport() {}\n"
		if !slices.Contains(updateFoundationViolations(sources), file.name+": update helper became public") {
			t.Fatalf("%s export fixture failed to flag the public helper", file.name)
		}
		sources[file.name] = original + "\nfunc init() {}\n"
		if !slices.Contains(updateFoundationViolations(sources), file.name+": update foundations contain init") {
			t.Fatalf("%s init fixture failed to flag initialization", file.name)
		}
		sources[file.name] = original
	}
	if violations := updateFoundationViolations(sources); len(violations) != 0 {
		t.Fatalf("original production sources have %d update foundation violations", len(violations))
	}
}
