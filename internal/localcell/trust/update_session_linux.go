package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// UpdateOperationPair is the caller's acquired owner and operation lock pair.
// Publication authorship belongs to that acquisition.
type UpdateOperationPair interface {
	RevalidatePair(context.Context, string) error
	MarkPublicationAttempted()
	PublicationAttempted() bool
	MarkPublicationUnproved()
	PublicationUnproved() bool
	// PublicationWithdrawn reports that the pair may publish no further handoff.
	PublicationWithdrawn() bool
}

// UpdateHostSession proves the session still holds the host fence for a root.
type UpdateHostSession interface {
	RevalidateHostSession(context.Context, string) error
}

// UpdateSession carries the capabilities of one command callback.
type UpdateSession struct {
	HostSession UpdateHostSession
	Observe     func() (UpdateObservation, error)
	// Names read the entry and the binding against the target's signed member.
	ObserveNames func(expected UpdateObservation, source, target string, member update.HostMember) (update.NextVersion, update.NextVersion, error)
	// LookIdleNames returns false with no error when the names can be restored.
	LookIdleNames func(expected HandoffJournal) (exact bool, err error)
	// RestoreIdleNames settles exact names, restores eligible names, and rereads both.
	RestoreIdleNames func(expected HandoffJournal) error
	SettleHandoff    func(UpdateObservation) UpdateHandoffSettlement
	SettleTrust      func(UpdateObservation) error
	Revalidate       func(expected HandoffJournal) error
	// Projection requires a signed member when it relies on the target entry.
	ProjectEntry       func(expected HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error
	ProjectBinding     func(expected HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error
	ObserveStages      func(operations []string, members map[string]update.StageMember) (map[string]update.StageObservation, error)
	Sweep              func(object string, read func() (update.StageMember, error), abort bool) (update.StageForm, update.StageStep, update.StageObservation, error)
	GenerationCapacity func(next Generation, budget uint64) (PayloadCapacity, error)
	// ReadUpdateInput accepts a set in memory under the command's existing holds.
	// Its archive paths are relative and keyed by their signed filenames.
	ReadUpdateInput func(directory string, roots []PublicKey, clock Clock, expectedTag, targetOS, arch string) (SetBundle, error)
	// ReadUpdateSelection verifies the selected release against a session observation.
	ReadUpdateSelection func(UpdateObservation) (UpdateSelectionInput, error)
	// MeasureUpdateStage predicts the retained inventory and additional staging space.
	MeasureUpdateStage func(work context.Context, expected UpdateObservation, r UpdateStageMeasurementRequest) (UpdateStageMeasurement, error)
	// StageUpdate returns a verified sealed tree and remembers a newly introduced
	// tree for PublishStage. An already-staged tree needs no publication.
	StageUpdate func(UpdateStageRequest) (Generation, error)
	// PublishStage records the session's new tree as staged and rechecks it.
	PublishStage func(expected UpdateObservation, anchor HandoffAnchor, read func() (map[string]update.StageMember, error)) (UpdateSwitchResult, error)

	PublishActivationIntent func(UpdateObservation, HandoffPredecessor, string, string, update.SwitchProof) UpdateSwitchResult
	PublishActivationCommit func(UpdateObservation, HandoffPredecessor, string, string, update.SwitchProof) UpdateSwitchResult
	// FaultBound faults a settled update intent with consent for the exact operation.
	FaultBound func(expected UpdateObservation, source HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent) (UpdateSwitchResult, error)
}

// WithUpdateSession admits one callback under the caller's existing marker
// and operation holds. The caller retains the outer holds through return.
// The callback also receives an isolated verifier state. Its transactions may
// not call back into the session.
func WithUpdateSession(ctx context.Context, installation *InstallationHold, pair UpdateOperationPair, expectedID string, work func(UpdateSession, TrustState) error) (result error) {
	if installation == nil || missingUpdateOperationPair(pair) || expectedID == "" || work == nil {
		return ReasonInstallationInvalid
	}
	checkOuter := func(ctx context.Context) error {
		if err := installation.RevalidateInstallation(ctx, installation.view.root); err != nil {
			return err
		}
		if installation.ID() != expectedID {
			return ReasonInstallationInvalid
		}
		return revalidateUpdateOperationPair(ctx, pair, installation.view.root)
	}
	if err := checkOuter(ctx); err != nil {
		return err
	}
	view, err := openInstallationView(installation.view.root, os.Lstat)
	if err != nil {
		return err
	}
	writer, err := openWriterSessionView(ctx, view, acquireSessionFences)
	if err != nil {
		return err
	}
	s := &updateSession{
		ctx: ctx, writer: writer, pair: pair, checkOuter: checkOuter,
		handoffPublicationRefused: pair.PublicationAttempted(),
	}
	defer func() {
		if err := s.finish(); result == nil {
			result = err
		}
	}()
	initial, err := s.observe()
	if err != nil {
		return err
	}
	s.verification.state = cloneState(initial.Trust)
	return work(UpdateSession{
		HostSession: s,
		Observe:     s.observe, ObserveNames: s.observeNames, Revalidate: s.revalidate,
		LookIdleNames: s.lookIdleNames, RestoreIdleNames: s.restoreIdleNames,
		SettleHandoff: s.settleHandoff, SettleTrust: s.settleTrust,
		ProjectEntry: s.projectEntry, ProjectBinding: s.projectBinding,
		PublishActivationIntent: s.publishActivationIntent, PublishActivationCommit: s.publishActivationCommit,
		FaultBound:    s.faultBound,
		ObserveStages: s.observeStages, Sweep: s.sweepStage, GenerationCapacity: s.generationCapacity,
		ReadUpdateInput: s.readUpdateInput, ReadUpdateSelection: s.readUpdateSelection, MeasureUpdateStage: s.measureUpdateStage,
		StageUpdate: s.stageUpdate, PublishStage: s.publishStage,
	}, s)
}

func missingUpdateOperationPair(pair UpdateOperationPair) bool {
	value := reflect.ValueOf(pair)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return !value.IsValid()
}

func revalidateUpdateOperationPair(ctx context.Context, pair UpdateOperationPair, root string) error {
	err := pair.RevalidatePair(ctx, root)
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return ReasonInstallationInvalid
	}
	return err
}

type updateSession struct {
	mu               sync.Mutex
	ctx              context.Context
	closed           atomic.Bool
	writer           *writerSession
	pair             UpdateOperationPair
	checkOuter       func(context.Context) error
	failed           error
	verification     MemoryState
	input            updateInputReceipt
	inputProbe       func(string)
	stageStarted     bool
	stagePublication *updateStagePublication
	stageProbe       func(string) error
	projectionProbe  func(string) error
	switchProbe      managedPublicationProbe
	switchBlocked    atomic.Bool
	switchIssuer     byte
	switchTried      [2]bool
	intentAfter      *updateObservationSeal

	settledHandoff            *updateObservedRecord
	handoffPublicationRefused bool
	settlementProbe           updateSettlementProbe
}

var updatePublicationAttempt atomic.Uint64

func (s *updateSession) checkOrdinaryStaged(expected UpdateObservation, g Generation) (Generation, error) {
	observed, err := s.issueSwitchObservation()
	if err != nil {
		return Generation{}, err
	}
	row := observed.Journal.Generations[g.Name]
	anchor := row.StagingAnchor
	if !reflect.DeepEqual(expected, observed) || !stagedUpdateRow(row, anchor, g) {
		return Generation{}, ReasonHandoffTransition
	}
	loaded, err := LoadGeneration(observed.Root, g.Name)
	if err != nil {
		return Generation{}, activationFailure(err)
	}
	if !sameStagedUpdateGeneration(loaded, g, anchor) {
		return Generation{}, ReasonPayloadIdentity
	}
	return loaded, activationFailure(RecheckGeneration(observed.Root, loaded))
}

func stagedUpdateRow(row HandoffRecord, anchor HandoffAnchor, g Generation) bool {
	return row == (HandoffRecord{State: "staged", StagingAnchor: anchor}) &&
		anchor.Document == g.ManifestDigest && HandoffAnchorAdmitted(anchor, g.Trust)
}

func sameStagedUpdateGeneration(loaded, g Generation, anchor HandoffAnchor) bool {
	return loaded.ManifestDigest == g.ManifestDigest && loaded.InventoryDigest == g.InventoryDigest &&
		loaded.InventoryBytes == g.InventoryBytes && loaded.OS == g.OS && loaded.Arch == g.Arch &&
		HandoffAnchorAdmitted(anchor, loaded.Trust)
}

func (s *updateSession) publishUpdateRecord(record UpdatePublicationRecord, previous, next []byte, probe managedPublicationProbe) UpdatePublicationEvidence {
	return s.publishUpdateRecordWith(s.use, record, previous, next, probe)
}

func (s *updateSession) publishUpdateRecordWith(use func(func() error) error, record UpdatePublicationRecord, previous, next []byte, probe managedPublicationProbe) UpdatePublicationEvidence {
	probe.checkHolds = s.checkPublicationEffect
	return s.withUpdatePublication(use, record, previous, next, true, func(target *managedRecordTarget, change managedPublicationChange, evidence *UpdatePublicationEvidence) error {
		_, stages, err := target.publish(change, probe, true)
		evidence.Stages = stages
		return err
	})
}

func (s *updateSession) settleUpdateRecord(record UpdatePublicationRecord, previous, next []byte, probe managedPublicationProbe) UpdatePublicationEvidence {
	probe.update = true
	probe.checkHolds = s.checkPublicationEffect
	return s.withUpdatePublication(s.use, record, previous, next, false, settleManagedUpdateRecord(nil, updateSettlementProbe{managedPublicationProbe: probe}))
}

func settleObservedUpdateRecord(view *installationView, observed updateObservedRecord, probe updateSettlementProbe, evidence *UpdatePublicationEvidence) (err error) {
	if err := probe.revalidateHolds(); err != nil {
		return err
	}
	defer func() {
		holdErr := probe.revalidateHolds()
		evidence.Holds = holdErr == nil
		if err == nil {
			err = holdErr
		}
	}()
	target, err := openUpdateRecordTarget(view, evidence.Record)
	if err != nil {
		return err
	}
	defer func() { _ = target.root.Close() }()
	defer func() { _ = target.dir.Close() }()
	evidence.PriorPresent = true
	evidence.Prior = sha256.Sum256([]byte(observed.bytes))
	return settleManagedUpdateRecord(&observed, probe)(target, managedPublicationChange{}, evidence)
}

const managedSettlementBeforeFileSync = managedReopened + 1

type updateSettlementProbe struct {
	managedPublicationProbe
	syncFile   func(*os.File) error
	syncParent func(*managedRecordTarget, *UpdatePublicationStages, *managedPublicationProbe) error
}

// settleManagedUpdateRecord supplies the synchronization-only work shared by
// the command and starting host, with each caller retaining its own holds.
func settleManagedUpdateRecord(observed *updateObservedRecord, probe updateSettlementProbe) func(*managedRecordTarget, managedPublicationChange, *UpdatePublicationEvidence) error {
	return func(target *managedRecordTarget, change managedPublicationChange, evidence *UpdatePublicationEvidence) error {
		stages := &evidence.Stages
		current, identity, err := target.read()
		if err != nil || identity == nil {
			stages.Check = UpdatePublicationUnreadable
			return ReasonStateIO
		}
		check := change.compare(current, nil)
		if observed != nil {
			info, err := unixPrivateRecordInfo(identity)
			if err != nil || (UpdateFileIdentity{Device: info.identity[0], Inode: info.identity[1]}) != observed.identity {
				stages.Check = UpdatePublicationUnreadable
				return ReasonStateIO
			}
			check = 0
			if string(current) != observed.bytes {
				check = UpdatePublicationOther
			}
		}
		if check == UpdatePublicationOther {
			stages.Check = UpdatePublicationOther
			return ReasonStateIO
		}
		file, err := openInventoryFile(target.dir, target.name)
		if err != nil {
			return ReasonStateIO
		}
		defer func() { _ = file.Close() }()
		if err := target.verifySource(file, identity, target.name, len(current)); err != nil {
			return err
		}
		syncFile := probe.syncFile
		if syncFile == nil {
			syncFile = (*os.File).Sync
		}
		if observed != nil {
			if err := probe.reach(managedSettlementBeforeFileSync); err != nil {
				return err
			}
			held, err := io.ReadAll(io.NewSectionReader(file, 0, maxStateBytes+1))
			if err != nil || !bytes.Equal(current, held) || target.verifySource(file, identity, target.name, len(current)) != nil {
				stages.Check = UpdatePublicationUnreadable
				return ReasonStateIO
			}
		}
		if err := probe.revalidateHolds(); err != nil {
			return err
		}
		if syncFile(file) != nil {
			return ReasonStateIO
		}
		stages.FileSynced = true
		if err := probe.reach(managedSourceSynced); err != nil {
			return err
		}
		syncParent := probe.syncParent
		if syncParent == nil {
			syncParent = (*managedRecordTarget).syncDirectory
		}
		if err := syncParent(target, stages, &probe.managedPublicationProbe); err != nil {
			return err
		}
		if err := probe.reach(managedDirectorySynced); err != nil {
			return err
		}
		held, err := io.ReadAll(io.NewSectionReader(file, 0, maxStateBytes+1))
		named, reopened, reopenErr := target.read()
		stages.Check = UpdatePublicationUnreadable
		if err != nil || reopenErr != nil || reopened == nil || !os.SameFile(identity, reopened) ||
			!bytes.Equal(held, named) || !bytes.Equal(current, named) ||
			target.verifySource(file, identity, target.name, len(named)) != nil {
			return ReasonStateIO
		}
		stages.Check = check
		stages.Reopened = true
		return nil
	}
}

func (s *updateSession) withUpdatePublication(use func(func() error) error, record UpdatePublicationRecord, previous, next []byte, author bool, work func(*managedRecordTarget, managedPublicationChange, *UpdatePublicationEvidence) error) (evidence UpdatePublicationEvidence) {
	evidence = UpdatePublicationEvidence{Record: record, PriorPresent: previous != nil}
	if len(previous) > maxStateBytes || len(next) == 0 || len(next) > maxStateBytes || bytes.Equal(previous, next) {
		evidence.FirstError = ReasonStateInvalid
		return evidence
	}
	change := managedPublicationChange{previous: bytes.Clone(previous), next: bytes.Clone(next)}
	if evidence.PriorPresent {
		evidence.Prior = sha256.Sum256(change.previous)
	}
	evidence.Next = sha256.Sum256(change.next)
	if previous == nil {
		evidence.FirstError = ReasonStateInvalid
		return evidence
	}
	evidence.FirstError = use(func() (err error) {
		if author {
			s.pair.MarkPublicationAttempted()
			evidence.Attempt = updatePublicationAttempt.Add(1)
		} else if s.pair.PublicationAttempted() {
			return ReasonStateInvalid
		}
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		defer func() {
			if checkErr := s.check(context.WithoutCancel(s.ctx)); s.failed == nil {
				s.failed = checkErr
			}
			evidence.Holds = s.failed == nil
			if err == nil {
				err = s.failed
			}
		}()
		target, err := openUpdateRecordTarget(s.writer.installationView, record)
		if err != nil {
			return err
		}
		defer func() { _ = target.root.Close() }()
		defer func() { _ = target.dir.Close() }()
		return work(target, change, &evidence)
	})
	return evidence
}

func openUpdateRecordTarget(view *installationView, record UpdatePublicationRecord) (_ *managedRecordTarget, result error) {
	directory, targetRecord := "trust", managedTrustState
	if record == UpdatePublicationHandoff {
		directory, targetRecord = "payload", managedHandoff
	} else if record != UpdatePublicationTrustState {
		return nil, ReasonStateInvalid
	}
	root, err := os.OpenRoot(view.root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	defer func() {
		if result != nil {
			_ = root.Close()
		}
	}()
	pinned, pinErr := view.dir.Stat()
	opened, openErr := root.Stat(".")
	if pinErr != nil || openErr != nil || !os.SameFile(pinned, opened) {
		return nil, ReasonInstallationInvalid
	}
	dir, err := root.Lstat(directory)
	if err != nil {
		return nil, ReasonStateIO
	}
	return (managedRecordSite{root: root, directory: dir, record: targetRecord}).open()
}

func (s *updateSession) checkPublicationEffect() error {
	if s.closed.Load() || s.switchBlocked.Load() || s.pair.PublicationUnproved() {
		return ReasonInstallationInvalid
	}
	if err := s.check(s.ctx); s.failed == nil {
		s.failed = err
	}
	return s.failed
}

func (s *updateSession) RevalidateHostSession(ctx context.Context, root string) error {
	return s.use(func() error {
		physical, err := lockfile.InstallationPhysicalPath(root)
		if err != nil || physical != s.writer.root {
			s.failed = ReasonInstallationInvalid
		} else {
			s.failed = s.check(ctx)
		}
		return s.failed
	})
}

func (s *updateSession) check(ctx context.Context) error {
	if err := s.checkOuter(ctx); err != nil {
		return err
	}
	return s.writer.revalidate(ctx)
}

func (s *updateSession) use(fn func() error) error {
	if !s.mu.TryLock() {
		return ReasonInstallationInvalid
	}
	defer s.mu.Unlock()
	if s.closed.Load() || s.switchBlocked.Load() || s.pair.PublicationUnproved() {
		return ReasonInstallationInvalid
	}
	if s.failed != nil {
		return s.failed
	}
	return fn()
}

func (s *updateSession) observe() (view UpdateObservation, result error) {
	if !s.mu.TryLock() {
		return view, ReasonInstallationInvalid
	}
	defer s.mu.Unlock()
	if s.closed.Load() {
		return view, ReasonInstallationInvalid
	}
	if s.failed != nil && !s.switchBlocked.Load() && !s.pair.PublicationUnproved() {
		return view, s.failed
	}
	view, result = s.issueSwitchObservation()
	if s.failed == nil {
		s.failed = result
	}
	return view, result
}

func (s *updateSession) revalidate(expected HandoffJournal) error {
	return s.use(func() error {
		s.failed = revalidateUpdateJournal(s.ctx, s.writer.root, expected, s.check)
		return s.failed
	})
}

func (s *updateSession) verify(fn func(*MemoryState) error) error {
	return s.use(func() error {
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		return fn(&s.verification)
	})
}

func (s *updateSession) Load() (state StateSnapshot, result error) {
	result = s.verify(func(verification *MemoryState) error {
		var err error
		state, err = verification.Load()
		return err
	})
	return state, result
}

func (s *updateSession) Update(fn func(*StateSnapshot) error) error {
	return s.verify(func(verification *MemoryState) error {
		return verification.Update(fn)
	})
}

func (s *updateSession) finish() error {
	s.closed.Store(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	check := s.failed
	if check == nil {
		check = s.check(context.WithoutCancel(s.ctx))
	}
	err := s.writer.close()
	if check != nil {
		return check
	}
	return err
}
