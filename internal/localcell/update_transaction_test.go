package localcell

import (
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const updateTxnTestBoot = "linux-993dec2a-a76a-43a5-a4a2-639b6af30237"
const updateTxnRestartBoot = "linux-993dec2a-a76a-43a5-a4a2-639b6af30238"

// The portable fixture pins a canonical revision 16 envelope for its synthetic
// subject. TestUpdateTxnWrittenHealthProof checks the separate Linux subject.
var updateTxnTestHealthProof = update.Digest(fmt.Appendf(nil,
	`{"Version":1,"Event":"event-16","Kind":"health-evidence","Subject":%q,"Body":%q}`,
	update.Digest([]byte(`update-progress-proof-v1 "installation" "operation" 7 "intent" 16 "event-15" 15`)),
	base64.StdEncoding.EncodeToString([]byte(`{"version":1,"sql_target":"`+strings.Repeat("d", 64)+`","live":"AP8B"}`))))

func TestUpdateFixedCauses(t *testing.T) {
	for cause, want := range map[fixedCause]string{
		errMaintenanceFenceActive: "local_maintenance_fence_active",
		errUpdatePartialState:     "local_update_partial_state",
	} {
		if cause.Error() != want {
			t.Fatal("update fixed cause changed")
		}
	}
}

type updateTxnTestInput struct {
	updateTxnInput
	continuity updateTxnContinuous
}

func updateTxnEvaluateContinuous(input updateTxnTestInput) updateTxnDecision {
	return updateTxnEvaluate(input.updateTxnInput, input.continuity)
}

func updateTxnFixture(count int) updateTxnTestInput {
	intent := updateTxnIntent{
		version: 1, id: "intent",
		key:            updateTxnKey{installation: "installation", operation: "operation", generation: 7},
		priorHighWater: 6, highWaterScope: "retained-counter", priorDescriptor: "old-descriptor",
		platform: "linux", principal: "managed-layout", account: "local-account",
		source: updateComponentSetIdentity{ManifestDigest: strings.Repeat("a", 64), Channel: "stable", Sequence: 13, Tag: "before"},
		target: updateComponentSetIdentity{ManifestDigest: strings.Repeat("b", 64), Channel: "stable", Sequence: 14, Tag: "after"},
		layout: 1, pg: 16, schemaFrom: update.Schemas{Core: 70, Sync: 30}, schemaTo: update.Schemas{Core: 71, Sync: 31},
		channel: "linux_package", channelAction: "managed", service: updateTxnServiceEnabled,
		stopEpoch: 20, sourceLineage: "source-lineage", sourceData: "source-data", stagedData: "staged-data",
		spaceReservation: "space", custody: "custody", migration: updateTxnMigration{digest: strings.Repeat("c", 64)}, reservedBytes: 4096,
	}
	intent.handoff = updateTxnHandoffPlan{
		old: updateTxnProjection{revision: 20, rows: updateTxnRows{
			source: updateTxnRow{
				id:    updateTxnRowID{generation: "source-generation", entry: "source-entry", components: intent.source},
				state: updateTxnRowActivated, receipt: "source-receipt",
			},
			other: "other-journal-rows",
		}},
		target: updateTxnRowID{generation: "target-generation", entry: "target-entry", components: intent.target},
		limit:  23,
	}
	evidence := (update.StableOwner{InstallationID: intent.key.installation, UID: "42", Root: "/test", Host: "host", LayoutVersion: 2}).Evidence()
	owner := updateTxnOwner{
		identity: evidence.Identity, host: evidence.Host, boot: updateTxnTestBoot, process: updateTxnTestBoot + "-84", pid: 42,
		directory: evidence.Directory, configuration: evidence.Configuration,
		fence: maintenanceFence{OperationID: intent.key.operation, Generation: intent.key.generation, Since: time.Unix(30, 0).UTC()},
	}
	subject := updateTxnSubject{intent: intent.id, key: intent.key, owner: owner}
	progress := updateTxnProgress{tail: updateTxnCleanTail, head: updateTxnLink{id: intent.id}}
	states := [...]updateState{
		updatePrepared, updateMaintenanceRequested, updateAcknowledged, updateQuiesced, updateRecoveryVerified,
		updateMigrating, updateActivated, updateHealthVerified, updateCommitted,
	}
	for index := range count {
		kind := updateTxnStarted
		if index%2 == 1 {
			kind = updateTxnCompleted
		}
		step := strconv.Itoa(index + 1)
		event := updateTxnEvent{
			version: 1, subject: subject, previous: progress.head,
			link:  updateTxnLink{id: "event-" + step, revision: uint64(index + 1)},
			state: states[index/2], kind: kind, proof: "proof-" + step,
		}
		if event.state == updateHealthVerified && event.kind == updateTxnCompleted {
			event.proof = updateTxnTestHealthProof
		}
		progress.entries[index], progress.head = event, event.link
	}
	retained := updateTxnRetention{highWaterScope: "retained-counter", sourceLineage: "source-lineage", sourceData: "source-data", highWater: 7}
	input := updateTxnTestInput{
		updateTxnInput: updateTxnInput{
			presence: updateTxnPresent,
			preparation: updateTxnPreparation{
				expected: intent, observed: intent, expectedOwner: owner, owner: owner,
				retained: retained, currentRetained: retained,
			},
			progress:  progress,
			cache:     updateTxnCache{presence: updateTxnAbsent},
			selection: updateTxnSelection{journal: intent.handoff.old},
			exclusion: updateTxnExclusion{
				status: updateTxnPresent, subject: subject, head: progress.head, journalRevision: 20, proof: "observed-exclusion",
				boot: owner.boot, process: owner.process, pid: owner.pid,
			},
			exclusionProof: "observed-exclusion",
		},
	}
	updateTxnSetBridge(&input)
	return input
}

func updateTxnWant(t *testing.T, got updateTxnDecision, outcome updateTxnOutcome, boundary updateState, reason updateTxnReason) {
	t.Helper()
	if got != (updateTxnDecision{outcome: outcome, completed: boundary, reason: reason}) {
		t.Fatalf("decision (outcome %d, completed %q, reason %d), want (%d, %q, %d)",
			got.outcome, got.completed, got.reason, outcome, boundary, reason)
	}
}

func TestUpdateTxnIdentity(t *testing.T) {
	input := updateTxnFixture(2)
	if !updateTxnPrepare(input.preparation) {
		t.Fatal("valid preparation refused")
	}
	updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)

	intentCases := []struct {
		name   string
		change func(*updateTxnIntent)
	}{
		{"format", func(v *updateTxnIntent) { v.version++ }},
		{"intent identity", func(v *updateTxnIntent) { v.id = "other-intent" }},
		{"installation", func(v *updateTxnIntent) { v.key.installation = "other-installation" }},
		{"operation", func(v *updateTxnIntent) { v.key.operation = "other-operation" }},
		{"generation", func(v *updateTxnIntent) { v.key.generation++ }},
		{"prior high water", func(v *updateTxnIntent) { v.priorHighWater-- }},
		{"high water scope", func(v *updateTxnIntent) { v.highWaterScope = "other-counter" }},
		{"descriptor", func(v *updateTxnIntent) { v.priorDescriptor = "other-descriptor" }},
		{"platform", func(v *updateTxnIntent) { v.platform = "darwin" }},
		{"principal layout", func(v *updateTxnIntent) { v.principal = "other-principal" }},
		{"account", func(v *updateTxnIntent) { v.account = "other-account" }},
		{"source digest", func(v *updateTxnIntent) { v.source.ManifestDigest = strings.Repeat("c", 64) }},
		{"source channel", func(v *updateTxnIntent) { v.source.Channel = "other-channel" }},
		{"source sequence", func(v *updateTxnIntent) { v.source.Sequence-- }},
		{"source tag", func(v *updateTxnIntent) { v.source.Tag = "other-tag" }},
		{"target digest", func(v *updateTxnIntent) { v.target.ManifestDigest = strings.Repeat("d", 64) }},
		{"target channel", func(v *updateTxnIntent) { v.target.Channel = "other-channel" }},
		{"target sequence", func(v *updateTxnIntent) { v.target.Sequence++ }},
		{"target tag", func(v *updateTxnIntent) { v.target.Tag = "other-tag" }},
		{"layout", func(v *updateTxnIntent) { v.layout++ }},
		{"PostgreSQL major", func(v *updateTxnIntent) { v.pg++ }},
		{"schema from", func(v *updateTxnIntent) { v.schemaFrom.Core-- }},
		{"sync schema from", func(v *updateTxnIntent) { v.schemaFrom.Sync-- }},
		{"schema to", func(v *updateTxnIntent) { v.schemaTo.Core++ }},
		{"sync schema to", func(v *updateTxnIntent) { v.schemaTo.Sync++ }},
		{"channel", func(v *updateTxnIntent) { v.channel = "shell" }},
		{"channel action", func(v *updateTxnIntent) { v.channelAction = "other-action" }},
		{"service policy", func(v *updateTxnIntent) { v.service = updateTxnServiceDisabled }},
		{"stop epoch", func(v *updateTxnIntent) { v.stopEpoch++ }},
		{"source lineage", func(v *updateTxnIntent) { v.sourceLineage = "other-lineage" }},
		{"source data", func(v *updateTxnIntent) { v.sourceData = "other-source-data" }},
		{"staged data", func(v *updateTxnIntent) { v.stagedData = "other-staged-data" }},
		{"space reservation", func(v *updateTxnIntent) { v.spaceReservation = "other-space" }},
		{"space size", func(v *updateTxnIntent) { v.reservedBytes++ }},
		{"custody", func(v *updateTxnIntent) { v.custody = "other-custody" }},
		{"migration", func(v *updateTxnIntent) { v.migration.digest = strings.Repeat("d", 64) }},
		{"handoff revision", func(v *updateTxnIntent) { v.handoff.old.revision-- }},
		{"source receipt", func(v *updateTxnIntent) { v.handoff.old.rows.source.receipt = "other-receipt" }},
		{"handoff reservation", func(v *updateTxnIntent) { v.handoff.limit++ }},
	}
	for _, row := range intentCases {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed.preparation.observed)
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}

	equalInvalid := []struct {
		name   string
		change func(*updateTxnIntent)
	}{
		{"equal invalid version", func(v *updateTxnIntent) { v.version = 0 }},
		{"equal invalid installation", func(v *updateTxnIntent) { v.key.installation = "/" }},
		{"equal invalid platform", func(v *updateTxnIntent) { v.platform = "unknown" }},
		{"equal invalid policy", func(v *updateTxnIntent) { v.service = 0 }},
		{"legacy source absent", func(v *updateTxnIntent) { v.source = updateComponentSetIdentity{} }},
		{"source data alias", func(v *updateTxnIntent) { v.stagedData = v.sourceData }},
		{"counter replacement alias", func(v *updateTxnIntent) { v.stagedData = v.highWaterScope }},
		{"reservation absent", func(v *updateTxnIntent) { v.spaceReservation = "" }},
		{"reservation empty", func(v *updateTxnIntent) { v.reservedBytes = 0 }},
		{"stop epoch differs from preparation revision", func(v *updateTxnIntent) { v.stopEpoch-- }},
		{"generation reused", func(v *updateTxnIntent) { v.priorHighWater = v.key.generation }},
		{"generation skipped", func(v *updateTxnIntent) { v.priorHighWater-- }},
		{"generation bound", func(v *updateTxnIntent) { v.priorHighWater = math.MaxInt }},
		{"generation zero", func(v *updateTxnIntent) { v.key.generation = 0 }},
		{"downgrade", func(v *updateTxnIntent) { v.target.Sequence = 12 }},
		{"schema reversal", func(v *updateTxnIntent) { v.schemaTo.Core = 69 }},
	}
	for _, row := range equalInvalid {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed.preparation.expected)
			changed.preparation.observed = changed.preparation.expected
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
		})
	}

	ownerCases := []struct {
		name   string
		change func(*updateTxnOwner)
		reason updateTxnReason
	}{
		{"owner identity", func(v *updateTxnOwner) { v.identity = strings.Repeat("0", 64) }, updateTxnStableMemberMismatch},
		{"owner host", func(v *updateTxnOwner) { v.host = strings.Repeat("0", 64) }, updateTxnStableMemberMismatch},
		{"stale boot", func(v *updateTxnOwner) { v.boot, v.process = updateTxnRestartBoot, updateTxnRestartBoot+"-84" }, updateTxnContinuousMismatch},
		{"process incarnation", func(v *updateTxnOwner) { v.process = v.boot + "-85" }, updateTxnContinuousMismatch},
		{"same birth different PID", func(v *updateTxnOwner) { v.pid++ }, updateTxnContinuousMismatch},
		{"directory", func(v *updateTxnOwner) { v.directory = strings.Repeat("0", 64) }, updateTxnStableMemberMismatch},
		{"configuration", func(v *updateTxnOwner) { v.configuration = strings.Repeat("0", 64) }, updateTxnStableMemberMismatch},
		{"fence operation", func(v *updateTxnOwner) { v.fence.OperationID = "other-operation" }, updateTxnInvalidPreparation},
		{"fence generation", func(v *updateTxnOwner) { v.fence.Generation++ }, updateTxnInvalidPreparation},
		{"fence incarnation", func(v *updateTxnOwner) { v.fence.Since = v.fence.Since.Add(time.Second) }, updateTxnInvalidPreparation},
	}
	for _, row := range ownerCases {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed.preparation.owner)
			updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", row.reason)
		})
	}
	t.Run("equal malformed owner", func(t *testing.T) {
		changed := input
		changed.preparation.expectedOwner.boot = "boot"
		changed.preparation.expectedOwner.process = "birth"
		changed.preparation.owner = changed.preparation.expectedOwner
		if updateTxnValidOwner(changed.preparation.owner, changed.preparation.expected.key) {
			t.Fatal("matching malformed Linux witness passed owner validation")
		}
		if updateTxnCompareOwner(changed.preparation.expectedOwner, changed.preparation.owner, changed.continuity) != updateTxnInvalidPreparation {
			t.Fatal("matching malformed Linux witness passed owner comparison")
		}
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("prepared PID absent", func(t *testing.T) {
		changed := input
		changed.preparation.expectedOwner.pid = 0
		changed.preparation.owner.pid = 0
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("retained high water advanced", func(t *testing.T) {
		changed := input
		changed.preparation.retained.highWater++
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("retained source changed", func(t *testing.T) {
		changed := input
		changed.preparation.retained.sourceData = "other-data"
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("last positive generation binds", func(t *testing.T) {
		changed := updateTxnFixture(0)
		changed.preparation.expected.priorHighWater = math.MaxInt - 1
		changed.preparation.expected.key.generation = math.MaxInt
		changed.preparation.observed = changed.preparation.expected
		changed.preparation.expectedOwner.fence.Generation = math.MaxInt
		changed.preparation.owner = changed.preparation.expectedOwner
		changed.preparation.retained.highWater = math.MaxInt
		changed.preparation.currentRetained = changed.preparation.retained
		changed.exclusion.subject.key.generation = math.MaxInt
		changed.exclusion.subject.owner = changed.preparation.owner
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnAbort, "", updateTxnSelectedSource)
	})
}

func TestUpdateTxnRetainedReference(t *testing.T) {
	input := updateTxnFixture(18)
	updateTxnObserve(&input, updateTxnRowActivated)
	successor := input.preparation.retained
	successor.sourceData = input.preparation.expected.stagedData
	t.Run("current reference advanced", func(t *testing.T) {
		changed := input
		changed.preparation.currentRetained = successor
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnRollForward, updateCommitted, updateTxnCommitObserved)
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnRollForward, updateCommitted, updateTxnCommitObserved)
	})
	t.Run("preparation reference overwritten", func(t *testing.T) {
		changed := input
		changed.preparation.retained = successor
		updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, updateTxnFresh{}), updateTxnHold, "", updateTxnInvalidPreparation)
	})
}

func TestUpdateTxnPIDBinding(t *testing.T) {
	input := updateTxnFixture(2)
	t.Run("progress subject PID", func(t *testing.T) {
		changed := input
		changed.progress.entries[0].subject.owner.pid++
		updateTxnWant(t, updateTxnEvaluateContinuous(changed), updateTxnHold, "", updateTxnInvalidProgress)
	})
	t.Run("exclusion evaluator PID", func(t *testing.T) {
		changed := input
		changed.exclusion.pid++
		updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, updateTxnFresh{}), updateTxnHold, updatePrepared, updateTxnMissingExclusion)
	})
	t.Run("matching absent evaluator PID", func(t *testing.T) {
		changed := input
		changed.preparation.owner.pid, changed.exclusion.pid = 0, 0
		updateTxnWant(t, updateTxnEvaluate(changed.updateTxnInput, updateTxnFresh{}), updateTxnHold, "", updateTxnInvalidPreparation)
	})
	t.Run("fresh evaluator PID changed", func(t *testing.T) {
		changed := input
		changed.preparation.owner.pid++
		changed.exclusion.pid = changed.preparation.owner.pid
		updateTxnWant(t, updateTxnEvaluateFresh(changed), updateTxnAbort, updatePrepared, updateTxnSelectedSource)
	})
}

