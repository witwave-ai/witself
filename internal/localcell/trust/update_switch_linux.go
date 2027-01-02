package trust

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// UpdateSwitchResult keeps the writer's evidence and the independent observations.
// ReceiptIdentity is derived from the target member during commit preparation.
type UpdateSwitchResult struct {
	Outcome         UpdateSwitchOutcome
	Publication     UpdateSwitchPublicationEvidence
	Before, After   UpdateObservation
	ReceiptIdentity string
}

// UpdateSwitchPublicationEvidence includes the identity pinned by the author.
type UpdateSwitchPublicationEvidence struct {
	UpdatePublicationEvidence
	PublishedIdentity UpdateFileIdentity
}

func (s *updateSession) publishActivationIntent(expected UpdateObservation, source HandoffPredecessor, target, binding string, proof update.SwitchProof) UpdateSwitchResult {
	return s.switchActivation(expected, source, target, binding, proof, update.SwitchIntent)
}

func (s *updateSession) publishActivationCommit(expected UpdateObservation, source HandoffPredecessor, target, binding string, proof update.SwitchProof) UpdateSwitchResult {
	return s.switchActivation(expected, source, target, binding, proof, update.SwitchCommit)
}

func (s *updateSession) switchActivation(expected UpdateObservation, source HandoffPredecessor, target, binding string, proof update.SwitchProof, moment update.SwitchMoment) UpdateSwitchResult {
	check, finalCheck := proof.SwitchChecks(binding, moment)
	if check == nil {
		var result UpdateSwitchResult
		result.Publication.Record = UpdatePublicationHandoff
		result.Outcome = UpdateSwitchNotReplaced
		result.Publication.FirstError = ReasonStateInvalid
		return result
	}
	result, _ := s.publishHandoff(expected, check, finalCheck, func(before UpdateObservation) (string, string, error) {
		return s.activationSwitchImage(before, source, target, binding, moment)
	}, func(after UpdateObservation) error {
		s.switchTried[moment-update.SwitchIntent] = true
		if moment == update.SwitchIntent {
			s.intentAfter = after.switchSeal
		}
		return nil
	})
	return result
}

func (s *updateSession) publishHandoff(expected UpdateObservation, beforeRename, finalCheck func() error,
	prepare func(UpdateObservation) (string, string, error), afterReplace func(UpdateObservation) error,
) (result UpdateSwitchResult, secondErr error) {
	result.Publication.Record = UpdatePublicationHandoff
	result.Publication.FirstError = ReasonInstallationInvalid
	if !s.mu.TryLock() {
		s.switchBlocked.Store(true)
		return result, nil
	}
	defer s.mu.Unlock()
	if s.closed.Load() || s.switchBlocked.Load() || s.pair.PublicationUnproved() {
		return result, nil
	}
	defer func() {
		switch result.Outcome {
		case UpdateSwitchNotReplaced:
			if result.Publication.Attempt != 0 {
				s.handoffPublicationRefused = true
			}
		case UpdateSwitchUnproved:
			s.switchBlocked.Store(true)
			if result.Publication.Attempt != 0 {
				s.settledHandoff = nil
				s.pair.MarkPublicationUnproved()
			}
		}
	}()
	if s.failed != nil {
		result.Publication.FirstError = s.failed
		return result, nil
	}

	before, err := s.issueSwitchObservation()
	result.Before = before
	if err != nil {
		result.Publication.FirstError = err
		s.failed = err
		return result, nil
	}
	if expected.switchSeal == nil || *expected.switchSeal != *before.switchSeal || !reflect.DeepEqual(expected, before) {
		result.Publication.FirstError = ReasonStateInvalid
		return result, nil
	}
	if s.settledHandoff != nil && *s.settledHandoff != before.handoffRecord {
		result.Publication.FirstError = ReasonStateInvalid
		return result, nil
	}
	if s.handoffPublicationRefused || s.pair.PublicationWithdrawn() {
		result.Outcome = UpdateSwitchNotReplaced
		result.Publication.FirstError = ReasonHandoffTransition
		return result, nil
	}

	var next string
	next, result.ReceiptIdentity, result.Publication.FirstError = prepare(before)
	if result.Publication.FirstError == nil {
		probe := s.switchProbe
		probe.beforeRename = beforeRename
		probe.finalCheck = finalCheck
		var publishedPin *os.File
		probe.publishedIdentity = &result.Publication.PublishedIdentity
		probe.publishedPin = &publishedPin
		id := before.handoffRecord.identity
		probe.priorIdentity = &[2]uint64{id.Device, id.Inode}
		result.Publication.UpdatePublicationEvidence = s.publishUpdateRecordWith(func(work func() error) error { return work() },
			UpdatePublicationHandoff, []byte(before.handoffRecord.bytes), []byte(next), probe)
		if publishedPin != nil {
			defer func() { _ = publishedPin.Close() }()
		}
	}

	after, err := s.issueSwitchObservation()
	result.After = after
	result.Outcome = s.classifyHandoffPublication(result, next, err)
	if result.Outcome == UpdateSwitchReplaced {
		if s.settledHandoff != nil {
			record := after.handoffRecord
			s.settledHandoff = &record
		}
		if afterReplace != nil {
			return result, afterReplace(after)
		}
	}
	return result, err
}

