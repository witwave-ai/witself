package localcell

import (
	"math"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateTxnRowState uint8

const (
	updateTxnRowStaged updateTxnRowState = iota + 1
	updateTxnRowActivating
	updateTxnRowActivated
	updateTxnRowSuperseded
	updateTxnRowFaulted
)

type updateTxnRowID struct {
	generation, entry string
	components        updateComponentSetIdentity
}

func updateTxnValidRowID(id updateTxnRowID) bool {
	return updateTxnIDs(id.generation, id.entry) && validUpdateSetIdentity(id.components, false)
}

type updateTxnBinding struct {
	intent      string
	key         updateTxnKey
	health      updateTxnLink
	healthProof string
	data        string
}

func updateTxnValidBinding(binding updateTxnBinding) bool {
	return updateTxnValidPriorBinding(binding) && binding.healthProof != ""
}

// The source may carry a prior binding without a separate proof reference.
func updateTxnValidPriorBinding(binding updateTxnBinding) bool {
	return updateTxnValidKey(binding.key) && binding.health.revision > 0 &&
		updateTxnIDs(binding.intent, binding.health.id, binding.data) &&
		(binding.healthProof == "" || (updateTxnIDs(binding.healthProof) &&
			binding.healthProof != binding.intent && binding.healthProof != binding.health.id))
}

type updateTxnRow struct {
	id      updateTxnRowID
	state   updateTxnRowState
	receipt string
	binding string
}

type updateTxnRows struct {
	source, target updateTxnRow
	other          string // Identity of the remaining journal rows.
}

// A generation's own revision and its predecessor pair are outside this
// projection. BRIDGE2 supplies them.
type updateTxnProjection struct {
	revision uint64
	rows     updateTxnRows
}

type updateTxnHandoffPlan struct {
	old    updateTxnProjection
	target updateTxnRowID
	limit  uint64 // Independently reserved revision headroom.
}

func updateTxnValidHandoffPlan(plan updateTxnHandoffPlan) bool {
	old, target := plan.old, plan.target
	source := old.rows.source
	return old.revision > 0 && old.revision <= math.MaxUint64-3 && plan.limit >= old.revision+3 &&
		updateTxnValidRowID(source.id) && updateTxnValidRowID(target) &&
		target.generation != source.id.generation && target.entry != source.id.entry &&
		updateTxnIDs(old.rows.other, source.receipt) &&
		source.state == updateTxnRowActivated &&
		(source.binding == "" || update.ValidDigest(source.binding)) &&
		(old.rows.target == (updateTxnRow{}) || old.rows.target == (updateTxnRow{id: target, state: updateTxnRowStaged}))
}

func updateTxnValidProjection(observed updateTxnProjection) bool {
	source, target := observed.rows.source, observed.rows.target
	if observed.revision == 0 || !updateTxnIDs(observed.rows.other, source.receipt) ||
		!updateTxnValidRowID(source.id) || (source.binding != "" && !update.ValidDigest(source.binding)) {
		return false
	}
	if target == (updateTxnRow{}) {
		return source.state == updateTxnRowActivated
	}
	if !updateTxnValidRowID(target.id) || source.id.generation == target.id.generation || source.id.entry == target.id.entry {
		return false
	}
	switch target.state {
	case updateTxnRowStaged:
		return source.state == updateTxnRowActivated && target.receipt == "" && target.binding == ""
	case updateTxnRowActivating, updateTxnRowFaulted:
		return source.state == updateTxnRowActivated && target.receipt == "" && update.ValidDigest(target.binding)
	case updateTxnRowActivated:
		return source.state == updateTxnRowSuperseded && updateTxnIDs(target.receipt) &&
			target.receipt != source.receipt && update.ValidDigest(target.binding)
	default:
		return false
	}
}

func updateTxnMatches(expected, observed updateTxnProjection) bool {
	return updateTxnValidProjection(expected) && updateTxnValidProjection(observed) &&
		expected.revision == observed.revision && expected.rows == observed.rows
}

type updateTxnSettlement uint8

const (
	updateTxnNoSettlement updateTxnSettlement = iota
	updateTxnDefinitiveCommit
	updateTxnExplicitDiscard
)

type updateTxnSelection struct {
	journal updateTxnProjection
	receipt string // Independent observation of the commit receipt.

	bridge *updateTxnBridgeEvidence // Admitted projections from the offline trust bridge.
}

type updateTxnBridgeEvidence struct {
	current, previous, old updateTxnProjection
	count                  uint64
	continuous             bool
}

func updateTxnSelectionProjection(image update.HandoffProjection, plan updateTxnHandoffPlan) (updateTxnProjection, bool) {
	if image == (update.HandoffProjection{}) {
		return updateTxnProjection{}, true
	}
	row := func(seen update.HandoffRow, id updateTxnRowID) (updateTxnRow, bool) {
		if seen == (update.HandoffRow{}) {
			return updateTxnRow{}, true
		}
		states := map[string]updateTxnRowState{
			"staged": updateTxnRowStaged, "activating": updateTxnRowActivating, "activated": updateTxnRowActivated,
			"superseded": updateTxnRowSuperseded, "faulted": updateTxnRowFaulted,
		}
		return updateTxnRow{id: id, state: states[seen.State], receipt: seen.Receipt, binding: seen.Binding},
			seen.Generation == id.generation && seen.Entry == id.entry
	}
	source, sourceOK := row(image.Source, plan.old.rows.source.id)
	target, targetOK := row(image.Target, plan.target)
	projection := updateTxnProjection{image.Revision, updateTxnRows{source, target, image.Other}}
	return projection, sourceOK && targetOK && updateTxnValidProjection(projection)
}

func updateTxnAdmitSelection(plan updateTxnHandoffPlan, evidence update.HandoffSelection) (updateTxnSelection, bool) {
	current, currentOK := updateTxnSelectionProjection(evidence.Current, plan)
	previous, previousOK := updateTxnSelectionProjection(evidence.Previous, plan)
	old, oldOK := updateTxnSelectionProjection(evidence.Old, plan)
	meaning := [...]update.HandoffMeaning{
		0: update.HandoffOld, updateTxnRowStaged: update.HandoffOwnStaged, updateTxnRowActivating: update.HandoffActivating,
		updateTxnRowActivated: update.HandoffCommitted, updateTxnRowFaulted: update.HandoffFaulted,
	}[current.rows.target.state]
	if meaning == update.HandoffOwnStaged && plan.old.rows.target != (updateTxnRow{}) {
		meaning = update.HandoffPreStaged
	}
	if !currentOK || !previousOK || !oldOK || current.revision == 0 || evidence.Revision != current.revision ||
		meaning != evidence.Meaning || evidence.Receipt != current.rows.target.receipt || old != plan.old {
		return updateTxnSelection{}, false
	}
	return updateTxnSelection{journal: current, receipt: evidence.Receipt,
		bridge: &updateTxnBridgeEvidence{current, previous, old, evidence.Count, evidence.Continuous}}, true
}

func updateTxnRebuildPrevious(plan updateTxnHandoffPlan, journal updateTxnProjection) (updateTxnProjection, updateTxnSettlement, bool) {
	if !updateTxnValidProjection(journal) {
		return updateTxnProjection{}, updateTxnNoSettlement, false
	}
	previous := journal
	settlement := updateTxnNoSettlement
	target := &previous.rows.target
	switch target.state {
	case 0:
		return updateTxnProjection{}, settlement, true
	case updateTxnRowStaged:
		if plan.old.rows.target != (updateTxnRow{}) {
			return updateTxnProjection{}, settlement, true
		}
		*target = updateTxnRow{}
	case updateTxnRowActivating:
		target.state, target.binding = updateTxnRowStaged, ""
	case updateTxnRowActivated:
		settlement = updateTxnDefinitiveCommit
		previous.rows.source.state = updateTxnRowActivated
		target.state, target.receipt = updateTxnRowActivating, ""
	case updateTxnRowFaulted:
		settlement = updateTxnExplicitDiscard
		target.state = updateTxnRowActivating
	}
	if previous.revision <= 1 {
		return updateTxnProjection{}, updateTxnNoSettlement, false
	}
	previous.revision--
	return previous, settlement, updateTxnValidProjection(previous)
}

type updateTxnSelectionResult uint8

const (
	updateTxnSelectionUnknown updateTxnSelectionResult = iota
	updateTxnSourceSelected
	updateTxnSwitchPending
	updateTxnCommitSelected
)

// Selection comes from exact journal replacements. The progress log can
// establish eligibility for a replacement but cannot select a generation.
func updateTxnSelect(intent updateTxnIntent, progress updateTxnScanResult, observed updateTxnSelection, observer updateTxnObserver) updateTxnSelectionResult {
	plan := intent.handoff
	if !updateTxnValidHandoffPlan(plan) {
		return updateTxnSelectionUnknown
	}
	_, retained := observer.(updateTxnContinuous)
	if bridge := observed.bridge; bridge == nil || bridge.count != progress.head.revision ||
		retained != bridge.continuous || bridge.old != plan.old || bridge.current != observed.journal {
		return updateTxnSelectionUnknown
	}
	switch observer := observer.(type) {
	case updateTxnContinuous:
		return updateTxnSelectObserved(intent, progress, observed, observer.previous, observer.settlement)
	case updateTxnFresh:
		previous, settlement, valid := updateTxnRebuildPrevious(plan, observed.journal)
		if valid {
			return updateTxnSelectObserved(intent, progress, observed, previous, settlement)
		}
	}
	return updateTxnSelectionUnknown
}

func updateTxnSwitchBinding(intent updateTxnIntent, progress updateTxnScanResult) update.Binding {
	return update.Binding{
		Intent: intent.id, Installation: intent.key.installation, Operation: intent.key.operation, Generation: uint64(intent.key.generation),
		HealthLink: progress.health.link.id, HealthRevision: progress.health.link.revision,
		HealthProof: progress.health.proof, CandidateData: intent.stagedData,
	}
}

func updateTxnSelectObserved(intent updateTxnIntent, progress updateTxnScanResult, observed updateTxnSelection, previous updateTxnProjection, settlement updateTxnSettlement) updateTxnSelectionResult {
	if observed.bridge.previous != previous {
		return updateTxnSelectionUnknown
	}
	const stageBoundary = 9
	const healthBoundary = updateTxnEventLimit - 2
	count := progress.head.revision
	plan := intent.handoff
	prestaged := plan.old.rows.target != (updateTxnRow{})
	staged := plan.old
	if !prestaged {
		staged.revision++
		staged.rows.target = updateTxnRow{id: plan.target, state: updateTxnRowStaged}
	}
	old := updateTxnMatches(plan.old, observed.journal) && previous == (updateTxnProjection{})
	staging := !prestaged && updateTxnMatches(staged, observed.journal) &&
		updateTxnMatches(plan.old, previous)
	if old || staging {
		inWindow := (old && (prestaged || count <= stageBoundary)) || (staging && count >= stageBoundary)
		if inWindow && count <= healthBoundary && settlement == updateTxnNoSettlement && observed.receipt == "" {
			return updateTxnSourceSelected
		}
		return updateTxnSelectionUnknown
	}
	if progress.health == (updateTxnEvent{}) {
		return updateTxnSelectionUnknown
	}
	bound := update.BindingCommitment(updateTxnSwitchBinding(intent, progress))
	activating := staged
	activating.revision++
	activating.rows.target.state = updateTxnRowActivating
	activating.rows.target.binding = bound
	if updateTxnMatches(activating, observed.journal) {
		if settlement == updateTxnNoSettlement && observed.receipt == "" && count == healthBoundary &&
			updateTxnMatches(staged, previous) {
			return updateTxnSwitchPending
		}
		return updateTxnSelectionUnknown
	}
	settled := activating
	settled.revision++
	if !updateTxnMatches(activating, previous) {
		return updateTxnSelectionUnknown
	}
	switch settlement {
	case updateTxnExplicitDiscard:
		settled.rows.target.state = updateTxnRowFaulted
		if observed.receipt == "" && count == healthBoundary && updateTxnMatches(settled, observed.journal) {
			return updateTxnSourceSelected
		}
	case updateTxnDefinitiveCommit:
		if updateTxnIDs(observed.receipt) && observed.receipt != settled.rows.source.receipt {
			settled.rows.source.state = updateTxnRowSuperseded
			settled.rows.target.state = updateTxnRowActivated
			settled.rows.target.receipt = observed.receipt
			if updateTxnMatches(settled, observed.journal) {
				return updateTxnCommitSelected
			}
		}
	}
	return updateTxnSelectionUnknown
}

type updateTxnPublicationKind uint8

const (
	updateTxnPublishIntent updateTxnPublicationKind = iota + 1
	updateTxnAppendEvidence
	updateTxnPublishCommitEvidence
)

type updateTxnPublicationCut struct {
	version        int
	kind           updateTxnPublicationKind
	intent         string
	key            updateTxnKey
	parent, object string
	previous, next updateTxnLink
	binding        updateTxnBinding
}

func updateTxnValidPublicationCut(cut updateTxnPublicationCut) bool {
	if cut.version != updateTxnVersion || !updateTxnValidKey(cut.key) ||
		!updateTxnIDs(cut.intent, cut.parent, cut.object, cut.next.id) || cut.parent == cut.object ||
		!updateTxnNext(cut.previous.revision, cut.next.revision) {
		return false
	}
	switch cut.kind {
	case updateTxnPublishIntent:
		return cut.previous == (updateTxnLink{}) && cut.next.id == cut.intent && cut.binding == (updateTxnBinding{})
	case updateTxnAppendEvidence:
		return updateTxnIDs(cut.previous.id) && cut.previous.id != cut.next.id && cut.next.id != cut.intent &&
			(cut.previous.revision == 0) == (cut.previous.id == cut.intent) && cut.next.revision <= updateTxnEventLimit &&
			cut.binding == (updateTxnBinding{})
	case updateTxnPublishCommitEvidence:
		// Commit evidence directly follows the completed health event at revision 16.
		return updateTxnIDs(cut.previous.id) && cut.previous.id != cut.next.id && cut.next.id != cut.intent &&
			cut.previous.id != cut.intent && cut.previous.revision == updateTxnEventLimit-2 &&
			updateTxnValidBinding(cut.binding) && cut.binding.intent == cut.intent && cut.binding.key == cut.key &&
			cut.binding.health.id == cut.previous.id && cut.binding.health.revision == cut.previous.revision &&
			cut.binding.healthProof != cut.next.id
	default:
		return false
	}
}

type updateTxnPublicationClass uint8

const (
	updateTxnInconclusive updateTxnPublicationClass = iota
	updateTxnDefinitelyOld
	updateTxnDefinitelyNew
)

type updateTxnPublicationEffect uint8

const (
	updateTxnNoEffect updateTxnPublicationEffect = iota + 1
	updateTxnFullEffect
)

type updateTxnPublicationView uint8

const (
	updateTxnViewOld updateTxnPublicationView = iota + 1
	updateTxnViewNew
	updateTxnViewReopenFailed // Only the author's original check can record this result.
)

type updateTxnFailure uint8

const (
	updateTxnWriteFailed updateTxnFailure = iota + 1
	updateTxnSyncFailed
	updateTxnCloseFailed
	updateTxnReplaceFailed
	updateTxnParentOpenFailed
	updateTxnParentSyncFailed
	updateTxnReopenFailed
	updateTxnAcknowledgementLost
)

type updateTxnPublicationProof struct {
	fullWrite, fileSync, closed, replaced bool
	parentOpened, parentSync, reopened    bool
	partial                               bool
}

// updateTxnPublicationObservation leaves effect unknown (zero) when a rename
// was attempted and did not succeed, even if reopening finds the old bytes.
type updateTxnPublicationObservation struct {
	cut      updateTxnPublicationCut
	effect   updateTxnPublicationEffect
	view     updateTxnPublicationView
	reopened updateTxnLink
	proof    updateTxnPublicationProof
	// The result of the author's original check. Zero means no check was recorded.
	authorCheck updateTxnPublicationView
}

type updateTxnPublicationResult struct {
	class       updateTxnPublicationClass
	primary     updateTxnFailure
	authorCheck updateTxnPublicationView
}

type updateTxnPublicationOrigin uint8

const (
	updateTxnPublicationAuthor updateTxnPublicationOrigin = iota + 1
	updateTxnPublicationLaterHolder
)

func updateTxnClassifyPublication(expected updateTxnPublicationCut, origin updateTxnPublicationOrigin, observed updateTxnPublicationObservation, primary updateTxnFailure) updateTxnPublicationResult {
	result := updateTxnPublicationResult{primary: primary, authorCheck: observed.authorCheck}
	if !updateTxnValidPublicationCut(expected) || !updateTxnValidPublicationCut(observed.cut) || expected != observed.cut {
		return result
	}
	proof := observed.proof
	if !proof.reopened || proof.partial {
		return result
	}
	switch origin {
	case updateTxnPublicationLaterHolder:
		// These syncs apply to the file and its parent before the holder rereads it.
		if proof.fileSync && proof.parentOpened && proof.parentSync {
			switch {
			case observed.view == updateTxnViewOld && observed.reopened == expected.previous:
				result.class = updateTxnDefinitelyOld
			case observed.view == updateTxnViewNew && observed.reopened == expected.next:
				result.class = updateTxnDefinitelyNew
			}
		}
		return result
	case updateTxnPublicationAuthor:
		// A later read cannot supply the author's original validation.
		if observed.view != observed.authorCheck || primary == updateTxnReopenFailed {
			return result
		}
	default:
		return result
	}
	switch observed.view {
	case updateTxnViewOld:
		if observed.effect == updateTxnNoEffect && observed.reopened == expected.previous &&
			!proof.replaced && !proof.parentOpened && !proof.parentSync &&
			(!proof.fileSync || proof.fullWrite) && (!proof.closed || proof.fullWrite) {
			result.class = updateTxnDefinitelyOld
		}
	case updateTxnViewNew:
		if (primary == 0 || primary == updateTxnAcknowledgementLost) &&
			observed.effect == updateTxnFullEffect && observed.reopened == expected.next &&
			proof.fullWrite && proof.fileSync && proof.closed && proof.replaced && proof.parentOpened && proof.parentSync {
			result.class = updateTxnDefinitelyNew
		}
	}
	return result
}
