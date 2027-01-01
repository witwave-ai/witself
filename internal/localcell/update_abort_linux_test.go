//go:build linux

package localcell

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const updateAbortPendingName = ".pending-" + updateAbortName

func newUpdateAbortFixture(t *testing.T, events int, prestaged bool) updateEvidenceFixture {
	t.Helper()
	f := openUpdateEvidenceFixture(t, prestaged, false)
	if events == 0 {
		updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
	} else {
		f.appendThrough(t, events)
	}
	if f.cold == nil {
		f.bindStopped(t)
	}
	return f
}

func updateAbortReader(t *testing.T, f updateEvidenceFixture, meaning update.HandoffMeaning, continuous bool) func(updateProgressObservation) (updateTxnSelection, error) {
	t.Helper()
	return func(seen updateProgressObservation) (updateTxnSelection, error) {
		t.Helper()
		admitted, ok := updateTxnAdmitSelection(f.plan.updatePlanIntent(f.preparation).handoff, f.selection(meaning, continuous, seen))
		if !ok {
			t.Fatal("fixture could not admit its handoff image")
		}
		return admitted, nil
	}
}

func expectedUpdateAbort(f updateEvidenceFixture, events, revision uint64, reason updateAbortReason) updateAbortDecision {
	return updateAbortDecision{Operation: f.operation, Generation: 2, Events: events,
		Selected: "stable-1-bbbbbbbbbbbbbbbb", Revision: revision, Reason: reason}
}

func assertUpdateAbortAbsent(t *testing.T, f updateEvidenceFixture, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.dir, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected abort record state for %s", name)
	}
}

func assertUpdateAbortDecision(t *testing.T, f updateEvidenceFixture, want updateAbortDecision) []byte {
	t.Helper()
	path := filepath.Join(f.dir, updateAbortName)
	var got updateAbortDecision
	present, err := readUpdateDisposalRecord(t.Context(), path, &got)
	if !present || err != nil || got != want {
		t.Fatal("abort did not record the six expected members")
	}
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	assertUpdateAbortAbsent(t, f, updateAbortPendingName)
	return raw
}

func assertUpdateAbortRefused(t *testing.T, f updateEvidenceFixture, reason string, attempt func() error) {
	t.Helper()
	before := updateHoldTree(t, f.cell)
	if err := attempt(); err == nil {
		t.Fatalf("abort accepted %s", reason)
	}
	assertUpdateAbortAbsent(t, f, updateAbortName)
	assertUpdateAbortAbsent(t, f, updateAbortPendingName)
	updateHoldUnchanged(t, f.cell, before)
}

func TestDecideUpdateAbortLawfulImages(t *testing.T) {
	for _, row := range []struct {
		name       string
		image      update.HandoffMeaning
		events     int
		revision   uint64
		reason     updateAbortReason
		prestaged  bool
		continuous bool
	}{
		{"old_at_0", update.HandoffOld, 0, 7, "failed step", false, false},
		{"old_at_1", update.HandoffOld, 1, 7, "failed step", false, false},
		{"old_at_9", update.HandoffOld, 9, 7, "failed step", false, false},
		{"prestaged_at_0", update.HandoffPreStaged, 0, 7, "failed step", true, false},
		{"prestaged_at_9", update.HandoffPreStaged, 9, 7, "failed step", true, false},
		{"prestaged_at_16", update.HandoffPreStaged, 16, 7, "failed step", true, false},
		{"staged_at_9", update.HandoffOwnStaged, 9, 8, "failed step", false, true},
		{"staged_at_16", update.HandoffOwnStaged, 16, 8, "failed step", false, true},
		{"faulted_at_16", update.HandoffFaulted, 16, 10, "consent to discard", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, row.events, row.prestaged)
			key := f.events[0].subject.key
			want := expectedUpdateAbort(f, uint64(row.events), row.revision, row.reason)
			updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, updateAbortReader(t, f, row.image, false)))
			fresh := assertUpdateAbortDecision(t, f, want)
			if row.continuous {
				updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, updateAbortReader(t, f, row.image, true)))
				if !bytes.Equal(fresh, assertUpdateAbortDecision(t, f, want)) {
					t.Fatal("continuous and fresh images wrote different abort records")
				}
			}
		})
	}
}

