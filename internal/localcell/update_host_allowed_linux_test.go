//go:build linux

package localcell

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// These rows are the effects that a starting host may have on an update that a
// command left open. The command builds the state, the host takes over once.

// endStartingUpdateRow demands the hold that still works and the staging area
// that no allowed effect may touch.
func endStartingUpdateRow(t *testing.T, s updateStore, stage map[string]updateHoldTreeEntry) {
	t.Helper()
	assertStartingUpdateStoreUsable(t, s)
	assertStartingUpdateStageUnchanged(t, s.cell, stage)
}

func assertStartingUpdateAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("starting host left %s in place: %v", filepath.Base(path), err)
		}
	}
}

func TestStartingUpdateAllowedJournal(t *testing.T) {
	fixture := func(t *testing.T) updateProgressFixture {
		t.Helper()
		f := newUpdateProgressFixture(t)
		for _, event := range f.events[:3] {
			updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
		}
		return f
	}
	t.Run("cut_line", func(t *testing.T) {
		f := fixture(t)
		line := progressTestLine(f.events[2])
		prefix, whole := strings.CutSuffix(updateLogContents(t, f.cell.path(repairLog)), line)
		if !whole || prefix != f.open+progressTestLine(f.events[0])+progressTestLine(f.events[1]) {
			t.Fatal("fixture did not write the opening and three lines")
		}
		repairSeed(t, f.cell, prefix+line[:len(line)/2])
		records := make(map[string]os.FileInfo)
		contents := make(map[string]string)
		for _, path := range []string{f.path("event", 3), f.path("proof", 3)} {
			info, err := os.Lstat(path)
			updateHoldCheck(t, err)
			records[path], contents[path] = info, updateLogContents(t, path)
		}
		seedStartingUpdateStage(t, f.cell, f.preparation.OperationID)
		f.updateStore, _ = startingUpdateTestStore(t, f.updateStore, nil, false)
		log := updateLogObserve(t, f.cell)
		if !log.tornTail {
			t.Fatal("fixture did not leave a torn third line")
		}
		subject := f.events[0].subject
		stage := startingUpdateStageTree(t, f.cell)
		settled, settledLog, err := f.cell.settleUpdateProgress(t.Context(), f.hold, log, subject, &f.updateStore)
		if err != nil {
			t.Fatalf("starting host did not settle the torn line: %v", err)
		}
		scanned, ok := updateTxnScan(subject, settled.progress)
		if !ok || scanned.head != f.events[1].link || settled.progress.tail != updateTxnCleanTail || settledLog.tornTail {
			t.Error("starting host did not settle the prefix of two whole events")
		}
		if updateLogContents(t, f.cell.path(repairLog)) != prefix {
			t.Error("starting host did not leave exactly the opening and two lines")
		}
		for path, before := range records {
			after, err := os.Lstat(path)
			updateHoldCheck(t, err)
			if !os.SameFile(before, after) || updateLogContents(t, path) != contents[path] {
				t.Errorf("settling the torn line changed %s", filepath.Base(path))
			}
		}
		endStartingUpdateRow(t, f.updateStore, stage)
	})
	t.Run("fence_again", func(t *testing.T) {
		f := fixture(t)
		seedStartingUpdateStage(t, f.cell, f.preparation.OperationID)
		f.updateStore, _ = startingUpdateTestStore(t, f.updateStore, nil, false)
		path := f.cell.path("journal", "maintenance.json")
		updateHoldCheck(t, os.Remove(path))
		stage := startingUpdateStageTree(t, f.cell)
		publish := func(fence string) os.FileInfo {
			t.Helper()
			if err := f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)); err != nil {
				t.Fatalf("starting host did not publish the %s fence: %v", fence, err)
			}
			if updateLogContents(t, path) != string(updateMaintenanceBytes(f.preparation.Fence)) {
				t.Fatal("starting host published another fence than the recorded one")
			}
			info, err := os.Lstat(path)
			updateHoldCheck(t, err)
			return info
		}
		first := publish("absent")
		if !os.SameFile(first, publish("standing")) {
			t.Error("settling the standing fence replaced its file")
		}
		endStartingUpdateRow(t, f.updateStore, stage)
	})
}

