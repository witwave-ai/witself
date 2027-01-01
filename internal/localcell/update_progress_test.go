//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func progressTestBody(revision uint64) (string, []byte) {
	// Independent wire images. Event six uses the acknowledgment held by the
	// fixture instead of a fixed body.
	forms := [updateTxnEventLimit + 1]struct{ kind, body string }{
		1:  {"prepare", ""},
		2:  {"prepared", ""},
		3:  {"maintenance-request", ""},
		4:  {"maintenance-requested", ""},
		5:  {"absence-check", ""},
		6:  {"host-absence", ""},
		7:  {"source-check", ""},
		8:  {"source-quiet", ""},
		9:  {"copy-and-stage", ""},
		10: {"copy-witness", `{"version":1,"witness":"` + strings.Repeat("a", 64) + `"}`},
		11: {"migration-start", ""},
		12: {"migration-measured", `{"version":1,"postmaster":"attempt_aaaaaaaaaaaaaaaa","migrator":"attempt_bbbbbbbbbbbbbbbb","measured":"AP8B"}`},
		13: {"programs-start", ""},
		14: {"programs-permitted", `{"version":1,"server":"attempt_cccccccccccccccc","worker":"attempt_dddddddddddddddd"}`},
		15: {"health-start", ""},
		16: {"health-evidence", `{"version":1,"sql_target":"` + strings.Repeat("d", 64) + `","live":"AP8B"}`},
		17: {"commit-verified", `{"version":1,"journal_revision":23,"binding":"` + strings.Repeat("e", 64) + `","receipt":"` + strings.Repeat("f", 64) + `"}`},
		18: {"data-landed", `{"version":1,"ticket":"` + strings.Repeat("b", 64) + `"}`},
	}
	if revision >= uint64(len(forms)) {
		return "invalid-revision", nil
	}
	form := forms[revision]
	if form.body == "" {
		return form.kind, nil
	}
	return form.kind, []byte(form.body)
}

type updateProgressFixture struct {
	updateStore
	open, dir   string
	events      [updateTxnEventLimit]updateTxnEvent
	preparation updatePreparation
	intent      updateRecord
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
		preparation: preparation.updatePreparation,
		intent: updateRecord{
			OperationID: preparation.OperationID, InstallationID: s.scope.InstallationID,
			MaintenanceGeneration: preparation.Fence.Generation, Target: preparation.Target,
			Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
		},
	}
	for i := range f.events {
		event := &f.events[i]
		event.subject.key = updateTxnKey{installation: s.scope.InstallationID, operation: preparation.OperationID, generation: preparation.Initial.Counter}
		event.subject.owner = preparation.updateTxnOwner()
		event.proof = ""
	}
	raw, err := json.Marshal(f.intent)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(s.cell.updateIntentPath(preparation.OperationID), raw, 0o600))
	repairSeed(t, s.cell, f.open)
	return f
}

func newUpdateProgressHealthFixture(t *testing.T, revision int) (updateProgressFixture, string) {
	t.Helper()
	f := newUpdateProgressFixture(t)
	event := f.events[revision-1]
	subject := updateProgressProofSubject(event, revision)
	body := `{"version":1,"sql_target":"` + strings.Repeat("d", 64) + `","live":"AP8B"}`
	wire := fmt.Appendf(nil, `{"Version":1,"Event":"event-16","Kind":"health-evidence","Subject":%q,"Body":%q}`,
		subject, base64.StdEncoding.EncodeToString([]byte(body)))
	return f, update.Digest(wire)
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
	log, err := f.cell.readUpdateLog(t.Context())
	if err != nil {
		return updateProgressObservation{}, err
	}
	return f.cell.observeUpdateProgress(t.Context(), log, f.events[0].subject)
}

func (f updateProgressFixture) seed(t *testing.T, event updateTxnEvent, line string, eventVisible bool) {
	t.Helper()
	proof := progressTestProof(event)
	if event.link.revision == 6 {
		proof.Body = updateEvidenceTestJSON(t, f.ack())
	}
	f.seedProof(t, event, line, eventVisible, proof)
}

func (f updateProgressFixture) seedProof(t *testing.T, event updateTxnEvent, line string, eventVisible bool, envelope updateProgressProof) {
	t.Helper()
	proof := updateEvidenceTestJSON(t, envelope)
	updateHoldCheck(t, os.WriteFile(f.path("proof", int(event.link.revision)), proof, 0o600))
	if eventVisible {
		event.proof = updateProgressDigest(proof)
		raw, err := json.Marshal(newUpdateProgressRecord(event, line))
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(f.path("event", int(event.link.revision)), raw, 0o600))
	}
}

func progressTestProof(event updateTxnEvent) updateProgressProof {
	kind, body := progressTestBody(event.link.revision)
	return updateProgressProof{Version: updateTxnVersion, Event: event.link.id, Kind: kind,
		Subject: updateProgressProofSubject(event, int(event.link.revision)), Body: body}
}

func TestUpdateProgressBindsPreparation(t *testing.T) {
	f := newUpdateProgressFixture(t)
	event := f.events[0]
	line := progressTestLine(event)
	f.seed(t, event, line, true)
	repairSeed(t, f.cell, f.open+line)
	seen, err := f.observe(t)
	if err != nil || seen.progress.head != event.link {
		t.Fatal("progress from the recorded preparation was refused")
	}
	for _, row := range []struct {
		name   string
		change func(*updateTxnSubject)
	}{
		{"installation", func(v *updateTxnSubject) { v.key.installation = "other-installation" }},
		{"generation", func(v *updateTxnSubject) { v.key.generation++; v.owner.fence.Generation++ }},
		{"identity", func(v *updateTxnSubject) { v.owner.identity = strings.Repeat("0", 64) }},
		{"directory", func(v *updateTxnSubject) { v.owner.directory = strings.Repeat("0", 64) }},
		{"host", func(v *updateTxnSubject) { v.owner.host = strings.Repeat("0", 64) }},
		{"configuration", func(v *updateTxnSubject) { v.owner.configuration = strings.Repeat("0", 64) }},
		{"boot", func(v *updateTxnSubject) {
			v.owner.boot, v.owner.process = updateTxnRestartBoot, updateTxnRestartBoot+"-84"
		}},
		{"process", func(v *updateTxnSubject) { v.owner.process = v.owner.boot + "-85" }},
		{"pid", func(v *updateTxnSubject) { v.owner.pid++ }},
		{"fence", func(v *updateTxnSubject) { v.owner.fence.Since = v.owner.fence.Since.Add(time.Second) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := event
			row.change(&changed.subject)
			if !updateTxnSameSubject(changed.subject, changed.subject) {
				t.Fatal("fixture is not a valid subject")
			}
			f.seed(t, changed, line, true)
			_, err := f.cell.observeUpdateProgress(t.Context(), updateLogObserve(t, f.cell), changed.subject)
			if err != errUpdateProgress {
				t.Fatal("progress accepted a subject that disagreed with the preparation")
			}
		})
	}
	t.Run("preparation_absent", func(t *testing.T) {
		f.seed(t, event, line, true)
		updateHoldCheck(t, os.Remove(filepath.Join(f.dir, "preparation.json")))
		if _, err := f.observe(t); err != errUpdateProgress {
			t.Fatal("progress was accepted without a preparation")
		}
	})
}

func (f *updateProgressFixture) append(t *testing.T, event updateTxnEvent, line string) error {
	t.Helper()
	if event.link.revision == 2 && f.cell.updateFenceAbsent() {
		updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
	}
	if event.link.revision >= 6 && f.cold == nil {
		f.bindStopped(t)
	}
	var ack updateFenceAcknowledgment
	if event.link.revision == 6 {
		ack = f.ack()
	}
	kind, body := progressTestBody(event.link.revision)
	return f.appendUpdateProgress(t.Context(), event, line, kind, body, ack)
}

