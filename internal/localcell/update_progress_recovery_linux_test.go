//go:build linux

package localcell

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type updateProgressRecoveryFixture struct {
	updateProgressFixture
	idle string
	plan updatePlan
}

func newUpdateProgressRecoveryFixture(t *testing.T) updateProgressRecoveryFixture {
	t.Helper()
	t.Setenv("DSH_HOME", t.TempDir())
	s, input, idleLog := newUpdateOpenFixture(t)
	idle := updateLogContents(t, s.cell.path(repairLog))
	opened, err := s.openUpdateLog(t.Context(), input, idleLog)
	updateHoldCheck(t, err)
	if opened.pending == nil || len(opened.lines) != 0 {
		t.Fatal("issued preparation did not open its zero-progress operation")
	}
	f := updateProgressFixture{
		updateStore: s,
		open:        updateLogContents(t, s.cell.path(repairLog)),
		dir:         s.cell.path("journal", "updates", input.OperationID),
		preparation: input.updatePreparation,
		events:      updateTxnFixture(updateTxnEventLimit).progress.entries,
	}
	subject := updateTxnSubject{
		intent: input.plan.IntentID,
		key:    updateTxnKey{s.scope.InstallationID, input.OperationID, input.Fence.Generation},
		owner:  input.updateTxnOwner(),
	}
	for i := range f.events {
		f.events[i].subject = subject
		f.events[i].proof = ""
	}
	f.events[0].previous = updateTxnLink{id: subject.intent}
	assertUpdateOpenNoDerived(t, f.cell)
	return updateProgressRecoveryFixture{f, idle, input.plan}
}

func (f *updateProgressRecoveryFixture) reacquire(t *testing.T) {
	t.Helper()
	prior := f.hold
	closeUpdateOpenFixture(t, f.updateStore)
	f.updateStore = reopenUpdateOpenFixture(t, f.cell)
	if f.hold == prior {
		t.Fatal("the resumed observation kept the prior acquisition")
	}
}

func (f *updateProgressRecoveryFixture) settle(t *testing.T) (updateProgressObservation, updateLog, error) {
	t.Helper()
	return f.cell.settleUpdateProgress(t.Context(), f.hold, updateLogObserve(t, f.cell), f.events[0].subject, &f.updateStore)
}

func (f *updateProgressRecoveryFixture) advance(t *testing.T, receipt *updateTerminalRemoval, want updateTerminalStep) {
	t.Helper()
	step, err := f.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
		updateSettled{operationID: f.preparation.OperationID}, updateTerminalAborted, receipt)
	if err != nil || step != want {
		t.Fatalf("abort terminal step = %d, %v, want %d", step, err, want)
	}
}

func (f *updateProgressRecoveryFixture) assertMembers(t *testing.T, want map[string]string) {
	t.Helper()
	if got := f.members(t); !maps.Equal(got, want) {
		t.Fatal("the protected folder lost, changed, or gained a member")
	}
	assertUpdateOpenNoDerived(t, f.cell)
}

func (f *updateProgressRecoveryFixture) members(t *testing.T) map[string]string {
	t.Helper()
	out := make(map[string]string)
	entries, err := os.ReadDir(f.dir)
	updateHoldCheck(t, err)
	for _, entry := range entries {
		out[entry.Name()] = updateLogContents(t, filepath.Join(f.dir, entry.Name()))
	}
	return out
}

type updateRecoverySyncCount struct{ file, fileDone, journal, journalDone, record, recordDone int }

func countUpdateRecoverySyncs(t *testing.T, interrupt func(string, int) error) *updateRecoverySyncCount {
	t.Helper()
	oldFile, oldJournal, oldStore := syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory
	t.Cleanup(func() { syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory = oldFile, oldJournal, oldStore })
	count := new(updateRecoverySyncCount)
	wrap := func(name string, attempted, completed *int, sync func() error) error {
		*attempted++
		if interrupt != nil {
			if err := interrupt(name, *attempted); err != nil {
				return err
			}
		}
		if err := sync(); err != nil {
			return err
		}
		*completed++
		return nil
	}
	syncFile = func(file *os.File) error {
		return wrap("file", &count.file, &count.fileDone, func() error { return oldFile(file) })
	}
	syncUpdateJournalDirectory = func(path string) error {
		return wrap("journal", &count.journal, &count.journalDone, func() error { return oldJournal(path) })
	}
	syncUpdateStoreDirectory = func(path string) error {
		return wrap("record", &count.record, &count.recordDone, func() error { return oldStore(path) })
	}
	return count
}

// Alternating open and close notifications prevent inotify from coalescing
// two successive reads of the same member.
func watchUpdateRecoveryOpens(t *testing.T, path string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	_, err = unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE)
	updateHoldCheck(t, err)
	return func() int {
		t.Helper()
		var buf [4096]byte
		total := 0
		for {
			n, err := unix.Read(fd, buf[:])
			if errors.Is(err, unix.EAGAIN) {
				return total
			}
			updateHoldCheck(t, err)
			for at := 0; at < n; {
				mask := binary.NativeEndian.Uint32(buf[at+4:])
				if mask&unix.IN_Q_OVERFLOW != 0 {
					t.Fatal("open notification queue overflowed")
				}
				if mask&unix.IN_OPEN != 0 {
					total++
				}
				at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buf[at+12:]))
			}
		}
	}
}