func TestUpdateTxnJournal(t *testing.T) {
	pendingStart := updateTxnEvaluateContinuous(updateTxnFixture(7))
	if pendingStart.completed != updateAcknowledged {
		t.Fatal("started evidence changed the last-completed boundary")
	}
	updateTxnWant(t, pendingStart, updateTxnAbort, updateAcknowledged, updateTxnSelectedSource)

	for _, row := range []struct {
		name       string
		proofEvent int
		alias      func(*updateTxnTestInput) string
	}{
		{"role_intent", 7, func(input *updateTxnTestInput) string { return input.preparation.expected.id }},
		{"role_own", 7, func(input *updateTxnTestInput) string { return input.progress.entries[7-1].link.id }},
		{"role_earlier", 7, func(input *updateTxnTestInput) string { return input.progress.entries[4-1].link.id }},
		{"role_later", 6, func(input *updateTxnTestInput) string { return input.progress.entries[7-1].link.id }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(7)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updateAcknowledged, updateTxnSelectedSource)

			input.progress.entries[row.proofEvent-1].proof = row.alias(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidProgress)
		})
	}
	absence := updateTxnAbsence{status: updateTxnAbsent, installation: "installation", directory: "directory"}
	absent := updateTxnInput{presence: updateTxnAbsent, expectedAbsence: absence, observedAbsence: absence}
	updateTxnWant(t, updateTxnEvaluate(absent, updateTxnFresh{}), updateTxnNothing, "", updateTxnVerifiedAbsent)
	absent.observedAbsence.directory = "other-directory"
	updateTxnWant(t, updateTxnEvaluate(absent, updateTxnFresh{}), updateTxnHold, "", updateTxnUnverified)
	updateTxnWant(t, updateTxnEvaluate(updateTxnInput{}, updateTxnFresh{}), updateTxnHold, "", updateTxnUnverified)
	closed := updateTxnFixture(18)
	updateTxnObserve(&closed, updateTxnRowActivated)
	updateTxnWant(t, updateTxnEvaluateContinuous(closed), updateTxnRollForward, updateCommitted, updateTxnCommitObserved)
	closed.exclusion = updateTxnExclusion{}
	updateTxnWant(t, updateTxnEvaluateContinuous(closed), updateTxnHold, updateCommitted, updateTxnMissingExclusion)

	bounds := [...]updateState{
		"", "", updatePrepared, updatePrepared, updateMaintenanceRequested, updateMaintenanceRequested,
		updateAcknowledged, updateAcknowledged, updateQuiesced, updateQuiesced, updateRecoveryVerified,
		updateRecoveryVerified, updateMigrating, updateMigrating, updateActivated, updateActivated,
		updateHealthVerified, updateHealthVerified, updateCommitted,
	}
	for count, boundary := range bounds {
		t.Run(fmt.Sprintf("prefix-%02d", count), func(t *testing.T) {
			input := updateTxnFixture(count)
			switch {
			case count >= 17:
				updateTxnObserve(&input, updateTxnRowActivated)
				updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnRollForward, boundary, updateTxnCommitObserved)
			case count >= 10:
				updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, boundary, updateTxnUnsettledSelection)
			default:
				updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, boundary, updateTxnSelectedSource)
			}
			input.exclusion.status = updateTxnUnknown
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, boundary, updateTxnMissingExclusion)
		})
	}
	t.Run("opener with uncompleted cache", func(t *testing.T) {
		input := updateTxnFixture(0)
		completion := updateTxnFixture(2).progress.entries[1]
		for _, observer := range []updateTxnObserver{updateTxnFresh{}, input.continuity} {
			bridge := *input.selection.bridge
			_, bridge.continuous = observer.(updateTxnContinuous)
			input.selection.bridge = &bridge
			input.cache = updateTxnCache{presence: updateTxnAbsent}
			updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, observer), updateTxnAbort, "", updateTxnSelectedSource)
			input.cache = updateTxnCache{presence: updateTxnPresent, event: completion}
			updateTxnWant(t, updateTxnEvaluate(input.updateTxnInput, observer), updateTxnHold, "", updateTxnInvalidCache)
		}
	})
	pending := updateTxnFixture(7)
	pending.cache = updateTxnCache{presence: updateTxnPresent, event: pending.progress.entries[5]}
	updateTxnWant(t, updateTxnEvaluateContinuous(pending), updateTxnAbort, updateAcknowledged, updateTxnSelectedSource)
	pending.cache.event = pending.progress.entries[1]
	updateTxnWant(t, updateTxnEvaluateContinuous(pending), updateTxnAbort, updateAcknowledged, updateTxnSelectedSource)

	progressCases := []struct {
		name     string
		change   func(*updateTxnProgress)
		boundary updateState
	}{
		{"orphan", func(p *updateTxnProgress) { p.entries[0] = updateTxnEvent{} }, ""},
		{"completed without start", func(p *updateTxnProgress) { p.entries[0].kind = updateTxnCompleted }, ""},
		{"unknown format", func(p *updateTxnProgress) { p.entries[6].version++ }, updateAcknowledged},
		{"unknown state", func(p *updateTxnProgress) { p.entries[6].state = "unknown" }, updateAcknowledged},
		{"unknown event kind", func(p *updateTxnProgress) { p.entries[6].kind = 0 }, updateAcknowledged},
		{"stale predecessor", func(p *updateTxnProgress) { p.entries[6].previous = p.entries[4].link }, updateAcknowledged},
		{"skipped revision", func(p *updateTxnProgress) { p.entries[6].link.revision++ }, updateAcknowledged},
		{"zero successor", func(p *updateTxnProgress) { p.entries[6].link.revision = 0 }, updateAcknowledged},
		{"revision reused", func(p *updateTxnProgress) { p.entries[6].link.revision-- }, updateAcknowledged},
		{"torn tail", func(p *updateTxnProgress) { p.tail = updateTxnTornTail }, updateAcknowledged},
		{"missing tail observation", func(p *updateTxnProgress) { p.tail = 0 }, updateAcknowledged},
		{"foreign operation", func(p *updateTxnProgress) { p.entries[6].subject.key.operation = "other-operation" }, updateAcknowledged},
		{"foreign fence", func(p *updateTxnProgress) { p.entries[6].subject.owner.fence.Since = time.Unix(31, 0).UTC() }, updateAcknowledged},
		{"duplicate evidence", func(p *updateTxnProgress) { p.entries[6].link.id = p.entries[4].link.id }, updateAcknowledged},
		{"duplicate proof", func(p *updateTxnProgress) { p.entries[6].proof = p.entries[4].proof }, updateAcknowledged},
		{"missing proof", func(p *updateTxnProgress) { p.entries[6].proof = "" }, updateAcknowledged},
		{"skipped state", func(p *updateTxnProgress) { p.entries[6].state = updateRecoveryVerified }, updateAcknowledged},
		{"renewed request", func(p *updateTxnProgress) { p.entries[6].state = updateMaintenanceRequested }, updateAcknowledged},
		{"repeated state", func(p *updateTxnProgress) { p.entries[6].state = updateAcknowledged }, updateAcknowledged},
		{"reordered evidence", func(p *updateTxnProgress) { p.entries[5], p.entries[6] = p.entries[6], p.entries[5] }, updateMaintenanceRequested},
		{"wrong head", func(p *updateTxnProgress) { p.head = p.entries[5].link }, updateAcknowledged},
	}
	for _, row := range progressCases {
		t.Run(row.name, func(t *testing.T) {
			input := pending
			row.change(&input.progress)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, row.boundary, updateTxnInvalidProgress)
		})
	}
	t.Run("ahead cache", func(t *testing.T) {
		input := pending
		ahead := updateTxnFixture(8)
		input.cache.event = ahead.progress.entries[7]
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidCache)
	})
	t.Run("pending cache", func(t *testing.T) {
		input := pending
		input.cache.event = input.progress.entries[6]
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidCache)
	})
	t.Run("conflicting cache", func(t *testing.T) {
		input := pending
		input.cache.event.proof = "other-proof"
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidCache)
	})
	t.Run("foreign cache", func(t *testing.T) {
		input := pending
		input.cache.event.subject.owner.boot = "other-boot"
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidCache)
	})
	t.Run("unobserved cache", func(t *testing.T) {
		input := pending
		input.cache = updateTxnCache{}
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnInvalidCache)
	})
	t.Run("stale exclusion", func(t *testing.T) {
		input := pending
		input.exclusion.head = input.progress.entries[5].link
		updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateAcknowledged, updateTxnMissingExclusion)
	})
}

