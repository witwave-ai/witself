package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// UpdateSession carries the capabilities of one command callback.
type UpdateSession struct {
	Observe        func() (UpdateObservation, error)
	Revalidate     func(expected HandoffJournal) error
	ProjectEntry   func(expected HandoffJournal, source, target string, side update.ProjectionSide) error
	ProjectBinding func(expected HandoffJournal, source, target string, side update.ProjectionSide) error
}

// AdvanceTrust, Sweep, Materialize, Stage, BindActivation, Commit and FaultBound
// are reserved for later guarded steps.

// WithUpdateSession admits one callback under the caller's existing marker
// and operation holds. The operation hold's owner supplies validateOperation,
// which must check both that the held pair belongs to the given physical root
// and that its names and handles are still valid. The caller retains both
// outer holds through return. The callback also receives an isolated verifier
// state. Its transactions may not call back into the session.
func WithUpdateSession(ctx context.Context, installation *InstallationHold, validateOperation func(context.Context, string) error, expectedID string, work func(UpdateSession, TrustState) error) (result error) {
	if installation == nil || validateOperation == nil || expectedID == "" || work == nil {
		return ReasonInstallationInvalid
	}
	checkOuter := func(ctx context.Context) error {
		if err := installation.RevalidateInstallation(ctx, installation.view.root); err != nil {
			return err
		}
		if installation.ID() != expectedID {
			return ReasonInstallationInvalid
		}
		return validateOperation(ctx, installation.view.root)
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
	s := &updateSession{ctx: ctx, writer: writer, checkOuter: checkOuter}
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
		Observe: s.observe, Revalidate: s.revalidate,
		ProjectEntry: s.projectEntry, ProjectBinding: s.projectBinding,
	}, s)
}

type updateSession struct {
	mu              sync.Mutex
	ctx             context.Context
	closed          atomic.Bool
	writer          *writerSession
	checkOuter      func(context.Context) error
	failed          error
	verification    MemoryState
	authored        bool
	projectionProbe func(string) error
}

var updatePublicationAttempt atomic.Uint64

func (s *updateSession) publishUpdateRecord(record UpdatePublicationRecord, previous, next []byte, probe managedPublicationProbe) UpdatePublicationEvidence {
	return s.withUpdatePublication(record, previous, next, true, func(target *managedRecordTarget, change managedPublicationChange, evidence *UpdatePublicationEvidence) error {
		_, stages, err := target.publish(change, probe, true)
		evidence.Stages = stages
		return err
	})
}

func (s *updateSession) settleUpdateRecord(record UpdatePublicationRecord, previous, next []byte, probe managedPublicationProbe) UpdatePublicationEvidence {
	probe.update = true
	return s.withUpdatePublication(record, previous, next, false, func(target *managedRecordTarget, change managedPublicationChange, evidence *UpdatePublicationEvidence) error {
		stages := &evidence.Stages
		current, identity, err := target.read()
		if err != nil || identity == nil {
			stages.Check = UpdatePublicationUnreadable
			return ReasonStateIO
		}
		if change.compare(current, nil) == UpdatePublicationOther {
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
		if file.Sync() != nil {
			return ReasonStateIO
		}
		stages.FileSynced = true
		if err := probe.reach(managedSourceSynced); err != nil {
			return err
		}
		if err := target.syncDirectory(stages, probe); err != nil {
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
		stages.Check = change.compare(named, nil)
		stages.Reopened = true
		return nil
	})
}

func (s *updateSession) withUpdatePublication(record UpdatePublicationRecord, previous, next []byte, author bool, work func(*managedRecordTarget, managedPublicationChange, *UpdatePublicationEvidence) error) (evidence UpdatePublicationEvidence) {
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
	check := s.check
	if author && previous == nil {
		// Check holds without requiring the target name to exist.
		check = s.checkUpdatePublicationHolds
	}
	evidence.FirstError = s.use(func() (err error) {
		if author {
			s.authored = true
			evidence.Attempt = updatePublicationAttempt.Add(1)
		} else if s.authored {
			return ReasonStateInvalid
		}
		if s.failed = check(s.ctx); s.failed != nil {
			return s.failed
		}
		defer func() {
			s.failed = check(context.WithoutCancel(s.ctx))
			evidence.Holds = s.failed == nil
			if err == nil {
				err = s.failed
			}
		}()
		directory, targetRecord := "trust", managedTrustState
		if record == UpdatePublicationHandoff {
			directory, targetRecord = "payload", managedHandoff
		} else if record != UpdatePublicationTrustState {
			return ReasonStateInvalid
		}
		root, err := os.OpenRoot(s.writer.root)
		if err != nil {
			return ReasonInstallationInvalid
		}
		defer func() { _ = root.Close() }()
		pinned, pinErr := s.writer.dir.Stat()
		opened, openErr := root.Stat(".")
		if pinErr != nil || openErr != nil || !os.SameFile(pinned, opened) {
			return ReasonInstallationInvalid
		}
		dir, err := root.Lstat(directory)
		if err != nil {
			return ReasonStateIO
		}
		target, err := (managedRecordSite{root: root, directory: dir, record: targetRecord}).open()
		if err != nil {
			return err
		}
		defer func() { _ = target.dir.Close() }()
		return work(target, change, &evidence)
	})
	return evidence
}

func (s *updateSession) checkUpdatePublicationHolds(ctx context.Context) error {
	if err := s.checkOuter(ctx); err != nil {
		return err
	}
	if !s.writer.matches() {
		return ReasonInstallationInvalid
	}
	return revalidateInstallationFences(ctx, s.writer.root, s.writer.fences)
}

func (s *updateSession) check(ctx context.Context) error {
	if err := s.checkOuter(ctx); err != nil {
		return err
	}
	return s.writer.revalidate(ctx)
}

func (s *updateSession) use(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return ReasonInstallationInvalid
	}
	if s.failed != nil {
		return s.failed
	}
	return fn()
}

func (s *updateSession) observe() (view UpdateObservation, result error) {
	result = s.use(func() error {
		view, s.failed = readUpdateTrust(s.ctx, s.writer.installationView, s.check)
		return s.failed
	})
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
