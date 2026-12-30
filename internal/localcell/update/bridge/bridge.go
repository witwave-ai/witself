// Package bridge reads one generation journal as evidence about one update. It
// is apart from package update, which the server and the worker carry, because
// it needs the trust records.
package bridge

import (
	"encoding/json"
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

// HandoffMeaning identifies the journal's role in this particular operation.
type HandoffMeaning uint8

// HandoffOld through HandoffFaulted are the operation-relative journal meanings.
const (
	HandoffOld HandoffMeaning = iota + 1
	HandoffPreStaged
	HandoffOwnStaged
	HandoffActivating
	HandoffCommitted
	HandoffFaulted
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

// HandoffRow holds the identifiers and state the decision model compares.
type HandoffRow struct{ Generation, Entry, State, Receipt, Binding string }

// HandoffProjection excludes anchors, own activation revisions and predecessors.
type HandoffProjection struct {
	Revision       uint64
	Source, Target HandoffRow
	Other          string
}

// HandoffBridge carries the compared images and their decision projections.
type HandoffBridge struct {
	current, previous, old HandoffProjection
	journal, before, rows  string
	meaning                HandoffMeaning
	count                  uint64
	continuous             bool
}

// Projection returns decision evidence by value. A zero meaning denotes no evidence.
func (b HandoffBridge) Projection() (current, previous, old HandoffProjection, meaning HandoffMeaning, count uint64, continuous bool) {
	return b.current, b.previous, b.old, b.meaning, b.count, b.continuous
}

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

func handoffMeaning(state string, prestaged bool, count uint64) HandoffMeaning {
	meaning := map[string]HandoffMeaning{"": HandoffOld, "staged": HandoffOwnStaged,
		"activating": HandoffActivating, "activated": HandoffCommitted, "faulted": HandoffFaulted}[state]
	if meaning == HandoffOwnStaged && prestaged {
		meaning = HandoffPreStaged
	}
	bounds := [...]struct{ minimum, maximum uint64 }{
		HandoffOld: {0, 9}, HandoffPreStaged: {0, 16}, HandoffOwnStaged: {9, 16},
		HandoffActivating: {16, 16}, HandoffCommitted: {16, 18}, HandoffFaulted: {16, 16},
	}
	if r := bounds[meaning]; count < r.minimum || count > r.maximum {
		return 0
	}
	return meaning
}

func handoffBefore(plan HandoffPlan, journal trust.HandoffJournal, meaning HandoffMeaning, claim trust.HandoffPredecessor, commitment string) (actual, expected trust.HandoffJournal) {
	actual, expected = journal, plan.Old
	actual.Generations = maps.Clone(journal.Generations)
	actual.Revision--
	target := actual.Generations[plan.Target]
	switch meaning {
	case HandoffOwnStaged:
		delete(actual.Generations, plan.Target)
		return actual, expected
	case HandoffActivating:
		target.State, target.Predecessor, target.UpdateBinding = "staged", nil, nil
	case HandoffCommitted:
		source := actual.Generations[plan.Source]
		source.State = "activated"
		actual.Generations[plan.Source] = source
		target.State, target.Revision, target.Receipt = "activating", 0, nil
	case HandoffFaulted:
		target.State = "activating"
	}
	actual.Generations[plan.Target] = target

	expected.Generations = maps.Clone(expected.Generations)
	if _, staged := expected.Generations[plan.Target]; !staged {
		expected.Revision++
	}
	row := trust.HandoffRecord{State: "staged", StagingAnchor: plan.TargetAnchor}
	if meaning >= HandoffCommitted {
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

func receiptIdentity(receipt *trust.ActivationReceipt) string {
	if encoded, err := json.Marshal(receipt); receipt != nil && err == nil {
		return update.Digest(encoded)
	}
	return ""
}

func handoffProjection(journal trust.HandoffJournal, evidence HandoffEvidence, other string) HandoffProjection {
	if journal.Version == 0 {
		return HandoffProjection{}
	}
	project := func(member trust.HandoffHostMember) HandoffRow {
		record, exists := journal.Generations[member.Generation]
		if !exists {
			return HandoffRow{}
		}
		row := HandoffRow{Generation: member.Generation, State: record.State, Receipt: receiptIdentity(record.Receipt),
			Entry: update.EntryIdentity(member.Generation, record.StagingAnchor.Document, member.Path, member.Role, member.Size, member.Digest)}
		if record.UpdateBinding != nil {
			row.Binding = *record.UpdateBinding
		}
		return row
	}
	return HandoffProjection{journal.Revision, project(evidence.Source), project(evidence.Target), other}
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
	bound, committed := meaning >= HandoffActivating, meaning == HandoffCommitted
	current, canonicalErr := trust.HandoffCanonical(observed)
	switch {
	case evidence.Source.Generation != plan.Source || evidence.Target.Generation != plan.Target ||
		evidence.Source.Document != source.StagingAnchor.Document || evidence.Target.Document != plan.TargetAnchor.Document:
		return HandoffBridge{}, RefusedAnchorAdmission
	case bound && (target.Predecessor == nil || *target.Predecessor != claim):
		return HandoffBridge{}, RefusedPredecessor
	case !bound && b != (update.Binding{}), bound && (target.UpdateBinding == nil || *target.UpdateBinding != binding ||
		!update.ValidOperationIdentifier(b.Operation, b.Generation) || b.HealthRevision != 16 || b.Intent == "" || b.Installation == "" ||
		b.HealthLink == "" || b.HealthProof == "" || b.CandidateData == "" || b.HealthProof == b.Intent || b.HealthProof == b.HealthLink):
		return HandoffBridge{}, RefusedBinding
	case committed && target.Revision != observed.Revision:
		return HandoffBridge{}, RefusedOwnRevision
	case canonicalErr != nil, meaning != HandoffOld && target.StagingAnchor != plan.TargetAnchor,
		!trust.HandoffReceiptMatches(evidence.Root, source.Receipt, evidence.Source),
		!committed && evidence.Receipt != nil, committed && (source.State != "superseded" ||
			!trust.HandoffReceiptMatches(evidence.Root, target.Receipt, evidence.Target) ||
			evidence.Receipt == nil || receiptIdentity(target.Receipt) != receiptIdentity(evidence.Receipt)):
		return HandoffBridge{}, RefusedPreservation
	}
	var before trust.HandoffJournal
	previous, actual, expected := "", current, old
	if meaning > HandoffPreStaged {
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
		current: handoffProjection(observed, evidence, other), previous: handoffProjection(before, evidence, other),
		old: handoffProjection(plan.Old, evidence, other), journal: current, before: previous, rows: rows,
		meaning: meaning, count: evidence.Count, continuous: evidence.Before != nil,
	}, ""
}
