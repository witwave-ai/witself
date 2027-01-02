//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"golang.org/x/sys/unix"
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

func physicalTestObserve(t *testing.T, s *updateCommandScope, subject port.Subject, selection update.NextSelection, shortage port.Shortage, census processCensusReader) (port.Physical, error) {
	t.Helper()
	var got port.Physical
	err := s.withCommandRead(s.ctx, func() error {
		var err error
		got, err = s.observeCommandPhysical(s.ctx, subject, selection, shortage, census)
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

func physicalTestAssert(t *testing.T, s *updateCommandScope, subject port.Subject, selection update.NextSelection, shortage port.Shortage, census processCensusReader,
	want port.Physical, wantSyncs normalizeSyncCounts) port.Physical {
	t.Helper()
	before := updateHoldTree(t, s.store.cell)
	counts, effects := physicalTestSyncs(t)
	got, err := physicalTestObserve(t, s, subject, selection, shortage, census)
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

// physicalTestReserve expects the reserve that the fixture left: a whole one
// beside a copy, otherwise none.
func physicalTestReserve(t *testing.T, s *updateCommandScope, dir string, want port.Physical) port.Physical {
	t.Helper()
	parent, err := os.Open(dir)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, parent.Close()) }()
	block, err := updateReserveVolume(parent)
	if err != nil {
		if want.Cause == nil {
			want.Cause = err
		}
		return want
	}
	_, plan, err := s.store.readUpdatePreparationSet(s.ctx, dir)
	updateHoldCheck(t, err)
	want.Facts.Reserve = update.NextAbsent
	if info, err := os.Lstat(filepath.Join(dir, "reserve")); err == nil && info.IsDir() {
		want.Facts.Reserve = update.NextExact
	} else if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	if plan.ReserveBlockSize != block {
		want.Facts.Reserve = update.NextOther
		if want.Cause == nil {
			want.Cause = errUpdateReserveInvalid
		}
	}
	return want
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
			physicalTestAssert(t, s, subject, selection, port.Shortage{}, f.proc, port.Physical{Facts: want}, normalizeSyncCounts{})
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
			got, err := physicalTestObserve(t, s, wrong, update.NextUntouched, port.Shortage{}, f.proc)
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

// These frame fixtures have a root mark but no usable copy or control data.
func physicalTestPlaceholderData(facts *update.NextFacts, selection update.NextSelection) error {
	facts.Candidate, facts.Layout = update.NextNoCandidate, update.NextOtherLayout
	if selection == update.NextCommit {
		facts.Ticket = update.NextAbsent
		return errUpdateLandIdentity
	}
	facts.Manifest, facts.Reference, facts.ReferenceDurable = update.NextOriginal, update.NextOtherVersion, update.NextPending
	if facts.Events == update.NextCount(18+1) {
		facts.Reference = update.NextMissingVersion
	}
	return errUpdateDisposalSource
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
			cause := physicalTestPlaceholderData(&want, row.selection)
			physicalTestAssert(t, s, subject, row.selection, port.Shortage{}, f.proc,
				physicalTestReserve(t, s, f.dir, port.Physical{Facts: want, Cause: cause}), normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func TestReadUpdatePhysicalReserveThroughEntrance(t *testing.T) {
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(t.TempDir(), &volume))
	if volume.Type != unix.EXT4_SUPER_MAGIC {
		t.Skip("physical reserve fixture needs ext4 temporary storage")
	}
	f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking, func(prep *updatePreparationInput) {
		prep.Initial.Lineage, prep.Initial.Data = update.FirstReference(prep.Initial.Scope.InstallationID, prep.plan.SourceGeneration, prep.plan.SourceReceipt)
	}))
	updateHoldCheck(t, os.Remove(f.store.cell.path("journal", "maintenance.json")))
	s := normalizeTestScope(t, f.store)
	subject := physicalTestQuiet(t, s)
	for _, row := range []struct {
		name     string
		shortage port.Shortage
		reserve  update.NextProof
		short    bool
		step     update.NextStep
		cause    error
	}{
		{"no_shortage", port.Shortage{}, update.NextExact, false, update.NextRecordAbort, nil},
		{"covered_shortage", port.Shortage{Bytes: f.block, Inodes: 1}, update.NextPending, false, update.NextReleaseReserve, nil},
		{"uncovered_shortage", port.Shortage{Inodes: update.ReservePieces + 1}, update.NextExact, true, update.NextRecordAbort, nil},
		{"invalid_reserve", port.Shortage{Bytes: 1}, update.NextOther, false, update.NextHold, errUpdateReserveInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.cause != nil {
				updateHoldCheck(t, os.Chmod(filepath.Join(filepath.Dir(f.copyDir), "reserve"), 0o755))
			}
			before := updateHoldTree(t, f.store.cell)
			counts, effects := physicalTestSyncs(t)
			got, err := s.readCommandPhysical(s.ctx, subject, update.NextUntouched, row.shortage)
			updateHoldCheck(t, err)
			if got.Facts.Reserve != row.reserve || got.Short != row.short || got.Cause != row.cause {
				t.Fatalf("entrance read reserve %d, short %t, cause %v; want reserve %d, short %t, cause %v",
					got.Facts.Reserve, got.Short, got.Cause, row.reserve, row.short, row.cause)
			}
			if *counts != (normalizeSyncCounts{file: 1, journal: 1}) || *effects != 0 {
				t.Fatalf("physical reading synced %+v with %d decision effects, want one log sync, one journal sync and zero decision effects", *counts, *effects)
			}
			facts := got.Facts
			facts.Selection, facts.Admission, facts.Asker = update.NextUntouched, update.NextExact, update.NextCommand
			facts.Entry, facts.Binding = update.NextOriginal, update.NextNotApplicable
			facts.Layout, facts.Manifest = update.NextSourceLayout, update.NextOriginal
			facts.Reference, facts.ReferenceDurable = update.NextOriginal, update.NextExact
			if step, reason := update.NextUpdateStep(facts); step != row.step {
				t.Fatalf("shortage judged %d with reason %q, want %d", step, reason, row.step)
			}
			updateHoldUnchanged(t, f.store.cell, before)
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
			got, err := physicalTestObserve(t, s, subject, update.NextUntouched, port.Shortage{}, f.proc)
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
			cause := physicalTestPlaceholderData(&want, row.selection)
			physical := physicalTestAssert(t, s, subject, row.selection, port.Shortage{}, newUpdateAttemptCensus(t),
				physicalTestReserve(t, s, f.dir, port.Physical{Facts: want, Cause: cause}), normalizeSyncCounts{file: 1, journal: 1})
			if row.selection == update.NextDiscarded {
				return
			}
			facts := physical.Facts
			facts.Selection, facts.Admission = row.selection, update.NextExact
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
				physicalTestAssert(t, s, subject, update.NextCommit, port.Shortage{Bytes: 1, Inodes: 1}, newUpdateAttemptCensus(t),
					want, normalizeSyncCounts{file: 1, journal: 1})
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
	physicalTestAssert(t, s, subject, update.NextUntouched, port.Shortage{}, newUpdateAttemptCensus(t), want, normalizeSyncCounts{})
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
			cause := physicalTestPlaceholderData(&want, row.selection)
			physicalTestAssert(t, s, subject, row.selection, port.Shortage{}, f.fake,
				physicalTestReserve(t, s, f.dir, port.Physical{Facts: want, Cause: cause}), normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func TestReadUpdatePhysicalReaderFailure(t *testing.T) {
	for _, row := range []string{"permit_only", "permit_and_disposal", "permit_and_reserve"} {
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
			_ = physicalTestPlaceholderData(&want, update.NextDiscarded)
			physical := physicalTestReserve(t, s, f.dir, port.Physical{Facts: want, Cause: errUpdateStoreRecord})
			if row == "permit_and_reserve" {
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, "reserve"), []byte("foreign"), 0o600))
				if physical.Facts.Reserve == update.NextAbsent {
					physical.Facts.Reserve = update.NextOther
				}
			}
			physicalTestAssert(t, s, subject, update.NextDiscarded, port.Shortage{}, f.proc,
				physical, normalizeSyncCounts{file: 1, journal: 1})
		})
	}
}

func TestReadUpdatePhysicalOrigin(t *testing.T) {
	f := newPrivatePGOriginFixture(t, true)
	normalizeTestPG(t, f.cell)
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		process := f.launch(t, updatePGPermitRole(false), 1, updateAttemptFixtureExpected[0].attempt)
		for _, want := range updateAttemptFixtureExpected[1:] {
			f.write(f.record(want), updatePermitPermitted)
		}
		f.appendTo(t, 11, 17)
		s := &updateCommandScope{store: &f.updateStore, ctx: f.ctx}
		subject := physicalTestQuiet(t, s)
		got, err := physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != 0 || got.Cause != errUpdateLandIdentity {
			t.Fatalf("launching hold read programs %q, origin %d, cause %v; want private PostgreSQL, unread origin and a layout refusal", got.Facts.Programs, got.Facts.PGLaunchedHere, got.Cause)
		}
		s.candidate.process = process
		got, err = physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != update.NextExact || got.Cause != errUpdateLandIdentity {
			t.Fatalf("launching hold with retained process read programs %q, origin %d, cause %v; want private PostgreSQL, exact origin and a layout refusal", got.Facts.Programs, got.Facts.PGLaunchedHere, got.Cause)
		}
	}))
	f.acquireAgain(t)
	updateHoldCheck(t, f.withHost(t, func() {
		s := &updateCommandScope{store: &f.updateStore, ctx: f.ctx}
		subject := physicalTestQuiet(t, s)
		got, err := physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != update.NextAbsent || got.Cause != errUpdateLandIdentity {
			t.Fatalf("new hold read programs %q, origin %d, cause %v; want private PostgreSQL, absent origin and a layout refusal", got.Facts.Programs, got.Facts.PGLaunchedHere, got.Cause)
		}
		got, err = physicalTestObserve(t, s, subject, update.NextDiscarded, port.Shortage{}, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextPrivatePG || got.Facts.PGLaunchedHere != 0 || got.Cause != errUpdateDisposalSource {
			t.Fatal("the abort reading claimed launch authorship")
		}
	}))
}

