package localcell

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateTxnObserverImage struct {
	name      string
	state     updateTxnRowState
	prestaged bool
}

var (
	updateTxnObserverActivated = updateTxnObserverImage{name: "activated", state: updateTxnRowActivated}
	updateTxnObserverImages    = [...]updateTxnObserverImage{
		{name: "unwritten"},
		{name: "prestaged", prestaged: true},
		{name: "staged", state: updateTxnRowStaged},
		{name: "activating", state: updateTxnRowActivating},
		updateTxnObserverActivated,
		{name: "faulted", state: updateTxnRowFaulted},
	}
)

func updateTxnSetBridge(input *updateTxnTestInput) {
	input.selection.bridge = &updateTxnBridgeEvidence{
		current: input.selection.journal, previous: input.continuity.previous,
		old: input.preparation.expected.handoff.old, count: input.progress.head.revision, continuous: true,
	}
}

func updateTxnEvaluateFresh(input updateTxnTestInput) updateTxnDecision {
	if input.selection.bridge != nil {
		bridge := *input.selection.bridge
		bridge.continuous = false
		input.selection.bridge = &bridge
	}
	return updateTxnEvaluate(input.updateTxnInput, updateTxnFresh{})
}

func updateTxnObserverFixture(count int, image updateTxnObserverImage) updateTxnTestInput {
	input := updateTxnFixture(count)
	if image.prestaged {
		plan := &input.preparation.expected.handoff
		plan.old.rows.target = updateTxnRow{id: plan.target, state: updateTxnRowStaged}
		input.preparation.observed = input.preparation.expected
		input.selection.journal = plan.old
	}
	if image.state != 0 {
		updateTxnObserve(&input, image.state)
	}
	updateTxnSetBridge(&input)
	return input
}

func TestUpdateTxnObserverMatrix(t *testing.T) {
	type expectation struct {
		outcome updateTxnOutcome
		reason  updateTxnReason
	}
	source := expectation{updateTxnAbort, updateTxnSelectedSource}
	impossible := expectation{updateTxnHold, updateTxnUnsettledSelection}
	pending := expectation{updateTxnHold, updateTxnPendingSwitch}
	target := expectation{updateTxnRollForward, updateTxnCommitObserved}
	cuts := [...]struct {
		completed updateState
		// Unwritten, prestaged, staged by this update, activating, activated, faulted.
		images [6]expectation
	}{
		{"", [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{"", [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updatePrepared, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updatePrepared, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateMaintenanceRequested, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateMaintenanceRequested, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateAcknowledged, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateAcknowledged, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateQuiesced, [6]expectation{source, source, impossible, impossible, impossible, impossible}},
		{updateQuiesced, [6]expectation{source, source, source, impossible, impossible, impossible}},
		{updateRecoveryVerified, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateRecoveryVerified, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateMigrating, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateMigrating, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateActivated, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateActivated, [6]expectation{impossible, source, source, impossible, impossible, impossible}},
		{updateHealthVerified, [6]expectation{impossible, source, source, pending, target, source}},
		{updateHealthVerified, [6]expectation{impossible, impossible, impossible, impossible, target, impossible}},
		{updateCommitted, [6]expectation{impossible, impossible, impossible, impossible, target, impossible}},
	}
	for count, cut := range cuts {
		for index, image := range updateTxnObserverImages {
			input := updateTxnObserverFixture(count, image)
			want := cut.images[index]
			name := fmt.Sprintf("%02d/%s", count, image.name)
			if want == impossible {
				name += "/impossible"
			}
			t.Run(name+"/continuous", func(t *testing.T) {
				updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, input.continuity), want.outcome, cut.completed, want.reason)
			})
			t.Run(name+"/fresh", func(t *testing.T) {
				updateTxnWant(t, updateTxnEvaluateFresh(input), want.outcome, cut.completed, want.reason)
			})
		}
	}
	t.Run("committed_cache_without_an_activated_target", func(t *testing.T) {
		input := updateTxnFixture(18)
		input.cache = updateTxnCache{presence: updateTxnPresent, event: input.progress.entries[17]}
		updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, input.continuity), updateTxnHold, updateCommitted, updateTxnUnsettledSelection)
		updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnHold, updateCommitted, updateTxnUnsettledSelection)
	})
}