func assertUpdateRecoveryHead(t *testing.T, f *updateProgressRecoveryFixture, seen updateProgressObservation, n int, tail updateTxnTail, proposal, replay bool) {
	t.Helper()
	want := updateTxnLink{id: f.events[0].subject.intent}
	if n != 0 {
		want = f.events[n-1].link
	}
	if seen.progress.head != want || seen.progress.tail != tail || seen.preparation == nil || seen.acked {
		t.Fatal("observation lost the exact complete head, published acknowledgment, or failed to establish the expected tail")
	}
	if n == 0 && (seen.evidence != nil || seen.completed != "" || seen.progress.entries != ([updateTxnEventLimit]updateTxnEvent{})) {
		t.Fatal("unlined event one supplied completed facts")
	}
	if (seen.proposed != (updateTxnEvent{})) != proposal || (seen.suffix != (updateLogSuffix{})) != proposal ||
		(seen.replay != (updateProgressReplay{})) != replay {
		t.Fatal("observation disagreed with the surviving proposal, suffix, or replay bytes")
	}
}

func (f *updateProgressRecoveryFixture) recordAbort(t *testing.T, count uint64) updateAbortDecision {
	t.Helper()
	subject := f.events[0].subject
	old := f.plan.updatePlanIntent(f.preparation).handoff.old
	abort := updateAbortDecision{Operation: subject.key.operation, Generation: subject.key.generation,
		Events: count, Selected: f.plan.SourceGeneration, Revision: old.revision, Reason: updateAbortFailedStep}
	read := func() (updateTxnSelection, error) {
		return updateTxnSelection{journal: old, bridge: &updateTxnBridgeEvidence{current: old, old: old, count: count}}, nil
	}
	updateHoldCheck(t, f.recordUpdateAbort(t.Context(), subject.key, abort, read))
	return abort
}

func (f *updateProgressRecoveryFixture) terminal(t *testing.T, head updateTxnLink) updateTerminalRecord {
	t.Helper()
	record, raw, err := readUpdateTerminal(t.Context(), filepath.Join(f.dir, "terminal.json"), f.preparation, head, updateTerminalAborted)
	updateHoldCheck(t, err)
	if raw == nil {
		t.Fatal("the valid abort terminal did not stand")
	}
	return record
}

func TestUpdateProgressRecoveryEventOneCuts(t *testing.T) {
	line := progressTestLine(updateTxnFixture(1).progress.entries[0])
	for cut := -2; cut <= len(line); cut++ {
		name := fmt.Sprintf("line_bytes_%d", cut)
		switch cut {
		case -2:
			name = "proof_only"
		case -1:
			name = "event_file"
		}
		t.Run(name, func(t *testing.T) {
			f := newUpdateProgressRecoveryFixture(t)
			event := f.events[0]
			members := f.members(t)
			proof := updateEvidenceTestJSON(t, progressTestProof(event))
			event.proof = updateProgressDigest(proof)
			members["proof-01.json"] = string(proof)
			if cut != -2 {
				members["event-01.json"] = string(updateEvidenceTestJSON(t, newUpdateProgressRecord(event, line)))
			}
			surviving, wantPrefix := f.open+line[:max(cut, 0)], f.open
			t.Run("publication", func(t *testing.T) {
				want := updateRecoverySyncCount{file: 4, fileDone: 3, journal: 1, journalDone: 1, record: 2, recordDone: 2}
				if cut < 0 {
					records := cut + 3
					want = updateRecoverySyncCount{file: records + 1, fileDone: records + 1,
						journal: 1, journalDone: 1, record: records, recordDone: records - 1}
				}
				syncs := countUpdateRecoverySyncs(t, func(name string, attempt int) error {
					if cut < 0 && name == "record" && attempt == want.record {
						return errors.New("cut after progress record rename")
					}
					if cut >= 0 && name == "file" && attempt == want.file {
						// The canonical append reached the file but its barrier
						// failed. Retain just the bytes visible at this cut.
						path := f.cell.path(repairLog)
						if updateLogContents(t, path) != f.open+line {
							t.Fatal("line cut did not intercept the complete append before its barrier")
						}
						updateHoldCheck(t, os.Truncate(path, int64(len(surviving))))
						return errors.New("cut during progress line publication")
					}
					return nil
				})
				kind, body := progressTestBody(1)
				err := f.appendUpdateProgress(t.Context(), f.events[0], line, kind, body, updateFenceAcknowledgment{})
				if err == nil || *syncs != want {
					t.Fatal("publication did not stop at the selected record or append barrier")
				}
			})
			if updateLogContents(t, f.cell.path(repairLog)) != surviving {
				t.Fatal("publication cut did not leave the exact journal image")
			}
			f.assertMembers(t, members)
			f.reacquire(t)
			syncs := countUpdateRecoverySyncs(t, nil)
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			n := 0
			if cut == len(line) {
				n, wantPrefix = 1, surviving
			}
			assertUpdateRecoveryHead(t, &f, seen, n, updateTxnTailObserved, cut >= -1 && n == 0, cut == -2)
			if cut == -2 && seen.replay != (updateProgressReplay{number: 1, event: event.link.id, proof: string(proof)}) {
				t.Fatal("proof-only cut did not retain the exact replay identity and bytes")
			}
			if cut >= -1 && n == 0 && (seen.proposed != event || seen.suffix != (updateLogSuffix{event.subject.key.operation, line})) {
				t.Fatal("unlined event did not retain the exact proposal and suffix")
			}
			if *syncs != (updateRecoverySyncCount{}) || updateLogContents(t, f.cell.path(repairLog)) != surviving {
				t.Fatal("ordinary observation published or settled the surviving bytes")
			}
			settled, log, err := f.settle(t)
			updateHoldCheck(t, err)
			assertUpdateRecoveryHead(t, &f, settled, n, updateTxnCleanTail, cut >= -1 && n == 0, cut == -2)
			if log.tornTail || updateLogContents(t, f.cell.path(repairLog)) != wantPrefix ||
				*syncs != (updateRecoverySyncCount{file: 1, fileDone: 1, journal: 1, journalDone: 1}) {
				t.Fatal("fresh settlement did not preserve or trim to the exact prefix with both barriers")
			}
			f.assertMembers(t, members)
			if n == 1 {
				if settled.progress.entries[0] != event {
					t.Fatal("the surviving LF did not publish its exact complete event")
				}
				updateHoldCheck(t, os.WriteFile(f.path("proof", 1), []byte("{"), 0o600))
				f.reacquire(t)
				if _, err := f.observe(t); err == nil {
					t.Fatal("complete event one did not require its proof")
				}
				return
			}
			f.closeZeroProgressAbort(t, members, cut, syncs)
		})
	}
}

