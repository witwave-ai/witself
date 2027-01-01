//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// updateReferenceName is absent until the first landing.
const updateReferenceName = "current.json"

const errUpdateReferenceImage fixedCause = "update_reference_image"

// updateReferenceRecord names the database at pg/ and the update that put it
// there. The counter has its own record and is not repeated here.
type updateReferenceRecord struct {
	Scope         updateStoreScope
	Operation     string
	Generation    int
	Lineage, Data string
}

// updateReferenceSource is the selected row that a reference belongs to.
type updateReferenceSource struct {
	generation, receipt string
	binding             *update.Binding
}

func (p updatePlan) updateReferenceSource() updateReferenceSource {
	return updateReferenceSource{p.SourceGeneration, p.SourceReceipt, p.SourceBinding}
}

func (s updateStore) updateReferenceBytes(r updateReferenceRecord) ([]byte, error) {
	if r.Scope != s.scope || r.Generation < 2 || !updateTxnIDs(r.Operation, r.Lineage, r.Data) {
		return nil, errUpdateStoreRecord
	}
	return json.Marshal(r)
}

// readUpdateReference reports absence as its own answer. Only the caller can
// say whether an absent record is a first update or a lost history.
func (s updateStore) readUpdateReference(ctx context.Context) (r updateReferenceRecord, found bool, err error) {
	raw, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", updateReferenceName))
	if errors.Is(err, os.ErrNotExist) {
		return r, false, nil
	}
	if err != nil || json.Unmarshal(raw, &r) != nil {
		return updateReferenceRecord{}, false, errUpdateStoreRecord
	}
	canonical, err := s.updateReferenceBytes(r)
	if err != nil || !bytes.Equal(canonical, raw) {
		return updateReferenceRecord{}, false, errUpdateStoreRecord
	}
	return r, true, nil
}

// currentUpdateReference joins the record with the counter. prep is nil before
// an operation is prepared. With it the reference is the original one or, after
// the landing of this very operation, its successor.
func (s updateStore) currentUpdateReference(ctx context.Context, source updateReferenceSource, prep *updatePreparation, required bool) (updateRetainedReference, error) {
	// Status supplies an observed store scope without the pair. A held
	// caller must still have the same scope at both ends of the read.
	if s.cell == nil || s.hold != nil && !s.checkReadUpdateStore(ctx) {
		return updateRetainedReference{}, errUpdateStoreScope
	}
	var counter updateCounter
	raw, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", "high-water.json"))
	if errors.Is(err, os.ErrNotExist) {
		return updateRetainedReference{}, errUpdateHistoryMissing
	}
	if err != nil || json.Unmarshal(raw, &counter) != nil {
		return updateRetainedReference{}, errUpdateStoreRecord
	}
	if canonical, _ := json.Marshal(counter); !bytes.Equal(canonical, raw) || counter.Scope != s.scope || counter.Value < 1 {
		return updateRetainedReference{}, errUpdateStoreRecord
	}
	record, found, err := s.readUpdateReference(ctx)
	if err != nil || found && record.Generation > counter.Value {
		return updateRetainedReference{}, errUpdateStoreRecord
	}
	observed := updateRetainedReference{Scope: s.scope, Counter: counter.Value, Lineage: record.Lineage, Data: record.Data}
	bound := source.binding
	landed := found && prep != nil && record.Operation == prep.OperationID && record.Generation == prep.Initial.Counter
	switch {
	case !found && (bound != nil || required):
		// A prior update or a completed landing must have left a record.
		return updateRetainedReference{}, errUpdateHistoryMissing
	case !found:
		observed.Lineage, observed.Data = update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
	case landed:
	case bound == nil || bound.Installation != s.scope.InstallationID || bound.Operation != record.Operation ||
		bound.Generation != uint64(record.Generation) || bound.CandidateData != record.Data:
		return updateRetainedReference{}, errUpdateReferenceImage
	}
	if prep != nil {
		var lineage, data string
		if bound == nil {
			lineage, data = update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
		} else {
			lineage, data = prep.Initial.Lineage, bound.CandidateData
		}
		if successor, valid := prep.updateReferenceImage(observed); !valid || successor != landed ||
			prep.Initial.Lineage != lineage || prep.Initial.Data != data {
			return updateRetainedReference{}, errUpdateReferenceImage
		}
	}
	if s.hold != nil && !s.checkReadUpdateStore(ctx) {
		return updateRetainedReference{}, errUpdateStoreScope
	}
	return observed, nil
}