func TestDecideUpdateAbortRefusesNonSource(t *testing.T) {
	for _, row := range []struct {
		name     string
		image    update.HandoffMeaning
		revision uint64
		unknown  bool
	}{
		{"commit", update.HandoffCommitted, 10, false},
		{"activating", update.HandoffActivating, 9, false},
		{"missing_bridge", update.HandoffOwnStaged, 8, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, 16, false)
			key := f.events[0].subject.key
			admit := updateAbortReader(t, f, row.image, false)
			read := func(seen updateProgressObservation) (updateTxnSelection, error) {
				selection, err := admit(seen)
				if row.unknown {
					selection.bridge = nil
				}
				return selection, err
			}
			t.Run("step", func(t *testing.T) {
				assertUpdateAbortRefused(t, f, row.name+" at the step", func() error {
					return f.decideUpdateAbort(t.Context(), key, read)
				})
			})
			t.Run("writer", func(t *testing.T) {
				seen, err := f.observe(t)
				updateHoldCheck(t, err)
				abort := expectedUpdateAbort(f, 16, row.revision, "failed step")
				assertUpdateAbortRefused(t, f, row.name+" at the writer", func() error {
					return f.recordUpdateAbort(t.Context(), key, abort, func() (updateTxnSelection, error) { return read(seen) })
				})
			})
		})
	}
}

func TestRecordUpdateAbortBindsReason(t *testing.T) {
	for _, row := range []struct {
		name     string
		image    update.HandoffMeaning
		revision uint64
		reason   updateAbortReason
	}{
		{"faulted_with_failed_step", update.HandoffFaulted, 10, "failed step"},
		{"staged_with_discard_consent", update.HandoffOwnStaged, 8, "consent to discard"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, 16, false)
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			admit := updateAbortReader(t, f, row.image, false)
			abort := expectedUpdateAbort(f, 16, row.revision, row.reason)
			assertUpdateAbortRefused(t, f, "the wrong reason at the writer", func() error {
				return f.recordUpdateAbort(t.Context(), f.events[0].subject.key, abort, func() (updateTxnSelection, error) { return admit(seen) })
			})
		})
	}
}

func TestRecordUpdateAbortWithdrawsPublication(t *testing.T) {
	f := newUpdateAbortFixture(t, 9, false)
	key := f.events[0].subject.key
	read := updateAbortReader(t, f, update.HandoffOwnStaged, false)
	if f.hold.PublicationWithdrawn() {
		t.Fatal("a hold without an abort is withdrawn")
	}
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	assertUpdateAbortRefused(t, f, "the wrong reason at the writer", func() error {
		return f.recordUpdateAbort(t.Context(), key, expectedUpdateAbort(f, 9, 8, "consent to discard"),
			func() (updateTxnSelection, error) { return read(seen) })
	})
	if f.hold.PublicationWithdrawn() {
		t.Fatal("an abort refused before its effect withdrew the hold")
	}
	updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, read))
	if !f.hold.PublicationWithdrawn() {
		t.Fatal("a recorded abort left its hold free to publish")
	}
	updateHoldCheck(t, f.hold.Close())
	f.updateStore = bindStoppedUpdateStore(t, openUpdateStoreFixture(t, f.cell))
	if f.hold.PublicationWithdrawn() {
		t.Fatal("a later hold inherited the withdrawal")
	}
	updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, read))
	if !f.hold.PublicationWithdrawn() {
		t.Fatal("an equal abort repeated by a later hold left it free to publish")
	}
}

func TestDecideUpdateAbortUsesCompleteEvents(t *testing.T) {
	for _, row := range []struct {
		name     string
		proposed bool
	}{{"proof_for_11", false}, {"proposal_for_11", true}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, 10, false)
			next := f.events[10]
			f.seed(t, next, progressTestLine(next), row.proposed)
			before := updateHoldTree(t, f.cell)
			key := f.events[0].subject.key
			read := updateAbortReader(t, f, update.HandoffOwnStaged, false)
			updateHoldCheck(t, f.withUpdateOperation(t.Context(), key, func(parent *os.File, prep updatePreparation) error {
				facts, err := f.settleUpdateAbortFacts(t.Context(), parent, prep, read)
				if err == nil && facts.decision.Events != 10 {
					t.Fatal("abort counted evidence without a complete line")
				}
				return err
			}))
			updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, read))
			assertUpdateAbortDecision(t, f, expectedUpdateAbort(f, 10, 8, "failed step"))
			assertUpdateAbortOnly(t, f, before)
		})
	}
}

