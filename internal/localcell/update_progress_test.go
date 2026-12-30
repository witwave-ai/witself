//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const progressProofKind = "test-proof"

var progressProofBody = []byte{0, 0xff, 1}

type updateProgressFixture struct {
	updateStore
	open, dir string
	events    [updateTxnEventLimit]updateTxnEvent
}

func newUpdateProgressFixture(t *testing.T) updateProgressFixture {
	t.Helper()
	s := newUpdateStoreFixture(t)
	preparation := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), preparation))
	f := updateProgressFixture{
		updateStore: s,
		open:        journalUpdateTestOpen(preparation.OperationID),
		dir:         s.cell.path("journal", "updates", preparation.OperationID),
		events:      updateTxnFixture(updateTxnEventLimit).progress.entries,
	}
	for i := range f.events {
		event := &f.events[i]
		event.subject.key = updateTxnKey{installation: s.scope.InstallationID, operation: preparation.OperationID, generation: preparation.Initial.Counter}
		event.subject.owner.fence = preparation.Fence
		event.proof = ""
	}
	repairSeed(t, s.cell, f.open)
	return f
}

func progressTestLine(event updateTxnEvent) string {
	state := "started"
	if event.kind == updateTxnCompleted {
		state = "done"
	}
	return journalUpdateTestStep(string(event.state), state)
}

func (f updateProgressFixture) path(kind string, number int) string {
	return filepath.Join(f.dir, updateProgressName(kind, number))
}

func (f updateProgressFixture) observe(t *testing.T) (updateProgressObservation, error) {
	t.Helper()
	return f.cell.observeUpdateProgress(t.Context(), updateLogObserve(t, f.cell), f.events[0].subject)
}

func (f updateProgressFixture) seed(t *testing.T, event updateTxnEvent, line string, eventVisible bool) {
	t.Helper()
	proof, err := json.Marshal(updateProgressProof{Version: updateTxnVersion, Event: event.link.id, Kind: progressProofKind, Body: progressProofBody})
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.path("proof", int(event.link.revision)), proof, 0o600))
	if eventVisible {
		event.proof = updateProgressDigest(proof)
		raw, err := json.Marshal(newUpdateProgressRecord(event, line))
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(f.path("event", int(event.link.revision)), raw, 0o600))
	}
}

func (f updateProgressFixture) append(t *testing.T, event updateTxnEvent, line string) error {
	t.Helper()
	return f.appendUpdateProgress(t.Context(), event, line, progressProofKind, progressProofBody)
}

func TestUpdateProgressEighteenLines(t *testing.T) {
	f := newUpdateProgressFixture(t)
	expectedLog := f.open
	for i, event := range f.events {
		line := " " + progressTestLine(event)
		updateHoldCheck(t, f.append(t, event, line))
		expectedLog += line
		seen, err := f.observe(t)
		updateHoldCheck(t, err)
		if seen.progress.head != event.link || seen.suffix != (updateLogSuffix{}) ||
			updateLogContents(t, f.cell.path(repairLog)) != expectedLog {
			t.Fatalf("event %d did not settle its exact prefix", i+1)
		}
		proof, err := os.ReadFile(f.path("proof", i+1))
		updateHoldCheck(t, err)
		event.proof = updateProgressDigest(proof)
		if seen.progress.entries[i] != event {
			t.Fatalf("event %d lost its subject, previous head, or proof", i+1)
		}
	}
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	scanned, ok := updateTxnScan(f.events[0].subject, seen.progress)
	if !ok || scanned.completed != updateCommitted || scanned.health.link != f.events[15].link {
		t.Fatal("stored progress did not feed the evaluator's scan")
	}
}