func TestUpdateTxnPreparedCache(t *testing.T) {
	for _, row := range []struct {
		name     string
		count    int
		boundary updateState
		outcome  updateTxnOutcome
		reason   updateTxnReason
	}{
		{"zero_events", 0, "", updateTxnAbort, updateTxnSelectedSource},
		{"lagging", 7, updateAcknowledged, updateTxnAbort, updateTxnSelectedSource},
		{"commit_observed", 16, updateHealthVerified, updateTxnRollForward, updateTxnCommitObserved},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(row.count)
			if row.outcome == updateTxnRollForward {
				updateTxnObserve(&input, updateTxnRowActivated)
			}
			input.cache = updateTxnCache{presence: updateTxnPresent, base: input.exclusion.subject}
			updateTxnWant(t, updateTxnEvaluateFresh(input), row.outcome, row.boundary, row.reason)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), row.outcome, row.boundary, row.reason)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*updateTxnTestInput)
	}{
		{"other_operation", func(input *updateTxnTestInput) {
			input.cache.base.key.operation = "other-operation"
			input.cache.base.owner.fence.OperationID = "other-operation"
		}},
		{"other_generation", func(input *updateTxnTestInput) {
			input.cache.base.key.generation++
			input.cache.base.owner.fence.Generation++
		}},
		{"other_subject", func(input *updateTxnTestInput) { input.cache.base.intent = "other-intent" }},
		{"mixed_completion", func(input *updateTxnTestInput) { input.cache.event = input.progress.entries[1] }},
		{"absent_with_base", func(input *updateTxnTestInput) { input.cache.presence = updateTxnAbsent }},
		{"unknown_with_base", func(input *updateTxnTestInput) { input.cache.presence = updateTxnUnknown }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(2)
			input.cache = updateTxnCache{presence: updateTxnPresent, base: input.exclusion.subject}
			row.change(&input)
			updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updatePrepared, updateTxnInvalidCache)
		})
	}
}

