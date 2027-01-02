//go:build linux

package localcell

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func TestUpdateLogEveryPrefixAndTornLine(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	var lines []string
	for _, step := range journalUpdateTestSteps {
		lines = append(lines, journalUpdateTestStep(step, "started"), journalUpdateTestStep(step, "done"))
	}
	end := journalUpdateTestStep("operation", "done")
	c, _ := unitCell(t)
	prefix := ""
	for i, line := range append(append([]string{open}, lines...), end) {
		for cut := range len(line) + 1 {
			atBoundary := cut == len(line)
			wantSize := len(prefix)
			n := i - 1
			if atBoundary {
				wantSize += cut
				n++
			}
			repairSeed(t, c, prefix+line[:cut])
			got := updateLogObserve(t, c)
			wantTail := ""
			if !atBoundary {
				wantTail = line[:cut]
			}
			if got.length != int64(len(prefix)+cut) || got.durableBytes != int64(wantSize) ||
				got.tail != wantTail || got.tornTail != (wantTail != "") || got.padding != 0 {
				t.Fatalf("line %d byte %d lost the complete prefix or exact tail", i, cut)
			}
			if !os.SameFile(got.readFile, got.nameFile) {
				t.Fatalf("line %d byte %d lost file or name identity", i, cut)
			}
			closed, opened := got.history[journalUpdateTestID]
			switch {
			case n < 0:
				if opened || got.pending != nil || got.tornOpener != (cut != 0) {
					t.Fatalf("byte %d of an incomplete opener established an operation", cut)
				}
			case n <= len(lines):
				if !opened || closed || got.pending == nil || got.updateID != journalUpdateTestID ||
					got.updateComplete || got.tornOpener || !slices.Equal(got.lines, lines[:n]) {
					t.Fatalf("line %d byte %d lost open operation evidence", i, cut)
				}
			default:
				if !opened || !closed || !got.updateComplete || got.pending != nil {
					t.Fatal("complete end did not close the exact opener")
				}
			}
		}
		prefix += line
	}
}

func TestUpdateLogHistoryDistinguishesUnopened(t *testing.T) {
	c, _ := unitCell(t)
	const older, newer, active, unopened = "older", "newer", "active", "unopened"
	end := journalUpdateTestStep("operation", "done")
	data := journalUpdateTestOpen(older) + end + journalUpdateTestOpen(newer) + end + journalUpdateTestOpen(active)
	repairSeed(t, c, data)
	log := updateLogObserve(t, c)
	for _, id := range []string{older, newer} {
		if closed, found := log.history[id]; !found || !closed {
			t.Fatalf("would classify the completed preparation %s as never opened", id)
		}
	}
	if closed, found := log.history[active]; !found || closed || log.updateID != active {
		t.Fatal("active opener was lost or marked closed")
	}
	if _, found := log.history[unopened]; found {
		t.Fatal("would keep an unopened preparation")
	}
}

func TestUpdateLogClosureSurvivesLaterOrdinaryOperation(t *testing.T) {
	c, _ := unitCell(t)
	closing := journalUpdateTestStep("operation", "done")
	ordinary := journalUpdateTestLine("start", "operation", "started", "") + journalUpdateTestLine("start", "operation", "done", "")
	repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID)+closing+ordinary)
	log := updateLogObserve(t, c)
	if log.closureID != journalUpdateTestID || log.closureLine != closing {
		t.Fatal("log replaced the update's close with the ordinary operation's line")
	}
}

func TestUpdateLogStrictCompleteLines(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	end := journalUpdateTestStep("operation", "done")
	for _, row := range []struct{ name, data string }{
		{"malformed", open + strings.TrimSuffix(journalUpdateTestStep("prepared", "started"), "\n") + " true\n"},
		{"malformed_json", open + "{,}\n"},
		{"overlap", open + journalUpdateTestOpen("other")},
		{"reused_id", open + end + open},
		{"doubled", strings.Replace(open, `"step":`, `"step":"operation","step":`, 1)},
		{"additional", open + journalUpdateTestLine("update", "prepared", "started", `,"cause":""`)},
		{"case", open + strings.Replace(end, `"state"`, `"State"`, 1)},
		{"id_on_end", open + journalUpdateTestLine("update", "operation", "done", `,"update_id":"Update_1-a"`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			repairSeed(t, c, row.data)
			if _, err := c.readUpdateLog(t.Context()); err == nil {
				t.Fatal("accepted an invalid complete line")
			}
		})
	}
}

func TestUpdateLogBoundedZeroFill(t *testing.T) {
	c, _ := unitCell(t)
	open := journalUpdateTestOpen(journalUpdateTestID)
	tail := strings.TrimSuffix(journalUpdateTestStep("prepared", "started"), "\n")
	const padding = 3*64*1024 + 1
	repairSeed(t, c, open+tail+strings.Repeat("\x00", padding))
	log := updateLogObserve(t, c)
	if log.length != int64(len(open)+len(tail)+padding) || log.durableBytes != int64(len(open)) ||
		log.tail != tail || log.padding != padding || !log.tornTail {
		t.Fatal("bounded tail did not account for every zero-filled byte")
	}
	repairSeed(t, c, open+tail+strings.Repeat("\x00", padding)+"x")
	if _, err := c.readUpdateLog(t.Context()); err == nil {
		t.Fatal("accepted nonzero bytes after crash padding")
	}
}