func (f *updateProgressFixture) bindStopped(t *testing.T) {
	t.Helper()
	f.updateStore = bindStoppedUpdateStore(t, f.updateStore)
}

// From event 6 on only a store that holds the stopped source may write.
func bindStoppedUpdateStore(t *testing.T, s updateStore) updateStore {
	t.Helper()
	bound, err := s.underUpdateColdSource(updateColdSource{cell: s.cell, hold: s.hold, installationID: s.scope.InstallationID,
		hostSession: updateColdTestHost(func(context.Context, string) error { return nil })})
	updateHoldCheck(t, err)
	return bound
}

func (f updateProgressFixture) ack() updateFenceAcknowledgment {
	return updateFenceAcknowledgment{
		InstallationID: f.scope.InstallationID, Fence: f.preparation.Fence,
		Evaluator: update.EvaluatorIdentity(f.preparation.Witness), JournalRevision: f.preparation.StopEpoch,
		Previous: updateProgressLink{f.events[4].link.id, f.events[4].link.revision},
		source:   f.cold,
	}
}

func TestUpdateProgressEighteenLines(t *testing.T) {
	f := newUpdateProgressFixture(t)
	expectedLog := f.open
	for i, event := range f.events {
		line := progressTestLine(event)
		updateHoldCheck(t, f.append(t, event, line))
		expectedLog += line
		seen, err := f.observe(t)
		updateHoldCheck(t, err)
		if seen.progress.head != event.link || seen.progress.tail != updateTxnTailObserved || seen.suffix != (updateLogSuffix{}) ||
			updateLogContents(t, f.cell.path(repairLog)) != expectedLog {
			t.Fatalf("event %d did not settle its exact prefix", i+1)
		}
		proof, err := os.ReadFile(f.path("proof", i+1))
		updateHoldCheck(t, err)
		kind, body := progressTestBody(uint64(i + 1))
		if i+1 == 6 {
			body = updateEvidenceTestJSON(t, f.ack())
		}
		bodyImage := "null"
		if body != nil {
			bodyImage = strconv.Quote(base64.StdEncoding.EncodeToString(body))
		}
		subject := update.Digest(fmt.Appendf(nil, "update-progress-proof-v1 %q %q %d %q %d %q %d",
			event.subject.key.installation, event.subject.key.operation, event.subject.key.generation,
			event.subject.intent, i+1, event.previous.id, event.previous.revision))
		wire := fmt.Appendf(nil, `{"Version":1,"Event":%q,"Kind":%q,"Subject":%q,"Body":%s}`, event.link.id, kind, subject, bodyImage)
		if !bytes.Equal(proof, wire) {
			t.Fatalf("event %d used a different proof envelope", i+1)
		}
		assertProgressTestEvidence(t, seen, i+1, body)
		if i+1 == 6 && (*seen.evidence)[i].acknowledgment.source != nil {
			t.Fatal("the decoded acknowledgment retained the writing source")
		}
		event.proof = updateProgressDigest(proof)
		if seen.progress.entries[i] != event {
			t.Fatalf("event %d lost its subject, previous head, or proof", i+1)
		}
	}
	seen, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, updateLogObserve(t, f.cell), f.events[0].subject, &f.updateStore)
	updateHoldCheck(t, err)
	scanned, ok := updateTxnScan(f.events[0].subject, seen.progress)
	if !ok || scanned.completed != updateCommitted || scanned.health.link != f.events[15].link {
		t.Fatal("stored progress did not feed the evaluator's scan")
	}
}

func assertProgressTestEvidence(t *testing.T, seen updateProgressObservation, number int, want []byte) {
	t.Helper()
	var got updateProgressEvidence
	if seen.evidence != nil {
		got = (*seen.evidence)[number-1]
	}
	if want == nil {
		if got != (updateProgressEvidence{}) {
			t.Fatalf("event %d reported claims without a complete body", number)
		}
		return
	}
	var exact update.ProgressEvidence
	var object any
	switch number {
	case 6:
		exact.Acknowledgment, object = true, got.acknowledgment
	case 10:
		exact.Copy, object = got.Copy, got.Copy
	case 12:
		exact.Migration, object = got.Migration, got.Migration
	case 14:
		exact.Programs, object = got.Programs, got.Programs
	case 16:
		exact.Health, object = got.Health, got.Health
	case 17:
		exact.Commit, object = got.Commit, got.Commit
	case 18:
		exact.Landing, object = got.Landing, got.Landing
	}
	if got.ProgressEvidence != exact || number != 6 && got.acknowledgment != nil ||
		!bytes.Equal(updateEvidenceTestJSON(t, object), want) {
		t.Fatalf("event %d did not report its exact typed claims", number)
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
				if seen.progress.head.revision != 0 || seen.suffix != (updateLogSuffix{}) || seen.replay.number != 1 || seen.replay.event != event.link.id {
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

func TestUpdateProgressEveryByteCut(t *testing.T) {
	f := newUpdateProgressFixture(t)
	const number = 17
	for _, event := range f.events[:number] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	path := f.cell.path(repairLog)
	complete := updateLogContents(t, path)
	line := updateLogObserve(t, f.cell).lines[number-1]
	prefix := strings.TrimSuffix(complete, line)
	updateHoldCheck(t, f.hold.Close())
	for cut := range len(line) + 1 {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			repairSeed(t, f.cell, prefix+line[:cut])
			fresh := bindStoppedUpdateStore(t, openUpdateStoreFixture(t, f.cell))
			subject := f.events[0].subject
			log := updateLogObserve(t, f.cell)
			observed, err := f.cell.observeUpdateProgress(t.Context(), log, subject)
			updateHoldCheck(t, err)
			if _, ok := updateTxnScan(subject, observed.progress); ok || observed.progress.tail != updateTxnTailObserved {
				t.Fatal("plain observation passed the settled scan")
			}
			settled, settledLog, err := f.cell.settleUpdateProgress(t.Context(), fresh.hold, log, subject, &fresh)
			updateHoldCheck(t, err)
			if scanned, ok := updateTxnScan(subject, settled.progress); !ok || scanned.head != observed.progress.head {
				t.Fatal("held settlement did not verify the complete prefix")
			}
			current := updateLogObserve(t, f.cell)
			if settledLog.tornTail || settledLog.length != log.durableBytes ||
				!sameUpdateLogFile(settledLog.nameFile, current.nameFile) ||
				!os.SameFile(settledLog.directory, current.directory) {
				t.Fatal("held settlement did not return the flushed log")
			}
			event, replayLine := observed.proposed, observed.suffix.line
			if cut == len(line) {
				event, replayLine = observed.progress.entries[number-1], log.lines[number-1]
			}
			var proof updateProgressProof
			_, err = readUpdateProgressRecord(t.Context(), f.path("proof", number), &proof)
			updateHoldCheck(t, err)
			updateHoldCheck(t, fresh.appendUpdateProgress(t.Context(), event, replayLine, proof.Kind, proof.Body, updateFenceAcknowledgment{}))
			settled, _, err = f.cell.settleUpdateProgress(t.Context(), fresh.hold, updateLogObserve(t, f.cell), subject, &fresh)
			updateHoldCheck(t, err)
			if scanned, ok := updateTxnScan(subject, settled.progress); !ok || scanned.head.revision != number || updateLogContents(t, path) != complete {
				t.Fatal("successor did not settle exactly one replayed progress line")
			}
		})
	}
}

func TestUpdateProgressReplaysOnlyExactOrphanProof(t *testing.T) {
	f := newUpdateProgressFixture(t)
	const number = 17
	for _, event := range f.events[:number-1] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	path := f.cell.path(repairLog)
	prefix := updateLogContents(t, path)
	proposed := f.events[number-1]
	proposed.link.id = "surviving-link-seventeen"
	updateHoldCheck(t, f.append(t, proposed, progressTestLine(proposed)))
	updateHoldCheck(t, f.hold.Close())
	repairSeed(t, f.cell, prefix)
	updateHoldCheck(t, os.Remove(f.path("event", number)))
	f.updateStore = bindStoppedUpdateStore(t, openUpdateStoreFixture(t, f.cell))
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(f.path("proof", number))
	updateHoldCheck(t, err)
	if seen.replay != (updateProgressReplay{number: number, event: "surviving-link-seventeen", proof: string(raw)}) ||
		seen.progress.head.revision != number-1 || seen.suffix != (updateLogSuffix{}) || seen.proposed != (updateTxnEvent{}) {
		t.Fatal("observer did not preserve the orphan proof separately from progress")
	}
	var proof updateProgressProof
	updateHoldCheck(t, json.Unmarshal([]byte(seen.replay.proof), &proof))
	replay := f.events[number-1]
	replay.previous, replay.link.id = seen.progress.head, seen.replay.event
	line := progressTestLine(replay)
	for _, mismatch := range []string{"identifier", "proof_bytes"} {
		t.Run(mismatch, func(t *testing.T) {
			event, body := replay, proof.Body
			if mismatch == "identifier" {
				event.link.id = "another-link"
			} else {
				body = bytes.Replace(body, []byte(strings.Repeat("f", 64)), []byte(strings.Repeat("a", 64)), 1)
			}
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncFile = func(*os.File) error {
				t.Error("mismatched replay reached publication")
				return errUpdateProgress
			}
			if err := f.appendUpdateProgress(t.Context(), event, line, proof.Kind, body, updateFenceAcknowledgment{}); err != errUpdateProgress ||
				updateLogContents(t, path) != prefix {
				t.Fatal("orphan proof allowed different replay evidence")
			}
		})
	}
	before, err := os.Stat(f.path("proof", number))
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.appendUpdateProgress(t.Context(), replay, line, proof.Kind, proof.Body, updateFenceAcknowledgment{}))
	after, err := os.Stat(f.path("proof", number))
	updateHoldCheck(t, err)
	if !os.SameFile(before, after) || updateLogContents(t, path) != prefix+line {
		t.Fatal("replay did not preserve the proof and append exactly one event")
	}
}

