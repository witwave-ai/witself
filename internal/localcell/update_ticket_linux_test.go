//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type updateTicketFixture struct {
	updateCopyTestFixture
	preparation                  updatePreparation
	plan                         updatePlan
	target                       update.SQLEvidence
	witnessDigest, targetDigest  string
	programDigest, controlDigest string
	gone                         *updateAllGone
	roomCalls                    int
}

const updateTicketFixtureProgram = "private/postgres"

func newUpdateTicketFixture(t *testing.T, cell *Cell, working uint64, version int) *updateTicketFixture {
	t.Helper()
	f := newUnsettledUpdateTicketFixture(t, cell, working, version)
	updateHoldCheck(t, os.RemoveAll(filepath.Join(f.copyDir, "run")))
	return f
}

func newUnsettledUpdateTicketFixture(t *testing.T, cell *Cell, working uint64, version int) *updateTicketFixture {
	t.Helper()
	copyFixture := newUpdateCopyTestFixture(t, cell, working, func(prep *updatePreparationInput) {
		prep.plan.SchemaTo.Core++
		prep.plan.Migration = updatePlanMigration{Digest: strings.Repeat("c", 64)}
		prep.plan.TargetPostgreSQL = "16." + strconv.Itoa(version%10000)
		prep.Initial.Lineage, prep.Initial.Data = update.FirstReference(prep.Initial.Scope.InstallationID, prep.plan.SourceGeneration, prep.plan.SourceReceipt)
	})
	updateHoldCheck(t, copyFixture.store.copyUpdateCold(t.Context(), copyFixture.key, copyFixture.witness))
	witness := publishUpdateWitnessFixture(t, copyFixture)
	prep, plan, err := copyFixture.store.readUpdatePreparationSet(t.Context(), filepath.Dir(copyFixture.copyDir))
	updateHoldCheck(t, err)
	f := &updateTicketFixture{updateCopyTestFixture: copyFixture, preparation: prep, plan: plan, witnessDigest: update.Digest(witness)}
	f.bind(t)
	if cell == nil {
		path := filepath.Join(f.candidate(), "base", "100")
		updateHoldCheck(t, os.WriteFile(path, []byte("candidate has worked"), 0o600))
		start := update.SQLStart{
			Attempt: "attempt_aaaaaaaaaaaaaaaa", Birth: updateExitOldBoot + ":12", PID: 51, Started: 1700000001000000,
		}
		f.seedSQL(t, start, 52, version)
		f.depart(t)
	}
	return f
}

func (f *updateTicketFixture) seedSQL(t *testing.T, start update.SQLStart, backend, version int) {
	t.Helper()
	f.target = update.SQLEvidence{
		Version: 1, Operation: f.key.operation, Generation: uint64(f.key.generation), Candidate: f.preparation.Data,
		Start: start, From: f.plan.SchemaFrom, Previous: f.preparation.BindingPlan, Migration: f.plan.Migration.Digest,
		Reading: update.SQLReading{
			Version: version, System: f.witness.initial.pg.control.system, Marker: updateSQLMarker(f.permitScope()),
			Directory: f.candidate(), Backend: backend, Account: f.plan.Account, Schemas: f.plan.SchemaTo, ProofOID: 1234,
			Principals: [8]int{127, 0, 1, 1, 1, 1, 1, 1}, Settings: [5]int{100, 8, 10, 0, 64},
		},
	}
	f.permit(t, start, 1)
	updateHoldCheck(t, f.store.publishUpdateSQL(t.Context(), f.key, f.target, func() bool { return true }))
	raw, err := os.ReadFile(f.targetPath())
	updateHoldCheck(t, err)
	f.targetDigest = update.Digest(raw)
	final := updateSQLStoreFinal(t, f.target)
	updateHoldCheck(t, f.store.publishUpdateSQL(t.Context(), f.key, final, func() bool { return true }))
}

func (f *updateTicketFixture) bind(t *testing.T) {
	t.Helper()
	var err error
	f.store, err = f.store.underUpdateColdSource(f.witness.initial.source)
	updateHoldCheck(t, err)
	if f.controlDigest != "" {
		f.store, err = f.store.underUpdateTarget(f.controlDigest)
		updateHoldCheck(t, err)
		return
	}
	cell := f.store.cell
	program, err := os.ReadFile(filepath.Join(cell.cfg.Binaries.PostgresDir, "postgres"))
	updateHoldCheck(t, err)
	control, err := os.ReadFile(filepath.Join(cell.cfg.Binaries.PostgresDir, "pg_controldata"))
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Mkdir(cell.path("private"), 0o700))
	updateHoldCheck(t, os.WriteFile(cell.path(updateTicketFixtureProgram), program, 0o700))
	f.programDigest = update.Digest(program)
	writeUpdateTargetControl(t, &f.store, updateTicketFixtureProgram, control)
	f.controlDigest = f.store.targetControlDigest
}

func (f *updateTicketFixture) fresh(t *testing.T) {
	t.Helper()
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
	f.depart(t)
}

func (f *updateTicketFixture) freshForTicket(t *testing.T) {
	t.Helper()
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
	f.gone = nil
}

func (f *updateTicketFixture) permit(t *testing.T, start update.SQLStart, number int) {
	t.Helper()
	permitUpdateExitChild(t, f.store, f.permitIntent(t, start, number), updateExitChild{pid: start.PID, birth: start.Birth})
}

func (f *updateTicketFixture) permitIntent(t *testing.T, start update.SQLStart, number int) updatePermitIntent {
	t.Helper()
	boot := linuxRecordBoot(start.Birth)
	return updatePermitIntent{
		Scope: f.permitScope(), Role: updatePGPermitRole(number > 1), Number: number, Program: updateTicketFixtureProgram,
		ProgramDigest: f.programDigest, Endpoint: "private/socket", Boot: boot,
		Namespace: updateTicketTestNamespace(t), Attempt: start.Attempt, ParentPID: 46, ParentIdentity: boot + ":10",
	}
}

func (f *updateTicketFixture) permitScope() updatePermitScope {
	return updatePermitScope{f.key.installation, f.key.operation, f.key.generation, f.preparation.Data}
}

func (f *updateTicketFixture) depart(t *testing.T) {
	t.Helper()
	fake := newCensusFake()
	fake.namespace = updateTicketTestNamespace(t)
	survey := &processSurvey{proc: fake, root: filepath.Dir(f.copyDir), uid: censusFakeUser, self: censusFakeSelf}
	result := f.store.proveUpdateExitWith(t.Context(), f.permitScope(), updateExitCommit,
		[]updateExitExpectation{{f.target.Start.Attempt, updatePGPermitRole(false), updatePermitPermitted}},
		nil, survey, nil, 0, true)
	if result.allGone == nil || !result.restrictedGone {
		t.Fatalf("fixture could not establish departure: state %d", result.state)
	}
	f.gone = result.allGone
}

func updateTicketTestNamespace(t *testing.T) string {
	t.Helper()
	namespace, err := os.Readlink("/proc/self/ns/pid")
	updateHoldCheck(t, err)
	return namespace
}

func (f *updateTicketFixture) progressFixture(t *testing.T) *updateProgressFixture {
	t.Helper()
	p := &updateProgressFixture{
		updateStore: f.store, dir: filepath.Dir(f.copyDir), preparation: f.preparation,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries,
	}
	p.events[0].previous.id = f.plan.IntentID
	for i := range p.events {
		p.events[i].subject = updateTxnSubject{f.plan.IntentID, f.key, f.preparation.updateTxnOwner()}
		p.events[i].proof = ""
	}
	return p
}

func (f *updateTicketFixture) progress(t *testing.T, count int) {
	t.Helper()
	f.progressWithDigest(t, count, 0, "")
}

func (f *updateTicketFixture) progressWithDigest(t *testing.T, count, override int, digest string) {
	t.Helper()
	p := f.progressFixture(t)
	start := len(updateLogObserve(t, p.cell).lines)
	if start == 0 {
		updateHoldCheck(t, os.Remove(p.cell.path("journal", "maintenance.json")))
	}
	for i := start; i < count; i++ {
		event := p.events[i]
		line := progressTestLine(event)
		var proofDigest string
		switch i + 1 {
		case override:
			proofDigest = digest
		case 10:
			proofDigest = f.witnessDigest
		case 16:
			proofDigest = f.targetDigest
		case 18:
			raw, err := os.ReadFile(f.ticketPath())
			updateHoldCheck(t, err)
			proofDigest = update.Digest(raw)
		default:
			updateHoldCheck(t, p.append(t, event, line))
			continue
		}
		if !update.ValidDigest(proofDigest) {
			t.Fatalf("fixture evidence for event %d has no valid digest", i+1)
		}
		kind, body := updateTicketProgressBody(event.link.revision, proofDigest)
		updateHoldCheck(t, p.appendUpdateProgress(t.Context(), event, line, kind, body, updateFenceAcknowledgment{}))
	}
}