func TestUpdateLogReconcilesCleanup(t *testing.T) {
	for _, row := range []struct {
		name, log, operation string
		cleanup, mismatch    bool
	}{
		{name: "absent"},
		{name: "mark_only", operation: "remove", cleanup: true},
		{name: "competing", log: journalUpdateTestLine("install", "operation", "started", ""), operation: "install"},
		{name: "agrees", log: journalUpdateTestLine("remove", "operation", "started", ""), operation: "remove", cleanup: true},
		{name: "collides", log: journalUpdateTestOpen(journalUpdateTestID), operation: "update", cleanup: true, mismatch: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, m := unitCell(t)
			if row.cleanup {
				m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: m.CreatedAt}
				if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
					t.Fatal(err)
				}
			}
			if row.log != "" {
				repairSeed(t, c, row.log)
			}
			got, err := c.readUpdateLog(t.Context())
			if (err != nil) != row.mismatch {
				t.Fatalf("wrong cleanup agreement: %v", err)
			}
			if (got.cleanup != nil) != row.cleanup || got.absent != (row.log == "") ||
				got.competing != (row.operation != "") ||
				(got.pending == nil) != (row.operation == "") || got.pending != nil && got.pending.Operation != row.operation {
				t.Fatal("cleanup or competing operation evidence changed")
			}
		})
	}
}

func TestUpdateLogRefusesAbsenceBelowJournalAlias(t *testing.T) {
	c, _ := unitCell(t)
	journal := c.path("journal")
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(c.path("missing"), journal); err != nil {
		t.Fatal(err)
	}
	if _, err := c.readUpdateLog(t.Context()); err == nil {
		t.Fatal("a dangling journal alias was treated as proven absence")
	}
}

func TestUpdateLogHonorsCanceledRead(t *testing.T) {
	for _, present := range []bool{false, true} {
		c, _ := unitCell(t)
		if present {
			repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID))
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.readUpdateLog(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled observation continued to read: %v", err)
		}
	}
}

type cancelingUpdateLogReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelingUpdateLogReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.cancel()
	return n, err
}

func TestUpdateLogParserStopsOnCancellation(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	for _, row := range []struct {
		name, data string
		complete   int64
	}{
		{"complete_lines", open + journalUpdateTestStep("prepared", "started"), int64(len(open))},
		{"zero_fill", strings.Repeat("\x00", 2*64*1024), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := cancelingUpdateLogReader{strings.NewReader(row.data), cancel}
			got, err := parseJournalFile(r, &journalUpdateEvidence{ctx: ctx})
			if !errors.Is(err, context.Canceled) || got.durableBytes != row.complete || got.tornTail {
				t.Fatal("parser continued into buffered lines or zero-fill after cancellation")
			}
		})
	}
}

func updateLogHoldFixture(t *testing.T, c *Cell) *UpdateHold {
	t.Helper()
	for _, path := range []string{c.path(".owner.lock"), c.path("run", "operation.lock")} {
		if err := testWriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hold, err := c.HoldUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := hold.Close(); err != nil {
			t.Error(err)
		}
	})
	return hold
}

func updateLogObserve(t *testing.T, c *Cell) updateLog {
	t.Helper()
	seen, err := c.readUpdateLog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return seen
}

func updateLogContents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUpdateLogSettlementRechecksObservation(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	proposed := journalUpdateTestStep("prepared", "started")
	torn := strings.TrimSuffix(proposed, "\n")
	for _, row := range []struct {
		name, present string
		substitute    bool
	}{
		{"file_substituted", open + torn, true},
		{"complete_bytes_changed_at_same_size", strings.Replace(open, "2026-", "2027-", 1) + torn, false},
		{"tail_bytes_changed_at_same_size", open + strings.Replace(torn, "2026-", "2027-", 1), false},
		{"length_changed", open + torn + "\x00", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			path := c.path(repairLog)
			repairSeed(t, c, open+torn)
			seen := updateLogObserve(t, c)
			if row.substitute {
				if err := os.Rename(path, path+".observed"); err != nil {
					t.Fatal(err)
				}
			}
			repairSeed(t, c, row.present)
			proof := updateLogSuffix{operationID: journalUpdateTestID, line: proposed}
			if _, err := c.settleUpdateLog(t.Context(), hold, seen, proof, nil); err == nil {
				t.Fatal("truncator accepted a changed observation")
			}
			if updateLogContents(t, path) != row.present {
				t.Fatal("truncator changed the file at the journal name")
			}
			if row.substitute && updateLogContents(t, path+".observed") != open+torn {
				t.Fatal("truncator changed the displaced file")
			}
		})
	}
}

func TestUpdateLogRefusesExchangedDirectory(t *testing.T) {
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	open := journalUpdateTestOpen(journalUpdateTestID)
	step := journalUpdateTestStep("prepared", "started")
	data := open + step[:len(step)-1]
	repairSeed(t, c, data)
	seen := updateLogObserve(t, c)
	if err := os.Rename(c.path("journal"), c.path("old-journal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.path("journal"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.path("old-journal", "operations.jsonl"), c.path(repairLog)); err != nil {
		t.Fatal(err)
	}
	replacement := updateLogObserve(t, c)
	if !os.SameFile(seen.nameFile, replacement.nameFile) || os.SameFile(seen.directory, replacement.directory) {
		t.Fatal("fixture did not preserve the journal file and exchange only its directory")
	}
	if _, err := c.settleUpdateLog(t.Context(), hold, seen, updateLogSuffix{operationID: journalUpdateTestID, line: step}, nil); err == nil {
		t.Fatal("truncator accepted the same inode under an exchanged journal directory")
	}
	if updateLogContents(t, c.path(repairLog)) != data {
		t.Fatal("truncator changed the inode reached through the replacement")
	}
}

func TestUpdateLogRequiresPrivateFile(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	line := journalUpdateTestStep("prepared", "started")
	for _, kind := range []string{"hard_link", "public_mode", "other_owner"} {
		t.Run(kind, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			path := c.path(repairLog)
			repairSeed(t, c, open)
			seen := updateLogObserve(t, c)
			switch kind {
			case "hard_link":
				updateHoldCheck(t, os.Link(path, path+".linked"))
			case "public_mode":
				updateHoldCheck(t, os.Chmod(path, 0o644))
			case "other_owner":
				if err := os.Chown(path, os.Geteuid()+1, -1); errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EINVAL) {
					t.Skip("host cannot assign this file to another user")
				} else {
					updateHoldCheck(t, err)
				}
			}
			if _, err := c.readUpdateLog(t.Context()); err == nil {
				t.Error("update reader accepted an unsafe log")
			}
			if _, err := c.changeUpdateLog(t.Context(), hold, seen, updateLogClosure{}, logTestAppend(line), nil); err != errUpdatePartialState {
				t.Error("update writer accepted an unsafe log")
			}
			if kind == "other_owner" {
				updateHoldCheck(t, os.Chown(path, os.Geteuid(), -1))
			}
			if updateLogContents(t, path) != open {
				t.Error("update writer changed an unsafe log")
			}
			if released, err := c.readJournal(t.Context()); err != nil || released.pending == nil || released.pending.Operation != "update" {
				t.Error("released reader refused a previously readable log")
			}
		})
	}
}