func (f *updateProgressRecoveryFixture) closeZeroProgressAbort(t *testing.T, members map[string]string, cut int, syncs *updateRecoverySyncCount) {
	t.Helper()
	var receipt updateTerminalRemoval
	f.advance(t, &receipt, updateTerminalFenceReplayed)
	wantFence := string(updateMaintenanceBytes(f.preparation.Fence))
	if got := updateLogContents(t, f.cell.path("journal", "maintenance.json")); got != wantFence {
		t.Fatal("terminal recovery failed to replay the exact prepared fence")
	}
	f.reacquire(t)
	f.checkReplayedEventOne(t, members, syncs)
	// Exercise each possible set of damaged leftovers after the second cut.
	if cut == -2 || cut%3 != 0 {
		updateHoldCheck(t, os.WriteFile(f.path("proof", 1), []byte("{"), 0o600))
		members["proof-01.json"] = "{"
	}
	if cut >= -1 && cut%3 != 1 {
		updateHoldCheck(t, os.WriteFile(f.path("event", 1), []byte("{"), 0o600))
		members["event-01.json"] = "{"
	}
	f.checkReplayedEventOne(t, members, syncs)
	abort := f.recordAbort(t, 0)
	members[updateAbortName] = string(updateDisposalRecordBytes(abort))
	f.advance(t, &receipt, updateTerminalWritten)
	record := f.terminal(t, updateTxnLink{id: f.events[0].subject.intent})
	members["terminal.json"] = string(updateEvidenceTestJSON(t, record))
	f.reacquire(t)
	f.advance(t, &receipt, updateTerminalFenceRemoved)
	f.advance(t, &receipt, updateTerminalClosed)
	if log := updateLogObserve(t, f.cell); !log.updateComplete || log.pending != nil || log.tornTail ||
		updateLogContents(t, f.cell.path(repairLog)) != f.open+record.logSuffix().line || !f.cell.updateFenceAbsent() {
		t.Fatal("zero-progress abort did not close with exactly the terminal line")
	}
	f.assertMembers(t, members)
}

func (f *updateProgressRecoveryFixture) checkReplayedEventOne(t *testing.T, members map[string]string, syncs *updateRecoverySyncCount) {
	t.Helper()
	opens := map[string]func() int{"proof": watchUpdateRecoveryOpens(t, f.path("proof", 1))}
	if _, present := members["event-01.json"]; present {
		opens["event"] = watchUpdateRecoveryOpens(t, f.path("event", 1))
	}
	assertUnopened := func() {
		t.Helper()
		for name, count := range opens {
			if count() != 0 {
				t.Fatalf("replayed fence reader opened orphan event-one %s", name)
			}
		}
	}
	before := *syncs
	seen, err := f.observe(t)
	assertUnopened()
	updateHoldCheck(t, err)
	assertUpdateRecoveryHead(t, f, seen, 0, updateTxnTailObserved, false, false)
	if *syncs != before {
		t.Fatal("observing the replayed fence synchronized the journal")
	}
	seen, _, err = f.settle(t)
	assertUnopened()
	updateHoldCheck(t, err)
	assertUpdateRecoveryHead(t, f, seen, 0, updateTxnCleanTail, false, false)
	before.file++
	before.fileDone++
	before.journal++
	before.journalDone++
	if *syncs != before || updateLogContents(t, f.cell.path(repairLog)) != f.open {
		t.Fatal("held observation under the replayed fence did not settle the unchanged prefix through both barriers")
	}
	f.assertMembers(t, members)
}

