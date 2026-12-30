package trust

import (
	"context"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
)

// UpdateSession carries the capabilities of one command callback.
type UpdateSession struct {
	Observe    func() (UpdateObservation, error)
	Revalidate func(expected HandoffJournal) error
}

// AdvanceTrust, Sweep, Materialize, Stage, BindActivation, Commit, FaultBound,
// ProjectEntry and ProjectBinding are reserved for later guarded steps.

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
	return work(UpdateSession{Observe: s.observe, Revalidate: s.revalidate}, s)
}

type updateSession struct {
	mu           sync.Mutex
	ctx          context.Context
	closed       atomic.Bool
	writer       *writerSession
	checkOuter   func(context.Context) error
	failed       error
	verification MemoryState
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
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		actual, err := loadHandoff(s.writer.root)
		if err != nil {
			s.failed = err
			return err
		}
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		if !reflect.DeepEqual(actual, expected) {
			s.failed = ReasonStateInvalid
		}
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