func updateTicketProgressBody(revision uint64, digest string) (string, []byte) {
	kind, body := progressTestBody(revision)
	placeholder := map[uint64]string{10: "a", 16: "d", 18: "b"}[revision]
	return kind, bytes.Replace(body, []byte(strings.Repeat(placeholder, 64)), []byte(digest), 1)
}

func (f *updateTicketFixture) candidate() string { return filepath.Join(f.copyDir, "pg") }

func (f *updateTicketFixture) source() string { return f.store.cell.path("pg") }

func (f *updateTicketFixture) ticketPath() string {
	return filepath.Join(filepath.Dir(f.copyDir), "move.json")
}

func (f *updateTicketFixture) finalPath() string {
	return filepath.Join(filepath.Dir(f.copyDir), "sql-final-"+f.target.Start.Attempt+".json")
}

func (f *updateTicketFixture) targetPath() string {
	return filepath.Join(filepath.Dir(f.copyDir), updateSQLTargetName)
}

func (f *updateTicketFixture) missing(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(f.ticketPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal published a move ticket")
	}
}

var updateTicketVersions = [3]string{"postgres (PostgreSQL) 16.10", "witself-server v2", "witself-worker v2"}

func afterUpdateTicketTestEffect(t *testing.T, after func(string) error) func() {
	t.Helper()
	prior := updateTicketEffect
	updateTicketEffect = func(site string, effect func() error) error {
		if err := prior(site, effect); err != nil {
			return err
		}
		return after(site)
	}
	restore := func() { updateTicketEffect = prior }
	t.Cleanup(restore)
	return restore
}

func (f *updateTicketFixture) prepare(t *testing.T) (update.MoveTicket, error) {
	t.Helper()
	return f.store.prepareUpdateMoveTicket(t.Context(), f.key, f.gone, updateTicketVersions, f.allowRoom)
}

func (f *updateTicketFixture) allowRoom(context.Context) error {
	f.roomCalls++
	return nil
}

func (f *updateTicketFixture) ready(t *testing.T) update.MoveTicket {
	t.Helper()
	ticket, err := f.prepare(t)
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(f.ticketPath())
	updateHoldCheck(t, err)
	want, err := ticket.Canonical()
	updateHoldCheck(t, err)
	info, err := os.Lstat(f.ticketPath())
	updateHoldCheck(t, err)
	if info.Mode() != 0o600 || !bytes.Equal(want, raw) {
		t.Fatal("ticket was not published as the canonical private record")
	}
	return ticket
}

func TestUpdateMoveTicketCustody(t *testing.T) {
	for _, row := range []string{"postgres", "copy/run", "postgres.log", "after_sync"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			before := updateTicketDatabases(t, f)
			name := row
			if row == "after_sync" {
				name = "postgres.log"
			}
			path := filepath.Join(filepath.Dir(f.copyDir), name)
			restore := func() {}
			switch row {
			case "after_sync":
				restore = afterUpdateTicketTestEffect(t, func(site string) error {
					if site == "operation-sync" {
						return os.WriteFile(path, nil, 0o600)
					}
					return nil
				})
			case "postgres.log":
				updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
			default:
				updateHoldCheck(t, os.Mkdir(path, 0o700))
			}
			ticket, err := f.prepare(t)
			assertUpdateTicketDataRefusal(t, f, before, ticket, err, errUpdateTicketCustody)
			restore()
			updateHoldCheck(t, os.Remove(path))
			f.ready(t)
		})
	}
	t.Run("repeat", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 17)
		want := f.ready(t)
		updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(f.copyDir), "postgres.log"), nil, 0o600))
		if ticket, err := f.prepare(t); err != nil || ticket != want {
			t.Fatalf("a private member blocked the existing ticket: %v", err)
		}
	})
}

func TestUpdateMoveTicketRoom(t *testing.T) {
	t.Run("before_sync", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 17)
		var sites []string
		afterUpdateTicketTestEffect(t, func(site string) error {
			sites = append(sites, site)
			return nil
		})
		room := func(ctx context.Context) error {
			sites = append(sites, "room")
			return f.allowRoom(ctx)
		}
		_, err := f.store.prepareUpdateMoveTicket(t.Context(), f.key, f.gone, updateTicketVersions, room)
		updateHoldCheck(t, err)
		if len(sites) < 2 || sites[0] != "room" || sites[1] != "candidate-sync" || f.roomCalls != 1 {
			t.Fatal("room was not checked once before the first candidate sync")
		}
	})

	for _, row := range []struct {
		name  string
		cause error
		want  error
	}{
		{"shortage", errUpdateTicketRoom, errUpdateTicketRoom},
		{"other_error", errUpdateTicketCandidate, errUpdateTicketUnreadable},
		{"nil", nil, errUpdateTicketUnreadable},
		{"ended_context", nil, errUpdateTicketUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			before := updateTicketDatabases(t, f)
			var sites []string
			restore := afterUpdateTicketTestEffect(t, func(site string) error {
				sites = append(sites, site)
				return nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			room := func(context.Context) error {
				f.roomCalls++
				if row.name == "ended_context" {
					cancel()
				}
				return row.cause
			}
			if row.name == "nil" {
				room = nil
			}
			ticket, err := f.store.prepareUpdateMoveTicket(ctx, f.key, f.gone, updateTicketVersions, room)
			assertUpdateTicketDataRefusal(t, f, before, ticket, err, row.want)
			if len(sites) != 0 {
				t.Fatal("room refusal reached a ticket effect")
			}
			if room != nil && f.roomCalls != 1 {
				t.Fatal("the room function was not called exactly once")
			}
			restore()
			f.ready(t)
		})
	}
}

func TestUpdateMoveTicketProofs(t *testing.T) {
	t.Run("committed_event", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 16)
		f.refuseProof(t, errUpdateTicketUnreadable)
		f.progress(t, 17)
		f.ready(t)
	})
	t.Run("committed_proof", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 17)
		updateHoldCheck(t, os.Remove(filepath.Join(filepath.Dir(f.copyDir), updateProgressName("proof", 17))))
		f.refuseProof(t, errUpdateTicketUnreadable)
	})
	t.Run("wrong_system", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		target := f.target
		target.Reading.System = "9876"
		final := updateSQLStoreFinal(t, target)
		writeUpdateTicketEvidence(t, f.targetPath(), target)
		writeUpdateTicketEvidence(t, f.finalPath(), final)
		f.progressWithDigest(t, 17, 16, final.Previous)
		if got, err := f.store.readUpdateFinalSQL(t.Context(), f.key, f.target.Start.Attempt); err != nil || got != final {
			t.Fatalf("wrong-system fixture did not establish its exact final: %v", err)
		}
		f.refuseProof(t, errUpdateTicketUnreadable)
	})
	for _, row := range []struct {
		name string
		want error
		edit func(*testing.T, *updateTicketFixture)
	}{
		{"missing_departure", errUpdateTicketCandidate, func(_ *testing.T, f *updateTicketFixture) { f.gone = nil }},
		{"abort_departure", errUpdateTicketCandidate, func(_ *testing.T, f *updateTicketFixture) { f.gone.reason = updateExitAbort }},
		{"foreign_departure", errUpdateTicketCandidate, func(_ *testing.T, f *updateTicketFixture) { f.gone.scope.Candidate = "foreign" }},
		{"stale_departure", errUpdateTicketCandidate, func(t *testing.T, f *updateTicketFixture) {
			start := update.SQLStart{
				Attempt: "attempt_bbbbbbbbbbbbbbbb", Birth: updateExitOldBoot + ":18", PID: 58, Started: f.target.Start.Started + 100,
			}
			f.permit(t, start, 2)
		}},
		{"missing_evidence", errUpdateTicketEvidence, func(t *testing.T, f *updateTicketFixture) {
			updateHoldCheck(t, os.Remove(f.finalPath()))
		}},
		{"different_evidence", errUpdateTicketUnreadable, func(t *testing.T, f *updateTicketFixture) {
			final := updateSQLStoreFinal(t, f.target)
			final.Reading.Schemas.Sync++
			writeUpdateTicketEvidence(t, f.finalPath(), final)
		}},
		{"different_predecessor", errUpdateTicketUnreadable, func(t *testing.T, f *updateTicketFixture) {
			final := updateSQLStoreFinal(t, f.target)
			final.Previous = strings.Repeat("d", 64)
			writeUpdateTicketEvidence(t, f.finalPath(), final)
		}},
		{"wrong_marker", errUpdateTicketUnreadable, func(t *testing.T, f *updateTicketFixture) {
			foreign := f.permitScope()
			foreign.Generation++
			target := f.target
			target.Reading.Marker = updateSQLMarker(foreign)
			writeUpdateTicketEvidence(t, f.targetPath(), target)
			writeUpdateTicketEvidence(t, f.finalPath(), updateSQLStoreFinal(t, target))
		}},
		{"different_candidate", errUpdateTicketUnreadable, func(t *testing.T, f *updateTicketFixture) {
			final := updateSQLStoreFinal(t, f.target)
			final.Candidate = "foreign"
			writeUpdateTicketEvidence(t, f.finalPath(), final)
		}},
		{"different_attempt", errUpdateTicketUnreadable, func(t *testing.T, f *updateTicketFixture) {
			final := updateSQLStoreFinal(t, f.target)
			final.Start.Attempt = "attempt_bbbbbbbbbbbbbbbb"
			final.Start.PID += 10
			final.Start.Birth = updateExitOldBoot + ":13"
			writeUpdateTicketEvidence(t, f.finalPath(), final)
		}},
		{"source_lost", errUpdateTicketSource, func(t *testing.T, f *updateTicketFixture) {
			updateHoldCheck(t, os.Rename(f.source(), f.source()+".gone"))
		}},
		{"candidate_config", errUpdateTicketCandidate, func(t *testing.T, f *updateTicketFixture) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "postgresql.conf"), []byte("# b\n"), 0o600))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			row.edit(t, f)
			f.refuseProof(t, row.want)
		})
	}
}