func TestReadUpdatePhysicalOriginSkipsDepartedPrograms(t *testing.T) {
	f := newUpdateAttemptFixture(t, 16)
	f.required(4)
	normalizeTestPG(t, f.cell)
	s := normalizeTestScope(t, f.updateStore)
	subject := physicalTestQuiet(t, s)
	for _, selection := range []update.NextSelection{update.NextCommit, update.NextDiscarded} {
		got, err := physicalTestObserve(t, s, subject, selection, port.Shortage{}, f.proc)
		updateHoldCheck(t, err)
		if got.Facts.Programs != update.NextDeparted || got.Facts.PGLaunchedHere != 0 {
			t.Fatal("a departed attempt produced private PostgreSQL launch evidence")
		}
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
	got, err := physicalTestObserve(t, s, subject, update.NextUntouched, port.Shortage{}, f.proc)
	if calls != 1 || err == nil || got != (port.Physical{}) {
		t.Fatal("failed settlement did not return an error and zero facts")
	}
	got, err = physicalTestObserve(t, s, subject, update.NextUntouched, port.Shortage{}, f.proc)
	if calls != 1 || err == nil || got != (port.Physical{}) {
		t.Fatal("the command scope accepted another read after failed settlement")
	}
	updateHoldUnchanged(t, f.cell, before)
}

// Use the landing fixture's compatible manifest and replace its synthetic commit
// proof with the binding of the actual complete health observation.
func newPhysicalLandingFixture(t *testing.T, options updateLandingStepOptions) *updateLandingStepFixture {
	t.Helper()
	options.saveHead16 = true
	options.issueTicket = func(*testing.T, *updateTicketFixture) {}
	f := newUpdateLandingStepFixture(t, options)
	p := f.progressFixture(t)
	permits := updateAttemptFixture{updateProgressFixture: *p, t: t, intent: updatePermitFixtureIntent(), permits: filepath.Join(p.dir, "permits")}
	permits.intent.Scope = f.permitScope()
	permits.intent.Boot, permits.intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	for _, want := range updateAttemptFixtureExpected[1:] {
		permits.write(permits.record(want), updatePermitPermitted)
	}
	f.depart(t)
	physicalTestCommit(t, f)
	return f
}

func physicalTestAtHealth(t *testing.T, f *updateLandingStepFixture) {
	t.Helper()
	p := f.progressFixture(t)
	repairSeed(t, p.cell, string(f.head16))
	updateHoldCheck(t, os.Remove(p.path("event", 17)))
	updateHoldCheck(t, os.Remove(p.path("proof", 17)))
}

func physicalTestCommit(t *testing.T, f *updateLandingStepFixture) {
	t.Helper()
	physicalTestCommitBinding(t, f, func(*update.Binding) {})
}

func physicalTestCommitBinding(t *testing.T, f *updateLandingStepFixture, edit func(*update.Binding)) {
	t.Helper()
	p := f.progressFixture(t)
	if len(updateLogObserve(t, p.cell).lines) == 17 {
		physicalTestAtHealth(t, f)
	}
	seen, _, err := p.cell.settleUpdateProgress(t.Context(), p.hold, updateLogObserve(t, p.cell), p.events[0].subject, &p.updateStore)
	updateHoldCheck(t, err)
	if seen.progress.head.revision != 16 {
		t.Fatal("commit fixture did not reach complete health")
	}
	evidence := updateEvidenceFixture{updateProgressFixture: *p, plan: f.plan}
	binding := evidence.referenceBinding(seen.progress.entries[15])
	edit(&binding)
	target := update.BindingCommitment(binding)
	selection := evidence.selection(update.HandoffCommitted, false, seen)
	kind, body, err := update.CommitProgress(selection.Revision, target, update.Digest([]byte(selection.Receipt)))
	updateHoldCheck(t, err)
	event := p.events[16]
	updateHoldCheck(t, p.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, updateFenceAcknowledgment{}))
}

// newPhysicalLandedFixture ends at complete event 18: both moves, the manifest
// and the reference come from the landing step itself.
func newPhysicalLandedFixture(t *testing.T, options updateLandingStepOptions) *updateLandingStepFixture {
	t.Helper()
	f := newPhysicalLandingFixture(t, options)
	f.ready(t)
	physicalTestLand(t, f)
	f.progress(t, 18)
	return f
}

func physicalTestLand(t *testing.T, f *updateLandingStepFixture) *updateLandingPublicationReceipt {
	t.Helper()
	receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateLandHooks{})
	updateHoldCheck(t, err)
	f.assertReceipt(t, receipt)
	f.assertPublished(t)
	return receipt
}

type physicalControlFixture struct{ state, calls string }

func newPhysicalControlFixture(t *testing.T, f *updateTicketFixture) physicalControlFixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "lcf2-control-")
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(dir)) })
	c := physicalControlFixture{state: filepath.Join(dir, "state"), calls: filepath.Join(dir, "calls")}
	c.report(t, "shut down")
	image := fmt.Appendf(nil, `#!/bin/sh
[ -f "$2/global/pg_control" ] && [ -r "$2/global/pg_control" ] || exit 1
printf x >> %q
IFS= read -r state < %q || exit 1
printf '%%s\n' 'pg_control version number: 1300' 'Catalog version number: 202307071' \
 'Database system identifier: 7161146583039329445' "Database cluster state: $state" 'Latest checkpoint location: 0/12000' \
 'max_connections setting: 10' 'max_worker_processes setting: 1' 'max_wal_senders setting: 0' \
 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64'
`, c.calls, c.state)
	writeUpdateTargetControl(t, &f.store, updateTicketFixtureProgram, image)
	f.controlDigest = f.store.targetControlDigest
	return c
}

func (c physicalControlFixture) report(t *testing.T, state string) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(c.state, []byte(state+"\n"), 0o600))
}

func (c physicalControlFixture) count(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(c.calls)
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	return len(raw)
}

func physicalTestOpenData(events int, programs update.NextPrograms) update.NextFacts {
	f := physicalTestOpen(events, update.NextFenceExact)
	f.Abort, f.Disposal = update.NextAbsent, update.NextNoDisposal
	f.TerminalAbort, f.TerminalForward = update.NextAbsent, update.NextAbsent
	f.Programs = programs
	// The copy fixture makes its reserve in full before it copies.
	f.Reserve = update.NextExact
	return f
}

