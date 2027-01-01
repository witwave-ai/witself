//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func TestUpdateMoveTicketProgressAdmission(t *testing.T) {
	for _, row := range []struct {
		name  string
		count int
		edit  func(*testing.T, *updateTicketFixture)
	}{
		{"orphan_17", 16, func(t *testing.T, f *updateTicketFixture) {
			p := f.progressFixture(t)
			event := p.events[16]
			p.seed(t, event, progressTestLine(event), false)
			seen, err := p.observe(t)
			updateHoldCheck(t, err)
			if seen.replay.number != 17 || seen.progress.head.revision != 16 {
				t.Fatal("fixture did not expose an orphan proof for 17")
			}
		}},
		{"proposed_17", 16, func(t *testing.T, f *updateTicketFixture) {
			p := f.progressFixture(t)
			event := p.events[16]
			p.seed(t, event, progressTestLine(event), true)
			seen, err := p.observe(t)
			updateHoldCheck(t, err)
			if seen.proposed.link != event.link || seen.progress.head.revision != 16 {
				t.Fatal("fixture did not expose a proposal for 17")
			}
		}},
		{"torn_proposal_18", 17, func(t *testing.T, f *updateTicketFixture) {
			p := f.progressFixture(t)
			event := p.events[17]
			line := progressTestLine(event)
			p.seed(t, event, line, true)
			path := p.cell.path(repairLog)
			repairSeed(t, p.cell, updateLogContents(t, path)+line[:len(line)/2])
			log := updateLogObserve(t, p.cell)
			seen, err := p.observe(t)
			updateHoldCheck(t, err)
			if !log.tornTail || log.tail == "" || seen.proposed.link != event.link || seen.progress.head.revision != 17 {
				t.Fatal("fixture did not expose an authenticated torn proposal after 17")
			}
		}},
		{"foreign_subject", 17, func(t *testing.T, f *updateTicketFixture) {
			p := f.progressFixture(t)
			path := p.path("event", 17)
			var foreign updateProgressRecord
			_, err := readUpdateProgressRecord(t.Context(), path, &foreign)
			updateHoldCheck(t, err)
			foreign.PID++
			updateHoldCheck(t, os.WriteFile(path, updateEvidenceTestJSON(t, foreign), 0o600))
		}},
		{"failed_settlement", 17, func(t *testing.T, f *updateTicketFixture) {
			path := f.store.cell.path(repairLog)
			failed := false
			interceptUpdateTicketJournalSync(t, path, func(_ *os.File) error {
				failed = true
				return errors.New("interrupted ticket progress sync")
			})
			t.Cleanup(func() {
				if !failed {
					t.Error("ticket preparation did not attempt to settle progress")
				}
			})
		}},
		{"complete_18", 18, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			if row.count == 18 {
				// First issue must refuse before publication, even with a valid landing body.
				f.progressWithDigest(t, 18, 18, update.Digest([]byte("other move ticket")))
			} else {
				f.progress(t, row.count)
			}
			if row.edit != nil {
				row.edit(t, f)
			}
			f.refuseProof(t, errUpdateTicketUnreadable)
		})
	}
}

func interceptUpdateTicketJournalSync(t *testing.T, path string, intercept func(*os.File) error) {
	t.Helper()
	sync := syncFile
	syncFile = func(f *os.File) error {
		if f.Name() == path {
			return intercept(f)
		}
		return sync(f)
	}
	t.Cleanup(func() { syncFile = sync })
}

func TestUpdateMoveTicketSettledScan(t *testing.T) {
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	p := f.progressFixture(t)
	subject := p.events[0].subject
	observed, err := p.observe(t)
	updateHoldCheck(t, err)
	settled, _, err := p.cell.settleUpdateProgress(t.Context(), p.hold, updateLogObserve(t, p.cell), subject, &p.updateStore)
	updateHoldCheck(t, err)
	if observed.progress.entries != settled.progress.entries || observed.progress.head != settled.progress.head ||
		observed.progress.head.revision != 17 || observed.progress.tail != updateTxnTailObserved || settled.progress.tail != updateTxnCleanTail {
		t.Fatal("fixture did not preserve all 17 entries and change only the tail through settlement")
	}
	if !checkUpdateTicketProgress(subject, f.preparation, settled) {
		t.Fatal("the settled progress prefix was refused")
	}
	if checkUpdateTicketProgress(subject, f.preparation, observed) {
		t.Fatal("plain observation passed ticket progress admission")
	}
}

