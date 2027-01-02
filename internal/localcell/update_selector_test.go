package localcell

import (
	"errors"
	"go/ast"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/bridge"
)

func updateTxnTestBinding(input updateTxnTestInput) update.Binding {
	intent := input.preparation.expected
	proof := input.progress.entries[15].proof
	if proof == "" {
		// Premature images still carry a well-formed commitment.
		proof = updateTxnTestHealthProof
	}
	return update.Binding{
		Intent: intent.id, Installation: intent.key.installation, Operation: intent.key.operation, Generation: uint64(intent.key.generation),
		HealthLink: "event-16", HealthRevision: 16, HealthProof: proof, CandidateData: intent.stagedData,
	}
}

// The fixture supplies separate snapshots for the previous and observed journal.
func updateTxnObserve(input *updateTxnTestInput, state updateTxnRowState) {
	intent := input.preparation.expected
	old := intent.handoff.old
	staged := old
	continuity := updateTxnContinuous{}
	if staged.rows.target == (updateTxnRow{}) {
		staged.revision++
		staged.rows.target = updateTxnRow{id: intent.handoff.target, state: updateTxnRowStaged}
		continuity.previous = old
	}
	selection := updateTxnSelection{journal: staged}
	if state != updateTxnRowStaged {
		binding := update.BindingCommitment(updateTxnTestBinding(*input))
		activating := staged
		activating.revision++
		activating.rows.target.state = updateTxnRowActivating
		activating.rows.target.binding = binding
		selection = updateTxnSelection{journal: activating}
		continuity.previous = staged
		switch state {
		case updateTxnRowFaulted:
			continuity.previous = activating
			selection.journal.revision++
			selection.journal.rows.target.state = updateTxnRowFaulted
			continuity.settlement = updateTxnExplicitDiscard
		case updateTxnRowActivated:
			continuity.previous = activating
			selection.journal.revision++
			selection.journal.rows.source.state = updateTxnRowSuperseded
			selection.journal.rows.target.state = updateTxnRowActivated
			selection.journal.rows.target.receipt = "target-receipt"
			selection.receipt = "target-receipt"
			continuity.settlement = updateTxnDefinitiveCommit
		}
	}
	input.selection, input.continuity = selection, continuity
	input.exclusion.journalRevision = selection.journal.revision
	updateTxnSetBridge(input)
}

func updateTxnBridgedFixture(t *testing.T, root string, continuous bool, operation string) (updateTxnTestInput, update.HandoffSelection) {
	t.Helper()
	const source, target = "stable-13-aaaaaaaaaaaaaaaa", "stable-14-bbbbbbbbbbbbbbbb"
	const installed = "1d79846711a71b078173e8cd66708a1d" + "f0ef2525aeb8aac9a6a83ce76b4f9dd4"
	sourceAnchor := trust.HandoffAnchor{Document: strings.Repeat("a", 64), Installed: installed}
	targetAnchor := trust.HandoffAnchor{Document: strings.Repeat("b", 64), Installed: installed}
	member := trust.HandoffHostMember{Path: "host", Role: "service_host", Size: 10, Digest: strings.Repeat("c", 64)}
	receipt := func(name string) *trust.ActivationReceipt {
		return &trust.ActivationReceipt{
			Version: 1, Generation: name, Host: filepath.Join(root, "payload", name, member.Role, member.Path),
			Identity: trust.HostIdentity{Size: int64(member.Size), Digest: member.Digest},
		}
	}
	plan := bridge.HandoffPlan{
		Old: trust.HandoffJournal{Version: 2, Revision: 20, Generations: map[string]trust.HandoffRecord{
			source: {State: "activated", Revision: 11, Predecessor: &trust.HandoffPredecessor{},
				Receipt: receipt(source), StagingAnchor: sourceAnchor},
		}},
		Source: source, Target: target, TargetAnchor: targetAnchor, Limit: 23,
	}
	binding := update.Binding{Intent: "intent", Installation: "installation", Operation: operation, Generation: 7,
		HealthLink: "event-16", HealthRevision: 16, HealthProof: updateTxnTestHealthProof, CandidateData: "staged-data"}
	bound := update.BindingCommitment(binding)
	before := plan.Old
	before.Generations = maps.Clone(plan.Old.Generations)
	before.Revision = 22
	before.Generations[target] = trust.HandoffRecord{
		State: "activating", StagingAnchor: targetAnchor, UpdateBinding: &bound,
		Predecessor: &trust.HandoffPredecessor{Generation: source, Revision: 11},
	}
	targetReceipt := receipt(target)
	committed := before.Generations[target]
	committed.State, committed.Revision, committed.Receipt = "activated", 23, targetReceipt
	superseded := before.Generations[source]
	superseded.State = "superseded"
	journal := before
	journal.Generations = maps.Clone(before.Generations)
	journal.Revision, journal.Generations[source], journal.Generations[target] = 23, superseded, committed
	sourceMember, targetMember := member, member
	sourceMember.Generation, sourceMember.Document = source, sourceAnchor.Document
	targetMember.Generation, targetMember.Document = target, targetAnchor.Document
	evidence := bridge.HandoffEvidence{
		Trust: trust.StateSnapshot{Installed: map[string]trust.InstalledRecord{
			sourceAnchor.Document: {}, targetAnchor.Document: {},
		}},
		Root: root, Source: sourceMember, Target: targetMember,
		Binding: binding, Receipt: targetReceipt, Count: 16,
	}
	if continuous {
		evidence.Before = &before
	}
	admitted, reason := bridge.Handoff(plan, journal, evidence)
	if reason != "" {
		t.Fatalf("constructing a bridge: %s", reason)
	}
	evidenceValue := admitted.Projection()
	current, old := evidenceValue.Current, evidenceValue.Old
	input := updateTxnFixture(16)
	intent := &input.preparation.expected
	model := &intent.handoff
	model.old.rows.source.id.generation, model.old.rows.source.id.entry = source, old.Source.Entry
	model.old.rows.source.receipt, model.old.rows.other = old.Source.Receipt, old.Other
	model.target.generation, model.target.entry = target, current.Target.Entry
	input.preparation.observed = *intent
	updateTxnObserve(&input, updateTxnRowActivated)
	selection, ok := updateTxnAdmitSelection(*model, evidenceValue)
	if !ok {
		t.Fatal("the selector refused the admitted bridge")
	}
	input.selection = selection
	return input, evidenceValue
}

