package trust

import "github.com/witwave-ai/witself/internal/localcell/update"

func (s *updateSession) faultBound(expected UpdateObservation, source HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent) (UpdateSwitchResult, error) {
	return s.publishHandoff(expected, nil, nil, func(before UpdateObservation) (string, string, error) {
		if s.settledHandoff == nil {
			return "", "", ReasonStateInvalid
		}
		rowBinding := before.Journal.Generations[target].UpdateBinding
		if rowBinding == nil {
			return "", "", ReasonHandoffTransition
		}
		next, err := HandoffUpdateFault(before.Journal, source, target, *rowBinding)
		if err != nil {
			return "", "", err
		}
		if binding.Installation != before.InstallationID || binding.Operation != operation.ID || binding.Generation != uint64(operation.Generation) ||
			!binding.ValidHealth() || binding.Intent == "" || binding.HealthLink == "" || binding.CandidateData == "" {
			return "", "", ReasonStateInvalid
		}
		if update.AdmitDiscard(consent, update.DiscardJournal{
			Image: update.DiscardImageBound, Operation: operation,
			RowBinding: *rowBinding, ExpectedBinding: update.BindingCommitment(binding),
		}) != update.DiscardAdmissionGranted {
			return "", "", ReasonStateInvalid
		}
		image, err := HandoffCanonical(next)
		return image, "", err
	}, nil)
}