func TestUpdateProgressNextMembers(t *testing.T) {
	const number = 3
	for _, row := range []string{"neither", "proof", "pair", "event_only", "wrong_subject", "wrong_identity", "wrong_previous", "extra", "unknown"} {
		t.Run(row, func(t *testing.T) {
			f := progressTestBefore(t, number)
			event := f.events[number-1]
			line := progressTestLine(event)
			proof := progressTestProof(event)
			prefix := updateLogContents(t, f.cell.path(repairLog))
			before, err := f.observe(t)
			updateHoldCheck(t, err)
			switch row {
			case "wrong_subject":
				foreign := progressTestBefore(t, number)
				next := foreign.events[number-1]
				proof = progressTestProof(next)
				foreign.seedProof(t, next, progressTestLine(next), true, proof)
				got, err := foreign.observe(t)
				updateHoldCheck(t, err)
				if got.proposed.link != next.link || proof.Subject == updateProgressProofSubject(event, number) {
					t.Fatal("foreign proof fixture lacked a valid, distinct subject")
				}
			case "wrong_identity":
				proof.Event = "different-next-event"
			case "wrong_previous":
				event.previous.id = "different-complete-head"
			}
			raw := updateEvidenceTestJSON(t, proof)
			switch row {
			case "neither":
			case "extra", "unknown":
				name := f.path("proof", number+1)
				if row == "unknown" {
					name = filepath.Join(f.dir, "event-unknown.json")
				}
				updateHoldCheck(t, os.WriteFile(name, raw, 0o600))
			default:
				f.seedProof(t, event, line, row != "proof", proof)
				if row == "event_only" {
					updateHoldCheck(t, os.Remove(f.path("proof", number)))
				}
			}
			updateHoldCheck(t, f.hold.Close())
			f.updateStore = openUpdateStoreFixture(t, f.cell)
			noProgressPublication(t, "reading the next member")
			tree := updateHoldTree(t, f.cell)
			seen, err := f.observe(t)
			switch row {
			case "neither", "proof", "pair":
				updateHoldCheck(t, err)
				want := before
				want.replay, want.proposed, want.suffix = updateProgressReplay{}, updateTxnEvent{}, updateLogSuffix{}
				if row == "proof" {
					want.replay = updateProgressReplay{number: number, event: event.link.id, proof: string(raw)}
				}
				if row == "pair" {
					event.proof = updateProgressDigest(raw)
					want.proposed = event
					want.suffix = updateLogSuffix{operationID: event.subject.key.operation, line: line}
				}
				if !reflect.DeepEqual(seen.preparation, want.preparation) || !reflect.DeepEqual(seen.evidence, want.evidence) {
					t.Fatal("next member changed the authenticated preparation or completed evidence")
				}
				seen.preparation, seen.evidence = want.preparation, want.evidence
				if seen != want || seen.progress.head != f.events[number-2].link || seen.acked {
					t.Fatal("next member failed to preserve the exact replay or proposal separately from the complete head")
				}
			default:
				if err != errUpdateProgress || seen != (updateProgressObservation{}) {
					t.Fatal("inadmissible next member returned usable progress")
				}
				if row == "extra" || row == "unknown" {
					log := updateLogObserve(t, f.cell)
					seen, err := f.cell.observeUpdateProgressPrefix(t.Context(), log, event.subject, true)
					if err != errUpdateProgress || seen != (updateProgressObservation{}) {
						t.Fatal("complete-only reading admitted a forbidden progress name")
					}
				}
			}
			if updateLogContents(t, f.cell.path(repairLog)) != prefix {
				t.Fatal("reading the next member changed the complete journal bytes")
			}
			updateHoldUnchanged(t, f.cell, tree)
		})
	}
	t.Run("direct_predecessor", func(t *testing.T) {
		f := progressTestBefore(t, number)
		seen, err := f.observe(t)
		updateHoldCheck(t, err)
		event := f.events[number-1]
		event.proof = updateProgressDigest(updateEvidenceTestJSON(t, progressTestProof(event)))
		seen.progress.entries[number-1], seen.progress.head = event, event.link
		if _, ok := updateTxnScanPrefix(event.subject, seen.progress); !ok {
			t.Fatal("direct check lacked a valid complete chain")
		}
		event.previous.id = "different-complete-head"
		seen.progress.entries[number-1] = event
		if _, ok := updateTxnScanPrefix(event.subject, seen.progress); ok {
			t.Fatal("direct check admitted a different previous link")
		}
	})
}