func TestUpdateLogChecksNameBeforeReading(t *testing.T) {
	c, _ := unitCell(t)
	path := c.path(repairLog)
	repairSeed(t, c, "invalid journal content\n")
	file, err := os.Open(path)
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = file.Close() })
	updateHoldCheck(t, os.Rename(path, path+".displaced"))
	repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID))
	if _, err := c.observeUpdateLog(t.Context(), file); err != errUpdatePartialState {
		t.Fatal("update reader parsed an open file before checking the named file")
	}
}

func TestUpdateLogSettlementRequiresHeldMatchingTail(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	step := journalUpdateTestStep("prepared", "started")
	torn := strings.TrimSuffix(step, "\n")
	valid := updateLogSuffix{operationID: journalUpdateTestID, line: step}
	for _, row := range []struct {
		name, data string
		proof      updateLogSuffix
		badHold    string
		accept     bool
	}{
		{name: "whole_object_without_line_end", data: open + torn, proof: valid, accept: true},
		{name: "prefix_with_zero_fill", data: open + torn[:len(torn)/2] + strings.Repeat("\x00", 128*1024), proof: valid, accept: true},
		{name: "different_operation", data: open + torn, proof: updateLogSuffix{operationID: "different", line: step}},
		{name: "proposal_missing_line_end", data: open + torn, proof: updateLogSuffix{operationID: journalUpdateTestID, line: torn}},
		{name: "different_proposal", data: open + torn, proof: updateLogSuffix{operationID: journalUpdateTestID, line: strings.Replace(step, "2026-", "2027-", 1)}},
		{name: "torn_opener", data: strings.TrimSuffix(open, "\n"), proof: updateLogSuffix{operationID: journalUpdateTestID, line: open}},
		{name: "foreign_hold", data: open + torn, proof: valid, badHold: "foreign"},
		{name: "closed_hold", data: open + torn, proof: valid, badHold: "closed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			switch row.badHold {
			case "foreign":
				other, _ := unitCell(t)
				hold = updateLogHoldFixture(t, other)
			case "closed":
				if err := hold.Close(); err != nil {
					t.Fatal(err)
				}
			}
			repairSeed(t, c, row.data)
			cut, err := c.settleUpdateLog(t.Context(), hold, updateLogObserve(t, c), row.proof, nil)
			result := updateLogContents(t, c.path(repairLog))
			if row.accept {
				if err != nil || cut.tornTail || cut.length != int64(len(open)) || cut.durableBytes != cut.length || cut.updateID != journalUpdateTestID || result != open {
					t.Fatal("truncator did not return exactly the surviving open prefix")
				}
			} else if err == nil || result != row.data {
				t.Fatal("truncator accepted an unproved tail or unowned journal")
			}
			if row.name == "torn_opener" && !errors.Is(err, errUpdateLogTornOpener) {
				t.Fatal("truncator did not refer a torn opener to whole-cell repair")
			}
		})
	}
}

func TestUpdateLogSettlementRetriesInterruptedBarrier(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	step := journalUpdateTestStep("prepared", "started")
	for _, boundary := range []string{"file", "directory"} {
		t.Run(boundary, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			repairSeed(t, c, open+step[:len(step)/2])
			seen := updateLogObserve(t, c)
			saveFile, saveDirectory := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = saveFile, saveDirectory })
			var events []string
			injected := errors.New("update settlement barrier interrupted")
			fail := boundary
			syncFile = func(file *os.File) error {
				events = append(events, "file")
				if updateLogContents(t, c.path(repairLog)) != open {
					t.Error("file sync preceded truncation")
				}
				if fail == "file" {
					return injected
				}
				return saveFile(file)
			}
			syncUpdateJournalDirectory = func(path string) error {
				events = append(events, "directory")
				if path != c.path("journal") {
					t.Error("settlement synced a different directory")
				}
				if fail == "directory" {
					return injected
				}
				return saveDirectory(path)
			}
			proof := updateLogSuffix{operationID: journalUpdateTestID, line: step}
			if _, err := c.settleUpdateLog(t.Context(), hold, seen, proof, nil); err == nil {
				t.Fatal("interrupted durability was acknowledged")
			}
			expected := "file"
			if boundary == "directory" {
				expected += "/directory"
			}
			if strings.Join(events, "/") != expected {
				t.Fatal("truncation barriers did not stop at the failure")
			}
			surviving := updateLogObserve(t, c)
			if surviving.tornTail || surviving.durableBytes != int64(len(open)) || surviving.updateID != journalUpdateTestID {
				t.Fatal("interruption destroyed or hid the surviving open prefix")
			}
			fail, events = "", nil
			updateHoldCheck(t, hold.Close())
			fresh := updateLogHoldFixture(t, c)
			if _, err := c.settleUpdateLog(t.Context(), fresh, surviving, updateLogSuffix{}, nil); err != nil {
				t.Fatal(err)
			}
			if strings.Join(events, "/") != "file/directory" || updateLogContents(t, c.path(repairLog)) != open {
				t.Fatal("retry did not settle the surviving clean prefix")
			}
		})
	}
}

