package localcell

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	journalUpdateTestID   = "Update_1-a"
	journalUpdateTestTime = "2026-01-02T03:04:05.123Z"
	journalUpdateInvalid  = "invalid local cell journal; manual recovery required"
	journalUpdateMismatch = "mismatched local cell journal operation"
)

var journalUpdateTestSteps = []string{
	"prepared", "maintenance_requested", "acknowledged", "quiesced", "recovery_verified",
	"migrating", "activated", "health_verified", "committed",
}

func journalUpdateTestLine(operation, step, state, extra string) string {
	return fmt.Sprintf("{\"operation\":%q,\"step\":%q,\"state\":%q,\"at\":%q%s}\n",
		operation, step, state, journalUpdateTestTime, extra)
}

func journalUpdateTestOpen(id string) string {
	return journalUpdateTestLine("update", "operation", "started", fmt.Sprintf(",\"update_id\":%q", id))
}

func journalUpdateTestStep(step, state string) string {
	return journalUpdateTestLine("update", step, state, "")
}

func journalUpdateTestClosed() string {
	return journalUpdateTestPrefix(2*len(journalUpdateTestSteps)) + journalUpdateTestStep("operation", "done")
}

func journalUpdateTestPrefix(lines int) string {
	history := journalUpdateTestOpen(journalUpdateTestID)
	for i := range lines {
		history += journalUpdateTestStep(journalUpdateTestSteps[i/2], [...]string{"started", "done"}[i%2])
	}
	return history
}

func assertJournalUpdateProgress(t *testing.T, progress journalProgress, operation, step string, durable int, torn, contentOK bool) {
	t.Helper()
	if progress.durableBytes != int64(durable) {
		t.Fatalf("incorrect valid prefix length: got %d, want %d", progress.durableBytes, durable)
	}
	if operation == "" {
		if progress.pending != nil || progress.done != nil {
			t.Fatal("a closed journal retained pending state")
		}
	} else if progress.pending == nil || *progress.pending != (Interruption{Operation: operation, Step: step}) {
		t.Fatalf("premature loss or change of pending state: want %s/%s", operation, step)
	}
	if progress.tornTail != torn || progress.contentOK != contentOK {
		t.Fatalf("tail or content classification changed: torn=%t content=%t", progress.tornTail, progress.contentOK)
	}
	if progress.updateID != "" || progress.updateState != "" || progress.updateMaxState != "" || progress.updateComplete {
		t.Fatal("shipped progress carried private update evidence")
	}
}

func TestJournalUpdateSequences(t *testing.T) {
	type record struct {
		name, line, pending, step string
	}
	var records []record
	add := func(name, line, pending, step string) {
		records = append(records, record{name, line, pending, step})
	}
	addUpdate := func(name, step, state string) {
		add(name, journalUpdateTestStep(step, state), "update", step)
	}
	add("legacy_start", journalUpdateTestLine("stop", "operation", "started", ""), "stop", "operation")
	add("legacy_done", journalUpdateTestLine("stop", "operation", "done", ""), "", "")
	add("update_open", journalUpdateTestOpen(journalUpdateTestID), "update", "operation")
	for _, step := range journalUpdateTestSteps {
		addUpdate(step+"_started", step, "started")
		addUpdate(step+"_failed", step, "failed")
		addUpdate(step+"_done", step, "done")
		if step == "acknowledged" {
			addUpdate("acknowledgement_lost", "maintenance_requested", "started")
			addUpdate("request_repeated", "maintenance_requested", "done")
			addUpdate("request_acknowledged_again", "acknowledged", "done")
		}
	}
	addUpdate("revert_stop_started", "revert_stop", "started")
	addUpdate("revert_stop_failed", "revert_stop", "failed")
	addUpdate("revert_stop_done", "revert_stop", "done")
	addUpdate("operation_failed", "operation", "failed")
	add("operation_done", journalUpdateTestStep("operation", "done"), "", "")
	add("next_start", journalUpdateTestLine("start", "operation", "started", ""), "start", "operation")
	add("next_postgres", journalUpdateTestLine("start", "postgres", "done", ""), "start", "postgres")
	add("next_done", journalUpdateTestLine("start", "operation", "done", ""), "", "")
	add("next_update", journalUpdateTestOpen("second"), "update", "operation")
	add("next_update_prepared", journalUpdateTestStep("prepared", "done"), "update", "prepared")
	add("next_update_done", journalUpdateTestStep("operation", "done"), "", "")

	var stream strings.Builder
	for _, row := range records {
		stream.WriteString(row.line)
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			repairSeed(t, c, stream.String())
			shipped, err := c.readJournal(t.Context())
			if err != nil || shipped.readFile == nil {
				t.Fatal("shipped reader refused the durable record")
			}
			assertJournalUpdateProgress(t, shipped, row.pending, row.step, stream.Len(), false, row.pending == "")
			private, err := c.readUpdateJournal()
			if err != nil || private.durableBytes != shipped.durableBytes || private.tornTail ||
				!reflect.DeepEqual(private.pending, shipped.pending) || !reflect.DeepEqual(private.done, shipped.done) {
				t.Fatal("private and shipped readers disagree on a valid prefix")
			}
			if row.name == "next_start" && len(shipped.done) != 0 {
				t.Fatal("ordinary recovery inherited update steps")
			}
			repairSeed(t, c, stream.String()+`{"operation":`)
			shipped, err = c.readJournal(t.Context())
			if err != nil {
				t.Fatal("a torn suffix hid the preceding durable cut")
			}
			assertJournalUpdateProgress(t, shipped, row.pending, row.step, stream.Len(), true, row.pending == "")
		})
	}

	for _, row := range []struct{ name, id string }{
		{"id_minimum", "0"},
		{"id_maximum", strings.Repeat("Az0-_", 25) + "xyz"},
	} {
		t.Run(row.name, func(t *testing.T) {
			line := journalUpdateTestOpen(row.id)
			progress, err := parseJournalFile(strings.NewReader(line))
			if err != nil {
				t.Fatal("reader refused a valid ID boundary")
			}
			assertJournalUpdateProgress(t, progress, "update", "operation", len(line), false, false)
		})
	}
	t.Run("escaped_exact_keys", func(t *testing.T) {
		line := `{"update_\u0069d":"abc","at":"2026-01-02T03:04:05+01:00","state":"started","step":"operation","operatio\u006e":"update"}` + "\n"
		progress, err := parseJournalFile(strings.NewReader(line))
		if err != nil {
			t.Fatal("exact decoded keys did not admit a valid update")
		}
		assertJournalUpdateProgress(t, progress, "update", "operation", len(line), false, false)
	})
	t.Run("exact_record_limit", func(t *testing.T) {
		open := journalUpdateTestOpen(journalUpdateTestID)
		line := strings.TrimSuffix(open, "\n") + strings.Repeat(" ", 64*1024-len(open)) + "\n"
		progress, err := parseJournalFile(strings.NewReader(line))
		if err != nil {
			t.Fatal("reader reduced the existing record limit")
		}
		assertJournalUpdateProgress(t, progress, "update", "operation", len(line), false, false)
	})
}