func TestUpdateProgressRecoveryFenceIdentity(t *testing.T) {
	for _, row := range []string{"exact", "other_operation", "changed_time", "unreadable", "different_spelling", "event_two"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressRecoveryFixture(t)
			fence := f.preparation.Fence
			mode := os.FileMode(0o600)
			switch row {
			case "other_operation":
				fence.OperationID = "update_aaaaaaaaaaaaaaaa"
			case "changed_time":
				fence.Since = fence.Since.Add(time.Nanosecond)
			case "unreadable":
				mode = 0o644
			case "event_two":
				event := f.events[1]
				f.seed(t, event, progressTestLine(event), true)
			}
			wire := updateMaintenanceBytes(fence)
			if row == "different_spelling" {
				wire = append(wire, '\n')
			}
			path := f.cell.path("journal", "maintenance.json")
			updateHoldCheck(t, os.WriteFile(path, wire, mode))
			updateHoldCheck(t, os.Chmod(path, mode))
			f.reacquire(t)
			if row == "different_spelling" {
				value, err := f.cell.readMaintenanceFence(t.Context())
				if err != nil || value == nil || *value != fence {
					t.Fatal("alternative fence spelling did not encode the exact prepared value")
				}
			}
			syncs := countUpdateRecoverySyncs(t, nil)
			seen, err := f.observe(t)
			if row == "exact" {
				updateHoldCheck(t, err)
				assertUpdateRecoveryHead(t, &f, seen, 0, updateTxnTailObserved, false, false)
			} else if err == nil || seen != (updateProgressObservation{}) {
				t.Fatal("zero-progress observation admitted invalid fence identity or a prohibited member")
			}
			if *syncs != (updateRecoverySyncCount{}) || updateLogContents(t, f.cell.path(repairLog)) != f.open {
				t.Fatal("fence inquiry changed or synchronized the journal")
			}
		})
	}
}

func TestUpdateProgressRecoveryRejectsTornProgress(t *testing.T) {
	for _, row := range []string{"different_byte", "no_members", "proof_only", "torn_opener", "standing_fence"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressRecoveryFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			f.seed(t, event, line, true)
			// Authenticate the same pair with an untorn prefix.
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			assertUpdateRecoveryHead(t, &f, seen, 0, updateTxnTailObserved, true, false)

			surviving := f.open + strings.TrimSuffix(line, "\n")
			switch row {
			case "different_byte":
				surviving = f.open + strings.Replace(strings.TrimSuffix(line, "\n"), "started", "startEd", 1)
				if surviving == f.open+strings.TrimSuffix(line, "\n") {
					t.Fatal("torn fixture did not change a surviving byte")
				}
			case "no_members", "proof_only":
				updateHoldCheck(t, os.Remove(f.path("event", 1)))
				if row == "no_members" {
					updateHoldCheck(t, os.Remove(f.path("proof", 1)))
				}
			case "torn_opener":
				surviving = strings.TrimSuffix(f.open, "\n")
				if !strings.HasPrefix(surviving, f.idle) {
					t.Fatal("opener cut lost the idle prefix")
				}
			case "standing_fence":
				updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
			}
			repairSeed(t, f.cell, surviving)
			f.reacquire(t)
			log := updateLogObserve(t, f.cell)
			if !log.tornTail || log.tornOpener != (row == "torn_opener") {
				t.Fatal("fixture did not produce the intended kind of tear")
			}
			members := f.members(t)
			syncs := countUpdateRecoverySyncs(t, nil)
			if seen, err := f.observe(t); err == nil || seen != (updateProgressObservation{}) {
				t.Error("ordinary observation admitted the invalid torn progress")
			}
			if seen, _, err := f.settle(t); err == nil || seen != (updateProgressObservation{}) {
				t.Error("held settlement admitted the invalid torn progress")
			}
			if *syncs != (updateRecoverySyncCount{}) || updateLogContents(t, f.cell.path(repairLog)) != surviving ||
				f.hold.RevalidatePair(t.Context(), f.cell.cfg.Root) != nil {
				t.Fatal("invalid torn progress crossed an effect or ended a healthy hold")
			}
			f.assertMembers(t, members)
		})
	}
}