func physicalTestJudge(t *testing.T, facts update.NextFacts, selection update.NextSelection, want update.NextStep, checkZero bool) {
	t.Helper()
	facts.Selection, facts.Admission, facts.Asker = selection, update.NextExact, update.NextCommand
	facts.Entry, facts.Binding = update.NextOriginal, update.NextOriginal
	if selection == update.NextCommit {
		facts.Entry, facts.Binding = update.NextResult, update.NextResult
	}
	if step, reason := update.NextUpdateStep(facts); step != want {
		t.Fatalf("next step = %d (%s), want %d", step, reason, want)
	}
	if !checkZero {
		return
	}
	for _, field := range []struct {
		name string
		zero func(*update.NextFacts)
	}{
		{"Ticket", func(f *update.NextFacts) { f.Ticket = 0 }},
		{"Layout", func(f *update.NextFacts) { f.Layout = "" }},
		{"Candidate", func(f *update.NextFacts) { f.Candidate = "" }},
		{"SQL", func(f *update.NextFacts) { f.SQL = 0 }},
		{"Settings", func(f *update.NextFacts) { f.Settings = 0 }},
		{"Manifest", func(f *update.NextFacts) { f.Manifest = "" }},
		{"Reference", func(f *update.NextFacts) { f.Reference = "" }},
		{"LayoutDurable", func(f *update.NextFacts) { f.LayoutDurable = 0 }},
		{"ReferenceDurable", func(f *update.NextFacts) { f.ReferenceDurable = 0 }},
	} {
		without := facts
		field.zero(&without)
		if step, reason := update.NextUpdateStep(without); step != want && step != update.NextUnfinished {
			t.Errorf("unread %s changed %d to %d (%s)", field.name, want, step, reason)
		}
	}
}

func physicalTestNoDataEffects(t *testing.T) {
	t.Helper()
	sql, ticket, sync := afterUpdateSQLEffect, updateTicketEffect, syncFile
	t.Cleanup(func() { afterUpdateSQLEffect, updateTicketEffect, syncFile = sql, ticket, sync })
	// A landing syncs each record before and after it gives it its name.
	syncFile = func(file *os.File) error {
		if name := filepath.Base(file.Name()); name == "manifest.json" || name == updateReferenceName || updateCounterPendingName(name) {
			t.Fatal("physical reading published a landing name")
		}
		return sync(file)
	}
	afterUpdateSQLEffect = func(string) error {
		t.Fatal("physical reading published SQL evidence")
		return nil
	}
	updateTicketEffect = func(string, func() error) error {
		t.Fatal("physical reading reached a ticket effect")
		return nil
	}
}

func physicalTestAssertData(t *testing.T, s *updateCommandScope, selection update.NextSelection, census processCensusReader,
	want update.NextFacts, cause error, sqlSync bool) port.Physical {
	t.Helper()
	subject := physicalTestQuiet(t, s)
	physicalTestNoDataEffects(t)
	syncs := normalizeSyncCounts{file: 1, journal: 1}
	if sqlSync {
		syncs.file++
	}
	return physicalTestAssert(t, s, subject, selection, port.Shortage{}, census, port.Physical{Facts: want, Cause: cause}, syncs)
}

func TestReadUpdatePhysicalForwardData(t *testing.T) {
	f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	physicalTestAtHealth(t, f)
	control := newPhysicalControlFixture(t, f.updateTicketFixture)
	want := physicalTestOpenData(16, update.NextDeparted)
	want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
	want.Ticket, want.SQL, want.Settings = update.NextAbsent, update.NextExact, update.NextExact
	var landing *updateLandingPublicationReceipt
	read := func(name string, step update.NextStep, sqlSync bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			s := normalizeTestScope(t, f.store)
			s.landing = landing
			before := control.count(t)
			got := physicalTestAssertData(t, s, update.NextCommit, newUpdateAttemptCensus(t), want, nil, sqlSync)
			if want.Ticket == update.NextExact && control.count(t) != before {
				t.Fatal("ticketed observation ran the target control program")
			}
			physicalTestJudge(t, got.Facts, update.NextCommit, step, true)
		})
	}
	read("health_complete", update.NextAppendCommit, true)
	physicalTestCommit(t, f)
	want.Events++
	final, err := os.ReadFile(f.finalPath())
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Remove(f.finalPath()))
	control.report(t, "in production")
	want.Candidate, want.SQL = update.NextDirty, update.NextAbsent
	read("departed_dirty", update.NextRecoverCandidate, true)
	control.report(t, "shut down")
	want.Candidate = update.NextClean
	read("departed_clean_without_final", update.NextRecoverCandidate, true)
	updateHoldCheck(t, os.WriteFile(f.finalPath(), final, 0o600))
	settings := filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir)
	updateHoldCheck(t, os.Mkdir(settings, 0o700))
	want.SQL, want.Settings = update.NextExact, update.NextPending
	read("settings_present", update.NextRestoreSettings, true)
	updateHoldCheck(t, os.Remove(settings))
	want.Settings = update.NextExact
	read("settings_settled", update.NextPublishTicket, true)
	f.ready(t)
	updateHoldCheck(t, os.Remove(f.finalPath()))
	want.Ticket = update.NextExact
	want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
	read("ticket_visible", update.NextMoveSource, false)
	operation := filepath.Dir(f.copyDir)
	retained := filepath.Dir(f.retained())
	updateHoldCheck(t, os.Mkdir(retained, 0o700))
	recoverySourceSyncDirectories(t, operation)
	updateHoldCheck(t, os.Rename(f.source(), f.retained()))
	want.Layout, want.LayoutDurable = update.NextFirstMove, update.NextPending
	read("first_rename", update.NextSyncSource, false)
	recoverySourceSyncDirectories(t, retained)
	read("first_destination_sync", update.NextSyncSource, false)
	recoverySourceSyncDirectories(t, filepath.Dir(f.source()))
	read("first_both_syncs", update.NextSyncSource, false)
	updateHoldCheck(t, os.Rename(f.candidate(), f.source()))
	want.Layout, want.Candidate = update.NextSecondMove, update.NextNoCandidate
	read("second_rename", update.NextSyncCandidate, false)
	recoverySourceSyncDirectories(t, filepath.Dir(f.source()))
	read("second_destination_sync", update.NextSyncCandidate, false)
	recoverySourceSyncDirectories(t, f.copyDir)
	read("second_both_syncs", update.NextSyncCandidate, false)
	settled := updateLandEffectOrder[6:]
	trace := slices.Concat(settled, updateManifestPublishEffects)
	updateLandAssertTrace(t, f.cut(t, len(trace)), trace)
	f.nextHold(t)
	want.Manifest = update.NextResult
	read("manifest_published", update.NextSyncCandidate, false)
	trace = slices.Concat(settled, updateManifestSettleEffects, updateManifestPublishEffects)
	updateLandAssertTrace(t, f.cut(t, len(trace)), trace)
	f.nextHold(t)
	want.Reference, want.ReferenceDurable = update.NextResult, update.NextPending
	read("reference_advanced", update.NextSyncCandidate, false)
	landing = f.finish(t, slices.Concat(settled, updateManifestSettleEffects, updateManifestSettleEffects))
	want.ReferenceDurable, want.LayoutDurable = update.NextExact, update.NextExact
	read("landed_in_this_hold", update.NextAppendLanding, false)
	f.progress(t, 18)
	f.nextHold(t)
	landing = nil
	want.Events++
	read("landing_complete", update.NextDisposeReserve, false)
	for name, zero := range map[string]func(*update.NextFacts){
		"Manifest":         func(f *update.NextFacts) { f.Manifest = "" },
		"Reference":        func(f *update.NextFacts) { f.Reference = "" },
		"ReferenceDurable": func(f *update.NextFacts) { f.ReferenceDurable = 0 },
		"LayoutDurable":    func(f *update.NextFacts) { f.LayoutDurable = 0 },
	} {
		t.Run("landing_complete_without_"+name, func(t *testing.T) {
			without := want
			zero(&without)
			physicalTestJudge(t, without, update.NextCommit, update.NextUnfinished, false)
		})
	}
}

