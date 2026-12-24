package trust

import (
	"context"
	"testing"
)

func createTestInstallation(t *testing.T, root string) {
	t.Helper()
	if CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop") != nil {
		t.Fatal("cannot initialize installation fixture")
	}
}

func fixtureState(t *testing.T, root string) (TrustState, func()) {
	t.Helper()
	s, err := openWriterSession(t.Context(), root)
	if err != nil {
		t.Fatal("open fixture writer")
	}
	return sessionState{t.Context(), s}, func() {
		if s.close() != nil {
			t.Fatal("close fixture writer")
		}
	}
}

func fixtureSaveHandoff(t *testing.T, root string, j *HandoffJournal) error {
	t.Helper()
	return withWriterSession(t.Context(), root, func(s *writerSession) error { return saveHandoff(t.Context(), s, j) })
}

func fixtureRetire(ctx context.Context, root, generation string, probe func(context.Context, string) (bool, error)) error {
	return withWriterSession(ctx, root, func(s *writerSession) error { return retireGeneration(ctx, s, generation, probe) })
}

// funnelSetHandoffRow puts one row with only a state into a journal in memory.
// LC-JOURNAL-FUNNEL1 introduced it so that the rows tests write for a lifecycle
// state are built in one place. It does not check the state or save the journal.
func funnelSetHandoffRow(j *HandoffJournal, name, state string) {
	if j.Generations == nil {
		j.Generations = make(map[string]HandoffRecord)
	}
	j.Generations[name] = HandoffRecord{State: state}
}

// funnelRecordActivatingIntent saves the pending activation that an interrupted
// Activate leaves behind: it loads the journal, moves the generation to
// activating by the production transition rule, and saves the result.
// LC-JOURNAL-FUNNEL1 introduced it so that tests write that intent in one place.
func funnelRecordActivatingIntent(t *testing.T, root, generation string) {
	t.Helper()
	j, err := loadHandoff(root)
	if err != nil {
		t.Fatalf("cannot load the journal to record an intent for %s", generation)
	}
	if err := handoffTransition(&j, generation, "activating"); err != nil {
		t.Fatalf("cannot move %s to activating", generation)
	}
	if err := fixtureSaveHandoff(t, root, &j); err != nil {
		t.Fatalf("cannot save the activating intent for %s", generation)
	}
}

// The standalone private-record tests exercise the JSON profile without
// installation ownership, including the Windows refusal.
func writePrivateJSON(dir, name string, value any) error {
	return writeJSONRecord(dir, name, ".handoff-tmp-", value, func(string) error { return nil })
}