func TestJournalUpdateMalformed(t *testing.T) {
	const overlap = "overlapping local cell journal operations"
	open := journalUpdateTestOpen(journalUpdateTestID)
	oldOpen := journalUpdateTestLine("start", "operation", "started", "")
	closed := journalUpdateTestLine("stop", "operation", "started", "") + journalUpdateTestLine("stop", "operation", "done", "")
	prepared := journalUpdateTestStep("prepared", "started")
	requested := journalUpdateTestStep("maintenance_requested", "started")
	acknowledged := journalUpdateTestStep("acknowledged", "started")
	openerWith := func(extra string) string { return journalUpdateTestLine("update", "operation", "started", extra) }
	for _, row := range []struct{ name, prefix, line, message string }{
		{"legacy_id", "", journalUpdateTestLine("start", "operation", "started", `,"update_id":"valid"`), journalUpdateInvalid},
		{"legacy_id_after_closed", closed, journalUpdateTestLine("start", "operation", "started", `,"update_id":"valid"`), journalUpdateInvalid},
		{"legacy_empty_id", "", journalUpdateTestLine("start", "operation", "started", `,"update_id":""`), journalUpdateInvalid},
		{"legacy_null_id", "", journalUpdateTestLine("start", "operation", "started", `,"update_id":null`), journalUpdateInvalid},
		{"legacy_folded_id", closed, journalUpdateTestLine("start", "operation", "started", `,"UPDATE_ID":null`), journalUpdateInvalid},
		{"legacy_escaped_id", closed, journalUpdateTestLine("start", "operation", "started", `,"update_\u0069d":null`), journalUpdateInvalid},
		{"missing_id", closed, openerWith(""), journalUpdateInvalid},
		{"null_id", "", openerWith(`,"update_id":null`), journalUpdateInvalid},
		{"empty_id", "", openerWith(`,"update_id":""`), journalUpdateInvalid},
		{"nonstring_id", "", openerWith(`,"update_id":3`), journalUpdateInvalid},
		{"oversized_id", "", journalUpdateTestOpen(strings.Repeat("z", 129)), journalUpdateInvalid},
		{"unicode_id", "", journalUpdateTestOpen("aé"), journalUpdateInvalid},
		{"space_in_id", "", journalUpdateTestOpen(" a"), journalUpdateInvalid},
		{"slash_in_id", "", journalUpdateTestOpen("a/b"), journalUpdateInvalid},
		{"dot_in_id", "", journalUpdateTestOpen("a.b"), journalUpdateInvalid},
		{"folded_id", "", strings.Replace(open, "update_id", "Update_ID", 1), journalUpdateInvalid},
		{"duplicate_id", "", openerWith(`,"update_id":"a","update_id":"b"`), journalUpdateInvalid},
		{"duplicate_escaped_id", "", openerWith(`,"update_id":"a","update_\u0069d":"b"`), journalUpdateInvalid},
		{"duplicate_folded_id", "", openerWith(`,"update_id":"a","UPDATE_ID":"b"`), journalUpdateInvalid},
		{"misplaced_id", open, journalUpdateTestLine("update", "prepared", "started", `,"update_id":"valid"`), journalUpdateInvalid},
		{"misplaced_null_id", open, journalUpdateTestLine("update", "prepared", "started", `,"update_id":null`), journalUpdateInvalid},
		{"folded_operation", "", strings.Replace(open, `"operation":`, `"Operation":`, 1), journalUpdateInvalid},
		{"folded_step", "", strings.Replace(open, `"step":`, `"Step":`, 1), journalUpdateInvalid},
		{"folded_state", "", strings.Replace(open, `"state":`, `"State":`, 1), journalUpdateInvalid},
		{"folded_time", "", strings.Replace(open, `"at":`, `"At":`, 1), journalUpdateInvalid},
		{"update_then_legacy", closed, journalUpdateTestLine("update", "operation", "started", `,"operation":"start"`), journalUpdateInvalid},
		{"legacy_then_update", closed, journalUpdateTestLine("start", "operation", "started", `,"operation":"update"`), journalUpdateInvalid},
		{"update_then_escaped_legacy", closed, journalUpdateTestLine("update", "operation", "started", `,"Operatio\u006e":"start"`), journalUpdateInvalid},
		{"folded_update_then_legacy", closed, journalUpdateTestLine("start", "operation", "started", `,"OPERATION":"update","operation":"start"`), journalUpdateInvalid},
		{"escaped_update_then_legacy", closed, journalUpdateTestLine("start", "operation", "started", `,"operatio\u006e":"update","operation":"start"`), journalUpdateInvalid},
		{"duplicate_operation_same_value", "", openerWith(`,"update_id":"a","operation":"update"`), journalUpdateInvalid},
		{"duplicate_step", "", openerWith(`,"update_id":"a","step":"operation"`), journalUpdateInvalid},
		{"duplicate_state", "", openerWith(`,"update_id":"a","state":"started"`), journalUpdateInvalid},
		{"duplicate_time", "", openerWith(`,"update_id":"a","at":"2026-01-02T03:04:05Z"`), journalUpdateInvalid},
		{"missing_operation", "", strings.Replace(open, `"operation":"update",`, "", 1), journalUpdateInvalid},
		{"null_operation", "", strings.Replace(open, `"operation":"update"`, `"operation":null`, 1), journalUpdateInvalid},
		{"unknown_operation", "", strings.Replace(open, `"operation":"update"`, `"operation":"future"`, 1), journalUpdateInvalid},
		{"missing_step", "", strings.Replace(open, `"step":"operation",`, "", 1), journalUpdateInvalid},
		{"null_step", "", strings.Replace(open, `"step":"operation"`, `"step":null`, 1), journalUpdateInvalid},
		{"missing_state", "", strings.Replace(open, `"state":"started",`, "", 1), journalUpdateInvalid},
		{"null_state", "", strings.Replace(open, `"state":"started"`, `"state":null`, 1), journalUpdateInvalid},
		{"wrong_state", "", strings.Replace(open, `"state":"started"`, `"state":"finished"`, 1), journalUpdateInvalid},
		{"missing_time", "", strings.Replace(open, `"at":"`+journalUpdateTestTime+`",`, "", 1), journalUpdateInvalid},
		{"null_time", "", strings.Replace(open, `"`+journalUpdateTestTime+`"`, "null", 1), journalUpdateInvalid},
		{"zero_time", "", strings.Replace(open, journalUpdateTestTime, "0001-01-01T00:00:00Z", 1), journalUpdateInvalid},
		{"invalid_time", "", strings.Replace(open, journalUpdateTestTime, "yesterday", 1), journalUpdateInvalid},
		{"extra_key", "", openerWith(`,"update_id":"a","extra":0`), journalUpdateInvalid},
		{"cause", open, journalUpdateTestLine("update", "prepared", "done", `,"cause":""`), journalUpdateInvalid},
		{"trailing_value", closed, strings.TrimSuffix(open, "\n") + " null\n", journalUpdateInvalid},
		{"trailing_nul", closed, strings.TrimSuffix(open, "\n") + "\x00\n", journalUpdateInvalid},
		{"broken_committed_record", closed, `{"operation":"update",` + "\n", journalUpdateInvalid},
		{"oversized_record", "", strings.TrimSuffix(open, "\n") + strings.Repeat(" ", 64*1024) + "\n", "cannot read local cell journal; manual recovery required"},
		{"isolated_prepared", "", prepared, journalUpdateInvalid},
		{"orphan_after_closed", closed, prepared, journalUpdateInvalid},
		{"isolated_close", "", journalUpdateTestStep("operation", "done"), journalUpdateInvalid},
		{"isolated_revert_stop", "", journalUpdateTestStep("revert_stop", "failed"), journalUpdateInvalid},
		{"wrong_step", open, journalUpdateTestStep("copy", "started"), journalUpdateInvalid},
		{"missing_prepared", open, requested, journalUpdateInvalid},
		{"skipped_state", open + prepared, acknowledged, journalUpdateInvalid},
		{"backward_state", open + prepared + requested, prepared, journalUpdateInvalid},
		{"lost_acknowledgement_cannot_drain", open + prepared + requested + acknowledged + requested, journalUpdateTestStep("quiesced", "started"), journalUpdateInvalid},
		{"opener_inside_legacy", oldOpen, open, journalUpdateInvalid},
		{"step_inside_legacy", oldOpen, prepared, journalUpdateInvalid},
		{"legacy_opener_inside_update", open, oldOpen, overlap},
		{"legacy_step_inside_update", open, journalUpdateTestLine("start", "postgres", "done", ""), journalUpdateMismatch},
		{"second_update_opener", open, journalUpdateTestOpen("other"), overlap},
		{"malformed_second_opener", open, openerWith(`,"update_id":null`), journalUpdateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			progress, err := parseJournalFile(strings.NewReader(row.prefix + row.line))
			if err == nil && row.name == "legacy_id" {
				t.Fatal("unexpected accepted legacy field")
			}
			if err == nil || err.Error() != row.message || progress.tornTail {
				t.Fatal("malformed record did not return the exact committed-record refusal")
			}
			if progress.durableBytes != int64(len(row.prefix)) {
				t.Fatalf("incorrect valid prefix length: got %d, want %d", progress.durableBytes, len(row.prefix))
			}
			if row.name == "cause" {
				c, _ := unitCell(t)
				repairSeed(t, c, row.prefix+row.line)
				if _, err := c.readUpdateJournal(); err != nil {
					t.Fatal("private reader lost its historical optional field behavior")
				}
			}
		})
	}
}

func TestJournalUpdateTails(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	closed := journalUpdateTestClosed()
	old := journalUpdateTestLine("stop", "operation", "started", "") + journalUpdateTestLine("stop", "operation", "done", "")
	for _, row := range []struct {
		name, prefix, suffix, pending, step, wantError string
		torn, contentOK                                bool
	}{
		{"partial_opener", old, open[:len(open)-8], "", "", "", true, false},
		{"undelimited_opener", old, strings.TrimSuffix(open, "\n"), "", "", "", true, false},
		{"partial_step", open, `{"operation":"update","step":`, "update", "operation", "", true, false},
		{"undelimited_step", open, strings.TrimSuffix(journalUpdateTestStep("prepared", "done"), "\n"), "update", "operation", "", true, false},
		{"zero_fill", open, strings.Repeat("\x00", 128*1024), "update", "operation", "", true, false},
		{"partial_with_zero_fill", open, "{" + strings.Repeat("\x00", 128*1024), "update", "operation", "", true, false},
		{"nonzero_after_padding", open, "{" + strings.Repeat("\x00", 128*1024) + "x", "update", "operation", journalUpdateInvalid, false, false},
		{"incomplete_close", open + journalUpdateTestStep("prepared", "done"), `{"operation":"update","step":"operation"`, "update", "prepared", "", true, false},
		{"closed_update_zero_fill", closed, strings.Repeat("\x00", 64), "", "", "", true, true},
		{"invalid_committed_suffix", open, "{,}\n", "update", "operation", journalUpdateInvalid, false, false},
		{"invalid_uncommitted_suffix", open, "{,}", "update", "operation", journalUpdateInvalid, false, false},
		{"checkpoint_leftover", journalUpdateTestLine("checkpoint", "operation", "started", ""), "", "checkpoint", "operation", "", false, true},
		{"checkpoint_leftover_after_update", closed + journalUpdateTestLine("checkpoint", "operation", "started", ""), "", "checkpoint", "operation", "", false, true},
		{"legacy_aliases_after_update", closed + `{"operation":"stop","Operation":"start","STEP":"operation","STATE":"started","AT":"2026-01-02T03:04:05Z","cause":null}` + "\n", "", "start", "operation", "", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			repairSeed(t, c, row.prefix+row.suffix)
			shipped, err := c.readJournal(t.Context())
			if row.wantError != "" {
				if err == nil || err.Error() != row.wantError {
					t.Fatal("corrupt suffix did not return the fixed refusal")
				}
			} else if err != nil {
				t.Fatal("shipped reader refused valid journal evidence")
			}
			assertJournalUpdateProgress(t, shipped, row.pending, row.step, len(row.prefix), row.torn, row.contentOK)
			if row.wantError == "" {
				private, err := c.readUpdateJournal()
				if err != nil || private.durableBytes != shipped.durableBytes || private.tornTail != shipped.tornTail ||
					!reflect.DeepEqual(private.pending, shipped.pending) || !reflect.DeepEqual(private.done, shipped.done) {
					t.Fatal("private and shipped readers disagree on the durable cut")
				}
			}
		})
	}
	t.Run("ordinary_repair_discards_torn_opener", func(t *testing.T) {
		c, _ := unitCell(t)
		repairSeed(t, c, old+strings.TrimSuffix(open, "\n"))
		if err := c.Repair(t.Context()); err != nil {
			t.Fatal("ordinary repair refused a torn opener without a durable update")
		}
		if string(retainedRead(t, c, repairLog)) != old {
			t.Fatal("ordinary repair did not discard just the torn suffix")
		}
	})
	t.Run("partial_stream_read_failure", func(t *testing.T) {
		input := io.MultiReader(strings.NewReader(open+"{"), journalUpdateReadError{})
		progress, err := parseJournalFile(input)
		if err == nil || err.Error() != "cannot read local cell journal; manual recovery required" {
			t.Fatal("partial stream error was hidden")
		}
		assertJournalUpdateProgress(t, progress, "update", "operation", len(open), false, false)
	})
}

type journalUpdateReadError struct{}

func (journalUpdateReadError) Read([]byte) (int, error) { return 0, os.ErrInvalid }

func TestJournalUpdateSettlement(t *testing.T) {
	for _, row := range []struct{ name, failure string }{
		{"successful", ""},
		{"file_sync", "file"},
		{"directory_sync", "journal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, _ := lifecycleWriterFixture(t, "stop", Binaries{})
			c := f.cell
			prefix := journalUpdateTestOpen(journalUpdateTestID)
			repairSeed(t, c, prefix)
			before := admissionSnapshot(t, c)
			trace := traceBarrier(t, c)
			trace.fail = row.failure
			err := c.stopServiceChildren(t.Context())
			if runtime.GOOS == "windows" && row.failure == "journal" {
				journalUpdateWindowsDirectorySync(t, trace, err)
			} else if row.failure == "" && err != nil {
				t.Fatal("protective stop refused settled prefix")
			} else if row.failure != "" && !errors.Is(err, errSyncLifecycleJournal) {
				t.Fatal("missing barrier on forced sync error")
			}
			if len(trace.events) == 0 || trace.events[0] != "file" || trace.prefixSize != int64(len(prefix)) {
				t.Fatal("protective stop did not settle the observed prefix")
			}
			if !reflect.DeepEqual(admissionSnapshot(t, c), before) {
				t.Fatal("protective settlement wrote lifecycle state")
			}
		})
	}
}