func TestUpdateProgressAppendConflictsBeforeEffect(t *testing.T) {
	const number = 16
	for _, row := range []string{"proof_body", "proposal_time", "complete_time", "complete_proof", "caller_digest"} {
		t.Run(row, func(t *testing.T) {
			f := progressTestBefore(t, number)
			event := f.events[number-1]
			line := progressTestLine(event)
			proof := progressTestProof(event)
			journal := f.cell.path(repairLog)
			before := updateLogContents(t, journal)
			f.seedProof(t, event, line, row != "proof_body", proof)
			if row == "complete_time" || row == "complete_proof" {
				before += line
				repairSeed(t, f.cell, before)
			}
			updateHoldCheck(t, f.hold.Close())
			f.updateStore = bindStoppedUpdateStore(t, openUpdateStoreFixture(t, f.cell))
			original, err := f.observe(t)
			updateHoldCheck(t, err)
			if row == "proof_body" && original.replay.number != number ||
				(row == "proposal_time" || row == "caller_digest") && original.suffix.line != line ||
				(row == "complete_time" || row == "complete_proof") && original.progress.head != event.link {
				t.Fatal("conflict fixture did not reach its replay comparison")
			}
			changed, differentLine, differentBody := event, line, proof.Body
			switch row {
			case "proof_body", "complete_proof":
				differentBody = bytes.Replace(proof.Body, []byte(`"AP8B"`), []byte(`"AP8C"`), 1)
				other, valid := update.DecodeProgressEvidence(number, proof.Kind, differentBody)
				if !valid || other.Health == nil || bytes.Equal(proof.Body, differentBody) {
					t.Fatal("conflict must use a different valid proof body")
				}
			case "proposal_time", "complete_time":
				differentLine = strings.Replace(line, "2026-", "2027-", 1)
				if differentLine == line || !validUpdateProgressLine(event, differentLine) {
					t.Fatal("conflict must change just the canonical line time")
				}
			case "caller_digest":
				changed.proof = updateProgressDigest([]byte("different caller proof"))
			}
			t.Run("refusal", func(t *testing.T) {
				noProgressPublication(t, "conflicting append")
				tree := updateHoldTree(t, f.cell)
				if err := f.appendUpdateProgress(t.Context(), changed, differentLine, proof.Kind, differentBody, updateFenceAcknowledgment{}); err != errUpdateProgress {
					t.Fatal("append did not refuse the isolated conflict")
				}
				updateHoldUnchanged(t, f.cell, tree)
			})
			updateHoldCheck(t, f.appendUpdateProgress(t.Context(), event, line, proof.Kind, proof.Body, updateFenceAcknowledgment{}))
			updateHoldCheck(t, f.appendUpdateProgress(t.Context(), event, line, proof.Kind, proof.Body, updateFenceAcknowledgment{}))
			if !strings.HasSuffix(before, line) {
				before += line
			}
			if got := updateLogContents(t, journal); got != before || len(updateLogObserve(t, f.cell).lines) != number {
				t.Fatal("exact replay did not leave precisely one line")
			}
		})
	}
}

func noProgressPublication(t *testing.T, action string) {
	t.Helper()
	file, logFolder, storeFolder := syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory
	t.Cleanup(func() {
		syncFile, syncUpdateJournalDirectory, syncUpdateStoreDirectory = file, logFolder, storeFolder
	})
	syncFile = func(*os.File) error {
		t.Errorf("%s attempted a file sync", action)
		return errUpdateProgress
	}
	folder := func(string) error {
		t.Errorf("%s attempted a directory sync", action)
		return errUpdateProgress
	}
	syncUpdateJournalDirectory, syncUpdateStoreDirectory = folder, folder
}

func TestUpdateProgressRefusesInvalidOrphanProof(t *testing.T) {
	for _, field := range []string{"version", "kind", "event", "form", "number", "privacy"} {
		t.Run(field, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			proof := progressTestProof(f.events[0])
			number := 1
			switch field {
			case "version":
				proof.Version++
			case "kind":
				proof.Kind = "invalid kind"
			case "event":
				proof.Event = ""
			case "number":
				number++
			}
			raw, err := json.Marshal(proof)
			updateHoldCheck(t, err)
			if field == "form" {
				raw = append(raw, '\n')
			}
			path := f.path("proof", number)
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			if field == "privacy" {
				updateHoldCheck(t, os.Chmod(path, 0o644))
			}
			if seen, err := f.observe(t); err != errUpdateProgress || seen != (updateProgressObservation{}) {
				t.Fatal("observer returned invalid replay evidence")
			}
		})
	}
}

func TestUpdateProgressProofSubject(t *testing.T) {
	t.Run("domain", func(t *testing.T) {
		event := updateTxnEvent{
			subject:  updateTxnSubject{key: updateTxnKey{"installation", "operation", 3}, intent: "intent"},
			previous: updateTxnLink{id: "head", revision: 6},
		}
		want := update.Digest([]byte(`update-progress-proof-v1 "installation" "operation" 3 "intent" 7 "head" 6`))
		if updateProgressProofSubject(event, 7) != want {
			t.Fatal("proof subject used a different domain or encoding")
		}
	})
	for _, row := range []struct {
		name   string
		change func(*updateTxnEvent, *int)
	}{
		{"installation", func(e *updateTxnEvent, _ *int) { e.subject.key.installation = "other-installation" }},
		{"operation", func(e *updateTxnEvent, _ *int) { e.subject.key.operation = "other-operation" }},
		{"generation", func(e *updateTxnEvent, _ *int) { e.subject.key.generation++ }},
		{"intent", func(e *updateTxnEvent, _ *int) { e.subject.intent = "other-intent" }},
		{"event_number", func(_ *updateTxnEvent, n *int) { *n = 2 }},
		{"previous_id", func(e *updateTxnEvent, _ *int) { e.previous.id = "other-head" }},
		{"previous_revision", func(e *updateTxnEvent, _ *int) { e.previous.revision++ }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			other, number := event, 1
			row.change(&other, &number)
			proof := progressTestProof(event)
			proof.Subject = updateProgressProofSubject(other, number)
			raw, err := json.Marshal(proof)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(f.path("proof", 1), raw, 0o600))
			if got, err := f.observe(t); err != errUpdateProgress || got != (updateProgressObservation{}) {
				t.Fatal("orphan proof accepted a different subject member")
			}
		})
	}
}

func TestUpdateProgressTransplantedProof(t *testing.T) {
	f, foreign := newUpdateProgressFixture(t), newUpdateProgressFixture(t)
	event, line := f.events[0], progressTestLine(f.events[0])
	if updateProgressProofSubject(event, 1) == updateProgressProofSubject(foreign.events[0], 1) {
		t.Fatal("fixture did not create distinct proof subjects")
	}
	foreign.seed(t, foreign.events[0], progressTestLine(foreign.events[0]), false)
	if seen, err := foreign.observe(t); err != nil || seen.replay.number != 1 {
		t.Fatal("foreign proof did not pass under its own preparation")
	}
	raw, err := os.ReadFile(foreign.path("proof", 1))
	updateHoldCheck(t, err)
	for _, state := range []string{"orphan", "complete"} {
		t.Run(state, func(t *testing.T) {
			updateHoldCheck(t, os.WriteFile(f.path("proof", 1), raw, 0o600))
			if state == "complete" {
				event.proof = updateProgressDigest(raw)
				record, err := json.Marshal(newUpdateProgressRecord(event, line))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.path("event", 1), record, 0o600))
				repairSeed(t, f.cell, f.open+line)
			}
			if got, err := f.observe(t); err != errUpdateProgress || got != (updateProgressObservation{}) {
				t.Fatal("observer accepted a proof belonging to another preparation")
			}
		})
	}
}

func TestUpdateProgressFence(t *testing.T) {
	for _, row := range []struct {
		name   string
		number int
		fence  string
	}{
		{"first_with_fence", 1, "exact"},
		{"later_without_fence", 2, ""},
		{"later_with_other_bytes", 2, "different"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			if row.number == 2 {
				updateHoldCheck(t, f.append(t, f.events[0], progressTestLine(f.events[0])))
			}
			if row.fence != "" {
				raw := updateMaintenanceBytes(f.preparation.Fence)
				if row.fence == "different" {
					raw = append(raw, '\n')
				}
				updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), raw, 0o600))
			}
			event := f.events[row.number-1]
			line := progressTestLine(event)
			kind, body := progressTestBody(event.link.revision)
			before := updateLogContents(t, f.cell.path(repairLog))
			t.Run("publish", func(t *testing.T) {
				if err := f.appendUpdateProgress(t.Context(), event, line, kind, body, updateFenceAcknowledgment{}); err != errUpdateProgress {
					t.Fatal("append accepted the wrong fence for this event number")
				}
				if _, err := os.Lstat(f.path("proof", row.number)); !errors.Is(err, os.ErrNotExist) ||
					updateLogContents(t, f.cell.path(repairLog)) != before {
					t.Fatal("fence refusal published evidence or changed the journal")
				}
			})
			for _, eventVisible := range []bool{false, true} {
				name := "read_orphan"
				if eventVisible {
					name = "read_proposal"
				}
				t.Run(name, func(t *testing.T) {
					f.seed(t, event, line, eventVisible)
					got, err := f.observe(t)
					if row.number == 1 {
						if err != nil || got.preparation == nil || got.progress.head != (updateTxnLink{id: event.subject.intent}) ||
							got.proposed != (updateTxnEvent{}) || got.suffix != (updateLogSuffix{}) || got.replay != (updateProgressReplay{}) ||
							got.evidence != nil || got.acked {
							t.Fatal("event one beside the replayed fence was not left outside the complete prefix")
						}
					} else if err != errUpdateProgress || got != (updateProgressObservation{}) {
						t.Fatal("observer accepted the wrong fence before the event line")
					}
				})
			}
		})
	}
}

