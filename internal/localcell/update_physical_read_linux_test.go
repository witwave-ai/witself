//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func physicalTestQuiet(t *testing.T, s *updateCommandScope) port.Subject {
	t.Helper()
	subject := normalizeTestRead(t, s).Subject
	for range 4 {
		got, err := s.normalizeCommandOpening(s.ctx, subject)
		updateHoldCheck(t, err)
		if !got.Changed {
			return subject
		}
	}
	t.Fatal("normalization did not reach a quiet opening")
	return port.Subject{}
}

func physicalTestObserve(t *testing.T, s *updateCommandScope, subject port.Subject, selection update.NextSelection, census processCensusReader) (port.Physical, error) {
	t.Helper()
	var got port.Physical
	err := s.withCommandRead(s.ctx, func() error {
		var err error
		got, err = s.observeCommandPhysical(s.ctx, subject, selection, census)
		return err
	})
	return got, err
}

func physicalTestSyncs(t *testing.T) (*normalizeSyncCounts, *int) {
	t.Helper()
	counts := normalizeTestSyncs(t)
	effects := new(int)
	old := afterUpdateDisposalRecordEffect
	t.Cleanup(func() { afterUpdateDisposalRecordEffect = old })
	afterUpdateDisposalRecordEffect = func(name, site string) error {
		*effects++
		if old != nil {
			return old(name, site)
		}
		return nil
	}
	return counts, effects
}

func physicalTestAssert(t *testing.T, s *updateCommandScope, subject port.Subject, selection update.NextSelection, census processCensusReader,
	want port.Physical, wantSyncs normalizeSyncCounts) port.Physical {
	t.Helper()
	before := updateHoldTree(t, s.store.cell)
	counts, effects := physicalTestSyncs(t)
	got, err := physicalTestObserve(t, s, subject, selection, census)
	if *counts != wantSyncs || *effects != 0 {
		t.Fatalf("physical reading synced %+v with %d decision effects, want %+v and zero", *counts, *effects, wantSyncs)
	}
	updateHoldCheck(t, err)
	if got != want {
		t.Fatalf("physical reading = %+v, want %+v", got, want)
	}
	updateHoldUnchanged(t, s.store.cell, before)
	return got
}

func physicalTestOpen(events int, fence update.NextFence) update.NextFacts {
	return update.NextFacts{
		Mark: update.NextAbsent, Prefix: update.NextExact, Suffix: update.NextAbsent,
		Operation: update.NextOpen, Fence: fence, Events: update.NextCount(events + 1),
	}
}

func TestReadUpdatePhysicalFrame(t *testing.T) {
	for _, row := range []string{
		"removal_begun", "removal_other", "idle", "torn_opener", "pending_prefix", "new_log_with_fence_receipt",
		"torn_line", "foreign_fence", "absent_fence", "empty_selection", "intent_selection", "other_selection",
	} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 1)
			s := normalizeTestScope(t, f.updateStore)
			selection := update.NextUntouched
			var subject port.Subject
			var want update.NextFacts
			switch row {
			case "removal_begun", "removal_other":
				updateHoldCheck(t, os.Mkdir(f.cell.path("pg"), 0o700))
				subject = port.Subject{ID: "unrelated", Generation: 72}
				want.Mark = update.NextExact
				if row == "removal_other" {
					updateHoldCheck(t, os.Mkdir(f.cell.path("pg", "PG_VERSION"), 0o700))
					want.Mark = update.NextOther
				}
			case "idle", "torn_opener":
				normalizeTestPG(t, f.cell)
				want.Mark, want.Fence, want.Operation = update.NextAbsent, update.NextFenceAbsent, update.NextNoOperation
				if row == "idle" {
					seedUpdateReapIdleJournal(t, f.updateStore)
				} else {
					repairSeed(t, f.cell, f.open[:len(f.open)-1])
					want.Operation = update.NextTornOpener
				}
			default:
				normalizeTestPG(t, f.cell)
				subject = physicalTestQuiet(t, s)
				want = physicalTestOpen(1, update.NextFenceExact)
				fence := f.cell.path("journal", "maintenance.json")
				switch row {
				case "pending_prefix":
					s = normalizeTestScope(t, *s.store)
					want.Prefix, want.Fence = update.NextPending, update.NextFenceUnsynced
				case "new_log_with_fence_receipt":
					event := f.events[1]
					updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
					want.Prefix, want.Events = update.NextPending, 3
				case "torn_line":
					event := f.events[1]
					line := progressTestLine(event)
					f.seed(t, event, line, true)
					path := f.cell.path(repairLog)
					repairSeed(t, f.cell, updateLogContents(t, path)+line[:len(line)-1])
					want.Prefix, want.Suffix = update.NextPending, update.NextExact
				case "foreign_fence":
					foreign := f.preparation.Fence
					foreign.Since = foreign.Since.Add(time.Second)
					normalizeTestPutFence(t, f.updateProgressFixture, foreign)
					want.Fence = update.NextFenceForeign
				case "absent_fence":
					updateHoldCheck(t, os.Remove(fence))
					want.Fence = update.NextFenceAbsent
				case "empty_selection":
					selection = ""
				case "intent_selection":
					selection = update.NextIntent
				case "other_selection":
					selection = update.NextOtherSelection
				}
			}
			physicalTestAssert(t, s, subject, selection, f.proc, port.Physical{Facts: want}, normalizeSyncCounts{})
		})
	}
}

