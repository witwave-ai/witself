package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func unitCell(t *testing.T) (*Cell, *Manifest) {
	t.Helper()
	root := testPrivateRoot(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, err := New(Config{Root: root, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.layout(); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		LayoutVersion: LayoutVersion, InstallationID: "lc_test", CreatedAt: time.Now().UTC(),
		Database: localDatabaseName, Role: "localcell", Installed: true,
		Ports: Ports{Postgres: 21101, ServerAPI: 21102, ServerHealth: 21103, ServerMetrics: 21104, WorkerHealth: 21105, WorkerMetrics: 21106},
	}
	if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
		t.Fatal(err)
	}
	return c, m
}

func TestManifestAtomicPublishInterruptionPreservesOld(t *testing.T) {
	c, before := unitCell(t)
	after := *before
	after.LastOperation = "start"
	injected := errors.New("interrupted before publish")
	called := false
	err := writeAtomic(c.path("manifest.json"), &after, func() error {
		called = true
		observed, err := readManifest(t.Context(), c.cfg.Root)
		if err != nil || !reflect.DeepEqual(observed, before) {
			t.Fatal("old manifest changed before atomic rename")
		}
		pending, err := filepath.Glob(c.path(".pending-*"))
		if err != nil || len(pending) != 1 {
			t.Fatal("atomic publisher did not stage exactly one temporary record")
		}
		return injected
	})
	if !called || !errors.Is(err, injected) {
		t.Fatal("atomic publication interruption seam was not honored")
	}
	observed, err := readManifest(t.Context(), c.cfg.Root)
	if err != nil || !reflect.DeepEqual(observed, before) {
		t.Fatal("interrupted publication replaced the durable manifest")
	}
	if pending, err := filepath.Glob(c.path(".pending-*")); err != nil || len(pending) != 0 {
		t.Fatal("ordinary interrupted publication left its temporary record")
	}
	if err := writeAtomic(c.path("manifest.json"), &after, nil); err != nil {
		t.Fatal(err)
	}
	observed, err = readManifest(t.Context(), c.cfg.Root)
	if err != nil || !reflect.DeepEqual(observed, &after) {
		t.Fatal("successful atomic publication did not replace the manifest")
	}
}

func TestAtomicRecordRevalidatesEachEffect(t *testing.T) {
	const next = "record bytes"
	for _, row := range []struct {
		name        string
		check       int
		pendingSize int64
		fileSynced  bool
		final       bool
	}{
		{"temporary_creation", 1, -1, false, false},
		{"temporary_write", 2, 0, false, false},
		{"file_sync", 3, int64(len(next)), false, false},
		{"rename", 4, int64(len(next)), true, false},
		{"directory_sync", 5, -1, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := testPrivateRoot(t)
			path := filepath.Join(root, "record")
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			fileSynced := false
			syncFile = func(f *os.File) error {
				fileSynced = true
				return original(f)
			}
			refused := errors.New("effect check refused")
			checks := 0
			check := func() error {
				checks++
				if checks < row.check {
					return nil
				}
				return refused
			}
			if err := writeAtomicRecord(path, []byte(next), nil, check, atomicRecordPolicy{persist: errInterrupted}); err == nil || checks < row.check {
				t.Fatal("writer did not refuse at the named effect check")
			}
			if fileSynced != row.fileSynced {
				t.Fatal("file sync crossed the refused effect check")
			}
			pending, err := filepath.Glob(filepath.Join(root, ".pending-*"))
			if err != nil || row.pendingSize < 0 && len(pending) != 0 || row.pendingSize >= 0 && len(pending) != 1 {
				t.Fatal("temporary creation, publication or cleanup crossed the refused effect check")
			}
			if row.pendingSize >= 0 {
				info, err := os.Lstat(pending[0])
				if err != nil || info.Size() != row.pendingSize {
					t.Fatal("temporary data changed across the refused effect check")
				}
			}
			if data, err := os.ReadFile(path); row.final && (err != nil || string(data) != next) ||
				!row.final && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rename crossed the refused effect check")
			}
		})
	}
}

func TestManifestRejectsUnknownLayoutVersion(t *testing.T) {
	c, m := unitCell(t)
	m.LayoutVersion = LayoutVersion + 1
	if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(t.Context(), c.cfg.Root); err == nil {
		t.Fatal("unknown manifest layout version was accepted")
	}
}