func TestReadUpdatePhysicalDataAfterPrograms(t *testing.T) {
	f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	control := newPhysicalControlFixture(t, f.updateTicketFixture)
	control.report(t, "in production")
	child := startUpdateExitChild(t, "ordinary")
	start := update.SQLStart{Attempt: "attempt_eeeeeeeeeeeeeeee", Birth: child.birth, PID: child.pid, Started: f.target.Start.Started + 1000000}
	f.permit(t, start, 2)
	proc := newUpdateAttemptCensus(t)
	attemptProcessAdd(proc, child.pid, child.birth, f.candidate(), f.store.cell.path(updateTicketFixtureProgram))
	want := physicalTestOpenData(17, update.NextPrivatePG)
	want.PGLaunchedHere = update.NextAbsent
	want.Ticket, want.Settings, want.SQL = update.NextAbsent, update.NextExact, update.NextAbsent
	want.Layout, want.Candidate = update.NextSourceLayout, update.NextDirty
	t.Run("live_with_only_earlier_final", func(t *testing.T) {
		got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, proc, want, nil, true)
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextEndPrivatePG, true)
	})
	t.Run("ended_before_copy_control", func(t *testing.T) {
		exercised := false
		proc.before = func(question string, _ int) {
			if question == fmt.Sprintf("/proc/%d/identity", child.pid) && !exercised {
				exercised = true
				child.end(t)
				delete(proc.processesByID, child.pid)
				control.report(t, "shut down")
			}
		}
		want.Programs, want.PGLaunchedHere, want.Candidate = update.NextDeparted, 0, update.NextClean
		got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, proc, want, nil, true)
		if !exercised {
			t.Fatal("census did not reach the last PostgreSQL attempt")
		}
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextRecoverCandidate, true)
	})
}

func TestReadUpdatePhysicalCandidateData(t *testing.T) {
	f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	control := newPhysicalControlFixture(t, f.updateTicketFixture)
	for _, row := range []struct {
		name, state string
		candidate   update.NextCandidate
		cause       error
	}{
		{"production", "in production", update.NextDirty, nil},
		{"crash_recovery", "in crash recovery", update.NextDirty, nil},
		{"starting", "starting up", update.NextDirty, nil},
		{"shutting_down", "shutting down", update.NextDirty, nil},
		{"clean", "shut down", update.NextClean, nil},
		{"unknown", "in archive recovery", "", errUpdatePGControl},
		{"prepared", "shut down", "", errUpdatePGControl},
		{"digest_missing", "shut down", "", errUpdatePGControl},
		{"copy_missing", "shut down", update.NextNoCandidate, errUpdateLandIdentity},
		{"copy_named_with_other_layout", "shut down", update.NextPartial, errUpdateLandIdentity},
	} {
		t.Run(row.name, func(t *testing.T) {
			control.report(t, row.state)
			before := control.count(t)
			s := normalizeTestScope(t, f.store)
			want := physicalTestOpenData(17, update.NextDeparted)
			want.Candidate = row.candidate
			want.Ticket, want.Layout = update.NextAbsent, update.NextSourceLayout
			want.Settings, want.SQL = update.NextExact, update.NextExact
			syncSQL := true
			switch row.name {
			case "prepared":
				prepared := filepath.Join(f.candidate(), "pg_twophase", "prepared")
				updateHoldCheck(t, os.WriteFile(prepared, nil, 0o600))
				t.Cleanup(func() { updateHoldCheck(t, os.Remove(prepared)) })
			case "digest_missing":
				s.store.targetControlDigest = ""
			case "copy_missing", "copy_named_with_other_layout":
				syncSQL = false
				want.Layout, want.Settings, want.SQL = update.NextOtherLayout, 0, 0
				if row.name == "copy_missing" {
					hidden := f.candidate() + ".before"
					updateHoldCheck(t, os.Rename(f.candidate(), hidden))
					t.Cleanup(func() { updateHoldCheck(t, os.Rename(hidden, f.candidate())) })
				} else {
					updateHoldCheck(t, os.MkdirAll(f.retained(), 0o700))
					t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(filepath.Dir(f.retained()))) })
					file := filepath.Join(f.candidate(), "global", "pg_control")
					raw, err := os.ReadFile(file)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.Remove(file))
					updateHoldCheck(t, os.Mkdir(file, 0o700))
					t.Cleanup(func() {
						updateHoldCheck(t, os.Remove(file))
						updateHoldCheck(t, os.WriteFile(file, raw, 0o600))
					})
				}
			}
			got := physicalTestAssertData(t, s, update.NextCommit, newUpdateAttemptCensus(t), want, row.cause, syncSQL)
			if row.name == "digest_missing" && control.count(t) != before {
				t.Fatal("target control ran without its digest")
			}
			if want.Layout == update.NextOtherLayout {
				physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
				if control.count(t) != before {
					t.Fatal("candidate was probed despite another layout")
				}
			}
		})
	}
}

func TestReadUpdatePhysicalSQLData(t *testing.T) {
	for _, name := range []string{"other_target", "damaged_record", "broken_permit", "ticket_with_broken_permit"} {
		t.Run(name, func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
			newPhysicalControlFixture(t, f.updateTicketFixture)
			want := physicalTestOpenData(17, update.NextDeparted)
			want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
			want.SQL, want.Settings, want.Ticket = update.NextOther, update.NextExact, update.NextAbsent
			var cause error = errUpdateStoreRecord
			var syncSQL bool
			switch name {
			case "other_target":
				target := f.target
				target.Reading.ProofOID++
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				writeUpdateTicketEvidence(t, f.finalPath(), updateSQLStoreFinal(t, target))
				cause, syncSQL = errUpdateTicketEvidence, true
			case "damaged_record":
				updateHoldCheck(t, os.WriteFile(f.finalPath(), []byte("damaged"), 0o600))
			case "broken_permit", "ticket_with_broken_permit":
				if name == "ticket_with_broken_permit" {
					f.ready(t)
					want.Ticket, want.SQL = update.NextExact, update.NextExact
					want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
				} else {
					want.Candidate, want.SQL = "", 0
				}
				permit := filepath.Join(filepath.Dir(f.copyDir), "permits", f.target.Start.Attempt, updatePermitFiles[2])
				updateHoldCheck(t, os.WriteFile(permit, []byte("damaged"), 0o600))
				want.Programs = ""
			}
			got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, cause, syncSQL)
			if want.Programs != "" {
				physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
			}
		})
	}
}

func TestReadUpdatePhysicalSQLSyncFailure(t *testing.T) {
	for _, present := range []bool{true, false} {
		t.Run(fmt.Sprintf("present_%t", present), func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
			newPhysicalControlFixture(t, f.updateTicketFixture)
			if !present {
				updateHoldCheck(t, os.Remove(f.finalPath()))
			}
			s := normalizeTestScope(t, f.store)
			subject := physicalTestQuiet(t, s)
			before := updateHoldTree(t, f.store.cell)
			physicalTestNoDataEffects(t)
			old := syncFile
			t.Cleanup(func() { syncFile = old })
			failed := false
			syncFile = func(dir *os.File) error {
				if sameUpdatePGDir(dir, filepath.Dir(f.copyDir)) {
					failed = true
					return errors.New("injected operation sync failure")
				}
				return old(dir)
			}
			got, err := physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, newUpdateAttemptCensus(t))
			if !failed || err == nil || got != (port.Physical{}) {
				t.Fatal("failed last-SQL sync did not refuse the whole held observation")
			}
			updateHoldUnchanged(t, f.store.cell, before)
		})
	}
}

