//go:build linux || darwin

package bridge

import (
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// RefusedSettlement means the observed handoff lacks proof in the current hold.
const RefusedSettlement Reason = "handoff_settlement"

// Selection reads the handoff's role only after its exact image is settled.
func Selection(plan HandoffPlan, observed trust.UpdateObservation, evidence HandoffEvidence, settlement trust.UpdateHandoffSettlement) (update.NextSelection, Reason) {
	journal, settled := observed.SettledHandoff(settlement)
	if !settled {
		return "", RefusedSettlement
	}
	bridge, reason := Handoff(plan, journal, evidence)
	if reason != "" {
		return update.NextOtherSelection, reason
	}
	return [update.HandoffFaulted + 1]update.NextSelection{
		update.HandoffOld:        update.NextUntouched,
		update.HandoffPreStaged:  update.NextPrestaged,
		update.HandoffOwnStaged:  update.NextStaged,
		update.HandoffActivating: update.NextIntent,
		update.HandoffCommitted:  update.NextCommit,
		update.HandoffFaulted:    update.NextDiscarded,
	}[bridge.Projection().Meaning], ""
}
