//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// updateSourceAdmission is the source evidence retained within the command scope.
type updateSourceAdmission struct {
	reference       updateReferenceObservation
	postgresVersion string
	coreVersion     int
	cold            *updateColdAdmission
}

func (s *updateCommandScope) readUpdateSource(ctx context.Context, source port.Source) (port.Layouts, error) {
	if s.store.heldByStartingHost() {
		return port.Layouts{}, errUpdateStartingHost
	}
	s.mu.Lock()
	s.sourceRead++
	attempt := s.sourceRead
	s.sourceAdmission = nil
	s.mu.Unlock()

	var admission updateSourceAdmission
	var layouts port.Layouts
	stage := updateAdmissionManifest
	err := s.withCommandRead(ctx, func() error {
		store := s.store
		manifest, err := readManifestBy(ctx, store.scope.Root, readUpdateColdRecord)
		if err != nil {
			return err
		}
		postgres := postgresVersionPattern.FindStringSubmatch(manifest.PostgreSQLVersion)
		core := manifest.LastVerifiedSchemaVersion
		if len(postgres) == 0 || core < 1 {
			return &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellNeverStarted}
		}
		if postgres[1] != source.PostgreSQL || uint64(core) != source.Core {
			return &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers}
		}

		stage = updateAdmissionLog
		log, err := store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		if log.absent {
			path := store.cell.path("journal", "updates")
			info, err := os.Lstat(path)
			empty := errors.Is(err, os.ErrNotExist)
			if err == nil && info.IsDir() {
				names, err := os.ReadDir(path)
				empty = err == nil && len(names) == 0
			}
			if source.Commitment == "" && empty && store.canInitializeUpdateJournalNames() {
				return &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellNeverStarted}
			}
			return &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonHistoryMissing, Cause: errUpdateHistoryMissing}
		}

		stage = updateAdmissionReference
		reference, err := store.currentUpdateReference(ctx, updateReferenceSource{
			generation: source.Generation, receipt: source.Receipt, commitment: source.Commitment,
		}, nil, false)
		if err != nil {
			return err
		}
		stage = updateAdmissionNames
		if _, err := store.readUpdateReapInventory(ctx); err != nil {
			return err
		}
		admission = updateSourceAdmission{reference: reference, postgresVersion: manifest.PostgreSQLVersion, coreVersion: core}
		layouts = port.Layouts{Cell: manifest.LayoutVersion, Principals: manifest.PrincipalLayoutVersion}
		return nil
	})
	if err != nil {
		return port.Layouts{}, updateAdmissionRefusal(ctx, err, stage)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Publish only after the exit check and only for the latest source read.
	if s.closed || s.failed || attempt != s.sourceRead {
		return port.Layouts{}, updateAdmissionRefusal(ctx, errUpdateCommandUnavailable, stage)
	}
	s.sourceAdmission = &admission
	return layouts, nil
}

func (s *updateCommandScope) admitUpdateCold(ctx context.Context, adapter *systemdUserAdapter, registration func(context.Context) (string, string, error)) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	s.mu.Lock()
	if s.closed || s.failed || s.reader != nil || s.coldAdmitting || missingUpdateColdHold(ctx) {
		s.mu.Unlock()
		return updateAdmissionRefusal(ctx, errUpdateCommandUnavailable, updateAdmissionCold)
	}
	source := s.sourceAdmission
	if source == nil {
		s.mu.Unlock()
		return updateAdmissionRefusal(ctx, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}, updateAdmissionCold)
	}
	source.cold = nil
	s.coldAdmitting = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.coldAdmitting = false
		s.mu.Unlock()
	}()

	if _, err := s.measureUpdateBudget(ctx, s.store.scope.InstallationID, nil); err != nil {
		return updateAdmissionRefusal(ctx, err, updateAdmissionVolume)
	}
	cold, err := s.admitCommandCold(ctx, true, func(work context.Context, _ updateStoreScope) (updateAdmissionService, error) {
		return s.readUpdateServiceArtifacts(work, adapter, registration)
	})
	if err != nil {
		return updateAdmissionRefusal(ctx, err, updateAdmissionCold)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.failed {
		return updateAdmissionRefusal(ctx, errUpdateCommandUnavailable, updateAdmissionCold)
	}
	if s.sourceAdmission != source || cold.postgresVersion != source.postgresVersion || cold.coreVersion != source.coreVersion {
		return updateAdmissionRefusal(ctx, errUpdateColdChanged, updateAdmissionCold)
	}
	source.cold = &cold
	return nil
}