func TestUpdateMoveTicketClosedProgress(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalCommitted, updateTxnEventLimit)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	f.step(t, updateTerminalClosed)
	record, _ := f.terminal(t)
	f.assertEnd(t, record)
	_, _, err := f.readUpdateTicketProgress(t.Context(), f.preparation)
	if err != errUpdateTicketUnreadable {
		t.Fatalf("ticket progress reader admitted the closed operation: %v", err)
	}
}

func TestUpdateMoveTicketExistingProgress(t *testing.T) {
	t.Run("complete_16", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 16)
		p := f.progressFixture(t)
		journal := updateLogContents(t, p.cell.path(repairLog))
		f.progress(t, 17)
		prior := f.ready(t)
		updateHoldCheck(t, os.Remove(p.path("event", 17)))
		updateHoldCheck(t, os.Remove(p.path("proof", 17)))
		repairSeed(t, p.cell, journal)
		f.freshForTicket(t)
		seen, err := p.observe(t)
		updateHoldCheck(t, err)
		if seen.progress.head.revision != 16 || !updateTicketWitnessMatches(seen, prior.Witness) {
			t.Fatal("fixture did not retain matching progress through 16")
		}
		assertUpdateExistingTicketRefusal(t, f, errUpdateTicketUnreadable, f.prepare)
	})
	t.Run("proposed_18", func(t *testing.T) {
		f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
		f.progress(t, 17)
		prior := f.ready(t)
		p := f.progressFixture(t)
		event := p.events[17]
		line := progressTestLine(event)
		proof := progressTestProof(event)
		_, proof.Body = updateTicketProgressBody(18, update.Digest([]byte("another ticket")))
		p.seedProof(t, event, line, true, proof)
		seen, err := p.observe(t)
		updateHoldCheck(t, err)
		if seen.progress.head.revision != 17 || seen.proposed.link != event.link || seen.evidence[17].Landing != nil {
			t.Fatal("fixture did not expose a proposal for 18 after complete 17")
		}
		f.freshForTicket(t)
		before := updateHoldTree(t, f.store.cell)
		if ticket, err := f.prepare(t); err != nil || ticket != prior {
			t.Fatalf("an uncompleted proposal for 18 displaced the existing ticket: %v", err)
		}
		updateHoldUnchanged(t, f.store.cell, before)
	})
	for _, field := range []string{"final_attempt", "final_digest"} {
		t.Run("complete_18/"+field, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			prior := f.ready(t)
			updateHoldCheck(t, f.land(t, prior, updateLandHooks{}))
			f.progress(t, 18)
			f.freshForTicket(t)
			if ticket, err := f.prepare(t); err != nil || ticket != prior {
				t.Fatalf("complete 18 did not admit the exact original ticket: %v", err)
			}
			writeUpdateAlteredFinalTicket(t, f, prior, field)
			assertUpdateExistingTicketRefusal(t, f, errUpdateTicketUnreadable, f.prepare)
		})
	}
}

func TestUpdateMoveTicketExistingWitness(t *testing.T) {
	for _, cut := range []string{"unmoved", "source-sync", "second-root-sync"} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			prior := f.ready(t)
			if cut != "unmoved" {
				hit := false
				err := f.land(t, prior, updateLandHooks{apply: func(site string, work func() error) error {
					if site == cut {
						hit = true
						return errors.New("interrupted move parent sync")
					}
					return work()
				}})
				if !hit || err != errUpdateLandSync {
					t.Fatalf("fixture did not cut after the intended move: %v", err)
				}
			}
			f.freshForTicket(t)
			altered := prior
			altered.Witness = update.Digest([]byte("a different witness"))
			writeUpdateExistingTicket(t, f, altered)
			assertUpdateExistingTicketRefusal(t, f, errUpdateTicketUnreadable, f.prepare)
		})
	}
}

