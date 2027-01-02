package trust

import (
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// UpdateSelectionInput contains the checked source and complete prior handoff.
// TargetAnchor is present only after the session has accepted a target set.
// The selected receipt and entry identity are in Journal and Rows, respectively.
type UpdateSelectionInput struct {
	Generation        Generation
	PostgreSQLVersion string
	CoreSchemaTarget  uint64
	Host              HandoffHostMember
	ExpectedEntryText string
	Journal           HandoffJournal
	Canonical         string
	Rows              map[string]update.HandoffRow
	TargetAnchor      *HandoffAnchor
}

func (s *updateSession) readUpdateSelection(expected UpdateObservation) (UpdateSelectionInput, error) {
	var selection UpdateSelectionInput
	err := s.use(func() error {
		if err := s.checkPublicationEffect(); err != nil {
			return err
		}
		before, observationErr := s.issueSwitchObservation()
		var readErr error
		if observationErr == nil {
			if !sameUpdateSelectionObservation(expected, before) {
				readErr = ReasonStateInvalid
			} else {
				selection, readErr = s.collectUpdateSelection(before)
				var after UpdateObservation
				after, observationErr = s.issueSwitchObservation()
				if observationErr == nil && !sameUpdateSelectionObservation(before, after) {
					readErr = ReasonStateInvalid
				}
			}
		}
		holdErr := s.checkPublicationEffect()
		// An observation checks the holds itself. Keep its failure across the
		// final check, following the session's ordinary observation behavior.
		if observationErr != nil {
			s.failed = observationErr
			return observationErr
		}
		if holdErr != nil {
			return holdErr
		}
		return readErr
	})
	if err != nil {
		return UpdateSelectionInput{}, err
	}
	return selection, nil
}

func sameUpdateSelectionObservation(expected, actual UpdateObservation) bool {
	return expected.switchSeal != nil && *expected.switchSeal == *actual.switchSeal && reflect.DeepEqual(expected, actual)
}

func (s *updateSession) collectUpdateSelection(before UpdateObservation) (UpdateSelectionInput, error) {
	var zero UpdateSelectionInput
	name, selected, err := settledHostActivation(before.Journal)
	if err != nil {
		return zero, err
	}
	g, err := LoadGeneration(before.Root, name)
	if err != nil {
		return zero, reasonOf(err)
	}
	v := NewVerifier(Options{
		Roots: g.Roots, State: &MemoryState{state: before.Trust},
		ExpectedTag: g.Tag, OS: g.OS, Arch: g.Arch,
	})
	if out := v.AcceptForOfflineStart(g.Document, g.Envelope); !out.Accepted {
		return zero, out.Reason
	}
	if err := RecheckGeneration(before.Root, g); err != nil {
		return zero, reasonOf(err)
	}
	if selected.StagingAnchor.Document != g.ManifestDigest || !HandoffAnchorAdmitted(selected.StagingAnchor, g.Trust) {
		return zero, ReasonInstallationRegressed
	}
	host, err := HandoffSignedHost(g)
	if err != nil {
		return zero, err
	}
	if !HandoffReceiptMatches(before.Root, selected.Receipt, host) {
		return zero, ReasonPayloadIdentity
	}

	canonical, err := HandoffCanonical(before.Journal)
	if err != nil {
		return zero, err
	}
	selection := UpdateSelectionInput{
		Generation: g, Host: host, ExpectedEntryText: installationEntryText(name, g.Host),
		Journal: before.Journal, Canonical: canonical, Rows: make(map[string]update.HandoffRow, len(before.Journal.Generations)),
	}
	// The parsed signed platform has exactly one PostgreSQL component.
	for _, component := range g.Components {
		if component.Component.Role == "postgresql" {
			selection.PostgreSQLVersion = component.Component.Version
			selection.CoreSchemaTarget = component.Component.Schema.Target
			break
		}
	}
	for generation, record := range before.Journal.Generations {
		row := update.HandoffRow{Generation: generation, State: record.State, Receipt: HandoffReceiptIdentity(record.Receipt)}
		if record.UpdateBinding != nil {
			row.Binding = *record.UpdateBinding
		}
		if generation == name {
			row.Entry = update.EntryIdentity(name, record.StagingAnchor.Document, host.Path, host.Role, host.Size, host.Digest)
		}
		selection.Rows[generation] = row
	}
	if s.input.set.Document != nil {
		anchor, err := prospectiveHandoffAnchor(s.input.set.Document, s.input.state)
		if err != nil {
			return zero, err
		}
		selection.TargetAnchor = &anchor
	}
	return selection, nil
}