func TestReadUpdatePhysicalSubject(t *testing.T) {
	for _, row := range []string{"other_id", "other_generation"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 1)
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			good := physicalTestQuiet(t, s)
			wrong := good
			if row == "other_id" {
				wrong.ID += "a"
			} else {
				wrong.Generation++
			}
			before := updateHoldTree(t, f.cell)
			counts, effects := physicalTestSyncs(t)
			got, err := physicalTestObserve(t, s, wrong, update.NextUntouched, f.proc)
			if *counts != (normalizeSyncCounts{}) || *effects != 0 {
				t.Fatal("reading synced the log before refusing a mismatched subject")
			}
			if err == nil || got != (port.Physical{}) {
				t.Fatal("mismatched subject did not return an error and zero facts")
			}
			updateHoldUnchanged(t, f.cell, before)
		})
	}
}

func TestReadUpdatePhysicalQuietOpen(t *testing.T) {
	for _, row := range []struct {
		events, permits int
		selection       update.NextSelection
		programs        update.NextPrograms
		abort           update.NextProof
	}{
		{0, 0, update.NextUntouched, update.NextNever, update.NextExact},
		{5, 0, update.NextUntouched, update.NextNever, update.NextAbsent},
		{9, 0, update.NextStaged, update.NextNever, update.NextAbsent},
		{12, 2, update.NextPrestaged, update.NextDeparted, update.NextAbsent},
		{16, 4, update.NextDiscarded, update.NextDeparted, update.NextAbsent},
		{16, 4, update.NextCommit, update.NextDeparted, update.NextAbsent},
		{17, 4, update.NextCommit, update.NextDeparted, update.NextAbsent},
		{18, 4, update.NextCommit, update.NextDeparted, update.NextAbsent},
	} {
		t.Run(fmt.Sprintf("%s_%d", row.selection, row.events), func(t *testing.T) {
			f := newUpdateAttemptFixture(t, row.events)
			f.required(row.permits)
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)
			if row.abort == update.NextExact {
				physicalTestWriteAbort(t, *s.store, f.dir, 0)
			}
			want := physicalTestOpen(row.events, update.NextFenceExact)
			want.Abort, want.Disposal = row.abort, update.NextNoDisposal
			want.TerminalAbort, want.TerminalForward = update.NextAbsent, update.NextAbsent
			want.Programs = row.programs
			physicalTestAssert(t, s, subject, row.selection, f.proc, port.Physical{Facts: want}, normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func physicalTestWriteAbort(t *testing.T, store updateStore, dir string, events uint64) {
	t.Helper()
	prep, plan, err := store.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)
	revision := prep.StopEpoch
	if !plan.TargetStaged && events >= 9 {
		revision++
	}
	record := updateAbortDecision{
		Operation: prep.OperationID, Generation: prep.Fence.Generation, Events: events,
		Selected: plan.updateReferenceSource().generation, Revision: revision, Reason: updateAbortFailedStep,
	}
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updateAbortName), updateDisposalRecordBytes(record), 0o600))
}

