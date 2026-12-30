// Package bridge reads one generation journal as evidence about one update. It
// is apart from package update, which the server and the worker carry, because
// it needs the trust records.
package bridge

import (
	"maps"
	"math"
	"slices"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// Reason identifies the first failed journal check.
type Reason string

// RefusedAnchorPresence through RefusedProgress identify journal refusal reasons.
const (
	RefusedAnchorPresence  Reason = "anchor_presence"
	RefusedAnchorAdmission Reason = "anchor_admission"
	RefusedOwnRevision     Reason = "own_revision"
	RefusedPredecessor     Reason = "predecessor"
	RefusedBinding         Reason = "binding"
	RefusedPreservation    Reason = "preservation"
	RefusedProgress        Reason = "progress"
)

// HandoffPlan retains the preparation's exact journal and target anchor.
type HandoffPlan struct {
	Old            trust.HandoffJournal
	Source, Target string
	TargetAnchor   trust.HandoffAnchor
	Limit          uint64
}

// HandoffEvidence supplies independent trust, prefix and publication evidence.
type HandoffEvidence struct {
	Trust          trust.StateSnapshot
	Root           string
	Source, Target trust.HandoffHostMember
	Binding        update.Binding
	Receipt        *trust.ActivationReceipt
	Count          uint64
	Before         *trust.HandoffJournal // Nil for fresh, empty image when continuous without a replacement.
}

// HandoffBridge carries the compared images and their decision projections.
type HandoffBridge struct {
	selection             update.HandoffSelection
	journal, before, rows string
}

// Projection returns the admitted selection by value.
func (b HandoffBridge) Projection() update.HandoffSelection { return b.selection }

// Images returns canonical JSON for the observed image, its predecessor and the ordered foreign rows.
func (b HandoffBridge) Images() (observed, before, rows string) {
	return b.journal, b.before, b.rows
}

func checkHandoffRows(journal trust.HandoffJournal, state trust.StateSnapshot, target string, active uint64) Reason {
	for _, name := range slices.Sorted(maps.Keys(journal.Generations)) {
		row := journal.Generations[name]
		p, receipt, limit := row.Predecessor, row.Receipt, row.Revision
		completed := row.State == "activated" || row.State == "superseded" || row.State == "retired"
		switch row.State {
		case "activating":
			limit = journal.Revision
		case "faulted":
			limit = max(journal.Revision, 1) - 1
		}
		staged := row.State == "staged"
		switch {
		case !trust.HandoffAnchorPresent(row.StagingAnchor):
			return RefusedAnchorPresence
		case !trust.HandoffAnchorAdmitted(row.StagingAnchor, state):
			return RefusedAnchorAdmission
		case completed && (receipt == nil || receipt.Version != 1 || receipt.Generation != name ||
			row.Revision == 0 || row.Revision > journal.Revision), !completed && (receipt != nil || row.Revision != 0),
			(row.State == "superseded" || row.State == "retired") && row.Revision >= active:
			return RefusedOwnRevision
		case staged && p != nil, !staged && (p == nil || p.Revision >= limit):
			return RefusedPredecessor
		case row.UpdateBinding != nil && (staged || !update.ValidDigest(*row.UpdateBinding)):
			return RefusedBinding
		case row.State == "activating" && name != target:
			return RefusedPreservation
		}
	}
	return ""
}

func handoffMeaning(state string, prestaged bool, count uint64) update.HandoffMeaning {
	meaning := map[string]update.HandoffMeaning{"": update.HandoffOld, "staged": update.HandoffOwnStaged,
		"activating": update.HandoffActivating, "activated": update.HandoffCommitted, "faulted": update.HandoffFaulted}[state]
	if meaning == update.HandoffOwnStaged && prestaged {
		meaning = update.HandoffPreStaged
	}
	bounds := [...]struct{ minimum, maximum uint64 }{
		update.HandoffOld: {0, 9}, update.HandoffPreStaged: {0, 16}, update.HandoffOwnStaged: {9, 16},
		update.HandoffActivating: {16, 16}, update.HandoffCommitted: {16, 18}, update.HandoffFaulted: {16, 16},
	}
	if r := bounds[meaning]; count < r.minimum || count > r.maximum {
		return 0
	}
	return meaning
}

func handoffBefore(plan HandoffPlan, journal trust.HandoffJournal, meaning update.HandoffMeaning, claim trust.HandoffPredecessor, commitment string) (actual, expected trust.HandoffJournal) {
	actual, expected = journal, plan.Old
	actual.Generations = maps.Clone(journal.Generations)
	actual.Revision--
	target := actual.Generations[plan.Target]
	switch meaning {
	case update.HandoffOwnStaged:
		delete(actual.Generations, plan.Target)
		return actual, expected
	case update.HandoffActivating:
		target.State, target.Predecessor, target.UpdateBinding = "staged", nil, nil
	case update.HandoffCommitted:
		source := actual.Generations[plan.Source]
		source.State = "activated"
		actual.Generations[plan.Source] = source
		target.State, target.Revision, target.Receipt = "activating", 0, nil
	case update.HandoffFaulted:
		target.State = "activating"
	}
	actual.Generations[plan.Target] = target

	expected.Generations = maps.Clone(expected.Generations)
	if _, staged := expected.Generations[plan.Target]; !staged {
		expected.Revision++
	}
	row := trust.HandoffRecord{State: "staged", StagingAnchor: plan.TargetAnchor}
	if meaning >= update.HandoffCommitted {
		expected.Revision++
		row.State, row.Predecessor, row.UpdateBinding = "activating", &claim, &commitment
	}
	expected.Generations[plan.Target] = row
	return actual, expected
}

func matchesBefore(read trust.HandoffJournal, expected string) bool {
	if expected == "" {
		return read.Version == 0 && read.Revision == 0 && read.Generations == nil
	}
	actual, err := trust.HandoffCanonical(read)
	return err == nil && actual == expected
}

func handoffProjection(journal trust.HandoffJournal, evidence HandoffEvidence, other string) update.HandoffProjection {
	if journal.Version == 0 {
		return update.HandoffProjection{}
	}
	project := func(member trust.HandoffHostMember) update.HandoffRow {
		record, exists := journal.Generations[member.Generation]
		if !exists {
			return update.HandoffRow{}
		}
		row := update.HandoffRow{Generation: member.Generation, State: record.State, Receipt: trust.HandoffReceiptIdentity(record.Receipt),
			Entry: update.EntryIdentity(member.Generation, record.StagingAnchor.Document, member.Path, member.Role, member.Size, member.Digest)}
		if record.UpdateBinding != nil {
			row.Binding = *record.UpdateBinding
		}
		return row
	}
	return update.HandoffProjection{
		Revision: journal.Revision, Source: project(evidence.Source), Target: project(evidence.Target), Other: other,
	}
}

// Handoff checks one complete journal and rebuilds its actual before-image.
func Handoff(plan HandoffPlan, observed trust.HandoffJournal, evidence HandoffEvidence) (HandoffBridge, Reason) {
	source, target := observed.Generations[plan.Source], observed.Generations[plan.Target]
	oldSource, oldTarget := plan.Old.Generations[plan.Source], plan.Old.Generations[plan.Target]
	old, err := trust.HandoffCanonical(plan.Old)
	if err != nil || plan.Source == plan.Target || oldSource.State != "activated" ||
		(oldTarget.State != "" && (oldTarget.State != "staged" || oldTarget.StagingAnchor != plan.TargetAnchor)) ||
		plan.Old.Revision == 0 || plan.Old.Revision > math.MaxUint64-3 || plan.Limit < plan.Old.Revision+3 {
		return HandoffBridge{}, RefusedPreservation
	}
	if reason := checkHandoffRows(observed, evidence.Trust, plan.Target, max(source.Revision, target.Revision)); reason != "" {
		return HandoffBridge{}, reason
	}
	meaning := handoffMeaning(target.State, oldTarget.State == "staged", evidence.Count)
	if meaning == 0 {
		return HandoffBridge{}, RefusedProgress
	}
	claim := trust.HandoffPredecessor{Generation: plan.Source, Revision: oldSource.Revision}
	b := evidence.Binding
	binding := update.BindingCommitment(b)
	bound, committed := meaning >= update.HandoffActivating, meaning == update.HandoffCommitted
	current, canonicalErr := trust.HandoffCanonical(observed)
	switch {
	case evidence.Source.Generation != plan.Source || evidence.Target.Generation != plan.Target ||
		evidence.Source.Document != source.StagingAnchor.Document || evidence.Target.Document != plan.TargetAnchor.Document:
		return HandoffBridge{}, RefusedAnchorAdmission
	case bound && (target.Predecessor == nil || *target.Predecessor != claim):
		return HandoffBridge{}, RefusedPredecessor
	case !bound && b != (update.Binding{}), bound && (target.UpdateBinding == nil || *target.UpdateBinding != binding ||
		!update.ValidOperationIdentifier(b.Operation, b.Generation) || !b.ValidHealth() || b.Intent == "" || b.Installation == "" ||
		b.HealthLink == "" || b.CandidateData == ""):
		return HandoffBridge{}, RefusedBinding
	case committed && target.Revision != observed.Revision:
		return HandoffBridge{}, RefusedOwnRevision
	case canonicalErr != nil, meaning != update.HandoffOld && target.StagingAnchor != plan.TargetAnchor,
		!trust.HandoffReceiptMatches(evidence.Root, source.Receipt, evidence.Source),
		!committed && evidence.Receipt != nil, committed && (source.State != "superseded" ||
			!trust.HandoffReceiptMatches(evidence.Root, target.Receipt, evidence.Target) ||
			evidence.Receipt == nil || trust.HandoffReceiptIdentity(target.Receipt) != trust.HandoffReceiptIdentity(evidence.Receipt)):
		return HandoffBridge{}, RefusedPreservation
	}
	var before trust.HandoffJournal
	previous, actual, expected := "", current, old
	if meaning > update.HandoffPreStaged {
		var plannedBefore trust.HandoffJournal
		before, plannedBefore = handoffBefore(plan, observed, meaning, claim, binding)
		previous, _ = trust.HandoffCanonical(before)
		expected, _ = trust.HandoffCanonical(plannedBefore)
		actual = previous
	}
	if actual == "" || actual != expected || (evidence.Before != nil && !matchesBefore(*evidence.Before, previous)) {
		return HandoffBridge{}, RefusedPreservation
	}
	rows, err := trust.HandoffRemaining(current, plan.Source, plan.Target)
	if err != nil {
		return HandoffBridge{}, RefusedPreservation
	}
	other := update.Digest([]byte(rows))
	return HandoffBridge{
		selection: update.HandoffSelection{
			Current: handoffProjection(observed, evidence, other), Previous: handoffProjection(before, evidence, other),
			Old: handoffProjection(plan.Old, evidence, other), Meaning: meaning, Count: evidence.Count,
			Continuous: evidence.Before != nil, Receipt: trust.HandoffReceiptIdentity(evidence.Receipt), Revision: observed.Revision,
		},
		journal: current, before: previous, rows: rows,
	}, ""
}

// Claims reduces a complete staging census to the first obligation of an abort.
// A nil census represents an unread observation.
func Claims(operation string, members map[string]update.StageMember, observations map[string]update.StageObservation) update.NextProof {
	if observations == nil || operation == "" {
		return 0
	}
	for name := range members {
		if _, observed := observations[name]; !observed {
			return update.NextOther
		}
	}
	proof := update.NextExact
	for name, obs := range observations {
		member := members[name]
		member.Temporary = member.Temporary || obs.PayloadTemporary
		obs.Actor = operation
		_, step := update.ClassifyStageClaim(member, obs, true)
		if step == update.StageRefuse {
			return update.NextOther
		}
		if !slices.ContainsFunc(member.Claims, func(claim update.StageClaim) bool { return claim.Operation == operation }) {
			continue
		}
		if !obs.OriginalSynced || !obs.TicketSynced {
			proof = update.NextUnsynced
		} else if step == update.StageConsume && proof != update.NextUnsynced {
			proof = update.NextPending
		}
	}
	return proof
}