func TestDecideUpdateAbortSettlesJournal(t *testing.T) {
	t.Run("explained_half_line", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 7, false)
		next := f.events[7]
		line := progressTestLine(next)
		f.seed(t, next, line, true)
		journal := f.cell.path(repairLog)
		prefix := updateLogContents(t, journal)
		repairSeed(t, f.cell, prefix+line[:len(line)/2])
		if f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffOld, false)) != nil {
			t.Fatal("abort refused an explained half line")
		}
		if updateLogContents(t, journal) != prefix {
			t.Fatal("abort left the torn journal line")
		}
		assertUpdateAbortDecision(t, f, expectedUpdateAbort(f, 7, 7, "failed step"))
	})
	t.Run("clean_journal_and_repeat", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 9, false)
		fileSync, dirSync, recordEffect := syncFile, syncUpdateJournalDirectory, afterUpdateDisposalRecordEffect
		t.Cleanup(func() {
			syncFile, syncUpdateJournalDirectory, afterUpdateDisposalRecordEffect = fileSync, dirSync, recordEffect
		})
		var fileCalls, dirCalls int
		var sites []string
		syncFile = func(file *os.File) error {
			if file.Name() == f.cell.path(repairLog) {
				fileCalls++
			}
			return fileSync(file)
		}
		syncUpdateJournalDirectory = func(dir string) error {
			if dir == f.cell.path("journal") {
				dirCalls++
			}
			return dirSync(dir)
		}
		afterUpdateDisposalRecordEffect = func(name, site string) error {
			if name == updateAbortName {
				if fileCalls != 1 || dirCalls != 1 {
					t.Fatalf("abort effect %s ran before exactly one journal and directory sync", site)
				}
				sites = append(sites, site)
			}
			return nil
		}
		key := f.events[0].subject.key
		read := updateAbortReader(t, f, update.HandoffOwnStaged, false)
		updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, read))
		if len(sites) == 0 || sites[0] != "record-create" {
			t.Fatal("the clean journal test did not reach the first record effect")
		}
		before := updateHoldTree(t, f.cell)
		fileCalls, dirCalls, sites = 0, 0, nil
		updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, read))
		if !slices.Equal(sites, []string{"directory-sync"}) {
			t.Fatal("equal replay did not limit the writer to its directory sync")
		}
		updateHoldUnchanged(t, f.cell, before)
		sites = nil
		if err := f.decideUpdateAbort(t.Context(), key, updateAbortReader(t, f, update.HandoffOld, false)); err == nil || len(sites) != 0 {
			t.Fatal("a different lawful image replaced the standing abort")
		}
		updateHoldUnchanged(t, f.cell, before)
	})
}

func TestSettleUpdateAbortFacts(t *testing.T) {
	f := newUpdateAbortFixture(t, 16, false)
	subject := f.events[0].subject
	read := updateAbortReader(t, f, update.HandoffFaulted, true)
	updateHoldCheck(t, f.withUpdateOperation(t.Context(), subject.key, func(parent *os.File, prep updatePreparation) error {
		facts, err := f.settleUpdateAbortFacts(t.Context(), parent, prep, read)
		if err != nil {
			return err
		}
		wantPlan := f.plan
		wantPlan.journalRevision = 7
		if facts.plan != wantPlan || facts.subject != subject {
			t.Fatal("settlement did not return the held plan and subject")
		}
		if facts.progress.head != f.events[15].link || facts.progress.health != facts.observation.progress.entries[15] ||
			facts.observation.progress.tail != updateTxnCleanTail {
			t.Fatal("settlement did not return the scanned complete health evidence")
		}
		if facts.selection.journal.rows.target.state != updateTxnRowFaulted || facts.selection.bridge == nil || !facts.selection.bridge.continuous ||
			facts.decision != expectedUpdateAbort(f, 16, 10, "consent to discard") {
			t.Fatal("settlement did not return the admitted image and decision")
		}
		return nil
	}))
	assertUpdateAbortAbsent(t, f, updateAbortName)
	assertUpdateAbortAbsent(t, f, updateAbortPendingName)
}

