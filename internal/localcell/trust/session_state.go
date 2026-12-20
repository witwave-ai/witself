package trust

import (
	"context"
	"path/filepath"
)

// ReadInstallationTrust returns a detached copy of committed authority without
// acquiring a fence. StageGeneration merges against the then-current record.
func ReadInstallationTrust(root string) (StateSnapshot, error) {
	var state StateSnapshot
	err := readInstallation(root, func() error {
		var err error
		state, err = loadTrustState(filepath.Join(root, "trust"), true)
		return err
	})
	if err != nil {
		return StateSnapshot{}, err
	}
	return state, nil
}

// sessionState borrows the writer's fences for verifier transactions.
type sessionState struct {
	ctx     context.Context
	session *writerSession
}

func (state sessionState) Load() (StateSnapshot, error) {
	s := state.session
	if err := s.revalidate(context.WithoutCancel(state.ctx)); err != nil {
		return StateSnapshot{}, err
	}
	return loadTrustState(filepath.Join(s.root, "trust"), true)
}

func (state sessionState) Update(fn func(*StateSnapshot) error) error {
	next, err := state.Load()
	if err != nil {
		return err
	}
	if err := fn(&next); err != nil {
		return err
	}
	s := state.session
	return s.writeRecord(state.ctx, filepath.Join(s.root, "trust"), "trust-state.json", next)
}

func (s *writerSession) writeRecord(ctx context.Context, dir, name string, value any) error {
	prefix := ".handoff-tmp-"
	if name == "trust-state.json" {
		prefix = ".trust-state-"
	}
	err := writeJSONRecord(dir, name, prefix, value, func(step string) error { return s.before(ctx, step) })
	if err == nil && s.observe != nil {
		s.observe("published " + name)
	}
	return err
}