func TestUpdateProgressReplay(t *testing.T) {
	for _, cut := range []string{"proof_only", "record_only", "torn", "complete", "truncate_interrupted"} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			f.seed(t, event, line, cut != "proof_only")
			switch cut {
			case "torn", "truncate_interrupted":
				repairSeed(t, f.cell, f.open+line[:len(line)-2]+"\x00\x00")
			case "complete":
				repairSeed(t, f.cell, f.open+line)
			}
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			switch cut {
			case "proof_only":
				if seen.progress.head.revision != 0 || seen.suffix != (updateLogSuffix{}) {
					t.Fatal("proof without an event became a proposal")
				}
			case "complete":
				if seen.progress.head != event.link || seen.suffix != (updateLogSuffix{}) {
					t.Fatal("complete line did not count as progress")
				}
			default:
				if seen.progress.head.revision != 0 || seen.suffix != (updateLogSuffix{operationID: event.subject.key.operation, line: line}) {
					t.Fatal("record without a complete line did not preserve the prefix and exact suffix")
				}
			}
			originalProof, err := os.Stat(f.path("proof", 1))
			updateHoldCheck(t, err)
			originalEvent, eventErr := os.Stat(f.path("event", 1))
			if cut == "truncate_interrupted" {
				saved := syncFile
				t.Cleanup(func() { syncFile = saved })
				syncFile = func(*os.File) error { return errors.New("truncate sync interrupted") }
				if err := f.append(t, event, line); err == nil {
					t.Fatal("accepted interrupted truncation")
				}
				syncFile = saved
				if got := updateLogContents(t, f.cell.path(repairLog)); got != f.open {
					t.Fatal("interruption lost the clean authoritative prefix")
				}
				if err := f.append(t, event, line); err == nil {
					t.Fatal("publishing hold settled its own inconclusive effect")
				}
			}
			updateHoldCheck(t, f.hold.Close())
			f.updateStore = openUpdateStoreFixture(t, f.cell)
			updateHoldCheck(t, f.append(t, event, line))
			updateHoldCheck(t, f.append(t, event, line))
			proof, err := os.Stat(f.path("proof", 1))
			updateHoldCheck(t, err)
			finalEvent, err := os.Stat(f.path("event", 1))
			updateHoldCheck(t, err)
			if !os.SameFile(originalProof, proof) || eventErr == nil && !os.SameFile(originalEvent, finalEvent) {
				t.Fatal("replay replaced a surviving immutable record")
			}
			if got := updateLogContents(t, f.cell.path(repairLog)); got != f.open+line {
				t.Fatal("replay altered or duplicated the line")
			}
		})
	}
}

func TestUpdateProgressRefuses(t *testing.T) {
	for _, name := range []string{"different_line", "missing_event", "noncanonical_event", "missing_proof",
		"changed_proof", "gap", "beyond_limit", "foreign_event", "wrong_previous", "done_first", "unexpected_tail", "tail_without_event"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			log := f.open + line
			switch name {
			case "different_line":
				f.seed(t, event, " "+line, true)
			case "missing_event":
				f.seed(t, event, line, false)
			case "noncanonical_event":
				f.seed(t, event, line, true)
				raw, err := os.ReadFile(f.path("event", 1))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.path("event", 1), append(raw, '\n'), 0o600))
			case "missing_proof":
				f.seed(t, event, line, true)
				updateHoldCheck(t, os.Remove(f.path("proof", 1)))
			case "changed_proof":
				f.seed(t, event, line, true)
				path := f.path("proof", 1)
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				tampered := bytes.Replace(raw, []byte(progressProofKind), []byte("edit-proof"), 1)
				updateHoldCheck(t, os.WriteFile(path, tampered, 0o600))
			case "gap", "beyond_limit":
				log = f.open
				later := f.events[1]
				if name == "beyond_limit" {
					later.link.revision = updateTxnEventLimit + 1
				}
				f.seed(t, later, progressTestLine(later), true)
			case "foreign_event":
				event.subject.key.operation, event.subject.owner.fence.OperationID = "foreign", "foreign"
				f.seed(t, event, line, true)
			case "wrong_previous":
				event.previous.id = "other-intent"
				f.seed(t, event, line, true)
			case "done_first":
				event.kind = updateTxnCompleted
				line = progressTestLine(event)
				log = f.open + line
				f.seed(t, event, line, true)
			case "unexpected_tail":
				f.seed(t, event, line, true)
				log = f.open + " " + line[:len(line)-10]
			case "tail_without_event":
				log = f.open + line[:len(line)-10]
			}
			repairSeed(t, f.cell, log)
			got, err := f.observe(t)
			if !errors.Is(err, errUpdateProgress) || got != (updateProgressObservation{}) {
				t.Fatal("corrupt or unproved observation became progress")
			}
		})
	}
}

