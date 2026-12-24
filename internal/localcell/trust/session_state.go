package trust

import (
	"context"
	"path/filepath"
	"time"
)

// ReadInstallationTrust returns a detached copy of committed authority without
// acquiring a fence. StageGeneration merges against the then-current record.
// Both state_io and installation_invalid can also mean a busy writer replaced
// a record during the read. Retry the entire view, including its final checks.
func ReadInstallationTrust(root string) (StateSnapshot, error) {
	const attempts = 8
	for attempt := 1; ; attempt++ {
		var state StateSnapshot
		err := readInstallation(root, func(string) error {
			var err error
			state, err = loadTrustState(filepath.Join(root, "trust"), true)
			return err
		})
		if err == nil {
			return state, nil
		}
		if attempt == attempts || (err != ReasonStateIO && err != ReasonInstallationInvalid) {
			return StateSnapshot{}, err
		}
		time.Sleep(time.Millisecond)
	}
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

// writeRecordBytes writes the caller's exact bytes in the steps of writeRecord.
func (s *writerSession) writeRecordBytes(ctx context.Context, dir, name string, data []byte) error {
	prefix := ".handoff-tmp-"
	if name == "trust-state.json" {
		prefix = ".trust-state-"
	}
	err := writeJSONBytesRecord(dir, name, prefix, data, func(step string) error { return s.before(ctx, step) })
	if err == nil && s.observe != nil {
		s.observe("published " + name)
	}
	return err
}