func TestDecideUpdateAbortRefusesEvent17(t *testing.T) {
	for _, image := range []struct {
		name    string
		meaning update.HandoffMeaning
	}{{"staged", update.HandoffOwnStaged}, {"faulted", update.HandoffFaulted}} {
		for _, row := range []struct {
			name     string
			proposed bool
		}{{"proof", false}, {"proposal", true}} {
			t.Run(image.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateAbortFixture(t, 16, false)
				next := f.events[16]
				f.seed(t, next, progressTestLine(next), row.proposed)
				seen, err := f.observe(t)
				updateHoldCheck(t, err)
				if row.proposed && seen.proposed.link.revision != 17 || !row.proposed && seen.replay.number != 17 {
					t.Fatal("fixture lacked the isolated event 17 evidence")
				}
				assertUpdateAbortRefused(t, f, "event 17 "+row.name, func() error {
					return f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, image.meaning, false))
				})
			})
		}
	}
}

func TestDecideUpdateAbortRefusesTerminal(t *testing.T) {
	f := newUpdateAbortFixture(t, 9, false)
	prep, head := f.preparation, f.events[8].link
	record := updateTerminalRecord{Version: 1, Operation: prep.OperationID, Direction: updateTerminalAborted, Events: 9,
		Last: head.id, Generation: prep.Fence.Generation, Data: prep.Initial.Data, Writer: prep.Witness, At: prep.Fence.Since}
	terminal := filepath.Join(f.dir, "terminal.json")
	updateHoldCheck(t, os.WriteFile(terminal, updateEvidenceTestJSON(t, record), 0o600))
	_, raw, err := readUpdateTerminal(t.Context(), terminal, prep, head, "")
	if err != nil || raw == nil {
		t.Fatal("fixture did not write a canonical terminal record")
	}
	assertUpdateAbortRefused(t, f, "the terminal record", func() error {
		return f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffOwnStaged, false))
	})
}

func TestDecideUpdateAbortRequiresFence(t *testing.T) {
	for _, row := range []string{"changed_since", "absent"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAbortFixture(t, 9, false)
			path := f.cell.path("journal", "maintenance.json")
			if row == "changed_since" {
				fence := f.preparation.Fence
				fence.Since = fence.Since.Add(time.Second)
				updateHoldCheck(t, os.WriteFile(path, updateMaintenanceBytes(fence), 0o600))
			} else {
				updateHoldCheck(t, os.Remove(path))
			}
			assertUpdateAbortRefused(t, f, row+" fence", func() error {
				return f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffOwnStaged, false))
			})
		})
	}
}

func TestDecideUpdateAbortPublicationOutcome(t *testing.T) {
	t.Run("unproved", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 16, false)
		f.hold.MarkPublicationUnproved()
		noProgressPublication(t, "abort on an unproved publication")
		assertUpdateAbortRefused(t, f, "an unproved publication", func() error {
			return f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffFaulted, false))
		})
	})
	t.Run("attempted", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 16, false)
		f.hold.MarkPublicationAttempted()
		updateHoldCheck(t, f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffFaulted, true)))
		assertUpdateAbortDecision(t, f, expectedUpdateAbort(f, 16, 10, "consent to discard"))
	})
}

func TestDecideUpdateAbortReadsAtEachEffect(t *testing.T) {
	for _, row := range []struct {
		name     string
		errorAt  int
		changeAt int
	}{{"first_read_error", 1, 0}, {"second_read_error", 2, 0}, {"switch_pending_at_write", 0, 2}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, 16, false)
			staged := updateAbortReader(t, f, update.HandoffOwnStaged, false)
			activating := updateAbortReader(t, f, update.HandoffActivating, false)
			readErr := errors.New("fixture handoff read failed")
			var first updateProgressObservation
			calls := 0
			read := func(seen updateProgressObservation) (updateTxnSelection, error) {
				calls++
				if calls == 1 {
					first = seen
				}
				if seen != first || seen.progress.tail != updateTxnCleanTail || seen.progress.head.revision != 16 {
					t.Fatal("abort reread did not use the same settled observation")
				}
				if row.changeAt > 0 && calls >= row.changeAt {
					return activating(seen)
				}
				selection, err := staged(seen)
				if calls == row.errorAt {
					return selection, readErr
				}
				return selection, err
			}
			assertUpdateAbortRefused(t, f, row.name, func() error {
				err := f.decideUpdateAbort(t.Context(), f.events[0].subject.key, read)
				if row.errorAt == 1 && err != readErr {
					t.Fatal("first abort read did not return its original error")
				}
				return err
			})
			if calls != max(row.errorAt, row.changeAt) {
				t.Fatal("the isolated abort read was not reached")
			}
		})
	}
}