func TestManifestRejectsUnknownFields(t *testing.T) {
	c, m := unitCell(t)
	withExtra := struct {
		*Manifest
		Extra string `json:"extra"`
	}{Manifest: m, Extra: "unsupported"}
	if err := writeAtomic(c.path("manifest.json"), withExtra, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(t.Context(), c.cfg.Root); err == nil {
		t.Fatal("manifest with an unknown field was accepted")
	}
}

func TestManifestRejectsOtherDatabaseNames(t *testing.T) {
	for _, database := range []string{"", "codex_b", "postgres", "other", "Witself", localDatabaseName + " "} {
		t.Run(database, func(t *testing.T) {
			c, m := unitCell(t)
			m.Database = database
			if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := readManifest(t.Context(), c.cfg.Root); err == nil {
				t.Fatal("manifest with a different database name was accepted")
			}
		})
	}
}

func TestJournalInterruptionRepairPreservesDataAndRepeats(t *testing.T) {
	c, _ := unitCell(t)
	if err := testMkdir(c.path("pg"), 0o700); err != nil {
		t.Fatal(err)
	}
	dataPath := c.path("pg", "retained-data")
	const retained = "synthetic database bytes"
	if err := testWriteFile(dataPath, []byte(retained), 0o600); err != nil {
		t.Fatal(err)
	}
	c.cfg.Failpoint = func(operation, step string) error {
		if operation == "start" && step == "postgres" {
			return errors.New("synthetic interruption")
		}
		return nil
	}
	if err := c.journal(context.Background(), "start", "operation", "started"); err != nil {
		t.Fatal(err)
	}
	if err := c.step(context.Background(), "start", "postgres", func() error { return nil }); !errors.Is(err, errInterrupted) {
		t.Fatal("journal failure injection did not interrupt the step")
	}
	inspection, err := c.Inspect(t.Context())
	if err != nil || inspection.Interrupted == nil || inspection.Interrupted.Operation != "start" || inspection.Interrupted.Step != "postgres" {
		t.Fatal("Inspect did not report the interrupted journal step")
	}
	c.cfg.Failpoint = nil
	if err := c.Repair(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(c.path("journal", "operations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Repair(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(c.path("journal", "operations.jsonl"))
	if err != nil || string(first) != string(second) {
		t.Fatal("second Repair changed the completed journal")
	}
	inspection, err = c.Inspect(t.Context())
	if err != nil || inspection.Interrupted != nil {
		t.Fatal("Repair left an interrupted operation")
	}
	data, err := os.ReadFile(dataPath)
	if err != nil || string(data) != retained {
		t.Fatal("Repair deleted or modified retained PostgreSQL data")
	}
}

func TestContextualUpdateJournalProgressPairs(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	start := journalUpdateTestStep("prepared", "started")
	end := journalUpdateTestStep("operation", "done")
	full := strings.TrimSuffix(journalUpdateTestClosed(), end)
	next := journalUpdateTestOpen("next-update") + start
	for _, row := range []struct {
		name, prefix, line, refusal string
		retained                    int
	}{
		{"nineteenth", full, journalUpdateTestStep("committed", "started"), "too many local cell update progress lines", 18},
		{"done_without_start", open, journalUpdateTestStep("prepared", "done"), "invalid local cell update progress pair", 0},
		{"pair_out_of_order", open + start, journalUpdateTestStep("maintenance_requested", "done"), "invalid local cell update progress pair", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			// A closer and another opener cannot hide the bad line in history.
			input := row.prefix + row.line + end + next
			var detail journalUpdateEvidence
			progress, err := parseJournalFile(strings.NewReader(input), &detail)
			if err == nil || err.Error() != row.refusal {
				t.Fatal("contextual reader did not return the fixed progress refusal")
			}
			if progress.durableBytes != int64(len(row.prefix)) || len(detail.lines) != row.retained || detail.history[journalUpdateTestID] {
				t.Fatal("contextual reader kept a bad line or advanced beyond it")
			}
			for _, legacy := range []*journalUpdateEvidence{nil, {compat: true}} {
				progress, err := parseJournalFile(strings.NewReader(input), legacy)
				if err != nil || progress.durableBytes != int64(len(input)) || progress.pending == nil || progress.pending.Step != "prepared" {
					t.Fatal("a legacy reader lost an existing accepted sequence")
				}
			}
		})
	}
	t.Run("bound_per_operation", func(t *testing.T) {
		var detail journalUpdateEvidence
		progress, err := parseJournalFile(strings.NewReader(full+end), &detail)
		if err != nil || progress.pending != nil || len(detail.lines) != 18 || !detail.history[journalUpdateTestID] {
			t.Fatal("contextual reader lost a closed operation with exactly eighteen lines")
		}
		var following journalUpdateEvidence
		progress, err = parseJournalFile(strings.NewReader(full+end+next), &following)
		if err != nil || progress.pending == nil || len(following.lines) != 1 || following.lines[0] != start ||
			!following.history[journalUpdateTestID] || following.history["next-update"] {
			t.Fatal("the next operation did not get its own progress limit")
		}
	})
}

func TestContextualUpdateJournalLegacyCorpus(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	closed := journalUpdateTestClosed()
	oldOpen := journalUpdateTestLine("start", "operation", "started", "")
	withCause := journalUpdateTestLine("update", "prepared", "done", `,"cause":""`)
	for _, row := range []struct{ name, input, releasedError, compatError string }{
		{"closed_history", closed, "", ""},
		{"legacy_after_close", closed + oldOpen, "", ""},
		{"closed_with_zero_fill", closed + strings.Repeat("\x00", 64), "", ""},
		{"partial_step", open + `{"operation":"update","step":`, "", ""},
		{"done_first", open + journalUpdateTestStep("prepared", "done"), "", ""},
		{"mismatched_step", open + journalUpdateTestLine("start", "postgres", "done", ""), journalUpdateMismatch, journalUpdateMismatch},
		{"overlap", open + oldOpen, "overlapping local cell journal operations", "overlapping local cell journal operations"},
		{"corrupt_suffix", open + "{,}", journalUpdateInvalid, journalUpdateInvalid},
		{"compat_cause", open + withCause, journalUpdateInvalid, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			compat := journalUpdateEvidence{compat: true}
			released, releasedErr := parseJournalFile(strings.NewReader(row.input))
			private, privateErr := parseJournalFile(strings.NewReader(row.input), &compat)
			for i, check := range []struct {
				err     error
				message string
			}{{releasedErr, row.releasedError}, {privateErr, row.compatError}} {
				if (check.err == nil) != (check.message == "") || check.err != nil && check.err.Error() != check.message {
					t.Fatalf("legacy reader %d changed its acceptance or refusal", i)
				}
			}
			if row.releasedError == row.compatError && (private.durableBytes != released.durableBytes ||
				private.tornTail != released.tornTail || private.contentOK != released.contentOK ||
				!reflect.DeepEqual(private.pending, released.pending) || !reflect.DeepEqual(private.done, released.done)) {
				t.Fatal("legacy readers disagree on the shared corpus")
			}
		})
	}
}

func TestContextualUpdateJournalClosingCounts(t *testing.T) {
	end := journalUpdateTestStep("operation", "done")
	for _, row := range []struct {
		name  string
		lines int
	}{
		{"empty_abort", 0},
		{"last_abort", 16},
		{"incomplete_commit", 17},
		{"complete_commit", 18},
	} {
		t.Run(row.name, func(t *testing.T) {
			prefix := journalUpdateTestPrefix(row.lines)
			var detail journalUpdateEvidence
			progress, err := parseJournalFile(strings.NewReader(prefix+end), &detail)
			if row.lines == 17 {
				if err == nil || err.Error() != "invalid local cell update closing line" {
					t.Fatal("contextual reader accepted a close at progress line 17")
				}
				if progress.durableBytes != int64(len(prefix)) || detail.closureLine != "" || detail.history[journalUpdateTestID] {
					t.Fatal("contextual reader retained a refused close")
				}
			} else if err != nil || progress.pending != nil || detail.closureLine != end ||
				detail.closureID != journalUpdateTestID || detail.closureEnd != int64(len(prefix+end)) {
				t.Fatal("contextual reader lost an admissible close")
			}
			legacy, err := parseJournalFile(strings.NewReader(prefix + end))
			if err != nil || legacy.pending != nil || legacy.durableBytes != int64(len(prefix+end)) {
				t.Fatal("released reader lost an existing accepted close")
			}
		})
	}
}

func TestContextualUpdateJournalClosureOwnership(t *testing.T) {
	const end = `{"state":"done","step":"operation","operation":"update","at":"2026-01-02T03:04:05.123Z"}` + "\n"
	history := journalUpdateTestOpen(journalUpdateTestID) + end
	ordinary := journalUpdateTestLine("start", "operation", "started", "") + journalUpdateTestLine("start", "operation", "done", "")
	newOpen := history + ordinary + journalUpdateTestOpen("newer")
	newClose := journalUpdateTestStep("operation", "done")
	for _, row := range []struct {
		name, input, id, close string
		end                    int
	}{
		{"after_ordinary_close", history + ordinary, journalUpdateTestID, end, len(history)},
		{"after_next_opener", newOpen, journalUpdateTestID, end, len(history)},
		{"after_next_close", newOpen + newClose, "newer", newClose, len(newOpen + newClose)},
	} {
		t.Run(row.name, func(t *testing.T) {
			var detail journalUpdateEvidence
			if _, err := parseJournalFile(strings.NewReader(row.input), &detail); err != nil {
				t.Fatal(err)
			}
			if detail.closureID != row.id || detail.closureLine != row.close || detail.closureEnd != int64(row.end) {
				t.Fatal("closing bytes or owner did not follow the parsed update close")
			}
		})
	}
}

func TestJournalRejectsUnfencedOrMismatchedRecords(t *testing.T) {
	now := time.Now().UTC()
	begin := journalEntry{Operation: "start", Step: "operation", State: "started", At: now}
	for _, test := range []struct {
		name    string
		entries []journalEntry
	}{
		{"unfenced", []journalEntry{{Operation: "start", Step: "server", State: "done", At: now}}},
		{"mismatched", []journalEntry{begin, {Operation: "remove", Step: "operation", State: "done", At: now}}},
		{"overlapping", []journalEntry{begin, begin}},
		{"unknown-step", []journalEntry{begin, {Operation: "start", Step: "arbitrary", State: "started", At: now}}},
		{"missing-time", []journalEntry{{Operation: "start", Step: "operation", State: "started"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := unitCell(t)
			var data []byte
			for _, entry := range test.entries {
				encoded, err := json.Marshal(entry)
				if err != nil {
					t.Fatal(err)
				}
				data = append(data, append(encoded, '\n')...)
			}
			if err := testWriteFile(c.path("journal", "operations.jsonl"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Inspect(t.Context()); err == nil {
				t.Fatal("Inspect accepted an untrusted journal fence")
			}
			if err := c.Repair(t.Context()); err == nil {
				t.Fatal("Repair accepted an untrusted journal fence")
			}
		})
	}
}

func TestRemoveCleanupInterruptionRepairsFromManifest(t *testing.T) {
	for _, boundary := range []string{"cleanup_run", "cleanup_journal"} {
		t.Run(boundary, func(t *testing.T) {
			c, _ := unitCell(t)
			if err := testMkdir(c.path("pg"), 0o700); err != nil {
				t.Fatal(err)
			}
			const retained = "synthetic retained database bytes"
			if err := testWriteFile(c.path("pg", "retained-data"), []byte(retained), 0o600); err != nil {
				t.Fatal(err)
			}
			c.cfg.Failpoint = func(operation, step string) error {
				if operation == "remove" && step == boundary {
					return errors.New("synthetic cleanup interruption")
				}
				return nil
			}
			if err := c.Remove(t.Context(), RemoveOptions{}); !errors.Is(err, errInterrupted) {
				t.Fatal("removal did not stop at the cleanup boundary")
			}
			inspection, err := c.Inspect(t.Context())
			if err != nil || inspection.Interrupted == nil || inspection.Interrupted.Operation != "remove" || inspection.Interrupted.Step != "runtime_cleanup" || inspection.Manifest == nil || inspection.Manifest.Cleanup == nil {
				t.Fatal("Inspect lost the manifest-backed cleanup interruption")
			}
			c.cfg.Failpoint = nil
			if err := c.Repair(t.Context()); err != nil {
				t.Fatal(err)
			}
			manifestBefore, err := os.ReadFile(c.path("manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Repair(t.Context()); err != nil {
				t.Fatal(err)
			}
			manifestAfter, err := os.ReadFile(c.path("manifest.json"))
			if err != nil || string(manifestBefore) != string(manifestAfter) {
				t.Fatal("second cleanup Repair changed the retained manifest")
			}
			for _, name := range []string{"run", "spool", "journal", "tmp", "logs"} {
				if _, err := os.Lstat(c.path(name)); err != nil {
					t.Fatalf("cleanup Repair deleted retained directory %s", name)
				}
			}
			data, err := os.ReadFile(c.path("pg", "retained-data"))
			if err != nil || string(data) != retained {
				t.Fatal("cleanup Repair deleted or modified PostgreSQL data")
			}
			inspection, err = c.Inspect(t.Context())
			if err != nil || inspection.Interrupted != nil || inspection.Manifest.Cleanup != nil || !inspection.Manifest.RemovalRetained || !inspection.Manifest.Installed {
				t.Fatal("cleanup Repair did not settle its durable checkpoint")
			}
		})
	}
}
