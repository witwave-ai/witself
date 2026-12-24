package trust

import (
	"context"
	"testing"
	"time"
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

// funnelFixtureAnchor returns a codec-valid staging anchor whose document and
// installed digests are deterministic for the given generation name. The
// commitments are 64 lowercase-hex characters so they satisfy handoffV2Opaque.
func funnelFixtureAnchor(name string) HandoffAnchor {
	return HandoffAnchor{
		Document:  digestBytes([]byte("funnel-doc-" + name)),
		Installed: digestBytes([]byte("funnel-installed-" + name)),
	}
}

// funnelFixtureReceipt returns a codec-valid receipt for the given generation.
// Its ActivatedAt is UTC without a monotonic reading so that a decode(encode)
// round-trip equals the value in memory.
func funnelFixtureReceipt(name string) *ActivationReceipt {
	return &ActivationReceipt{
		Version:     1,
		Generation:  name,
		Host:        "funnel-host",
		Args:        []string{},
		Identity:    HostIdentity{Device: 1, Inode: 1, Size: 1, Digest: "funnel-digest"},
		ActivatedAt: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	}
}

// funnelSetHandoffRow puts one row into a journal in memory, filling the
// members the codec requires for the given state. LC-JOURNAL-FUNNEL1 introduced
// it so that the rows tests write for a lifecycle state are built in one place;
// LC-JOURNAL-SWAP1 widened it so that every saved journal is valid under the
// version 2 codec. If the generation already has a row, the existing anchor is
// preserved; else a fresh deterministic anchor is set. The journal's revision
// is bumped as needed for the state so a later saveHandoff succeeds.
func funnelSetHandoffRow(j *HandoffJournal, name, state string) {
	if j.Generations == nil {
		j.Generations = make(map[string]HandoffRecord)
	}
	existing, had := j.Generations[name]
	anchor := existing.StagingAnchor
	if !had || (anchor.Document == "" && anchor.Installed == "") {
		anchor = funnelFixtureAnchor(name)
	}
	row := HandoffRecord{State: state, StagingAnchor: anchor}
	switch state {
	case "staged":
		// nothing else
	case "activating":
		if j.Revision < 1 {
			j.Revision = 1
		}
		row.Predecessor = &HandoffPredecessor{}
	case "faulted":
		if j.Revision < 2 {
			j.Revision = 2
		}
		row.Predecessor = &HandoffPredecessor{}
	case "activated", "superseded", "retired":
		if j.Revision < 1 {
			j.Revision = 1
		}
		row.Revision = j.Revision
		row.Predecessor = &HandoffPredecessor{}
		row.Receipt = funnelFixtureReceipt(name)
	}
	j.Generations[name] = row
}

// funnelRecordActivatingIntent saves the pending activation that an interrupted
// Activate leaves behind: it loads the journal, moves the generation to
// activating through the production intent helper with the pair-match claim
// that activate would record (the empty pair when there is no activated row,
// else the activated row's (name, own revision)), and saves the result.
// LC-JOURNAL-FUNNEL1 introduced it so that tests write that intent in one place.
func funnelRecordActivatingIntent(t *testing.T, root, generation string) {
	t.Helper()
	j, err := loadHandoff(root)
	if err != nil {
		t.Fatalf("cannot load the journal to record an intent for %s", generation)
	}
	r, ok := j.Generations[generation]
	if !ok || r.State != "staged" {
		t.Fatalf("cannot move %s to activating from state %q", generation, r.State)
	}
	var claim HandoffPredecessor
	for other, record := range j.Generations {
		if record.State == "activated" {
			claim = HandoffPredecessor{Generation: other, Revision: record.Revision}
			break
		}
	}
	recordActivatingIntent(&j, generation, claim)
	if err := fixtureSaveHandoff(t, root, &j); err != nil {
		t.Fatalf("cannot save the activating intent for %s", generation)
	}
}

// The standalone private-record tests exercise the JSON profile without
// installation ownership, including the Windows refusal.
func writePrivateJSON(dir, name string, value any) error {
	return writeJSONRecord(dir, name, ".handoff-tmp-", value, func(string) error { return nil })
}