func TestUpdateTxnRejectsObservedTail(t *testing.T) {
	input := updateTxnFixture(16)
	updateTxnObserve(&input, updateTxnRowActivated)
	updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
	input.progress.tail = updateTxnTailObserved
	if _, valid := updateTxnScan(input.exclusion.subject, input.progress); valid {
		t.Fatal("observed prefix passed the settled scan")
	}
	updateTxnWant(t, updateTxnEvaluateFresh(input), updateTxnHold, updateHealthVerified, updateTxnInvalidProgress)
	updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, updateHealthVerified, updateTxnInvalidProgress)
}

func TestUpdateTxnSchemas(t *testing.T) {
	from := update.Schemas{Core: 70, Sync: 30}
	digest := updateTxnMigration{digest: strings.Repeat("c", 64)}
	none := updateTxnMigration{none: true}
	negativeCore := update.Schemas{Core: -1, Sync: 30}
	negativeSync := update.Schemas{Core: 70, Sync: -1}
	tests := []struct {
		name      string
		from      update.Schemas
		targets   []update.Schemas
		migration updateTxnMigration
		valid     bool
	}{
		{"digest_forward", from, []update.Schemas{{Core: 71, Sync: 30}, {Core: 70, Sync: 31}, {Core: 71, Sync: 31}}, digest, true},
		{"digest_equal", from, []update.Schemas{from}, digest, true},
		{"none_equal", from, []update.Schemas{from}, none, true},
		{"core_reversal", from, []update.Schemas{{Core: 69, Sync: 30}, {Core: 69, Sync: 31}}, digest, false},
		{"sync_reversal", from, []update.Schemas{{Core: 70, Sync: 29}, {Core: 71, Sync: 29}}, digest, false},
		{"negative_core", negativeCore, []update.Schemas{negativeCore}, digest, false},
		{"negative_sync", negativeSync, []update.Schemas{negativeSync}, digest, false},
		{"none_schema_change", from, []update.Schemas{{Core: 71, Sync: 30}, {Core: 70, Sync: 31}}, none, false},
		{"none_with_digest", from, []update.Schemas{from}, updateTxnMigration{none: true, digest: digest.digest}, false},
		{"digest_empty", from, []update.Schemas{from}, updateTxnMigration{}, false},
		{"digest_short", from, []update.Schemas{from}, updateTxnMigration{digest: strings.Repeat("c", 63)}, false},
		{"digest_uppercase", from, []update.Schemas{from}, updateTxnMigration{digest: strings.Repeat("C", 64)}, false},
		{"digest_nonhex", from, []update.Schemas{from}, updateTxnMigration{digest: strings.Repeat("g", 64)}, false},
	}
	for _, row := range tests {
		t.Run(row.name, func(t *testing.T) {
			for _, to := range row.targets {
				input := updateTxnFixture(2)
				intent := &input.preparation.expected
				intent.schemaFrom, intent.schemaTo, intent.migration = row.from, to, row.migration
				input.preparation.observed = *intent
				if row.valid {
					updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)
				} else {
					updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, "", updateTxnInvalidPreparation)
				}
			}
		})
	}
}