func TestStartingUpdateAllowedReserve(t *testing.T) {
	requireStartingUpdateReserveVolume(t, t.TempDir())
	f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
	ctx := t.Context()
	updateHoldCheck(t, f.create(ctx))
	seedStartingUpdateStage(t, f.store.cell, f.key.operation)
	f.store, _ = startingUpdateTestStore(t, f.store, nil, false)
	stage := startingUpdateStageTree(t, f.store.cell)
	updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
	for i, reason := range []updateReserveReason{updateReserveForward, updateReserveAbort} {
		if err := f.store.releaseUpdateReserve(ctx, f.key, reason, f.block, 1); err != nil {
			t.Fatalf("starting host did not release settlement piece %d: %v", i+1, err)
		}
		if !f.hasReleased(f.checkDiskState(t), i+1, 0) {
			t.Fatalf("starting host did not release exactly %d settlement pieces", i+1)
		}
	}
	if err := f.store.disposeUpdateReserve(ctx, f.key); err != nil {
		t.Fatalf("starting host did not dispose of the reserve: %v", err)
	}
	assertStartingUpdateAbsent(t, f.dir)
	endStartingUpdateRow(t, f.store, stage)
}

func TestStartingUpdateAllowedCopy(t *testing.T) {
	requireStartingUpdateReserveVolume(t, t.TempDir())
	f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
	updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
	seedStartingUpdateStage(t, f.store.cell, f.key.operation)
	startingUpdateTestCopy(t, &f)
	stage := startingUpdateStageTree(t, f.store.cell)
	before := updateHoldTree(t, f.store.cell)
	f.expect(t, updateCopyComplete)
	updateHoldUnchanged(t, f.store.cell, before)
	endStartingUpdateRow(t, f.store, stage)
}

func TestStartingUpdateAllowedDeparture(t *testing.T) {
	t.Run("never_started", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		scope := f.intent.Scope
		seedStartingUpdateStage(t, f.store.cell, scope.Operation)
		f.store, _ = startingUpdateTestStore(t, f.store, nil, false)
		stage := startingUpdateStageTree(t, f.store.cell)
		ctx := t.Context()
		for _, row := range []struct {
			name   string
			reason updateExitReason
			hard   bool
			stop   func() updatePGStopResult
		}{
			{"abort", updateExitAbort, false, func() updatePGStopResult {
				return f.store.stopUpdatePostgres(ctx, scope, updateExitAbort, nil, nil)
			}},
			{"commit", updateExitCommit, false, func() updatePGStopResult {
				return f.store.stopUpdatePostgres(ctx, scope, updateExitCommit, nil, nil)
			}},
			{"hard abort", updateExitAbort, true, func() updatePGStopResult {
				return f.store.hardAbortUpdatePostgres(ctx, scope, nil)
			}},
		} {
			got := row.stop()
			if got.state != updatePGStopNotStarted || got.allGone == nil {
				t.Fatalf("starting-host %s did not prove that PostgreSQL never started: state %d", row.name, got.state)
			}
			if got.allGone.hold != f.store.hold || got.allGone.scope != scope || got.allGone.reason != row.reason ||
				len(got.allGone.attempts) != 0 || got.mayBeDirty != row.hard {
				t.Errorf("starting-host %s returned another departure than its own", row.name)
			}
		}
		endStartingUpdateRow(t, f.store, stage)
	})
	t.Run("live_server_program", func(t *testing.T) {
		old, intent, _, _ := newUpdateExitFixture(t)
		intent.Role, intent.Number = "server", 0
		child := startUpdateExitChild(t, "ordinary")
		permitUpdateExitChild(t, old, intent, child)
		seedStartingUpdateStage(t, old.cell, intent.Scope.Operation)
		s, _ := startingUpdateTestStore(t, old, nil, false)
		expected := []updateExitExpectation{{intent.Attempt, intent.Role, updatePermitPermitted}}
		stage := startingUpdateStageTree(t, s.cell)
		restricted := s.proveUpdateRestrictedExit(t.Context(), intent.Scope, updateExitCommit, expected)
		if !restricted.restrictedGone {
			_, alive, err := processIdentity(child.pid)
			t.Fatalf("starting host did not end the recorded server program: alive %t, %v", alive, err)
		}
		if restricted.allGone != nil {
			t.Error("the restricted departure claimed that every program is gone")
		}
		select {
		case <-child.done:
		case <-time.After(5 * time.Second):
			t.Fatal("the proved server program did not exit")
		}
		got := s.stopUpdatePostgres(t.Context(), intent.Scope, updateExitCommit, expected, nil)
		if got.state != updatePGStopNotStarted || got.allGone == nil {
			t.Fatalf("starting host did not complete the departure: state %d", got.state)
		}
		if got.allGone.hold != s.hold || got.allGone.scope != intent.Scope || got.allGone.reason != updateExitCommit ||
			!slices.Equal(got.allGone.attempts, []string{intent.Attempt}) || got.mayBeDirty {
			t.Error("the complete departure did not name this hold and exactly the recorded attempt")
		}
		endStartingUpdateRow(t, s, stage)
	})
	t.Run("recorded_recovery", func(t *testing.T) {
		requireStartingUpdateReserveVolume(t, t.TempDir())
		f := newUpdatePGDirectionFixtureWith(t, update.HandoffCommitted, 17, nil, updatePGDepartureFixtureOptions{originalEarlierBoot: true})
		child, start := f.recovery(t, false)
		last, final := f.input.attempts.lastPG, f.finalFor(t, start)
		writeUpdateTicketEvidence(t, f.finalForPath(start.Attempt), final)
		writeUpdateTicketEvidence(t, f.finalPath(), f.finalFor(t, f.target.Start))
		f.stoppedControl(t, "shut down")
		seedStartingUpdateStage(t, f.store.cell, f.key.operation)
		startingUpdateTestCopy(t, &f.updateCopyTestFixture)
		stage := startingUpdateStageTree(t, f.store.cell)
		f.rereadAttempts(t, true)
		if f.input.attempts.lastPG != last || f.input.attempts.state != updateAttemptPostgresLive {
			t.Fatal("fixture did not take over beside the living recovery")
		}
		got, err := f.store.departUpdatePostgres(t.Context(), f.input, nil, nil)
		if err != nil {
			t.Fatalf("starting host did not end the recorded recovery: %v", err)
		}
		if got.stopped.state != updatePGStopClean || got.stopped.allGone == nil ||
			got.stopped.allGone.hold != f.store.hold || got.stopped.allGone.scope != f.permitScope() ||
			got.stopped.allGone.reason != updateExitCommit {
			t.Error("the departure is not a clean commit-side stop under the starting hold")
		}
		if got.last != last || got.final != final || got.needsRecovery {
			t.Error("the departure lost the last start or its final record")
		}
		f.requireSignals(t, strconv.Itoa(child.pid)+" interrupt")
		endStartingUpdateRow(t, f.store, stage)
	})
}