func TestUpdateLogSettlementRereadsSyncedBytes(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	step := journalUpdateTestStep("prepared", "started")
	replacement := strings.Replace(open, "2026-", "2027-", 1)
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	repairSeed(t, c, open+step[:len(step)/2])
	seen := updateLogObserve(t, c)
	save := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = save })
	syncUpdateJournalDirectory = func(path string) error {
		if err := save(path); err != nil {
			return err
		}
		return testWriteFile(c.path(repairLog), []byte(replacement), 0o600)
	}
	proof := updateLogSuffix{operationID: journalUpdateTestID, line: step}
	if _, err := c.settleUpdateLog(t.Context(), hold, seen, proof, nil); err == nil {
		t.Fatal("truncator acknowledged different bytes after the sync")
	}
	if updateLogContents(t, c.path(repairLog)) != replacement {
		t.Fatal("test never replaced the synced bytes")
	}
}

func TestUpdateLogClosureRequiresProofAndOpenOperation(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	done := journalUpdateTestStep("operation", "done")
	for _, kind := range []string{"wrong_operation", "wrong_hold", "wrong_line", "present_fence", "torn_tail", "competing_operation"} {
		t.Run(kind, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			proof := updateLogClosure{hold: hold, settled: updateSettled{journalUpdateTestID}, line: done}
			contents := open
			switch kind {
			case "wrong_operation":
				proof.settled.operationID = "different"
			case "wrong_hold":
				other, _ := unitCell(t)
				proof.hold = updateLogHoldFixture(t, other)
			case "wrong_line":
				proof.line = journalUpdateTestStep("acknowledged", "done")
			case "present_fence":
				fence := c.path("journal", "maintenance.json")
				payload := `{"generation":2,"operation_id":"Update_1-a","since":"2026-01-02T03:04:05Z"}`
				if err := testWriteFile(fence, []byte(payload), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if updateLogContents(t, fence) != payload {
						t.Error("refusal changed the maintenance fence")
					}
				})
			case "torn_tail":
				contents += strings.TrimSuffix(done, "\n")
			case "competing_operation":
				contents += done + journalUpdateTestLine("stop", "operation", "started", "")
			}
			repairSeed(t, c, contents)
			if _, err := c.closeUpdateLog(t.Context(), hold, updateLogObserve(t, c), proof, nil); err == nil {
				t.Fatal("closer accepted invalid fence-absence proof or an ineligible operation")
			}
			if updateLogContents(t, c.path(repairLog)) != contents {
				t.Fatal("refused closure changed the journal")
			}
		})
	}
}

func TestUpdateLogClosureWritesExactlyOneEnd(t *testing.T) {
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	path := c.path(repairLog)
	open := journalUpdateTestOpen(journalUpdateTestID)
	repairSeed(t, c, open)
	proof := updateLogClosure{hold: hold, settled: updateSettled{journalUpdateTestID}, line: journalUpdateTestStep("operation", "done")}
	closed, err := c.closeUpdateLog(t.Context(), hold, updateLogObserve(t, c), proof, nil)
	if err != nil || closed.pending != nil || closed.tornTail || !closed.updateComplete || closed.updateID != journalUpdateTestID {
		t.Fatalf("closer did not return the settled end: %v", err)
	}
	contents := updateLogContents(t, path)
	if contents != open+proof.line || closed.closureLine != proof.line ||
		strings.Count(contents, "\"update_id\":") != 1 || strings.Count(contents, "\"step\":\"operation\",\"state\":\"done\"") != 1 {
		t.Fatal("closer did not append a single end line without an ID")
	}
	if _, err := c.closeUpdateLog(t.Context(), hold, closed, proof, nil); err == nil {
		t.Fatal("closer acknowledged a second end for the same operation")
	}
	if updateLogContents(t, path) != contents {
		t.Fatal("repeated closure wrote another line")
	}
}

func TestUpdateLogClosureSettlesVisibleEndAfterSyncFails(t *testing.T) {
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	path := c.path(repairLog)
	open := journalUpdateTestOpen(journalUpdateTestID)
	repairSeed(t, c, open)
	seen := updateLogObserve(t, c)
	proof := updateLogClosure{hold: hold, settled: updateSettled{journalUpdateTestID}, line: journalUpdateTestStep("operation", "done")}
	save := syncFile
	t.Cleanup(func() { syncFile = save })
	fail := true
	failedEndSync := false
	var resynced bool
	syncFile = func(file *os.File) error {
		contents := updateLogContents(t, path)
		if !strings.Contains(contents, "\"step\":\"operation\",\"state\":\"done\"") || !strings.HasSuffix(contents, "\n") {
			return save(file)
		}
		if fail {
			failedEndSync = true
			return errors.New("outer end flush interrupted")
		}
		resynced = true
		return save(file)
	}
	if _, err := c.closeUpdateLog(t.Context(), hold, seen, proof, nil); err == nil || !failedEndSync {
		t.Fatal("closer acknowledged a visible outer end before sync succeeded")
	}
	contents := updateLogContents(t, path)
	visible := updateLogObserve(t, c)
	if !visible.updateComplete || visible.pending != nil || visible.tornTail {
		t.Fatal("reader did not recognize the visible complete end")
	}
	fail = false
	if _, err := c.closeUpdateLog(t.Context(), hold, seen, proof, nil); err == nil || updateLogContents(t, path) != contents {
		t.Fatal("stale open observation appended an extra outer end")
	}
	resynced = false
	if _, err := c.settleUpdateLog(t.Context(), hold, visible, updateLogSuffix{}, nil); err == nil || resynced {
		t.Fatal("closer settled its own inconclusive end")
	}
	updateHoldCheck(t, hold.Close())
	fresh := updateLogHoldFixture(t, c)
	if _, err := c.settleUpdateLog(t.Context(), fresh, visible, updateLogSuffix{}, nil); err != nil || !resynced {
		t.Fatal("successor relied on a visible outer end without settling it")
	}
	if updateLogContents(t, path) != contents {
		t.Fatal("settlement changed the complete closure")
	}
}

