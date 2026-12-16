package localcell

import "math"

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
	updateTxnClosedCommit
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
	layout, pg, schemaFrom, schemaTo      int
	channel, channelAction                string
	service                               updateTxnServicePolicy
	stopEpoch                             uint64
	sourceLineage, sourceData, stagedData string
	spaceReservation, custody, migration  string
	reservedBytes                         uint64
	handoff                               updateTxnHandoffPlan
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
			intent.sourceLineage, intent.sourceData, intent.stagedData, intent.spaceReservation, intent.custody, intent.migration) ||
		intent.stagedData == intent.sourceData || intent.highWaterScope == intent.stagedData ||
		intent.highWaterScope == intent.sourceData || intent.reservedBytes == 0 || intent.stopEpoch == 0 {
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
		LayoutVersion: intent.layout, PGMajor: intent.pg, SchemaFrom: intent.schemaFrom, SchemaTo: intent.schemaTo,
		Channel: intent.channel, ChannelAction: intent.channelAction, RecoveryPoint: intent.custody, State: updatePrepared,
	}
	if validateUpdateRecord(&record) != nil || !updateTxnValidHandoffPlan(intent.handoff) ||
		intent.handoff.old.rows.source.id.components != intent.source || intent.handoff.target.components != intent.target {
		return false
	}
	previous := intent.handoff.old.rows.source.binding
	return previous == (updateTxnBinding{}) || (previous.key.installation == intent.key.installation &&
		previous.key.operation != intent.key.operation && previous.key.generation <= intent.priorHighWater &&
		previous.data == intent.sourceData)
}

type updateTxnOwner struct {
	identity, host, boot, process string
	directory, configuration      string
	fence                         maintenanceFence
}

func updateTxnValidOwner(owner updateTxnOwner, key updateTxnKey) bool {
	return updateTxnIDs(owner.identity, owner.host, owner.boot, owner.process, owner.directory, owner.configuration) &&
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
		expected.owner.boot == observed.owner.boot && expected.owner.process == observed.owner.process &&
		expected.owner.directory == observed.owner.directory && expected.owner.configuration == observed.owner.configuration &&
		expected.owner.fence == observed.owner.fence
}

type updateTxnRetention struct {
	highWaterScope, sourceLineage, sourceData string
	highWater                                 int
}

type updateTxnPreparation struct {
	expected, observed   updateTxnIntent
	expectedOwner, owner updateTxnOwner
	retained             updateTxnRetention
}

func updateTxnPrepare(preparation updateTxnPreparation) bool {
	expected, observed := preparation.expected, preparation.observed
	return updateTxnValidIntent(expected) && updateTxnValidIntent(observed) && expected == observed &&
		updateTxnSameSubject(updateTxnSubject{expected.id, expected.key, preparation.expectedOwner},
			updateTxnSubject{observed.id, observed.key, preparation.owner}) &&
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
)

const updateTxnEventLimit = 18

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
	return result, progress.tail == updateTxnCleanTail && progress.head == result.head
}

type updateTxnCache struct {
	presence updateTxnPresence
	event    updateTxnEvent
}

func updateTxnCacheAgrees(expected updateTxnSubject, cache updateTxnCache, result updateTxnScanResult) bool {
	if cache.presence == updateTxnAbsent {
		return cache.event == (updateTxnEvent{})
	}
	index := updateStateIndex(cache.event.state)
	return cache.presence == updateTxnPresent && index >= 0 && cache.event.kind == updateTxnCompleted &&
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
	head            updateTxnLink
	journalRevision uint64
	proof           string
}

func updateTxnExcludes(exclusion updateTxnExclusion, expected updateTxnSubject, head updateTxnLink, revision uint64) bool {
	return exclusion.status == updateTxnPresent && updateTxnSameSubject(expected, exclusion.subject) &&
		exclusion.head == head && exclusion.journalRevision == revision && updateTxnIDs(exclusion.proof)
}

type updateTxnInput struct {
	presence                         updateTxnPresence
	expectedAbsence, observedAbsence updateTxnAbsence
	preparation                      updateTxnPreparation
	progress                         updateTxnProgress
	cache                            updateTxnCache
	selection                        updateTxnSelection
	exclusion                        updateTxnExclusion
}

func updateTxnEvaluate(input updateTxnInput) updateTxnDecision {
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
	switch updateTxnSelect(intent, progress, input.selection) {
	case updateTxnCommitSelected:
		return updateTxnDecision{updateTxnRollForward, progress.completed, updateTxnClosedCommit}
	case updateTxnSwitchPending:
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnPendingSwitch}
	case updateTxnSourceSelected:
		if !updateTxnExcludes(input.exclusion, subject, progress.head, input.selection.journal.revision) {
			return updateTxnDecision{updateTxnHold, progress.completed, updateTxnMissingExclusion}
		}
		// The abort classification applies only to this operation's protected staging.
		return updateTxnDecision{updateTxnAbort, progress.completed, updateTxnSelectedSource}
	default:
		return updateTxnDecision{updateTxnHold, progress.completed, updateTxnUnsettledSelection}
	}
}