func TestStartingUpdateAllowedSettings(t *testing.T) {
	old, start, op, pg := newUpdatePGPreflightFixture(t)
	ctx, scope := t.Context(), start.intent.Scope
	config := filepath.Join(op, updatePGConfigDir)
	profile, err := renderUpdatePGConfig(start.inventory.settings, start.roles)
	updateHoldCheck(t, err)
	updateHoldCheck(t, old.prepareUpdatePGProfile(ctx, config, filepath.Join(config, updatePGSocketDir), profile, false))
	inventory := writeUpdatePGOrdinaryProfile(t, pg)
	inventory.CheckpointID = scope.Operation
	seedStartingUpdateStage(t, old.cell, scope.Operation)
	s, _ := startingUpdateTestStore(t, old, nil, false)
	stage := startingUpdateStageTree(t, s.cell)
	gone := &updateAllGone{scope: scope, hold: s.hold, reason: updateExitCommit}
	if err := s.removeUpdatePGSettings(ctx, scope, updatePGStopResult{
		updateExitResult: updateExitResult{state: updatePGStopClean, allGone: gone},
	}, inventory); err != nil {
		t.Fatalf("starting host did not remove the private settings: %v", err)
	}
	assertStartingUpdateAbsent(t, config)
	endStartingUpdateRow(t, s, stage)
}

func TestStartingUpdateAllowedRemainder(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	op := filepath.Dir(f.copyDir)
	config, log := filepath.Join(op, updatePGConfigDir), filepath.Join(op, updateProcessLogName)
	updateHoldCheck(t, os.MkdirAll(filepath.Join(config, updatePGSocketDir), 0o700))
	updateHoldCheck(t, os.WriteFile(log, nil, 0o600))
	seedStartingUpdateStage(t, f.store.cell, f.key.operation)
	startingUpdateTestCopy(t, &f.updateCopyTestFixture)
	stage := startingUpdateStageTree(t, f.store.cell)
	f.runToTerminal(t, true)
	assertStartingUpdateAbsent(t, config, log, f.copyDir)
	endStartingUpdateRow(t, f.store, stage)
}

func TestStartingUpdateAllowedCustody(t *testing.T) {
	requireStartingUpdateReserveVolume(t, t.TempDir())
	f := newUpdateCustodyFixture(t, 17)
	seedStartingUpdateStage(t, f.store.cell, f.key.operation)
	startingUpdateTestCopy(t, &f.updateCopyTestFixture)
	stage := startingUpdateStageTree(t, f.store.cell)
	f.depart(t)
	if err := f.settle(t); err != nil {
		t.Fatalf("starting host did not settle the custody: %v", err)
	}
	f.assertAbsent(t)
	first := f.ready(t)
	if again := f.ready(t); again != first || f.roomCalls != 1 {
		t.Errorf("the repeated call gave another ticket or asked for room again: %d questions", f.roomCalls)
	}
	endStartingUpdateRow(t, f.store, stage)
}