type journalUpdateHistory struct {
	name, journal, fence, pending string
}

func journalUpdateHistories() []journalUpdateHistory {
	open := journalUpdateTestPrefix(2)
	closed := journalUpdateTestClosed()
	return []journalUpdateHistory{
		{name: "open", journal: open, pending: "update"},
		{name: "open_torn", journal: open + `{"operation":"update",`, pending: "update"},
		{name: "open_fenced", journal: open, fence: journalUpdateTestID, pending: "update"},
		{name: "open_distinct_fence", journal: open, fence: "different_update", pending: "update"},
		{name: "closed", journal: closed},
		{name: "closed_fenced", journal: closed, fence: journalUpdateTestID},
		{name: "ordinary_pending", journal: journalUpdateTestLine("stop", "operation", "started", ""), pending: "stop"},
		{name: "ordinary_clean", journal: journalUpdateTestLine("stop", "operation", "started", "") + journalUpdateTestLine("stop", "operation", "done", "")},
		{name: "fence_only", fence: journalUpdateTestID},
	}
}

func (h journalUpdateHistory) plant(t *testing.T, c *Cell) {
	t.Helper()
	repairSeed(t, c, h.journal)
	if h.fence != "" {
		record := maintenanceFence{Generation: 1, OperationID: h.fence, Since: time.Now().UTC()}
		if writeAtomic(c.path("journal", "maintenance.json"), record, nil) != nil {
			t.Fatal("cannot seed fixture fence")
		}
	}
	if strings.Contains(h.journal, `"operation":"update"`) {
		for _, file := range []string{"update-fixture.intent.json", "update-fixture.json"} {
			if testWriteFile(c.path("journal", file), []byte("independent fixture record\n"), 0o600) != nil {
				t.Fatal("cannot seed independent fixture record")
			}
		}
	}
}

func journalUpdateSnapshotFields(t *testing.T, c *Cell) map[string]string {
	t.Helper()
	return journalUpdateSnapshotFieldsWithLock(t, c, nil)
}

func journalUpdateSnapshotFieldsWithLock(t *testing.T, c *Cell, held *operationLock) map[string]string {
	t.Helper()
	result := admissionSnapshot(t, c)
	operationPath := filepath.Join("run", "operation.lock")
	sawOperation := false
	for _, dir := range []string{"journal", "pg", "recovery", "run"} {
		err := filepath.WalkDir(c.path(dir), func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && path == c.path(dir) {
				return nil
			}
			if err != nil {
				return err
			}
			name, err := filepath.Rel(c.cfg.Root, path)
			if err != nil {
				return err
			}
			if held != nil && name == operationPath {
				if sawOperation || !entry.Type().IsRegular() {
					t.Fatal("invalid held operation lock snapshot entry")
				}
				result[name] = "bytes:" + string(journalUpdateReadHeldLock(t, path, held))
				sawOperation = true
			} else if entry.IsDir() {
				result[name] = "directory"
			} else if entry.Type().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				result[name] = "bytes:" + string(data)
			} else {
				return fs.ErrInvalid
			}
			return nil
		})
		if err != nil {
			t.Fatal("cannot snapshot fixture state")
		}
	}
	if held != nil && !sawOperation {
		t.Fatal("held operation lock missing from snapshot")
	}
	return result
}

func journalUpdateReadHeldLock(t *testing.T, path string, held *operationLock) []byte {
	t.Helper()
	// acquireLock stores the stable owner first and the operation lock second.
	if held == nil || len(held.files) != 2 || held.files[0] == nil || held.files[1] == nil {
		t.Fatal("incomplete held lock pair")
	}
	owner, operation := held.files[0], held.files[1]
	ownerInfo, err := owner.Stat()
	if err != nil || !ownerInfo.Mode().IsRegular() {
		t.Fatal("cannot verify held owner lock handle")
	}
	operationInfo, err := operation.Stat()
	if err != nil || !operationInfo.Mode().IsRegular() {
		t.Fatal("cannot verify held operation lock handle")
	}
	if os.SameFile(ownerInfo, operationInfo) {
		t.Fatal("ambiguous held lock pair")
	}
	listed, err := os.Lstat(path)
	if err != nil || !listed.Mode().IsRegular() {
		t.Fatal("cannot verify held operation lock path")
	}
	if !os.SameFile(listed, operationInfo) || os.SameFile(listed, ownerInfo) || listed.Size() != operationInfo.Size() {
		t.Fatal("held operation lock identity mismatch")
	}
	data := make([]byte, listed.Size())
	if n, err := operation.ReadAt(data, 0); n != len(data) || err != nil {
		t.Fatal("cannot read complete held operation lock")
	}
	after, err := operation.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(after, operationInfo) || after.Size() != listed.Size() {
		t.Fatal("held operation lock handle changed during snapshot")
	}
	current, err := os.Lstat(path)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(after, current) || current.Size() != after.Size() {
		t.Fatal("held operation lock path changed during snapshot")
	}
	return data
}

func journalUpdateAssertSnapshot(t *testing.T, c *Cell, before map[string]string, allowed ...string) {
	t.Helper()
	journalUpdateAssertSnapshotWithLock(t, c, before, nil, allowed...)
}

func journalUpdateAssertSnapshotWithLock(t *testing.T, c *Cell, before map[string]string, held *operationLock, allowed ...string) {
	t.Helper()
	after := journalUpdateSnapshotFieldsWithLock(t, c, held)
	before = maps.Clone(before)
	for _, path := range allowed {
		delete(before, path)
		delete(after, path)
		if path == repairLog {
			// The admission snapshot and the directory walk name this same file.
			delete(before, filepath.FromSlash(repairLog))
			delete(after, filepath.FromSlash(repairLog))
		}
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("journal, manifest, descriptor or fixture data changed")
	}
}

func journalUpdateAssertWindowsDrainSnapshot(t *testing.T, c *Cell, before map[string]string, drained []string, allowed ...string) {
	t.Helper()
	expected := maps.Clone(before)
	for _, component := range drained {
		path := filepath.Join("run", component+".json")
		if !strings.HasPrefix(expected[path], "bytes:") {
			t.Fatal("owned component run record was missing before drain")
		}
		delete(expected, path)
	}
	journalUpdateAssertSnapshot(t, c, expected, allowed...)
}

func journalUpdateAssertError(t *testing.T, got, want error) {
	t.Helper()
	if got != want {
		t.Errorf("unexpected local cell result: got %v, want %v", got, want)
	}
}

func journalUpdateCheckDry(t *testing.T, c *Cell, admit func() error, fenced bool, want error) {
	t.Helper()
	called := false
	err := c.refuseBeforeLockNames(t.Context(), func() error {
		called = true
		return admit()
	})
	if called == fenced {
		t.Fatal("dry admission did not honor the existing fence split")
	}
	journalUpdateAssertError(t, err, want)
}

func journalUpdateSeedLock(t *testing.T, c *Cell) {
	t.Helper()
	held, err := c.own(t.Context(), false)
	if err != nil || held.Close() != nil {
		t.Fatal("cannot seed fixture operation lock")
	}
}