func (s updateStore) updateLandingReference(ctx context.Context, ticket update.MoveTicket, source updateReferenceSource, prep updatePreparation) (bool, error) {
	if prep.Initial != (updateRetainedReference{s.scope, ticket.Generation, ticket.Lineage, ticket.OldData}) ||
		prep.OperationID != ticket.OperationID || prep.Data != ticket.NewData {
		return false, errUpdateStoreRecord
	}
	ref, err := s.currentUpdateReference(ctx, source, &prep, false)
	return ref.Data == prep.Data, err
}

func (s updateStore) readUpdateLandingNames(ctx context.Context, ticket update.MoveTicket, original []byte, source updateReferenceSource, prep updatePreparation) (state updateLandingNames, err error) {
	err = s.withUpdateLandingNames(ctx, ticket, nil, original, false, updateLandHooks{}, func(l updateLanding, _ []byte, manifest bool) error {
		ref, err := s.updateLandingReference(ctx, ticket, source, prep)
		if err != nil || ref && !manifest || !l.recheckUpdateLandParents() {
			return errUpdateStoreRecord
		}
		state = updateNamesNeither
		if manifest {
			state = updateNamesManifest
		}
		if ref {
			state = updateNamesComplete
		}
		return l.check(ctx)
	})
	if err != nil {
		state = updateNamesUnknown
	}
	return state, err
}

func (s updateStore) publishUpdateReference(ctx context.Context, ticket update.MoveTicket, proof *updateLandingProof, original []byte, source updateReferenceSource, prep updatePreparation, hooks updateLandHooks) error {
	return s.withUpdateLandingNames(ctx, ticket, proof, original, true, hooks, func(l updateLanding, image []byte, manifest bool) error {
		advanced, err := s.updateLandingReference(ctx, ticket, source, prep)
		if err != nil || !manifest {
			return errUpdateStoreRecord
		}
		next, err := s.updateReferenceBytes(updateReferenceRecord{s.scope, ticket.OperationID, ticket.Generation, prep.Initial.Lineage, prep.Data})
		if err != nil {
			return err
		}
		path := s.cell.path("journal", "updates")
		dir, err := openUpdateLandDir(l.parents[landRoot], "journal/updates")
		if err != nil {
			return errUpdateLandDirectory
		}
		defer func() { _ = dir.Close() }()
		info, _ := dir.Stat()
		check := l.check
		l.check = func(ctx context.Context) error {
			got, err := readUpdateStoreBytes(ctx, s.cell.path("manifest.json"))
			if err != nil || !bytes.Equal(got, image) || info == nil || !sameUpdateReapDir(path, info) {
				return errUpdateLandIdentity
			}
			return check(ctx)
		}
		if err := clearUpdateReferenceTemps(ctx, l, dir, path); err != nil {
			s.hold.failUpdatePublication(err)
			return err
		}
		prior := func() bool {
			advanced, err := s.updateLandingReference(ctx, ticket, source, prep)
			return err == nil && !advanced
		}
		if err := s.publishUpdateLandingRecord(ctx, l, dir, path, updateReferenceName, next, advanced, prior); err != nil {
			return err
		}
		got, err := s.updateLandingReference(ctx, ticket, source, prep)
		if err != nil || !got {
			return errUpdateStoreRecord
		}
		return l.check(ctx)
	})
}

// Validate all pending names before removing any of them.
func clearUpdateReferenceTemps(ctx context.Context, l updateLanding, dir *os.File, path string) error {
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return errUpdateStoreRecord
	}
	var pending []updateReapMember
	for _, name := range names {
		if updateCounterPendingName(name) {
			info, err := updateLockNamedFile(filepath.Join(path, name))
			if err != nil {
				return errUpdateStoreRecord
			}
			pending = append(pending, updateReapMember{name: name, file: info})
		}
	}
	for _, entry := range pending {
		if err := l.updateLandEffect(ctx, "pending-remove", errUpdateStoreRecord, func() error {
			info, err := updateLockNamedFile(filepath.Join(path, entry.name))
			if err != nil || !sameUpdateLogFile(entry.file, info) {
				return errUpdateStoreRecord
			}
			return unix.Unlinkat(int(dir.Fd()), entry.name, 0)
		}); err != nil {
			return err
		}
	}
	if len(pending) == 0 {
		return nil
	}
	return l.updateLandEffect(ctx, "pending-sync", errUpdateLandSync, dir.Sync)
}