func TestUpdateTxnBridgeSelection(t *testing.T) {
	root := t.TempDir()
	fresh, _ := updateTxnBridgedFixture(t, root, false, "operation")
	retained, _ := updateTxnBridgedFixture(t, root, true, "operation")
	updateTxnWant(t, updateTxnEvaluate(fresh.updateTxnInput, updateTxnFresh{}), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	updateTxnWant(t, updateTxnEvaluateContinuous(retained), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	for _, row := range []struct {
		name   string
		change func(*updateTxnBridgeEvidence)
	}{
		{"current", func(b *updateTxnBridgeEvidence) { b.current.rows.target.receipt = "changed" }},
		{"previous", func(b *updateTxnBridgeEvidence) { b.previous.revision-- }},
		{"old", func(b *updateTxnBridgeEvidence) { b.old.rows.other = "changed" }},
		{"count", func(b *updateTxnBridgeEvidence) { b.count++ }},
		{"observer", func(b *updateTxnBridgeEvidence) { b.continuous = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := fresh
			input.selection.bridge = new(*fresh.selection.bridge)
			row.change(input.selection.bridge)
			updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, updateTxnFresh{}), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	for _, row := range []struct {
		name     string
		input    updateTxnTestInput
		observer updateTxnObserver
	}{
		{"missing_fresh", fresh, updateTxnFresh{}},
		{"missing_continuous", retained, retained.continuity},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.input.selection.bridge = nil
			updateTxnWant(t, updateTxnEvaluate(row.input.updateTxnInput, row.observer), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	t.Run("foreign_operation", func(t *testing.T) {
		foreign, _ := updateTxnBridgedFixture(t, root, false, "other-operation")
		input := fresh
		input.selection.bridge = foreign.selection.bridge
		updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, updateTxnFresh{}), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

		// The foreign journal agrees with its bridge but commits a different operation.
		input.selection.journal.rows.target.binding = foreign.selection.bridge.current.rows.target.binding
		updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, updateTxnFresh{}), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
	t.Run("continuous_needs_retained_before_read", func(t *testing.T) {
		retained.selection.bridge = fresh.selection.bridge
		updateTxnWant(t, updateTxnEvaluateContinuous(retained), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
}

func TestUpdateTxnAdmitSelection(t *testing.T) {
	input, evidence := updateTxnBridgedFixture(t, t.TempDir(), false, "operation")
	plan := input.preparation.expected.handoff
	for _, row := range []struct {
		name   string
		change func(*update.HandoffSelection)
	}{
		{"foreign_source_generation", func(s *update.HandoffSelection) { s.Current.Source.Generation = "elsewhere" }},
		{"foreign_target_entry", func(s *update.HandoffSelection) { s.Previous.Target.Entry = "elsewhere" }},
		{"foreign_old_source_entry", func(s *update.HandoffSelection) { s.Old.Source.Entry = "elsewhere" }},
		{"unknown_state", func(s *update.HandoffSelection) { s.Previous.Target.State = "unknown" }},
		{"no_current", func(s *update.HandoffSelection) {
			s.Current, s.Revision, s.Meaning, s.Receipt = update.HandoffProjection{}, 0, update.HandoffOld, ""
		}},
		{"revision", func(s *update.HandoffSelection) { s.Revision++ }},
		{"meaning", func(s *update.HandoffSelection) { s.Meaning = update.HandoffActivating }},
		{"independent_receipt", func(s *update.HandoffSelection) { s.Receipt = "elsewhere" }},
		{"wrong_old", func(s *update.HandoffSelection) { s.Old.Revision++ }},
		{"zero", func(s *update.HandoffSelection) { *s = update.HandoffSelection{} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := evidence
			row.change(&changed)
			if selection, ok := updateTxnAdmitSelection(plan, changed); ok || selection != (updateTxnSelection{}) {
				t.Fatal("selector admitted altered evidence")
			}
		})
	}
	if got := input.selection.journal.rows; got.source.id != plan.old.rows.source.id || got.target.id != plan.target {
		t.Fatal("selection did not retain the prepared component labels")
	}
}

func TestUpdateTxnHealthProofShape(t *testing.T) {
	for _, row := range []struct{ name, proof string }{
		{"word", "proof-16"},
		{"upper_case", strings.ToUpper(updateTxnTestHealthProof)},
		{"prefixed", "sha256-" + updateTxnTestHealthProof},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(16)
			updateTxnObserve(&input, updateTxnRowStaged)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updateHealthVerified, updateTxnSelectedSource)
			input.progress.entries[15].proof = row.proof
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateActivated, updateTxnInvalidProgress)
		})
	}
	t.Run("commit_without_health_event", func(t *testing.T) {
		input := updateTxnFixture(15)
		updateTxnObserve(&input, updateTxnRowActivated)
		binding := updateTxnTestBinding(input)
		binding.HealthLink, binding.HealthRevision, binding.HealthProof = "", 0, ""
		input.selection.journal.rows.target.binding = update.BindingCommitment(binding)
		input.continuity.previous.rows.target.binding = input.selection.journal.rows.target.binding
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateActivated, updateTxnUnsettledSelection)
	})
}

func TestUpdateTxnSelector(t *testing.T) {
	provisional := updateTxnFixture(14)
	updateTxnWant(t, updateTxnEvaluateContinuous(provisional), updateTxnHold, updateActivated, updateTxnUnsettledSelection)
	updateTxnObserve(&provisional, updateTxnRowStaged)
	updateTxnWant(t, updateTxnEvaluateContinuous(provisional), updateTxnAbort, updateActivated, updateTxnSelectedSource)
	t.Run("already staged at preparation", func(t *testing.T) {
		input := provisional
		input.preparation.expected.handoff.old = input.selection.journal
		input.preparation.expected.stopEpoch = input.selection.journal.revision
		input.preparation.expected.handoff.limit = 24
		input.preparation.observed = input.preparation.expected
		input.continuity.previous = updateTxnProjection{}
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updateActivated, updateTxnSelectedSource)
	})
	t.Run("prior update binding on stable source", func(t *testing.T) {
		input := updateTxnFixture(2)
		intent := &input.preparation.expected
		intent.sourceBinding = update.Binding{
			Intent: "earlier-intent", Installation: "installation", Operation: "earlier-operation", Generation: 6,
			HealthLink: "earlier-health", HealthRevision: 16, HealthProof: update.Digest([]byte("earlier-proof")), CandidateData: "source-data",
		}
		intent.handoff.old.rows.source.binding = update.BindingCommitment(intent.sourceBinding)
		input.preparation.observed = *intent
		input.selection.journal = intent.handoff.old
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)
	})

	for _, row := range []struct {
		name  string
		alias func(update.Binding) string
	}{
		{"role_binding_intent", func(binding update.Binding) string { return binding.Intent }},
		{"role_binding_health", func(binding update.Binding) string { return binding.HealthLink }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(2)
			intent := &input.preparation.expected
			intent.sourceBinding = update.Binding{
				Intent: update.Digest([]byte("earlier-intent")), Installation: "installation", Operation: "earlier-operation", Generation: 6,
				HealthLink: update.Digest([]byte("earlier-health")), HealthRevision: 16,
				HealthProof: update.Digest([]byte("earlier-proof")), CandidateData: "source-data",
			}
			intent.handoff.old.rows.source.binding = update.BindingCommitment(intent.sourceBinding)
			input.preparation.observed = input.preparation.expected
			input.selection.journal = input.preparation.expected.handoff.old
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)

			intent.sourceBinding.HealthProof = row.alias(intent.sourceBinding)
			intent.handoff.old.rows.source.binding = update.BindingCommitment(intent.sourceBinding)
			input.preparation.observed = *intent
			input.selection.journal = intent.handoff.old
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, "", updateTxnInvalidPreparation)

			cut, _, _ := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
			active := cut.binding
			if !updateTxnValidBinding(active) {
				t.Fatal("valid active binding refused")
			}
			active.healthProof = row.alias(updateTxnTestBinding(updateTxnFixture(16)))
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
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateActivated, updateTxnUnsettledSelection)
		})
	}

	pending := updateTxnFixture(16)
	updateTxnObserve(&pending, updateTxnRowActivating)
	updateTxnWant(t, updateTxnEvaluateContinuous(pending), updateTxnHold, updateHealthVerified, updateTxnPendingSwitch)
	pendingWithoutExclusion := pending
	pendingWithoutExclusion.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluateContinuous(pendingWithoutExclusion), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)

	discarded := updateTxnFixture(16)
	updateTxnObserve(&discarded, updateTxnRowFaulted)
	updateTxnWant(t, updateTxnEvaluateContinuous(discarded), updateTxnAbort, updateHealthVerified, updateTxnSelectedSource)
	discardedWithoutExclusion := discarded
	discardedWithoutExclusion.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluateContinuous(discardedWithoutExclusion), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	for _, row := range []struct {
		name   string
		change func(*updateTxnSelection)
	}{
		{"mismatched operation binding", func(s *updateTxnSelection) {
			binding := updateTxnTestBinding(discarded)
			binding.Operation = "other-operation"
			s.journal.rows.target.binding = update.BindingCommitment(binding)
		}},
		{"mismatched health binding", func(s *updateTxnSelection) {
			binding := updateTxnTestBinding(discarded)
			binding.HealthLink = "other-health"
			s.journal.rows.target.binding = update.BindingCommitment(binding)
		}},
		{"unbound fault", func(s *updateTxnSelection) { s.journal.rows.target.binding = "" }},
		{"unrelated faulted entry", func(s *updateTxnSelection) { s.journal.rows.target.id.entry = "other-target-entry" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := discarded
			row.change(&input.selection)
			input.exclusion.journalRevision = input.selection.journal.revision
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}

	committed := updateTxnFixture(16)
	updateTxnObserve(&committed, updateTxnRowActivated)
	updateTxnWant(t, updateTxnEvaluateContinuous(committed), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	committedWithoutExclusion := committed
	committedWithoutExclusion.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluateContinuous(committedWithoutExclusion), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	t.Run("health_proof_reference", func(t *testing.T) {
		rows := []struct {
			input   updateTxnTestInput
			outcome updateTxnOutcome
			reason  updateTxnReason
		}{
			{committed, updateTxnRollForward, updateTxnCommitObserved},
			{discarded, updateTxnAbort, updateTxnSelectedSource},
			{pending, updateTxnHold, updateTxnPendingSwitch},
		}
		for _, row := range rows {
			updateTxnWant(t, updateTxnEvaluateContinuous(row.input), row.outcome, updateHealthVerified, row.reason)

			changed := row.input
			// The completed event link and all switch bindings remain unchanged.
			changed.progress.entries[15].proof = update.Digest([]byte("unused-health-proof"))
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)

			missing := row.input
			missing.progress.entries[15].proof = ""
			updateTxnWant(t, updateTxnEvaluateContinuous(missing), updateTxnHold, updateActivated, updateTxnInvalidProgress)

			for _, proof := range []string{"", update.Digest([]byte("unused-health-proof"))} {
				drift := row.input
				binding := updateTxnTestBinding(drift)
				binding.HealthProof = proof
				drift.selection.journal.rows.target.binding = update.BindingCommitment(binding)
				updateTxnSetBridge(&drift)
				updateTxnWant(t, updateTxnEvaluateContinuous(drift), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			}

			if row.input.continuity.settlement != updateTxnNoSettlement {
				drift := row.input
				binding := updateTxnTestBinding(drift)
				binding.HealthProof = update.Digest([]byte("unused-health-proof"))
				drift.continuity.previous.rows.target.binding = update.BindingCommitment(binding)
				updateTxnSetBridge(&drift)
				updateTxnWant(t, updateTxnEvaluateContinuous(drift), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			}
		}
	})
	for _, row := range []struct {
		name    string
		state   updateTxnRowState
		outcome updateTxnOutcome
		reason  updateTxnReason
	}{
		{"role_commit", updateTxnRowActivated, updateTxnRollForward, updateTxnCommitObserved},
		{"role_discard", updateTxnRowFaulted, updateTxnAbort, updateTxnSelectedSource},
		{"role_pending", updateTxnRowActivating, updateTxnHold, updateTxnPendingSwitch},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(16)
			updateTxnObserve(&input, row.state)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), row.outcome, updateHealthVerified, row.reason)

			health := &input.progress.entries[16-1]
			// Use a digest-shaped link to isolate role aliasing from proof syntax.
			health.link.id = health.proof
			input.progress.head = health.link
			input.exclusion.head = health.link
			binding := updateTxnTestBinding(input)
			binding.HealthLink = health.link.id
			input.selection.journal.rows.target.binding = update.BindingCommitment(binding)
			if row.state != updateTxnRowActivating {
				input.continuity.previous.rows.target.binding = input.selection.journal.rows.target.binding
			}
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateActivated, updateTxnInvalidProgress)
		})
	}

	t.Run("stale observed global revision", func(t *testing.T) {
		input := committed
		input.selection.journal.revision--
		input.exclusion.journalRevision--
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
	for _, row := range []struct {
		name   string
		change func(*updateTxnSelection)
	}{
		{"old projection", func(s *updateTxnSelection) { s.journal = provisional.preparation.expected.handoff.old }},
		{"mixed projection", func(s *updateTxnSelection) { s.journal.rows.source.state = updateTxnRowActivated }},
		{"unrelated rows revision", func(s *updateTxnSelection) { s.journal.rows.other = "changed-other-rows" }},
		{"replaced source receipt", func(s *updateTxnSelection) { s.journal.rows.source.receipt = "other-source-receipt" }},
		{"replaced target receipt", func(s *updateTxnSelection) { s.journal.rows.target.receipt = "other-target-receipt" }},
		{"mismatched target data", func(s *updateTxnSelection) {
			binding := updateTxnTestBinding(committed)
			binding.CandidateData = "other-data"
			s.journal.rows.target.binding = update.BindingCommitment(binding)
		}},
		{"missing independent receipt", func(s *updateTxnSelection) { s.receipt = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := committed
			row.change(&input.selection)
			input.exclusion.journalRevision = input.selection.journal.revision
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	for _, row := range []struct {
		name   string
		input  updateTxnTestInput
		change func(*updateTxnContinuous)
	}{
		{"fault without definitive discard", discarded, func(s *updateTxnContinuous) { s.settlement = updateTxnNoSettlement }},
		{"missing binding observation", discarded, func(s *updateTxnContinuous) { s.previous.rows.target.binding = "" }},
		{"discard lacks activating predecessor", discarded, func(s *updateTxnContinuous) { s.previous = updateTxnProjection{} }},
		{"unrelated change before activation", committed, func(s *updateTxnContinuous) { s.previous.rows.other = "changed-other-rows" }},
		{"unconfirmed settlement", committed, func(s *updateTxnContinuous) { s.settlement = updateTxnNoSettlement }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := row.input
			row.change(&input.continuity)
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	t.Run("committed marker alone does not switch", func(t *testing.T) {
		input := updateTxnFixture(18)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateCommitted, updateTxnUnsettledSelection)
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
			input.preparation.expected.stopEpoch = input.preparation.expected.handoff.old.revision
			input.preparation.observed = input.preparation.expected
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}
	t.Run("last representable revision", func(t *testing.T) {
		input := committed
		input.preparation.expected.handoff.old.revision = math.MaxUint64 - 3
		input.preparation.expected.stopEpoch = math.MaxUint64 - 3
		input.preparation.expected.handoff.limit = math.MaxUint64
		input.preparation.observed = input.preparation.expected
		input.continuity.previous.revision = math.MaxUint64 - 1
		input.selection.journal.revision = math.MaxUint64
		input.exclusion.journalRevision = math.MaxUint64
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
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
		cut.binding = updateTxnBinding{intent: "intent", key: key, health: cut.previous, healthProof: updateTxnTestHealthProof, data: "staged-data"}
	}
	old := updateTxnPublicationObservation{
		cut: cut, effect: updateTxnNoEffect, view: updateTxnViewOld,
		reopened: cut.previous, proof: updateTxnPublicationProof{reopened: true}, authorCheck: updateTxnViewOld,
	}
	landed := updateTxnPublicationObservation{
		cut: cut, effect: updateTxnFullEffect, view: updateTxnViewNew, reopened: cut.next, authorCheck: updateTxnViewNew,
		proof: updateTxnPublicationProof{
			fullWrite: true, fileSync: true, closed: true, replaced: true, parentOpened: true, parentSync: true, reopened: true,
		},
	}
	return cut, old, landed
}

func updateTxnWantPublication(t *testing.T, got updateTxnPublicationResult, class updateTxnPublicationClass, failure updateTxnFailure) {
	t.Helper()
	if got.class != class || got.primary != failure {
		t.Fatalf("publication (class %d, primary %d), want (%d, %d)", got.class, got.primary, class, failure)
	}
}

func TestUpdateTxnPublication(t *testing.T) {
	control, _, visible := updateTxnPublicationFixture(updateTxnAppendEvidence)
	visible.proof.parentSync = false
	updateTxnWantPublication(t, updateTxnClassifyPublication(control, updateTxnPublicationAuthor, visible, updateTxnParentSyncFailed),
		updateTxnInconclusive, updateTxnParentSyncFailed)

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
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, updateTxnWriteFailed), updateTxnDefinitelyOld, updateTxnWriteFailed)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, 0), updateTxnDefinitelyNew, 0)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, updateTxnAcknowledgementLost), updateTxnDefinitelyNew, updateTxnAcknowledgementLost)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, updateTxnPublicationObservation{}, updateTxnReopenFailed),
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
					updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, changed, updateTxnAcknowledgementLost),
						updateTxnInconclusive, updateTxnAcknowledgementLost)
				})
			}
			noProof := old
			noProof.effect = 0
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, noProof, updateTxnReplaceFailed),
				updateTxnInconclusive, updateTxnReplaceFailed)
			wrongCut := landed
			wrongCut.cut.object = "other-object"
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, wrongCut, updateTxnCloseFailed),
				updateTxnInconclusive, updateTxnCloseFailed)
			unsynced := landed
			unsynced.proof.closed = false
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, unsynced, updateTxnCloseFailed),
				updateTxnInconclusive, updateTxnCloseFailed)
			unopened := landed
			unopened.proof.parentOpened = false
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, unopened, updateTxnParentOpenFailed),
				updateTxnInconclusive, updateTxnParentOpenFailed)
			equalInvalid := landed
			equalInvalid.cut.key.generation = 0
			updateTxnWantPublication(t, updateTxnClassifyPublication(equalInvalid.cut, updateTxnPublicationAuthor, equalInvalid, updateTxnSyncFailed),
				updateTxnInconclusive, updateTxnSyncFailed)
		})
	}
	t.Run("commit publication must link to prior completed health", func(t *testing.T) {
		cut, _, landed := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
		cut.binding.health.revision++
		landed.cut = cut
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, 0), updateTxnInconclusive, 0)
	})
	t.Run("health_completion_revision", func(t *testing.T) {
		cut, old, landed := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
		primary := updateTxnAcknowledgementLost
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, primary), updateTxnDefinitelyNew, primary)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, primary), updateTxnDefinitelyOld, primary)

		earlier := cut
		earlier.binding.health.revision = 15
		landed.cut = earlier
		old.cut = earlier
		updateTxnWantPublication(t, updateTxnClassifyPublication(earlier, updateTxnPublicationAuthor, landed, primary), updateTxnInconclusive, primary)
		updateTxnWantPublication(t, updateTxnClassifyPublication(earlier, updateTxnPublicationAuthor, old, primary), updateTxnInconclusive, primary)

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
				updateTxnWantPublication(t, updateTxnClassifyPublication(invalid, updateTxnPublicationAuthor, landed, primary), updateTxnInconclusive, primary)
				updateTxnWantPublication(t, updateTxnClassifyPublication(invalid, updateTxnPublicationAuthor, old, primary), updateTxnInconclusive, primary)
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
			primary := updateTxnAcknowledgementLost
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, primary), updateTxnDefinitelyOld, primary)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, primary), updateTxnDefinitelyNew, primary)

			cut.binding.healthProof = row.alias(cut)
			old.cut, landed.cut = cut, cut
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, primary), updateTxnInconclusive, primary)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, primary), updateTxnInconclusive, primary)
		})
	}

	t.Run("append respects bounded chain", func(t *testing.T) {
		cut, old, landed := updateTxnPublicationFixture(updateTxnAppendEvidence)
		cut.previous.revision = 17
		cut.next.revision = 18
		landed.cut, landed.reopened = cut, cut.next
		old.cut, old.reopened = cut, cut.previous
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, 0), updateTxnDefinitelyNew, 0)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, 0), updateTxnDefinitelyOld, 0)

		cut.previous.revision++
		cut.next.revision++
		landed.cut, landed.reopened = cut, cut.next
		old.cut, old.reopened = cut, cut.previous
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, 0), updateTxnInconclusive, 0)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, old, 0), updateTxnInconclusive, 0)
	})
}