func TestJournalUpdateAdmission(t *testing.T) {
	for _, owner := range []string{"start", "repair", "checkpoint", "checkpoint_dry", "delete", "delete_dry", "checkpoint_repair", "reinstall"} {
		t.Run(owner, func(t *testing.T) {
			for _, history := range journalUpdateHistories() {
				t.Run(history.name, func(t *testing.T) {
					var c *Cell
					var run func() error
					var dryAdmit func() error
					var pendingError error
					switch owner {
					case "start":
						f := newAdmissionFixture(t, "StartLegacy")
						c, run = f.cell, func() error { return f.run(t.Context()) }
						pendingError = errJournalInterrupted
					case "repair":
						c, _ = unitCell(t)
						run = func() error { return c.Repair(t.Context()) }
					case "checkpoint", "checkpoint_dry":
						f, _ := checkpointFixture(t, "legacy", false)
						c = f.cell
						options := CheckpointOptions{InstallationID: f.manifest.InstallationID}
						run = func() error { return c.Checkpoint(t.Context(), options) }
						pendingError = errCheckpointState
						if owner == "checkpoint_dry" {
							dryAdmit = func() error { return c.admitCheckpointDry(t.Context(), options) }
						}
					case "delete", "delete_dry":
						f, _ := barrierFixture(t, "delete")
						c = f.cell
						options := DeleteCheckpointOptions{CheckpointID: locklessTarget}
						run = func() error { return c.DeleteCheckpoint(t.Context(), options) }
						pendingError = errCheckpointState
						if owner == "delete_dry" {
							dryAdmit = func() error { return c.admitDeleteCheckpoint(t.Context(), options) }
						}
					case "checkpoint_repair":
						f, _ := checkpointFixture(t, "legacy", false)
						c = f.cell
						run = func() error {
							status, err := c.RepairCheckpointJournal(t.Context())
							if err == nil && status != CheckpointJournalClean {
								t.Fatal("checkpoint journal repair did not report a clean stream")
							}
							return err
						}
						pendingError = errCheckpointState
					case "reinstall":
						f, _ := reinstallFixture(t, "legacy", false)
						c = f.cell
						run = func() error { return c.Reinstall(t.Context(), reinstallOptions(f)) }
						pendingError = errReinstallState
					}
					history.plant(t, c)
					journalUpdateSeedLock(t, c)
					if dryAdmit != nil {
						// The stable lock permits a read-only decision before a new run lock.
						if err := os.Remove(c.path("run", "operation.lock")); err != nil {
							t.Fatal("cannot prepare first subordinate lock publication")
						}
					}
					var want error
					switch {
					case history.fence != "":
						want = errMaintenanceFenceActive
					case history.pending == "update" && (owner == "start" || owner == "repair"):
						want = errMaintenanceFenceActive
					case history.pending != "":
						want = pendingError
					}
					before := journalUpdateSnapshotFields(t, c)
					var writes *atomic.Int32
					if dryAdmit != nil {
						writes = journalUpdateDescriptorWrites(c)
						var wantDry error
						if history.fence == "" && history.pending != "" {
							wantDry = errCheckpointState
						}
						journalUpdateCheckDry(t, c, dryAdmit, history.fence != "", wantDry)
						journalUpdateAssertSnapshot(t, c, before)
						if writes.Load() != 0 {
							t.Fatal("dry admission published a service descriptor")
						}
					}
					got := run()
					if owner == "repair" && history.pending == "update" && history.fence == "" && got != errMaintenanceFenceActive {
						t.Fatal("unfenced open Repair did not return bare sentinel")
					}
					if owner == "checkpoint" && history.pending == "update" && history.fence == "" && got != errCheckpointState {
						t.Fatal("unfenced checkpoint reaches a later boundary")
					}
					journalUpdateAssertError(t, got, want)
					if writes != nil {
						after := journalUpdateSnapshotFields(t, c)
						if writes.Load() != 0 || after["service/descriptor.json"] != before["service/descriptor.json"] {
							t.Fatal("actual admission changed or published a service descriptor")
						}
					}
					if want != nil {
						var coordination []string
						if dryAdmit != nil && history.fence != "" {
							if info, err := os.Lstat(c.path("run", "operation.lock")); err != nil || !info.Mode().IsRegular() {
								t.Fatal("fenced actual admission did not republish the subordinate lock")
							}
							coordination = append(coordination, filepath.Join("run", "operation.lock"))
						}
						journalUpdateAssertSnapshot(t, c, before, coordination...)
					} else {
						after := string(retainedRead(t, c, repairLog))
						if !strings.HasPrefix(after, history.journal) {
							t.Fatal("ordinary admission discarded committed history")
						}
					}
				})
			}
		})
	}
	t.Run("retained_cleanup_overlap", func(t *testing.T) {
		c, d := journalUpdateCleanupFixture(t)
		before := journalUpdateSnapshotFields(t, c)
		manifest, err := readManifest(t.Context(), c.cfg.Root)
		if err != nil {
			t.Fatal("cannot load cleanup manifest")
		}
		for _, row := range []struct {
			name  string
			run   func() error
			delta uint64
		}{
			{"read", func() error { _, err := c.readJournal(t.Context()); return err }, 0},
			{"repair", func() error { return c.Repair(t.Context()) }, 0},
			{"remove", func() error { return c.Remove(t.Context(), RemoveOptions{}) }, 2},
			{"repair_service", func() error { return c.RepairService(t.Context()) }, 1},
			{"inspect", func() error { _, err := c.Inspect(t.Context()); return err }, 0},
			{"reinstall", func() error {
				return c.Reinstall(t.Context(), ReinstallOptions{InstallationID: manifest.InstallationID})
			}, 0},
			{"delete", func() error {
				return c.DeleteCheckpoint(t.Context(), DeleteCheckpointOptions{CheckpointID: locklessTarget})
			}, 0},
		} {
			t.Run(row.name, func(t *testing.T) {
				err := row.run()
				if err == nil || err.Error() != journalUpdateMismatch {
					t.Fatal("cleanup overlap did not return the exact mismatch")
				}
				d.Revision += row.delta
				if row.delta > 0 {
					d.DesiredState = "stopped"
				}
				journalUpdateAssertDescriptor(t, c, d)
				journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
			})
		}
		t.Run("earlier_installed_checks", func(t *testing.T) {
			d.DesiredState = "running"
			if c.writeServiceDescriptor(d) != nil {
				t.Fatal("cannot prepare Start to reach its retained manifest check")
			}
			if err := c.Start(t.Context()); err == nil || err.Error() != "local cell installation is incomplete" {
				t.Fatal("Start crossed the retained manifest check")
			}
			opts := CheckpointOptions{InstallationID: manifest.InstallationID}
			journalUpdateAssertError(t, c.Checkpoint(t.Context(), opts), errCheckpointState)
			journalUpdateAssertDescriptor(t, c, d)
			journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
		})
	})
	t.Run("drills", func(t *testing.T) {
		histories := journalUpdateHistories()
		byName := make(map[string]journalUpdateHistory, len(histories))
		for _, history := range histories {
			byName[history.name] = history
		}
		for _, history := range histories {
			t.Run(history.name, func(t *testing.T) {
				for _, entry := range []struct {
					name    string
					pending error
					run     func(*testing.T, *Cell, drillRecord) error
				}{
					{"delete", drillRootError{reason: "journal_pending"}, func(_ *testing.T, c *Cell, drill drillRecord) error {
						return c.deleteDrillLocked(drill.DrillID)
					}},
					{"storage", drillStorageError{reason: "journal_pending"}, func(t *testing.T, c *Cell, drill drillRecord) error {
						_, err := c.admitDrillStorageLocked(t.Context(), drill.Binding.CheckpointID, 1<<30)
						return err
					}},
				} {
					t.Run(entry.name, func(t *testing.T) {
						run := func(history journalUpdateHistory) error {
							c, drill := drillRootFixture(t)
							drillRootPlant(t, c, drill.DrillID, drill)
							history.plant(t, c)
							held, err := c.own(t.Context(), false)
							if err != nil {
								t.Fatal("cannot acquire drill operation lock")
							}
							defer func() { _ = held.Close() }()
							before := journalUpdateSnapshotFieldsWithLock(t, c, held)
							err = entry.run(t, c, drill)
							if history.pending != "" {
								journalUpdateAssertSnapshotWithLock(t, c, before, held)
							}
							return err
						}
						got := run(history)
						if history.pending != "" {
							journalUpdateAssertError(t, got, entry.pending)
							return
						}
						if got == entry.pending {
							t.Fatal("drill treated ordinary history as pending")
						}
						switch history.name {
						case "closed":
							journalUpdateAssertError(t, got, run(byName["ordinary_clean"]))
						case "closed_fenced":
							journalUpdateAssertError(t, got, run(byName["fence_only"]))
						}
					})
				}
			})
		}
	})
	t.Run("service_first_publication", func(t *testing.T) {
		c, _ := unitCell(t)
		journalUpdateHistories()[0].plant(t, c)
		journalUpdateSeedLock(t, c)
		before := journalUpdateSnapshotFields(t, c)
		if runtime.GOOS == "linux" {
			t.Setenv("WITSELF_RUNTIME", "local")
			// Only Linux has an update that a first service could write over.
			host, err := os.Executable()
			if err != nil {
				t.Fatal("fixture executable unavailable")
			}
			descriptor := ServiceDescriptor{Adapter: "foreground", Payload: ServicePayload{Host: host, Args: []string{"run", "--root", c.cfg.Root}}}
			if err := c.PrepareService(t.Context(), descriptor); err != ErrUpdateOpen {
				t.Fatalf("first service publication beside an open update returned %v", err)
			}
			journalUpdateAssertSnapshot(t, c, before)
			return
		}
		d := prepareSupervisorTest(t, c)
		if d.DesiredState != "running" || d.Revision != 1 {
			t.Fatal("open journal changed initial service publication")
		}
		h, _, _, _, _ := supervisorTestHooks()
		h.start, h.stop = c.Start, c.stopServiceChildren
		s := newSupervisor(c, SupervisorPolicy{hooks: &h})
		if s.load(t.Context(), d) != nil {
			t.Fatal("cannot load the first service descriptor")
		}
		status, err := s.command(t.Context(), "start")
		if err != nil || status.State != "maintenance" || status.Reason != "local_maintenance_fence_active" {
			t.Fatal("unfenced service start did not retain ordinary intent and hold its child launch")
		}
		d.Revision++
		journalUpdateAssertDescriptor(t, c, d)
		journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
	})
	t.Run("start_probe_precedence", func(t *testing.T) {
		for _, row := range []struct{ name, journal, want string }{
			{"complete_open", journalUpdateTestOpen(journalUpdateTestID), "local_maintenance_fence_active"},
			{"committed_corruption", "{,}\n", journalUpdateInvalid},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := newAdmissionFixture(t, "StartLegacy")
				c := f.cell
				repairSeed(t, c, row.journal)
				if testWriteFile(c.path("run", "worker.json"), []byte("{}"), 0o600) != nil {
					t.Fatal("cannot prepare later process verification refusal")
				}
				before := journalUpdateSnapshotFields(t, c)
				if err := c.Start(t.Context()); err == nil || err.Error() != row.want {
					t.Fatal("start probe ran after process verification")
				}
				journalUpdateAssertSnapshot(t, c, before)
			})
		}
	})
}

func journalUpdateAssertDescriptor(t *testing.T, c *Cell, want ServiceDescriptor) {
	t.Helper()
	got, err := c.ServiceDescriptor()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("service descriptor did not preserve the required intent, revision and fault state")
	}
}

var (
	journalUpdateWindowsDirectorySync     func(*testing.T, *barrierTrace, error)
	journalUpdateWindowsChildEntry        func(*testing.T) bool
	journalUpdateOwnWindowsChild          func(*testing.T, *Cell, string, bool) journalUpdateChild
	journalUpdateWindowsHostedRemove      func(*testing.T, *testing.T, journalUpdateHistory, bool)
	journalUpdateWindowsAuthenticatedExit func(*testing.T, *testing.T, journalUpdateHistory)
)

func journalUpdateDescriptorWrites(c *Cell) *atomic.Int32 {
	writes := new(atomic.Int32)
	c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) {
		if stage == "descriptor" {
			writes.Add(1)
		}
	}
	return writes
}

func journalUpdateCleanupFixture(t *testing.T) (*Cell, ServiceDescriptor) {
	t.Helper()
	f := newAdmissionFixture(t, "RemoveRetain")
	c := f.cell
	d := prepareSupervisorTest(t, c)
	journalUpdatePlantCleanup(t, c, d)
	return c, d
}

func journalUpdatePlantCleanup(t *testing.T, c *Cell, d ServiceDescriptor) {
	t.Helper()
	c.cfg.Failpoint = func(operation, step string) error {
		if operation == "remove" && step == "cleanup_checkpoint" {
			return os.ErrInvalid
		}
		return nil
	}
	if err := c.Remove(t.Context(), RemoveOptions{}); err != errInterrupted {
		t.Fatal("cannot preserve the product-written cleanup manifest")
	}
	c.cfg.Failpoint = nil
	m, err := readManifest(t.Context(), c.cfg.Root)
	if err != nil || m.Cleanup == nil || !m.RemovalRetained {
		t.Fatal("fixture lacks the retained cleanup marker")
	}
	if c.writeServiceDescriptor(d) != nil {
		t.Fatal("cannot seed prior intent for cleanup fixture")
	}
	repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID))
}