func (f *updateTicketFixture) refuseProof(t *testing.T, want error) {
	t.Helper()
	before := updateHoldTree(t, f.store.cell)
	ticket, err := f.prepare(t)
	if err != want || ticket != (update.MoveTicket{}) {
		t.Fatalf("ticket proof returned %v, want %v", err, want)
	}
	f.missing(t)
	updateHoldUnchanged(t, f.store.cell, before)
}

func TestUpdateMoveTicketSQLPredecessor(t *testing.T) {
	for _, name := range []string{"different_target_with_final", "different_target_without_final", "missing_target_without_final", "unproved_target_without_final"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			if name != "different_target_with_final" {
				updateHoldCheck(t, os.Remove(f.finalPath()))
				if _, err := f.store.readUpdateFinalSQL(t.Context(), f.key, f.target.Start.Attempt); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fixture did not establish absent last final: %v", err)
				}
			}
			switch name {
			case "missing_target_without_final":
				updateHoldCheck(t, os.Remove(f.targetPath()))
			case "unproved_target_without_final":
				target := f.target
				foreign := f.permitScope()
				foreign.Generation++
				target.Reading.Marker = updateSQLMarker(foreign)
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				if _, err := f.store.readUpdateSQL(t.Context(), f.key, update.SQLStart{}, false); err != errUpdateStoreRecord {
					t.Fatalf("fixture did not establish unproved target: %v", err)
				}
			default:
				target := f.target
				target.Reading.ProofOID++
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				if name == "different_target_with_final" {
					final := updateSQLStoreFinal(t, target)
					writeUpdateTicketEvidence(t, f.finalPath(), final)
					if got, err := f.store.readUpdateFinalSQL(t.Context(), f.key, f.target.Start.Attempt); err != nil || got != final {
						t.Fatalf("ordinary reader refused the internally consistent substituted pair: %v", err)
					}
				} else if got, err := f.store.readUpdateSQL(t.Context(), f.key, update.SQLStart{}, false); err != nil || got != target {
					t.Fatalf("ordinary reader refused the substituted target: %v", err)
				}
			}
			f.refuseProof(t, errUpdateTicketUnreadable)
		})
	}
}

func TestUpdateMoveTicketSQLTargetComparison(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	seen, err := f.progressFixture(t).observe(t)
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(f.targetPath())
	updateHoldCheck(t, err)
	digest := update.Digest(raw)
	if !updateTicketSQLTargetMatches(seen, digest) {
		t.Fatal("ticket comparison refused the target digest from complete 16")
	}
	t.Run("different_digest", func(t *testing.T) {
		if updateTicketSQLTargetMatches(seen, update.Digest([]byte("another target"))) {
			t.Fatal("ticket comparison accepted a target digest different from complete 16")
		}
	})
	t.Run("missing_body", func(t *testing.T) {
		withoutBody := seen
		bodies := *seen.evidence
		bodies[15].Health = nil
		withoutBody.evidence = &bodies
		if updateTicketSQLTargetMatches(withoutBody, digest) {
			t.Fatal("ticket comparison accepted a target digest without the health body")
		}
	})
}

func TestUpdateMoveTicketReadsSQLTargetOnce(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	// Close events keep successive opens from coalescing in the queue.
	_, err = unix.InotifyAddWatch(fd, f.targetPath(), unix.IN_OPEN|unix.IN_CLOSE_NOWRITE)
	updateHoldCheck(t, err)
	f.ready(t)
	var opens int
	var events [1024]byte
	for {
		n, err := unix.Read(fd, events[:])
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		updateHoldCheck(t, err)
		for at := 0; at+unix.SizeofInotifyEvent <= n; {
			if binary.NativeEndian.Uint32(events[at+4:])&unix.IN_OPEN != 0 {
				opens++
			}
			at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[at+12:]))
		}
	}
	if opens != 1 {
		t.Fatalf("ticket proof opened the SQL target %d times, want exactly once", opens)
	}
}

func writeUpdateTicketEvidence(t *testing.T, path string, evidence update.SQLEvidence) {
	t.Helper()
	raw, err := evidence.Bytes()
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
}

func TestUpdateMoveTicketLatestAttempt(t *testing.T) {
	for _, row := range []string{"after_postmaster", "equal_ticks", "reversed_ticks", "different_earlier_boots", "earlier_final_also_valid"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			earlier := updateSQLStoreFinal(t, f.target)
			next := 2
			if row != "after_postmaster" {
				earlier.Start = update.SQLStart{
					Attempt: "attempt_yyyyyyyyyyyyyyyy", Birth: updateExitOldBoot + ":17", PID: 57, Started: f.target.Start.Started + 100,
				}
				f.permit(t, earlier.Start, 2)
				updateHoldCheck(t, f.store.publishUpdateSQL(t.Context(), f.key, earlier, func() bool { return true }))
				next = 3
			}
			got, err := f.store.readUpdateSQL(t.Context(), f.key, earlier.Start, true)
			if err != nil || got != earlier {
				t.Fatalf("ordinary reader lost exact earlier final evidence: %v", err)
			}
			late := updateSQLStoreFinal(t, f.target)
			boot, tick := updateExitOldBoot, ":17"
			switch row {
			case "after_postmaster", "different_earlier_boots":
				boot = "linux:1eb5cd35-512c-4b69-8699-29829ab7b8be"
			case "reversed_ticks":
				tick = ":15"
			}
			late.Start = update.SQLStart{
				Attempt: "attempt_aaaaaaaaaaaaaaa2", Birth: boot + tick, PID: 59, Started: f.target.Start.Started + 200,
			}
			f.permit(t, late.Start, next)
			intent := f.permitIntent(t, late.Start, next+1)
			intent.Attempt = "attempt_wwwwwwwwwwwwwwww"
			updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), intent))
			intent.Attempt, intent.Number = "attempt_vvvvvvvvvvvvvvvv", next+2
			updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), intent))
			_, err = f.store.writeUpdatePermit(t.Context(), intent, updatePermitBinding{updateProgressDigest(updatePermitTestJSON(t, intent)), 60, boot + ":22"})
			updateHoldCheck(t, err)
			f.depart(t)
			if row != "earlier_final_also_valid" {
				f.refuseProof(t, errUpdateTicketEvidence)
			}
			updateHoldCheck(t, f.store.publishUpdateSQL(t.Context(), f.key, late, func() bool { return true }))
			if row != "earlier_final_also_valid" {
				updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(f.copyDir), "sql-final-"+earlier.Start.Attempt+".json"), []byte("{}"), 0o600))
			}
			gotTicket, err := f.prepare(t)
			if err != nil {
				t.Fatalf("last permitted final did not produce a ticket: %v", err)
			}
			if gotTicket.Final.Attempt != late.Start.Attempt {
				t.Fatal("ticket did not identify the last permitted PostgreSQL attempt")
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(f.copyDir), "sql-final-"+late.Start.Attempt+".json"))
			updateHoldCheck(t, err)
			if gotTicket.Final.Digest != update.Digest(raw) {
				t.Fatal("ticket did not digest the final from the last permitted PostgreSQL attempt")
			}
		})
	}
}