func TestReadUpdatePhysicalReopens(t *testing.T) {
	for _, row := range []string{"equal_fence_replacement", "database_mark_changes"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 5)
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)
			realSync := syncFile
			t.Cleanup(func() { syncFile = realSync })
			cut := false
			syncFile = func(file *os.File) error {
				if !cut {
					cut = true
					if row == "equal_fence_replacement" {
						path := f.cell.path("journal", "maintenance.json")
						raw, err := os.ReadFile(path)
						updateHoldCheck(t, err)
						updateHoldCheck(t, os.WriteFile(path+".replacement", raw, 0o600))
						updateHoldCheck(t, os.Rename(path+".replacement", path))
					} else {
						updateHoldCheck(t, os.Remove(f.cell.path("pg", "PG_VERSION")))
					}
				}
				return realSync(file)
			}
			got, err := physicalTestObserve(t, s, subject, update.NextUntouched, f.proc)
			if !cut || err == nil || got != (port.Physical{}) {
				t.Fatal("a changed opening did not return an error and zero facts after the sync seam")
			}
		})
	}
}

func TestReadUpdatePhysicalDirectionContradictions(t *testing.T) {
	for _, row := range []struct {
		name, terminal                       string
		events                               int
		selection                            update.NextSelection
		abort, terminalAbort, terminalCommit update.NextProof
		disposal                             update.NextDisposal
	}{
		{"valid_abort", "", 16, update.NextCommit, update.NextExact, update.NextAbsent, update.NextAbsent, update.NextNoDisposal},
		{"invalidated_abort", "", 17, update.NextCommit, update.NextOther, update.NextAbsent, update.NextAbsent, update.NextDisposalOther},
		{"aborted_terminal", updateTerminalAborted, 16, update.NextCommit, update.NextAbsent, update.NextExact, update.NextAbsent, update.NextNoDisposal},
		{"committed_terminal", updateTerminalCommitted, 18, update.NextDiscarded, update.NextAbsent, update.NextAbsent, update.NextExact, update.NextNoDisposal},
	} {
		t.Run(row.name, func(t *testing.T) {
			var f updateProgressFixture
			if row.terminal != "" {
				terminal := newUpdateTerminalFixture(t, row.terminal, row.events)
				terminal.step(t, updateTerminalFenceReplayed)
				terminal.step(t, updateTerminalWritten)
				f = terminal.updateProgressFixture
			} else {
				f = newUpdateAttemptFixture(t, row.events).updateProgressFixture
				physicalTestWriteAbort(t, f.updateStore, f.dir, 16)
			}
			normalizeTestPG(t, f.cell)
			writePhysicalRequiredPermits(t, f)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)

			want := physicalTestOpen(row.events, update.NextFenceExact)
			want.Abort, want.Disposal = row.abort, row.disposal
			want.TerminalAbort, want.TerminalForward = row.terminalAbort, row.terminalCommit
			want.Programs = update.NextDeparted
			physical := physicalTestAssert(t, s, subject, row.selection, newUpdateAttemptCensus(t),
				port.Physical{Facts: want}, normalizeSyncCounts{file: 1, journal: 1})
			if row.selection == update.NextDiscarded {
				return
			}
			facts := physical.Facts
			facts.Selection, facts.Admission, facts.Reserve = row.selection, update.NextExact, update.NextAbsent
			facts.Entry, facts.Binding, facts.Asker = update.NextResult, update.NextResult, update.NextCommand
			facts.Candidate, facts.SQL, facts.Settings, facts.Ticket = update.NextClean, update.NextExact, update.NextExact, update.NextExact
			facts.Layout, facts.LayoutDurable = update.NextSecondMove, update.NextExact
			facts.Manifest, facts.Reference, facts.ReferenceDurable = update.NextResult, update.NextResult, update.NextExact
			if step, reason := update.NextUpdateStep(facts); step != update.NextHold || reason != "settlement direction" {
				t.Fatalf("direction contradiction decided %d with reason %q, want a hold for settlement direction", step, reason)
			}
		})
	}
}

func writePhysicalRequiredPermits(t *testing.T, f updateProgressFixture) {
	t.Helper()
	intent := updatePermitFixtureIntent()
	intent.Scope = updatePermitScope{f.scope.InstallationID, f.preparation.OperationID, f.preparation.Initial.Counter, f.preparation.Data}
	intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	attempts := updateAttemptFixture{updateProgressFixture: f, t: t, intent: intent, permits: filepath.Join(f.dir, "permits")}
	attempts.required(4)
}

func newReadPhysicalClosed(t *testing.T, direction string, events int) *updateTerminalFixture {
	t.Helper()
	f := newUpdateTerminalFixture(t, direction, events)
	normalizeTestPG(t, f.cell)
	if f.cold == nil {
		f.bindStopped(t)
	}
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	f.step(t, updateTerminalClosed)
	return f
}