func TestJournalUpdatePreservesIntent(t *testing.T) {
	rootOwner := t
	for _, intent := range []string{"running", "stopped", "maintenance"} {
		t.Run("repair_service_"+intent, func(t *testing.T) {
			for _, faulted := range []bool{false, true} {
				for _, history := range journalUpdateHistories() {
					name := fmt.Sprintf("%s_faulted=%t", history.name, faulted)
					t.Run(name, func(t *testing.T) {
						c, d := serviceMaintenanceCell(t, true)
						d.DesiredState, d.Faulted, d.RepairRevision, d.Revision = intent, faulted, 2, 5
						if c.writeServiceDescriptor(d) != nil {
							t.Fatal("cannot seed prior service intent and fault")
						}
						history.plant(t, c)
						before := journalUpdateSnapshotFields(t, c)
						writes := journalUpdateDescriptorWrites(c)
						held := history.fence != "" || history.pending == "update"
						err := c.RepairService(t.Context())
						d.DesiredState = "stopped"
						d.Revision++
						if held {
							journalUpdateAssertError(t, err, errMaintenanceFenceActive)
							journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
							if writes.Load() != 1 {
								t.Fatal("held repair published an extra descriptor write")
							}
						} else {
							journalUpdateAssertError(t, err, nil)
							d.Faulted = false
							d.Revision++
							d.RepairRevision++
							if writes.Load() != 2 {
								t.Fatal("eligible repair published a different number of descriptor writes")
							}
						}
						journalUpdateAssertDescriptor(t, c, d)
					})
				}
			}
		})
	}
	for _, purge := range []bool{false, true} {
		for _, hosted := range []bool{false, true} {
			name := fmt.Sprintf("remove_purge=%t_hosted=%t", purge, hosted)
			t.Run(name, func(t *testing.T) {
				for _, history := range journalUpdateHistories() {
					t.Run(history.name, func(t *testing.T) {
						if hosted && runtime.GOOS == "windows" {
							journalUpdateWindowsHostedRemove(t, rootOwner, history, purge)
							return
						}
						var c *Cell
						var d ServiceDescriptor
						var hostDone <-chan error
						var writes *atomic.Int32
						ctx := t.Context()
						if hosted {
							c, d = journalUpdateServiceCell(t, rootOwner)
							writes = journalUpdateDescriptorWrites(c)
							hooks, _, _, _, _ := supervisorTestHooks()
							hooks.stop = c.stopServiceChildren
							ctx, _, hostDone = journalUpdateRunHost(t, c, &hooks)
							status, err := journalUpdateObserve(ctx, c, "running")
							if err != nil || !status.Healthy {
								t.Fatal("host fixture did not reach running")
							}
						} else {
							f := newAdmissionFixture(t, "RemoveRetain")
							c = f.cell
							d = prepareSupervisorTest(t, c)
							writes = journalUpdateDescriptorWrites(c)
						}
						history.plant(t, c)
						before := journalUpdateSnapshotFields(t, c)
						startedWrites, priorRevision := writes.Load(), d.Revision
						err := c.Remove(ctx, RemoveOptions{Purge: purge})
						d.DesiredState = "stopped"
						switch {
						case history.fence != "":
							journalUpdateAssertError(t, err, errMaintenanceFenceActive)
							d.Revision++
						case history.pending == "update":
							journalUpdateAssertError(t, err, errMaintenanceFenceActive)
							d.Revision += 2
						case history.pending == "stop" && hosted:
							if !errors.Is(err, ErrServiceControlRefused) {
								t.Fatal("host accepted ordinary interrupted drain")
							}
							d.Revision++
						case history.pending == "stop":
							journalUpdateAssertError(t, err, errJournalInterrupted)
							d.Revision += 2
						default:
							journalUpdateAssertError(t, err, nil)
							d.Revision += 2
							// Successful hosted predrain is an ordinary stop once the
							// update is closed. Its own journal records precede removal.
						}
						if err == nil && purge {
							var retained ServiceDescriptor
							if readJSON(t.Context(), c.path("service", "descriptor.json"), &retained) != nil || !reflect.DeepEqual(retained, d) {
								t.Fatal("purge changed the prior service metadata")
							}
						} else {
							journalUpdateAssertDescriptor(t, c, d)
						}
						if int64(writes.Load()-startedWrites) != int64(d.Revision-priorRevision) {
							t.Fatal("Remove published an extra descriptor write")
						}
						if hosted && history.pending != "stop" {
							select {
							case hostErr := <-hostDone:
								journalUpdateAssertError(t, hostErr, nil)
							case <-ctx.Done():
								t.Fatal("Remove returned before observed host exit")
							}
							if held, err := c.serviceHostLeaseHeld(ctx); err != nil || held {
								t.Fatal("successful exit left host lease held")
							}
						}
						if err != nil {
							allowed := []string{"service/descriptor.json"}
							if hosted && history.fence != "" && history.pending == "" {
								allowed = append(allowed, repairLog, "manifest.json")
								if !strings.Contains(string(retainedRead(t, c, repairLog)), `"operation":"stop"`) {
									t.Fatal("ordinary fenced host drain did not write stop metadata")
								}
							}
							journalUpdateAssertSnapshot(t, c, before, allowed...)
						}
					})
				}
			})
		}
	}
}

func journalUpdateServiceCell(t, rootOwner *testing.T) (*Cell, ServiceDescriptor) {
	t.Helper()
	// Keep the filesystem socket below the Unix address length bound even
	// when the caller's temporary parent is deeply nested.
	saved, had := os.LookupEnv("TMPDIR")
	t.Setenv("TMPDIR", "/tmp")
	root := testPrivateRoot(rootOwner)
	if had {
		t.Setenv("TMPDIR", saved)
	} else if os.Unsetenv("TMPDIR") != nil {
		t.Fatal("cannot restore fixture temporary directory override")
	}
	_, manifest := unitCell(t)
	c, err := New(Config{Root: root, Timeout: 4 * time.Second})
	if err != nil || c.layout() != nil || writeAtomic(c.path("manifest.json"), manifest, nil) != nil {
		t.Fatal("cannot initialize private service fixture")
	}
	return c, prepareSupervisorTest(t, c)
}

func journalUpdateRunHost(t *testing.T, c *Cell, hooks *supervisorHooks) (context.Context, context.CancelFunc, <-chan error) {
	t.Helper()
	if hooks.ticks == nil {
		hooks.ticks = make(chan time.Time)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := StartJoinedTestRunForTest(t, cancel, 15*time.Second, func() error {
		return c.Run(ctx, SupervisorPolicy{hooks: hooks, ShutdownTimeout: c.cfg.Timeout})
	})
	return ctx, cancel, done
}

func journalUpdateObserve(ctx context.Context, c *Cell, state string) (ServiceStatus, error) {
	for ctx.Err() == nil {
		status, err := c.Control(ctx, "observe")
		if err == nil && !status.WorkInFlight && status.State == state {
			return status, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Millisecond):
		}
	}
	return ServiceStatus{}, ctx.Err()
}

func TestJournalUpdateSupervisor(t *testing.T) {
	if runtime.GOOS == "windows" && journalUpdateWindowsChildEntry(t) {
		return
	}
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[len(os.Args)-1], "journal-fixture-child-") {
		if os.Args[len(os.Args)-1] == "journal-fixture-child-ignore" {
			signal.Ignore(syscall.SIGTERM)
		}
		_, _ = fmt.Fprintln(os.Stdout, "fixture ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	rootOwner := t
	for _, history := range journalUpdateHistories()[:2] {
		t.Run("startup_"+history.name, func(t *testing.T) {
			c, d := journalUpdateServiceCell(t, rootOwner)
			history.plant(t, c)
			before := journalUpdateSnapshotFields(t, c)
			h, _, starts, stops, _ := supervisorTestHooks()
			ticks, repairs := make(chan time.Time), make(chan error, 8)
			// On Linux the open line already stops the boot reconciliation, before Repair.
			holds := repairs
			if runtime.GOOS == "linux" {
				holds = make(chan error, 8)
			}
			h.ticks = ticks
			h.reconcile = func(ctx context.Context) error {
				err := c.reconcileServiceBoot(ctx)
				if err != nil {
					holds <- err
				}
				return err
			}
			h.repair = func(ctx context.Context) error {
				err := c.Repair(ctx)
				repairs <- err
				return err
			}
			h.stop = func(ctx context.Context) error {
				*stops++
				return c.stopServiceChildren(ctx)
			}
			ctx, cancel, done := journalUpdateRunHost(t, c, &h)
			awaitHold := func() {
				t.Helper()
				select {
				case err := <-holds:
					if err != errMaintenanceFenceActive {
						t.Fatal("startup did not return the bare maintenance refusal")
					}
				case <-ctx.Done():
					t.Fatal("startup did not reach the open update")
				}
			}
			awaitBusy := func() {
				t.Helper()
				status, err := journalUpdateObserve(ctx, c, "busy")
				if err != nil || status.Reason != "service_operation_in_progress" || status.Healthy {
					t.Fatal("unfinished startup did not project busy")
				}
			}
			awaitHold()
			awaitHold()
			awaitBusy()
			for range 3 {
				select {
				case ticks <- time.Now():
				case <-ctx.Done():
					t.Fatal("host did not receive controlled tick")
				}
				awaitHold()
				awaitBusy()
			}
			if state, err := c.serviceHostLeaseHeld(ctx); err != nil || !state {
				t.Fatal("startup hold released its host lease")
			}
			if _, err := os.Lstat(c.path("service", "supervisor.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("startup hold published a supervisor restart budget")
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("ordinary cancellation did not finish protective shutdown: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("ordinary cancellation exceeded shutdown budget")
			}
			select {
			case err := <-repairs:
				if err != errMaintenanceFenceActive {
					t.Fatal("shutdown Repair did not preserve the open operation")
				}
			default:
				t.Fatal("shutdown omitted Repair observation")
			}
			if *starts != 0 || *stops != 1 || len(repairs) != 0 || len(holds) != 0 {
				t.Fatal("startup advanced phases or repeated work outside controlled ticks")
			}
			journalUpdateAssertDescriptor(t, c, d)
			journalUpdateAssertSnapshot(t, c, before)
		})
		t.Run("steady_"+history.name, func(t *testing.T) {
			f := newServiceMaintenanceHostFixture(t)
			history.plant(t, f.cell)
			before := serviceMaintenanceHostSeed(t, f, "backoff_due")
			bytesBefore := retainedRead(t, f.cell, "service/supervisor.json")
			snapshot := journalUpdateSnapshotFields(t, f.cell)
			starts := 0
			f.s.hooks.start = func(ctx context.Context) error {
				starts++
				var provisional supervisorRecord
				if readJSON(ctx, f.cell.path("service", "supervisor.json"), &provisional) != nil ||
					provisional.Attempts != before.Attempts+1 {
					t.Fatal("fixture did not observe the provisional startup write")
				}
				return f.cell.Start(ctx)
			}
			f.s.hooks.stop = f.cell.stopServiceChildren
			for range 3 {
				err := f.s.tick(t.Context())
				status := f.s.projectedStatus()
				if err != nil || !reflect.DeepEqual(f.s.record, before) ||
					string(retainedRead(t, f.cell, "service/supervisor.json")) != string(bytesBefore) {
					t.Fatal("provisional start charged instead of restored")
				}
				if status.State != "maintenance" || status.Reason != "local_maintenance_fence_active" || status.Healthy {
					t.Fatal("steady hold did not project maintenance")
				}
			}
			if starts != 3 || *f.healths != 0 {
				t.Fatal("steady fixture bypassed actual Start or probed its children")
			}
			journalUpdateAssertDescriptor(t, f.cell, f.d)
			journalUpdateAssertSnapshot(t, f.cell, snapshot)
		})
	}
	for _, opensInProbe := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost_child_opens_in_probe=%t", opensInProbe), func(t *testing.T) {
			f := newServiceMaintenanceHostFixture(t)
			c := f.cell
			worker := journalUpdateOwnChild(t, c, "worker", false)
			survivor := journalUpdateOwnChild(t, c, "server", false)
			open := journalUpdateHistories()[0]
			if !opensInProbe {
				open.plant(t, c)
			}
			before := serviceMaintenanceHostSeed(t, f, "running")
			healthCalls := 0
			f.s.hooks.health = func(ctx context.Context) error {
				healthCalls++
				if worker.input.Close() != nil {
					t.Fatal("cannot end the fixture worker")
				}
				journalUpdateAwaitChild(t, worker)
				state, err := c.processState(ctx, "worker")
				if err != nil || state.Alive || state.PID != worker.pid {
					t.Fatal("health observation did not see the lost owned worker")
				}
				if opensInProbe {
					open.plant(t, c)
				}
				return errors.New("fixture worker exited")
			}
			f.s.hooks.stop, f.s.hooks.start = c.stopServiceChildren, c.Start
			if err := f.s.tick(t.Context()); err != nil {
				t.Fatalf("cannot settle the observed child loss: %v", err)
			}
			journalUpdateAwaitChild(t, survivor)
			if len(f.s.record.Failures) != len(before.Failures)+1 || healthCalls != 1 || f.s.running {
				t.Fatal("unfenced child loss did not charge exactly one observed failure")
			}
			charged := f.s.record
			*f.now = charged.NextStart
			if err := f.s.tick(t.Context()); err != nil || !reflect.DeepEqual(f.s.record, charged) {
				t.Fatal("an open update added a charge after the observed child loss")
			}
			if string(retainedRead(t, c, repairLog)) != open.journal {
				t.Fatal("child cleanup changed the open operation")
			}
			journalUpdateAssertDescriptor(t, c, f.d)
		})
	}
}