func TestUpdateMoveTicketLanding(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	source, candidate := []byte("relation"), []byte("the candidate has worked")
	path := filepath.Join("base", "100")
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), path), candidate, 0o600))
	copyDigest := updateLandTreeDigest(t, f.candidate())
	oldDigest := updateLandTreeDigest(t, f.source())
	control, err := os.ReadFile(filepath.Join(f.source(), "global", "pg_control"))
	updateHoldCheck(t, err)
	ticket := f.ready(t)
	want := update.MoveTicket{
		Version: 1, InstallationID: f.key.installation, Root: f.store.scope.Root, OperationID: f.key.operation,
		Generation: f.key.generation, Lineage: f.preparation.Initial.Lineage, OldData: f.preparation.Initial.Data, NewData: f.preparation.Data,
		OldInventory: oldDigest, NewInventory: copyDigest, OldState: update.MoveSourceExact,
		OldControl: update.Digest(control),
		OldMove:    update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
		Target: update.ManifestTuple{
			PostgreSQLVersion: updateTicketVersions[0], ServerVersion: updateTicketVersions[1], WorkerVersion: updateTicketVersions[2],
			LastVerifiedSchemaVersion: f.plan.SchemaTo.Core,
		},
	}
	witness, err := os.ReadFile(filepath.Join(f.copyDir, checkpointWitnessName))
	updateHoldCheck(t, err)
	final, err := os.ReadFile(f.finalPath())
	updateHoldCheck(t, err)
	evidence, err := update.ReadSQLEvidence(final)
	updateHoldCheck(t, err)
	want.Witness = update.Digest(witness)
	want.Final.Attempt = evidence.Start.Attempt
	want.Final.Digest = update.Digest(final)
	if ticket.Witness != want.Witness {
		t.Fatal("ticket did not digest the published copy witness")
	}
	if ticket.Final.Attempt != want.Final.Attempt {
		t.Fatal("ticket did not identify the published final attempt")
	}
	if ticket.Final.Digest != want.Final.Digest {
		t.Fatal("ticket did not digest the published final record")
	}
	if ticket != want {
		t.Fatal("ticket did not bind the measured manifest and both prepared data identities and trees")
	}
	info, err := os.Stat(f.ticketPath())
	updateHoldCheck(t, err)
	assertTicket := func(t *testing.T) {
		t.Helper()
		f.gone = nil
		calls := f.roomCalls
		again, err := f.prepare(t)
		if f.roomCalls != calls {
			t.Fatal("the existing ticket asked for room again")
		}
		if err != nil || again != ticket {
			t.Fatalf("the existing ticket was not returned: %v", err)
		}
		seen, err := os.Stat(f.ticketPath())
		updateHoldCheck(t, err)
		if !os.SameFile(seen, info) {
			t.Fatal("repeated preparation replaced the existing ticket")
		}
	}
	f.freshForTicket(t)
	t.Run("unmoved", assertTicket)
	for _, cut := range []string{"source-sync", "second-root-sync"} {
		hit := false
		err := f.land(t, ticket, updateLandHooks{apply: func(site string, work func() error) error {
			if err := work(); err != nil {
				return err
			}
			if site == cut {
				hit = true
				return errors.New("cut while syncing renamed tree")
			}
			return nil
		}})
		if !hit || !errors.Is(err, errUpdateLandSync) {
			t.Fatalf("landing did not stop at %s: %v", cut, err)
		}
		f.freshForTicket(t)
		t.Run(cut, assertTicket)
	}
	updateHoldCheck(t, f.land(t, ticket, updateLandHooks{}))
	for path, want := range map[string][]byte{
		filepath.Join(f.source(), path):                              candidate,
		filepath.Join(filepath.Dir(f.copyDir), "source", "pg", path): source,
	} {
		got, err := os.ReadFile(path)
		updateHoldCheck(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("landed ticket did not put the two databases in their expected places")
		}
	}
}

func (f *updateTicketFixture) land(t *testing.T, ticket update.MoveTicket, hooks updateLandHooks) error {
	t.Helper()
	_, err := f.store.landUpdateData(t.Context(), ticket, func(dir *os.File) (string, error) {
		return digestUpdateLandTree(t.Context(), dir)
	}, hooks)
	return err
}

func (f *updateTicketFixture) retained() string {
	return filepath.Join(filepath.Dir(f.copyDir), "source", "pg")
}

func (f *updateTicketFixture) landFirst(t *testing.T, ticket update.MoveTicket) {
	t.Helper()
	hit := false
	err := f.land(t, ticket, updateLandHooks{apply: func(site string, work func() error) error {
		if site == "source-sync" {
			hit = true
			return errors.New("cut after the first move")
		}
		return work()
	}})
	if !hit || err != errUpdateLandSync {
		t.Fatalf("fixture did not cut after the first move: %v", err)
	}
}

func (f *updateTicketFixture) checkLandedTrees(t *testing.T, candidate, old string) {
	t.Helper()
	if updateLandTreeDigest(t, f.source()) != candidate || updateLandTreeDigest(t, f.retained()) != old {
		t.Fatal("landing changed the installed candidate or the retained old database")
	}
	updateReapAbsent(t, f.candidate())
}

func checkUpdateTicketFile(t *testing.T, path string, raw []byte, info os.FileInfo) {
	t.Helper()
	got, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	current, err := os.Lstat(path)
	updateHoldCheck(t, err)
	if !bytes.Equal(raw, got) || !os.SameFile(info, current) {
		t.Fatal("ticket bytes or file identity changed")
	}
}

func TestUpdateMoveTicketRechecksUnmovedTrees(t *testing.T) {
	for _, side := range []string{"source", "candidate"} {
		t.Run(side, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "base", "100"), []byte("changed"), 0o600))
			prior := f.ready(t)
			path := f.source()
			if side == "candidate" {
				path = f.candidate()
			}
			updateHoldCheck(t, os.WriteFile(filepath.Join(path, "base", "100"), []byte("damaged"), 0o600))
			ticket, err := f.prepare(t)
			if side == "source" {
				if err != nil || ticket != prior {
					t.Fatal("damaged old data prevented recovery of the immutable ticket")
				}
				return
			}
			if !errors.Is(err, errUpdateTicketCandidate) || ticket != (update.MoveTicket{}) {
				t.Fatalf("readback did not refuse the changed unmoved tree: %v", err)
			}
		})
	}
}

func TestUpdateMoveTicketRechecksMovedCandidate(t *testing.T) {
	for _, moves := range []string{"unmoved", "first", "both"} {
		for _, reader := range []string{"repeat", "land"} {
			t.Run(moves+"/"+reader, func(t *testing.T) {
				f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
				f.progress(t, 17)
				ticket := f.ready(t)
				old, candidate, absent := f.source(), f.candidate(), f.retained()
				switch moves {
				case "first":
					f.landFirst(t, ticket)
					old, absent = f.retained(), f.source()
				case "both":
					updateHoldCheck(t, f.land(t, ticket, updateLandHooks{}))
					old, candidate, absent = f.retained(), f.source(), f.candidate()
				}
				f.freshForTicket(t)
				_ = (updateLandingDamage{member: "base/100"}).apply(t, candidate)
				oldBefore, candidateBefore := updateLandTreeDigest(t, old), updateLandTreeDigest(t, candidate)
				raw, err := os.ReadFile(f.ticketPath())
				updateHoldCheck(t, err)
				info, err := os.Lstat(f.ticketPath())
				updateHoldCheck(t, err)
				if reader == "repeat" {
					if got, err := f.prepare(t); err != errUpdateTicketCandidate || got != (update.MoveTicket{}) {
						t.Fatalf("ticket readback accepted a candidate with one changed relation byte: %v", err)
					}
				} else {
					proof, err := f.store.landUpdateData(t.Context(), ticket, func(dir *os.File) (string, error) {
						return digestUpdateLandTree(t.Context(), dir)
					}, updateLandHooks{before: func(string) {
						t.Fatal("landing attempted an effect with a changed candidate")
					}})
					if err != update.ErrLandingArrangement || proof != nil {
						t.Fatalf("landing accepted a candidate with one changed relation byte: %v", err)
					}
				}
				if updateLandTreeDigest(t, old) != oldBefore || updateLandTreeDigest(t, candidate) != candidateBefore {
					t.Fatal("candidate refusal changed either database tree")
				}
				updateReapAbsent(t, absent)
				checkUpdateTicketFile(t, f.ticketPath(), raw, info)
			})
		}
	}
}