func TestUpdateProgressRecoveryTornClose(t *testing.T) {
	for _, row := range []string{"matching_close", "different_terminal_time", "standing_fence", "damaged_terminal", "damaged_terminal_shadows_progress", "changed_closed_line", "closed_line", "trim_sync_cut"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressRecoveryFixture(t)
			event := f.events[0]
			progressLine := progressTestLine(event)
			updateHoldCheck(t, f.append(t, event, progressLine))
			prefix := f.open + progressLine
			var receipt updateTerminalRemoval
			f.advance(t, &receipt, updateTerminalFenceReplayed)
			f.advance(t, &receipt, updateTerminalWritten)
			record := f.terminal(t, event.link)
			f.advance(t, &receipt, updateTerminalFenceRemoved)
			// A valid next pair still supplies no closing suffix.
			next := f.events[1]
			f.seed(t, next, progressTestLine(next), true)
			closing := record.logSuffix().line
			surviving := prefix + strings.TrimSuffix(closing, "\n")
			path := filepath.Join(f.dir, "terminal.json")
			switch row {
			case "different_terminal_time":
				record.At = record.At.Add(time.Hour)
				updateHoldCheck(t, os.WriteFile(path, updateEvidenceTestJSON(t, record), 0o600))
				if f.terminal(t, event.link) != record || strings.HasPrefix(record.logSuffix().line, strings.TrimSuffix(closing, "\n")) {
					t.Fatal("changed terminal is not independently valid or does not differ in the surviving bytes")
				}
			case "standing_fence":
				updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(f.preparation.Fence), 0o600))
			case "damaged_terminal", "damaged_terminal_shadows_progress":
				updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
				if row == "damaged_terminal_shadows_progress" {
					updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(f.preparation.Fence), 0o600))
					surviving = prefix + strings.TrimSuffix(progressTestLine(next), "\n")
				}
			case "changed_closed_line":
				surviving = prefix + updateTerminalLine(record.At.Add(time.Hour))
			case "closed_line":
				surviving = prefix + closing
			}
			repairSeed(t, f.cell, surviving)
			f.reacquire(t)
			members := f.members(t)
			trimAtSync := false
			syncs := countUpdateRecoverySyncs(t, func(name string, n int) error {
				if row == "trim_sync_cut" && name == "file" && n == 1 {
					trimAtSync = updateLogContents(t, f.cell.path(repairLog)) == prefix
					return errors.New("cut during file sync after trim")
				}
				return nil
			})
			seen, after, err := f.settle(t)
			switch row {
			case "matching_close", "closed_line":
				updateHoldCheck(t, err)
				assertUpdateRecoveryHead(t, &f, seen, 1, updateTxnCleanTail, false, false)
				want := prefix
				if row == "closed_line" {
					want = surviving
				}
				if after.tornTail || updateLogContents(t, f.cell.path(repairLog)) != want ||
					*syncs != (updateRecoverySyncCount{file: 1, fileDone: 1, journal: 1, journalDone: 1}) {
					t.Fatal("terminal settlement did not keep its exact authenticated prefix and both barriers")
				}
			case "trim_sync_cut":
				if err == nil || seen != (updateProgressObservation{}) || !trimAtSync ||
					*syncs != (updateRecoverySyncCount{file: 1}) || f.hold.RevalidatePair(t.Context(), f.cell.cfg.Root) == nil {
					t.Fatal("failed sync did not leave exactly one attempted trim and an unusable hold")
				}
				f.reacquire(t)
				seen, after, err = f.settle(t)
				updateHoldCheck(t, err)
				assertUpdateRecoveryHead(t, &f, seen, 1, updateTxnCleanTail, false, false)
				if after.tornTail || updateLogContents(t, f.cell.path(repairLog)) != prefix ||
					*syncs != (updateRecoverySyncCount{file: 2, fileDone: 1, journal: 1, journalDone: 1}) {
					t.Fatal("successor did not settle the bytes that survived the cut after trim")
				}
			default:
				if err == nil || seen != (updateProgressObservation{}) || *syncs != (updateRecoverySyncCount{}) ||
					updateLogContents(t, f.cell.path(repairLog)) != surviving || f.hold.RevalidatePair(t.Context(), f.cell.cfg.Root) != nil {
					t.Fatal("invalid terminal evidence crossed an effect or ended a healthy hold")
				}
			}
			f.assertMembers(t, members)
		})
	}
}

