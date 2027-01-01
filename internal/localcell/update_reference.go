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
	Binding       update.Binding
}

// updateReferenceSource is the selected row that a reference belongs to.
type updateReferenceSource struct {
	generation, receipt string
	binding             *update.Binding
	commitment          string // Selected source row before preparation.
}

func (p updatePlan) updateReferenceSource() updateReferenceSource {
	return updateReferenceSource{generation: p.SourceGeneration, receipt: p.SourceReceipt, binding: p.SourceBinding}
}

func (s updateStore) validUpdateReference(r updateReferenceRecord) bool {
	b := r.Binding
	return r.Scope == s.scope && r.Generation >= 2 && updateTxnIDs(r.Operation, r.Lineage, r.Data, b.Intent, b.HealthLink) &&
		b.Installation == r.Scope.InstallationID && b.Operation == r.Operation && b.Generation == uint64(r.Generation) &&
		b.CandidateData == r.Data && b.ValidHealth()
}

func (s updateStore) updateReferenceBytes(r updateReferenceRecord) ([]byte, error) {
	if !s.validUpdateReference(r) {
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

type updateReferenceObservation struct {
	updateRetainedReference
	binding        update.Binding // A zero binding denotes an absent reference record.
	counterPresent bool
}

func (o updateReferenceObservation) spendMinimum() int {
	if o.counterPresent {
		return o.Counter
	}
	return 0
}

func (log updateLog) virginUpdateJournal() bool {
	// The strict log sets pending for an open operation or manifest cleanup.
	return !log.absent && !log.tornTail && log.pending == nil && len(log.history) == 0
}

// currentUpdateReference joins the record with the counter. prep is nil before
// an operation is prepared. With it the reference is the original one or, after
// the landing of this very operation, its successor.
func (s updateStore) currentUpdateReference(ctx context.Context, source updateReferenceSource, prep *updatePreparation, required bool) (updateReferenceObservation, error) {
	// Status supplies an observed store scope without the pair. A held
	// caller must still have the same scope at both ends of the read.
	if s.cell == nil || s.hold != nil && !s.checkReadUpdateStore(ctx) {
		return updateReferenceObservation{}, errUpdateStoreScope
	}
	raw, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", "high-water.json"))
	if errors.Is(err, os.ErrNotExist) {
		if s.hold == nil || prep != nil || required || source.binding != nil || source.commitment != "" {
			return updateReferenceObservation{}, errUpdateHistoryMissing
		}
		log, err := s.cell.readUpdateLog(ctx)
		if err != nil {
			return updateReferenceObservation{}, err
		}
		if !log.virginUpdateJournal() || !s.canInitializeUpdateJournalNames() {
			return updateReferenceObservation{}, errUpdateHistoryMissing
		}
		view, err := s.readUpdateReapInventory(ctx)
		if err == errUpdateStoreScope || !s.checkReadUpdateStore(ctx) {
			return updateReferenceObservation{}, errUpdateStoreScope
		}
		if err == errUpdatePartialState {
			return updateReferenceObservation{}, err
		}
		// Without a counter, the inventory only admits operation folders named in its log.
		if err != nil || !view.log.virginUpdateJournal() || view.counter != nil || view.tickets != nil {
			return updateReferenceObservation{}, errUpdateHistoryMissing
		}
		lineage, data := update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
		return updateReferenceObservation{updateRetainedReference: updateRetainedReference{s.scope, 1, lineage, data}}, nil
	}
	if err != nil {
		return updateReferenceObservation{}, err
	}
	var counter updateCounter
	if json.Unmarshal(raw, &counter) != nil {
		return updateReferenceObservation{}, errUpdateStoreRecord
	}
	if canonical, _ := json.Marshal(counter); !bytes.Equal(canonical, raw) || counter.Scope != s.scope || counter.Value < 1 {
		return updateReferenceObservation{}, errUpdateStoreRecord
	}
	record, found, err := s.readUpdateReference(ctx)
	if err != nil {
		return updateReferenceObservation{}, err
	}
	if found && record.Generation > counter.Value {
		return updateReferenceObservation{}, errUpdateStoreRecord
	}
	observed := updateRetainedReference{Scope: s.scope, Counter: counter.Value, Lineage: record.Lineage, Data: record.Data}
	bound := source.binding
	landed := found && prep != nil && record.Operation == prep.OperationID && record.Generation == prep.Initial.Counter
	switch {
	case !found && (bound != nil || source.commitment != "" || required):
		// A prior update or a completed landing must have left a record.
		return updateReferenceObservation{}, errUpdateHistoryMissing
	case !found:
		observed.Lineage, observed.Data = update.FirstReference(s.scope.InstallationID, source.generation, source.receipt)
	case landed:
	case prep == nil:
		if update.BindingCommitment(record.Binding) != source.commitment {
			return updateReferenceObservation{}, errUpdateReferenceImage
		}
	case bound == nil || record.Binding != *bound:
		return updateReferenceObservation{}, errUpdateReferenceImage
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
			return updateReferenceObservation{}, errUpdateReferenceImage
		}
	}
	if s.hold != nil && !s.checkReadUpdateStore(ctx) {
		return updateReferenceObservation{}, errUpdateStoreScope
	}
	return updateReferenceObservation{observed, record.Binding, true}, nil
}

type updateLandingBinding struct {
	binding update.Binding
	target  string // Independently admitted target row commitment.
}

func (p updatePreparation) landedUpdateReference(binding update.Binding) updateReferenceRecord {
	return updateReferenceRecord{p.Initial.Scope, p.OperationID, p.Initial.Counter, p.Initial.Lineage, p.Data, binding}
}

func (s updateStore) updateLandingReference(ctx context.Context, ticket update.MoveTicket, source updateReferenceSource, prep updatePreparation, landing updateLandingBinding) (bool, error) {
	if prep.Initial != (updateRetainedReference{s.scope, ticket.Generation, ticket.Lineage, ticket.OldData}) ||
		prep.OperationID != ticket.OperationID || prep.Data != ticket.NewData ||
		!s.validUpdateReference(prep.landedUpdateReference(landing.binding)) {
		return false, errUpdateStoreRecord
	}
	ref, err := s.currentUpdateReference(ctx, source, &prep, false)
	if err != nil {
		return false, err
	}
	advanced := ref.Data == prep.Data
	if update.BindingCommitment(landing.binding) != landing.target || advanced && ref.binding != landing.binding {
		return false, errUpdateReferenceImage
	}
	return advanced, nil
}

func (s updateStore) readUpdateLandingNames(ctx context.Context, ticket update.MoveTicket, original []byte, source updateReferenceSource, prep updatePreparation, landing updateLandingBinding) (state updateLandingNames, err error) {
	err = s.withUpdateLandingNames(ctx, ticket, nil, original, false, updateLandHooks{}, func(l updateLanding, _ []byte, manifest bool) error {
		ref, err := s.updateLandingReference(ctx, ticket, source, prep, landing)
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

func (s updateStore) publishUpdateReference(ctx context.Context, ticket update.MoveTicket, proof *updateLandingProof, original []byte, source updateReferenceSource, prep updatePreparation, landing updateLandingBinding, hooks updateLandHooks) error {
	return s.withUpdateLandingNames(ctx, ticket, proof, original, true, hooks, func(l updateLanding, image []byte, manifest bool) error {
		advanced, err := s.updateLandingReference(ctx, ticket, source, prep, landing)
		if err != nil || !manifest {
			return errUpdateStoreRecord
		}
		next, err := s.updateReferenceBytes(prep.landedUpdateReference(landing.binding))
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
		cleared, err := clearUpdateReferenceTemps(ctx, l, dir, path)
		if err != nil {
			s.hold.failUpdatePublication(err)
			return err
		}
		prior := func() bool {
			advanced, err := s.updateLandingReference(ctx, ticket, source, prep, landing)
			return err == nil && !advanced
		}
		if err := s.publishUpdateLandingRecord(ctx, l, dir, path, updateReferenceName, next, advanced, prior); err != nil {
			if cleared {
				s.hold.failUpdatePublication(err)
			}
			return err
		}
		got, err := s.updateLandingReference(ctx, ticket, source, prep, landing)
		if err != nil || !got {
			err = errUpdateStoreRecord
		} else {
			err = l.check(ctx)
		}
		s.hold.failUpdatePublication(err)
		return err
	})
}

// Validate all pending names before removing any of them.
func clearUpdateReferenceTemps(ctx context.Context, l updateLanding, dir *os.File, path string) (bool, error) {
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false, errUpdateStoreRecord
	}
	var pending []updateReapMember
	for _, name := range names {
		if updateCounterPendingName(name) {
			info, err := updateLockNamedFile(filepath.Join(path, name))
			if err != nil {
				return false, errUpdateStoreRecord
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
			return false, err
		}
	}
	if len(pending) == 0 {
		return false, nil
	}
	return true, l.updateLandEffect(ctx, "pending-sync", errUpdateLandSync, dir.Sync)
}