func TestUpdateMoveTicketEvidenceAfterPublication(t *testing.T) {
	for _, row := range []string{
		"no_opens", "missing_inventory", "short_inventory", "foreign_inventory",
		"missing_final", "missing_target", "missing_witness", "all_missing",
	} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			want := f.ready(t)
			old := updateLandTreeDigest(t, f.source())
			inventory := filepath.Join(f.copyDir, checkpointInventoryName)
			witness := filepath.Join(f.copyDir, checkpointWitnessName)
			switch row {
			case "missing_inventory":
				updateHoldCheck(t, os.Remove(inventory))
			case "short_inventory":
				updateHoldCheck(t, os.Truncate(inventory, 13))
			case "foreign_inventory":
				foreign := completeUpdateWitnessFixture(t)
				if foreign.key.operation == f.key.operation {
					t.Fatal("fixture did not prepare a different copy")
				}
				raw, err := os.ReadFile(filepath.Join(foreign.copyDir, checkpointInventoryName))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(inventory, raw, 0o600))
			case "missing_final":
				updateHoldCheck(t, os.Remove(f.finalPath()))
			case "missing_target":
				updateHoldCheck(t, os.Remove(f.targetPath()))
			case "missing_witness":
				updateHoldCheck(t, os.Remove(witness))
			case "all_missing":
				for _, path := range [...]string{inventory, witness, f.targetPath(), f.finalPath()} {
					updateHoldCheck(t, os.Remove(path))
				}
			}
			var checkOpens func()
			if row == "no_opens" {
				checkOpens = watchUpdateTicketEvidenceOpens(t, []string{inventory, witness, f.targetPath(), f.finalPath()})
			}
			f.freshForTicket(t)
			if ticket, err := f.prepare(t); err != nil || ticket != want {
				t.Fatalf("fresh holder could not repeat the ticket: %v", err)
			}
			updateHoldCheck(t, f.land(t, want, updateLandHooks{}))
			f.checkLandedTrees(t, want.NewInventory, old)
			if checkOpens != nil {
				checkOpens()
			}
		})
	}
}

func watchUpdateTicketEvidenceOpens(t *testing.T, paths []string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	names := make(map[uint32]string)
	for _, path := range paths {
		watch, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE)
		updateHoldCheck(t, err)
		names[uint32(watch)] = filepath.Base(path)
	}
	return func() {
		counts := make(map[uint32]int)
		var events [1024]byte
		for {
			n, err := unix.Read(fd, events[:])
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			updateHoldCheck(t, err)
			for at := 0; at+unix.SizeofInotifyEvent <= n; {
				if binary.NativeEndian.Uint32(events[at+4:])&unix.IN_OPEN != 0 {
					counts[binary.NativeEndian.Uint32(events[at:])]++
				}
				at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[at+12:]))
			}
		}
		for watch, name := range names {
			if opens := counts[watch]; opens != 0 {
				t.Errorf("ticket repetition or landing opened %s %d times", name, opens)
			}
		}
	}
}

func TestUpdateMoveTicketRepeatSyncs(t *testing.T) {
	for _, site := range []string{"record-sync", "directory-sync"} {
		t.Run(site, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			want := f.ready(t)
			before := updateTicketDatabases(t, f)
			raw, err := os.ReadFile(f.ticketPath())
			updateHoldCheck(t, err)
			info, err := os.Lstat(f.ticketPath())
			updateHoldCheck(t, err)
			var seen []string
			restore := afterUpdateTicketTestEffect(t, func(effect string) error {
				seen = append(seen, effect)
				if effect == site {
					return errors.New("interrupted readback sync")
				}
				return nil
			})
			ticket, err := f.prepare(t)
			if err != errUpdateTicketUnreadable || ticket != (update.MoveTicket{}) || len(seen) == 0 || seen[len(seen)-1] != site || seen[0] != "record-sync" {
				t.Fatalf("unmoved ticket readback did not sync the file before its directory: %v, %v", seen, err)
			}
			restore()
			if ticket, err := f.prepare(t); err != errUpdateTicketHeld || ticket != (update.MoveTicket{}) {
				t.Fatalf("same hold accepted failed ticket readback: %v", err)
			}
			if !reflect.DeepEqual(before, updateTicketDatabases(t, f)) {
				t.Fatal("failed readback settlement changed either database tree")
			}
			checkUpdateTicketFile(t, f.ticketPath(), raw, info)
			f.freshForTicket(t)
			if f.ready(t) != want {
				t.Fatal("next hold did not recover the immutable ticket")
			}
			checkUpdateTicketFile(t, f.ticketPath(), raw, info)
		})
	}
}

func TestUpdateMoveTicketForeignRecord(t *testing.T) {
	for _, row := range []string{"foreign_bytes", "foreign_operation"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			data := []byte("occupied name")
			if row == "foreign_operation" {
				ticket := f.ready(t)
				ticket.OperationID = "other-operation"
				var err error
				data, err = ticket.Canonical()
				updateHoldCheck(t, err)
			}
			updateHoldCheck(t, os.WriteFile(f.ticketPath(), data, 0o600))
			before := updateTicketDatabases(t, f)
			info, err := os.Lstat(f.ticketPath())
			updateHoldCheck(t, err)
			if ticket, err := f.prepare(t); err != errUpdateTicketUnreadable || ticket != (update.MoveTicket{}) {
				t.Fatalf("occupied ticket name was accepted: %v", err)
			}
			if !reflect.DeepEqual(before, updateTicketDatabases(t, f)) {
				t.Fatal("foreign ticket refusal changed either database tree")
			}
			checkUpdateTicketFile(t, f.ticketPath(), data, info)
		})
	}
}

func TestUpdatePhysicalMoveTicketReadsCompleteEvidence(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 16)
	p := f.progressFixture(t)
	seen16, err := p.observe(t)
	updateHoldCheck(t, err)
	f.progress(t, 17)
	prior := f.ready(t)
	seen17, err := p.observe(t)
	updateHoldCheck(t, err)
	original, err := prior.Canonical()
	updateHoldCheck(t, err)
	altered := prior
	altered.Final.Digest = update.Digest([]byte("another final record"))
	final, err := altered.Canonical()
	updateHoldCheck(t, err)
	altered = prior
	altered.Witness = update.Digest([]byte("another copy witness"))
	witness, err := altered.Canonical()
	updateHoldCheck(t, err)
	if seen16.progress.head.revision != 16 || seen17.progress.head.revision != 17 || !updateTicketWitnessMatches(seen16, prior.Witness) {
		t.Fatal("fixture did not isolate the completed commitment bound")
	}
	read := func(t *testing.T, seen updateProgressObservation, raw []byte, want error) {
		t.Helper()
		before := updateHoldTree(t, f.store.cell)
		afterUpdateTicketTestEffect(t, func(string) error {
			t.Fatal("passive ticket reader attempted an effect")
			return errUpdateTicketUnreadable
		})
		var got updatePhysicalTicket
		err := f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, _ updatePreparation) error {
			var err error
			got, err = f.store.readPhysicalUpdateMoveTicket(t.Context(), parent, seen, seen.progress.head)
			return err
		})
		if want != nil {
			if !errors.Is(err, want) || got != (updatePhysicalTicket{}) {
				t.Fatalf("passive ticket reader returned usable evidence or the wrong error: %v", err)
			}
		} else if parsed, decodeErr := update.ReadMoveTicket(raw); err != nil || decodeErr != nil || got.ticket != parsed || got.digest != update.Digest(raw) {
			t.Fatalf("passive ticket reader did not return the chosen bytes and their digest: %v", err)
		}
		updateHoldUnchanged(t, f.store.cell, before)
	}
	for _, row := range []struct {
		name string
		seen updateProgressObservation
		raw  []byte
		want error
	}{
		{"complete_16", seen16, original, errUpdateTicketUnreadable},
		{"exact", seen17, original, nil},
		{"different_final_before_18", seen17, final, nil},
		{"witness", seen17, witness, errUpdateTicketUnreadable},
		{"damaged", seen17, []byte("damaged"), errUpdateTicketUnreadable},
		{"absent", seen17, nil, os.ErrNotExist},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.raw == nil {
				updateHoldCheck(t, os.Remove(f.ticketPath()))
			} else {
				updateHoldCheck(t, os.WriteFile(f.ticketPath(), row.raw, 0o600))
			}
			read(t, row.seen, row.raw, row.want)
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		updateHoldCheck(t, os.Symlink("missing", f.ticketPath()))
		read(t, seen17, nil, errUpdateCopyInvalid)
		updateHoldCheck(t, os.Remove(f.ticketPath()))
	})
	updateHoldCheck(t, os.WriteFile(f.ticketPath(), original, 0o600))
	updateHoldCheck(t, f.land(t, prior, updateLandHooks{}))
	f.progress(t, 18)
	seen18, err := p.observe(t)
	updateHoldCheck(t, err)
	if seen18.progress.head.revision != 18 || seen18.evidence[17].Landing == nil {
		t.Fatal("fixture did not complete landing evidence")
	}
	t.Run("complete_18", func(t *testing.T) {
		read(t, seen18, original, nil)
	})
	t.Run("changed_after_18", func(t *testing.T) {
		updateHoldCheck(t, os.WriteFile(f.ticketPath(), final, 0o600))
		read(t, seen18, final, errUpdateTicketUnreadable)
	})
}

