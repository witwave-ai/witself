package localcell

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

// ServiceBindingPair identifies one activated row of the handoff journal.
type ServiceBindingPair struct {
	Generation         string
	ActivationRevision uint64
}

// ServiceBindingMatches reports whether the binding names the activated row or
// its recorded predecessor. The caller supplies the selection from the journal.
func ServiceBindingMatches(bound, active, predecessor ServiceBindingPair) bool {
	if active.ActivationRevision == 0 || !servicebinding.ValidGeneration(active.Generation) {
		return false
	}
	return bound == active || (bound == predecessor && predecessor.ActivationRevision != 0 &&
		servicebinding.ValidGeneration(predecessor.Generation))
}

// AdmitServicePreparation reads the maintenance fence and the operation journal
// while the caller holds the lifetime lock. PrepareService checks them again
// under the owner lock before publishing the descriptor.
func (c *Cell) AdmitServicePreparation(ctx context.Context) error {
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		return errors.New("service_local_runtime_required")
	}
	if err := c.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	if err := c.updateLineAllows(ctx); err != nil {
		return err
	}
	return nil
}

func (c *Cell) readServiceBinding(ctx context.Context, opener func(context.Context, string) (*os.File, error)) (ServiceBindingPair, error) {
	path := c.path("service", servicebinding.FileName)
	failed := serviceFailureAt(errors.New("localcell: service binding could not be read"), "binding_read")
	file, err := openRegularBy(ctx, opener, func(info os.FileInfo) bool {
		return privatePassword(path, info)
	}, path, failed, ErrServiceOwnershipConflict, failed)
	if err == os.ErrNotExist || err == ErrServiceOwnershipConflict {
		return ServiceBindingPair{}, ErrServiceOwnershipConflict
	}
	if err != nil {
		return ServiceBindingPair{}, serviceContextReadFailure(ctx, err, failed)
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, servicebinding.MaxBytes+1))
	if err != nil {
		return ServiceBindingPair{}, failed
	}
	record, ok := servicebinding.Decode(raw)
	if !ok {
		return ServiceBindingPair{}, ErrServiceOwnershipConflict
	}
	return ServiceBindingPair{Generation: record.Generation, ActivationRevision: record.ActivationRevision}, nil
}