func TestUpdateMoveTicketExistingScope(t *testing.T) {
	for _, field := range []string{"final_attempt", "final_digest"} {
		t.Run(field, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			prior := f.ready(t)
			check := f.store.updateLandingScope(prior, true)
			updateHoldCheck(t, check(t.Context()))
			writeUpdateAlteredFinalTicket(t, f, prior, field)
			assertUpdateExistingTicketRefusal(t, f, errUpdateLandScope, func(t *testing.T) (update.MoveTicket, error) {
				return update.MoveTicket{}, check(t.Context())
			})
		})
	}
}

func writeUpdateAlteredFinalTicket(t *testing.T, f *updateTicketFixture, ticket update.MoveTicket, field string) {
	t.Helper()
	if field == "final_attempt" {
		ticket.Final.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	} else {
		ticket.Final.Digest = update.Digest([]byte("a different final"))
	}
	writeUpdateExistingTicket(t, f, ticket)
}

func writeUpdateExistingTicket(t *testing.T, f *updateTicketFixture, ticket update.MoveTicket) {
	t.Helper()
	raw, err := ticket.Canonical()
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.ticketPath(), raw, 0o600))
}

func assertUpdateExistingTicketRefusal(t *testing.T, f *updateTicketFixture, want error, check func(*testing.T) (update.MoveTicket, error)) {
	t.Helper()
	before := updateHoldTree(t, f.store.cell)
	info, err := os.Lstat(f.ticketPath())
	updateHoldCheck(t, err)
	ticket, err := check(t)
	if err != want || ticket != (update.MoveTicket{}) {
		t.Fatalf("existing ticket check returned %v, want %v with zero ticket", err, want)
	}
	after, err := os.Lstat(f.ticketPath())
	updateHoldCheck(t, err)
	if !os.SameFile(info, after) {
		t.Fatal("refusal replaced the existing ticket")
	}
	updateHoldUnchanged(t, f.store.cell, before)
}

func TestUpdateMoveTicketPreparationAgreement(t *testing.T) {
	for _, row := range []string{"preparation_set", "settled_preparation"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			p := f.progressFixture(t)
			replacement := f.preparation
			replacement.SourceSystem = "42"
			if replacement.SourceSystem == f.preparation.SourceSystem {
				t.Fatal("replacement preparation must differ")
			}
			raw, err := f.store.updatePreparationBytes(replacement)
			updateHoldCheck(t, err)
			replaced := false
			replace := func() {
				t.Helper()
				replaced = true
				updateHoldCheck(t, os.WriteFile(filepath.Join(p.dir, updatePreparationName), raw, 0o600))
				admitted, _, err := f.store.readUpdatePreparationSet(t.Context(), p.dir)
				updateHoldCheck(t, err)
				if !reflect.DeepEqual(admitted, replacement) || admitted.updateTxnOwner() != f.preparation.updateTxnOwner() {
					t.Fatal("replacement did not preserve the admitted progress subject")
				}
			}
			if row == "preparation_set" {
				original, err := f.store.updatePreparationBytes(f.preparation)
				updateHoldCheck(t, err)
				interceptUpdateTicketJournalSync(t, p.cell.path(repairLog), func(file *os.File) error {
					// A later settled read sees the pinned preparation again.
					updateHoldCheck(t, os.WriteFile(filepath.Join(p.dir, updatePreparationName), original, 0o600))
					return file.Sync()
				})
			} else {
				interceptUpdateTicketJournalSync(t, p.cell.path(repairLog), func(file *os.File) error {
					replace()
					return file.Sync()
				})
			}
			before := updateTicketDatabases(t, f)
			var ticket update.MoveTicket
			if row == "preparation_set" {
				err = f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
					if !reflect.DeepEqual(prep, f.preparation) {
						t.Fatal("the pinned operation did not admit the original preparation")
					}
					replace()
					ticket, err = f.store.prepareUpdateMoveTicketAt(t.Context(), parent, prep, f.gone, updateTicketVersions, f.allowRoom)
					return err
				})
			} else {
				ticket, err = f.prepare(t)
			}
			if !replaced {
				t.Fatal("ticket fixture did not replace the preparation at the selected read")
			}
			assertUpdateTicketDataRefusal(t, f, before, ticket, err, errUpdateTicketUnreadable)
		})
	}
}