func TestReadUpdatePhysicalTicketBoundary(t *testing.T) {
	f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	ticket := f.ready(t)
	original, err := ticket.Canonical()
	updateHoldCheck(t, err)
	physicalTestAtHealth(t, f)
	read := func(t *testing.T, events int, cause error) {
		t.Helper()
		want := physicalTestOpenData(events, update.NextDeparted)
		want.Ticket, want.Layout, want.Candidate = update.NextOther, update.NextOtherLayout, update.NextPartial
		got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, cause, false)
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
	}
	t.Run("before_commit", func(t *testing.T) { read(t, 16, errUpdateTicketUnreadable) })
	physicalTestCommit(t, f)
	for _, name := range []string{"witness", "damaged", "unreadable", "generation"} {
		t.Run(name, func(t *testing.T) {
			changed := ticket
			switch name {
			case "witness":
				changed.Witness = update.Digest([]byte("another witness"))
			case "generation":
				changed.Generation++
			}
			raw, err := changed.Canonical()
			updateHoldCheck(t, err)
			switch name {
			case "damaged":
				raw = []byte("damaged")
			case "unreadable":
				updateHoldCheck(t, os.Remove(f.ticketPath()))
				updateHoldCheck(t, os.Symlink(f.finalPath(), f.ticketPath()))
				t.Cleanup(func() {
					updateHoldCheck(t, os.Remove(f.ticketPath()))
					updateHoldCheck(t, os.WriteFile(f.ticketPath(), original, 0o600))
				})
				read(t, 17, errUpdateCopyInvalid)
				return
			}
			updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(f.ticketPath(), original, 0o600)) })
			read(t, 17, errUpdateTicketUnreadable)
		})
	}
	t.Run("changed_after_ticket_read", func(t *testing.T) {
		changed := ticket
		changed.Final.Digest = update.Digest([]byte("another final"))
		raw, err := changed.Canonical()
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
		t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(f.ticketPath(), original, 0o600)) })
		before := updateHoldTree(t, f.store.cell)
		physicalTestNoDataEffects(t)
		head := f.progressFixture(t).events[16].link
		updateHoldCheck(t, f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
			d := updateDisposalSession{ctx: t.Context(), store: f.store, parent: parent, prep: prep}
			layout, err := d.readUpdatePhysicalLayout(t.Context(), f.plan.updatePlanIntent(prep), head, true, update.Digest(original))
			if layout != "" || !errors.Is(err, errUpdateRecoveryUnsettledTicket) {
				t.Fatalf("a changed ticket gave layout %q and error %v", layout, err)
			}
			return nil
		}))
		updateHoldUnchanged(t, f.store.cell, before)
	})
	f.progress(t, 18)
	t.Run("complete_exact", func(t *testing.T) {
		want := physicalTestOpenData(18, update.NextDeparted)
		want.Ticket, want.SQL, want.Settings = update.NextExact, update.NextExact, update.NextExact
		want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
		// A complete landing requires its reference record.
		want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextMissingVersion, update.NextPending
		got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, errUpdateHistoryMissing, false)
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
	})
	t.Run("complete_changed_final", func(t *testing.T) {
		ticket.Final.Digest = update.Digest([]byte("another final"))
		raw, err := ticket.Canonical()
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
		read(t, 18, errUpdateTicketUnreadable)
	})
}

func TestReadUpdatePhysicalTicketedPlacement(t *testing.T) {
	for _, stage := range []struct {
		name   string
		cut    int
		single bool
	}{
		{"before_first", 0, false},
		{"after_first_rename", 1, false},
		{"after_source_sync", 1, true},
		{"after_first_sync", 2, false},
		{"after_second_rename", 3, false},
		{"after_second_root_sync", 3, true},
		{"after_second_sync", 4, false},
	} {
		t.Run(stage.name, func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
			f.ready(t)
			old, candidate := recoverySourceMove(t, f.updateTicketFixture, stage.cut)
			if stage.single && stage.cut == 1 {
				recoverySourceSyncDirectories(t, filepath.Dir(old))
			}
			if stage.single && stage.cut == 3 {
				recoverySourceSyncDirectories(t, filepath.Dir(candidate))
			}
			for _, damage := range []string{"exact", "old_relation", "new_relation", "old_control", "old_control_unreadable"} {
				t.Run(damage, func(t *testing.T) {
					assertPhysicalTicketedPlacement(t, f, stage.cut, old, candidate, damage)
				})
			}
		})
	}
}

func assertPhysicalTicketedPlacement(t *testing.T, f *updateLandingStepFixture, cut int, old, candidate, damage string) {
	t.Helper()
	want := physicalTestOpenData(17, update.NextDeparted)
	want.Ticket, want.SQL, want.Settings = update.NextExact, update.NextExact, update.NextExact
	want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
	want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
	if cut > 0 {
		want.Layout, want.LayoutDurable = update.NextFirstMove, update.NextPending
	}
	if cut > 2 {
		want.Layout, want.Candidate = update.NextSecondMove, update.NextNoCandidate
	}
	damageFile := func(pg, member string) {
		file := filepath.Join(pg, member)
		raw, err := os.ReadFile(file)
		updateHoldCheck(t, err)
		_ = (updateLandingDamage{member: member}).apply(t, pg)
		t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(file, raw, 0o600)) })
	}
	var cause error
	switch damage {
	case "old_relation":
		damageFile(old, "base/100")
	case "new_relation":
		damageFile(candidate, "base/100")
		cause = errUpdateLandIdentity
	case "old_control":
		damageFile(old, "global/pg_control")
		cause = errUpdateLandOldControlDiffers
	case "old_control_unreadable":
		assertPhysicalUnreadableOldControl(t, f, old, want)
		return
	}
	if cause != nil {
		want.Layout, want.SQL, want.Settings = update.NextOtherLayout, 0, 0
		want.Manifest, want.Reference, want.ReferenceDurable, want.LayoutDurable = "", "", 0, 0
		if want.Candidate == update.NextClean {
			want.Candidate = update.NextPartial
		}
	}
	got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, cause, false)
	if cause != nil {
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
	}
}

func assertPhysicalUnreadableOldControl(t *testing.T, f *updateLandingStepFixture, old string, want update.NextFacts) {
	t.Helper()
	s := normalizeTestScope(t, f.store)
	subject := physicalTestQuiet(t, s)
	before := updateHoldTree(t, f.store.cell)
	undo := (updateLandingDamage{member: "global/pg_control", unreadable: true}).apply(t, old)
	counts, effects := physicalTestSyncs(t)
	physicalTestNoDataEffects(t)
	got, err := physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, newUpdateAttemptCensus(t))
	updateHoldCheck(t, err)
	undo(old)
	updateHoldUnchanged(t, f.store.cell, before)
	want.Layout, want.Candidate, want.SQL, want.Settings = "", "", 0, 0
	want.Manifest, want.Reference, want.ReferenceDurable, want.LayoutDurable = "", "", 0, 0
	want = physicalTestReserve(t, s, filepath.Dir(f.copyDir), port.Physical{Facts: want}).Facts
	if got.Facts != want || !errors.Is(got.Cause, errUpdateLandOldControlUnreadable) {
		t.Fatalf("layout with unreadable old control %q, cause %v, want unread with old-control refusal", got.Facts.Layout, got.Cause)
	}
	if *counts != (normalizeSyncCounts{file: 1, journal: 1}) || *effects != 0 {
		t.Fatalf("unreadable old control caused extra settlement effects: %+v, %d", *counts, *effects)
	}
}

func TestReadUpdatePhysicalSettingsData(t *testing.T) {
	for _, name := range []string{updatePGConfigDir, "postgres.log", "copy/run", "after_move"} {
		t.Run(name, func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
			newPhysicalControlFixture(t, f.updateTicketFixture)
			want := physicalTestOpenData(17, update.NextDeparted)
			want.Ticket, want.SQL, want.Settings = update.NextAbsent, update.NextExact, update.NextPending
			want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
			syncSQL, step := true, update.NextRestoreSettings
			member := name
			if name == "after_move" {
				f.ready(t)
				recoverySourceMove(t, f.updateTicketFixture, 1)
				member = "postgres.log"
				want.Ticket, want.Layout, want.LayoutDurable = update.NextExact, update.NextFirstMove, update.NextPending
				want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
				syncSQL, step = false, update.NextHold
			}
			updateHoldCheck(t, os.Mkdir(filepath.Join(filepath.Dir(f.copyDir), member), 0o700))
			got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, nil, syncSQL)
			physicalTestJudge(t, got.Facts, update.NextCommit, step, false)
		})
	}
	t.Run("copy_not_searchable", func(t *testing.T) {
		f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
		s := normalizeTestScope(t, f.store)
		subject := physicalTestQuiet(t, s)
		before := updateHoldTree(t, f.store.cell)
		physicalTestNoDataEffects(t)
		heldCopy, err := os.Open(f.copyDir)
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, heldCopy.Close()) }()
		updateHoldCheck(t, os.Chmod(f.copyDir, 0o600))
		defer func() { updateHoldCheck(t, os.Chmod(f.copyDir, 0o700)) }()
		updateHoldCheck(t, f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
			d := updateDisposalSession{ctx: t.Context(), store: f.store, parent: parent, prep: prep}
			if _, err := readUpdateCustody(parent, heldCopy); err == nil {
				t.Fatal("the held copy directory retained search permission")
			}
			if proof, err := d.readUpdatePhysicalSettings(t.Context()); proof != 0 || err == nil {
				t.Fatal("a copy without search permission supplied readable settings")
			}
			return nil
		}))
		got, err := physicalTestObserve(t, s, subject, update.NextCommit, port.Shortage{}, newUpdateAttemptCensus(t))
		updateHoldCheck(t, err)
		if got.Facts.Layout != update.NextOtherLayout || got.Facts.Settings != 0 {
			t.Fatalf("unsearchable copy gave layout %q and settings %d", got.Facts.Layout, got.Facts.Settings)
		}
		if got.Facts.Candidate != "" {
			t.Fatalf("unsearchable copy gave candidate %q, want unread", got.Facts.Candidate)
		}
		physicalTestJudge(t, got.Facts, update.NextCommit, update.NextHold, false)
		updateHoldCheck(t, os.Chmod(f.copyDir, 0o700))
		after := updateHoldTree(t, f.store.cell)
		// The fixture's chmod changes only the copied directory's ctime.
		key, err := filepath.Rel(filepath.Dir(f.store.cell.cfg.Root), f.copyDir)
		updateHoldCheck(t, err)
		entry := before[key]
		entry.ctime = after[key].ctime
		before[key] = entry
		updateHoldUnchanged(t, f.store.cell, before)
	})
}

