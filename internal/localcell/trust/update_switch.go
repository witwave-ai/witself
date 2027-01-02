package trust

import (
	"maps"
	"math"
	"slices"
)

// HandoffUpdateStage builds the staged image for a target without a journal row.
func HandoffUpdateStage(prior HandoffJournal, target string, anchor HandoffAnchor) (HandoffJournal, error) {
	if _, exists := prior.Generations[target]; exists {
		return HandoffJournal{}, ReasonHandoffTransition
	}
	next, err := prepareHandoffUpdate(prior, 1)
	if err != nil {
		return HandoffJournal{}, err
	}
	next.Generations[target] = HandoffRecord{State: "staged", StagingAnchor: anchor}
	return finishHandoffUpdate(next)
}

// HandoffUpdateIntent binds the staged target to the active source and update.
func HandoffUpdateIntent(prior HandoffJournal, source HandoffPredecessor, target, binding string) (HandoffJournal, error) {
	active, staged := prior.Generations[source.Generation], prior.Generations[target]
	if active.State != "activated" || active.Revision != source.Revision ||
		staged.State != "staged" || staged.Predecessor != nil || staged.UpdateBinding != nil {
		return HandoffJournal{}, ReasonHandoffTransition
	}
	for _, row := range prior.Generations {
		if row.State == "activating" {
			return HandoffJournal{}, ReasonHandoffTransition
		}
	}
	// Both this replacement and its completion need a revision.
	next, err := prepareHandoffUpdate(prior, 2)
	if err != nil {
		return HandoffJournal{}, err
	}
	recordActivatingIntent(&next, target, source)
	row := next.Generations[target]
	row.UpdateBinding = &binding
	next.Generations[target] = row
	return finishHandoffUpdate(next)
}

// HandoffUpdateCommit builds the completed image using the target's signed host member.
func HandoffUpdateCommit(prior HandoffJournal, source HandoffPredecessor, target, binding, root string, receipt ActivationReceipt, member HandoffHostMember) (HandoffJournal, error) {
	if !matchesHandoffUpdateIntent(prior, source, target, binding) {
		return HandoffJournal{}, ReasonHandoffTransition
	}
	if member.Generation != target || member.Document != prior.Generations[target].StagingAnchor.Document ||
		member.Role != "service_host" || !HandoffReceiptMatches(root, &receipt, member) {
		return HandoffJournal{}, ReasonPayloadIdentity
	}
	next, err := prepareHandoffUpdate(prior, 1)
	if err != nil {
		return HandoffJournal{}, err
	}
	completeActivation(&next, target, receipt)
	return finishHandoffUpdate(next)
}

// HandoffUpdateFault builds the faulted image, retaining the active source.
func HandoffUpdateFault(prior HandoffJournal, source HandoffPredecessor, target, binding string) (HandoffJournal, error) {
	if !matchesHandoffUpdateIntent(prior, source, target, binding) {
		return HandoffJournal{}, ReasonHandoffTransition
	}
	next, err := prepareHandoffUpdate(prior, 1)
	if err != nil {
		return HandoffJournal{}, err
	}
	if err := handoffTransition(&next, target, "faulted"); err != nil {
		return HandoffJournal{}, err
	}
	return finishHandoffUpdate(next)
}

func matchesHandoffUpdateIntent(prior HandoffJournal, source HandoffPredecessor, target, binding string) bool {
	active, pending := prior.Generations[source.Generation], prior.Generations[target]
	return active.State == "activated" && active.Revision == source.Revision && pending.State == "activating" &&
		pending.Predecessor != nil && *pending.Predecessor == source && pending.UpdateBinding != nil && *pending.UpdateBinding == binding
}

func prepareHandoffUpdate(prior HandoffJournal, replacements uint64) (HandoffJournal, error) {
	if prior.Revision > math.MaxUint64-replacements {
		return HandoffJournal{}, ReasonStateInvalid
	}
	// Check the exact prior before a transition can overwrite an invalid field.
	// The codec also requires version 2 and at most one active and pending row.
	if _, err := HandoffCanonical(prior); err != nil {
		return HandoffJournal{}, err
	}
	prior.Generations = maps.Clone(prior.Generations)
	return prior, nil
}

func finishHandoffUpdate(next HandoffJournal) (HandoffJournal, error) {
	next.Revision++
	if _, err := HandoffCanonical(next); err != nil {
		return HandoffJournal{}, err
	}
	for name, row := range next.Generations {
		if row.Receipt != nil {
			receipt := *row.Receipt
			receipt.Args = slices.Clone(receipt.Args)
			row.Receipt = &receipt
		}
		if row.Predecessor != nil {
			predecessor := *row.Predecessor
			row.Predecessor = &predecessor
		}
		if row.UpdateBinding != nil {
			binding := *row.UpdateBinding
			row.UpdateBinding = &binding
		}
		next.Generations[name] = row
	}
	return next, nil
}