type journalUpdateChild struct {
	pid   int
	input io.WriteCloser
	done  <-chan struct{}
}

func journalUpdateOwnChild(t *testing.T, c *Cell, component string, ignoresStop bool) journalUpdateChild {
	t.Helper()
	if runtime.GOOS == "windows" {
		return journalUpdateOwnWindowsChild(t, c, component, ignoresStop)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("fixture executable unavailable")
	}
	mode := "journal-fixture-child-stop"
	if ignoresStop {
		mode = "journal-fixture-child-ignore"
	}
	process := exec.Command(executable, "-test.run=^TestJournalUpdateSupervisor$", "--", mode)
	input, err := process.StdinPipe()
	if err != nil {
		t.Fatal("cannot open fixture child input")
	}
	output, err := process.StdoutPipe()
	if err != nil || process.Start() != nil {
		_ = input.Close()
		t.Fatal("cannot start private fixture child")
	}
	ready, done := make(chan bool, 1), make(chan struct{})
	go func() {
		line, err := bufio.NewReader(output).ReadString('\n')
		ready <- err == nil && line == "fixture ready\n"
		_ = process.Wait()
		close(done)
	}()
	child := journalUpdateChild{pid: process.Process.Pid, input: input, done: done}
	t.Cleanup(func() {
		_ = child.input.Close()
		_ = process.Process.Kill()
		journalUpdateAwaitChild(t, child)
	})
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("fixture child did not publish its readiness")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("fixture child readiness timed out")
	}
	identity, alive, err := processIdentity(child.pid)
	record := ProcessRecord{PID: child.pid, StartTime: identity, Root: c.cfg.Root, Component: component}
	if err != nil || !alive || identity == "" || writeAtomic(c.path("run", component+".json"), record, nil) != nil {
		t.Fatal("cannot prove ownership of fixture child")
	}
	return child
}

func journalUpdateAwaitChild(t *testing.T, child journalUpdateChild) {
	t.Helper()
	select {
	case <-child.done:
	case <-time.After(10 * time.Second):
		t.Fatal("fixture child did not exit")
	}
}

func TestJournalUpdateDrainFailures(t *testing.T) {
	for _, reason := range []string{"unmatched_pid", "lock_contention", "prefix_sync_failure", "cancelled", "failed_drain", "fault_propagation", "corrupt_record"} {
		t.Run(reason, func(t *testing.T) {
			c, d := serviceMaintenanceCell(t, true)
			journalUpdateHistories()[0].plant(t, c)
			worker := journalUpdateOwnChild(t, c, "worker", reason == "cancelled" || reason == "failed_drain" || reason == "fault_propagation")
			c.cfg.Timeout = 150 * time.Millisecond
			drainRefusal := "local cell component stop deadline exceeded"
			cancelRefusal := drainRefusal
			if runtime.GOOS == "windows" {
				// Give the migration fixture its application budget to refuse force.
				c.cfg.Timeout = serviceAppShutdownTimeout + 5*time.Second
				drainRefusal = "localcell: service_shutdown_refused: shutdown:migration"
				cancelRefusal = "localcell: service_shutdown_refused: shutdown:deadline"
			}
			ctx := t.Context()
			call := c.stopServiceChildren
			var held *operationLock
			var want error
			var fixed string
			switch reason {
			case "unmatched_pid":
				record := ProcessRecord{PID: worker.pid, StartTime: "different_incarnation", Root: c.cfg.Root, Component: "worker"}
				if writeAtomic(c.path("run", "worker.json"), record, nil) != nil {
					t.Fatal("cannot seed unmatched process record")
				}
				call = c.Stop
				d.DesiredState = "stopped"
				d.Revision++
				fixed = "local cell process identity mismatch; refusing to signal"
			case "lock_contention":
				var err error
				held, err = c.own(ctx, false)
				if err != nil {
					t.Fatal("cannot acquire fixture contender")
				}
				defer func() { _ = held.Close() }()
				call, want = c.Stop, ErrLocked
			case "prefix_sync_failure":
				traceBarrier(t, c).fail = "file"
				want = errSyncLifecycleJournal
			case "cancelled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
				fixed = cancelRefusal
			case "failed_drain":
				fixed = drainRefusal
			case "fault_propagation":
				hooks, _, _, _, _ := supervisorTestHooks()
				hooks.health = func(context.Context) error { return errors.New("fixture child unhealthy") }
				drains := 0
				hooks.stop = func(ctx context.Context) error {
					drains++
					err := c.stopServiceChildren(ctx)
					if err == nil || err.Error() != drainRefusal {
						t.Fatal("supervisor did not receive the real drain failure")
					}
					return err
				}
				s := newSupervisor(c, SupervisorPolicy{hooks: &hooks})
				if s.load(ctx, d) != nil {
					t.Fatal("cannot load fault propagation fixture")
				}
				s.running = true
				call = func(ctx context.Context) error {
					err := s.step(ctx)
					if drains != 1 || s.status.Reason != "service_stop_refused" || len(s.record.Failures) != 0 {
						t.Fatal("supervisor lost the ordinary stop fault policy")
					}
					return err
				}
				d.Faulted = true
				d.Revision++
			case "corrupt_record":
				repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID)+"{,}\n")
				fixed = journalUpdateInvalid
			}
			before := journalUpdateSnapshotFieldsWithLock(t, c, held)
			err := call(ctx)
			if reason == "failed_drain" && err == nil {
				t.Fatal("failed drain reported success")
			}
			if fixed != "" {
				if err == nil || err.Error() != fixed {
					t.Fatalf("failed protective drain returned an unexpected result: %v", err)
				}
			} else {
				journalUpdateAssertError(t, err, want)
			}
			state, readErr := c.processState(t.Context(), "worker")
			if readErr != nil || !state.Alive || state.PID != worker.pid {
				t.Fatal("failed protective drain lost a survivor")
			}
			journalUpdateAssertDescriptor(t, c, d)
			journalUpdateAssertSnapshotWithLock(t, c, before, held, "service/descriptor.json")
		})
	}
	t.Run("rebound_file", func(t *testing.T) {
		if runtime.GOOS == "linux" {
			journalUpdateReboundStop(t)
			return
		}
		var c *Cell
		var worker journalUpdateChild
		if runtime.GOOS == "windows" {
			c, _ = serviceMaintenanceCell(t, true)
			worker = journalUpdateOwnChild(t, c, "worker", false)
		} else {
			c, _ = unitCell(t)
		}
		open := journalUpdateHistories()[0]
		open.plant(t, c)
		held, err := c.own(t.Context(), false)
		if err != nil {
			t.Fatal("cannot acquire the fixture operation lock")
		}
		defer func() { _ = held.Close() }()
		p, err := c.readJournal(t.Context())
		if err != nil || p.pending == nil || p.readFile == nil {
			t.Fatal("cannot retain validated journal identity")
		}
		if runtime.GOOS != "windows" {
			worker = journalUpdateOwnChild(t, c, "worker", false)
		}
		aside := c.path("journal", "original.jsonl")
		if os.Rename(c.path(repairLog), aside) != nil {
			t.Fatal("cannot rebind fixture journal")
		}
		repairSeed(t, c, open.journal)
		before := journalUpdateSnapshotFieldsWithLock(t, c, held)
		if c.syncLifecycleJournalPrefix(t.Context(), p) != errSyncLifecycleJournal {
			t.Fatal("protective settlement accepted a different file with the same bytes")
		}
		state, err := c.processState(t.Context(), "worker")
		if err != nil || !state.Alive || !state.Matches || state.PID != worker.pid {
			t.Fatal("refused settlement did not preserve the source identity")
		}
		journalUpdateAssertSnapshotWithLock(t, c, before, held)
	})
}

func journalUpdateReboundStop(t *testing.T) {
	t.Helper()
	c, _ := unitCell(t)
	journalUpdateSeedLock(t, c)
	history := journalUpdateHistories()[0]
	history.plant(t, c)
	worker := journalUpdateOwnChild(t, c, "worker", false)
	exited := journalUpdateOwnChild(t, c, "server", false)
	if exited.input.Close() != nil {
		t.Fatal("cannot end the fixture predecessor")
	}
	journalUpdateAwaitChild(t, exited)
	if privateDir(c.path("pg"), true) != nil ||
		testWriteFile(c.path("pg", "postmaster.pid"), fmt.Appendf(nil, "%d\n%s\n1\n", exited.pid, c.path("pg")), 0o600) != nil {
		t.Fatal("cannot seed stale fixture PID")
	}
	takePID, waitingPID, releasePID := barrierLease(t)
	takeManifest, waitingManifest, releaseManifest := barrierLease(t)
	if !takePID(c.path("pg", "postmaster.pid")) {
		t.Fatal("cannot establish the first reader rendezvous")
	}
	done := make(chan struct{})
	var stopErr error
	go func() {
		defer close(done)
		stopErr = c.stopServiceChildren(t.Context())
	}()
	t.Cleanup(func() {
		releaseManifest()
		releasePID()
		<-done
	})
	await := func(waiting func() bool) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if waiting() {
				return
			}
			select {
			case <-done:
				t.Fatal("protective stop returned before its reader rendezvous")
			case <-time.After(time.Millisecond):
			}
		}
		t.Fatal("protective stop did not reach the reader rendezvous")
	}
	await(waitingPID)
	if !takeManifest(c.path("manifest.json")) {
		t.Fatal("cannot establish the post-journal reader rendezvous")
	}
	releasePID()
	await(waitingManifest)
	if os.Rename(c.path(repairLog), c.path("journal", "original.jsonl")) != nil {
		t.Fatal("cannot rebind the parsed fixture file")
	}
	repairSeed(t, c, history.journal)
	releaseManifest()
	<-done
	if stopErr != errSyncLifecycleJournal {
		t.Fatalf("protective stop did not refuse a rebound journal: %v", stopErr)
	}
	state, err := c.processState(t.Context(), "worker")
	if err != nil || state.PID != worker.pid || !state.Alive || !state.Matches {
		t.Fatal("rebound journal led to a signal to the survivor")
	}
	if string(retainedRead(t, c, repairLog)) != history.journal ||
		string(retainedRead(t, c, "journal/original.jsonl")) != history.journal {
		t.Fatal("protective stop changed a journal during refused settlement")
	}
}