func TestReadUpdatePhysicalAbortData(t *testing.T) {
	for _, name := range []string{"present", "copy_pg_missing", "copy_missing", "source_changed", "copied_manifest_damaged", "source_moved"} {
		t.Run(name, func(t *testing.T) {
			copyFixture := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking, func(prep *updatePreparationInput) {
				prep.Initial.Lineage, prep.Initial.Data = update.FirstReference(prep.Initial.Scope.InstallationID, prep.plan.SourceGeneration, prep.plan.SourceReceipt)
			})
			f := newDisposalFixtureFromCopy(t, copyFixture)
			f.fill(t)
			updateHoldCheck(t, os.Remove(f.store.cell.path("journal", "maintenance.json")))
			s := normalizeTestScope(t, f.store)
			subject := physicalTestQuiet(t, s)
			physicalTestWriteAbort(t, f.store, filepath.Dir(f.copyDir), 0)
			want := physicalTestOpenData(0, update.NextNever)
			want.Abort, want.Layout, want.Candidate = update.NextExact, update.NextSourceLayout, update.NextPartial
			want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
			step := update.NextPublishDisposal
			var cause error
			switch name {
			case "copy_pg_missing":
				updateHoldCheck(t, os.RemoveAll(filepath.Join(f.copyDir, "pg")))
			case "copy_missing":
				updateHoldCheck(t, os.RemoveAll(f.copyDir))
				want.Candidate = update.NextNoCandidate
			case "source_changed":
				_ = (updateLandingDamage{member: "base/100"}).apply(t, f.store.cell.path("pg"))
				want.Layout, cause, step = update.NextOtherLayout, errUpdateDisposalSource, update.NextHold
			case "copied_manifest_damaged":
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "manifest.json"), []byte("damaged"), 0o600))
			case "source_moved":
				retained := filepath.Join(filepath.Dir(f.copyDir), "source")
				updateHoldCheck(t, os.Mkdir(retained, 0o700))
				updateHoldCheck(t, os.Rename(f.store.cell.path("pg"), filepath.Join(retained, "pg")))
				updateHoldCheck(t, f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
					_, plan, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
					updateHoldCheck(t, err)
					d := updateDisposalSession{ctx: t.Context(), store: f.store, parent: parent, prep: prep}
					got, err := d.readUpdatePhysicalLayout(t.Context(), plan.updatePlanIntent(prep), updateTxnLink{}, false, "")
					if got != update.NextOtherLayout || !errors.Is(err, errUpdateLandIdentity) {
						t.Fatalf("moved abort source gave layout %q, error %v", got, err)
					}
					return nil
				}))
				physicalTestAssert(t, s, subject, update.NextUntouched, port.Shortage{}, newUpdateAttemptCensus(t),
					port.Physical{Facts: update.NextFacts{Mark: update.NextOther}}, normalizeSyncCounts{})
				return
			}
			got := physicalTestAssertData(t, s, update.NextUntouched, newUpdateAttemptCensus(t), want, cause, false)
			physicalTestJudge(t, got.Facts, update.NextUntouched, step, true)
		})
	}
}

func TestReadUpdatePhysicalAbortReference(t *testing.T) {
	for _, name := range []string{"earlier", "successor", "missing", "damaged"} {
		t.Run(name, func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{prior: name != "successor"})
			physicalTestAtHealth(t, f)
			want := physicalTestOpenData(16, update.NextDeparted)
			want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
			want.Layout, want.Candidate = update.NextSourceLayout, update.NextPartial
			step := update.NextRecordAbort
			var cause error
			switch name {
			case "successor":
				updateReferenceTestWrite(t, f.store, updateReferenceName, f.reference)
				want.Reference, want.ReferenceDurable, step = update.NextResult, update.NextPending, update.NextHold
			case "missing":
				updateHoldCheck(t, os.Remove(f.referencePath()))
				want.Reference, want.ReferenceDurable, cause, step = update.NextMissingVersion, update.NextPending, errUpdateHistoryMissing, update.NextHold
			case "damaged":
				updateHoldCheck(t, os.WriteFile(f.referencePath(), []byte("damaged"), 0o600))
				want.Reference, want.ReferenceDurable, cause, step = update.NextOtherVersion, update.NextPending, errUpdateStoreRecord, update.NextHold
			}
			got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextDiscarded, newUpdateAttemptCensus(t), want, cause, false)
			physicalTestJudge(t, got.Facts, update.NextDiscarded, step, true)
		})
	}
}

func TestReadUpdatePhysicalPlacementCut(t *testing.T) {
	for _, row := range []struct {
		name              string
		forward, dropHold bool
		cause             error
	}{
		{"cancel_forward_hash", true, false, context.Canceled},
		{"cancel_abort_hash", false, false, errUpdateDisposalSource},
		{"lose_abort_hold_during_hash", false, true, errUpdateDisposalSource},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
			ticket := f.ready(t)
			digest := recoverySourceTicketProof(t, ticket)
			head := f.progressFixture(t).events[16].link
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := f.source()
			if row.forward {
				path = f.candidate()
			}
			cut := &recoverySourceReadCut{Context: ctx, t: t, member: filepath.Join(path, "base", "100"), cut: cancel}
			if row.dropHold {
				cut.cut = func() { f.store.hold.failUpdatePublication(errors.New("injected hold failure")) }
			}
			before := updateHoldTree(t, f.store.cell)
			physicalTestNoDataEffects(t)
			err := f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
				d := updateDisposalSession{ctx: cut, store: f.store, parent: parent, prep: prep}
				got, err := d.readUpdatePhysicalLayout(cut, f.plan.updatePlanIntent(prep), head, row.forward, digest)
				if got != "" || !errors.Is(err, row.cause) || cut.cut != nil {
					t.Fatalf("interrupted inventory gave layout %q and error %v, want unread and %v", got, err, row.cause)
				}
				return nil
			})
			if !row.dropHold {
				updateHoldCheck(t, err)
			}
			updateHoldUnchanged(t, f.store.cell, before)
		})
	}
}

// physicalTestTicketed gives a fixture whose ticket stands and whose databases
// reached cut, with the facts that none of these rows changes.
func physicalTestTicketed(t *testing.T, options updateLandingStepOptions, cut int) (*updateLandingStepFixture, update.NextFacts) {
	t.Helper()
	f := newPhysicalLandingFixture(t, options)
	f.ready(t)
	recoverySourceMove(t, f.updateTicketFixture, cut)
	want := physicalTestOpenData(17, update.NextDeparted)
	want.Ticket, want.SQL, want.Settings = update.NextExact, update.NextExact, update.NextExact
	want.Layout, want.Candidate = update.NextSourceLayout, update.NextClean
	if cut > 0 {
		want.Layout, want.LayoutDurable = update.NextFirstMove, update.NextPending
	}
	if cut > 2 {
		want.Layout, want.Candidate = update.NextSecondMove, update.NextNoCandidate
	}
	return f, want
}