func (s *updateSession) classifyHandoffPublication(result UpdateSwitchResult, next string, readErr error) UpdateSwitchOutcome {
	if readErr != nil {
		return UpdateSwitchUnproved
	}
	pub, before, after := result.Publication, result.Before, result.After
	switch {
	case !pub.Stages.RenameTried && (pub.Attempt == 0 || pub.Holds) && reflect.DeepEqual(before, after):
		return UpdateSwitchNotReplaced
	case !s.closed.Load() && !s.switchBlocked.Load() && !s.pair.PublicationUnproved() &&
		completeUpdateReplacement(pub.UpdatePublicationEvidence) &&
		after.handoffRecord.identity == pub.PublishedIdentity &&
		after.handoffRecord.bytes == next && sameUpdateSwitchContext(before, after):
		return UpdateSwitchReplaced
	default:
		return UpdateSwitchUnproved
	}
}

func (s *updateSession) activationSwitchImage(before UpdateObservation, source HandoffPredecessor, target, binding string, moment update.SwitchMoment) (string, string, error) {
	step := moment - update.SwitchIntent
	if s.switchTried[step] && s.pair.PublicationAttempted() {
		return "", "", ReasonHandoffTransition
	}
	if moment == update.SwitchCommit && (s.intentAfter == nil || *s.intentAfter != *before.switchSeal) {
		return "", "", ReasonHandoffTransition
	}

	var next HandoffJournal
	var err error
	if moment == update.SwitchIntent {
		next, err = HandoffUpdateIntent(before.Journal, source, target, binding)
	}
	if err != nil {
		return "", "", err
	}
	receipt, member, err := selectionReceipt(before, target)
	if err != nil {
		return "", "", err
	}
	if !installationEntryShape(installationEntryText(target, member.Role+"/"+member.Path)) {
		return "", "", ReasonPayloadIdentity
	}
	var identity string
	if moment == update.SwitchCommit {
		next, err = HandoffUpdateCommit(before.Journal, source, target, binding, before.Root, receipt, member)
		if err != nil {
			return "", "", err
		}
		identity = HandoffReceiptIdentity(&receipt)
	}
	image, err := HandoffCanonical(next)
	return image, identity, err
}

func selectionReceipt(before UpdateObservation, target string) (ActivationReceipt, HandoffHostMember, error) {
	generation, err := LoadGeneration(before.Root, target)
	if err != nil {
		return ActivationReceipt{}, HandoffHostMember{}, activationFailure(err)
	}
	member, err := HandoffSignedHost(generation)
	anchor := before.Journal.Generations[target].StagingAnchor
	if err != nil || member.Document != anchor.Document || !HandoffAnchorAdmitted(anchor, generation.Trust) {
		return ActivationReceipt{}, HandoffHostMember{}, ReasonPayloadIdentity
	}
	if err := RecheckGeneration(before.Root, generation); err != nil {
		return ActivationReceipt{}, HandoffHostMember{}, activationFailure(err)
	}
	host := filepath.Join(before.Root, "payload", target, member.Role, filepath.FromSlash(member.Path))
	identity, err := readHostIdentity(host)
	receipt := ActivationReceipt{Version: 1, Generation: target, Host: host, Identity: identity, ActivatedAt: time.Now().UTC()}
	if err != nil || !HandoffReceiptMatches(before.Root, &receipt, member) {
		return ActivationReceipt{}, HandoffHostMember{}, ReasonPayloadIdentity
	}
	return receipt, member, nil
}

func (s *updateSession) issueSwitchObservation() (UpdateObservation, error) {
	view, err := readUpdateTrust(s.ctx, s.writer.installationView, s.check)
	if err != nil {
		return UpdateObservation{}, err
	}
	fields, err := json.Marshal(view)
	if err != nil {
		return UpdateObservation{}, ReasonStateInvalid
	}
	view.switchSeal = &updateObservationSeal{
		issuer: &s.switchIssuer, fields: sha256.Sum256(fields), handoff: view.handoffRecord, trust: view.trustRecord,
	}
	return view, nil
}

func sameUpdateSwitchContext(before, after UpdateObservation) bool {
	// Exact new journal bytes independently establish the journal, active and
	// activating names. The old journal's inode is expected to be replaced.
	before.Journal, before.handoffRecord = after.Journal, after.handoffRecord
	before.Activated, before.Activating = after.Activated, after.Activating
	before.switchSeal = after.switchSeal
	return reflect.DeepEqual(before, after)
}

func completeUpdateReplacement(evidence UpdatePublicationEvidence) bool {
	return evidence.FirstError == nil && evidence.Attempt != 0 && evidence.Holds && evidence.Stages == (UpdatePublicationStages{
		Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true,
		ParentOpened: true, ParentSynced: true, Reopened: true, Check: UpdatePublicationNew,
	})
}