func TestUpdateMoveTicketKeepsSyncedFile(t *testing.T) {
	for _, row := range []struct {
		name, effect, leaf string
		repeat             bool
	}{
		{"pending_before_rename", "record-sync", ".pending-move.json", false},
		{"published_after_parent_sync", "directory-sync", "move.json", false},
		{"readback_after_file_sync", "record-sync", "move.json", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			if row.repeat {
				f.ready(t)
			}
			hit := false
			afterUpdateTicketTestEffect(t, func(site string) error {
				if site != row.effect {
					return nil
				}
				file := filepath.Join(filepath.Dir(f.ticketPath()), row.leaf)
				raw, err := os.ReadFile(file)
				updateHoldCheck(t, err)
				replacement := file + ".exchanged"
				updateHoldCheck(t, os.WriteFile(replacement, raw, 0o600))
				updateHoldCheck(t, os.Rename(replacement, file))
				hit = true
				return nil
			})
			ticket, err := f.prepare(t)
			if !hit || !errors.Is(err, errUpdateTicketUnreadable) || ticket != (update.MoveTicket{}) {
				t.Fatalf("ticket acknowledged a same-byte replacement of the synced inode: %v", err)
			}
			if row.leaf == ".pending-move.json" {
				f.missing(t)
			}
		})
	}
}

func TestUpdateMoveTicketPublicationCuts(t *testing.T) {
	for _, site := range []string{"candidate-sync", "copy-sync", "operation-sync", "record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
		t.Run(site, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "base", "100"), []byte("worked"), 0o600))
			before := updateTicketDatabases(t, f)
			hit := false
			restore := afterUpdateTicketTestEffect(t, func(effect string) error {
				if effect == site {
					hit = true
					return errors.New("interrupted ticket effect")
				}
				return nil
			})
			ticket, err := f.prepare(t)
			if !hit || err != errUpdateTicketUnreadable || ticket != (update.MoveTicket{}) {
				t.Fatalf("interrupted %s appeared successful: %v", site, err)
			}
			visible := site == "record-rename" || site == "directory-sync"
			var raw []byte
			var info os.FileInfo
			if visible {
				raw, err = os.ReadFile(f.ticketPath())
				updateHoldCheck(t, err)
				info, err = os.Lstat(f.ticketPath())
				updateHoldCheck(t, err)
			}
			restore()
			if ticket, err := f.prepare(t); err != errUpdateTicketHeld || ticket != (update.MoveTicket{}) {
				t.Fatalf("same hold could proceed after %s: %v", site, err)
			}
			if !reflect.DeepEqual(before, updateTicketDatabases(t, f)) {
				t.Fatalf("interrupted %s changed either database tree", site)
			}
			if !visible {
				f.missing(t)
				f.fresh(t)
				f.ready(t)
				return
			}
			checkUpdateTicketFile(t, f.ticketPath(), raw, info)
			f.freshForTicket(t)
			var settled []string
			afterUpdateTicketTestEffect(t, func(site string) error {
				settled = append(settled, site)
				return nil
			})
			f.ready(t)
			if strings.Join(settled, ",") != "record-sync,directory-sync" {
				t.Fatalf("fresh holder did not settle the visible ticket in order: %v", settled)
			}
			checkUpdateTicketFile(t, f.ticketPath(), raw, info)
		})
	}
}

func TestUpdateMoveTicketDigestsOnceAfterSync(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	// The cold candidate proof reads PG configuration and control files. Only
	// the digest reads relation bytes here. Watch close events too, so Linux
	// cannot coalesce two successive reads from separate opens.
	_, err = unix.InotifyAddWatch(fd, filepath.Join(f.candidate(), "base", "100"), unix.IN_ACCESS|unix.IN_CLOSE_NOWRITE)
	updateHoldCheck(t, err)
	remaining := map[string]int{"operation-sync": 0, "record-create": 1, "directory-sync": 0}
	afterUpdateTicketTestEffect(t, func(site string) error {
		want, tracked := remaining[site]
		if !tracked {
			return nil
		}
		delete(remaining, site)
		var count int
		var events [1024]byte
		for {
			n, err := unix.Read(fd, events[:])
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			updateHoldCheck(t, err)
			for at := 0; at+unix.SizeofInotifyEvent <= n; {
				if binary.NativeEndian.Uint32(events[at+4:])&unix.IN_ACCESS != 0 {
					count++
				}
				at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[at+12:]))
			}
		}
		if count != want {
			t.Fatalf("candidate relation was digested %d times at %s, want %d", count, site, want)
		}
		return nil
	})
	f.ready(t)
	if len(remaining) != 0 {
		t.Fatal("ticket did not reach each expected digest observation")
	}
}

func TestUpdateMoveTicketProvesTreesAfterSync(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"candidate", errUpdateTicketCandidate},
		{"source", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			file := filepath.Join(f.candidate(), "postgresql.conf")
			if row.name == "source" {
				file = filepath.Join(f.source(), "base", "100")
			}
			afterUpdateTicketTestEffect(t, func(site string) error {
				if site == "operation-sync" {
					updateHoldCheck(t, os.WriteFile(file, []byte("# changed at sync\n"), 0o600))
				}
				return nil
			})
			ticket, err := f.prepare(t)
			if row.want == nil {
				if err != nil || ticket.OldState != update.MoveSourceDiffers || ticket.OldInventory != "" {
					t.Fatalf("source change at the final sync did not issue a differs ticket: %v", err)
				}
				return
			}
			if err != row.want || ticket != (update.MoveTicket{}) {
				t.Fatalf("change at the final sync returned %v, want %v", err, row.want)
			}
			f.missing(t)
		})
	}
}

func TestUpdateMoveTicketRetainedSource(t *testing.T) {
	changeByte := func(t *testing.T, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		updateHoldCheck(t, err)
		data[0] ^= 1
		updateHoldCheck(t, os.WriteFile(path, data, 0o600))
	}
	for _, row := range []struct {
		name, member string
		edit         func(*testing.T, string)
		want         error
	}{
		{"changed_table", "base/100", changeByte, nil},
		{"missing_table", "base/100", func(t *testing.T, path string) { updateHoldCheck(t, os.Remove(path)) }, nil},
		{"unreadable_table", "base/100", func(t *testing.T, path string) { updateHoldCheck(t, os.Chmod(path, 0)) }, nil},
		{"changed_control", "global/pg_control", changeByte, errUpdateLandOldControlDiffers},
		{"unreadable_control", "global/pg_control", func(t *testing.T, path string) { updateHoldCheck(t, os.Chmod(path, 0)) }, errUpdateLandOldControlUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 16)
			originalOld := updateLandTreeDigest(t, f.source())
			row.edit(t, filepath.Join(f.source(), row.member))
			if ticket, err := f.prepare(t); err == nil || ticket != (update.MoveTicket{}) {
				t.Fatal("before commitment the source damage acquired a ticket")
			}
			f.missing(t)
			f.progress(t, 17)
			candidateBefore := updateLandTreeDigest(t, f.candidate())
			ticket, err := f.prepare(t)
			if row.want != nil {
				if err != row.want || ticket != (update.MoveTicket{}) {
					t.Fatalf("retained control returned %v, want %v", err, row.want)
				}
				f.missing(t)
				return
			}
			if err != nil || ticket.OldState != update.MoveSourceDiffers || ticket.OldInventory != "" || ticket.NewInventory != candidateBefore {
				t.Fatalf("damaged old data prevented an exact candidate ticket with a differs report: %v", err)
			}
			if f.ready(t) != ticket {
				t.Fatal("damaged source ticket readback changed its immutable report")
			}
			old := originalOld
			if row.name != "unreadable_table" {
				old = updateLandTreeDigest(t, f.source())
			}
			info, err := os.Stat(f.source())
			updateHoldCheck(t, err)
			proof, err := f.store.landUpdateData(t.Context(), ticket, func(dir *os.File) (string, error) {
				return digestUpdateLandTree(t.Context(), dir)
			}, updateLandHooks{})
			if err != nil || proof == nil || !proof.oldDiffers {
				t.Fatalf("old relation damage did not land with an old difference report: %v", err)
			}
			if !os.SameFile(info, proof.source) {
				t.Fatal("landing did not retain the original old database directory")
			}
			if row.name == "unreadable_table" {
				path := filepath.Join(f.retained(), row.member)
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				if info.Mode().Perm() != 0 {
					t.Fatal("landing changed the unreadable relation's permissions")
				}
				updateHoldCheck(t, os.Chmod(path, 0o600))
			}
			f.checkLandedTrees(t, candidateBefore, old)
		})
	}
}