func (s *updateCommandScope) reapCommandPreparations(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	stage := updateAdmissionCold
	err := s.withCommandRead(ctx, func() error {
		s.mu.Lock()
		admitted := s.sourceAdmission != nil && s.sourceAdmission.cold != nil && !s.coldAdmitting
		s.mu.Unlock()
		if !admitted {
			return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
		}
		stage = updateAdmissionReap
		return s.store.reapUpdatePreparations(ctx)
	})
	if err != nil {
		if stage == updateAdmissionCold && err == s.ctx.Err() {
			return updateAdmissionRefusal(s.ctx, err, stage)
		}
		return updateAdmissionRefusal(ctx, err, stage)
	}
	return nil
}

func (s *updateCommandScope) readUpdateServiceArtifacts(ctx context.Context, adapter *systemdUserAdapter, registration func(context.Context) (string, string, error)) (updateAdmissionService, error) {
	scope := s.store.scope
	d, _, err := readUpdateAdmissionDescriptor(ctx, s.store.hold.directories[0], scope)
	if err != nil || adapter == nil {
		return updateAdmissionService{}, err
	}
	unit, link := adapter.SystemdUnitPaths(ServiceIdentity{InstallationID: scope.InstallationID})
	if !filepath.IsAbs(unit) || !filepath.IsAbs(link) {
		return updateAdmissionService{}, nil
	}
	artifacts := updateAdmissionService{inspect: adapter.Inspect}
	if registration != nil {
		registeredUnit, registeredLink, err := registration(ctx)
		switch {
		case err == nil && registeredUnit == "" && registeredLink == "":
			artifacts.registration = updateAdmissionAbsent
		case err == nil && registeredUnit == unit && registeredLink == link:
			artifacts.registration = updateAdmissionOwned
		}
	}
	switch _, err := adapter.lstat(unit); {
	case errors.Is(err, os.ErrNotExist):
		artifacts.unit = updateAdmissionAbsent
	default:
		if want, err := RenderSystemdUserUnit(d); err == nil {
			if owned, err := adapter.ownedUnit(ctx, d, want); err == nil && owned {
				artifacts.unit = updateAdmissionOwned
			}
		}
	}
	switch _, err := adapter.lstat(link); {
	case errors.Is(err, os.ErrNotExist):
		artifacts.link = updateAdmissionAbsent
	default:
		if err := adapter.checkEnablement(d, true); err == nil {
			artifacts.link = updateAdmissionOwned
		}
	}
	return artifacts, nil
}

type updateAdmissionStage uint8

const (
	updateAdmissionManifest updateAdmissionStage = iota
	updateAdmissionLog
	updateAdmissionReference
	updateAdmissionNames
	updateAdmissionVolume
	updateAdmissionCold
	updateAdmissionRoom
	updateAdmissionReap
)

func updateAdmissionLockLost(err error) bool {
	return errors.Is(err, errUpdateStoreScope) || errors.Is(err, errUpdateColdHold) || errors.Is(err, errUpdateCommandUnavailable)
}

func updateAdmissionRefusal(ctx context.Context, err error, stage updateAdmissionStage) *update.Refusal {
	refusal := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable, Cause: err}
	if updateAdmissionLockLost(err) {
		refusal.Reason = update.ReasonLockLost
		return refusal
	}
	if stage == updateAdmissionReap {
		refusal.Reason = update.ReasonStateUnclear
		return refusal
	}
	if ctx.Err() != nil {
		refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonStopped
		return refusal
	}
	var classified *update.Refusal
	if errors.As(err, &classified) {
		return classified
	}
	switch stage {
	case updateAdmissionReference:
		if errors.Is(err, errUpdateHistoryMissing) || errors.Is(err, errUpdateReferenceImage) {
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonHistoryMissing
		}
	case updateAdmissionNames:
		if !errors.Is(err, errUpdatePartialState) {
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonLeftoverUnexplained
		}
	case updateAdmissionVolume:
		switch {
		case errors.Is(err, errUpdateReserveUnsupported):
			refusal.Token, refusal.Reason = update.ResultRefused, "file_system_not_supported"
		case errors.Is(err, errUpdateCapacityChanged):
			refusal.Reason = update.ReasonStateUnclear
		default:
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonCellDiffers
		}
	case updateAdmissionRoom:
		refusal.Reason = update.ReasonStateUnclear
		if errors.Is(err, errUpdateReserveUnsupported) {
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonFileSystemNotSupported
		}
	case updateAdmissionCold:
		switch {
		case errors.Is(err, errUpdateProcessAlive), errors.Is(err, errUpdateProcessPending), errors.Is(err, errUpdateBarrierFound):
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonBusy
		case errors.Is(err, errUpdateHostUnproven), errors.Is(err, errUpdateProcessUnproven), errors.Is(err, errUpdateBarrierUnknown),
			errors.Is(err, errUpdateBarrierReboot), errors.Is(err, errUpdateAdmissionManager):
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonProcessesNotVisible
		case errors.Is(err, errUpdateColdChanged), errors.Is(err, errUpdateColdMaintenance):
			refusal.Reason = update.ReasonStateUnclear
		default:
			refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonCellDiffers
		}
	}
	return refusal
}