// physicalTestPut replaces one record for the row and brings back what stood there.
func physicalTestPut(t *testing.T, path string, image []byte) {
	t.Helper()
	before, err := os.ReadFile(path)
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	t.Cleanup(func() {
		if before == nil {
			updateHoldCheck(t, os.RemoveAll(path))
			return
		}
		updateHoldCheck(t, os.WriteFile(path, before, 0o600))
	})
	if image == nil {
		updateHoldCheck(t, os.Remove(path))
		return
	}
	updateHoldCheck(t, os.WriteFile(path, image, 0o600))
}

func physicalTestEqualImages(m *Manifest) {
	*m = updateManifestTestReplace(*m, updateLandingStepTarget)
}

func physicalTestForeignManifest(t *testing.T, f *updateLandingStepFixture) []byte {
	t.Helper()
	m := updateManifestTestOriginal(f.store.scope.InstallationID)
	m.LastOperation = "different operation"
	return updateManifestTestWriterBytes(t, m)
}

func TestReadUpdatePhysicalNamesBeforeSecondMove(t *testing.T) {
	for _, place := range []struct {
		name string
		cut  int
		step update.NextStep
	}{
		{"source_layout", 0, update.NextMoveSource},
		{"first_move", 2, update.NextSyncSource},
	} {
		t.Run(place.name, func(t *testing.T) {
			for _, group := range []struct {
				name    string
				options updateLandingStepOptions
				rows    []string
			}{
				{"first_update", updateLandingStepOptions{}, []string{"original", "result", "other", "successor"}},
				{"equal_images", updateLandingStepOptions{editManifest: physicalTestEqualImages}, []string{"equal", "equal_other"}},
				{"earlier_update", updateLandingStepOptions{prior: true}, []string{"earlier", "missing", "damaged"}},
			} {
				t.Run(group.name, func(t *testing.T) {
					f, facts := physicalTestTicketed(t, group.options, place.cut)
					for _, name := range group.rows {
						t.Run(name, func(t *testing.T) {
							want, step := facts, place.step
							want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
							if group.options.editManifest != nil {
								want.Manifest = update.NextEqual
							}
							var cause error
							manifest := f.store.cell.path("manifest.json")
							switch name {
							case "result":
								physicalTestPut(t, manifest, f.manifest)
								want.Manifest, step = update.NextResult, update.NextHold
							case "other", "equal_other":
								physicalTestPut(t, manifest, physicalTestForeignManifest(t, f))
								want.Manifest, cause, step = update.NextOtherVersion, errUpdateStoreRecord, update.NextHold
							case "successor":
								physicalTestPut(t, f.referencePath(), f.reference)
								want.Reference, want.ReferenceDurable, step = update.NextResult, update.NextPending, update.NextHold
							case "missing":
								physicalTestPut(t, f.referencePath(), nil)
								want.Reference, want.ReferenceDurable = update.NextMissingVersion, update.NextPending
								cause, step = errUpdateHistoryMissing, update.NextHold
							case "damaged":
								physicalTestPut(t, f.referencePath(), []byte("damaged"))
								want.Reference, want.ReferenceDurable = update.NextOtherVersion, update.NextPending
								cause, step = errUpdateStoreRecord, update.NextHold
							}
							got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, cause, false)
							physicalTestJudge(t, got.Facts, update.NextCommit, step, true)
						})
					}
				})
			}
		})
	}
}

func TestReadUpdatePhysicalNamesAfterSecondMove(t *testing.T) {
	for _, group := range []struct {
		name    string
		options updateLandingStepOptions
		rows    []string
	}{
		{"first_update", updateLandingStepOptions{}, []string{"neither", "manifest", "complete", "foreign_manifest", "reference_before_manifest", "other_commitment"}},
		{"equal_images", updateLandingStepOptions{editManifest: physicalTestEqualImages}, []string{"equal_manifest", "equal_complete"}},
		{"earlier_update", updateLandingStepOptions{prior: true}, []string{"earlier_neither", "earlier_missing"}},
	} {
		t.Run(group.name, func(t *testing.T) {
			f, facts := physicalTestTicketed(t, group.options, 4)
			for _, name := range group.rows {
				t.Run(name, func(t *testing.T) {
					want, step := facts, update.NextSyncCandidate
					var cause error
					original := func() {
						want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
					}
					other := func() {
						want.Manifest, want.Reference, want.ReferenceDurable = update.NextOtherVersion, update.NextOtherVersion, update.NextPending
						cause, step = errUpdateStoreRecord, update.NextHold
					}
					manifest := f.store.cell.path("manifest.json")
					switch name {
					case "neither", "earlier_neither":
						original()
					case "manifest":
						physicalTestPut(t, manifest, f.manifest)
						original()
						want.Manifest = update.NextResult
					case "equal_manifest":
						original()
						want.Manifest = update.NextEqual
					case "complete", "equal_complete":
						physicalTestPut(t, manifest, f.manifest)
						physicalTestPut(t, f.referencePath(), f.reference)
						want.Manifest, want.Reference, want.ReferenceDurable = update.NextResult, update.NextResult, update.NextPending
						if name == "equal_complete" {
							want.Manifest = update.NextEqual
						}
					case "foreign_manifest":
						physicalTestPut(t, manifest, physicalTestForeignManifest(t, f))
						other()
					case "reference_before_manifest":
						physicalTestPut(t, f.referencePath(), f.reference)
						other()
					case "earlier_missing":
						physicalTestPut(t, f.referencePath(), nil)
						other()
					case "other_commitment":
						// The last row: event 17 stays changed.
						physicalTestCommitBinding(t, f, func(b *update.Binding) { b.HealthLink = "foreign-health" })
						other()
					}
					got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, cause, false)
					physicalTestJudge(t, got.Facts, update.NextCommit, step, true)
				})
			}
		})
	}
}

func TestReadUpdatePhysicalNamesUnreadOriginal(t *testing.T) {
	for _, place := range []struct {
		name string
		cut  int
	}{{"source_layout", 0}, {"first_move", 2}, {"second_move", 4}} {
		t.Run(place.name, func(t *testing.T) {
			f, want := physicalTestTicketed(t, updateLandingStepOptions{}, place.cut)
			if place.cut < 4 {
				want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextExact
			}
			path := filepath.Join(f.copyDir, "manifest.json")
			for _, row := range []struct {
				name  string
				cause error
				apply func(*testing.T)
			}{
				{"missing", os.ErrNotExist, func(t *testing.T) { physicalTestPut(t, path, nil) }},
				{"unreadable", errUpdateCopyInvalid, func(t *testing.T) {
					physicalTestPut(t, path, nil)
					updateHoldCheck(t, os.Symlink(f.store.cell.path("manifest.json"), path))
					t.Cleanup(func() { updateHoldCheck(t, os.Remove(path)) })
				}},
				{"damaged", errUpdateManifestMember, func(t *testing.T) { physicalTestPut(t, path, []byte("damaged")) }},
			} {
				t.Run(row.name, func(t *testing.T) {
					row.apply(t)
					got := physicalTestAssertData(t, normalizeTestScope(t, f.store), update.NextCommit, newUpdateAttemptCensus(t), want, row.cause, false)
					physicalTestJudge(t, got.Facts, update.NextCommit, update.NextUnfinished, false)
				})
			}
		})
	}
}

