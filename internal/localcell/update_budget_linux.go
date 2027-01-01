package localcell

import (
	"context"
	"os"
)

type updateBudgetMeasurement struct {
	volume          updateCapacityVolume
	copy            updateCapacityUsage
	walSegmentBytes uint64
}

func measureUpdateBudgetVolume(ctx context.Context, root *os.File) (updateCapacityVolume, error) {
	volume, err := observeUpdateCapacityVolume(root)
	if err != nil {
		return updateCapacityVolume{}, err
	}
	if unit, err := updateReserveVolume(root); err != nil || unit != volume.blockSize {
		return updateCapacityVolume{}, errUpdateReserveUnsupported
	}
	if _, err := measureUpdateCapacityTree(ctx, root, ".", volume.blockSize, updateCapacityInstallation); err != nil {
		return updateCapacityVolume{}, err
	}
	return volume, nil
}

// A nil admission requests just the volume gate, before cold admission syncs.
func (s *updateCommandScope) measureUpdateBudget(ctx context.Context, installation string, admission *updateColdAdmission) (updateBudgetMeasurement, error) {
	var result updateBudgetMeasurement
	err := s.withCommandRead(ctx, func() error {
		hold := s.store.hold
		hold.mu.Lock()
		root := hold.directories[0]
		hold.mu.Unlock()
		if root == nil || root.Name() != s.store.scope.Root || installation != s.store.scope.InstallationID {
			return errUpdateStoreScope
		}
		volume, err := measureUpdateBudgetVolume(ctx, root)
		if err != nil {
			return err
		}
		result.volume = volume
		if admission == nil {
			return nil
		}
		w := admission.witness
		source := s.store.cold
		if admission.source != source || w.plan == nil ||
			w.initial.source.cell != source.cell || w.initial.source.hold != hold ||
			w.initial.source.installationID != installation || w.barrier.InstallationID != installation ||
			!w.barrier.validUpdateBarrier() || w.barrier.SourceDigest != w.initial.pg.updateColdDurableDigest() {
			return errUpdateColdChanged
		}
		if result.copy, err = measureUpdateCopy(ctx, root, w, volume.blockSize); err != nil {
			return err
		}
		pg, err := w.measureUpdatePGSource(ctx)
		if err != nil {
			return err
		}
		if pg.system != admission.sourceSystem || pg.settings != admission.settings || pg.walSegmentBytes != admission.walSegmentBytes {
			return errUpdateColdChanged
		}
		result.walSegmentBytes = pg.walSegmentBytes
		return nil
	})
	if err != nil {
		return updateBudgetMeasurement{}, err
	}
	return result, nil
}