func TestUpdateProgressRefusesTerminalPublication(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 1)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	event := f.events[1]
	kind, body := progressTestBody(event.link.revision)
	if err := f.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body,
		updateFenceAcknowledgment{}); err != errUpdateProgress {
		t.Fatal("append accepted an event after the terminal record")
	}
	if _, err := os.Lstat(f.updateProgressFixture.path("proof", 2)); !errors.Is(err, os.ErrNotExist) ||
		updateLogContents(t, f.cell.path(repairLog)) != f.prefix {
		t.Fatal("append wrote proof or appended a line after the terminal record")
	}
}

func TestUpdateProgressRefusesEndedOperation(t *testing.T) {
	// Only the name decides, so the records need not describe this operation.
	whole := func(record any) string { return string(updateDisposalRecordBytes(record)) }
	for _, row := range []struct {
		name, file, bytes string
		ended             bool
	}{
		{"abort", updateAbortName, whole(updateAbortDecision{Reason: updateAbortFailedStep}), true},
		{"damaged_abort", updateAbortName, "{", true},
		{"disposal_ticket", updateDisposalName, whole(updateDisposalTicket{}), true},
		{"disposal_completion", updateDisposedName, whole(updateDisposalCompletion{}), true},
		{"pending_abort", updateAbortPendingName, "{", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			updateHoldCheck(t, f.append(t, f.events[0], progressTestLine(f.events[0])))
			updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, row.file), []byte(row.bytes), 0o600))
			journal, line := f.cell.path(repairLog), progressTestLine(f.events[1])
			prefix := updateLogContents(t, journal)
			err := f.append(t, f.events[1], line)
			if !row.ended {
				if err != nil || updateLogContents(t, journal) != prefix+line {
					t.Fatalf("an abort that was never published stopped the next event: %v", err)
				}
				return
			}
			if err != errUpdateProgress {
				t.Fatalf("append beside %s returned %v", row.file, err)
			}
			if updateLogContents(t, journal) != prefix {
				t.Fatal("refused append changed the journal")
			}
			if _, err := os.Lstat(f.path("proof", 2)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused append left a proof")
			}
			if err := f.hold.RevalidatePair(t.Context(), f.cell.cfg.Root); err != nil {
				t.Fatalf("refused append spoiled its hold: %v", err)
			}
		})
	}
}

func TestUpdateProgressReadsAcknowledgmentEpoch(t *testing.T) {
	for _, state := range []string{"orphan", "proposed", "complete"} {
		t.Run(state, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			for _, event := range f.events[:6] {
				updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
			}
			event := f.events[5]
			line := progressTestLine(event)
			ack := f.ack()
			ack.JournalRevision++
			proof := progressTestProof(event)
			var err error
			proof.Body, err = json.Marshal(ack)
			updateHoldCheck(t, err)
			raw, err := json.Marshal(proof)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(f.path("proof", 6), raw, 0o600))
			if state != "complete" {
				path := f.cell.path(repairLog)
				repairSeed(t, f.cell, strings.TrimSuffix(updateLogContents(t, path), line))
			}
			if state == "orphan" {
				updateHoldCheck(t, os.Remove(f.path("event", 6)))
			} else {
				event.proof = updateProgressDigest(raw)
				record, err := json.Marshal(newUpdateProgressRecord(event, line))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.path("event", 6), record, 0o600))
			}
			if got, err := f.observe(t); err != errUpdateProgress || got != (updateProgressObservation{}) {
				t.Fatal("observer accepted a nonzero journal revision different from the stop epoch")
			}
		})
	}
}

func TestUpdateProgressSuccessorCannotReplayAcknowledgment(t *testing.T) {
	for _, cut := range []string{"proof_only", "proposed_event"} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			for _, event := range f.events[:5] {
				updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
			}
			path := f.cell.path(repairLog)
			prefix := updateLogContents(t, path)
			event := f.events[5]
			line := progressTestLine(event)
			updateHoldCheck(t, f.append(t, event, line))
			updateHoldCheck(t, f.hold.Close())
			repairSeed(t, f.cell, prefix)
			if cut == "proof_only" {
				updateHoldCheck(t, os.Remove(f.path("event", 6)))
			}
			f.updateStore = bindStoppedUpdateStore(t, openUpdateStoreFixture(t, f.cell))
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			if seen.acked || seen.progress.head != f.events[4].link || seen.progress.entries[5] != (updateTxnEvent{}) {
				t.Fatal("incomplete acknowledgment counted as completed progress")
			}
			assertProgressTestEvidence(t, seen, 6, nil)
			ack := f.ack()
			proof := progressTestProof(event)
			proof.Body = updateEvidenceTestJSON(t, ack)
			wantProof := updateEvidenceTestJSON(t, proof)
			gotProof, err := os.ReadFile(f.path("proof", 6))
			updateHoldCheck(t, err)
			if !bytes.Equal(gotProof, wantProof) || ack.source != f.cold ||
				!validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
				t.Fatal("successor fixture did not supply the same valid acknowledgment bytes under its fresh hold")
			}
			if cut == "proof_only" {
				if seen.replay != (updateProgressReplay{number: 6, event: event.link.id, proof: string(gotProof)}) || seen.proposed != (updateTxnEvent{}) {
					t.Fatal("unlined acknowledgment proof lost its exact replay evidence")
				}
			} else {
				proposed := event
				proposed.proof = updateProgressDigest(gotProof)
				if seen.proposed != proposed || seen.suffix.line != line || seen.replay != (updateProgressReplay{}) {
					t.Fatal("unlined acknowledgment pair lost its separate proposal")
				}
			}
			noProgressPublication(t, "conflicting append")
			tree := updateHoldTree(t, f.cell)
			if err := f.appendUpdateProgress(t.Context(), event, line, "", nil, ack); err != errUpdateProgress || updateLogContents(t, path) != prefix {
				t.Fatal("a successor replayed an incomplete acknowledgment from another hold")
			}
			updateHoldUnchanged(t, f.cell, tree)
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
				other := strings.Replace(line, "2026-", "2027-", 1)
				if other == line || !validUpdateProgressLine(event, other) {
					t.Fatal("changed line fixture must remain canonical")
				}
				f.seed(t, event, other, true)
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
				for _, step := range f.events[:16] {
					updateHoldCheck(t, f.append(t, step, progressTestLine(step)))
				}
				log = updateLogContents(t, f.cell.path(repairLog))
				path := f.path("proof", 16)
				var proof updateProgressProof
				original, err := readUpdateProgressRecord(t.Context(), path, &proof)
				updateHoldCheck(t, err)
				proof.Body = bytes.Replace(proof.Body, []byte(`"AP8B"`), []byte(`"AP8C"`), 1)
				tampered := updateEvidenceTestJSON(t, proof)
				if bytes.Equal(tampered, original) {
					t.Fatal("stale-digest fixture did not change the live evidence")
				}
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
				proof := progressTestProof(event)
				event.previous.id = "other-intent"
				f.seedProof(t, event, line, true, proof)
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
			if err == nil || name != "done_first" && !errors.Is(err, errUpdateProgress) || got != (updateProgressObservation{}) {
				t.Fatal("corrupt or unproved observation became progress")
			}
		})
	}
}