func TestUpdateTxnPublicationOrigin(t *testing.T) {
	cut, old, landed := updateTxnPublicationFixture(updateTxnAppendEvidence)
	t.Run("author_write_and_reopen_failed", func(t *testing.T) {
		attempt := old
		attempt.view, attempt.reopened, attempt.proof.reopened = 0, updateTxnLink{}, false
		attempt.authorCheck = updateTxnViewReopenFailed
		want := updateTxnPublicationResult{
			class: updateTxnInconclusive, primary: updateTxnWriteFailed, authorCheck: updateTxnViewReopenFailed,
		}
		if got := updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, attempt, updateTxnWriteFailed); got != want {
			t.Fatal("classification did not retain both the write failure and the failed original check")
		}
		reread := old
		reread.authorCheck = attempt.authorCheck
		if got := updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, reread, updateTxnWriteFailed); got != want {
			t.Fatal("the author's later read settled the failed original check")
		}
		reread.effect = 0
		reread.proof = updateTxnPublicationProof{fileSync: true, parentOpened: true, parentSync: true, reopened: true}
		want.class = updateTxnDefinitelyOld
		if got := updateTxnClassifyPublication(cut, updateTxnPublicationLaterHolder, reread, updateTxnWriteFailed); got != want {
			t.Fatal("the independent synchronized holder failed to settle while retaining both original failures")
		}
	})
	t.Run("author_close_failed_before_new_read", func(t *testing.T) {
		want := updateTxnPublicationResult{
			class: updateTxnInconclusive, primary: updateTxnCloseFailed, authorCheck: updateTxnViewNew,
		}
		if got := updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, updateTxnCloseFailed); got != want {
			t.Fatal("a visible new record overrode the author's failed close")
		}
	})
	t.Run("lost_acknowledgement_preserves_new", func(t *testing.T) {
		want := updateTxnPublicationResult{
			class: updateTxnDefinitelyNew, primary: updateTxnAcknowledgementLost, authorCheck: updateTxnViewNew,
		}
		if got := updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, landed, updateTxnAcknowledgementLost); got != want {
			t.Fatal("lost acknowledgement overrode a complete publication")
		}
	})
	for _, row := range []struct {
		name     string
		observed updateTxnPublicationObservation
		want     updateTxnPublicationClass
	}{
		{"old", old, updateTxnDefinitelyOld},
		{"new", landed, updateTxnDefinitelyNew},
	} {
		t.Run(row.name+"_later_holder", func(t *testing.T) {
			read := row.observed
			read.effect = 0
			read.authorCheck = updateTxnViewReopenFailed
			read.proof = updateTxnPublicationProof{fileSync: true, parentOpened: true, parentSync: true, reopened: true}
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationLaterHolder, read, updateTxnReopenFailed),
				row.want, updateTxnReopenFailed)
		})
		t.Run(row.name+"_author_reread", func(t *testing.T) {
			read := row.observed
			read.proof = updateTxnPublicationProof{fileSync: true, parentOpened: true, parentSync: true, reopened: true}
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, read, updateTxnParentSyncFailed),
				updateTxnInconclusive, updateTxnParentSyncFailed)
		})
		t.Run(row.name+"_author_retries_failed_reopen", func(t *testing.T) {
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationAuthor, row.observed, updateTxnReopenFailed),
				updateTxnInconclusive, updateTxnReopenFailed)
		})
	}
	t.Run("later_holder_requires_old_link", func(t *testing.T) {
		read := old
		read.reopened.id = "unrelated-link"
		read.proof = updateTxnPublicationProof{fileSync: true, parentOpened: true, parentSync: true, reopened: true}
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationLaterHolder, read, 0), updateTxnInconclusive, 0)
	})
	t.Run("unknown_origin", func(t *testing.T) {
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, 0, landed, 0), updateTxnInconclusive, 0)
	})

	read := landed
	read.effect = 0
	read.proof = updateTxnPublicationProof{fileSync: true, parentOpened: true, parentSync: true, reopened: true}
	for _, row := range []struct {
		name   string
		change func(*updateTxnPublicationObservation)
	}{
		{"file_sync", func(v *updateTxnPublicationObservation) { v.proof.fileSync = false }},
		{"parent_open", func(v *updateTxnPublicationObservation) { v.proof.parentOpened = false }},
		{"parent_sync", func(v *updateTxnPublicationObservation) { v.proof.parentSync = false }},
		{"reread", func(v *updateTxnPublicationObservation) { v.proof.reopened = false }},
		{"partial", func(v *updateTxnPublicationObservation) { v.proof.partial = true }},
		{"cut", func(v *updateTxnPublicationObservation) { v.cut.parent = "other-parent" }},
		{"link", func(v *updateTxnPublicationObservation) { v.reopened = cut.previous }},
		{"view", func(v *updateTxnPublicationObservation) { v.view = 0 }},
	} {
		t.Run("later_holder_requires_"+row.name, func(t *testing.T) {
			changed := read
			row.change(&changed)
			updateTxnWantPublication(t, updateTxnClassifyPublication(cut, updateTxnPublicationLaterHolder, changed, 0), updateTxnInconclusive, 0)
		})
	}
}