func TestUpdateProgressRecoveryDisposal(t *testing.T) {
	for _, n := range []int{0, 1} {
		t.Run(fmt.Sprintf("complete_%d", n), func(t *testing.T) {
			f := newUpdateProgressRecoveryFixture(t)
			ctx := t.Context()
			prefix := f.open
			head := updateTxnLink{id: f.events[0].subject.intent}
			if n == 1 {
				event := f.events[0]
				line := progressTestLine(event)
				updateHoldCheck(t, f.append(t, event, line))
				prefix += line
				head = event.link
			}
			var receipt updateTerminalRemoval
			f.advance(t, &receipt, updateTerminalFenceReplayed)
			abort := f.recordAbort(t, uint64(n))
			event, next := f.events[n], n+1
			line := progressTestLine(event)
			f.seed(t, event, line, true)
			if n == 1 {
				seen, err := f.observe(t)
				updateHoldCheck(t, err)
				assertUpdateRecoveryHead(t, &f, seen, n, updateTxnTailObserved, true, false)
			}
			parent, err := os.Open(f.dir)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, parent.Close()) }()
			eventOpens := watchUpdateRecoveryOpens(t, f.path("event", next))
			proofOpens := watchUpdateRecoveryOpens(t, f.path("proof", next))
			assertDisposal := func(t *testing.T, logBytes string) {
				t.Helper()
				got, ticket, done, err := f.readUpdateDisposalRecords(ctx, parent, f.preparation)
				if eventOpens() != 0 || proofOpens() != 0 {
					t.Fatal("disposal opened an unlined next member")
				}
				if err != nil || got != abort || ticket != (updateDisposalTicket{}) || done ||
					updateLogContents(t, f.cell.path(repairLog)) != logBytes {
					t.Fatal("disposal lost the admitted abort count or changed the journal")
				}
			}
			t.Run("valid_proposal_before_terminal", func(t *testing.T) { assertDisposal(t, prefix) })
			updateHoldCheck(t, os.WriteFile(f.path("event", next), []byte("{"), 0o600))
			updateHoldCheck(t, os.WriteFile(f.path("proof", next), []byte("{"), 0o600))
			eventOpens()
			proofOpens()
			f.reacquire(t)
			t.Run("damaged_proposal_before_terminal", func(t *testing.T) { assertDisposal(t, prefix) })
			f.advance(t, &receipt, updateTerminalWritten)
			record := f.terminal(t, head)
			f.reacquire(t)
			t.Run("terminal_stands", func(t *testing.T) { assertDisposal(t, prefix) })
			f.advance(t, &receipt, updateTerminalFenceRemoved)
			f.reacquire(t)
			t.Run("fence_removed", func(t *testing.T) { assertDisposal(t, prefix) })
			f.advance(t, &receipt, updateTerminalFenceReplayed)
			f.advance(t, &receipt, updateTerminalFenceRemoved)
			f.advance(t, &receipt, updateTerminalClosed)
			closed := prefix + record.logSuffix().line
			f.reacquire(t)
			t.Run("closed", func(t *testing.T) { assertDisposal(t, closed) })
			if _, _, err := f.readUpdateDisposalProgress(ctx, parent, f.preparation, true); err == nil {
				t.Fatal("open-only disposal accepted a valid closed operation")
			}
			updateHoldCheck(t, os.Remove(f.path("event", next)))
			updateHoldCheck(t, os.Remove(f.path("proof", next)))
			disposalPath := filepath.Join(f.dir, updateAbortName)
			wrong := abort
			wrong.Events++
			updateHoldCheck(t, os.WriteFile(disposalPath, updateDisposalRecordBytes(wrong), 0o600))
			if _, _, _, err := f.readUpdateDisposalRecords(ctx, parent, f.preparation); err == nil {
				t.Fatal("disposal accepted a changed abort event count")
			}
			updateHoldCheck(t, os.WriteFile(disposalPath, updateDisposalRecordBytes(abort), 0o600))
			terminalPath := filepath.Join(f.dir, "terminal.json")
			badTerminal := record
			badTerminal.Events++
			updateHoldCheck(t, os.WriteFile(terminalPath, updateEvidenceTestJSON(t, badTerminal), 0o600))
			if _, _, err := f.settle(t); err == nil {
				t.Fatal("settlement accepted a changed terminal event count")
			}
			updateHoldCheck(t, os.WriteFile(terminalPath, updateEvidenceTestJSON(t, record), 0o600))
			if n > 0 {
				updateHoldCheck(t, os.WriteFile(f.path("proof", 1), []byte("{"), 0o600))
				if _, _, _, err := f.readUpdateDisposalRecords(ctx, parent, f.preparation); err == nil {
					t.Fatal("disposal did not authenticate the complete proof with the next pair absent")
				}
			}
		})
	}
}

func TestUpdateProgressRecoveryDisposalRefusesBeforePrefixRead(t *testing.T) {
	f := newUpdateProgressRecoveryFixture(t)
	ctx := t.Context()
	first, next := f.events[0], f.events[1]
	line := progressTestLine(first)
	updateHoldCheck(t, f.append(t, first, line))
	var receipt updateTerminalRemoval
	f.advance(t, &receipt, updateTerminalFenceReplayed)
	f.recordAbort(t, 1)
	nextLine := progressTestLine(next)
	f.seed(t, next, nextLine, true)
	torn := f.open + line + strings.TrimSuffix(nextLine, "\n")
	repairSeed(t, f.cell, torn)
	f.reacquire(t)
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	assertUpdateRecoveryHead(t, &f, seen, 1, updateTxnTailObserved, true, false)

	parent, err := os.Open(f.dir)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, parent.Close()) }()
	intentOpens := watchUpdateRecoveryOpens(t, filepath.Join(f.dir, updateOldJournalName))
	eventOpens := watchUpdateRecoveryOpens(t, f.path("event", 2))
	proofOpens := watchUpdateRecoveryOpens(t, f.path("proof", 2))
	_, _, err = f.readUpdateDisposalProgress(ctx, parent, f.preparation, false)
	if intentOpens() != 1 {
		t.Fatal("torn disposal entered the prefix reader after checking the preparation set")
	}
	if eventOpens() != 0 || proofOpens() != 0 || err == nil || updateLogContents(t, f.cell.path(repairLog)) != torn {
		t.Fatal("torn disposal read or changed the unlined proposal")
	}
}