func updateTicketDatabases(t *testing.T, f *updateTicketFixture) [2]map[string]retainedEntry {
	t.Helper()
	var databases [2]map[string]retainedEntry
	for i, root := range [...]string{f.source(), f.candidate()} {
		cfg := f.store.cell.cfg
		cfg.Root = root
		databases[i] = checkpointTreeState(t, &Cell{cfg: cfg})
	}
	return databases
}

func assertUpdateTicketDataRefusal(t *testing.T, f *updateTicketFixture, before [2]map[string]retainedEntry, ticket update.MoveTicket, err, want error) {
	t.Helper()
	if err != want || ticket != (update.MoveTicket{}) {
		t.Fatalf("ticket refusal returned %v, want %v with zero ticket", err, want)
	}
	f.missing(t)
	if !reflect.DeepEqual(updateTicketDatabases(t, f), before) {
		t.Fatal("ticket refusal changed the database trees")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), "source", "pg")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ticket refusal moved the old database")
	}
}

func TestUpdateMoveTicketCopyAssociation(t *testing.T) {
	for _, row := range []string{
		"missing_inventory", "short_inventory", "foreign_inventory", "control_inventory",
		"missing_witness", "unreadable_witness", "foreign_witness", "inventory_under_original_witness",
		"inventory_with_matching_witness", "different_event_10",
	} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			if row == "different_event_10" {
				f.progressWithDigest(t, 17, 10, update.Digest([]byte("foreign progress witness")))
			} else {
				f.progress(t, 17)
			}
			witnessPath := filepath.Join(f.copyDir, checkpointWitnessName)
			inventoryPath := filepath.Join(f.copyDir, checkpointInventoryName)
			switch row {
			case "missing_inventory":
				updateHoldCheck(t, os.Remove(inventoryPath))
			case "short_inventory":
				updateHoldCheck(t, os.Truncate(inventoryPath, 13))
			case "foreign_inventory", "foreign_witness":
				foreign := completeUpdateWitnessFixture(t)
				path := inventoryPath
				if row == "foreign_witness" {
					publishUpdateWitnessFixture(t, foreign)
					path = witnessPath
				}
				if foreign.key.operation == f.key.operation {
					t.Fatal("fixture did not prepare a different copy")
				}
				raw, err := os.ReadFile(filepath.Join(foreign.copyDir, filepath.Base(path)))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			case "missing_witness":
				updateHoldCheck(t, os.Remove(witnessPath))
			case "unreadable_witness":
				updateHoldCheck(t, os.Chmod(witnessPath, 0o644))
			case "control_inventory":
				substituteUpdateTicketInventory(t, f, "pg/global/pg_control", false)
			case "inventory_under_original_witness", "inventory_with_matching_witness":
				substituteUpdateTicketInventory(t, f, "manifest.json", row == "inventory_with_matching_witness")
			}
			f.refuseProof(t, errUpdateTicketUnreadable)
		})
	}
}