func updateTxnRestartObserver(input *updateTxnTestInput, boot, ticks string, pid int) {
	process := boot + "-" + ticks
	input.preparation.owner.boot, input.preparation.owner.process = boot, process
	input.exclusion.boot, input.exclusion.process = boot, process
	input.preparation.owner.pid, input.exclusion.pid = pid, pid
}

func TestUpdateTxnObserverRestart(t *testing.T) {
	for _, image := range updateTxnObserverImages {
		input := updateTxnObserverFixture(16, image)
		before := updateTxnEvaluate(input.updateTxnInput, input.continuity)
		for _, row := range []struct {
			name, boot string
		}{
			{"new_boot", updateTxnRestartBoot},
			{"reused_boot", input.preparation.expectedOwner.boot},
		} {
			t.Run(image.name+"/"+row.name, func(t *testing.T) {
				restarted := input
				updateTxnRestartObserver(&restarted, row.boot, "85", input.preparation.expectedOwner.pid+1)
				updateTxnWant(t, updateTxnEvaluateFresh(restarted), before.outcome, before.completed, before.reason)
			})
		}
	}

	input := updateTxnFixture(16)
	for _, row := range []struct {
		name, boot, ticks string
	}{
		{"boot", updateTxnRestartBoot, "84"},
		{"process", input.preparation.expectedOwner.boot, "85"},
	} {
		t.Run("continuity_changed/"+row.name, func(t *testing.T) {
			changed := input
			updateTxnRestartObserver(&changed, row.boot, row.ticks, input.preparation.expectedOwner.pid)
			updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, "", updateTxnContinuousMismatch)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*updateTxnOwner)
	}{
		{"boot", func(owner *updateTxnOwner) {
			owner.boot, owner.process = updateTxnRestartBoot, updateTxnRestartBoot+"-84"
		}},
		{"process", func(owner *updateTxnOwner) { owner.process = owner.boot + "-85" }},
	} {
		t.Run("recorded_witness_changed/"+row.name, func(t *testing.T) {
			changed := input
			updateTxnRestartObserver(&changed, updateTxnRestartBoot, "85", input.preparation.expectedOwner.pid+1)
			row.change(&changed.progress.entries[15].subject.owner)
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateActivated, updateTxnInvalidProgress)
		})
	}
}

func TestUpdateTxnObserverStableMembers(t *testing.T) {
	input := updateTxnObserverFixture(16, updateTxnObserverActivated)
	for _, member := range []struct {
		name  string
		field func(*updateTxnOwner) *string
	}{
		{"installation", func(owner *updateTxnOwner) *string { return &owner.identity }},
		{"directory", func(owner *updateTxnOwner) *string { return &owner.directory }},
		{"host", func(owner *updateTxnOwner) *string { return &owner.host }},
		{"configuration", func(owner *updateTxnOwner) *string { return &owner.configuration }},
	} {
		for _, row := range []struct {
			name, value string
			want        updateTxnReason
		}{
			{"different", strings.Repeat("0", 64), updateTxnStableMemberMismatch},
			{"unreadable", "", updateTxnStableMemberUnreadable},
			{"malformed", "invalid/member", updateTxnStableMemberUnreadable},
			{"uppercase_digest", strings.Repeat("A", 64), updateTxnStableMemberUnreadable},
		} {
			t.Run(member.name+"/"+row.name, func(t *testing.T) {
				changed := input
				*member.field(&changed.preparation.owner) = row.value
				updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, "", row.want)
				updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", row.want)
			})
		}
		t.Run(member.name+"/both_unreadable", func(t *testing.T) {
			changed := input
			*member.field(&changed.preparation.owner) = ""
			*member.field(&changed.preparation.expectedOwner) = ""
			updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, "", updateTxnStableMemberUnreadable)
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnStableMemberUnreadable)
		})
	}
}

