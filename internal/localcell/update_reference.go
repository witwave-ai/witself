//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// updateReferenceName is absent until the first landing.
const updateReferenceName = "current.json"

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
func (s updateStore) currentUpdateReference(ctx context.Context, source updateReferenceSource, prep *updatePreparation) (updateRetainedReference, error) {
	if !s.checkUpdateStore(ctx) {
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
	case !found && bound != nil:
		// An update selected the source, so its landing must have left a record.
		return updateRetainedReference{}, errUpdateHistoryMissing
	case !found:
		observed.Lineage, observed.Data = update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
	case landed:
	case bound == nil || bound.Installation != s.scope.InstallationID || bound.Operation != record.Operation ||
		bound.Generation != uint64(record.Generation) || bound.CandidateData != record.Data:
		return updateRetainedReference{}, errUpdateStoreRecord
	}
	if prep != nil {
		if successor, valid := prep.updateReferenceImage(observed); !valid || successor != landed {
			return updateRetainedReference{}, errUpdateStoreRecord
		}
	}
	if !s.checkUpdateStore(ctx) {
		return updateRetainedReference{}, errUpdateStoreScope
	}
	return observed, nil
}