func substituteUpdateTicketInventory(t *testing.T, f *updateTicketFixture, member string, matchWitness bool) {
	t.Helper()
	dir, err := openUpdateLandDir(nil, f.copyDir)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	copySession := updateCopySession{ctx: t.Context(), key: f.key, prep: f.preparation, dir: dir, witness: f.witness}
	inventory, before, total, err := copySession.readCopyInventory()
	updateHoldCheck(t, err)
	changed := false
	for i, entry := range inventory.Entries {
		if entry.Path == member && entry.Type == "file" {
			inventory.Entries[i].SHA256 = update.Digest([]byte("replacement inventory member"))
			changed = inventory.Entries[i].SHA256 != entry.SHA256
			break
		}
	}
	if !changed {
		t.Fatal("inventory fixture did not substitute the selected digest")
	}
	after := append(updateEvidenceTestJSON(t, inventory), '\n')
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, checkpointInventoryName), after, 0o600))
	_, read, size, err := copySession.readCopyInventory()
	updateHoldCheck(t, err)
	if !bytes.Equal(read, after) || bytes.Equal(read, before) || len(read) != len(before) || size != total {
		t.Fatal("replacement inventory did not preserve canonical shape and length")
	}
	if matchWitness {
		_, raw := copySession.copyWitnessBytes(read, size)
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, checkpointWitnessName), raw, 0o600))
		state, digest, err := copySession.readCopyWitness(read, size)
		updateHoldCheck(t, err)
		if state != updateTxnPresent || digest != update.Digest(raw) {
			t.Fatal("ordinary witness comparison refused the matching substitute")
		}
	}
}

func TestUpdateMoveTicketOldControlComparisons(t *testing.T) {
	for _, row := range []struct {
		name string
		late bool
		want error
		edit func(*testing.T, string)
	}{
		{"early_difference", false, errUpdateLandOldControlDiffers, changeUpdateTicketControl},
		{"early_unreadable", false, errUpdateLandOldControlUnreadable, makeUpdateTicketControlUnreadable},
		{"late_difference", true, errUpdateLandOldControlDiffers, changeUpdateTicketControl},
		{"late_unreadable", true, errUpdateLandOldControlUnreadable, makeUpdateTicketControlUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			path := filepath.Join(f.source(), "global", "pg_control")
			if row.late {
				var changed [2]map[string]retainedEntry
				afterUpdateTicketFinalOpen(t, f, func() {
					row.edit(t, path)
					changed = updateTicketDatabases(t, f)
				})
				ticket, err := f.prepare(t)
				if changed[0] == nil {
					t.Fatal("fixture did not change the control after the early proof")
				}
				assertUpdateTicketDataRefusal(t, f, changed, ticket, err, row.want)
				return
			}
			_, seen, err := f.store.readUpdateTicketProgress(t.Context(), f.preparation)
			updateHoldCheck(t, err)
			source, err := openUpdateLandDir(nil, f.source())
			updateHoldCheck(t, err)
			copyDir, err := openUpdateLandDir(nil, f.copyDir)
			updateHoldCheck(t, err)
			candidate, err := openUpdateLandDir(copyDir, "pg")
			updateHoldCheck(t, err)
			defer closeUpdateLandDirs([]*os.File{source, copyDir, candidate})
			row.edit(t, path)
			before := updateTicketDatabases(t, f)
			var partial update.MoveTicket
			system, err := f.store.proveUpdateTicketData(t.Context(), f.preparation, f.key, seen, f.gone.lastPG.Intent, source, candidate, copyDir, &partial)
			if system != "" {
				t.Fatal("the direct copy proof returned a system through a failed control check")
			}
			assertUpdateTicketDataRefusal(t, f, before, update.MoveTicket{}, err, row.want)
		})
	}
}

func afterUpdateTicketFinalOpen(t *testing.T, f *updateTicketFixture, edit func()) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
	_, err = unix.InotifyAddWatch(fd, f.finalPath(), unix.IN_OPEN|unix.IN_ONESHOT)
	updateHoldCheck(t, err)
	host := f.store.cold.hostSession
	changed := false
	f.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, path string) error {
		if !changed {
			var event [256]byte
			n, err := unix.Read(fd, event[:])
			if !errors.Is(err, unix.EAGAIN) {
				updateHoldCheck(t, err)
				if n < unix.SizeofInotifyEvent {
					t.Fatal("incomplete final-open observation")
				}
				changed = true
				edit()
			}
		}
		return host.RevalidateHostSession(ctx, path)
	})
}

func changeUpdateTicketControl(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	raw[0] ^= 1
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
}

func makeUpdateTicketControlUnreadable(t *testing.T, path string) {
	t.Helper()
	// The private reader refuses this mode and the snapshot can still read the bytes.
	updateHoldCheck(t, os.Chmod(path, 0o644))
}