func TestUpdateTxnObserverExclusion(t *testing.T) {
	for _, image := range updateTxnObserverImages {
		// These cuts include abort, go forward, and hold for a pending switch.
		t.Run(image.name+"/missing", func(t *testing.T) {
			input := updateTxnObserverFixture(16, image)
			input.exclusion = updateTxnExclusion{}
			updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, input.continuity), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
			updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
		})
	}
	input := updateTxnObserverFixture(16, updateTxnObserverActivated)
	updateTxnRestartObserver(&input, updateTxnRestartBoot, "85", input.preparation.expectedOwner.pid+1)
	for _, row := range []struct {
		name   string
		change func(*updateTxnExclusion)
	}{
		{"status", func(proof *updateTxnExclusion) { proof.status = updateTxnAbsent }},
		{"subject_intent", func(proof *updateTxnExclusion) { proof.subject.intent = "other-intent" }},
		{"subject_installation", func(proof *updateTxnExclusion) { proof.subject.key.installation = "other-installation" }},
		{"subject_operation", func(proof *updateTxnExclusion) { proof.subject.key.operation = "other-operation" }},
		{"subject_generation", func(proof *updateTxnExclusion) { proof.subject.key.generation++ }},
		{"subject_identity", func(proof *updateTxnExclusion) { proof.subject.owner.identity = "other-owner" }},
		{"subject_directory", func(proof *updateTxnExclusion) { proof.subject.owner.directory = "other-directory" }},
		{"subject_host", func(proof *updateTxnExclusion) { proof.subject.owner.host = "other-host" }},
		{"subject_configuration", func(proof *updateTxnExclusion) { proof.subject.owner.configuration = "other-config" }},
		{"subject_boot", func(proof *updateTxnExclusion) { proof.subject.owner.boot = "other-boot" }},
		{"subject_process", func(proof *updateTxnExclusion) { proof.subject.owner.process = "other-process" }},
		{"subject_fence_operation", func(proof *updateTxnExclusion) { proof.subject.owner.fence.OperationID = "other-operation" }},
		{"subject_fence_generation", func(proof *updateTxnExclusion) { proof.subject.owner.fence.Generation++ }},
		{"subject_fence_incarnation", func(proof *updateTxnExclusion) {
			proof.subject.owner.fence.Since = proof.subject.owner.fence.Since.Add(time.Second)
		}},
		{"evaluator_boot", func(proof *updateTxnExclusion) { proof.boot = input.preparation.expectedOwner.boot }},
		{"evaluator_process", func(proof *updateTxnExclusion) { proof.process = input.preparation.expectedOwner.process }},
		{"head_id", func(proof *updateTxnExclusion) { proof.head.id = "other-head" }},
		{"head_revision", func(proof *updateTxnExclusion) { proof.head.revision-- }},
		{"journal_revision", func(proof *updateTxnExclusion) { proof.journalRevision-- }},
		{"proof_id_absent", func(proof *updateTxnExclusion) { proof.proof = "" }},
		{"proof_id_malformed", func(proof *updateTxnExclusion) { proof.proof = "invalid/proof" }},
		{"proof_id_different", func(proof *updateTxnExclusion) { proof.proof = "different-proof" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed.exclusion)
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
		})
	}
	t.Run("expected_proof_absent", func(t *testing.T) {
		changed := input
		changed.exclusionProof = ""
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	})
	t.Run("matching_malformed_proof", func(t *testing.T) {
		changed := input
		changed.exclusionProof, changed.exclusion.proof = "invalid/proof", "invalid/proof"
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	})
	t.Run("matching_malformed_boot", func(t *testing.T) {
		changed := input
		changed.preparation.owner.boot, changed.exclusion.boot = "invalid-boot", "invalid-boot"
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("matching_malformed_process", func(t *testing.T) {
		changed := input
		changed.preparation.owner.process, changed.exclusion.process = changed.preparation.owner.boot+"-085", changed.preparation.owner.boot+"-085"
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("unsettled_without_exclusion", func(t *testing.T) {
		changed := input
		changed.selection.journal.revision--
		changed.exclusion = updateTxnExclusion{}
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnMissingExclusion)
	})
	t.Run("proved_absence", func(t *testing.T) {
		proof := updateTxnAbsence{installation: "installation", directory: "directory", status: updateTxnAbsent}
		input := updateTxnInput{presence: updateTxnAbsent, expectedAbsence: proof, observedAbsence: proof}
		updateTxnWant(t, updateTxnEvaluate(input, updateTxnFresh{}), updateTxnNothing, "", updateTxnVerifiedAbsent)
		updateTxnWant(t, updateTxnEvaluate(input, updateTxnContinuous{}), updateTxnNothing, "", updateTxnVerifiedAbsent)
		t.Run("unknown_observer", func(t *testing.T) {
			updateTxnWant(t, updateTxnEvaluate(input, nil), updateTxnHold, "", updateTxnUnverified)
		})
		t.Run("continuous_previous", func(t *testing.T) {
			observer := updateTxnContinuous{previous: updateTxnFixture(0).selection.journal}
			updateTxnWant(t, updateTxnEvaluate(input, observer), updateTxnHold, "", updateTxnUnverified)
		})
	})
}

func TestUpdateTxnObserverReport(t *testing.T) {
	input := updateTxnObserverFixture(16, updateTxnObserverActivated)
	t.Run("fresh", func(t *testing.T) {
		if got := updateTxnObserverReport(updateTxnFresh{}, input.exclusion); got !=
			"Fresh observer at handoff journal revision 23 with proof observed-exclusion. Preparation witnesses were recorded and were not compared." {
			t.Fatalf("fresh observer report = %q", got)
		}
	})
	t.Run("continuous", func(t *testing.T) {
		if got := updateTxnObserverReport(input.continuity, input.exclusion); got != "" {
			t.Fatalf("continuous observer report = %q, want empty", got)
		}
	})
}

func updateTxnObserverBindingFixture() updateTxnTestInput {
	input := updateTxnFixture(16)
	intent := &input.preparation.expected
	intent.sourceBinding = update.Binding{
		Intent: "earlier-intent", Installation: intent.key.installation, Operation: "earlier-operation", Generation: uint64(intent.priorHighWater),
		HealthLink: "earlier-health", HealthRevision: 16, HealthProof: update.Digest([]byte("earlier-proof")), CandidateData: intent.sourceData,
	}
	intent.handoff.old.rows.source.binding = update.BindingCommitment(intent.sourceBinding)
	input.preparation.observed = *intent
	updateTxnObserve(&input, updateTxnRowActivated)
	return input
}

var updateTxnObserverBindingMembers = [...]struct {
	name   string
	change func(*update.Binding)
}{
	{"intent", func(b *update.Binding) { b.Intent = "different-intent" }},
	{"installation", func(b *update.Binding) { b.Installation = "different-installation" }},
	{"operation", func(b *update.Binding) { b.Operation = "different-operation" }},
	{"generation", func(b *update.Binding) { b.Generation-- }},
	{"health_id", func(b *update.Binding) { b.HealthLink = "different-health" }},
	{"health_revision", func(b *update.Binding) { b.HealthRevision-- }},
	{"health_proof", func(b *update.Binding) { b.HealthProof = update.Digest([]byte("different-proof")) }},
	{"data", func(b *update.Binding) { b.CandidateData = "different-data" }},
}

func TestUpdateTxnObserverRows(t *testing.T) {
	input := updateTxnObserverBindingFixture()
	updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	for _, row := range []struct {
		name   string
		change func(*updateTxnRows)
	}{
		{"source_generation", func(rows *updateTxnRows) { rows.source.id.generation = "different-generation" }},
		{"source_entry", func(rows *updateTxnRows) { rows.source.id.entry = "different-entry" }},
		{"source_digest", func(rows *updateTxnRows) { rows.source.id.components.ManifestDigest = strings.Repeat("c", 64) }},
		{"source_channel", func(rows *updateTxnRows) { rows.source.id.components.Channel = "different" }},
		{"source_sequence", func(rows *updateTxnRows) { rows.source.id.components.Sequence-- }},
		{"source_tag", func(rows *updateTxnRows) { rows.source.id.components.Tag = "different" }},
		{"source_state", func(rows *updateTxnRows) { rows.source.state = updateTxnRowActivated }},
		{"source_receipt", func(rows *updateTxnRows) { rows.source.receipt = "different-receipt" }},
		{"source_binding", func(rows *updateTxnRows) { rows.source.binding = "" }},
		{"target_generation", func(rows *updateTxnRows) { rows.target.id.generation = "different-generation" }},
		{"target_entry", func(rows *updateTxnRows) { rows.target.id.entry = "different-entry" }},
		{"target_digest", func(rows *updateTxnRows) { rows.target.id.components.ManifestDigest = strings.Repeat("d", 64) }},
		{"target_channel", func(rows *updateTxnRows) { rows.target.id.components.Channel = "different" }},
		{"target_sequence", func(rows *updateTxnRows) { rows.target.id.components.Sequence++ }},
		{"target_tag", func(rows *updateTxnRows) { rows.target.id.components.Tag = "different" }},
		{"target_state", func(rows *updateTxnRows) { rows.target.state = updateTxnRowFaulted }},
		{"target_receipt", func(rows *updateTxnRows) { rows.target.receipt = "different-receipt" }},
		{"other", func(rows *updateTxnRows) { rows.other = "different-other-rows" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed.selection.journal.rows)
			updateTxnSetBridge(&changed)
			updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	for _, member := range updateTxnObserverBindingMembers {
		t.Run("source_binding_"+member.name, func(t *testing.T) {
			changed := input
			binding := changed.preparation.expected.sourceBinding
			member.change(&binding)
			changed.selection.journal.rows.source.binding = update.BindingCommitment(binding)
			updateTxnSetBridge(&changed)
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			changed.selection.bridge.previous.rows.source.binding = changed.selection.journal.rows.source.binding
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
		t.Run("target_binding_"+member.name, func(t *testing.T) {
			changed := input
			binding := updateTxnTestBinding(input)
			member.change(&binding)
			changed.selection.journal.rows.target.binding = update.BindingCommitment(binding)
			updateTxnSetBridge(&changed)
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
			changed.selection.bridge.previous.rows.target.binding = changed.selection.journal.rows.target.binding
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
	t.Run("current_revision", func(t *testing.T) {
		changed := input
		changed.selection.journal.revision--
		changed.exclusion.journalRevision = changed.selection.journal.revision
		updateTxnSetBridge(&changed)
		updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
	t.Run("continuous_previous_revision", func(t *testing.T) {
		changed := input
		changed.continuity.previous.revision--
		updateTxnSetBridge(&changed)
		updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, changed.continuity), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
	})
}

func TestUpdateTxnObserverSourceBinding(t *testing.T) {
	input := updateTxnObserverBindingFixture()
	updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	for _, member := range updateTxnObserverBindingMembers {
		t.Run("preimage_"+member.name, func(t *testing.T) {
			changed := input
			member.change(&changed.preparation.expected.sourceBinding)
			changed.preparation.observed = changed.preparation.expected
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*updateTxnIntent)
	}{
		{"installation", func(intent *updateTxnIntent) { intent.sourceBinding.Installation = "different-installation" }},
		{"operation", func(intent *updateTxnIntent) { intent.sourceBinding.Operation = intent.key.operation }},
		{"generation", func(intent *updateTxnIntent) { intent.sourceBinding.Generation = uint64(intent.priorHighWater) + 1 }},
		{"zero_generation", func(intent *updateTxnIntent) { intent.sourceBinding.Generation = 0 }},
		{"data", func(intent *updateTxnIntent) { intent.sourceBinding.CandidateData = intent.stagedData }},
		{"zero_health_revision", func(intent *updateTxnIntent) { intent.sourceBinding.HealthRevision = 0 }},
		{"malformed_intent", func(intent *updateTxnIntent) { intent.sourceBinding.Intent = "invalid/intent" }},
		{"malformed_operation", func(intent *updateTxnIntent) { intent.sourceBinding.Operation = "invalid/operation" }},
		{"malformed_health_link", func(intent *updateTxnIntent) { intent.sourceBinding.HealthLink = "invalid/health" }},
		{"malformed_health_proof", func(intent *updateTxnIntent) { intent.sourceBinding.HealthProof = "invalid/proof" }},
		{"health_proof_label", func(intent *updateTxnIntent) { intent.sourceBinding.HealthProof = "proof" }},
		{"missing_health_proof", func(intent *updateTxnIntent) { intent.sourceBinding.HealthProof = "" }},
		{"other_health_revision", func(intent *updateTxnIntent) { intent.sourceBinding.HealthRevision++ }},
		{"reused_intent_link", func(intent *updateTxnIntent) { intent.sourceBinding.HealthLink = intent.sourceBinding.Intent }},
	} {
		t.Run("committed_"+row.name, func(t *testing.T) {
			changed := input
			intent := &changed.preparation.expected
			row.change(intent)
			intent.handoff.old.rows.source.binding = update.BindingCommitment(intent.sourceBinding)
			changed.preparation.observed = *intent
			updateTxnObserve(&changed, updateTxnRowActivated)
			updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}
	t.Run("commitment_without_preimage", func(t *testing.T) {
		changed := input
		changed.preparation.expected.sourceBinding = update.Binding{}
		changed.preparation.observed = changed.preparation.expected
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("preimage_without_commitment", func(t *testing.T) {
		changed := input
		changed.preparation.expected.handoff.old.rows.source.binding = ""
		changed.preparation.observed = changed.preparation.expected
		updateTxnObserve(&changed, updateTxnRowActivated)
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
}

func TestUpdateTxnObserverBindingShape(t *testing.T) {
	input := updateTxnObserverBindingFixture()
	plan := input.preparation.expected.handoff
	if !updateTxnValidHandoffPlan(plan) {
		t.Fatal("handoff plan refused a valid source commitment")
	}
	for _, row := range []struct {
		name, commitment string
	}{
		{"short", strings.Repeat("a", 63)},
		{"uppercase", strings.Repeat("A", 64)},
		{"nonhex", strings.Repeat("g", 64)},
	} {
		t.Run("plan_source_"+row.name, func(t *testing.T) {
			changed := plan
			changed.old.rows.source.binding = row.commitment
			if updateTxnValidHandoffPlan(changed) {
				t.Fatal("handoff plan accepted a malformed source commitment")
			}
		})
	}
	for _, image := range updateTxnObserverImages {
		if image.state == 0 || image.state == updateTxnRowStaged {
			continue
		}
		updateTxnObserve(&input, image.state)
		projection := input.selection.journal
		if !updateTxnValidProjection(projection) {
			t.Fatalf("projection refused valid commitments in %s", image.name)
		}
		for _, row := range []struct {
			name, commitment string
			target           bool
		}{
			{"source_malformed", strings.Repeat("A", 64), false},
			{"target_malformed", strings.Repeat("A", 64), true},
			{"target_missing", "", true},
		} {
			t.Run(image.name+"/"+row.name, func(t *testing.T) {
				changed := projection
				if row.target {
					changed.rows.target.binding = row.commitment
				} else {
					changed.rows.source.binding = row.commitment
				}
				if updateTxnValidProjection(changed) {
					t.Fatal("projection accepted an invalid commitment")
				}
			})
		}
	}
	t.Run("staged_target_bound", func(t *testing.T) {
		updateTxnObserve(&input, updateTxnRowStaged)
		projection := input.selection.journal
		projection.rows.target.binding = update.BindingCommitment(updateTxnTestBinding(input))
		if updateTxnValidProjection(projection) {
			t.Fatal("staged projection accepted a target commitment")
		}
	})
}

func TestUpdateTxnObserverPrevious(t *testing.T) {
	for _, image := range updateTxnObserverImages {
		t.Run(image.name, func(t *testing.T) {
			input := updateTxnObserverFixture(16, image)
			got, settlement, ok := updateTxnRebuildPrevious(input.preparation.expected.handoff, input.selection.journal)
			if !ok || got != input.continuity.previous || settlement != input.continuity.settlement {
				t.Fatalf("rebuilt previous and settlement did not match the independently supplied continuous image (ok %t)", ok)
			}
		})
	}
	t.Run("preserve_unrelated_rows", func(t *testing.T) {
		input := updateTxnObserverFixture(16, updateTxnObserverActivated)
		input.selection.journal.rows.other = "different-journal-rows"
		want := input.continuity.previous
		want.rows.other = "different-journal-rows"
		got, settlement, ok := updateTxnRebuildPrevious(input.preparation.expected.handoff, input.selection.journal)
		if !ok || got != want || settlement != updateTxnDefinitiveCommit {
			t.Fatal("rebuilt previous did not preserve the observed unrelated rows")
		}
	})
	t.Run("advancing_a_prestaged_target", func(t *testing.T) {
		input := updateTxnObserverFixture(16, updateTxnObserverActivated)
		plan := &input.preparation.expected.handoff
		plan.old.revision++
		input.preparation.expected.stopEpoch = plan.old.revision
		plan.old.rows.target = updateTxnRow{id: plan.target, state: updateTxnRowStaged}
		plan.limit++
		input.preparation.observed = input.preparation.expected
		got, settlement, ok := updateTxnRebuildPrevious(*plan, input.selection.journal)
		if !ok || got != input.continuity.previous || settlement != updateTxnDefinitiveCommit {
			t.Fatalf("rebuilt previous or settlement differs for a previously staged target (ok %t)", ok)
		}
		updateTxnSetBridge(&input)
		updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	})
	for _, row := range []struct {
		name string
		base uint64
	}{
		{"revision_one", 1},
		{"largest_revisions", math.MaxUint64 - 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, image := range updateTxnObserverImages {
				t.Run(image.name, func(t *testing.T) {
					input := updateTxnObserverFixture(16, image)
					old := input.preparation.expected.handoff.old.revision
					before := updateTxnEvaluate(input.updateTxnInput, input.continuity)
					input.preparation.expected.handoff.old.revision = row.base
					input.preparation.expected.stopEpoch = row.base
					input.preparation.expected.handoff.limit = row.base + 3
					input.preparation.observed = input.preparation.expected
					input.selection.journal.revision = row.base + (input.selection.journal.revision - old)
					input.exclusion.journalRevision = input.selection.journal.revision
					if input.continuity.previous.revision != 0 {
						input.continuity.previous.revision = row.base + (input.continuity.previous.revision - old)
					}
					updateTxnSetBridge(&input)
					updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, input.continuity), before.outcome, before.completed, before.reason)
					updateTxnWant(t, updateTxnEvaluateFresh(input), before.outcome, before.completed, before.reason)
				})
			}
		})
	}
	for _, row := range []struct {
		name     string
		revision uint64
	}{
		{"previous_revision_zero", 1},
		{"previous_revision_below_zero", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnObserverFixture(16, updateTxnObserverActivated)
			input.selection.journal.revision = row.revision
			input.exclusion.journalRevision = row.revision
			if _, _, ok := updateTxnRebuildPrevious(input.preparation.expected.handoff, input.selection.journal); ok {
				t.Fatal("rebuilt an out-of-range previous revision")
			}
			updateTxnSetBridge(&input)
			updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnHold, updateHealthVerified, updateTxnUnsettledSelection)
		})
	}
}
