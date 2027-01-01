//go:build linux

package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// finalTestRead requires that the reading leaves the tree as it was.
func finalTestRead(t *testing.T, s *updateCommandScope) (port.Final, error) {
	t.Helper()
	before := updateHoldTree(t, s.store.cell)
	got, err := s.readCommandFinal(s.ctx)
	updateHoldUnchanged(t, s.store.cell, before)
	return got, err
}

func finalTestRefused(t *testing.T, got port.Final, err error, reason update.ResultReason, cause error) {
	t.Helper()
	var refusal *update.Refusal
	if !errors.As(err, &refusal) || refusal.Token != update.ResultUnfinished || refusal.Reason != reason {
		t.Fatalf("final reading = %v, want unfinished with %s", err, reason)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Errorf("final reading lost its cause: %v, want %v", refusal.Cause, cause)
	}
	if got != (port.Final{}) {
		t.Error("a failed final reading returned evidence")
	}
}

func finalTestClosedOpening(f *updateTerminalFixture, prefix update.NextProof) port.Opening {
	return port.Opening{Subject: port.Subject{ID: f.preparation.OperationID}, Mark: update.NextAbsent,
		Prefix: prefix, Fence: update.NextFenceAbsent, Closed: true}
}

// finalTestWant writes the switch from the preparation and the events of the fixture.
func finalTestWant(t *testing.T, f *updateTerminalFixture, prefix update.NextProof, direction update.NextOperation, events int) port.Final {
	t.Helper()
	prep, plan, err := f.readUpdatePreparationSet(t.Context(), f.dir)
	updateHoldCheck(t, err)
	before, err := os.ReadFile(filepath.Join(f.dir, updateOldJournalName))
	updateHoldCheck(t, err)
	want := port.Final{Opening: finalTestClosedOpening(f, prefix), Direction: direction, Switch: port.Switch{
		Subject: port.Subject{ID: prep.OperationID, Generation: prep.Initial.Counter}, Before: string(before),
		Source: plan.SourceGeneration, Target: prep.Generation, Document: plan.TargetAnchor.Document, Installed: plan.TargetAnchor.Installed,
		Member: plan.TargetMember, Limit: plan.RevisionLimit, Count: uint64(events),
	}}
	if events >= 16 {
		health := f.events[15]
		proof, err := os.ReadFile(f.updateProgressFixture.path("proof", 16))
		updateHoldCheck(t, err)
		want.Switch.Binding = update.Binding{
			Intent: f.events[0].subject.intent, Installation: f.scope.InstallationID, Operation: prep.OperationID,
			Generation: uint64(prep.Initial.Counter), CandidateData: prep.Data,
			HealthLink: health.link.id, HealthRevision: 16, HealthProof: update.Digest(proof),
		}
	}
	return want
}

func TestReadUpdateFinalClosed(t *testing.T) {
	for _, row := range []struct {
		name, direction string
		events          int
		want            update.NextOperation
	}{
		{"abort_5", updateTerminalAborted, 5, update.NextClosedAbort},
		{"abort_16", updateTerminalAborted, 16, update.NextClosedAbort},
		{"commit_18", updateTerminalCommitted, 18, update.NextClosedForward},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReadPhysicalClosed(t, row.direction, row.events)
			s := normalizeTestScope(t, f.updateStore)
			physicalTestQuiet(t, s)
			want := finalTestWant(t, f, update.NextExact, row.want, row.events)
			got, err := finalTestRead(t, s)
			updateHoldCheck(t, err)
			if got != want {
				t.Fatalf("final reading = %+v, want %+v", got, want)
			}
		})
	}
}

func TestReadUpdateFinalWithoutDirection(t *testing.T) {
	for _, row := range []string{"idle", "open", "torn_opener", "fence_beside_closed_line", "removal_begun"} {
		t.Run(row, func(t *testing.T) {
			var s *updateCommandScope
			want := port.Opening{Mark: update.NextAbsent, Fence: update.NextFenceAbsent}
			if row == "fence_beside_closed_line" {
				f := newReadPhysicalClosed(t, updateTerminalAborted, 5)
				updateHoldCheck(t, os.WriteFile(f.fence, updateMaintenanceBytes(f.preparation.Fence), 0o600))
				s = normalizeTestScope(t, f.updateStore)
				want = finalTestClosedOpening(f, update.NextPending)
				want.Fence = update.NextFenceForeign
			} else {
				f := newUpdateProgressFixture(t)
				s = normalizeTestScope(t, f.updateStore)
				switch row {
				case "idle":
					seedUpdateReapIdleJournal(t, f.updateStore)
					want.Operation = update.NextNoOperation
				case "open":
					want = normalizeTestOpenWant(f.preparation, 0, update.NextFenceAbsent)
				case "torn_opener":
					repairSeed(t, f.cell, f.open[:len(f.open)-1])
					want.Operation = update.NextTornOpener
				case "removal_begun":
					updateHoldCheck(t, os.Mkdir(f.cell.path("pg"), 0o700))
					want = port.Opening{Mark: update.NextExact}
				}
				if row != "removal_begun" {
					normalizeTestPG(t, f.cell)
				}
			}
			got, err := finalTestRead(t, s)
			updateHoldCheck(t, err)
			if got != (port.Final{Opening: want}) {
				t.Fatalf("final reading = %+v, want only the opening %+v", got, want)
			}
		})
	}
}