func journalUpdateAssertOrdinaryStop(t *testing.T, c *Cell, history journalUpdateHistory) {
	t.Helper()
	after := string(retainedRead(t, c, repairLog))
	suffix, ok := strings.CutPrefix(after, history.journal)
	if !ok || !strings.HasSuffix(suffix, "\n") {
		t.Fatal("ordinary stop did not append to the existing history")
	}
	lines := strings.Split(strings.TrimSuffix(suffix, "\n"), "\n")
	want := []struct{ step, state string }{
		{"operation", "started"}, {"stop", "started"}, {"stop", "done"}, {"operation", "done"},
	}
	if len(lines) != len(want) {
		t.Fatal("ordinary shutdown did not append exactly one stop operation")
	}
	for i, line := range lines {
		var entry journalEntry
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Operation != "stop" ||
			entry.Step != want[i].step || entry.State != want[i].state || entry.At.IsZero() {
			t.Fatal("ordinary shutdown did not publish the ordered stop records")
		}
	}
	manifest, err := readManifest(t.Context(), c.cfg.Root)
	if err != nil || manifest == nil || manifest.LastOperation != "stop" {
		t.Fatal("ordinary shutdown did not finish with stop in the manifest")
	}
}

func journalUpdateAssertOwnedChild(t *testing.T, c *Cell, component string, child journalUpdateChild) {
	t.Helper()
	state, err := c.processState(t.Context(), component)
	if err != nil || !state.Alive || !state.Matches || state.PID != child.pid {
		t.Fatal("shutdown did not preserve the owned survivor")
	}
}

func TestJournalUpdateShutdown(t *testing.T) {
	rootOwner := t
	for _, history := range journalUpdateHistories() {
		t.Run("authenticated_exit_"+history.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				journalUpdateWindowsAuthenticatedExit(t, rootOwner, history)
				return
			}
			c, d := journalUpdateServiceCell(t, rootOwner)
			writes := journalUpdateDescriptorWrites(c)
			h, _, _, _, _ := supervisorTestHooks()
			drains := make(chan error, 4)
			h.stop = func(ctx context.Context) error {
				err := c.stopServiceChildren(ctx)
				drains <- err
				return err
			}
			ctx, cancelHost, done := journalUpdateRunHost(t, c, &h)
			if _, err := journalUpdateObserve(ctx, c, "running"); err != nil {
				t.Fatal("host did not become ready for authenticated exit")
			}
			select {
			case err := <-drains:
				journalUpdateAssertError(t, err, nil)
			case <-ctx.Done():
				t.Fatal("startup stop did not return before the host deadline")
			}
			history.plant(t, c)
			worker := journalUpdateOwnChild(t, c, "worker", false)
			server := journalUpdateOwnChild(t, c, "server", false)
			before := journalUpdateSnapshotFields(t, c)
			if history.pending == "stop" {
				exitCtx, cancelExit := context.WithTimeout(ctx, 2*time.Second)
				_, err := c.ExitServiceHost(exitCtx)
				cancelExit()
				if err == nil {
					t.Fatal("ordinary pending operation allowed an authenticated exit")
				}
				refused, err := journalUpdateObserve(ctx, c, "faulted")
				if err != nil || refused.HostExit != "refused" || refused.Reason != "service_stop_refused" {
					t.Fatal("live host did not report its authenticated exit refusal")
				}
				select {
				case err := <-drains:
					journalUpdateAssertError(t, err, errJournalInterrupted)
				default:
					t.Fatal("authenticated exit refusal did not report its stop result")
				}
				d.Faulted = true
				d.Revision++
				journalUpdateAssertDescriptor(t, c, d)
				journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
				journalUpdateAssertOwnedChild(t, c, "worker", worker)
				journalUpdateAssertOwnedChild(t, c, "server", server)
				if writes.Load() != 1 || len(drains) != 0 {
					t.Fatal("refused authenticated exit published an extra fault or stop result")
				}
				cancelHost()
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case err := <-done:
					var failure *serviceFailure
					if !errors.As(err, &failure) || failure.site != "shutdown_stop" ||
						failure.cause != errJournalInterrupted || err.Error() != errJournalInterrupted.Error() {
						t.Fatal("host cancellation did not return the deferred stop refusal")
					}
				case <-timer.C:
					t.Fatal("host did not exit after cancellation")
				}
				select {
				case err := <-drains:
					journalUpdateAssertError(t, err, errJournalInterrupted)
				default:
					t.Fatal("host cancellation did not report the deferred stop result")
				}
				if writes.Load() != 1 || len(drains) != 0 {
					t.Fatal("deferred shutdown published an extra fault or stop result")
				}
				journalUpdateAssertDescriptor(t, c, d)
				journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
				journalUpdateAssertOwnedChild(t, c, "worker", worker)
				journalUpdateAssertOwnedChild(t, c, "server", server)
				return
			}
			exit, err := c.ExitServiceHost(ctx)
			if err != nil {
				t.Fatalf("protective hook failed authenticated exit: %v", err)
			}
			if exit.HostExit != "exited" {
				t.Fatal("authenticated exit did not report an observed host exit")
			}
			select {
			case err := <-done:
				journalUpdateAssertError(t, err, nil)
			case <-ctx.Done():
				t.Fatal("authenticated exit did not observe the actual host exit")
			}
			select {
			case err := <-drains:
				journalUpdateAssertError(t, err, nil)
			default:
				t.Fatal("authenticated exit did not report its stop result before returning")
			}
			if len(drains) != 0 {
				t.Fatal("authenticated exit ran another stop after delivery and drain")
			}
			journalUpdateAwaitChild(t, worker)
			journalUpdateAwaitChild(t, server)
			got, err := c.ServiceDescriptor()
			if err != nil || got.DesiredState != d.DesiredState {
				t.Fatal("host running intent changed")
			}
			journalUpdateAssertDescriptor(t, c, d)
			if writes.Load() != 0 {
				t.Fatal("authenticated exit published a service descriptor")
			}
			inspection, err := c.Inspect(t.Context())
			if err != nil {
				t.Fatal("inspection refused the exited fixture")
			}
			if history.pending == "update" {
				journalUpdateAssertSnapshot(t, c, before)
				if inspection.Interrupted == nil || *inspection.Interrupted != (Interruption{Operation: "update", Step: "prepared"}) {
					t.Fatal("inspection lost the interrupted prefix after exit")
				}
			} else {
				journalUpdateAssertOrdinaryStop(t, c, history)
				journalUpdateAssertSnapshot(t, c, before, repairLog, "manifest.json")
				if inspection.Interrupted != nil {
					t.Fatal("ordinary authenticated exit left an interrupted operation")
				}
			}
			if _, err := c.Status(t.Context()); err != nil {
				t.Fatal("status refused the exited fixture")
			}
		})
	}
	t.Run("before_delivery", func(t *testing.T) {
		f := newServiceMaintenanceHostFixture(t)
		history := journalUpdateHistories()[0]
		history.plant(t, f.cell)
		ctx := serviceMaintenanceHostExitContext(t, f.cell, f.d)
		if _, err := f.s.command(ctx, "exit-host"); err != nil {
			t.Fatal("host did not accept the valid exit envelope")
		}
		f.s.hooks.stop = func(ctx context.Context) error {
			*f.stops++
			return f.cell.stopServiceChildren(ctx)
		}
		before := journalUpdateSnapshotFields(t, f.cell)
		delivered := make(chan struct{})
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if f.s.finishHostExit(cancelled, delivered) || *f.stops != 0 {
			t.Fatal("undelivered acceptance began protective drain")
		}
		close(delivered)
		if !f.s.finishHostExit(ctx, delivered) || f.s.exitDrainResult != nil || *f.stops != 1 {
			t.Fatal("protective hook failed after authenticated delivery")
		}
		journalUpdateAssertSnapshot(t, f.cell, before)
	})
	t.Run("exit_lock_contention", func(t *testing.T) {
		f := newServiceMaintenanceHostFixture(t)
		journalUpdateHistories()[0].plant(t, f.cell)
		ctx := serviceMaintenanceHostExitContext(t, f.cell, f.d)
		if _, err := f.s.command(ctx, "exit-host"); err != nil {
			t.Fatal("host did not accept its exit envelope")
		}
		held, err := f.cell.own(ctx, false)
		if err != nil {
			t.Fatal("cannot establish exit drain contention")
		}
		defer func() { _ = held.Close() }()
		f.s.hooks.stop = func(ctx context.Context) error {
			*f.stops++
			err := f.cell.stopServiceChildren(ctx)
			if *f.stops == 1 {
				if !errors.Is(err, ErrLocked) || held.Close() != nil {
					t.Fatal("first drain did not preserve the contention boundary")
				}
			}
			return err
		}
		before := journalUpdateSnapshotFieldsWithLock(t, f.cell, held)
		delivered := make(chan struct{})
		close(delivered)
		if !f.s.finishHostExit(ctx, delivered) || f.s.exitDrainResult != nil || *f.stops != 2 {
			t.Fatal("protective exit did not retry exactly one busy drain")
		}
		journalUpdateAssertSnapshot(t, f.cell, before)
	})
	for _, reason := range []string{"explicit_stop", "desired_stopped", "faulted", "control_stop", "startup_stop", "unhealthy", "start_failure", "post_start_unhealthy"} {
		t.Run(reason, func(t *testing.T) {
			for _, history := range journalUpdateHistories() {
				t.Run(history.name, func(t *testing.T) {
					journalUpdateHookFixture(t, rootOwner, reason, history, false)
				})
			}
		})
	}
	t.Run("retained_cleanup_overlap", func(t *testing.T) {
		for _, reason := range []string{"explicit_stop", "desired_stopped", "faulted", "control_stop", "startup_stop", "unhealthy", "start_failure", "post_start_unhealthy", "authenticated_exit", "deferred"} {
			t.Run(reason, func(t *testing.T) {
				journalUpdateHookFixture(t, rootOwner, reason, journalUpdateHistory{}, true)
			})
		}
	})
}