func progressSettlementOpen(t *testing.T, torn bool) updateProgressRecoveryFixture {
	t.Helper()
	f := newUpdateProgressRecoveryFixture(t)
	if torn {
		event := f.events[0]
		line := progressTestLine(event)
		f.seed(t, event, line, true)
		repairSeed(t, f.cell, f.open+strings.TrimSuffix(line, "\n"))
	}
	return f
}

func TestUpdateProgressSettlementRequiresWritingStore(t *testing.T) {
	for _, branch := range []string{"open", "closed", "trim"} {
		for _, authority := range []string{"nil", "zero", "read-only", "other-cell", "other-pair", "lost-installation",
			"lost-pair", "replaced-root", "changed-marker", "lost-cold", "unproved", "proved"} {
			t.Run(branch+"/"+authority, func(t *testing.T) {
				torn := branch == "trim"
				f := progressSettlementOpen(t, torn)
				s, event, prefix := f.updateStore, f.events[0], f.open
				subject := event.subject
				path := s.cell.path(repairLog)
				if branch == "closed" {
					prefix += journalUpdateTestStep("operation", "done")
					repairSeed(t, s.cell, prefix)
					subject = updateTxnSubject{}
				}
				log := updateLogObserve(t, s.cell)
				if log.tornTail != torn || log.updateComplete != (branch == "closed") {
					t.Fatal("fixture did not reach the requested settlement branch")
				}
				original := updateLogContents(t, path)
				members := f.members(t)
				candidate := s
				store, hold := &candidate, s.hold
				checks, wantChecks := 0, 0
				candidate.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					checks++
					if authority == "lost-installation" {
						return errUpdateStoreScope
					}
					return s.installation.RevalidateInstallation(ctx, root)
				})
				restore := func() {}
				switch authority {
				case "nil":
					store = nil
				case "zero":
					store = &updateStore{}
				case "read-only":
					candidate.installation = nil
				case "other-cell":
					candidate.cell = &Cell{cfg: s.cell.cfg}
				case "other-pair":
					hold = &UpdateHold{root: s.scope.Root}
				case "lost-installation":
					wantChecks = 1
					updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
				case "lost-pair":
					restore = commandAuthorityExchange(t, s.cell, updateHoldRunFile)
					wantChecks = 1
				case "replaced-root":
					root := s.scope.Root
					saved := root + ".saved"
					updateHoldCheck(t, os.Rename(root, saved))
					updateHoldCheck(t, os.Mkdir(root, 0o700))
					restore = func() {
						updateHoldCheck(t, os.Remove(root))
						updateHoldCheck(t, os.Rename(saved, root))
					}
					wantChecks = 1
				case "changed-marker":
					marker := s.cell.path(updateHoldMarker)
					data, err := os.ReadFile(marker)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.WriteFile(marker, []byte("{}"), 0o600))
					restore = func() { updateHoldCheck(t, os.WriteFile(marker, data, 0o600)) }
					wantChecks = 1
				case "lost-cold":
					updateHoldCheck(t, s.cold.hostSession.(updateOpenTestHost).guard.Close())
					wantChecks = 1
				case "unproved":
					s.hold.MarkPublicationUnproved()
					updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.scope.Root))
					updateHoldCheck(t, s.installation.RevalidateInstallation(t.Context(), s.scope.Root))
					updateHoldCheck(t, s.cold.checkUpdateColdHolds(t.Context()))
				case "proved":
					s.hold.MarkPublicationAttempted()
					wantChecks = 6
					if torn {
						wantChecks++
					}
					if branch == "closed" {
						wantChecks--
					}
				}
				effects := updateOpenEffects(t, &s)
				got, after, err := s.cell.settleUpdateProgress(t.Context(), hold, log, subject, store)
				restore()
				if authority == "proved" {
					updateHoldCheck(t, err)
					if after.tornTail || after.updateComplete != log.updateComplete ||
						(branch != "closed" && (got.progress.head != event.previous || got.progress.tail != updateTxnCleanTail || got.acked)) ||
						(branch == "closed" && got != (updateProgressObservation{})) ||
						!slices.Equal(effects.calls, []string{"idle-file", "idle-directory"}) {
						t.Fatal("proved acquisition did not settle with exactly one file and directory sync")
					}
					original = prefix
				} else if err == nil || got != (updateProgressObservation{}) || after.length != 0 || len(effects.calls) != 0 {
					t.Fatal("unusable store reached settlement or attempted an effect")
				}
				if checks != wantChecks {
					t.Fatalf("installation checks = %d, want %d including the settlement entrance", checks, wantChecks)
				}
				if updateLogContents(t, path) != original || !maps.Equal(f.members(t), members) {
					t.Fatal("settlement changed journal bytes outside the authenticated truncation")
				}
			})
		}
	}
}