// The run's own closing line is not behind a receipt of NORMALIZE1.
func TestReadUpdateFinalClosedByThisScope(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 5)
	normalizeTestPG(t, f.cell)
	f.bindStopped(t)
	s := normalizeTestScope(t, f.updateStore)
	physicalTestQuiet(t, s)
	for step := updateTerminalStep(0); step != updateTerminalClosed; {
		var err error
		step, err = s.store.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
			updateSettled{operationID: f.preparation.OperationID}, f.direction, &s.opening.removal)
		updateHoldCheck(t, err)
	}
	want := finalTestWant(t, f, update.NextPending, update.NextClosedAbort, 5)
	got, err := finalTestRead(t, s)
	updateHoldCheck(t, err)
	if got != want {
		t.Fatalf("final reading after the scope's own closing line = %+v, want %+v", got, want)
	}
}

func TestReadUpdateFinalPrograms(t *testing.T) {
	for _, row := range []string{"living_program", "living_host", "damaged_record", "stale_lease"} {
		t.Run(row, func(t *testing.T) {
			f := newReadPhysicalClosed(t, updateTerminalAborted, 5)
			s := normalizeTestScope(t, f.updateStore)
			physicalTestQuiet(t, s)
			path := f.cell.path("run", "postgres.json")
			switch row {
			case "living_program":
				birth, live, err := updateColdProcessIdentity(os.Getpid())
				updateHoldCheck(t, err)
				if !live {
					t.Fatal("test process has no live identity")
				}
				updateHoldCheck(t, writeAtomic(path, ProcessRecord{Root: f.cell.cfg.Root, Component: "postgres",
					InstallationID: f.scope.InstallationID, PID: os.Getpid(), StartTime: birth}, nil))
			case "living_host":
				writeLiveHostLease(t, f.cell, f.scope.InstallationID)
			case "damaged_record":
				updateHoldCheck(t, os.WriteFile(path, []byte("damaged"), 0o600))
			case "stale_lease":
				if err := os.Mkdir(f.cell.path("service"), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
					t.Fatal(err)
				}
				updateHoldCheck(t, writeAtomic(f.cell.path("service", "lease.json"), serviceLeaseIdentity{
					Version: 1, BootID: linuxRecordBoot(updateExitOldBoot + ":10"), StartIdentity: updateExitOldBoot + ":10", PID: 24,
					Owner: strconv.Itoa(os.Geteuid()), InstallationID: f.scope.InstallationID,
				}, nil))
			}
			want := finalTestWant(t, f, update.NextExact, update.NextClosedAbort, 5)
			got, err := finalTestRead(t, s)
			updateHoldCheck(t, err)
			stopped := got.Stopped
			got.Stopped = nil
			if got != want {
				t.Fatalf("final reading beside the programs = %+v, want %+v", got, want)
			}
			var refusal *update.Refusal
			alive := errors.As(stopped, &refusal) && refusal.Token == update.ResultUnfinished && refusal.Reason == update.ReasonProcessAlive
			switch row {
			case "living_program", "living_host":
				if !alive || !errors.Is(stopped, errUpdateProcessAlive) {
					t.Fatalf("stopped = %v, want the reason process_alive and its cause", stopped)
				}
			case "damaged_record":
				if stopped == nil || alive {
					t.Fatalf("stopped = %v, want an error without the reason process_alive", stopped)
				}
			case "stale_lease":
				if stopped != nil {
					t.Fatalf("stopped = %v, want a proof that no program lives", stopped)
				}
			}
		})
	}
}

// The opening changes while the direction settles the log. The settlement sees another log file itself and
// ends the store's hold. Only the second opening sees a removal that has begun.
func TestReadUpdateFinalSecondOpening(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason update.ResultReason
		cause  error
	}{
		{"equal_log_replacement", update.ReasonLockLost, errUpdateStoreScope},
		{"database_mark_changes", update.ReasonRecordsNotReadable, errUpdatePartialState},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReadPhysicalClosed(t, updateTerminalAborted, 5)
			s := normalizeTestScope(t, f.updateStore)
			physicalTestQuiet(t, s)
			log := f.cell.path(repairLog)
			old, done := syncFile, false
			t.Cleanup(func() { syncFile = old })
			syncFile = func(file *os.File) error {
				if !done {
					done = true
					if row.name == "database_mark_changes" {
						updateHoldCheck(t, os.Remove(f.cell.path("pg", "PG_VERSION")))
					} else {
						updateHoldCheck(t, os.WriteFile(log+".same", []byte(updateLogContents(t, log)), 0o600))
						updateHoldCheck(t, os.Rename(log+".same", log))
					}
				}
				return old(file)
			}
			got, err := s.readCommandFinal(s.ctx)
			if !done {
				t.Fatal("the direction did not reach the sync seam")
			}
			finalTestRefused(t, got, err, row.reason, row.cause)
		})
	}
}

func TestReadUpdateFinalFailures(t *testing.T) {
	for _, row := range []struct {
		name            string
		damaged, closed bool
		reason          update.ResultReason
		cause           error
	}{
		{"damaged_log", true, false, update.ReasonRecordsNotReadable, nil},
		{"closed_hold", false, true, update.ReasonLockLost, errUpdateStoreScope},
		{"damaged_log_under_closed_hold", true, true, update.ReasonLockLost, errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReadPhysicalClosed(t, updateTerminalAborted, 5)
			s := normalizeTestScope(t, f.updateStore)
			if row.damaged {
				repairSeed(t, f.cell, "damaged\n"+updateLogContents(t, f.cell.path(repairLog)))
			}
			if row.closed {
				updateHoldCheck(t, f.hold.Close())
			}
			got, err := finalTestRead(t, s)
			finalTestRefused(t, got, err, row.reason, row.cause)
		})
	}
}