func TestUpdateProgressAppendRefuses(t *testing.T) {
	for _, name := range []string{"leading_space", "non_utc", "missing_lf", "wrong_kind", "done_first", "provided_proof",
		"foreign_installation", "no_hold", "different_proposal", "stale_hold"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			event := f.events[0]
			line := progressTestLine(event)
			kind, body := progressTestBody(event.link.revision)
			want := error(errUpdateProgress)
			switch name {
			case "leading_space":
				line = " " + line
			case "non_utc":
				line = strings.Replace(line, "Z\"", "+01:00\"", 1)
			case "missing_lf":
				line = strings.TrimSuffix(line, "\n")
			case "wrong_kind":
				line = strings.Replace(line, "\"started\"", "\"done\"", 1)
			case "done_first":
				event.kind = updateTxnCompleted
				line = progressTestLine(event)
			case "provided_proof":
				event.proof = update.Digest([]byte("another-proof"))
			case "foreign_installation":
				event.subject.key.installation = "foreign"
			case "no_hold":
				f.hold = nil
				want = errUpdateStoreScope
			case "different_proposal":
				f.seed(t, event, line, true)
				line = strings.Replace(line, "2026-", "2027-", 1)
			case "stale_hold":
				updateHoldCheck(t, f.hold.Close())
				want = errUpdateStoreScope
			}
			if err := f.appendUpdateProgress(t.Context(), event, line, kind, body, updateFenceAcknowledgment{}); !errors.Is(err, want) {
				t.Fatalf("unadmitted append returned %v", err)
			}
			if updateLogContents(t, f.cell.path(repairLog)) != f.open {
				t.Fatal("unadmitted append changed the prefix")
			}
			if name != "different_proposal" {
				for _, record := range []string{"proof", "event"} {
					if _, err := os.Lstat(f.path(record, 1)); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("unadmitted append published progress evidence")
					}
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

func TestUpdateProgressRequiresHeldAcknowledgment(t *testing.T) {
	for _, row := range []string{"missing", "unbound_store", "other_holder", "other_installation", "other_fence", "held_fence_location", "other_link", "unknown_evaluator", "unknown_revision", "wrong_epoch",
		"opaque_on_disk", "host_released", "host_cut_before_line", "typed"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			for _, event := range f.events[:5] {
				updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
			}
			event := f.events[5]
			line := progressTestLine(event)
			before := updateLogContents(t, f.cell.path(repairLog))
			unbound := f.updateStore
			if row != "typed" && row != "host_released" && row != "host_cut_before_line" {
				f.bindStopped(t)
			}
			ack := f.ack()
			hostCut := false
			switch row {
			case "missing":
				ack = updateFenceAcknowledgment{}
			case "unbound_store":
				f.updateStore = unbound
				ack.source = nil
			case "other_holder":
				updateHoldCheck(t, f.hold.Close())
				f.updateStore = openUpdateStoreFixture(t, f.cell)
				f.bindStopped(t)
				if ack.source == f.cold || !validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
					t.Fatal("source comparison fixture changed another acknowledgment field")
				}
				noProgressPublication(t, "conflicting append")
			case "other_installation":
				ack.InstallationID = "other-installation"
			case "other_fence":
				ack.Fence.Generation++
			case "held_fence_location":
				ack.Fence.Since = ack.Fence.Since.In(time.FixedZone("other", 0))
			case "other_link":
				t.Run("validator", func(t *testing.T) {
					if !validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
						t.Fatal("acknowledgment fixture lacked the valid prior link")
					}
					ack.Previous.ID = "other-event"
					if validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
						t.Fatal("acknowledgment validator admitted a changed prior link")
					}
				})
			case "unknown_evaluator":
				ack.Evaluator = update.EvaluatorIdentity{}
			case "unknown_revision":
				ack.JournalRevision = 0
			case "wrong_epoch":
				t.Run("validator", func(t *testing.T) {
					if !validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
						t.Fatal("acknowledgment fixture lacked the valid stop epoch")
					}
					ack.JournalRevision++
					if validateUpdateAcknowledgment(event, ack, f.preparation.StopEpoch) {
						t.Fatal("acknowledgment validator admitted a changed stop epoch")
					}
				})
			case "opaque_on_disk":
				proof := progressTestProof(event)
				proof.Body = []byte{0, 0xff, 1}
				f.seedProof(t, event, line, true, proof)
				repairSeed(t, f.cell, before+line)
				if _, err := f.observe(t); !errors.Is(err, errUpdateProgress) {
					t.Fatal("opaque proof and six journal lines conferred acknowledgment")
				}
				return
			case "typed", "host_released", "host_cut_before_line":
				updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
				const name = ".service-host.lock"
				updateHoldCheck(t, os.WriteFile(f.cell.path(name), nil, 0o600))
				host, err := lockfile.AcquireExisting(t.Context(), f.cell.cfg.Root, name)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
				source := updateColdSource{cell: f.cell, hold: f.hold, installationID: f.scope.InstallationID,
					hostSession: updateColdTestHost(func(ctx context.Context, root string) error { return host.RevalidateAt(ctx, root, name) })}
				f.updateStore, err = f.underUpdateColdSource(source)
				updateHoldCheck(t, err)
				ack, err = f.acknowledgeUpdateMaintenance(t.Context(), f.preparation, f.preparation.StopEpoch, event.subject)
				updateHoldCheck(t, err)
				if row == "host_released" {
					updateHoldCheck(t, host.Close())
				}
				if row == "host_cut_before_line" {
					save := syncFile
					t.Cleanup(func() { syncFile = save })
					syncFile = func(file *os.File) error {
						if filepath.Dir(file.Name()) == f.dir {
							hostCut = true
							updateHoldCheck(t, host.Close())
						}
						return save(file)
					}
				}
			}
			err := f.appendUpdateProgress(t.Context(), event, line, "", nil, ack)
			if row != "typed" {
				want := error(errUpdateProgress)
				if row == "host_released" {
					want = errUpdateStoreScope
				}
				if row == "host_cut_before_line" {
					want = errUpdateStoreRecord
				}
				if !errors.Is(err, want) || updateLogContents(t, f.cell.path(repairLog)) != before {
					t.Fatal("unbound acknowledgment changed the prefix")
				}
				_, err := os.Lstat(f.path("proof", 6))
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unbound acknowledgment wrote evidence")
				}
				if row == "host_cut_before_line" {
					pending, err := filepath.Glob(filepath.Join(f.dir, ".pending-*"))
					updateHoldCheck(t, err)
					if !hostCut || len(pending) != 1 {
						t.Fatal("test did not lose the host lock during protected publication")
					}
				}
				return
			}
			updateHoldCheck(t, err)
			var proof updateProgressProof
			_, err = readUpdateProgressRecord(t.Context(), f.path("proof", 6), &proof)
			updateHoldCheck(t, err)
			body, err := json.Marshal(ack)
			updateHoldCheck(t, err)
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			kind, _ := progressTestBody(6)
			if proof.Kind != kind || !bytes.Equal(proof.Body, body) || !seen.acked {
				t.Fatal("completed event lost the exact held acknowledgment")
			}
		})
	}
}