func TestUpdateProgressSettlementWithoutBoundColdSource(t *testing.T) {
	f := progressSettlementOpen(t, false)
	s, event, prefix := f.updateStore, f.events[0], f.open
	closeUpdateOpenFixture(t, s)
	fresh := openUpdateStoreFixture(t, s.cell)
	effects := updateOpenEffects(t, &fresh)
	seen, _, err := fresh.cell.settleUpdateProgress(t.Context(), fresh.hold, updateLogObserve(t, s.cell), event.subject, &fresh)
	updateHoldCheck(t, err)
	if fresh.cold != nil || seen.progress.tail != updateTxnCleanTail || seen.progress.head != event.previous ||
		!slices.Equal(effects.calls, []string{"idle-file", "idle-directory"}) ||
		updateLogContents(t, fresh.cell.path(repairLog)) != prefix {
		t.Fatal("permitted lower-level writing store did not settle the exact prefix")
	}
}

func TestUpdateProgressSettlementFailedPublicationEndsHold(t *testing.T) {
	for _, cut := range []string{"file-sync", "directory-sync", "journal-reread", "final-store-check"} {
		t.Run(cut, func(t *testing.T) {
			f := progressSettlementOpen(t, true)
			s, event, prefix := f.updateStore, f.events[0], f.open
			path := s.cell.path(repairLog)
			before := f.members(t)
			log := updateLogObserve(t, s.cell)
			effects := updateOpenEffects(t, &s)
			candidate := s
			completed, afterDirectory := 0, 0
			var restore func()
			candidate.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				if completed == 2 {
					afterDirectory++
					// The writer's reread succeeds. Lose the hold at the
					// settlement reader's final check of the full store.
					if cut == "final-store-check" && afterDirectory == 2 {
						updateHoldCheck(t, s.cold.hostSession.(updateOpenTestHost).guard.Close())
					}
				}
				return s.installation.RevalidateInstallation(ctx, root)
			})
			cutError := errors.New("settlement cut")
			effects.barrier = func(name string, after bool) error {
				if !after {
					if updateLogContents(t, path) != prefix {
						t.Fatal("sync was attempted before the authenticated trim")
					}
					if name == "idle-file" && cut == "file-sync" || name == "idle-directory" && cut == "directory-sync" {
						return cutError
					}
					return nil
				}
				completed++
				if name == "idle-directory" && cut == "journal-reread" {
					restore = commandAuthorityExchange(t, s.cell, repairLog)
				}
				return nil
			}
			seen, failed, err := s.cell.settleUpdateProgress(t.Context(), s.hold, log, event.subject, &candidate)
			if restore != nil {
				restore()
			}
			want := []string{"idle-file", "idle-directory"}
			wantCompleted := 2
			switch cut {
			case "file-sync":
				want = want[:1]
				wantCompleted = 0
			case "directory-sync":
				wantCompleted = 1
			}
			if err == nil || seen != (updateProgressObservation{}) || failed.length != 0 ||
				!slices.Equal(effects.calls, want) || completed != wantCompleted ||
				(cut == "final-store-check" && afterDirectory != 2) {
				t.Fatal("failed publication exposed a clean prefix or performed the wrong syncs or final checks")
			}
			if s.hold.RevalidatePair(t.Context(), s.scope.Root) == nil {
				t.Fatal("failed admitted publication left the old holder usable")
			}
			got := updateLogObserve(t, s.cell)
			if _, _, err := s.cell.settleUpdateProgress(t.Context(), s.hold, got, event.subject, &s); err == nil ||
				!slices.Equal(effects.calls, want) {
				t.Fatal("failed holder attempted a second publication")
			}
			effects.restore()
			closeUpdateOpenFixture(t, s)
			fresh := reopenUpdateOpenFixture(t, s.cell)
			effects = updateOpenEffects(t, &fresh)
			seen, after, err := fresh.cell.settleUpdateProgress(t.Context(), fresh.hold, got, event.subject, &fresh)
			updateHoldCheck(t, err)
			if after.tornTail || seen.progress.tail != updateTxnCleanTail || seen.progress.head != event.previous ||
				seen.acked || seen.proposed.link != event.link || seen.suffix.line != progressTestLine(event) ||
				!slices.Equal(effects.calls, []string{"idle-file", "idle-directory"}) ||
				updateLogContents(t, path) != prefix || !maps.Equal(f.members(t), before) {
				t.Fatal("next holder did not settle precisely the remaining prefix and proposal")
			}
		})
	}
}