func TestReadUpdatePhysicalLandingDurable(t *testing.T) {
	assert := func(t *testing.T, f *updateLandingStepFixture, want update.NextFacts, landing *updateLandingPublicationReceipt, proof update.NextProof, step update.NextStep) {
		t.Helper()
		s := normalizeTestScope(t, f.store)
		s.landing = landing
		want.LayoutDurable = proof
		if want.Reference == update.NextResult {
			want.ReferenceDurable = proof
		}
		got := physicalTestAssertData(t, s, update.NextCommit, newUpdateAttemptCensus(t), want, nil, false)
		physicalTestJudge(t, got.Facts, update.NextCommit, step, true)
	}
	t.Run("receipt", func(t *testing.T) {
		f, want := physicalTestTicketed(t, updateLandingStepOptions{}, 4)
		want.Manifest, want.Reference = update.NextResult, update.NextResult
		receipt := physicalTestLand(t, f)
		t.Run("this_hold_and_ticket", func(t *testing.T) { assert(t, f, want, receipt, update.NextExact, update.NextAppendLanding) })
		t.Run("no_receipt", func(t *testing.T) { assert(t, f, want, nil, update.NextPending, update.NextSyncCandidate) })
		t.Run("another_ticket", func(t *testing.T) {
			other := *receipt
			other.ticket = update.Digest([]byte("another ticket"))
			assert(t, f, want, &other, update.NextPending, update.NextSyncCandidate)
		})
		f.nextHold(t)
		t.Run("earlier_hold", func(t *testing.T) { assert(t, f, want, receipt, update.NextPending, update.NextSyncCandidate) })
	})
	t.Run("first_move", func(t *testing.T) {
		f, want := physicalTestTicketed(t, updateLandingStepOptions{}, 2)
		want.Manifest, want.Reference, want.ReferenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
		raw, err := os.ReadFile(f.ticketPath())
		updateHoldCheck(t, err)
		receipt := &updateLandingPublicationReceipt{hold: f.store.hold, ticket: update.Digest(raw)}
		assert(t, f, want, receipt, update.NextPending, update.NextSyncSource)
	})
	t.Run("complete_event", func(t *testing.T) {
		for _, equal := range []bool{false, true} {
			t.Run(fmt.Sprintf("equal_images_%t", equal), func(t *testing.T) {
				var options updateLandingStepOptions
				manifest := update.NextResult
				if equal {
					options.editManifest, manifest = physicalTestEqualImages, update.NextEqual
				}
				f := newPhysicalLandedFixture(t, options)
				f.nextHold(t)
				want := physicalTestOpenData(18, update.NextDeparted)
				want.Ticket, want.SQL, want.Settings = update.NextExact, update.NextExact, update.NextExact
				want.Layout, want.Candidate = update.NextSecondMove, update.NextNoCandidate
				want.Manifest, want.Reference = manifest, update.NextResult
				assert(t, f, want, nil, update.NextExact, update.NextDisposeReserve)
			})
		}
	})
}

func TestUpdateCommandScopeForgetsLanding(t *testing.T) {
	f := newPhysicalLandingFixture(t, updateLandingStepOptions{})
	hold := f.store.hold
	var closed *updateCommandScope
	updateHoldCheck(t, f.store.cell.withUpdateStore(t.Context(), hold, f.store.installation, f.store.cold.hostSession, "", func(s *updateCommandScope) error {
		closed = s
		s.landing = &updateLandingPublicationReceipt{hold: hold, ticket: "landed"}
		if got := s.landedUpdateTicket(); got != "landed" {
			t.Fatalf("open scope named %q as the ticket of its own landing", got)
		}
		return nil
	}))
	if closed.landing != nil || closed.landedUpdateTicket() != "" {
		t.Fatal("closed scope kept its landing receipt")
	}
}

// physicalNamesCut ends the hold or the context at one numbered look at the context.
type physicalNamesCut struct {
	context.Context
	after, calls int
	end          func()
}

func (c *physicalNamesCut) Err() error {
	if c.calls == c.after {
		c.end()
	}
	c.calls++
	return c.Context.Err()
}

func TestReadUpdatePhysicalNamesCut(t *testing.T) {
	for _, place := range []struct {
		name   string
		cut    int
		layout update.NextLayout
	}{
		{"source_layout", 0, update.NextSourceLayout},
		{"first_move", 2, update.NextFirstMove},
		{"second_move", 4, update.NextSecondMove},
	} {
		t.Run(place.name, func(t *testing.T) {
			f, _ := physicalTestTicketed(t, updateLandingStepOptions{}, place.cut)
			holder := t // Each new hold outlives the subtest that asks for it.
			physicalTestPut(t, f.store.cell.path("manifest.json"), physicalTestForeignManifest(t, f))
			physicalTestPut(t, f.referencePath(), []byte("damaged"))
			type names struct {
				manifest, reference update.NextVersion
				durable             update.NextProof
				err                 error
			}
			layout := place.layout
			read := func(t *testing.T, ctx context.Context, edit func(*updateProgressObservation)) (got names) {
				t.Helper()
				_ = f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
					plan, seen, err := f.store.readUpdateTicketProgress(t.Context(), prep)
					updateHoldCheck(t, err)
					scan, ok := updateTxnScan(f.progressFixture(t).events[0].subject, seen.progress)
					if !ok {
						t.Fatal("fixture progress did not scan")
					}
					ticket, err := f.store.readPhysicalUpdateMoveTicket(t.Context(), parent, seen, scan.head)
					updateHoldCheck(t, err)
					if edit != nil {
						edit(&seen)
					}
					d := updateDisposalSession{ctx: t.Context(), store: f.store, parent: parent, prep: prep}
					got.manifest, got.reference, got.durable, _, got.err = d.readUpdatePhysicalNames(ctx, plan, scan, seen, ticket, layout, "")
					return nil
				})
				return got
			}
			whole := &physicalNamesCut{Context: t.Context(), after: -1}
			if got := read(t, whole, nil); got != (names{update.NextOtherVersion, update.NextOtherVersion, update.NextPending, errUpdateStoreRecord}) {
				t.Fatalf("uncut reading of two foreign names = %+v", got)
			}
			if whole.calls < 2 {
				t.Fatal("the reading never looked at its context")
			}
			if place.layout == update.NextSecondMove {
				t.Run("commit_body_absent", func(t *testing.T) {
					got := read(t, t.Context(), func(seen *updateProgressObservation) {
						evidence := *seen.evidence
						evidence[16].Commit = nil
						seen.evidence = &evidence
					})
					if got != (names{err: errUpdateProgress}) {
						t.Fatalf("names without a commit body = %+v, want unread", got)
					}
				})
			} else {
				t.Run("ended_at_hold_question", func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					host := f.store.cold.hostSession
					defer func() {
						f.store.cold.hostSession = host
						f.nextHold(holder)
					}()
					// The first question for the hold follows the manifest's last look at the context.
					got := read(t, ctx, func(*updateProgressObservation) {
						f.store.cold.hostSession = updateColdTestHost(func(asked context.Context, root string) error {
							cancel()
							return host.RevalidateHostSession(asked, root)
						})
					})
					if ctx.Err() == nil {
						t.Fatal("the reading never asked for its hold")
					}
					if got.manifest != "" || got.reference != "" || got.durable != 0 || got.err == nil {
						t.Errorf("context that ended at the hold question gave names %+v, want unread", got)
					}
				})
			}
			if place.layout == update.NextFirstMove {
				t.Run("landing_refused", func(t *testing.T) {
					// The folders contradict the layout. That says nothing about the names.
					layout = update.NextSecondMove
					defer func() { layout = place.layout }()
					if got := read(t, t.Context(), nil); got != (names{err: errUpdateLandDirectory}) {
						t.Errorf("refused landing gave names %+v, want unread", got)
					}
				})
			}
			for _, cause := range []string{"lost_hold", "ended_context"} {
				t.Run(cause, func(t *testing.T) {
					// The last look follows the last question for the hold.
					looks := whole.calls
					if cause == "lost_hold" {
						looks--
					}
					for after := range looks {
						ctx, cancel := context.WithCancel(t.Context())
						cut := &physicalNamesCut{Context: ctx, after: after, end: cancel}
						if cause == "lost_hold" {
							// The pair's mutex can be held at a look, so the host's session ends here.
							var lost atomic.Bool
							host := f.store.cold.hostSession
							f.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
								if lost.Load() {
									return errors.New("injected host session loss")
								}
								return host.RevalidateHostSession(ctx, root)
							})
							cut.end = func() { lost.Store(true) }
						}
						got := read(t, cut, nil)
						cancel()
						if cut.calls <= after {
							t.Fatalf("cut %d was never exercised", after)
						}
						if got.reference != "" || got.durable != 0 || got.err == nil ||
							got.manifest != "" && (after == 0 || place.layout == update.NextSecondMove) {
							t.Errorf("cut %d of %d gave names %+v, want unread", after, looks, got)
						}
						f.nextHold(holder)
					}
				})
			}
		})
	}
}
