package localcell

import (
	"fmt"
	"math"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const updateTxnVersion = 1

type updateTxnPresence uint8

const (
	updateTxnUnknown updateTxnPresence = iota
	updateTxnAbsent
	updateTxnPresent
)

type updateTxnOutcome uint8

const (
	updateTxnHold updateTxnOutcome = iota
	updateTxnNothing
	updateTxnAbort
	updateTxnRollForward
)

type updateTxnReason uint8

const (
	updateTxnUnverified updateTxnReason = iota
	updateTxnVerifiedAbsent
	updateTxnInvalidPreparation
	updateTxnInvalidProgress
	updateTxnInvalidCache
	updateTxnUnsettledSelection
	updateTxnPendingSwitch
	updateTxnMissingExclusion
	updateTxnSelectedSource
	updateTxnCommitObserved
	updateTxnStableMemberUnreadable
	updateTxnStableMemberMismatch
	updateTxnContinuousMismatch
)

type updateTxnDecision struct {
	outcome   updateTxnOutcome
	completed updateState
	reason    updateTxnReason
}

type updateTxnKey struct {
	installation, operation string
	generation              int
}

func updateTxnValidKey(key updateTxnKey) bool {
	return key.generation > 0 && updateTxnIDs(key.installation, key.operation)
}

type updateTxnServicePolicy uint8

const (
	updateTxnServiceEnabled updateTxnServicePolicy = iota + 1
	updateTxnServiceDisabled
)

type updateTxnIntent struct {
	version                               int
	id                                    string
	key                                   updateTxnKey
	priorHighWater                        int
	highWaterScope, priorDescriptor       string
	platform, principal, account          string
	source, target                        updateComponentSetIdentity
	layout, pg                            int
	schemaFrom, schemaTo                  update.Schemas
	channel, channelAction                string
	service                               updateTxnServicePolicy
	stopEpoch                             uint64
	sourceLineage, sourceData, stagedData string
	spaceReservation, custody             string
	migration                             updateTxnMigration
	reservedBytes                         uint64
	handoff                               updateTxnHandoffPlan
	sourceBinding                         update.Binding
}

// The zero value is unknown. A no-migration decision must be explicit.
type updateTxnMigration struct {
	none   bool
	digest string
}

func updateTxnValidSchemas(from, to update.Schemas, migration updateTxnMigration) bool {
	if from.Core < 0 || from.Sync < 0 || to.Core < from.Core || to.Sync < from.Sync {
		return false
	}
	if migration.none {
		return migration.digest == "" && from == to
	}
	return update.ValidDigest(migration.digest)
}

func updateTxnIDs(values ...string) bool {
	for _, value := range values {
		if !validUpdateOperationID(value) {
			return false
		}
	}
	return true
}

func updateTxnValidIntent(intent updateTxnIntent) bool {
	if intent.version != updateTxnVersion || !updateTxnValidKey(intent.key) ||
		intent.priorHighWater <= 0 || intent.priorHighWater == math.MaxInt ||
		intent.key.generation != intent.priorHighWater+1 ||
		!updateTxnIDs(intent.id, intent.highWaterScope, intent.priorDescriptor, intent.principal, intent.account,
			intent.sourceLineage, intent.sourceData, intent.stagedData, intent.spaceReservation, intent.custody) ||
		!updateTxnValidSchemas(intent.schemaFrom, intent.schemaTo, intent.migration) ||
		intent.stagedData == intent.sourceData || intent.highWaterScope == intent.stagedData ||
		intent.highWaterScope == intent.sourceData || intent.reservedBytes == 0 || intent.stopEpoch != intent.handoff.old.revision {
		return false
	}
	switch intent.platform {
	case "linux", "darwin", "windows":
	default:
		return false
	}
	if (intent.service != updateTxnServiceEnabled && intent.service != updateTxnServiceDisabled) ||
		!validUpdateOperationID(intent.channelAction) || !validUpdateSetIdentity(intent.source, false) ||
		intent.target.Sequence <= intent.source.Sequence || intent.target.ManifestDigest == intent.source.ManifestDigest {
		return false
	}
	record := updateRecord{
		OperationID: intent.key.operation, InstallationID: intent.key.installation,
		MaintenanceGeneration: intent.key.generation, Source: intent.source, Target: intent.target,
		LayoutVersion: intent.layout, PGMajor: intent.pg,
		Channel: intent.channel, ChannelAction: intent.channelAction, RecoveryPoint: intent.custody, State: updatePrepared,
	}
	if validateUpdateRecord(&record) != nil || !updateTxnValidHandoffPlan(intent.handoff) ||
		intent.handoff.old.rows.source.id.components != intent.source || intent.handoff.target.components != intent.target {
		return false
	}
	return updateTxnSourceBindingMatches(intent)
}

func updateTxnSourceBindingMatches(intent updateTxnIntent) bool {
	previous := intent.sourceBinding
	commitment := intent.handoff.old.rows.source.binding
	if previous == (update.Binding{}) {
		return commitment == ""
	}
	return previous.Installation == intent.key.installation && previous.Operation != intent.key.operation &&
		previous.Generation > 0 && previous.Generation <= uint64(intent.priorHighWater) &&
		previous.HealthRevision > 0 && previous.CandidateData == intent.sourceData &&
		updateTxnIDs(previous.Intent, previous.Operation, previous.HealthLink) &&
		(previous.HealthProof == "" || (updateTxnIDs(previous.HealthProof) &&
			previous.HealthProof != previous.Intent && previous.HealthProof != previous.HealthLink)) &&
		update.BindingCommitment(previous) == commitment
}

type updateTxnOwner struct {
	identity, host, boot, process string
	pid                           int
	directory, configuration      string
	fence                         maintenanceFence
}

func (owner updateTxnOwner) validUpdateOwnerEvidence() bool {
	return update.ValidDigest(owner.identity) && update.ValidDigest(owner.directory) &&
		update.ValidDigest(owner.host) && update.ValidDigest(owner.configuration)
}

func (owner updateTxnOwner) updatePrepWitness() update.PreparationWitness {
	return update.PreparationWitness{BootID: owner.boot, StartIdentity: owner.process, PID: owner.pid}
}

type updateTxnObserver interface {
	updateTxnObserver()
}

type updateTxnContinuous struct {
	previous   updateTxnProjection
	settlement updateTxnSettlement
}

type updateTxnFresh struct{}

func (updateTxnContinuous) updateTxnObserver() {}
func (updateTxnFresh) updateTxnObserver()      {}

// Compare the evaluator to the preparation, leaving the witnesses in the
// prepared subject intact for matching the evidence recorded by the update.
func updateTxnCompareOwner(prepared, evaluator updateTxnOwner, observer updateTxnObserver) updateTxnReason {
	if !prepared.validUpdateOwnerEvidence() || !evaluator.validUpdateOwnerEvidence() {
		return updateTxnStableMemberUnreadable
	}
	if prepared.identity != evaluator.identity || prepared.directory != evaluator.directory ||
		prepared.host != evaluator.host || prepared.configuration != evaluator.configuration {
		return updateTxnStableMemberMismatch
	}
	if !prepared.updatePrepWitness().Valid() || !evaluator.updatePrepWitness().Valid() {
		return updateTxnInvalidPreparation
	}
	if _, continuous := observer.(updateTxnContinuous); continuous &&
		(prepared.boot != evaluator.boot || prepared.process != evaluator.process || prepared.pid != evaluator.pid) {
		return updateTxnContinuousMismatch
	}
	return 0
}

func updateTxnValidOwner(owner updateTxnOwner, key updateTxnKey) bool {
	return owner.updatePrepWitness().Valid() && owner.validUpdateOwnerEvidence() &&
		owner.fence.valid() && owner.fence.Generation == key.generation && owner.fence.OperationID == key.operation
}

type updateTxnSubject struct {
	intent string
	key    updateTxnKey
	owner  updateTxnOwner
}

func updateTxnSameSubject(expected, observed updateTxnSubject) bool {
	if !updateTxnIDs(expected.intent, observed.intent) ||
		!updateTxnValidKey(expected.key) || !updateTxnValidKey(observed.key) ||
		!updateTxnValidOwner(expected.owner, expected.key) || !updateTxnValidOwner(observed.owner, observed.key) {
		return false
	}
	return expected.intent == observed.intent && expected.key == observed.key &&
		expected.owner.identity == observed.owner.identity && expected.owner.host == observed.owner.host &&
		expected.owner.boot == observed.owner.boot && expected.owner.process == observed.owner.process && expected.owner.pid == observed.owner.pid &&
		expected.owner.directory == observed.owner.directory && expected.owner.configuration == observed.owner.configuration &&
		expected.owner.fence == observed.owner.fence
}

type updateTxnRetention struct {
	highWaterScope, sourceLineage, sourceData string
	highWater                                 int
}

type updateTxnPreparation struct {
	expected, observed   updateTxnIntent
	expectedOwner, owner updateTxnOwner     // Recorded preparer and current evaluator. Both observe the preparation fence.
	retained             updateTxnRetention // Immutable reference at preparation.
	currentRetained      updateTxnRetention // Checked by the step that lands the successor reference.
}

func updateTxnPrepare(preparation updateTxnPreparation) bool {
	expected, observed := preparation.expected, preparation.observed
	return updateTxnValidIntent(expected) && updateTxnValidIntent(observed) && expected == observed &&
		updateTxnValidOwner(preparation.expectedOwner, expected.key) &&
		preparation.expectedOwner.fence == preparation.owner.fence &&
		preparation.retained == (updateTxnRetention{
			highWaterScope: expected.highWaterScope, sourceLineage: expected.sourceLineage,
			sourceData: expected.sourceData, highWater: expected.key.generation,
		})
}

type updateTxnLink struct {
	id       string
	revision uint64
}

func updateTxnNext(previous, next uint64) bool {
	return previous < math.MaxUint64 && next != 0 && next == previous+1
}

type updateTxnEventKind uint8

const (
	updateTxnStarted updateTxnEventKind = iota + 1
	updateTxnCompleted
)

type updateTxnEvent struct {
	version        int
	subject        updateTxnSubject
	previous, link updateTxnLink
	state          updateState
	kind           updateTxnEventKind
	proof          string
}

type updateTxnTail uint8

const (
	updateTxnCleanTail updateTxnTail = iota + 1
	updateTxnTornTail
	updateTxnTailObserved
)

const updateTxnEventLimit = journalUpdateProgressLimit

type updateTxnProgress struct {
	entries [updateTxnEventLimit]updateTxnEvent
	head    updateTxnLink
	tail    updateTxnTail
}

func updateTxnValidEvent(expected updateTxnSubject, event updateTxnEvent) bool {
	return event.version == updateTxnVersion && updateTxnSameSubject(expected, event.subject) &&
		event.state.valid() && updateTxnIDs(event.previous.id, event.link.id, event.proof) &&
		updateTxnNext(event.previous.revision, event.link.revision)
}

type updateTxnScanResult struct {
	head             updateTxnLink
	health           updateTxnEvent
	begun, completed updateState
	completions      [updateTxnEventLimit / 2]updateTxnEvent
}

func updateTxnScan(expected updateTxnSubject, progress updateTxnProgress) (updateTxnScanResult, bool) {
	result, valid := updateTxnScanPrefix(expected, progress)
	return result, valid && progress.tail == updateTxnCleanTail
}

func updateTxnScanPrefix(expected updateTxnSubject, progress updateTxnProgress) (updateTxnScanResult, bool) {
	result := updateTxnScanResult{head: updateTxnLink{id: expected.intent}}
	seen := map[string]bool{expected.intent: true}
	proofs := make(map[string]bool)
	gap := false
	for _, event := range progress.entries {
		if event == (updateTxnEvent{}) {
			gap = true
			continue
		}
		if gap || !updateTxnValidEvent(expected, event) || seen[event.link.id] || proofs[event.proof] ||
			seen[event.proof] || event.proof == event.link.id || proofs[event.link.id] ||
			event.previous != result.head {
			return result, false
		}
		index := updateStateIndex(event.state)
		switch event.kind {
		case updateTxnStarted:
			if result.begun != result.completed || index != updateStateIndex(result.completed)+1 {
				return result, false
			}
			result.begun = event.state
		case updateTxnCompleted:
			if result.begun == result.completed || event.state != result.begun {
				return result, false
			}
			if event.state == updateHealthVerified && !update.ValidDigest(event.proof) {
				return result, false
			}
			result.completed = event.state
			result.completions[index] = event
			if event.state == updateHealthVerified {
				result.health = event
			}
		default:
			return result, false
		}
		seen[event.link.id], proofs[event.proof] = true, true
		result.head = event.link
	}
	return result, progress.head == result.head
}

type updateTxnCache struct {
	presence updateTxnPresence
	base     updateTxnSubject // Prepared image from before the first event.
	event    updateTxnEvent
}

func updateTxnCacheAgrees(expected updateTxnSubject, cache updateTxnCache, result updateTxnScanResult) bool {
	if cache.presence == updateTxnAbsent {
		return cache == (updateTxnCache{presence: updateTxnAbsent})
	}
	if cache.presence != updateTxnPresent {
		return false
	}
	if cache.base != (updateTxnSubject{}) {
		return cache.event == (updateTxnEvent{}) && updateTxnSameSubject(expected, cache.base)
	}
	index := updateStateIndex(cache.event.state)
	return index >= 0 && cache.event.kind == updateTxnCompleted &&
		updateTxnValidEvent(expected, cache.event) &&
		cache.event == result.completions[index]
}

type updateTxnAbsence struct {
	installation, directory string
	status                  updateTxnPresence
}

func updateTxnValidAbsence(proof updateTxnAbsence) bool {
	return proof.status == updateTxnAbsent && updateTxnIDs(proof.installation, proof.directory)
}

type updateTxnExclusion struct {
	status          updateTxnPresence
	subject         updateTxnSubject
	boot, process   string
	pid             int
	head            updateTxnLink
	journalRevision uint64
	proof           string
}

func updateTxnExcludes(exclusion updateTxnExclusion, expected updateTxnSubject, evaluator updateTxnOwner, head updateTxnLink, revision uint64, proof string) bool {
	return exclusion.status == updateTxnPresent && updateTxnSameSubject(expected, exclusion.subject) &&
		exclusion.boot == evaluator.boot && exclusion.process == evaluator.process &&
		exclusion.pid > 0 && exclusion.pid == evaluator.pid &&
		exclusion.head == head && exclusion.journalRevision == revision &&
		exclusion.proof == proof && updateTxnIDs(proof)
}

func updateTxnObserverReport(observer updateTxnObserver, exclusion updateTxnExclusion) string {
	if _, fresh := observer.(updateTxnFresh); fresh {
		return fmt.Sprintf("Fresh observer at handoff journal revision %d with proof %s. Preparation witnesses were recorded and were not compared.",
			exclusion.journalRevision, exclusion.proof)
	}
	return ""
}

type updateTxnInput struct {
	presence                         updateTxnPresence
	expectedAbsence, observedAbsence updateTxnAbsence
	preparation                      updateTxnPreparation
	progress                         updateTxnProgress
	cache                            updateTxnCache
	selection                        updateTxnSelection
	exclusion                        updateTxnExclusion
	exclusionProof                   string
}

func updateTxnEvaluate(input updateTxnInput, observer updateTxnObserver) updateTxnDecision {
	switch observer := observer.(type) {
	case updateTxnContinuous:
		if input.presence == updateTxnAbsent && observer != (updateTxnContinuous{}) {
			return updateTxnDecision{outcome: updateTxnHold, reason: updateTxnUnverified}
		}
	case updateTxnFresh:
	default:
		return updateTxnDecision{outcome: updateTxnHold, reason: updateTxnUnverified}
	}
	if input.presence == updateTxnAbsent {
		expected, observed := input.expectedAbsence, input.observedAbsence
		if updateTxnValidAbsence(expected) && updateTxnValidAbsence(observed) &&
			expected == observed && input == (updateTxnInput{
			presence: updateTxnAbsent, expectedAbsence: expected, observedAbsence: observed,
		}) {
			return updateTxnDecision{outcome: updateTxnNothing, reason: updateTxnVerifiedAbsent}
		}
	}
	if input.presence != updateTxnPresent || input.expectedAbsence != (updateTxnAbsence{}) ||
		input.observedAbsence != (updateTxnAbsence{}) {
		return updateTxnDecision{outcome: updateTxnHold, reason: updateTxnUnverified}
	}
	evaluator := input.preparation.owner
	if reason := updateTxnCompareOwner(input.preparation.expectedOwner, evaluator, observer); reason != 0 {
		return updateTxnDecision{outcome: updateTxnHold, reason: reason}
	}
	if !updateTxnPrepare(input.preparation) {
		return updateTxnDecision{outcome: updateTxnHold, reason: updateTxnInvalidPreparation}
	}
	intent := input.preparation.expected
	subject := updateTxnSubject{intent.id, intent.key, input.preparation.expectedOwner}
	progress, valid := updateTxnScan(subject, input.progress)
	if !valid {
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnInvalidProgress}
	}
	if !updateTxnCacheAgrees(subject, input.cache, progress) {
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnInvalidCache}
	}
	if !updateTxnExcludes(input.exclusion, subject, evaluator, progress.head, input.selection.journal.revision, input.exclusionProof) {
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnMissingExclusion}
	}
	switch updateTxnSelect(intent, progress, input.selection, observer) {
	case updateTxnCommitSelected:
		return updateTxnDecision{updateTxnRollForward, progress.completed, updateTxnCommitObserved}
	case updateTxnSwitchPending:
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnPendingSwitch}
	case updateTxnSourceSelected:
		// The abort classification applies only to this operation's protected staging.
		return updateTxnDecision{updateTxnAbort, progress.completed, updateTxnSelectedSource}
	default:
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnUnsettledSelection}
	}
}