func TestReadUpdatePhysicalClosed(t *testing.T) {
	for _, direction := range []struct {
		record string
		events int
		want   update.NextOperation
	}{
		{updateTerminalAborted, 5, update.NextClosedAbort},
		{updateTerminalCommitted, 18, update.NextClosedForward},
	} {
		t.Run(direction.record, func(t *testing.T) {
			f := newReadPhysicalClosed(t, direction.record, direction.events)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)
			want := port.Physical{Facts: update.NextFacts{
				Mark: update.NextAbsent, Prefix: update.NextExact, Fence: update.NextFenceAbsent, Operation: direction.want,
			}}
			assert := func(t *testing.T) {
				t.Helper()
				physicalTestAssert(t, s, subject, update.NextCommit, newUpdateAttemptCensus(t), want, normalizeSyncCounts{file: 1, journal: 1})
			}
			t.Run("plain", assert)
			t.Run("damaged_abort", func(t *testing.T) {
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateAbortName), []byte("damaged"), 0o600))
				assert(t)
			})
			reserve := filepath.Join(f.dir, "reserve")
			t.Run("whole_reserve", func(t *testing.T) {
				physicalTestSeedReserve(t, *s.store, f.dir, reserve)
				assert(t)
			})
			t.Run("partial_reserve", func(t *testing.T) {
				updateHoldCheck(t, os.Truncate(filepath.Join(reserve, updateReserveWorkingName), 0))
				updateHoldCheck(t, os.Remove(filepath.Join(reserve, updateReserveNames()[0])))
				assert(t)
			})
			t.Run("foreign_reserve", func(t *testing.T) {
				updateHoldCheck(t, os.RemoveAll(reserve))
				updateHoldCheck(t, os.WriteFile(reserve, []byte("foreign"), 0o600))
				assert(t)
			})
			t.Run("absent_reserve", func(t *testing.T) {
				updateHoldCheck(t, os.Remove(reserve))
				assert(t)
			})
			t.Run("ordinary_work_changes_owner", func(t *testing.T) {
				manifest, err := readManifest(t.Context(), f.cell.cfg.Root)
				updateHoldCheck(t, err)
				manifest.CreatedAt = manifest.CreatedAt.Add(time.Second)
				raw, err := json.Marshal(manifest)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.cell.path("manifest.json"), raw, 0o600))
				f.successor(t)
				if f.preparation.Owner.Evidence() == f.owner {
					t.Fatal("fixture did not change the stable owner evidence")
				}
				s = normalizeTestScope(t, f.updateStore)
				physicalTestQuiet(t, s)
				assert(t)
			})
		})
	}
}

func physicalTestSeedReserve(t *testing.T, store updateStore, dir, reserve string) {
	t.Helper()
	prep, plan, err := store.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)
	record := updateReserveRecord{
		Operation: prep.OperationID, Generation: prep.Initial.Counter, BlockSize: plan.ReserveBlockSize,
		WorkingBytes: plan.ReservedBytes, SettlementBytes: plan.SettlementBytes, Pieces: update.ReservePieces,
	}
	raw, err := json.Marshal(record)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Mkdir(reserve, 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(reserve, updateReserveRecordName), raw, 0o600))
	for i, name := range updateReserveNames() {
		files := make([]byte, record.reserveFileLimit(i))
		updateHoldCheck(t, os.WriteFile(filepath.Join(reserve, name), files, 0o600))
	}
}

func TestReadUpdatePhysicalClosedWithFence(t *testing.T) {
	f := newReadPhysicalClosed(t, updateTerminalAborted, 5)
	updateHoldCheck(t, os.WriteFile(f.fence, updateMaintenanceBytes(f.preparation.Fence), 0o600))
	s := normalizeTestScope(t, f.updateStore)
	subject := physicalTestQuiet(t, s)
	want := port.Physical{Facts: update.NextFacts{Mark: update.NextAbsent, Prefix: update.NextPending, Fence: update.NextFenceForeign}}
	physicalTestAssert(t, s, subject, update.NextUntouched, newUpdateAttemptCensus(t), want, normalizeSyncCounts{})
	if step, _ := update.NextUpdateStep(want.Facts); step != update.NextUnfinished {
		t.Fatalf("a fence beside the closed line decided %d, want unfinished", step)
	}
}