func updateTxnTrustPublicationView(check trust.UpdatePublicationCheck) updateTxnPublicationView {
	switch check {
	case trust.UpdatePublicationOld:
		return updateTxnViewOld
	case trust.UpdatePublicationNew:
		return updateTxnViewNew
	case trust.UpdatePublicationUnreadable:
		return updateTxnViewReopenFailed
	default:
		return 0
	}
}

func updateTxnTrustPublicationObservation(cut updateTxnPublicationCut, author, seen trust.UpdatePublicationEvidence) (updateTxnPublicationOrigin, updateTxnPublicationObservation) {
	observation := updateTxnPublicationObservation{authorCheck: updateTxnTrustPublicationView(author.Stages.Check)}
	if !seen.Holds || seen.Record != author.Record || seen.Prior != author.Prior || seen.PriorPresent != author.PriorPresent || seen.Next != author.Next {
		return 0, observation
	}
	var origin updateTxnPublicationOrigin
	switch {
	case seen.Attempt == 0 && seen.FirstError == nil:
		origin = updateTxnPublicationLaterHolder
	case seen.Attempt != 0 && seen.Attempt == author.Attempt:
		origin = updateTxnPublicationAuthor
		if seen.Stages.Renamed {
			observation.effect = updateTxnFullEffect
		} else if !seen.Stages.RenameTried {
			observation.effect = updateTxnNoEffect
		}
	default:
		return 0, observation
	}
	observation.cut = cut
	stages := seen.Stages
	observation.proof = updateTxnPublicationProof{
		fullWrite: stages.FullWrite, fileSync: stages.FileSynced, closed: stages.Closed, replaced: stages.Renamed,
		parentOpened: stages.ParentOpened, parentSync: stages.ParentSynced, reopened: stages.Reopened, partial: stages.PartialWrite,
	}
	switch updateTxnTrustPublicationView(stages.Check) {
	case updateTxnViewOld:
		observation.view, observation.reopened = updateTxnViewOld, cut.previous
	case updateTxnViewNew:
		observation.view, observation.reopened = updateTxnViewNew, cut.next
	}
	return origin, observation
}