func TestUpdateLogProgressAppendExactBytes(t *testing.T) {
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	open := journalUpdateTestOpen(journalUpdateTestID)
	line := journalUpdateTestStep("prepared", "started")
	repairSeed(t, c, open)
	after, err := c.changeUpdateLog(t.Context(), hold, updateLogObserve(t, c), updateLogClosure{}, logTestAppend(line), nil)
	if err != nil || !slices.Equal(after.lines, []string{line}) || updateLogContents(t, c.path(repairLog)) != open+line {
		t.Fatalf("writer did not append and reread the exact proposed line: %v", err)
	}
}

func logTestAppend(line string) updateLogAppend {
	event := updateTxnFixture(1).progress.entries[0]
	event.subject.key.operation = journalUpdateTestID
	event.subject.owner.fence.OperationID = journalUpdateTestID
	return updateLogAppend{event, line}
}

func TestUpdateLogAppendRequiresProgressEvent(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	step := journalUpdateTestStep("prepared", "started")
	for _, row := range []struct {
		name   string
		append updateLogAppend
	}{
		{"opener", logTestAppend(open)},
		{"outer_done", logTestAppend(journalUpdateTestStep("operation", "done"))},
		{"free_bytes", logTestAppend("anything\n")},
		{"no_event", updateLogAppend{line: step}},
		{"wrong_step", logTestAppend(journalUpdateTestStep("maintenance_requested", "started"))},
		{"multiple_lines", logTestAppend(step + step)},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			repairSeed(t, c, open)
			if _, err := c.changeUpdateLog(t.Context(), hold, updateLogObserve(t, c), updateLogClosure{}, row.append, nil); err != errUpdatePartialState ||
				updateLogContents(t, c.path(repairLog)) != open {
				t.Fatal("the progress arm wrote a line without its matching event")
			}
		})
	}
}

func TestUpdateLogRefusesNoncanonicalAppends(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	for _, row := range []struct {
		name string
		edit func(string) string
	}{
		{"leading_space", func(line string) string { return " " + line }},
		{"reordered", func(line string) string {
			return "{" + strings.TrimSuffix(strings.TrimPrefix(line, `{"operation":"update",`), "}\n") + `,"operation":"update"}` + "\n"
		}},
		{"duplicate", func(line string) string {
			return strings.Replace(line, `"operation":"update",`, `"operation":"update","operation":"update",`, 1)
		}},
		{"longer_time", func(line string) string { return strings.Replace(line, ".123Z", ".123000Z", 1) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			repairSeed(t, c, open)
			seen := updateLogObserve(t, c)
			progress := logTestAppend(row.edit(journalUpdateTestStep("prepared", "started")))
			if _, err := c.changeUpdateLog(t.Context(), hold, seen, updateLogClosure{}, progress, nil); err != errUpdatePartialState ||
				updateLogContents(t, c.path(repairLog)) != open {
				t.Error("progress arm wrote a noncanonical line")
			}
			closure := updateLogClosure{hold: hold, settled: updateSettled{journalUpdateTestID}, line: row.edit(journalUpdateTestStep("operation", "done"))}
			if _, err := c.closeUpdateLog(t.Context(), hold, seen, closure, nil); err != errUpdatePartialState ||
				updateLogContents(t, c.path(repairLog)) != open {
				t.Error("closure arm wrote a noncanonical line")
			}
		})
	}
}

func TestUpdateLogProgressAppendRequiresCleanOpenOperation(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	line := journalUpdateTestStep("prepared", "started")
	for _, row := range []struct{ name, contents string }{
		{"torn", open + line[:len(line)/2]},
		{"closed", open + journalUpdateTestStep("operation", "done")},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			repairSeed(t, c, row.contents)
			if _, err := c.changeUpdateLog(t.Context(), hold, updateLogObserve(t, c), updateLogClosure{}, logTestAppend(line), nil); err == nil ||
				updateLogContents(t, c.path(repairLog)) != row.contents {
				t.Fatal("writer appended to a journal without a settled open operation")
			}
		})
	}
}