func TestUpdateTxnSetLabels(t *testing.T) {
	tests := []struct {
		name   string
		change func(source, target *updateComponentSetIdentity)
		valid  bool
	}{
		{"at_bounds", func(source, target *updateComponentSetIdentity) {
			source.Channel = strings.Repeat("c", 63) + "~"
			target.Channel = source.Channel
			source.Tag = "!" + strings.Repeat("s", 127)
			target.Tag = "v" + strings.Repeat("t", 126) + "~"
			source.Sequence, target.Sequence = 1, math.MaxUint64
		}, true},
		{"channel_above_bound", func(_, target *updateComponentSetIdentity) { target.Channel = strings.Repeat("c", 65) }, false},
		{"tag_above_bound", func(source, _ *updateComponentSetIdentity) { source.Tag = strings.Repeat("s", 129) }, false},
		{"digest_above_bound", func(_, target *updateComponentSetIdentity) { target.ManifestDigest += "b" }, false},
		{"sequence_below_bound", func(source, _ *updateComponentSetIdentity) { source.Sequence = 0 }, false},
		{"channel_below_printable", func(source, _ *updateComponentSetIdentity) { source.Channel += " " }, false},
		{"tag_above_printable", func(_, target *updateComponentSetIdentity) { target.Tag += "\x7f" }, false},
		{"forward_separator", func(_, target *updateComponentSetIdentity) { target.Tag += "/" }, false},
		{"back_separator", func(_, target *updateComponentSetIdentity) { target.Tag += "\\" }, false},
	}
	for _, row := range tests {
		t.Run(row.name, func(t *testing.T) {
			input := updateTxnFixture(2)
			intent := &input.preparation.expected
			row.change(&intent.source, &intent.target)
			intent.handoff.old.rows.source.id.components = intent.source
			intent.handoff.target.components = intent.target
			input.preparation.observed = *intent
			input.selection.journal = intent.handoff.old
			updateTxnSetBridge(&input)
			if row.valid {
				updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnAbort, updatePrepared, updateTxnSelectedSource)
			} else {
				updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnHold, "", updateTxnInvalidPreparation)
			}
		})
	}
}