func TestUpdateProgressAppendRefuses(t *testing.T) {
	for _, name := range []string{"proof_bound", "non_utc", "missing_lf", "wrong_kind", "done_first",
		"foreign_installation", "no_hold", "different_proposal", "stale_hold"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			body := progressProofBody
			want := error(errUpdateProgress)
			switch name {
			case "proof_bound":
				body = make([]byte, updateStoreMaxBytes*3/4)
			case "non_utc":
				line = strings.Replace(line, "Z\"", "+01:00\"", 1)
			case "missing_lf":
				line = strings.TrimSuffix(line, "\n")
			case "wrong_kind":
				line = strings.Replace(line, "\"started\"", "\"done\"", 1)
			case "done_first":
				event.kind = updateTxnCompleted
				line = progressTestLine(event)
			case "foreign_installation":
				event.subject.key.installation = "foreign"
			case "no_hold":
				f.hold = nil
				want = errUpdateStoreScope
			case "different_proposal":
				f.seed(t, event, line, true)
				line = " " + line
			case "stale_hold":
				updateHoldCheck(t, f.hold.Close())
				want = errUpdateStoreScope
			}
			if err := f.appendUpdateProgress(t.Context(), event, line, progressProofKind, body); !errors.Is(err, want) {
				t.Fatalf("unadmitted append returned %v", err)
			}
			if updateLogContents(t, f.cell.path(repairLog)) != f.open {
				t.Fatal("unadmitted append changed the prefix")
			}
			if name != "different_proposal" {
				if _, err := os.Lstat(f.path("proof", 1)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unadmitted append wrote a proof")
				}
			}
		})
	}
}

func TestUpdateProgressWritesProofEventThenLine(t *testing.T) {
	for _, boundary := range []string{"proof", "event", "line", "final_observation"} {
		t.Run(boundary, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			saved := syncFile
			t.Cleanup(func() { syncFile = saved })
			pending := 0
			unknown := errors.New("publication interrupted")
			syncFile = func(file *os.File) error {
				if filepath.Dir(file.Name()) == f.dir {
					pending++
					want := "proof"
					if pending == 2 {
						want = "event"
						if _, err := os.Stat(f.path("proof", 1)); err != nil {
							t.Fatal("event write preceded proof publication")
						}
					}
					if updateLogContents(t, f.cell.path(repairLog)) != f.open {
						t.Fatal("line write preceded record publication")
					}
					if boundary == want {
						return unknown
					}
				} else if updateLogContents(t, f.cell.path(repairLog)) == f.open+line {
					if _, err := os.Stat(f.path("event", 1)); err != nil {
						t.Fatal("line write preceded event publication")
					}
					if boundary == "line" {
						return unknown
					}
					if boundary == "final_observation" {
						updateHoldCheck(t, os.Remove(f.path("event", 1)))
					}
				}
				return saved(file)
			}
			if err := f.append(t, event, line); err == nil {
				t.Fatal("append reported success across an inconclusive effect")
			}
			syncFile = saved
			if boundary == "final_observation" {
				return
			}
			if err := f.append(t, event, line); err == nil {
				t.Fatal("author turned its interrupted write into success")
			}
			updateHoldCheck(t, f.hold.Close())
			f.updateStore = openUpdateStoreFixture(t, f.cell)
			updateHoldCheck(t, f.append(t, event, line))
			if updateLogContents(t, f.cell.path(repairLog)) != f.open+line {
				t.Fatal("independent retry did not leave exactly one complete line")
			}
		})
	}
}
