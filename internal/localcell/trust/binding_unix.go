//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// The record service/binding.json names the activated generation and its own
// activation revision. Like the entry it is never a selection: the journal alone
// says which generation is activated.

type serviceBindingKind = update.ProjectionObservation

const (
	serviceBindingAbsent  = update.ProjectionMissing
	serviceBindingDamaged = update.ProjectionUnread // a private file of this user that holds no record
	serviceBindingForeign = update.ProjectionUnowned
	serviceBindingRecord  = update.ProjectionPresent
)

// readServiceBinding says what stands at the record's name. It never follows a
// link. A folder that a write would refuse is refused here already, and a file
// that is too long is damaged without being read.
func readServiceBinding(root string) (serviceBindingKind, servicebinding.Record, error) {
	var record servicebinding.Record
	dir := filepath.Join(root, "service")
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return serviceBindingAbsent, record, nil
	}
	if err := privateDirectory(dir, false); err != nil {
		return serviceBindingAbsent, record, err
	}
	info, err := os.Lstat(filepath.Join(dir, servicebinding.FileName))
	if errors.Is(err, os.ErrNotExist) {
		return serviceBindingAbsent, record, nil
	}
	if err != nil {
		return serviceBindingAbsent, record, ReasonStateIO
	}
	if _, err := (&unixPrivateRecordOps{strict: true}).validate(info); err != nil || info.Mode() != 0600 {
		return serviceBindingForeign, record, nil
	}
	if info.Size() > servicebinding.MaxBytes {
		return serviceBindingDamaged, record, nil
	}
	kind := serviceBindingDamaged
	if withPrivateRecordBytes(dir, servicebinding.FileName, func(raw []byte) error {
		if decoded, ok := servicebinding.Decode(raw); ok {
			kind, record = serviceBindingRecord, decoded
		}
		return nil
	}) != nil {
		return serviceBindingAbsent, servicebinding.Record{}, ReasonStateIO
	}
	return kind, record, nil
}

func serviceBindingReferences(root, generation string) error {
	kind, record, err := readServiceBinding(root)
	if err != nil {
		return err
	}
	switch {
	case kind == serviceBindingDamaged:
		return ReasonStateInvalid
	case kind == serviceBindingForeign:
		return ReasonServiceBindingInvalid
	case kind == serviceBindingRecord && record.Generation == generation:
		return ReasonGenerationReferenced
	default:
		return nil
	}
}

// judgeServiceBinding says whether the record is right, and if not, what has to
// be written: nothing when next is nil. The record always gets the activated
// generation's pair, never a step from its old value. ReasonServiceBindingInvalid
// says that the name is not ours to replace; every other error is a failed read.
func judgeServiceBinding(root, active string, revision uint64) (right bool, next *servicebinding.Record, err error) {
	kind, record, err := readServiceBinding(root)
	if err != nil {
		return false, nil, err
	}
	switch {
	case kind == serviceBindingForeign:
		return false, nil, ReasonServiceBindingInvalid
	case kind == serviceBindingRecord && record.Generation == active && record.ActivationRevision == revision:
		return true, nil, nil
	case kind == serviceBindingRecord && record.Revision != ^uint64(0):
		return false, &servicebinding.Record{Generation: active, ActivationRevision: revision, Revision: record.Revision + 1}, nil
	}
	// Absent, damaged, or stale without a revision left to advance to. A new
	// record belongs only beside a service that names the entry.
	enrolled, err := serviceNamesEntry(root)
	if err != nil || !enrolled {
		return false, nil, err
	}
	return false, &servicebinding.Record{Generation: active, ActivationRevision: revision, Revision: 1}, nil
}

// serviceNamesEntry says whether the service descriptor is one of systemd whose
// host is the root's entry, as text. A descriptor that is absent or that cannot
// be decoded names nothing.
func serviceNamesEntry(root string) (bool, error) {
	descriptor, err := readServiceDescriptor(root)
	if errors.Is(err, os.ErrNotExist) || err == ReasonStateInvalid {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return descriptor.Adapter == "systemd-user" && descriptor.Payload.Host == filepath.Join(root, installationEntryName), nil
}

// republishServiceBinding looks at the record once more and writes it when it
// must. The result comes in with what the entry's step said. A cancellation is
// asked for once, after the decision and before the first change.
func republishServiceBinding(ctx context.Context, s *writerSession, active string, revision uint64, result RepublishResult) (RepublishResult, error) {
	right, next, err := judgeServiceBinding(s.root, active, revision)
	if err != nil {
		result.BindingRefused = true
		if err == ReasonServiceBindingInvalid {
			result.Leaf = ServiceBindingLeaf
		}
		return result, err
	}
	result.BindingRight = right
	if next == nil {
		return result, nil
	}
	return publishServiceBinding(ctx, s, *next, result, nil)
}

// publishServiceBinding shares the private replacement used by repair and
// projection. Projection supplies an additional check at each effect.
func publishServiceBinding(ctx context.Context, s *writerSession, next servicebinding.Record, result RepublishResult, before func(string) error) (RepublishResult, error) {
	result.BindingDue = true
	raw, ok := servicebinding.Encode(next) // refuses nothing that a journal's activated row holds
	if ctx.Err() != nil || !ok {
		result.BindingRefused = true
		return result, ReasonStateIO
	}
	var refusal error
	check := func(step string) error {
		if refusal = s.before(ctx, step); refusal == nil && before != nil {
			refusal = before(step)
		}
		if refusal == nil {
			result.BindingMayHaveWritten = true
		}
		return refusal
	}
	err := writeServiceBindingRecord(filepath.Join(s.root, "service"), raw, check, before != nil)
	switch {
	case refusal != nil:
		return result, refusal
	case err != nil && result.BindingMayHaveWritten:
		result.BindingRefused = true
		return result, ReasonServiceBindingWrite
	case err != nil: // the folder is no longer the one that the look accepted
		result.BindingRefused = true
		return result, ReasonStateIO
	}
	if s.observe != nil {
		s.observe("published " + servicebinding.FileName)
	}
	result.BindingWritten = true
	return result, nil
}

func writeServiceBindingRecord(dir string, raw []byte, check func(string) error, guarded bool) error {
	if privateDirectory(dir, false) != nil {
		return ReasonStateIO
	}
	ops, err := newPrivateRecordOps(dir, true)
	if err != nil {
		return err
	}
	defer func() { _ = ops.close() }()
	if err := check("temporary " + servicebinding.FileName); err != nil {
		return err
	}
	if guarded {
		ops = projectedBindingOps{ops, check}
	}
	return writePrivateRecord(ops, servicebinding.FileName, ".handoff-tmp-", raw, func() error {
		return check("rename " + servicebinding.FileName)
	})
}

// The guard runs after rename and before syncing the parent, using the private
// writer's usual order, temporary name and confining operations.
type projectedBindingOps struct {
	privateRecordOps
	check func(string) error
}

func (o projectedBindingOps) complete(f privateRecordHandle, name string) error {
	if err := o.check("sync " + servicebinding.FileName); err != nil {
		return err
	}
	return o.privateRecordOps.complete(f, name)
}