func TestUpdateTxnTrustPublicationEvidence(t *testing.T) {
	for _, record := range []struct {
		name string
		kind trust.UpdatePublicationRecord
	}{
		{"handoff", trust.UpdatePublicationHandoff},
		{"trust_state", trust.UpdatePublicationTrustState},
	} {
		t.Run(record.name, func(t *testing.T) {
			cut, _, _ := updateTxnPublicationFixture(updateTxnAppendEvidence)
			evidence := trust.UpdatePublicationEvidence{
				Record: record.kind, Prior: [32]byte{1}, Next: [32]byte{2},
				PriorPresent: true, Attempt: 1, Holds: true,
			}
			cutErr := errors.New("publication interrupted")
			check := func(name string, author, seen trust.UpdatePublicationEvidence, primary updateTxnFailure, want updateTxnPublicationClass) {
				t.Run(name, func(t *testing.T) {
					origin, observed := updateTxnTrustPublicationObservation(cut, author, seen)
					got := updateTxnClassifyPublication(cut, origin, observed, primary)
					updateTxnWantPublication(t, got, want, primary)
					if got.authorCheck != updateTxnTrustPublicationView(author.Stages.Check) {
						t.Fatal("publication lost the author's original check")
					}
				})
			}
			authorCut := func(name string, primary updateTxnFailure, want updateTxnPublicationClass) {
				author := evidence
				if primary != 0 {
					author.FirstError = cutErr
				}
				check(name, author, author, primary, want)
			}

			authorCut("before_attempt", updateTxnWriteFailed, updateTxnInconclusive)
			evidence.Stages.Attempted, evidence.Stages.Reopened, evidence.Stages.Check = true, true, trust.UpdatePublicationOld
			authorCut("pending_created", updateTxnWriteFailed, updateTxnDefinitelyOld)
			unreadable := evidence
			unreadable.Stages.Reopened, unreadable.Stages.Check, unreadable.FirstError = false, trust.UpdatePublicationUnreadable, cutErr
			check("author_reads_old_again", unreadable, evidence, updateTxnWriteFailed, updateTxnInconclusive)
			evidence.Stages.PartialWrite = true
			authorCut("partial_write", updateTxnWriteFailed, updateTxnInconclusive)
			evidence.Stages.PartialWrite, evidence.Stages.FullWrite = false, true
			authorCut("full_write", updateTxnSyncFailed, updateTxnDefinitelyOld)
			evidence.Stages.FileSynced = true
			authorCut("file_synced", updateTxnCloseFailed, updateTxnDefinitelyOld)
			evidence.Stages.Closed = true
			authorCut("closed", updateTxnReplaceFailed, updateTxnDefinitelyOld)
			evidence.Stages.RenameTried = true
			evidence.Stages.Renamed, evidence.Stages.Reopened, evidence.Stages.Check = true, false, trust.UpdatePublicationNew
			authorCut("renamed", updateTxnParentOpenFailed, updateTxnInconclusive)
			evidence.Stages.ParentOpened = true
			authorCut("parent_opened", updateTxnParentSyncFailed, updateTxnInconclusive)
			evidence.Stages.ParentSynced = true
			authorCut("diagnostic_read_with_lost_acknowledgement", updateTxnAcknowledgementLost, updateTxnInconclusive)
			evidence.Stages.Check = trust.UpdatePublicationUnreadable
			authorCut("parent_synced_without_read", updateTxnReopenFailed, updateTxnInconclusive)
			author := evidence
			author.FirstError = cutErr
			evidence.Stages.Reopened, evidence.Stages.Check = true, trust.UpdatePublicationNew
			authorCut("original_read", 0, updateTxnDefinitelyNew)
			authorCut("lost_acknowledgement", updateTxnAcknowledgementLost, updateTxnDefinitelyNew)
			check("author_reads_new_again", author, evidence, updateTxnReopenFailed, updateTxnInconclusive)
			differentAttempt := evidence
			differentAttempt.Attempt++
			check("different_attempt", evidence, differentAttempt, 0, updateTxnInconclusive)

			later := evidence
			later.Attempt = 0
			later.Stages = trust.UpdatePublicationStages{
				FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true, Check: trust.UpdatePublicationNew,
			}
			check("independent_holder_new", author, later, updateTxnReopenFailed, updateTxnDefinitelyNew)
			later.Stages.Check = trust.UpdatePublicationOld
			check("independent_holder_old", author, later, updateTxnReopenFailed, updateTxnDefinitelyOld)
			later.Stages.Check = trust.UpdatePublicationOther
			check("independent_holder_other", author, later, updateTxnReopenFailed, updateTxnInconclusive)
			later.Stages.Check = trust.UpdatePublicationUnreadable
			check("independent_holder_read_failed", author, later, updateTxnReopenFailed, updateTxnInconclusive)

			later.Stages.Check = trust.UpdatePublicationNew
			for _, row := range []struct {
				name   string
				change func(*trust.UpdatePublicationEvidence)
			}{
				{"lost_holds", func(v *trust.UpdatePublicationEvidence) { v.Holds = false }},
				{"unrecognized_record", func(v *trust.UpdatePublicationEvidence) { v.Record = 0 }},
				{"different_prior", func(v *trust.UpdatePublicationEvidence) { v.Prior[0]++ }},
				{"different_prior_presence", func(v *trust.UpdatePublicationEvidence) { v.PriorPresent = false }},
				{"different_next", func(v *trust.UpdatePublicationEvidence) { v.Next[0]++ }},
				{"independent_error", func(v *trust.UpdatePublicationEvidence) { v.FirstError = cutErr }},
				{"independent_file_unsynced", func(v *trust.UpdatePublicationEvidence) { v.Stages.FileSynced = false }},
				{"independent_parent_unopened", func(v *trust.UpdatePublicationEvidence) { v.Stages.ParentOpened = false }},
				{"independent_parent_unsynced", func(v *trust.UpdatePublicationEvidence) { v.Stages.ParentSynced = false }},
				{"independent_reread_unverified", func(v *trust.UpdatePublicationEvidence) { v.Stages.Reopened = false }},
			} {
				wrong := later
				row.change(&wrong)
				check(row.name, author, wrong, updateTxnReopenFailed, updateTxnInconclusive)
			}
		})
	}
}