func TestUpdateLogProgressAppendSettlesVisibleCut(t *testing.T) {
	for _, boundary := range []string{"file", "directory"} {
		t.Run(boundary, func(t *testing.T) {
			c, _ := unitCell(t)
			hold := updateLogHoldFixture(t, c)
			open := journalUpdateTestOpen(journalUpdateTestID)
			line := journalUpdateTestStep("prepared", "started")
			path := c.path(repairLog)
			repairSeed(t, c, open)
			seen := updateLogObserve(t, c)
			saveFile, saveDirectory := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = saveFile, saveDirectory })
			cut := true
			var flushed []string
			barrier := func(name string) error {
				flushed = append(flushed, name)
				if cut && name == boundary {
					return errors.New("progress append flush interrupted")
				}
				return nil
			}
			syncFile = func(file *os.File) error {
				if err := barrier("file"); err != nil {
					return err
				}
				return saveFile(file)
			}
			syncUpdateJournalDirectory = func(path string) error {
				if err := barrier("directory"); err != nil {
					return err
				}
				return saveDirectory(path)
			}
			if _, err := c.changeUpdateLog(t.Context(), hold, seen, updateLogClosure{}, logTestAppend(line), nil); err == nil {
				t.Fatal("writer acknowledged a complete line before its durability barrier")
			}
			wantFlushes := []string{"file"}
			if boundary == "directory" {
				wantFlushes = append(wantFlushes, "directory")
			}
			visible := updateLogObserve(t, c)
			if !slices.Equal(flushed, wantFlushes) || !slices.Equal(visible.lines, []string{line}) || visible.tornTail {
				t.Fatal("the interrupted writer did not leave exactly one visible complete line")
			}
			if err := hold.Close(); err != nil {
				t.Fatal(err)
			}
			fresh, err := c.HoldUpdate(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := fresh.Close(); err != nil {
					t.Error(err)
				}
			})
			cut, flushed = false, nil
			if _, err := c.changeUpdateLog(t.Context(), fresh, seen, updateLogClosure{}, logTestAppend(line), nil); err == nil || len(flushed) != 0 {
				t.Fatal("writer reused the pre-append observation after the interrupted flush")
			}
			if _, err := c.settleUpdateLog(t.Context(), fresh, visible, updateLogSuffix{}, nil); err != nil {
				t.Fatalf("fresh holder could not settle the complete line: %v", err)
			}
			if !slices.Equal(flushed, []string{"file", "directory"}) || updateLogContents(t, path) != open+line {
				t.Fatal("settlement did not flush exactly one complete line")
			}
		})
	}
}

func TestUpdateLogProgressAppendRereadsSyncedBytes(t *testing.T) {
	c, _ := unitCell(t)
	hold := updateLogHoldFixture(t, c)
	open := journalUpdateTestOpen(journalUpdateTestID)
	line := journalUpdateTestStep("prepared", "started")
	changed := open + strings.Replace(line, "2026-", "2027-", 1)
	repairSeed(t, c, open)
	seen := updateLogObserve(t, c)
	save := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = save })
	syncUpdateJournalDirectory = func(path string) error {
		if err := save(path); err != nil {
			return err
		}
		return testWriteFile(c.path(repairLog), []byte(changed), 0o600)
	}
	if _, err := c.changeUpdateLog(t.Context(), hold, seen, updateLogClosure{}, logTestAppend(line), nil); err == nil {
		t.Fatal("writer acknowledged different progress bytes on the synced file")
	}
	if updateLogContents(t, c.path(repairLog)) != changed {
		t.Fatal("test never changed the synced bytes")
	}
}

func updateMaintenanceStoreFixture(t *testing.T) (updateStore, updatePreparation) {
	t.Helper()
	s := newUpdateStoreFixture(t)
	prep := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), prep))
	repairSeed(t, s.cell, journalUpdateTestOpen(prep.OperationID))
	return s, prep.updatePreparation
}

func TestUpdateMaintenancePublicationAuthority(t *testing.T) {
	for _, row := range []string{"closed", "wrong_operation", "forged_observation", "preparation_mismatch", "changed_prefix", "torn_suffix"} {
		t.Run(row, func(t *testing.T) {
			s, prep := updateMaintenanceStoreFixture(t)
			open := journalUpdateTestOpen(prep.OperationID)
			switch row {
			case "closed":
				repairSeed(t, s.cell, open+journalUpdateTestStep("operation", "done"))
			case "wrong_operation", "forged_observation":
				repairSeed(t, s.cell, journalUpdateTestOpen("other-operation"))
			case "preparation_mismatch":
				prep.Fence.Since = prep.Fence.Since.Add(time.Second)
			case "torn_suffix":
				repairSeed(t, s.cell, open+"{")
			}
			log := updateLogObserve(t, s.cell)
			switch row {
			case "changed_prefix":
				repairSeed(t, s.cell, strings.Replace(open, "2026-", "2027-", 1))
			case "forged_observation":
				log.updateID = prep.OperationID
			}
			if err := s.publishUpdateMaintenance(t.Context(), prep, log); err == nil {
				t.Fatal("unauthenticated journal or preparation published the fence")
			}
			if _, err := os.Lstat(s.cell.path("journal", "maintenance.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused fence publication changed the leaf")
			}
		})
	}
}

func TestUpdateMaintenancePublicationExactBytes(t *testing.T) {
	for _, row := range []string{"operation", "generation", "time", "byte_spelling"} {
		t.Run(row, func(t *testing.T) {
			s, prep := updateMaintenanceStoreFixture(t)
			fence := prep.Fence
			switch row {
			case "operation":
				fence.OperationID = "other-operation"
			case "generation":
				fence.Generation++
			case "time":
				fence.Since = fence.Since.Add(time.Nanosecond)
			}
			raw := updateMaintenanceBytes(fence)
			if row == "byte_spelling" {
				raw = append(raw, '\n')
			}
			path := s.cell.path("journal", "maintenance.json")
			updateHoldCheck(t, testWriteFile(path, raw, 0o600))
			savedSync := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = savedSync })
			dirs := 0
			syncUpdateJournalDirectory = func(dir string) error {
				dirs++
				return savedSync(dir)
			}
			if err := s.publishUpdateMaintenance(t.Context(), prep, updateLogObserve(t, s.cell)); err == nil {
				t.Fatal("nonmatching fence bytes were accepted")
			}
			if dirs != 1 {
				t.Fatal("nonmatching fence was synced")
			}
			if got := updateLogContents(t, path); got != string(raw) {
				t.Fatal("fence refusal overwrote observed evidence")
			}
		})
	}
}