func TestStartingUpdateAllowedRecoveryStart(t *testing.T) {
	for _, row := range []string{"own_departure", "departure_of_the_command"} {
		t.Run(row, func(t *testing.T) {
			requireStartingUpdateReserveVolume(t, t.TempDir())
			f := newUpdateForwardPGFixture(t, true)
			updateHoldCheck(t, os.Remove(f.finalPath()))
			seedStartingUpdateStage(t, f.store.cell, f.key.operation)
			startingUpdateTestCopy(t, &f.updateCopyTestFixture)
			stage := startingUpdateStageTree(t, f.store.cell)
			if row == "own_departure" {
				f.depart(t)
				prior := f.gone.lastPG.Intent
				f.starts(t, updatePGStopClean, 2, prior.Program, prior.ProgramDigest)
			} else {
				updateHoldCheck(t, os.Remove(f.store.cell.path(f.gone.lastPG.Intent.Program)))
				f.refuse(t, f.stop(updatePGStopClean), errUpdatePGForeign)
			}
			endStartingUpdateRow(t, f.store, stage)
		})
	}
}

func TestStartingUpdateAllowedEnd(t *testing.T) {
	for _, row := range []struct {
		name, direction string
		events          int
		torn            bool
	}{
		{"abort", updateTerminalAborted, 3, false},
		{"commit", updateTerminalCommitted, updateTxnEventLimit, false},
		{"abort_torn_first_line", updateTerminalAborted, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, row.direction, row.events)
			if row.torn {
				event := f.events[0]
				line := progressTestLine(event)
				f.seed(t, event, line, true)
				repairSeed(t, f.cell, f.prefix+line[:len(line)/2])
			}
			seedStartingUpdateStage(t, f.cell, f.preparation.OperationID)
			// The receipt for the removed fence names this one store.
			f.updateStore, _ = startingUpdateTestStore(t, f.updateStore, nil, false)
			stage := startingUpdateStageTree(t, f.cell)
			f.step(t, updateTerminalFenceReplayed)
			f.assertFence(t, true)
			if updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
				t.Fatal("the first step did not leave exactly the whole lines")
			}
			f.step(t, updateTerminalWritten)
			record, _ := f.terminal(t)
			if record.Events != uint64(row.events) || record.Direction != row.direction {
				t.Errorf("the terminal record says %s after %d events", record.Direction, record.Events)
			}
			f.step(t, updateTerminalFenceRemoved)
			f.assertFence(t, false)
			f.step(t, updateTerminalClosed)
			f.assertEnd(t, record)
			closed := updateLogObserve(t, f.cell)
			f.step(t, updateTerminalClosed)
			f.assertEnd(t, record)
			if !sameUpdateLogFile(closed.nameFile, updateLogObserve(t, f.cell).nameFile) {
				t.Error("the repeated last step changed the journal")
			}
			endStartingUpdateRow(t, f.updateStore, stage)
		})
	}
}

// startingUpdateNativeStage reads only the staging area. A living server
// changes its own files while the whole cell would be read.
func startingUpdateNativeStage(t *testing.T, c *Cell, operation string) map[string]updateHoldTreeEntry {
	t.Helper()
	stage := make(map[string]updateHoldTreeEntry)
	for _, root := range []string{
		c.path("payload"), c.path("journal", "updates", operation, "claims"), c.path("journal", "updates", "tickets"),
	} {
		updateHoldCheck(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			stat := info.Sys().(*syscall.Stat_t)
			item := updateHoldTreeEntry{mode: info.Mode(), ctime: stat.Ctim, mtime: stat.Mtim}
			if info.Mode().IsRegular() {
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				item.data = string(raw)
			}
			stage[path] = item
			return nil
		}))
	}
	return stage
}

func endStartingUpdateNative(t *testing.T, s updateStore, operation string, stage map[string]updateHoldTreeEntry) {
	t.Helper()
	if !s.heldByStartingHost() {
		t.Error("the native row did not run under a starting pair")
	}
	assertStartingUpdateStoreUsable(t, s)
	if !maps.Equal(stage, startingUpdateNativeStage(t, s.cell, operation)) {
		t.Error("starting host changed payload, claims, or staging tickets")
	}
}