func TestDecideUpdateAbortRequiresReaderAndColdSource(t *testing.T) {
	f := newUpdateAbortFixture(t, 9, false)
	key := f.events[0].subject.key
	t.Run("nil_reader", func(t *testing.T) {
		noProgressPublication(t, "abort without a reader")
		assertUpdateAbortRefused(t, f, "a missing reader", func() error {
			err := f.decideUpdateAbort(t.Context(), key, nil)
			if err != errUpdateStoreScope {
				t.Fatal("a missing reader did not fail the store scope check")
			}
			return err
		})
	})
	t.Run("no_cold_source", func(t *testing.T) {
		defer func() {
			if recover() != nil {
				t.Error("a missing cold source reached the fence reader")
			}
		}()
		noProgressPublication(t, "abort without a cold source")
		store := f.updateStore
		store.cold = nil
		assertUpdateAbortRefused(t, f, "a missing cold source", func() error {
			err := store.decideUpdateAbort(t.Context(), key, updateAbortReader(t, f, update.HandoffOwnStaged, false))
			if err != errUpdateStoreScope {
				t.Fatal("a missing cold source did not fail the store scope check")
			}
			return err
		})
	})
}

func TestDecideUpdateAbortChecksDisposalRecords(t *testing.T) {
	t.Run("ticket_without_abort", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 9, false)
		prep := f.preparation
		ticket := updateDisposalTicket{Operation: prep.OperationID, Generation: prep.Fence.Generation, Data: prep.Data,
			Custody: f.plan.Custody, Control: [5]string{"1300", "202307071", prep.SourceSystem, "shut down", "0/A"}}
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateDisposalName), updateDisposalRecordBytes(ticket), 0o600))
		assertUpdateAbortRefused(t, f, "a ticket without an abort", func() error {
			return f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffOwnStaged, false))
		})
	})
	t.Run("obsolete_reason_at_reader", func(t *testing.T) {
		f := newUpdateAbortFixture(t, 9, false)
		abort := expectedUpdateAbort(f, 9, 8, "lost candidate")
		path := filepath.Join(f.dir, updateAbortName)
		updateHoldCheck(t, os.WriteFile(path, updateDisposalRecordBytes(abort), 0o600))
		var canonical updateAbortDecision
		if present, err := readUpdateDisposalRecord(t.Context(), path, &canonical); !present || err != nil || canonical != abort {
			t.Fatal("fixture did not write a canonical abort with the obsolete reason")
		}
		before := updateHoldTree(t, f.cell)
		updateHoldCheck(t, f.withUpdateOperation(t.Context(), f.events[0].subject.key, func(parent *os.File, prep updatePreparation) error {
			if _, _, _, err := f.readUpdateDisposalRecords(t.Context(), parent, prep); err != errUpdateStoreRecord {
				t.Fatal("the disposal reader accepted a valid digest with an obsolete reason")
			}
			return nil
		}))
		assertUpdateAbortAbsent(t, f, updateAbortPendingName)
		updateHoldUnchanged(t, f.cell, before)
	})
}

