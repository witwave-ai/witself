//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// updateSourceAdmission is the source evidence retained within the command scope.
type updateSourceAdmission struct {
	reference       updateReferenceObservation
	postgresVersion string
	coreVersion     int
}

func (s *updateCommandScope) readUpdateSource(ctx context.Context, source port.Source) (port.Layouts, error) {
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

type updateAdmissionStage uint8

const (
	updateAdmissionManifest updateAdmissionStage = iota
	updateAdmissionLog
	updateAdmissionReference
	updateAdmissionNames
)

func updateAdmissionRefusal(ctx context.Context, err error, stage updateAdmissionStage) *update.Refusal {
	refusal := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable, Cause: err}
	if errors.Is(err, errUpdateStoreScope) || errors.Is(err, errUpdateColdHold) || errors.Is(err, errUpdateCommandUnavailable) {
		refusal.Reason = update.ReasonLockLost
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
	}
	return refusal
}
