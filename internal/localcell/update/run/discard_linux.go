package run

import (
	"cmp"
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/bridge"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var errDiscardUnproved = errors.New("update discard evidence is unproved")

// DiscardRequest carries the two words exactly as the person typed them.
type DiscardRequest struct{ Operation, Confirmation string }

// DiscardResult keeps the proved fault apart from any later failure.
type DiscardResult struct {
	Opening     port.Opening
	Consent     update.DiscardConsent
	Publication trust.UpdateSwitchResult
	Read        update.DiscardReadback
	Switch      port.Switch
	Observed    trust.UpdateObservation
	Settled     trust.UpdateHandoffSettlement
}

// Discard runs inside the caller's update session. Open that session with
// operation so the publication and its checks can finish if work ends after
// the final cancellation check.
func Discard(work, operation context.Context, local port.Local, session trust.UpdateSession, request DiscardRequest) (DiscardResult, error) {
	var result DiscardResult
	opening, consent, err := normalize(operation, local.Normalize, &discardRequest{request.Operation, request.Confirmation,
		func(ctx context.Context) (update.DiscardJournal, error) {
			observed, err := session.Observe()
			if err != nil {
				return update.DiscardJournal{}, err
			}
			seen, source, err := readDiscardSwitch(ctx, local, port.Subject{}, observed)
			if err != nil {
				return update.DiscardJournal{}, err
			}
			journal, _ := discardJournal(seen, observed.Journal, observed, source)
			return journal, nil
		},
	})
	result.Opening, result.Consent = opening, consent
	if err != nil {
		return result, err
	}
	if opening.Mark != update.NextAbsent || opening.Operation != update.NextOpen || opening.Prefix != update.NextExact ||
		opening.Suffix != update.NextAbsent || opening.Fence != update.NextFenceExact {
		return result, errDiscardUnproved
	}
	observed, err := session.Observe()
	if err != nil {
		return result, err
	}
	_, journal, err := settleDiscardHandoff(session, observed)
	if err != nil {
		return result, err
	}
	seen, source, err := readDiscardSwitch(operation, local, opening.Subject, observed)
	if err != nil {
		return result, err
	}
	result.Switch = seen
	before, predecessor := discardJournal(seen, journal, observed, source)
	if admission := update.AdmitDiscard(consent, before); admission != update.DiscardAdmissionGranted {
		return result, discardRefusal{update.DiscardConsentGranted, admission}
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	result.Publication, err = session.FaultBound(observed, predecessor, seen.Target, before.Operation, seen.Binding, consent)
	after := result.Publication.After
	read, _ := discardJournal(seen, after.Journal, after, source)
	result.Read = update.ReadDiscard(consent, read, result.Publication.Outcome != trust.UpdateSwitchUnproved)
	switch result.Publication.Outcome {
	case trust.UpdateSwitchReplaced:
		if result.Read != update.DiscardReadHappened {
			return result, errDiscardUnproved
		}
		result.Observed = after
		result.Settled, _, err = settleDiscardHandoff(session, after)
		return result, err
	case trust.UpdateSwitchNotReplaced:
		return result, result.Publication.Publication.FirstError
	default:
		return result, cmp.Or(result.Publication.Publication.FirstError, err, errDiscardUnproved)
	}
}

// ReadDiscarded verifies a carried consent under fresh holds after an unproved
// publication. The run that encountered that publication can end. A later
// command can use this read.
func ReadDiscarded(operation context.Context, local port.Local, session trust.UpdateSession, consent update.DiscardConsent) (DiscardResult, error) {
	result := DiscardResult{Consent: consent}
	opening, _, err := normalize(operation, local.Normalize, nil)
	result.Opening = opening
	if err != nil {
		return result, err
	}
	if opening.Operation != update.NextOpen {
		return result, errDiscardUnproved
	}
	result.Observed, err = session.Observe()
	if err != nil {
		return result, err
	}
	var journal trust.HandoffJournal
	result.Settled, journal, err = settleDiscardHandoff(session, result.Observed)
	if err != nil {
		return result, err
	}
	seen, source, err := readDiscardSwitch(operation, local, opening.Subject, result.Observed)
	if err != nil {
		return result, err
	}
	result.Switch = seen
	read, _ := discardJournal(seen, journal, result.Observed, source)
	result.Read = update.ReadDiscard(consent, read, true)
	return result, nil
}

func settleDiscardHandoff(session trust.UpdateSession, observed trust.UpdateObservation) (trust.UpdateHandoffSettlement, trust.HandoffJournal, error) {
	settled := session.SettleHandoff(observed)
	journal, ok := observed.SettledHandoff(settled)
	if !ok {
		return settled, trust.HandoffJournal{}, cmp.Or(settled.FirstError, errDiscardUnproved)
	}
	return settled, journal, nil
}

func readDiscardSwitch(ctx context.Context, local port.Local, subject port.Subject, observed trust.UpdateObservation) (port.Switch, trust.HandoffHostMember, error) {
	seen, err := local.ReadSwitch(ctx, subject)
	if err != nil {
		return port.Switch{}, trust.HandoffHostMember{}, err
	}
	generation, err := trust.LoadGeneration(observed.Root, seen.Source)
	if err != nil {
		return port.Switch{}, trust.HandoffHostMember{}, err
	}
	source, err := trust.HandoffSignedHost(generation)
	return seen, source, err
}

func discardJournal(seen port.Switch, journal trust.HandoffJournal, observed trust.UpdateObservation, source trust.HandoffHostMember) (update.DiscardJournal, trust.HandoffPredecessor) {
	compared, predecessor := discardHandoff(seen, journal, observed, source)
	result := update.DiscardJournal{Operation: update.DiscardOperation(seen.Subject)}
	if seen.Binding != (update.Binding{}) {
		result.ExpectedBinding = update.BindingCommitment(seen.Binding)
		if row := journal.Generations[seen.Target]; row.UpdateBinding != nil {
			result.RowBinding = *row.UpdateBinding
		}
	}
	switch compared.Projection().Meaning {
	case update.HandoffOld:
		result.Image = update.DiscardImageNone
	case update.HandoffOwnStaged, update.HandoffPreStaged:
		result.Image = update.DiscardImagePrepared
	case update.HandoffActivating:
		if !seen.Later {
			result.Image = update.DiscardImageBound
		}
	case update.HandoffFaulted:
		result.Image = update.DiscardImageFaulted
	case update.HandoffCommitted:
		result.Image = update.DiscardImageCommitted
	}
	return result, predecessor
}

func discardHandoff(seen port.Switch, journal trust.HandoffJournal, observed trust.UpdateObservation, source trust.HandoffHostMember) (bridge.HandoffBridge, trust.HandoffPredecessor) {
	plan, evidence, err := switchHandoff(seen, journal, observed, source)
	if err != nil {
		return bridge.HandoffBridge{}, trust.HandoffPredecessor{}
	}
	compared, reason := bridge.Handoff(plan, journal, evidence)
	if reason != "" {
		return bridge.HandoffBridge{}, trust.HandoffPredecessor{}
	}
	return compared, trust.HandoffPredecessor{Generation: seen.Source, Revision: plan.Old.Generations[seen.Source].Revision}
}

func switchHandoff(seen port.Switch, journal trust.HandoffJournal, observed trust.UpdateObservation, source trust.HandoffHostMember) (bridge.HandoffPlan, bridge.HandoffEvidence, error) {
	old, err := trust.DecodeSavedHandoff(seen.Before)
	plan := bridge.HandoffPlan{
		Old: old, Source: seen.Source, Target: seen.Target, Limit: seen.Limit,
		TargetAnchor: trust.HandoffAnchor{Document: seen.Document, Installed: seen.Installed},
	}
	evidence := bridge.HandoffEvidence{
		Root: observed.Root, Trust: observed.Trust, Source: source, Count: seen.Count,
		Target: trust.HandoffHostMember{
			Generation: seen.Target, Document: seen.Document, Path: seen.Member.Path, Role: seen.Member.Role,
			Digest: seen.Member.Digest, Size: seen.Member.Size,
		},
	}
	row := journal.Generations[seen.Target]
	switch row.State {
	case "activated":
		evidence.Receipt = row.Receipt
		fallthrough
	case "activating", "faulted":
		evidence.Binding = seen.Binding
	}
	return plan, evidence, err
}