func TestUpdateLogChecksHeldSourceAtEveryEffect(t *testing.T) {
	for _, row := range []struct {
		name                  string
		check, files, folders int
		torn, appended        bool
	}{
		{name: "append", check: 2},
		{name: "truncate", check: 2, torn: true},
		{name: "file_sync", check: 3, appended: true},
		{name: "directory_sync", check: 4, files: 1, appended: true},
		{name: "readback", check: 5, files: 1, folders: 1, appended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := s.cell
			before, line := journalUpdateTestOpen(journalUpdateTestID), journalUpdateTestStep("prepared", "started")
			if row.torn {
				before, line = before+line[:len(line)-1], ""
			}
			repairSeed(t, c, before)
			var checks, files, folders int
			source := updateColdSource{cell: c, hold: s.hold, installationID: s.scope.InstallationID,
				hostSession: updateColdTestHost(func(context.Context, string) error {
					checks++
					if checks == row.check {
						return errUpdateColdHold
					}
					return nil
				})}
			s, err := s.underUpdateColdSource(source)
			updateHoldCheck(t, err)
			fileSync, folderSync := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = fileSync, folderSync })
			syncFile = func(file *os.File) error { files++; return fileSync(file) }
			syncUpdateJournalDirectory = func(path string) error { folders++; return folderSync(path) }
			after, err := c.changeUpdateLog(t.Context(), s.hold, updateLogObserve(t, c), updateLogClosure{}, logTestAppend(line), &s)
			want := before
			if row.appended {
				want += line
			}
			if got := updateLogContents(t, c.path(repairLog)); got != want {
				t.Fatal("journal mutated after loss of its hold")
			}
			if files != row.files || folders != row.folders {
				t.Fatal("journal synced after loss of its hold")
			}
			if !errors.Is(err, errUpdatePartialState) || after.nameFile != nil {
				t.Fatalf("journal returned evidence without all holds (checks=%d, err=%v, evidence=%t)", checks, err, after.nameFile != nil)
			}
		})
	}
}

func TestUpdateStoreSettlementChecksHoldBeforeSync(t *testing.T) {
	s, prep := updateMaintenanceStoreFixture(t)
	path := s.cell.path("journal", "maintenance.json")
	want := updateMaintenanceBytes(prep.Fence)
	updateHoldCheck(t, os.WriteFile(path, want, 0o600))
	source := updateColdSource{cell: s.cell, hold: s.hold, installationID: s.scope.InstallationID,
		hostSession: updateColdTestHost(func(context.Context, string) error { return errUpdateColdHold })}
	s, err := s.underUpdateColdSource(source)
	updateHoldCheck(t, err)
	save := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = save })
	syncUpdateJournalDirectory = func(string) error {
		t.Fatal("store synced an existing record after host loss")
		return nil
	}
	if err := s.settleUpdateStoreRecord(t.Context(), path, want); !errors.Is(err, errUpdatePartialState) {
		t.Fatal("store settled an existing record without the host lock")
	}
}

func TestUpdateMaintenanceAcknowledgment(t *testing.T) {
	for _, row := range []string{"held", "unbound", "early_mint", "unproven_prefix", "host_released", "pair_released", "live_lease", "stale_lease", "unknown_lease", "wrong_operation", "wrong_revision", "missing_fence", "event5_barrier", "prefix_barrier", "fence_barrier", "fence_replaced", "readback_host_loss"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			s, prep := f.updateStore, f.preparation
			c := s.cell
			for i, event := range f.events[:5] {
				if i == 4 && row == "early_mint" {
					break
				}
				updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
			}
			const name = ".service-host.lock"
			updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
			host, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, name)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
			source := updateColdSource{cell: c, hold: s.hold, installationID: s.scope.InstallationID,
				hostSession: updateColdTestHost(func(ctx context.Context, root string) error { return host.RevalidateAt(ctx, root, name) })}
			rev := prep.StopEpoch
			want := error(errUpdatePartialState)
			switch row {
			case "held":
				want = nil
			case "unproven_prefix":
				updateHoldCheck(t, os.Remove(f.path("proof", 5)))
			case "host_released":
				updateHoldCheck(t, host.Close())
			case "pair_released":
				updateHoldCheck(t, s.hold.Close())
			case "live_lease", "stale_lease", "unknown_lease":
				want = errUpdateHostUnproven
				updateHoldCheck(t, os.Mkdir(c.path("service"), 0o700))
				path := c.path("service", "lease.json")
				if row == "unknown_lease" {
					updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
					break
				}
				pid := os.Getpid()
				start, live, err := processIdentity(pid)
				updateHoldCheck(t, err)
				if !live {
					t.Fatal("fixture process was not live")
				}
				want = errUpdateProcessAlive
				lease := serviceLeaseIdentity{Version: 1, BootID: linuxRecordBoot(start), StartIdentity: start, PID: pid,
					Owner: strconv.Itoa(os.Geteuid()), InstallationID: s.scope.InstallationID}
				if row == "stale_lease" {
					want = nil
					lease.BootID = updateStoppedEarlierBoot
					lease.StartIdentity = updateStoppedEarlierBoot + ":14"
				}
				updateHoldCheck(t, writeAtomic(path, lease, nil))
			case "wrong_operation":
				repairSeed(t, c, journalUpdateTestOpen("other-operation"))
			case "wrong_revision":
				rev++
			case "missing_fence":
				want = errMaintenanceFenceActive
				updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
			case "event5_barrier":
				savedSync := syncFile
				t.Cleanup(func() { syncFile = savedSync })
				syncFile = func(*os.File) error { return errors.New("cut before event five file sync") }
			case "prefix_barrier", "fence_barrier":
				cut := 1
				if row == "fence_barrier" {
					want, cut = errMaintenanceFenceActive, 2
				}
				savedSync := syncUpdateJournalDirectory
				t.Cleanup(func() { syncUpdateJournalDirectory = savedSync })
				syncs := 0
				syncUpdateJournalDirectory = func(dir string) error {
					syncs++
					if syncs == cut {
						return errors.New("cut before maintenance durability")
					}
					return savedSync(dir)
				}
			case "fence_replaced":
				want = errMaintenanceFenceActive
				check, calls := source.hostSession, 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
					calls++
					if calls == 2 {
						updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
					}
					return check.RevalidateHostSession(ctx, root)
				})
			case "readback_host_loss":
				check, calls := source.hostSession, 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
					calls++
					if calls == 8 {
						updateHoldCheck(t, host.Close())
					}
					return check.RevalidateHostSession(ctx, root)
				})
			}
			if row != "unbound" {
				s, err = s.underUpdateColdSource(source)
				updateHoldCheck(t, err)
			}
			ack, err := s.acknowledgeUpdateMaintenance(t.Context(), prep, rev, f.events[0].subject)
			if !errors.Is(err, want) {
				t.Fatalf("acknowledgment refused with %v, want %v", err, want)
			}
			if want != nil {
				if ack != (updateFenceAcknowledgment{}) {
					t.Fatal("refusal returned acknowledgment authority")
				}
				return
			}
			previous := f.events[4].link
			if ack.Fence != prep.Fence || ack.JournalRevision != prep.StopEpoch || ack.InstallationID != s.scope.InstallationID ||
				ack.Evaluator.PID != os.Getpid() || ack.source == nil || ack.source.hold != s.hold ||
				ack.Previous != (updateProgressLink{previous.id, previous.revision}) {
				t.Fatal("acknowledgment omitted fence, evaluator, held pair or journal identity")
			}
		})
	}
}