func TestUpdateTxnUnwired(t *testing.T) {
	var row sourceParses
	defer row.close()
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
		retainSource(name, sources[name])
	}
	for _, file := range []struct {
		name, receiver, identifier string
	}{
		{"update_transaction.go", "", "updateTxnEvaluate"},
		{"update_transaction.go", "", "updateTxnValidSchemas"},
		{"update_transaction.go", "", "updateTxnSourceBindingMatches"},
		{"update_transaction.go", "", "updateTxnCompareOwner"},
		{"update_transaction.go", "", "updateTxnObserverReport"},
		{"update_transaction.go", "updateTxnContinuous", "updateTxnObserver"},
		{"update_transaction.go", "updateTxnFresh", "updateTxnObserver"},
		{"update_selector.go", "", "updateTxnSelect"},
		{"update_selector.go", "", "updateTxnRebuildPrevious"},
		{"update_selector.go", "", "updateTxnSelectObserved"},
		{"update_selector.go", "", "updateTxnClassifyPublication"},
	} {
		parsed, err := row.parse(file.name, sources[file.name], 0)
		if err != nil {
			t.Fatalf("%s must be valid production source", file.name)
		}
		found := false
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == file.identifier && updateReceiverName(fn) == file.receiver {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s lacks private declaration %s %s", file.name, file.receiver, file.identifier)
		}
		reference, verb := file.identifier, "references"
		if file.receiver != "" {
			reference, verb = "("+file.receiver+"{})."+file.identifier, "selects"
		}
		sources["ordinary_reference.go"] = "package localcell\nfunc ordinaryReference() { _ = " + reference + " }\n"
		violations := updateFoundationViolations(sources)
		delete(sources, "ordinary_reference.go")
		want := "ordinary_reference.go: ordinaryReference " + verb + " update helper " + file.identifier
		if !slices.Contains(violations, want) {
			t.Fatalf("%s ordinary-reference fixture failed to flag %s", file.name, reference)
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
	for _, name := range []string{"publishUpdateRecord", "settleUpdateRecord", "withUpdatePublication", "checkPublicationEffect"} {
		t.Run(name, func(t *testing.T) {
			const file = "ordinary_reference.go"
			sources[file] = "package localcell\nfunc ordinaryReference(session any) { _ = session." + name + " }\n"
			defer delete(sources, file)
			want := []string{
				file + ": ordinaryReference references update helper " + name,
				file + ": ordinaryReference selects update helper " + name,
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if violations := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(violations, want) {
					t.Fatalf("trust publication reference yielded %q, want %q", violations, want)
				}
			}
		})
	}
	if violations := updateFoundationViolations(sources); len(violations) != 0 {
		t.Fatalf("original production sources have %d update foundation violations", len(violations))
	}
}