func TestDecideUpdateAbortNextHolder(t *testing.T) {
	for _, row := range []struct {
		name     string
		image    update.HandoffMeaning
		events   int
		revision uint64
		reason   updateAbortReason
	}{
		{"old", update.HandoffOld, 9, 7, "failed step"},
		{"staged", update.HandoffOwnStaged, 16, 8, "failed step"},
		{"faulted", update.HandoffFaulted, 16, 10, "consent to discard"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAbortFixture(t, row.events, false)
			key := f.events[0].subject.key
			want := expectedUpdateAbort(f, uint64(row.events), row.revision, row.reason)
			previousEffect := afterUpdateDisposalRecordEffect
			t.Cleanup(func() { afterUpdateDisposalRecordEffect = previousEffect })
			cut := false
			afterUpdateDisposalRecordEffect = func(name, site string) error {
				if name == updateAbortName && site == "record-write" {
					cut = true
					return errUpdateStoreRecord
				}
				return nil
			}
			err := f.decideUpdateAbort(t.Context(), key, updateAbortReader(t, f, row.image, true))
			afterUpdateDisposalRecordEffect = previousEffect
			if !cut || err == nil {
				t.Fatal("the continuous holder did not cut the record write")
			}
			assertUpdateAbortAbsent(t, f, updateAbortName)
			pending := filepath.Join(f.dir, updateAbortPendingName)
			written, err := os.ReadFile(pending)
			updateHoldCheck(t, err)
			if !bytes.Equal(written, updateDisposalRecordBytes(want)) {
				t.Fatal("the interrupted holder prepared different abort bytes")
			}
			updateHoldCheck(t, os.Truncate(pending, int64(len(written)/2)))
			updateHoldCheck(t, f.hold.Close())
			f.updateStore = openUpdateStoreFixture(t, f.cell)
			f.bindStopped(t)
			fresh := updateAbortReader(t, f, row.image, false)
			updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, fresh))
			recovered := assertUpdateAbortDecision(t, f, want)
			updateHoldCheck(t, os.Remove(filepath.Join(f.dir, updateAbortName)))
			updateHoldCheck(t, f.decideUpdateAbort(t.Context(), key, fresh))
			if !bytes.Equal(recovered, assertUpdateAbortDecision(t, f, want)) {
				t.Fatal("the next holder did not recover the uncut record bytes")
			}
		})
	}
}

func assertUpdateAbortOnly(t *testing.T, f updateEvidenceFixture, before map[string]updateHoldTreeEntry) {
	t.Helper()
	dir, err := filepath.Rel(filepath.Dir(f.cell.cfg.Root), f.dir)
	updateHoldCheck(t, err)
	after := updateHoldTree(t, f.cell)
	delete(after, filepath.Join(dir, updateAbortName))
	oldDir := before[dir]
	newDir := after[dir]
	newDir.ctime, newDir.mtime = oldDir.ctime, oldDir.mtime
	after[dir] = newDir
	if !maps.Equal(before, after) {
		t.Fatal("writing abort changed another file, mode, or directory")
	}
}

func TestDecideUpdateAbortLeavesStagingAndChildAlone(t *testing.T) {
	f := newUpdateAbortFixture(t, 9, false)
	claims := filepath.Join(f.dir, "claims")
	updateHoldCheck(t, os.Mkdir(claims, 0o700))
	updateHoldCheck(t, os.Mkdir(filepath.Join(f.dir, "build"), 0o700))
	partial, empty, foreign := filepath.Join(claims, ".pending-1"), filepath.Join(claims, ".pending-2"), filepath.Join(claims, "foreign")
	claim := update.StageClaim{Installation: f.scope.InstallationID, Operation: f.operation}
	raw := updateEvidenceTestJSON(t, claim)
	updateHoldCheck(t, os.WriteFile(partial, raw[:len(raw)/2], 0o600))
	updateHoldCheck(t, os.WriteFile(empty, nil, 0o600))
	updateHoldCheck(t, os.WriteFile(foreign, []byte("retained"), 0o600))
	members, err := f.readUpdateStageClaims(t.Context())
	updateHoldCheck(t, err)
	if !members[partial].Temporary || members[partial].Invalid || !members[empty].Temporary || members[empty].Invalid || !members[foreign].Invalid {
		t.Fatal("fixture did not distinguish the two temporary claims and the foreign file")
	}
	child := keepUpdatePGDirectionChild(t, f.dir, filepath.Join(f.dir, "signals"), false)
	before := updateHoldTree(t, f.cell)
	updateHoldCheck(t, f.decideUpdateAbort(t.Context(), f.events[0].subject.key, updateAbortReader(t, f, update.HandoffOld, false)))
	assertUpdateAbortDecision(t, f, expectedUpdateAbort(f, 9, 7, "failed step"))
	assertUpdateAbortOnly(t, f, before)
	birth, alive, err := processIdentity(child.pid)
	if err != nil || !alive || birth != child.birth {
		t.Fatal("recording the abort disturbed the private child")
	}
}