func TestUpdateProgressLaterEventRequiresStoppedStore(t *testing.T) {
	f := newUpdateProgressFixture(t)
	unbound := f.updateStore
	for _, event := range f.events[:6] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	event := f.events[6]
	before := updateLogContents(t, f.cell.path(repairLog))
	kind, body := progressTestBody(event.link.revision)
	if err := unbound.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body,
		updateFenceAcknowledgment{}); !errors.Is(err, errUpdateProgress) {
		t.Fatal("later event accepted a store without the stopped source")
	}
	if _, err := os.Lstat(f.path("proof", 7)); !errors.Is(err, os.ErrNotExist) ||
		updateLogContents(t, f.cell.path(repairLog)) != before {
		t.Fatal("later event changed the durable prefix or published proof without the host lock")
	}
}

func TestUpdateDerivedCompletePairs(t *testing.T) {
	f := newUpdateProgressFixture(t)
	subject := f.events[0].subject
	updateHoldCheck(t, f.append(t, f.events[0], progressTestLine(f.events[0])))
	updateHoldCheck(t, f.writeUpdateDerived(t.Context(), subject))
	if got, missing, err := f.cell.readDerivedUpdateRecord(subject.key.operation); err != nil || !missing || got != nil {
		t.Fatal("incomplete first pair advanced the cache")
	}
	for i := 1; i < 7; i++ {
		updateHoldCheck(t, f.append(t, f.events[i], progressTestLine(f.events[i])))
		updateHoldCheck(t, f.writeUpdateDerived(t.Context(), subject))
		got, missing, err := f.cell.readDerivedUpdateRecord(subject.key.operation)
		want := f.intent
		want.State = f.events[i-(i+1)%2].state
		if i >= 5 {
			want.AckedGeneration = subject.key.generation
		}
		if err != nil || missing || *got != want {
			t.Fatalf("released reader did not see the last complete pair after event %d", i+1)
		}
	}
}

func TestUpdateDerivedObservation(t *testing.T) {
	for _, row := range []string{"initial", "missing", "behind", "ahead", "same_stage_started", "foreign", "invented_ack"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			if row != "initial" {
				prefix := f.open
				for _, event := range f.events[:5] {
					line := progressTestLine(event)
					f.seed(t, event, line, true)
					prefix += line
				}
				repairSeed(t, f.cell, prefix)
			}
			subject := f.events[0].subject
			written := f.intent
			ok := true
			switch row {
			case "ahead":
				written.State, ok = updateCommitted, false
			case "same_stage_started":
				written.State, ok = updateAcknowledged, false
			case "foreign":
				written.MaintenanceGeneration++
				ok = false
			case "invented_ack":
				written.AckedGeneration, ok = written.MaintenanceGeneration, false
			}
			path := f.cell.updateRecordPath(subject.key.operation)
			raw, err := json.Marshal(written)
			updateHoldCheck(t, err)
			if row != "missing" {
				updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			}
			if _, err := f.observe(t); (err == nil) != ok {
				t.Fatal("derived cache gave the wrong admission decision")
			}
			if err := f.writeUpdateDerived(t.Context(), subject); (err == nil) != ok {
				t.Fatal("derived cache gave the wrong write decision")
			}
			if !ok && updateLogContents(t, path) != string(raw) {
				t.Fatal("refusal rewrote a derived cache it could not admit")
			}
		})
	}
}

func TestUpdateDerivedPublicationCuts(t *testing.T) {
	for _, first := range []string{"before_replace", "empty_pending", "partial_write", "complete_write", "after_file_sync", "after_replace", "after_directory_sync"} {
		t.Run(first, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			for _, event := range f.events[:4] {
				updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
			}
			subject := f.events[0].subject
			path := f.cell.updateRecordPath(subject.key.operation)
			save := syncFile
			t.Cleanup(func() { syncFile = save })
			image := f.intent
			image.State = updateMaintenanceRequested
			raw, err := json.Marshal(image)
			updateHoldCheck(t, err)
			pending := f.cell.path("journal", ".pending-91")
			visible := first == "after_replace" || first == "after_directory_sync"
			switch first {
			case "empty_pending":
				updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
			case "partial_write":
				updateHoldCheck(t, os.WriteFile(pending, raw[:len(raw)/2], 0o600))
			case "complete_write", "after_file_sync":
				updateHoldCheck(t, os.WriteFile(pending, raw, 0o600))
			case "after_replace", "after_directory_sync":
				updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			}
			for cut := range 2 {
				syncFile = func(file *os.File) error {
					if (filepath.Base(file.Name()) == "operations.jsonl") == (visible || cut == 1) {
						return errors.New("derived publication interrupted")
					}
					return save(file)
				}
				if err := f.writeUpdateDerived(t.Context(), subject); err == nil {
					t.Fatal("derived writer accepted an inconclusive publication")
				}
				syncFile = save
				if err := f.writeUpdateDerived(t.Context(), subject); err == nil {
					t.Fatal("derived author settled its own cut")
				}
				updateHoldCheck(t, f.hold.Close())
				f.updateStore = openUpdateStoreFixture(t, f.cell)
			}
			updateHoldCheck(t, f.writeUpdateDerived(t.Context(), subject))
			record, missing, err := f.cell.readDerivedUpdateRecord(subject.key.operation)
			if err != nil || missing || record.State != updateMaintenanceRequested || record.AckedGeneration != 0 {
				t.Fatal("independent recovery lost the completed pair")
			}
		})
	}
}

func progressTestBefore(t *testing.T, number int) updateProgressFixture {
	t.Helper()
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:number-1] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	if number == 2 {
		updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
	}
	if number == 6 {
		f.bindStopped(t)
	}
	return f
}

func assertProgressTestAppendRefused(t *testing.T, f updateProgressFixture, event updateTxnEvent, kind string, body []byte, ack updateFenceAcknowledgment) {
	t.Helper()
	before := updateLogContents(t, f.cell.path(repairLog))
	original := syncFile
	defer func() { syncFile = original }()
	syncFile = func(*os.File) error {
		t.Error("refused append reached a publication sync")
		return errUpdateProgress
	}
	if err := f.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, ack); err != errUpdateProgress {
		t.Fatal("malformed proof did not receive a progress refusal")
	}
	for _, record := range []string{"proof", "event"} {
		if _, err := os.Lstat(f.path(record, int(event.link.revision))); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("refused append published progress evidence")
		}
	}
	if updateLogContents(t, f.cell.path(repairLog)) != before {
		t.Fatal("refused append changed the progress log")
	}
}