func TestReadUpdatePhysicalProgramProjection(t *testing.T) {
	for _, row := range []struct {
		name, role string
		state      updateAttemptState
		want       update.NextPrograms
	}{
		{"never", "", updateAttemptNeverLaunched, update.NextNever},
		{"restricted", "migrator", updateAttemptRestrictedLive, update.NextRestricted},
		{"recovery_pending", updatePGPermitRole(true), updateAttemptRestrictedLive, update.NextRecoveryPending},
		{"private_pg", "", updateAttemptPostgresLive, update.NextPrivatePG},
		{"departed", "", updateAttemptDeparted, update.NextDeparted},
		{"unproved", "", updateAttemptUnproved, update.NextDepartureUnproved},
		{"unknown", "", updateAttemptState(255), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			const named = "attempt_named"
			got := updatePhysicalPrograms(updateAttemptFacts{
				state: row.state, attempt: named, attempts: map[string]updatePermitObservation{
					named:           {Intent: updatePermitIntent{Role: row.role}},
					"attempt_other": {Intent: updatePermitIntent{Role: updatePGPermitRole(row.role != updatePGPermitRole(true))}},
				},
			})
			if got != row.want {
				t.Fatalf("program projection = %q, want %q", got, row.want)
			}
		})
	}
}

func TestReadUpdatePhysicalPrograms(t *testing.T) {
	for _, row := range []struct {
		name      string
		programs  update.NextPrograms
		selection update.NextSelection
	}{
		{"no_permits", update.NextNever, update.NextStaged},
		{"departed", update.NextDeparted, update.NextCommit},
		{"live_launcher", update.NextRestricted, update.NextStaged},
		{"permitted_server", update.NextPrivatePG, update.NextStaged},
		{"recovery_intent", update.NextRecoveryPending, update.NextCommit},
		{"unproved_departure", update.NextDepartureUnproved, update.NextStaged},
	} {
		t.Run(row.name, func(t *testing.T) {
			events := 11
			var f attemptProcessFixture
			if row.selection == update.NextCommit {
				events = 17
				base := newUpdateAttemptFixture(t, events)
				base.required(4)
				base.intent.Attempt, base.intent.Role, base.intent.Number = "attempt_eeeeeeeeeeeeeeee", updatePGPermitRole(true), 2
				base.intent.Namespace = base.proc.namespace
				var err error
				base.intent.Boot, err = serviceBootID()
				updateHoldCheck(t, err)
				f = attemptProcessFixture{updateAttemptFixture: base, fake: base.proc}
			} else {
				f = newAttemptProcessFixture(t)
			}
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)
			switch row.name {
			case "live_launcher", "recovery_intent":
				child := startUpdateExitChild(t, "ordinary")
				f.intent.ParentPID, f.intent.ParentIdentity = child.pid, child.birth
				attemptProcessAdd(f.fake, child.pid, child.birth, "/", "/usr/bin/launcher")
				f.put(t, updatePermitIntentOnly, updateExitChild{})
			case "permitted_server":
				child := startUpdateExitChild(t, "ordinary")
				f.intent.Role, f.intent.Number = updatePGPermitRole(false), 1
				f.put(t, updatePermitPermitted, child)
				attemptProcessAdd(f.fake, child.pid, child.birth, f.dir, "/usr/bin/postgres")
			case "unproved_departure":
				attemptProcessLateSurvivor(f.fake, f.dir)
			}
			want := physicalTestOpen(events, update.NextFenceExact)
			want.Abort, want.Disposal = update.NextAbsent, update.NextNoDisposal
			want.TerminalAbort, want.TerminalForward = update.NextAbsent, update.NextAbsent
			want.Programs = row.programs
			physicalTestAssert(t, s, subject, row.selection, f.fake, port.Physical{Facts: want}, normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func TestReadUpdatePhysicalReaderFailure(t *testing.T) {
	for _, row := range []string{"permit_only", "permit_and_disposal"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 16)
			f.required(4)
			normalizeTestPG(t, f.cell)
			s := normalizeTestScope(t, f.updateStore)
			subject := physicalTestQuiet(t, s)
			physicalTestWriteAbort(t, *s.store, f.dir, 16)
			permit := filepath.Join(f.permits, updateAttemptFixtureExpected[0].attempt, updatePermitFiles[2])
			updateHoldCheck(t, os.WriteFile(permit, []byte("damaged"), 0o600))
			want := physicalTestOpen(16, update.NextFenceExact)
			want.Abort, want.Disposal = update.NextExact, update.NextNoDisposal
			if row == "permit_and_disposal" {
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateDisposalName), []byte("damaged"), 0o600))
				want.Disposal = update.NextDisposalOther
			}
			want.TerminalAbort, want.TerminalForward = update.NextAbsent, update.NextAbsent
			physicalTestAssert(t, s, subject, update.NextDiscarded, f.proc,
				port.Physical{Facts: want, Cause: errUpdateStoreRecord}, normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func TestReadUpdatePhysicalOrigin(t *testing.T) {
	f := newPrivatePGOriginFixture(t, true)
	normalizeTestPG(t, f.cell)
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		f.launch(t, updatePGPermitRole(false), 1, updateAttemptFixtureExpected[0].attempt)
		for _, want := range updateAttemptFixtureExpected[1:] {
			f.write(f.record(want), updatePermitPermitted)
		}
		f.appendTo(t, 11, 17)
		s := &updateCommandScope{store: &f.updateStore, ctx: f.ctx}
		subject := physicalTestQuiet(t, s)
		got, err := physicalTestObserve(t, s, subject, update.NextCommit, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != 0 || got.Cause != nil {
			t.Fatalf("launching hold read programs %q, origin %d, cause %v; want private PostgreSQL, unread origin and no cause", got.Facts.Programs, got.Facts.PGLaunchedHere, got.Cause)
		}
	}))
	f.acquireAgain(t)
	updateHoldCheck(t, f.withHost(t, func() {
		s := &updateCommandScope{store: &f.updateStore, ctx: f.ctx}
		subject := physicalTestQuiet(t, s)
		got, err := physicalTestObserve(t, s, subject, update.NextCommit, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != update.NextAbsent || got.Cause != nil {
			t.Fatalf("new hold read programs %q, origin %d, cause %v; want private PostgreSQL, absent origin and no cause", got.Facts.Programs, got.Facts.PGLaunchedHere, got.Cause)
		}
		got, err = physicalTestObserve(t, s, subject, update.NextDiscarded, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != 0 || got.Cause != nil {
			t.Fatal("the abort reading claimed launch authorship")
		}
	}))
}

func TestReadUpdatePhysicalOriginSkipsDepartedPrograms(t *testing.T) {
	f := newUpdateAttemptFixture(t, 16)
	f.required(4)
	normalizeTestPG(t, f.cell)
	checks := 0
	store := f.updateStore
	cold := *store.cold
	cold.hostSession = updateColdTestHost(func(context.Context, string) error {
		checks++
		return nil
	})
	store.cold = &cold
	s := normalizeTestScope(t, store)
	subject := physicalTestQuiet(t, s)
	read := func(selection update.NextSelection) int {
		checks = 0
		got, err := physicalTestObserve(t, s, subject, selection, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextDeparted || got.Facts.PGLaunchedHere != 0 || got.Cause != nil {
			t.Fatal("a departed attempt produced private PostgreSQL launch evidence")
		}
		return checks
	}
	if forward, abort := read(update.NextCommit), read(update.NextDiscarded); forward != abort {
		t.Fatalf("departed attempts rechecked the host %d times forward and %d times on abort, want the same count", forward, abort)
	}
}

func TestReadUpdatePhysicalSettlementFailure(t *testing.T) {
	f := newUpdateAttemptFixture(t, 5)
	normalizeTestPG(t, f.cell)
	s := normalizeTestScope(t, f.updateStore)
	subject := physicalTestQuiet(t, s)
	before := updateHoldTree(t, f.cell)
	realSync := syncFile
	t.Cleanup(func() { syncFile = realSync })
	calls := 0
	syncFile = func(file *os.File) error {
		calls++
		if calls == 1 {
			return errors.New("injected log sync failure")
		}
		return realSync(file)
	}
	got, err := physicalTestObserve(t, s, subject, update.NextUntouched, f.proc)
	if calls != 1 || err == nil || got != (port.Physical{}) {
		t.Fatal("failed settlement did not return an error and zero facts")
	}
	got, err = physicalTestObserve(t, s, subject, update.NextUntouched, f.proc)
	if calls != 1 || err == nil || got != (port.Physical{}) {
		t.Fatal("the command scope accepted another read after failed settlement")
	}
	updateHoldUnchanged(t, f.cell, before)
}