func TestUpdateMoveTicketReportsEarlierOldDifference(t *testing.T) {
	for _, row := range []string{"changed_twice", "restored_at_source_sync"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			ticket := f.ready(t)
			if ticket.OldState != update.MoveSourceExact {
				t.Fatal("fixture did not begin with an exact old ticket")
			}
			relation := filepath.Join("base", "100")
			path := filepath.Join(f.source(), relation)
			original, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			info, err := os.Stat(path)
			updateHoldCheck(t, err)
			oldInfo, err := os.Stat(f.source())
			updateHoldCheck(t, err)
			first := []byte("first old relation change")
			updateHoldCheck(t, os.WriteFile(path, first, 0o600))
			updateHoldCheck(t, os.Chmod(path, 0o640))
			final := []byte("second old relation change")
			if row == "restored_at_source_sync" {
				final = original
			}
			var seen []string
			proof, err := f.store.landUpdateData(t.Context(), ticket, func(dir *os.File) (string, error) {
				digest, err := digestUpdateLandTree(t.Context(), dir)
				current, statErr := dir.Stat()
				updateHoldCheck(t, statErr)
				if os.SameFile(oldInfo, current) {
					seen = append(seen, digest)
				}
				return digest, err
			}, updateLandHooks{apply: func(site string, work func() error) error {
				if err := work(); err != nil || site != "source-sync" {
					return err
				}
				retained := filepath.Join(f.retained(), relation)
				updateReapFileUnchanged(t, retained, first)
				updateHoldCheck(t, os.WriteFile(retained, final, 0o600))
				return os.Chmod(retained, info.Mode().Perm())
			}})
			updateHoldCheck(t, err)
			if len(seen) != 3 || seen[0] == ticket.OldInventory {
				t.Fatal("landing did not observe the old difference before the first move")
			}
			if row == "restored_at_source_sync" && (seen[1] != ticket.OldInventory || seen[2] != ticket.OldInventory) {
				t.Fatal("the two later landing observations did not see the exact restored database")
			}
			if proof == nil || !proof.oldDiffers {
				t.Fatal("landing lost the old difference observed before the first move")
			}
			updateReapFileUnchanged(t, filepath.Join(f.retained(), relation), final)
			f.checkLandedTrees(t, ticket.NewInventory, seen[2])
		})
	}
}

func TestUpdateMoveTicketFreshProofAfterCut(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	hit := false
	restore := afterUpdateTicketTestEffect(t, func(site string) error {
		if site == "record-write" {
			hit = true
			return errors.New("interrupted ticket write")
		}
		return nil
	})
	if _, err := f.prepare(t); !hit || err == nil {
		t.Fatal("fixture did not interrupt the record write")
	}
	f.missing(t)
	restore()
	f.fresh(t)
	config := filepath.Join(f.candidate(), "postgresql.conf")
	original, err := os.ReadFile(config)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(config, []byte("# differs\n"), 0o600))
	if _, err := f.prepare(t); !errors.Is(err, errUpdateTicketCandidate) {
		t.Fatalf("a surviving pending ticket skipped the candidate proof: %v", err)
	}
	f.missing(t)
	updateHoldCheck(t, os.WriteFile(config, original, 0o600))
	hit = false
	restore = afterUpdateTicketTestEffect(t, func(site string) error {
		if site == "pending-remove" {
			hit = true
			return errors.New("interrupted pending record removal")
		}
		return nil
	})
	if _, err := f.prepare(t); !hit || err == nil {
		t.Fatal("fixture did not interrupt the pending-record cleanup")
	}
	restore()
	f.fresh(t)
	f.ready(t)
}

func TestUpdateMoveTicketPendingPrefix(t *testing.T) {
	for _, row := range []string{"fresh_proof", "foreign_prefix"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			hit := false
			restore := afterUpdateTicketTestEffect(t, func(site string) error {
				if site == "record-write" {
					hit = true
					return errors.New("cut before publishing pending ticket")
				}
				return nil
			})
			if got, err := f.prepare(t); !hit || err != errUpdateTicketUnreadable || got != (update.MoveTicket{}) {
				t.Fatalf("fixture did not stop with just the pending ticket: %v", err)
			}
			restore()
			f.missing(t)
			pending := filepath.Join(filepath.Dir(f.ticketPath()), ".pending-move.json")
			complete, err := os.ReadFile(pending)
			updateHoldCheck(t, err)
			if _, err := update.ReadMoveTicket(complete); err != nil {
				t.Fatal("pending ticket fixture did not have a complete canonical image")
			}
			prefix := bytes.Clone(complete[:len(complete)/2])
			if row == "foreign_prefix" {
				prefix[0] = '['
			}
			updateHoldCheck(t, os.WriteFile(pending, prefix, 0o600))
			info, err := os.Lstat(pending)
			updateHoldCheck(t, err)
			f.fresh(t)
			removed := false
			afterUpdateTicketTestEffect(t, func(site string) error {
				if site == "pending-remove" {
					removed = true
				}
				return nil
			})
			witness := filepath.Join(f.copyDir, checkpointWitnessName)
			raw, err := os.ReadFile(witness)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(witness, []byte("unproved witness"), 0o600))
			before := updateTicketDatabases(t, f)
			got, err := f.prepare(t)
			if removed {
				t.Fatal("publication removed the pending prefix before fresh witness proof")
			}
			assertUpdateTicketDataRefusal(t, f, before, got, err, errUpdateTicketUnreadable)
			checkUpdateTicketFile(t, pending, prefix, info)
			updateHoldCheck(t, os.WriteFile(witness, raw, 0o600))
			f.ready(t)
			if !removed {
				t.Fatal("publication did not clear the proved pending prefix")
			}
			updateReapAbsent(t, pending)
			updateReapFileUnchanged(t, f.ticketPath(), complete)
		})
	}
}

// After the commit the old folder may change between two holders, and with it
// the ticket's word about it (M639 point 18).
func TestUpdateMoveTicketPendingOfEarlierOldState(t *testing.T) {
	for _, row := range []struct {
		name         string
		left, proved string
	}{
		{"differs_then_exact", update.MoveSourceDiffers, update.MoveSourceExact},
		{"exact_then_differs", update.MoveSourceExact, update.MoveSourceDiffers},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			relation := filepath.Join(f.source(), "base", "100")
			original, err := os.ReadFile(relation)
			updateHoldCheck(t, err)
			set := func(state string) {
				body := original
				if state == update.MoveSourceDiffers {
					body = []byte("used after the commit")
				}
				updateHoldCheck(t, os.WriteFile(relation, body, 0o600))
			}
			set(row.left)
			restore := afterUpdateTicketTestEffect(t, func(site string) error {
				if site == "record-sync" {
					return errors.New("cut before publishing the ticket")
				}
				return nil
			})
			if _, err := f.prepare(t); err == nil {
				t.Fatal("fixture did not stop before publishing the ticket")
			}
			restore()
			f.missing(t)
			pending := filepath.Join(filepath.Dir(f.ticketPath()), ".pending-"+updateMoveTicketName)
			raw, err := os.ReadFile(pending)
			updateHoldCheck(t, err)
			if left, err := update.ReadMoveTicket(raw); err != nil || left.OldState != row.left {
				t.Fatalf("fixture did not leave a complete ticket with the earlier state: %v", err)
			}
			set(row.proved)
			f.fresh(t)
			ticket, err := f.prepare(t)
			if err != nil {
				t.Fatalf("a leftover ticket with another old state stopped the ticket: %v", err)
			}
			if ticket.OldState != row.proved {
				t.Fatalf("the published ticket says %v, want %v", ticket.OldState, row.proved)
			}
			updateReapAbsent(t, pending)
			want, err := ticket.Canonical()
			updateHoldCheck(t, err)
			updateReapFileUnchanged(t, f.ticketPath(), want)
		})
	}
}