func TestUpdateMaintenancePublicationDoubleCut(t *testing.T) {
	// Disk images around the shared atomic writer's pending name and rename.
	// The live recovery below interrupts the actual reopen and sync barriers.
	for _, first := range []string{"before_write", "empty_pending", "partial_write", "complete_write", "after_file_sync", "after_rename", "after_directory_sync"} {
		t.Run(first, func(t *testing.T) {
			for _, second := range []string{"log_file", "log_directory", "fence_file", "fence_directory"} {
				visible := first == "after_rename" || first == "after_directory_sync"
				if visible && second == "fence_file" || !visible && second == "fence_directory" {
					continue // Only an absent fence runs the atomic writer.
				}
				t.Run(second, func(t *testing.T) {
					s, prep := updateMaintenanceStoreFixture(t)
					c := s.cell
					path := c.path("journal", "maintenance.json")
					want := updateMaintenanceBytes(prep.Fence)
					switch first {
					case "empty_pending":
						updateHoldCheck(t, os.WriteFile(c.path("journal", ".pending-91"), nil, 0o600))
					case "partial_write":
						updateHoldCheck(t, os.WriteFile(c.path("journal", ".pending-91"), want[:len(want)/2], 0o600))
					case "complete_write", "after_file_sync":
						updateHoldCheck(t, os.WriteFile(c.path("journal", ".pending-91"), want, 0o600))
					case "after_rename", "after_directory_sync":
						updateHoldCheck(t, os.WriteFile(path, want, 0o600))
					}
					updateHoldCheck(t, s.hold.Close())

					recovery := openUpdateStoreFixture(t, c)
					seen := updateLogObserve(t, c)
					realFile, realDir := syncFile, syncUpdateJournalDirectory
					t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = realFile, realDir })
					cut := errors.New("interrupted maintenance publication")
					files, dirs, hits := 0, 0, 0
					syncFile = func(f *os.File) error {
						files++
						if second == "log_file" && files == 1 || second == "fence_file" && files == 2 {
							hits++
							return cut
						}
						return realFile(f)
					}
					syncUpdateJournalDirectory = func(dir string) error {
						dirs++
						if second == "log_directory" && dirs == 1 || second == "fence_directory" && dirs == 2 {
							hits++
							return cut
						}
						return realDir(dir)
					}
					if err := recovery.publishUpdateMaintenance(t.Context(), prep, seen); err == nil || hits != 1 {
						t.Fatal("interrupted publication bypassed its named durability barrier")
					}
					syncFile, syncUpdateJournalDirectory = realFile, realDir
					if err := recovery.publishUpdateMaintenance(t.Context(), prep, seen); err == nil {
						t.Fatal("an inconclusive publisher retried under the same hold")
					}
					if got, err := os.ReadFile(path); visible && (err != nil || string(got) != string(want)) ||
						!visible && !errors.Is(err, os.ErrNotExist) {
						t.Fatal("interruption changed the surviving fence image")
					}
					updateHoldCheck(t, recovery.hold.Close())

					last := openUpdateStoreFixture(t, c)
					updateHoldCheck(t, last.publishUpdateMaintenance(t.Context(), prep, updateLogObserve(t, c)))
					fence, err := c.readMaintenanceFence(t.Context())
					if err != nil || fence == nil || *fence != prep.Fence || updateLogContents(t, path) != string(want) {
						t.Fatal("fresh holder recovered different maintenance evidence")
					}
				})
			}
		})
	}
}

func TestUpdateMaintenancePublicationRereadsExistingBytes(t *testing.T) {
	s, prep := updateMaintenanceStoreFixture(t)
	c := s.cell
	seen := updateLogObserve(t, c)
	updateHoldCheck(t, s.publishUpdateMaintenance(t.Context(), prep, seen))
	foreign := prep.Fence
	foreign.Generation++
	raw := updateMaintenanceBytes(foreign)
	savedSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = savedSync })
	dirs := 0
	syncUpdateJournalDirectory = func(dir string) error {
		dirs++
		if err := savedSync(dir); err != nil {
			return err
		}
		if dirs == 2 {
			return os.WriteFile(c.path("journal", "maintenance.json"), raw, 0o600)
		}
		return nil
	}
	if err := s.publishUpdateMaintenance(t.Context(), prep, seen); err == nil || dirs != 2 {
		t.Fatal("syncing the existing fence did not require its reopened exact bytes")
	}
}
