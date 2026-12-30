package trust

import (
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"reflect"
	"time"
)

// UpdateSwitchResult keeps the writer's evidence and the independent observations.
// ReceiptIdentity is derived from the target member during commit preparation.
type UpdateSwitchResult struct {
	Outcome         UpdateSwitchOutcome
	Publication     UpdatePublicationEvidence
	Before, After   UpdateObservation
	ReceiptIdentity string
}

func (s *updateSession) publishActivationIntent(expected UpdateObservation, source HandoffPredecessor, target, binding string, check, finalCheck func() error) UpdateSwitchResult {
	return s.switchActivation(expected, source, target, binding, check, finalCheck, 0)
}

func (s *updateSession) publishActivationCommit(expected UpdateObservation, source HandoffPredecessor, target, binding string, check, finalCheck func() error) UpdateSwitchResult {
	return s.switchActivation(expected, source, target, binding, check, finalCheck, 1)
}

func (s *updateSession) switchActivation(expected UpdateObservation, source HandoffPredecessor, target, binding string, check, finalCheck func() error, step int) (result UpdateSwitchResult) {
	result.Publication = UpdatePublicationEvidence{Record: UpdatePublicationHandoff, FirstError: ReasonInstallationInvalid}
	if !s.mu.TryLock() {
		s.switchBlocked.Store(true)
		return result
	}
	defer s.mu.Unlock()
	if s.closed.Load() || s.switchBlocked.Load() {
		return result
	}
	defer func() {
		if result.Outcome == UpdateSwitchUnproved {
			s.switchBlocked.Store(true)
		}
	}()
	if s.failed != nil {
		result.Publication.FirstError = s.failed
		return result
	}

	before, err := s.issueSwitchObservation()
	result.Before = before
	if err != nil {
		result.Publication.FirstError = err
		s.failed = err
		return result
	}
	if expected.switchSeal == nil || *expected.switchSeal != *before.switchSeal || !reflect.DeepEqual(expected, before) {
		result.Publication.FirstError = ReasonStateInvalid
		return result
	}

	var next string
	if check == nil || finalCheck == nil {
		result.Publication.FirstError = ReasonStateInvalid
	} else {
		next, result.ReceiptIdentity, result.Publication.FirstError = s.activationSwitchImage(before, source, target, binding, step)
	}
	if result.Publication.FirstError == nil {
		probe := s.switchProbe
		probe.beforeRename = check
		probe.finalCheck = finalCheck
		id := before.handoffRecord.identity
		probe.priorIdentity = &[2]uint64{id.Device, id.Inode}
		result.Publication = s.publishUpdateRecordWith(func(work func() error) error { return work() },
			UpdatePublicationHandoff, []byte(before.handoffRecord.bytes), []byte(next), probe)
	}

	after, err := s.issueSwitchObservation()
	result.After = after
	if err == nil {
		switch {
		case !result.Publication.Stages.RenameTried && reflect.DeepEqual(before, after):
			result.Outcome = UpdateSwitchNotReplaced
		case !s.closed.Load() && !s.switchBlocked.Load() && completeUpdateReplacement(result.Publication) &&
			after.handoffRecord.bytes == next && sameUpdateSwitchContext(before, after):
			result.Outcome = UpdateSwitchReplaced
			if step == 0 {
				s.intentAfter = after.switchSeal
			}
		}
	}
	return result
}

func (s *updateSession) activationSwitchImage(before UpdateObservation, source HandoffPredecessor, target, binding string, step int) (string, string, error) {
	if s.switchTried[step] && s.pair.PublicationAttempted() {
		return "", "", ReasonHandoffTransition
	}
	s.switchTried[step] = true
	if step == 1 && (s.intentAfter == nil || *s.intentAfter != *before.switchSeal) {
		return "", "", ReasonHandoffTransition
	}

	var next HandoffJournal
	var err error
	if step == 0 {
		next, err = HandoffUpdateIntent(before.Journal, source, target, binding)
	}
	if err != nil {
		return "", "", err
	}
	receipt, member, err := selectionReceipt(before, target)
	if err != nil {
		return "", "", err
	}
	var identity string
	if step == 1 {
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