func TestUpdateMoveTicketUnsafePending(t *testing.T) {
	for _, form := range unsafeLeftoverForms {
		t.Run(form, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			root := filepath.Dir(f.ticketPath())
			stands := plantUnsafeLeftover(t, filepath.Join(root, ".pending-"+updateMoveTicketName), filepath.Join(root, "beside"), form)
			before := updateTicketDatabases(t, f)
			got, err := f.prepare(t)
			assertUpdateTicketDataRefusal(t, f, before, got, err, errUpdateTicketUnreadable)
			stands()
		})
	}
}

func TestUpdateMoveTicketHoldLostBeforeWrite(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	lost := false
	f.store.installation = updateStoreTestInstallation(func(ctx context.Context, _ string) error {
		if lost {
			return errUpdateStoreScope
		}
		return ctx.Err()
	})
	afterUpdateTicketTestEffect(t, func(site string) error {
		if site == "operation-sync" {
			lost = true
		}
		if strings.HasPrefix(site, "record-") {
			t.Fatal("ticket writer ran after losing the installation hold")
		}
		return nil
	})
	if ticket, err := f.prepare(t); !lost || !errors.Is(err, errUpdateTicketHeld) || ticket != (update.MoveTicket{}) {
		t.Fatalf("ticket publication crossed a lost hold: %v", err)
	}
	f.missing(t)
}

func TestUpdateMoveTicketHoldLostAfterWrite(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	lost := false
	f.store.installation = updateStoreTestInstallation(func(ctx context.Context, _ string) error {
		if lost {
			return errUpdateStoreScope
		}
		return ctx.Err()
	})
	restore := afterUpdateTicketTestEffect(t, func(site string) error {
		if site == "directory-sync" {
			lost = true
		}
		return nil
	})
	if ticket, err := f.prepare(t); !lost || err == nil || ticket != (update.MoveTicket{}) {
		t.Fatalf("ticket acknowledged after the final hold was lost: %v", err)
	}
	restore()
	f.fresh(t)
	f.ready(t)
}

// The owner invokes this row on a native PostgreSQL 16 host.
func TestUpdateMoveTicketNativePostgres(t *testing.T) {
	for _, row := range []string{"exact", "differs", "source_restarted"} {
		t.Run(row, func(t *testing.T) { testUpdateMoveTicketNativePostgres(t, row) })
	}
}

func testUpdateMoveTicketNativePostgres(t *testing.T, row string) {
	t.Helper()
	binaries := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "postgres", "pg_controldata", "initdb", "pg_ctl", "psql")
	c, m := unitCell(t)
	c.cfg.Binaries.PostgresDir = binaries
	c.cfg.Timeout = 15 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	source := c.path("pg")
	if updateColdNativeCommand(ctx, c, "initdb", "--no-locale", "--encoding=UTF8", "--auth=trust", "--username=postgres", "-D", source) != nil {
		t.Fatal("cannot initialize the native move-ticket fixture")
	}
	updateHoldCheck(t, c.configurePostgres(m))
	socket := t.TempDir()
	stopSource := startUpdateCopyNative(ctx, t, c, source, socket, "ticket-source")
	updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "CREATE TABLE move_ticket_proof (v int); INSERT INTO move_ticket_proof VALUES (41);")
	version, err := strconv.Atoi(updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "SHOW server_version_num;"))
	updateHoldCheck(t, err)
	stopSource()
	f := newUnsettledUpdateTicketFixture(t, c, 96<<20, version)
	password, credentials := c.path("run", "postgres.password"), c.path("run", "credentials")
	kept := heldTrees{password: heldTree(t, password), credentials: heldTree(t, credentials)}
	stopCandidate := startUpdateCopyNative(ctx, t, c, f.candidate(), socket, "ticket-candidate")
	got := updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "UPDATE move_ticket_proof SET v = v + 1 RETURNING v;")
	if got != "42" {
		t.Fatal("candidate did not start with the copied data")
	}
	raw, err := os.ReadFile(filepath.Join(f.candidate(), "postmaster.pid"))
	updateHoldCheck(t, err)
	pidLine, _, _ := strings.Cut(string(raw), "\n")
	pid, err := strconv.Atoi(pidLine)
	updateHoldCheck(t, err)
	birth, alive, err := processIdentity(pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("the private PostgreSQL fixture has no live identity")
	}
	startMicros, err := strconv.ParseInt(updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres,
		"SELECT (extract(epoch FROM pg_postmaster_start_time()) * 1000000)::bigint;"), 10, 64)
	updateHoldCheck(t, err)
	backend, err := strconv.Atoi(updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "SELECT pg_backend_pid();"))
	updateHoldCheck(t, err)
	f.seedSQL(t, update.SQLStart{Attempt: "attempt_aaaaaaaaaaaaaaaa", Birth: birth, PID: pid, Started: startMicros}, backend, version)
	stopCandidate()
	f.depart(t)
	f.progress(t, 17)
	addUpdateCustodyArtifacts(t, f)
	updateHoldCheck(t, f.store.settleUpdateCustody(ctx, f.key, updatePGStopResult{state: updatePGStopClean, allGone: f.gone}))
	updateReapAbsent(t, filepath.Join(f.candidate(), "postmaster.opts"))
	versions := updateTicketVersions
	versions[0] = "postgres (PostgreSQL) 16." + strconv.Itoa(version%10000)
	if row == "source_restarted" {
		startUpdateCopyNative(ctx, t, c, source, socket, "ticket-restarted-source")()
		before := updateTicketDatabases(t, f)
		_, seen, err := f.store.readUpdateTicketProgress(ctx, f.preparation)
		updateHoldCheck(t, err)
		old, err := openUpdateLandDir(nil, source)
		updateHoldCheck(t, err)
		copyDir, err := openUpdateLandDir(nil, f.copyDir)
		updateHoldCheck(t, err)
		candidate, err := openUpdateLandDir(copyDir, "pg")
		updateHoldCheck(t, err)
		defer closeUpdateLandDirs([]*os.File{old, copyDir, candidate})
		var partial update.MoveTicket
		if system, err := f.store.proveUpdateTicketData(ctx, f.preparation, f.key, seen, f.gone.lastPG.Intent, old, candidate, copyDir, &partial); system != "" || err != errUpdateLandOldControlDiffers {
			t.Fatalf("started and stopped old PostgreSQL did not fail its first control check: %v", err)
		}
		ticket, err := f.store.prepareUpdateMoveTicket(ctx, f.key, f.gone, versions, f.allowRoom)
		assertUpdateTicketDataRefusal(t, f, before, ticket, err, errUpdateLandOldControlDiffers)
		return
	}
	want := update.MoveSourceExact
	if row == "differs" {
		updateHoldCheck(t, os.WriteFile(filepath.Join(source, "retained_source_marker"), []byte("kept with old PostgreSQL"), 0o600))
		want = update.MoveSourceDiffers
	}
	old := updateLandTreeDigest(t, source)
	ticket, err := f.store.prepareUpdateMoveTicket(ctx, f.key, f.gone, versions, f.allowRoom)
	updateHoldCheck(t, err)
	if ticket.OldState != want || want == update.MoveSourceExact && ticket.OldInventory != old || want == update.MoveSourceDiffers && ticket.OldInventory != "" {
		t.Fatal("native move ticket did not describe the old PostgreSQL state")
	}
	if f.roomCalls != 1 {
		t.Fatal("first issue did not check room once")
	}
	updateHoldCheck(t, f.land(t, ticket, updateLandHooks{}))
	f.checkLandedTrees(t, ticket.NewInventory, old)
	stopLanded := startUpdateCopyNative(ctx, t, c, source, socket, "ticket-landed")
	got = updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "SELECT v::text || '|' || current_setting('data_directory') FROM move_ticket_proof;")
	if got != "42|"+source {
		t.Fatal("selected PostgreSQL did not start at the installed PGDATA with the candidate's write")
	}
	stopLanded()
	heldSame(t, kept)
}
