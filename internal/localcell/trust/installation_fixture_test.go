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

// The standalone private-record tests exercise the JSON profile without
// installation ownership, including the Windows refusal.
func writePrivateJSON(dir, name string, value any) error {
	return writeJSONRecord(dir, name, ".handoff-tmp-", value, func(string) error { return nil })
}