func journalUpdateHookFixture(t, rootOwner *testing.T, reason string, history journalUpdateHistory, overlap bool) {
	t.Helper()
	var c *Cell
	var d ServiceDescriptor
	late := history.fence == "" && (reason == "startup_stop" || reason == "start_failure" || reason == "post_start_unhealthy")
	var cleanup []byte
	if overlap {
		if reason == "deferred" {
			c, d = journalUpdateServiceCell(t, rootOwner)
			journalUpdatePlantCleanup(t, c, d)
		} else {
			c, d = journalUpdateCleanupFixture(t)
		}
		if late {
			cleanup = retainedRead(t, c, "manifest.json")
			manifest, err := readManifest(t.Context(), c.cfg.Root)
			if err != nil || manifest.Cleanup == nil {
				t.Fatal("cannot prepare ordinary state before cleanup overlap")
			}
			manifest.Cleanup, manifest.RemovalRetained, manifest.LastOperation = nil, false, "start"
			if writeAtomic(c.path("manifest.json"), manifest, nil) != nil {
				t.Fatal("cannot prepare the fixture before the open operation")
			}
			repairSeed(t, c, "")
		}
	} else {
		c, d = serviceMaintenanceCell(t, true)
		if !late {
			history.plant(t, c)
		}
	}
	worker := journalUpdateOwnChild(t, c, "worker", false)
	before := journalUpdateSnapshotFields(t, c)
	plant := func() {
		if overlap {
			if testWriteFile(c.path("manifest.json"), cleanup, 0o600) != nil {
				t.Fatal("cannot publish the fixture cleanup marker")
			}
			repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID))
		} else {
			history.plant(t, c)
		}
		before = journalUpdateSnapshotFields(t, c)
	}
	h, _, starts, _, _ := supervisorTestHooks()
	healthCalls := 0
	h.health = func(context.Context) error {
		healthCalls++
		if reason == "post_start_unhealthy" {
			plant()
		}
		return errors.New("fixture child unhealthy")
	}
	if reason == "start_failure" {
		h.start = func(context.Context) error {
			*starts++
			plant()
			return errors.New("fixture startup failed")
		}
	}
	pending := history.pending == "stop"
	drains := 0
	h.stop = func(ctx context.Context) error {
		err := c.stopServiceChildren(ctx)
		drains++
		if overlap {
			if err == nil || err.Error() != journalUpdateMismatch {
				t.Fatal("stop hook did not return the exact cleanup mismatch")
			}
		} else if pending {
			if err != errJournalInterrupted || err.Error() != "local cell operation interrupted; run repair first" {
				t.Fatal("stop hook did not return the exact ordinary interruption")
			}
		} else if err != nil {
			t.Fatalf("protective hook failed: %v", err)
		}
		return err
	}
	switch reason {
	case "faulted":
		d.Faulted = true
	case "desired_stopped":
		d.DesiredState = "stopped"
	}
	if c.writeServiceDescriptor(d) != nil {
		t.Fatal("cannot seed hook descriptor")
	}
	s := newSupervisor(c, SupervisorPolicy{hooks: &h})
	if s.load(t.Context(), d) != nil {
		t.Fatal("cannot load hook supervisor")
	}
	before = journalUpdateSnapshotFields(t, c)
	if runtime.GOOS == "windows" {
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
	}
	writes := journalUpdateDescriptorWrites(c)
	var publications []ServiceDescriptor
	if runtime.GOOS == "windows" {
		observe := c.observeServiceDescriptor
		c.observeServiceDescriptor = func(stage string, d ServiceDescriptor) {
			observe(stage, d)
			if stage == "descriptor" {
				publications = append(publications, d)
			}
		}
	}
	wantFault := false
	var err error
	switch reason {
	case "explicit_stop":
		err = c.Stop(t.Context())
		if overlap && (err == nil || err.Error() != journalUpdateMismatch) {
			t.Fatal("explicit Stop did not return the cleanup mismatch")
		}
		if pending && (err != errJournalInterrupted || err.Error() != "local cell operation interrupted; run repair first") {
			t.Fatal("explicit Stop did not return the exact ordinary interruption")
		}
		drains++
		d.DesiredState = "stopped"
		d.Revision++
	case "startup_stop":
		s.pendingStartup = serviceStartupRepair
		s.hooks.repair = func(ctx context.Context) error {
			if err := c.Repair(ctx); err != nil {
				return err
			}
			plant()
			return nil
		}
		err = s.resumeServiceStartup(t.Context())
	case "control_stop":
		_, err = s.command(t.Context(), "stop")
		d.DesiredState = "stopped"
		d.Revision++
		wantFault = runtime.GOOS == "windows" && (pending || overlap)
	case "authenticated_exit":
		ctx := serviceMaintenanceHostExitContext(t, c, d)
		if _, err := s.command(ctx, "exit-host"); err != nil {
			t.Fatal("overlap fixture did not accept its exit envelope")
		}
		delivered := make(chan struct{})
		close(delivered)
		if s.finishHostExit(ctx, delivered) || s.exitDrained || s.status.HostExit != "refused" {
			t.Fatal("overlap manufactured host exit evidence")
		}
		wantFault = true
	case "deferred":
		// The deferred path must preserve the stop hook result after Repair.
		h.repair = c.Repair
		h.commands = make(chan serviceCommand)
		if err = c.Run(t.Context(), SupervisorPolicy{hooks: &h}); err == nil || !strings.Contains(err.Error(), journalUpdateMismatch) {
			t.Fatal("deferred shutdown lost the cleanup mismatch")
		}
	default:
		s.running = reason != "start_failure" && reason != "post_start_unhealthy"
		err = s.step(t.Context())
		wantFault = (overlap || pending) && (reason == "unhealthy" || reason == "start_failure" || reason == "post_start_unhealthy")
	}
	windowsDirectRefusal := runtime.GOOS == "windows" && (pending || overlap) &&
		(reason == "control_stop" || reason == "startup_stop" || reason == "desired_stopped" || reason == "faulted")
	if windowsDirectRefusal {
		wantFault = true
	}
	held := history.fence != "" && (reason == "startup_stop" || reason == "unhealthy" || reason == "start_failure" || reason == "post_start_unhealthy")
	if held {
		status := s.projectedStatus()
		if err != nil || drains != 0 || healthCalls != 0 || *starts != 0 ||
			status.State != "maintenance" || status.Reason != "local_maintenance_fence_active" || status.Healthy {
			t.Fatal("maintenance hold did not suppress the stop hook and child probes")
		}
		if writes.Load() != 0 {
			t.Fatal("maintenance hold published a service descriptor")
		}
		journalUpdateAssertDescriptor(t, c, d)
		journalUpdateAssertSnapshot(t, c, before)
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
		return
	}
	if !overlap {
		switch {
		case pending && (!wantFault || windowsDirectRefusal):
			if !errors.Is(err, errJournalInterrupted) || err.Error() != "local cell operation interrupted; run repair first" {
				t.Fatal("stop caller lost the ordinary interruption")
			}
		case err != nil:
			t.Fatalf("protective stop caller refused eligible state: %v", err)
		}
		wantStarts, wantHealthCalls := 0, 0
		if reason == "start_failure" || reason == "post_start_unhealthy" {
			wantStarts = 1
		}
		if reason == "unhealthy" || reason == "post_start_unhealthy" {
			wantHealthCalls = 1
		}
		if *starts != wantStarts || healthCalls != wantHealthCalls {
			t.Fatal("stop caller did not run the required start and health hooks")
		}
	} else if windowsDirectRefusal && (err == nil || err.Error() != journalUpdateMismatch) {
		t.Fatal("stop caller lost the cleanup mismatch")
	}
	if drains != 1 {
		t.Fatal("stop caller did not route through the selected operation once")
	}
	beforeFault := d
	if wantFault {
		d.Faulted = true
		d.Revision++
		if s.status.Reason != "service_stop_refused" {
			t.Fatal("ordinary stop fault did not retain its fixed cause")
		}
	}
	var wantWrites int32
	if wantFault || reason == "control_stop" || reason == "explicit_stop" {
		wantWrites = 1
	}
	if runtime.GOOS == "windows" && wantFault {
		status := s.projectedStatus()
		if !s.shutdownBlocked || status.State != "faulted" || status.Reason != "service_stop_refused" || status.Healthy {
			t.Fatal("refused Windows shutdown did not publish the faulted status")
		}
		if reason == "control_stop" {
			wantWrites = 2
			if !reflect.DeepEqual(publications, []ServiceDescriptor{beforeFault, d}) {
				t.Fatal("Windows control stop did not publish stopped intent before its fault")
			}
		} else if !reflect.DeepEqual(publications, []ServiceDescriptor{d}) {
			t.Fatal("Windows shutdown did not publish exactly the latched fault")
		}
	}
	if runtime.GOOS == "windows" && !pending && !overlap {
		var state, reasonCode string
		switch reason {
		case "startup_stop":
			state = d.DesiredState
		case "desired_stopped":
			state = "stopped"
		case "faulted":
			state, reasonCode = "faulted", "service_circuit_open"
		}
		if state != "" {
			if history.fence != "" {
				if s.running || s.status.State != state || s.status.Reason != reasonCode || s.status.Healthy {
					t.Fatal("successful fenced Windows stop did not retain its raw intent status")
				}
				state, reasonCode = "maintenance", "local_maintenance_fence_active"
			}
			status := s.projectedStatus()
			if s.shutdownBlocked || status.State != state || status.Reason != reasonCode || status.Healthy {
				t.Fatal("successful Windows stop did not retain its startup or intent status")
			}
		}
	}
	if writes.Load() != wantWrites {
		t.Fatal("stop caller published an extra descriptor write")
	}
	if overlap {
		state, err := c.processState(t.Context(), "worker")
		if err != nil || !state.Alive || !state.Matches || state.PID != worker.pid {
			t.Fatal("cleanup overlap did not preserve the owned survivor")
		}
	} else if pending {
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
	} else {
		journalUpdateAwaitChild(t, worker)
		if d.Faulted == false && s.status.Reason == "service_stop_refused" {
			t.Fatal("successful protective drain faulted the service")
		}
	}
	journalUpdateAssertDescriptor(t, c, d)
	var changed []string
	if wantWrites != 0 {
		changed = append(changed, "service/descriptor.json")
	}
	if !overlap && history.pending == "" {
		journalUpdateAssertOrdinaryStop(t, c, history)
		changed = append(changed, repairLog, "manifest.json")
	}
	if runtime.GOOS == "windows" && !pending && !overlap {
		journalUpdateAssertWindowsDrainSnapshot(t, c, before, []string{"worker"}, changed...)
	} else {
		journalUpdateAssertSnapshot(t, c, before, changed...)
	}
}
