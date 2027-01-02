package trust

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// ObserveNames reads the entry and binding independently under the starting
// host's holds. The target's signed member explains an entry whose files left.
func (o UpdateObservation) ObserveNames(source, target string, member update.HostMember) (update.NextVersion, update.NextVersion, error) {
	if o.observeNames == nil {
		return "", "", ReasonInstallationInvalid
	}
	return o.observeNames(source, target, member)
}

func (s *updateSession) observeNames(expected UpdateObservation, source, target string, member update.HostMember) (entry, binding update.NextVersion, err error) {
	err = s.use(func() error {
		entry, binding, s.failed = readUpdateNames(s.ctx, s.writer.installationView, expected, source, target, member, s.check)
		return s.failed
	})
	return entry, binding, err
}

func readUpdateNames(ctx context.Context, view *installationView, expected UpdateObservation, source, target string, member update.HostMember, check func(context.Context) error) (entry, binding update.NextVersion, result error) {
	if err := check(ctx); err != nil {
		return "", "", err
	}
	defer func() {
		if err := check(context.WithoutCancel(ctx)); err != nil {
			entry, binding, result = "", "", err
		}
	}()
	if err := expected.checkUpdateHandoff(view.root); err != nil {
		return "", "", err
	}
	journal, err := decodeInstalledHandoff([]byte(expected.handoffRecord.bytes))
	if err != nil {
		return "", "", err
	}
	for _, row := range journal.Generations {
		if row.State == "activating" {
			return "", "", nil
		}
	}
	side := update.ProjectionSource
	if journal.Generations[target].State == "activated" {
		side = update.ProjectionTarget
	}
	pair, err := projectionPair(journal, source, target, side)
	if err != nil {
		return "", "", err
	}
	// The source's predecessor lies outside the operation pair.
	pair.Source.Predecessor = update.ProjectionRelease{}
	found, entryErr := readInstallationEntry(view.dir, installationEntryName)
	var entryClass update.ProjectionClass
	if entryErr == nil {
		_, entryClass, entryErr = projectionEntryState(view.root, journal, pair, side, found, member)
	}
	_, bindingClass, bindingErr := projectionBindingState(view.root, pair, side)
	if err := check(ctx); err != nil {
		return "", "", err
	}
	if err := expected.checkUpdateHandoff(view.root); err != nil {
		return "", "", err
	}
	return updateNameVersion(entryClass, side, entryErr), updateNameVersion(bindingClass, side, bindingErr), errors.Join(entryErr, bindingErr)
}

func updateNameVersion(class update.ProjectionClass, side update.ProjectionSide, err error) update.NextVersion {
	if err != nil {
		return ""
	}
	switch class {
	case update.ProjectionRight, update.ProjectionExplained:
		if (class == update.ProjectionRight) == (side == update.ProjectionSource) {
			return update.NextOriginal
		}
		return update.NextResult
	case update.ProjectionAbsentApplicable:
		return update.NextMissingVersion
	case update.ProjectionAbsentNotApplicable:
		return update.NextNotApplicable
	default:
		return update.NextOtherVersion
	}
}