func TestUpdateProgressProofForms(t *testing.T) {
	for number := 1; number <= updateTxnEventLimit; number++ {
		t.Run(strconv.Itoa(number), func(t *testing.T) {
			f := progressTestBefore(t, number)
			event := f.events[number-1]
			line := progressTestLine(event)
			prefix := updateLogContents(t, f.cell.path(repairLog))
			control := progressTestProof(event)
			if number == 6 {
				control.Body = updateEvidenceTestJSON(t, f.ack())
			}
			reject := func(t *testing.T, proof updateProgressProof) {
				t.Helper()
				if proof.Kind == control.Kind && bytes.Equal(proof.Body, control.Body) &&
					(proof.Body == nil) == (control.Body == nil) {
					t.Fatal("malformed fixture matches its control")
				}
				if number != 6 {
					t.Run("append", func(t *testing.T) {
						assertProgressTestAppendRefused(t, f, event, proof.Kind, proof.Body, updateFenceAcknowledgment{})
					})
				}
				t.Run("orphan", func(t *testing.T) {
					f.seedProof(t, event, line, false, proof)
					if got, err := f.observe(t); err != errUpdateProgress || got != (updateProgressObservation{}) {
						t.Fatal("observer accepted malformed orphan evidence")
					}
				})
				t.Run("complete", func(t *testing.T) {
					f.seedProof(t, event, line, true, proof)
					repairSeed(t, f.cell, prefix+line)
					if got, err := f.observe(t); err != errUpdateProgress || got != (updateProgressObservation{}) {
						t.Fatal("observer accepted a lined proof with a malformed body or kind")
					}
					repairSeed(t, f.cell, prefix)
					updateHoldCheck(t, os.Remove(f.path("event", number)))
				})
				updateHoldCheck(t, os.Remove(f.path("proof", number)))
			}
			neighbor := number + 1
			if number == updateTxnEventLimit {
				neighbor = number - 1
			}
			neighborKind, _ := progressTestBody(uint64(neighbor))
			for _, row := range []struct{ name, kind string }{
				{"neighbor_kind", neighborKind},
				{"unknown_kind", "unknown-evidence"},
			} {
				t.Run(row.name, func(t *testing.T) {
					proof := control
					proof.Kind = row.kind
					reject(t, proof)
				})
			}
			for name, body := range map[string][]byte{"wrong_form": []byte("false"), "empty_slice": {}} {
				t.Run(name, func(t *testing.T) {
					proof := control
					proof.Body = body
					reject(t, proof)
				})
			}
			if control.Body != nil {
				t.Run("nil_body", func(t *testing.T) {
					proof := control
					proof.Body = nil
					reject(t, proof)
				})
				for name, body := range progressTestObjectRejections(number, string(control.Body)) {
					t.Run(name, func(t *testing.T) {
						proof := control
						proof.Body = []byte(body)
						reject(t, proof)
					})
				}
			}
		})
	}
}

func progressTestObjectRejections(number int, body string) map[string]string {
	firstEnd := strings.IndexByte(body, ',')
	first, rest := body[1:firstEnd], body[firstEnd+1:len(body)-1]
	rows := map[string]string{
		"missing_member":   "{" + rest + "}",
		"extra_member":     body[:len(body)-1] + `,"unexpected":0}`,
		"duplicate_member": body[:len(body)-1] + "," + first + "}",
		"reordered":        "{" + rest + "," + first + "}",
		"whitespace":       "{ " + body[1:],
		"trailing_value":   body + "false",
	}
	if number == 6 {
		rows["added_version"] = body[:len(body)-1] + `,"version":1}`
		rows["member_spelling"] = strings.Replace(body, `"InstallationID"`, `"installationID"`, 1)
		return rows
	}
	rows["version"] = strings.Replace(body, `"version":1`, `"version":2`, 1)
	rows["member_spelling"] = strings.Replace(body, `"version"`, `"Version"`, 1)
	replace := func(name, before, after string) {
		rows[name] = strings.Replace(body, before, after, 1)
	}
	digest := func(field, digit string) {
		member := `"` + field + `":"`
		replace(field+"_short", member+strings.Repeat(digit, 64), member+strings.Repeat(digit, 63))
		replace(field+"_uppercase", member+strings.Repeat(digit, 64), member+strings.ToUpper(digit)+strings.Repeat(digit, 63))
	}
	switch number {
	case 10:
		digest("witness", "a")
	case 12:
		replace("postmaster_invalid", "attempt_aaaaaaaaaaaaaaaa", "attempt_aaaaaaaaaaaaaaa1")
		replace("migrator_invalid", "attempt_bbbbbbbbbbbbbbbb", "attempt_bbbbbbbbbbbbbbb1")
		replace("measured_null", `"measured":"AP8B"`, `"measured":null`)
		replace("measured_empty", `"measured":"AP8B"`, `"measured":""`)
	case 14:
		replace("server_invalid", "attempt_cccccccccccccccc", "attempt_ccccccccccccccc1")
		replace("worker_invalid", "attempt_dddddddddddddddd", "attempt_ddddddddddddddd1")
		replace("equal_attempts", "attempt_dddddddddddddddd", "attempt_cccccccccccccccc")
	case 16:
		digest("sql_target", "d")
		replace("live_zero", `"AP8B"`, `""`)
		replace("live_oversized", `"AP8B"`, strconv.Quote(base64.StdEncoding.EncodeToString(make([]byte, 16*1024+1))))
	case 17:
		replace("zero_journal_revision", `"journal_revision":23`, `"journal_revision":0`)
		digest("binding", "e")
		digest("receipt", "f")
	case 18:
		digest("ticket", "b")
	}
	return rows
}

func TestUpdateProgressOpaqueEvidenceRoundTrip(t *testing.T) {
	for _, row := range []struct {
		name   string
		number int
		value  []byte
	}{
		{"one_measured_byte", 12, []byte{0xfd}},
		{"one_live_byte", 16, []byte{0xff}},
		{"maximum_live_bytes", 16, bytes.Repeat([]byte{0xde, 0xad}, 8192)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := progressTestBefore(t, row.number)
			event := f.events[row.number-1]
			kind, original := progressTestBody(event.link.revision)
			want := bytes.Replace(original, []byte(`"AP8B"`), strconv.AppendQuote(nil, base64.StdEncoding.EncodeToString(row.value)), 1)
			body := bytes.Clone(want)
			updateHoldCheck(t, f.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, updateFenceAcknowledgment{}))
			body[0] = 'x'
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			assertProgressTestEvidence(t, seen, row.number, want)
			value := (*seen.evidence)[row.number-1]
			if row.number == 12 {
				value.Migration.Measured[0] ^= 0xff
			} else {
				value.Health.Live[0] ^= 0xff
			}
			seenAgain, err := f.observe(t)
			updateHoldCheck(t, err)
			assertProgressTestEvidence(t, seenAgain, row.number, want)
		})
	}
}

func TestUpdateProgressEncodedSize(t *testing.T) {
	const number = 12
	f := progressTestBefore(t, number)
	event := f.events[number-1]
	kind, original := progressTestBody(event.link.revision)
	value := base64.StdEncoding.EncodeToString(make([]byte, updateStoreMaxBytes*9/16))
	body := bytes.Replace(original, []byte("AP8B"), []byte(value), 1)
	proof := progressTestProof(event)
	proof.Body = body
	if len(body) > updateStoreMaxBytes || len(updateEvidenceTestJSON(t, proof)) <= updateStoreMaxBytes {
		t.Fatal("fixture must exceed the encoded envelope limit only")
	}
	assertProgressTestAppendRefused(t, f, event, kind, body, updateFenceAcknowledgment{})
}

func TestUpdateProgressClaimsRequireCompleteLine(t *testing.T) {
	for _, number := range []int{12, 14, 16} {
		t.Run(strconv.Itoa(number), func(t *testing.T) {
			f := progressTestBefore(t, number)
			event := f.events[number-1]
			line := progressTestLine(event)
			prefix := updateLogContents(t, f.cell.path(repairLog))
			for _, cut := range []string{"proof", "event", "within_line", "before_lf", "after_lf"} {
				t.Run(cut, func(t *testing.T) {
					f.seed(t, event, line, cut != "proof")
					switch cut {
					case "within_line":
						repairSeed(t, f.cell, prefix+line[:len(line)/2])
					case "before_lf":
						repairSeed(t, f.cell, prefix+line[:len(line)-1])
					case "after_lf":
						repairSeed(t, f.cell, prefix+line)
					}
					seen, err := f.observe(t)
					updateHoldCheck(t, err)
					if cut == "after_lf" {
						if seen.progress.head != event.link {
							t.Fatal("complete line did not advance the head")
						}
					} else if seen.progress.head != event.previous {
						t.Fatal("incomplete line advanced the head")
					}
					for revision := 1; revision <= updateTxnEventLimit; revision++ {
						_, body := progressTestBody(uint64(revision))
						if revision == 6 {
							body = updateEvidenceTestJSON(t, f.ack())
						}
						if revision > number || revision == number && cut != "after_lf" {
							body = nil
						}
						assertProgressTestEvidence(t, seen, revision, body)
					}
				})
			}
		})
	}
}
