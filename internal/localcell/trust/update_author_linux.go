package trust

func (s *updateSession) settleHandoff(observation UpdateObservation) UpdateHandoffSettlement {
	evidence := UpdatePublicationEvidence{Record: UpdatePublicationHandoff}
	record := observation.handoffRecord
	evidence.FirstError = s.use(func() error {
		if observation.switchSeal == nil || observation.switchSeal.issuer != &s.switchIssuer {
			return ReasonStateInvalid
		}
		if err := s.checkSettledHandoff(record); err != nil {
			return err
		}
		probe := s.settlementProbe
		probe.update, probe.checkHolds = true, s.checkPublicationEffect
		if err := settleObservedUpdateRecord(s.writer.installationView, record, probe, &evidence); err != nil {
			return err
		}
		if !s.pair.PublicationAttempted() {
			s.settledHandoff = &record
		}
		return nil
	})
	return sealUpdateHandoff(observation, s.writer.root, evidence, s.use, func() error {
		if err := s.checkPublicationEffect(); err != nil {
			return err
		}
		return s.checkSettledHandoff(record)
	})
}

// checkSettledHandoff runs with the session locked, including when a seal is used.
func (s *updateSession) checkSettledHandoff(record updateObservedRecord) error {
	if s.pair.PublicationAttempted() && (s.settledHandoff == nil || *s.settledHandoff != record) {
		return ReasonStateInvalid
	}
	return nil
}

func (s *updateSession) settleTrust(observation UpdateObservation) error {
	return s.use(func() error {
		if observation.switchSeal == nil || observation.switchSeal.issuer != &s.switchIssuer || s.pair.PublicationAttempted() {
			return ReasonStateInvalid
		}
		evidence := UpdatePublicationEvidence{Record: UpdatePublicationTrustState}
		probe := s.settlementProbe
		probe.update, probe.checkHolds = true, s.checkPublicationEffect
		return settleObservedUpdateRecord(s.writer.installationView, observation.trustRecord, probe, &evidence)
	})
}
