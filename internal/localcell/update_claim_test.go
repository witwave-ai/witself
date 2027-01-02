//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

func stageClaimTestSeedLog(t *testing.T, s updateStore, data string) {
	t.Helper()
	repairSeed(t, s.cell, data)
	path := s.cell.path(repairLog)
	file, err := os.Open(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, errors.Join(file.Sync(), file.Close(), syncDirectory(filepath.Dir(path))))
}

func stageClaimTestPrepare(t *testing.T, s *updateStore, loc update.StageLocation) update.StageClaim {
	t.Helper()
	p := updateStorePreparationFixture(t, s)
	p.Generation = "stable-2-" + p.Target.ManifestDigest[:16]
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	prior, err := os.ReadFile(s.cell.path(repairLog))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	history := string(prior)
	if history != "" {
		history += journalUpdateTestStep("operation", "done")
	}
	stageClaimTestSeedLog(t, *s, history+journalUpdateTestOpen(p.OperationID))
	return update.StageClaim{
		Installation: s.scope.InstallationID, Operation: p.OperationID,
		Maintenance: uint64(p.Initial.Counter), Generation: p.Generation,
		Document: p.Target.ManifestDigest, Location: loc,
	}
}

func stageClaimTestBind(t *testing.T, s updateStore, deny func() bool) updateStore {
	t.Helper()
	bound, err := s.underUpdateColdSource(updateColdSource{s.cell, s.hold, s.scope.InstallationID,
		updateColdTestHost(func(_ context.Context, root string) error {
			if root != s.scope.Root || deny() {
				return errUpdateColdHold
			}
			return nil
		}),
	})
	updateHoldCheck(t, err)
	return bound
}

func stageClaimTestResume(t *testing.T, s updateStore) updateStore {
	t.Helper()
	return stageClaimTestBind(t, updateReapResume(t, s), func() bool { return false })
}

func stageClaimTestNew(t *testing.T) updateStore {
	t.Helper()
	return stageClaimTestBind(t, newUpdateStoreFixture(t), func() bool { return false })
}

func stageClaimTestClassify(t *testing.T, m update.StageMember, o update.StageObservation, abort bool, wantForm update.StageForm, wantStep update.StageStep) {
	t.Helper()
	form, step := update.ClassifyStageClaim(m, o, abort)
	if form != wantForm || step != wantStep {
		t.Fatalf("classification = (%d, %d), want (%d, %d)", form, step, wantForm, wantStep)
	}
}

func stageClaimTestFile(s updateStore, c update.StageClaim) string {
	leaf := "builder.json"
	if c.Location == update.StageIntroduced {
		leaf = "introduced.json"
	}
	return s.cell.path("journal", "updates", c.Operation, "claims", leaf)
}

func stageClaimTestTicketFile(s updateStore, ticket update.StageTicket, prefix string) string {
	return s.cell.path("journal", "updates", "tickets", prefix+"-"+ticket.ID+".json")
}

func stageClaimTestFixture(t *testing.T, location update.StageLocation) (updateStore, update.StageClaim, update.StageTicket) {
	t.Helper()
	s := stageClaimTestNew(t)
	claim := stageClaimTestPrepare(t, &s, location)
	updateHoldCheck(t, s.writeUpdateStageClaim(t.Context(), claim))
	issuer := stageClaimTestPrepare(t, &s, update.StageBuilder)
	ticket := update.StageTicket{ID: "deletion", Operation: issuer.Operation, Digest: update.Digest([]byte("ticket's whole object")), Claims: []update.StageClaim{claim}}
	return s, claim, ticket
}

func stageClaimTestWhole(t update.StageTicket) update.StageObservation {
	return update.StageObservation{Kind: update.StageWhole, TicketKind: update.StageAbsent, Object: t.Claims[0].Object(), Digest: t.Digest}
}

func stageClaimTestAbsence(object, id string) update.StageObservation {
	return update.StageObservation{Kind: update.StageAbsent, TicketKind: update.StageAbsent, Object: object, StageTicketID: id,
		OriginalSynced: true, TicketSynced: true}
}

func stageClaimTestSettle(t *testing.T, s updateStore, c update.StageClaim) update.StageMember {
	t.Helper()
	m, err := s.settleUpdateStageTicket(t.Context(), c.Object())
	updateHoldCheck(t, err)
	return m
}

func stageClaimTestRead(t *testing.T, s updateStore, c update.StageClaim) update.StageMember {
	t.Helper()
	members, err := s.readUpdateStageClaims(t.Context())
	updateHoldCheck(t, err)
	return members[c.Object()]
}

func stageClaimTestAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("an exact named record should be absent")
	}
}

func stageClaimTestWriteJSON(t *testing.T, path string, record any) {
	t.Helper()
	raw, err := json.Marshal(record)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
}

func TestUpdateStageClaimSeparateOperations(t *testing.T) {
	s, old, ticket := stageClaimTestFixture(t, update.StageBuilder)
	later := old
	later.Operation, later.Maintenance = s.operation, uint64(s.issued)
	before, err := os.ReadFile(stageClaimTestFile(s, old))
	updateHoldCheck(t, err)
	log, err := os.ReadFile(s.cell.path(repairLog))
	updateHoldCheck(t, err)
	// A new preparation may exist before authority leaves the older opener.
	stageClaimTestSeedLog(t, s, journalUpdateTestOpen(old.Operation))
	if err := s.writeUpdateStageClaim(t.Context(), old); err == nil {
		t.Fatal("the later operation reissued the earlier claim")
	}
	stageClaimTestSeedLog(t, s, string(log))
	updateHoldCheck(t, s.writeUpdateStageClaim(t.Context(), later))
	if old.Generation != later.Generation || old.Document != later.Document || old.Object() == later.Object() {
		t.Fatal("the fixture must represent distinct builders for one release")
	}
	members, err := s.readUpdateStageClaims(t.Context())
	updateHoldCheck(t, err)
	if len(members) != 2 || !slices.Equal(members[old.Object()].Claims, []update.StageClaim{old}) ||
		!slices.Equal(members[later.Object()].Claims, []update.StageClaim{later}) {
		t.Fatal("same-release claims were collapsed or transferred to the later operation")
	}
	after, err := os.ReadFile(stageClaimTestFile(s, old))
	updateHoldCheck(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("the later claim changed the earlier durable binding")
	}
	whole := stageClaimTestWhole(ticket)
	updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
	if member := stageClaimTestRead(t, s, later); member.Ticket != nil || !slices.Equal(member.Claims, []update.StageClaim{later}) {
		t.Fatal("a ticket for the earlier builder took the later builder")
	}
}

func TestUpdateStageClaimNeedsCompleteOpener(t *testing.T) {
	for _, row := range []struct {
		name string
		set  func(*testing.T, updateStore, update.StageClaim)
	}{
		{"absent", func(t *testing.T, s updateStore, _ update.StageClaim) {
			updateHoldCheck(t, os.Remove(s.cell.path(repairLog)))
		}},
		{"wrong_operation", func(t *testing.T, s updateStore, _ update.StageClaim) {
			stageClaimTestSeedLog(t, s, journalUpdateTestOpen("different-operation"))
		}},
		{"torn", func(t *testing.T, s updateStore, claim update.StageClaim) {
			line := journalUpdateTestOpen(claim.Operation)
			stageClaimTestSeedLog(t, s, line[:len(line)-1])
		}},
		{"closed", func(t *testing.T, s updateStore, claim update.StageClaim) {
			stageClaimTestSeedLog(t, s, journalUpdateTestOpen(claim.Operation)+journalUpdateTestStep("operation", "done"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := stageClaimTestNew(t)
			claim := stageClaimTestPrepare(t, &s, update.StageBuilder)
			row.set(t, s, claim)
			if err := s.writeUpdateStageClaim(t.Context(), claim); err == nil {
				t.Fatal("a claim was written without its complete active opener")
			}
			stageClaimTestAbsent(t, filepath.Dir(stageClaimTestFile(s, claim)))
		})
	}
}

func TestUpdateStageClaimRequiresUnownedObject(t *testing.T) {
	for _, row := range []string{"earlier_claim", "consumed_ticket"} {
		t.Run(row, func(t *testing.T) {
			s, old, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			if row == "consumed_ticket" {
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, stageClaimTestWhole(ticket), false))
				updateHoldCheck(t, s.advanceUpdateStageTicket(t.Context(), ticket.ID, stageClaimTestAbsence(old.Object(), ticket.ID), false))
				if m := stageClaimTestRead(t, s, old); m.Ticket == nil || len(m.Claims) != 0 {
					t.Fatal("fixture must have only the retiring ticket's custody")
				}
			}
			later := old
			later.Operation, later.Maintenance = s.operation, uint64(s.issued)
			if err := s.writeUpdateStageClaim(t.Context(), later); err == nil {
				t.Fatal("a new claim displaced earlier custody")
			}
			stageClaimTestAbsent(t, stageClaimTestFile(s, later))
		})
	}
}

func TestUpdateStageClaimRecoveryCuts(t *testing.T) {
	for cut, row := range []struct {
		name string
		kind update.StageObject
		form update.StageForm
		step update.StageStep
	}{
		{"claim_published", update.StageWhole, update.StageWR, update.StageIssue},
		{"ticket_published", update.StageWhole, update.StageWT, update.StageMove},
		{"object_partially_deleted", update.StagePartial, update.StageWX, update.StageDelete},
		{"object_absent_before_parent_sync", update.StageAbsent, update.StageWA, update.StageSync},
		{"object_parents_synced", update.StageAbsent, update.StageWS, update.StageConsume},
		{"absence_mark_published", update.StageAbsent, update.StageWS, update.StageConsume},
		{"claim_unlinked_before_parent_sync", update.StageAbsent, update.StageWS, update.StageConsume},
		{"claim_parent_synced", update.StageAbsent, update.StageWS, update.StageConsume},
		{"consumed_mark_published", update.StageAbsent, update.StageWC, update.StageRetire},
		{"ticket_renamed_before_parent_sync", update.StageAbsent, update.StageWC, update.StageRetire},
		{"absence_mark_unlinked_before_parent_sync", update.StageAbsent, update.StageWC, update.StageRetire},
		{"consumed_mark_unlinked_before_parent_sync", update.StageAbsent, update.StageWC, update.StageRetire},
		{"ticket_unlinked_before_parent_sync", update.StageAbsent, update.StageOutside, update.StageKeep},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			whole := stageClaimTestWhole(ticket)
			claimFile := stageClaimTestFile(s, claim)
			ticketFile := stageClaimTestTicketFile(s, ticket, "ticket")
			absentFile := stageClaimTestTicketFile(s, ticket, "absent")
			consumedFile := stageClaimTestTicketFile(s, ticket, "consumed")
			retiringFile := stageClaimTestTicketFile(s, ticket, "retiring")
			// Model surviving final names from cuts between record effects,
			// including names visible before their parent sync completes.
			if cut >= 1 {
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
			}
			if cut >= 5 {
				stageClaimTestWriteJSON(t, absentFile, ticket)
			}
			if cut >= 6 {
				updateHoldCheck(t, os.Remove(claimFile))
			}
			if cut >= 7 {
				updateHoldCheck(t, syncDirectory(filepath.Dir(claimFile)))
			}
			if cut >= 8 {
				stageClaimTestWriteJSON(t, consumedFile, ticket)
			}
			if cut >= 9 {
				updateHoldCheck(t, os.Rename(ticketFile, retiringFile))
			}
			if cut >= 10 {
				updateHoldCheck(t, os.Remove(absentFile))
			}
			if cut >= 11 {
				updateHoldCheck(t, os.Remove(consumedFile))
			}
			if cut >= 12 {
				updateHoldCheck(t, os.Remove(retiringFile))
			}
			if row.step == update.StageIssue {
				// A fresh staging operation gets its own issuer after reopening.
				s = stageClaimTestResume(t, s)
				issuer := stageClaimTestPrepare(t, &s, update.StageBuilder)
				ticket.Operation = issuer.Operation
			} else {
				s = stageClaimTestResume(t, s)
			}
			absence := stageClaimTestAbsence(claim.Object(), ticket.ID)
			obs := absence
			switch row.kind {
			case update.StageWhole:
				obs = stageClaimTestWhole(ticket)
				if cut != 0 {
					obs.StageTicketID = ticket.ID
				}
			case update.StagePartial:
				obs.TicketKind = update.StagePartial
			}
			if row.step == update.StageSync {
				obs.OriginalSynced, obs.TicketSynced = false, false
			}
			if cut == 12 {
				obs.StageTicketID = ""
			}
			m := stageClaimTestSettle(t, s, claim)
			stageClaimTestClassify(t, m, obs, false, row.form, row.step)
			stageClaimTestClassify(t, m, obs, true, row.form, update.StageKeep)
			if row.step == update.StageIssue {
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
			}
			for range 3 {
				updateHoldCheck(t, s.advanceUpdateStageTicket(t.Context(), ticket.ID, absence, false))
				s = stageClaimTestResume(t, s)
			}
			stageClaimTestClassify(t, stageClaimTestRead(t, s, claim), stageClaimTestAbsence(claim.Object(), ""), false, update.StageOutside, update.StageKeep)
			for _, path := range []string{claimFile, ticketFile, absentFile, consumedFile, retiringFile} {
				stageClaimTestAbsent(t, path)
			}
		})
	}
}

func TestUpdateStageClaimTicketPlace(t *testing.T) {
	t.Run("existing_ticket_tree_is_not_a_record", func(t *testing.T) {
		s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
		updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket,
			stageClaimTestWhole(ticket), false))
		place := s.cell.path("journal", "updates", ticket.Operation, "sweep", ticket.ID)
		updateHoldCheck(t, os.MkdirAll(place, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(place, "remnant"), nil, 0o600))
		s = stageClaimTestResume(t, s)
		member := stageClaimTestRead(t, s, claim)
		if member.Invalid || member.Ticket == nil ||
			s.cell.path("journal", "updates", member.Ticket.SweepPlace()) != place {
			t.Fatal("record reread did not preserve the ticket's independent sweep place")
		}
	})
	t.Run("one_place_cannot_own_two_objects", func(t *testing.T) {
		s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
		updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket,
			stageClaimTestWhole(ticket), false))
		other := claim
		other.Location = update.StageBuilder
		collision := ticket
		collision.Claims = []update.StageClaim{other}
		stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, collision, "retiring"), collision)
		members, err := s.readUpdateStageClaims(t.Context())
		updateHoldCheck(t, err)
		if !members[claim.Object()].Invalid || !members[other.Object()].Invalid {
			t.Fatal("two object records were admitted for one ticket place")
		}
	})
}

func TestUpdateStageClaimUnexplainedRecords(t *testing.T) {
	for _, row := range []struct {
		name     string
		ticketed bool
		observe  update.StageObject
		change   func(*testing.T, updateStore, update.StageClaim, update.StageTicket)
	}{
		{"foreign_name", false, update.StageWhole, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			path := filepath.Join(filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket")), "foreign.json")
			stageClaimTestWriteJSON(t, path, ticket)
		}},
		{"foreign_installation", false, update.StageWhole, func(t *testing.T, s updateStore, claim update.StageClaim, _ update.StageTicket) {
			claim.Installation = "other-installation"
			stageClaimTestWriteJSON(t, stageClaimTestFile(s, claim), claim)
		}},
		{"misbound_claim", false, update.StageWhole, func(t *testing.T, s updateStore, claim update.StageClaim, _ update.StageTicket) {
			path := stageClaimTestFile(s, claim)
			claim.Operation = s.operation
			stageClaimTestWriteJSON(t, path, claim)
		}},
		{"second_ticket_for_object", true, update.StageWhole, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			ticket.ID = "another-deletion"
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "ticket"), ticket)
		}},
		{"orphan_mark", false, update.StageAbsent, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			ticket.ID = "missing-ticket"
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "absent"), ticket)
		}},
		{"ticket_claims_never_existed", true, update.StageWhole, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			ticket.Claims[0].Operation = "unknown-claim-operation"
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "ticket"), ticket)
		}},
		{"mark_for_other_ticket", true, update.StageAbsent, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			ticket.Digest = update.Digest([]byte("different object"))
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "absent"), ticket)
		}},
		{"nonprivate_pending", false, update.StageWhole, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			path := filepath.Join(filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket")), ".pending-42")
			updateHoldCheck(t, os.WriteFile(path, nil, 0o644))
			updateHoldCheck(t, os.Chmod(path, 0o644))
		}},
		{"foreign_pending_content", false, update.StageWhole, func(t *testing.T, s updateStore, _ update.StageClaim, ticket update.StageTicket) {
			path := filepath.Join(filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket")), ".pending-42")
			updateHoldCheck(t, os.WriteFile(path, []byte("unrelated bytes"), 0o600))
		}},
		{"claim_symlink", false, update.StageWhole, func(t *testing.T, s updateStore, claim update.StageClaim, _ update.StageTicket) {
			path := stageClaimTestFile(s, claim)
			other := s.cell.path("journal", "elsewhere.json")
			updateHoldCheck(t, os.Rename(path, other))
			updateHoldCheck(t, os.Symlink(other, path))
		}},
		{"oversized_record", false, update.StageWhole, func(t *testing.T, s updateStore, claim update.StageClaim, _ update.StageTicket) {
			updateHoldCheck(t, os.WriteFile(stageClaimTestFile(s, claim), make([]byte, updateStoreMaxBytes+1), 0o600))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			whole := stageClaimTestWhole(ticket)
			if row.ticketed {
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
				ticketed := whole
				ticketed.StageTicketID = ticket.ID
				stageClaimTestClassify(t, stageClaimTestSettle(t, s, claim), ticketed, false, update.StageWT, update.StageMove)
			} else {
				stageClaimTestClassify(t, stageClaimTestRead(t, s, claim), whole, false, update.StageWR, update.StageIssue)
				updateHoldCheck(t, os.MkdirAll(filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket")), 0o700))
			}
			row.change(t, s, claim, ticket)
			members, err := s.readUpdateStageClaims(t.Context())
			updateHoldCheck(t, err)
			for _, m := range members {
				if !m.Invalid {
					continue
				}
				form, step := update.ClassifyStageClaim(m, update.StageObservation{Kind: row.observe, TicketKind: update.StageAbsent, Object: claim.Object(), StageTicketID: ticket.ID, Digest: ticket.Digest}, false)
				if form == update.StageUnexplained && step == update.StageRefuse {
					return
				}
			}
			if len(members) == 0 {
				t.Fatal("the altered record set disappeared from the census")
			}
			t.Fatal("foreign or conflicting record remained explained")
		})
	}
}

func TestUpdateStageClaimBoundedCensus(t *testing.T) {
	s, _, ticket := stageClaimTestFixture(t, update.StageIntroduced)
	dir := filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket"))
	updateHoldCheck(t, os.MkdirAll(dir, 0o700))
	for n := 0; n <= updateStageLimit; n++ {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("foreign-%d", n)), nil, 0o600))
	}
	if members, err := s.readUpdateStageClaims(t.Context()); err == nil || members != nil {
		t.Fatal("over-limit inventory returned a partial permissive census")
	}
}

func TestUpdateStageClaimPendingPublication(t *testing.T) {
	for _, target := range []string{"claim", "ticket"} {
		for _, cut := range []string{"created", "half_written", "written", "file_synced"} {
			t.Run(target+"/"+cut, func(t *testing.T) {
				s, claim, ticket := stageClaimTestFixture(t, update.StageBuilder)
				var path string
				var data []byte
				if target == "claim" {
					path = stageClaimTestFile(s, claim)
					var err error
					data, err = os.ReadFile(path)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.Remove(path))
				} else {
					path = stageClaimTestTicketFile(s, ticket, "ticket")
					var err error
					data, err = json.Marshal(ticket)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
				}
				pending, err := createPrivateTemp(filepath.Dir(path))
				updateHoldCheck(t, err)
				switch cut {
				case "created":
					data = nil
				case "half_written":
					data = data[:len(data)/2]
				}
				_, err = pending.Write(data)
				updateHoldCheck(t, err)
				if cut == "file_synced" {
					updateHoldCheck(t, pending.Sync())
				}
				updateHoldCheck(t, pending.Close())
				s = stageClaimTestResume(t, s)
				members, err := s.readUpdateStageClaims(t.Context())
				updateHoldCheck(t, err)
				obs := update.StageObservation{Kind: update.StageWhole, Object: pending.Name()}
				stageClaimTestClassify(t, members[pending.Name()], obs, false, update.StageWP, update.StageSweep)
				stageClaimTestClassify(t, members[pending.Name()], obs, true, update.StageWP, update.StageKeep)
				stageClaimTestAbsent(t, path)
				if _, err := os.Stat(pending.Name()); err != nil {
					t.Fatal("an interrupted temporary did not survive census")
				}
				syncs := stageClaimTestSyncs(t)
				updateHoldCheck(t, s.sweepUpdateStageTemporary(t.Context(), pending.Name(), obs, false))
				stageClaimTestAbsent(t, path)
				stageClaimTestAbsent(t, pending.Name())
				if syncs[filepath.Dir(path)] != 1 || len(syncs) != 1 {
					t.Fatal("a temporary sweep must sync only its parent once")
				}
			})
		}
	}
}

func TestUpdateStageTemporaryPrefixes(t *testing.T) {
	for _, name := range []string{"claim", "ticket"} {
		t.Run(name, func(t *testing.T) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			var record any = claim
			dir := filepath.Dir(stageClaimTestFile(s, claim))
			if name == "ticket" {
				record = ticket
				dir = filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket"))
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			}
			raw, err := json.Marshal(record)
			updateHoldCheck(t, err)
			path := filepath.Join(dir, ".pending-7")
			o := update.StageObservation{Object: path, Kind: update.StageWhole}
			syncs := stageClaimTestSyncs(t)
			log := s.cell.path(repairLog)
			prior, err := os.Stat(log)
			updateHoldCheck(t, err)
			logBytes, err := os.ReadFile(log)
			updateHoldCheck(t, err)
			for n := 0; n <= len(raw); n++ {
				for _, tail := range [][]byte{nil, {0, 0}} {
					data := append(bytes.Clone(raw[:n]), tail...)
					updateHoldCheck(t, os.WriteFile(path, data, 0o600))
					if err := s.sweepUpdateStageTemporary(t.Context(), path, o, false); err != nil {
						t.Fatalf("prefix length %d, zero tail length %d: %v", n, len(tail), err)
					}
					stageClaimTestAbsent(t, path)
				}
			}
			if syncs[dir] != 2*(len(raw)+1) || len(syncs) != 1 {
				t.Fatal("each sweep must sync only its own parent")
			}
			after, err := os.Stat(log)
			updateHoldCheck(t, err)
			got, err := os.ReadFile(log)
			updateHoldCheck(t, err)
			if !os.SameFile(prior, after) || prior.ModTime() != after.ModTime() || !bytes.Equal(got, logBytes) {
				t.Fatal("a temporary sweep changed the opener")
			}
		})
	}
}

func TestUpdateStageTemporaryRefusals(t *testing.T) {
	for _, name := range []string{
		"abort", "wrong_object", "classification", "missing", "noncanonical_name", "outside_view", "claim", "ticket", "mark",
		"foreign_prefix", "foreign_installation", "foreign_operation", "embedded_zero", "trailing_rubbish", "invalid_member",
		"changed_zero_tail", "exchanged_file",
	} {
		t.Run(name, func(t *testing.T) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			claimPath := stageClaimTestFile(s, claim)
			dir := filepath.Dir(claimPath)
			path := filepath.Join(dir, ".pending-7")
			raw, err := os.ReadFile(claimPath)
			updateHoldCheck(t, err)
			data := append(bytes.Clone(raw), 0, 0)
			switch name {
			case "foreign_prefix":
				data = append([]byte(`{"Foreign":true}`), 0, 0)
			case "foreign_installation":
				foreign := claim
				foreign.Installation = "foreign-installation"
				foreignBytes, err := json.Marshal(foreign)
				updateHoldCheck(t, err)
				data = append(foreignBytes, 0)
			case "foreign_operation":
				foreign := claim
				foreign.Operation = s.operation
				foreignBytes, err := json.Marshal(foreign)
				updateHoldCheck(t, err)
				data = append(foreignBytes, 0)
			case "embedded_zero":
				data[len(raw)/2] = 0
			case "trailing_rubbish":
				data[len(data)-1] = 'x'
			case "outside_view":
				updateHoldCheck(t, os.WriteFile(path, data, 0o600))
				path = s.cell.path("journal", ".pending-7")
			case "noncanonical_name":
				path = filepath.Join(dir, ".pending-007")
			case "invalid_member":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "foreign"), nil, 0o600))
			case "ticket", "mark":
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, stageClaimTestWhole(ticket), false))
				path = stageClaimTestTicketFile(s, ticket, "ticket")
				if name == "mark" {
					path = stageClaimTestTicketFile(s, ticket, "absent")
					stageClaimTestWriteJSON(t, path, ticket)
				}
			case "claim":
				path = claimPath
			}
			switch name {
			case "missing", "claim", "ticket", "mark":
			default:
				updateHoldCheck(t, os.WriteFile(path, data, 0o600))
			}
			o := update.StageObservation{Object: path, Kind: update.StageWhole}
			if name == "wrong_object" {
				o.Object = path + "-elsewhere"
			}
			if name == "classification" {
				o.Kind = update.StageAbsent
			}
			installation := s.installation
			var checks int
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				// The first check opens the view. The second closes it after its census.
				if checks == 2 {
					switch name {
					case "changed_zero_tail":
						updateHoldCheck(t, os.WriteFile(path, data[:len(data)-1], 0o600))
					case "exchanged_file":
						temp := filepath.Join(dir, ".replacement")
						updateHoldCheck(t, os.WriteFile(temp, raw[:len(raw)/2], 0o600))
						updateHoldCheck(t, os.Rename(temp, path))
					}
				}
				return installation.RevalidateInstallation(ctx, root)
			})
			before := updateHoldTree(t, s.cell)
			syncs := stageClaimTestSyncs(t)
			if err := s.sweepUpdateStageTemporary(t.Context(), path, o, name == "abort"); !errors.Is(err, errUpdateStageClaim) {
				t.Fatalf("temporary sweep error = %v, want a refusal", err)
			}
			if len(syncs) != 0 {
				t.Fatal("a refused temporary sweep synced a directory")
			}
			switch name {
			case "changed_zero_tail", "exchanged_file":
				want := data[:len(data)-1]
				if name == "exchanged_file" {
					want = raw[:len(raw)/2]
				}
				got, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				if !bytes.Equal(got, want) {
					t.Fatal("the exchanged record did not survive the comparison")
				}
			default:
				updateHoldUnchanged(t, s.cell, before)
			}
			if name == "abort" && checks != 0 {
				t.Fatal("abort entered the staging census")
			}
			if !s.checkUpdateStore(t.Context()) {
				t.Fatal("refusal before the first effect ended the hold")
			}
		})
	}
}

func TestUpdateStageClaimLostHold(t *testing.T) {
	type effectFixture func(*testing.T) (updateStore, func(updateStore) error)
	whole := func(ticket update.StageTicket) update.StageObservation {
		return stageClaimTestWhole(ticket)
	}
	for _, row := range []struct {
		name    string
		fixture effectFixture
	}{
		{"publish_claim", func(t *testing.T) (updateStore, func(updateStore) error) {
			s := stageClaimTestNew(t)
			claim := stageClaimTestPrepare(t, &s, update.StageBuilder)
			return s, func(s updateStore) error { return s.writeUpdateStageClaim(t.Context(), claim) }
		}},
		{"publish_ticket", func(t *testing.T) (updateStore, func(updateStore) error) {
			s, _, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			return s, func(s updateStore) error {
				return s.writeUpdateStageTicket(t.Context(), ticket, whole(ticket), false)
			}
		}},
		{"consume_without_ticket", func(t *testing.T) (updateStore, func(updateStore) error) {
			s, claim, _ := stageClaimTestFixture(t, update.StageIntroduced)
			return s, func(s updateStore) error {
				return s.consumeUpdateStageClaim(t.Context(), claim, stageClaimTestAbsence(claim.Object(), ""), false)
			}
		}},
		{"consume_under_ticket", func(t *testing.T) (updateStore, func(updateStore) error) {
			s, _, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole(ticket), false))
			return s, func(s updateStore) error {
				return s.advanceUpdateStageTicket(t.Context(), ticket.ID, stageClaimTestAbsence(ticket.Claims[0].Object(), ticket.ID), false)
			}
		}},
		{"retire_ticket", func(t *testing.T) (updateStore, func(updateStore) error) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageBuilder)
			updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole(ticket), false))
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "absent"), ticket)
			updateHoldCheck(t, os.Remove(stageClaimTestFile(s, claim)))
			stageClaimTestWriteJSON(t, stageClaimTestTicketFile(s, ticket, "consumed"), ticket)
			return s, func(s updateStore) error {
				return s.advanceUpdateStageTicket(t.Context(), ticket.ID, stageClaimTestAbsence(ticket.Claims[0].Object(), ticket.ID), false)
			}
		}},
		{"sweep_temporary", func(t *testing.T) (updateStore, func(updateStore) error) {
			s, path, o := stageClaimTestTemporary(t)
			return s, func(s updateStore) error {
				return s.sweepUpdateStageTemporary(t.Context(), path, o, false)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var total int
			t.Run("held", func(t *testing.T) {
				s, act := row.fixture(t)
				s.cold = nil
				updateHoldCheck(t, act(stageClaimTestBind(t, s, func() bool { total++; return false })))
			})
			if total == 0 {
				t.Fatal("the held trace did not check the host exclusion")
			}
			for check := 1; check <= total; check++ {
				t.Run(fmt.Sprintf("gate_%d", check), func(t *testing.T) {
					s, act := row.fixture(t)
					s.cold = nil
					calls := 0
					var before map[string]updateHoldTreeEntry
					s = stageClaimTestBind(t, s, func() bool {
						calls++
						if calls == check {
							before = updateHoldTree(t, s.cell)
						}
						return calls >= check
					})
					err := act(s)
					if before == nil {
						t.Fatal("the held effect did not reach the selected check")
					}
					updateHoldUnchanged(t, s.cell, before)
					if err == nil && check < total {
						t.Fatal("the operation reported success before all remaining held effects")
					}
				})
			}
		})
	}
}

func stageClaimTestTemporary(t *testing.T) (updateStore, string, update.StageObservation) {
	t.Helper()
	s, claim, _ := stageClaimTestFixture(t, update.StageIntroduced)
	path := filepath.Join(filepath.Dir(stageClaimTestFile(s, claim)), ".pending-7")
	updateHoldCheck(t, os.WriteFile(path, []byte{0}, 0o600))
	return s, path, update.StageObservation{Object: path, Kind: update.StageWhole}
}

func TestUpdateStageTemporaryRemovalEffects(t *testing.T) {
	for _, name := range []string{"hold_before_unlink", "hold_before_sync", "hold_after_sync", "sync_failure"} {
		t.Run(name, func(t *testing.T) {
			s, path, o := stageClaimTestTemporary(t)
			installation := s.installation
			var checks, syncs int
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				if name == "hold_before_unlink" && checks == 3 || name == "hold_before_sync" && checks == 4 ||
					name == "hold_after_sync" && checks == 5 {
					return errUpdateStoreScope
				}
				return installation.RevalidateInstallation(ctx, root)
			})
			sync := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = sync })
			syncUpdateJournalDirectory = func(dir string) error {
				syncs++
				if dir != filepath.Dir(path) {
					t.Fatal("sweeping synced an unrelated parent")
				}
				if name == "sync_failure" && syncs == 1 {
					return errors.New("cut during temporary parent sync")
				}
				return sync(dir)
			}
			if err := s.sweepUpdateStageTemporary(t.Context(), path, o, false); !errors.Is(err, errUpdateStageClaim) {
				t.Fatalf("temporary sweep error = %v, want an effect failure", err)
			}
			switch name {
			case "hold_before_unlink":
				if _, err := os.Stat(path); err != nil || syncs != 0 {
					t.Fatal("lost hold before unlink changed the file or synced its parent")
				}
			case "hold_before_sync":
				stageClaimTestAbsent(t, path)
				if syncs != 0 {
					t.Fatal("lost hold after unlink synced its parent")
				}
			case "hold_after_sync", "sync_failure":
				stageClaimTestAbsent(t, path)
				if syncs != 1 {
					t.Fatal("the sweep did not reach the failing sync")
				}
			}
			next := filepath.Join(filepath.Dir(path), ".pending-8")
			updateHoldCheck(t, os.WriteFile(next, nil, 0o600))
			o.Object = next
			priorSyncs := syncs
			if err := s.sweepUpdateStageTemporary(t.Context(), next, o, false); !errors.Is(err, errUpdateStageClaim) {
				t.Fatalf("later writer error = %v, want refusal under failed hold", err)
			}
			if _, err := os.Stat(next); err != nil || syncs != priorSyncs {
				t.Fatal("a later writer removed a file or synced a parent after losing the hold")
			}
		})
	}
}

func TestUpdateStageClaimRefusesOutOfOrderEffects(t *testing.T) {
	s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
	whole := stageClaimTestWhole(ticket)
	absent := stageClaimTestAbsence(claim.Object(), ticket.ID)
	before := updateHoldTree(t, s.cell)
	if err := s.writeUpdateStageTicket(t.Context(), ticket, whole, true); err == nil {
		t.Fatal("abort issued a ticket")
	}
	if err := s.consumeUpdateStageClaim(t.Context(), claim, whole, false); err == nil {
		t.Fatal("a whole object lost its last claim")
	}
	updateHoldUnchanged(t, s.cell, before)
	updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
	before = updateHoldTree(t, s.cell)
	if err := s.consumeUpdateStageClaim(t.Context(), claim, absent, false); err == nil {
		t.Fatal("standalone consumption removed a claim taken by a ticket")
	}
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, whole, false); err == nil {
		t.Fatal("the whole object advanced before its removal")
	}
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, update.StageObservation{Kind: update.StageAbsent}, false); err == nil {
		t.Fatal("the unsynced absence advanced without a parent sync")
	}
	slotPresent := absent
	slotPresent.TicketKind = update.StagePartial
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, slotPresent, false); err == nil {
		t.Fatal("absent original authorized claim removal while the ticket site held a remainder")
	}
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, absent, true); err == nil {
		t.Fatal("abort consumed a ticket's claim")
	}
	updateHoldUnchanged(t, s.cell, before)
}

func TestUpdateStageClaimAbortRefusesBeforeCensus(t *testing.T) {
	for _, name := range []string{"issue", "standalone_consume", "standalone_retry", "ticket_consume", "ticket_retire", "ticket_retry"} {
		t.Run(name, func(t *testing.T) {
			for _, abort := range []bool{true, false} {
				label := "sweep"
				if abort {
					label = "abort"
				}
				t.Run(label, func(t *testing.T) {
					stageClaimTestWriter(t, name, abort)
				})
			}
		})
	}
}

func stageClaimTestWriter(t *testing.T, name string, abort bool) {
	t.Helper()
	s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
	whole := stageClaimTestWhole(ticket)
	absent := stageClaimTestAbsence(claim.Object(), ticket.ID)
	claimPath := stageClaimTestFile(s, claim)
	ticketPath := stageClaimTestTicketFile(s, ticket, "ticket")
	var apply func(updateStore) error
	wantRemoved, wantWritten := "", ""
	wantSync := filepath.Dir(ticketPath)
	switch name {
	case "issue":
		apply = func(store updateStore) error { return store.writeUpdateStageTicket(t.Context(), ticket, whole, abort) }
		wantWritten = ticketPath
	case "standalone_consume", "standalone_retry":
		if name == "standalone_retry" {
			updateHoldCheck(t, os.Remove(claimPath))
		}
		apply = func(store updateStore) error {
			return store.consumeUpdateStageClaim(t.Context(), claim, stageClaimTestAbsence(claim.Object(), ""), abort)
		}
		wantRemoved, wantSync = claimPath, filepath.Dir(claimPath)
	default:
		updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
		if name != "ticket_consume" {
			updateHoldCheck(t, s.advanceUpdateStageTicket(t.Context(), ticket.ID, absent, false))
		}
		if name == "ticket_retry" {
			stageClaimTestCutTicketUnlink(t, s, ticket, absent)
		}
		s = stageClaimTestResume(t, s)
		apply = func(store updateStore) error {
			return store.advanceUpdateStageTicket(t.Context(), ticket.ID, absent, abort)
		}
		if name == "ticket_consume" {
			wantRemoved, wantWritten = claimPath, stageClaimTestTicketFile(s, ticket, "consumed")
		} else {
			wantRemoved = ticketPath
		}
	}

	before := stageClaimTestTree(t, s)
	revalidations := 0
	installation := s.installation
	s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
		revalidations++
		return installation.RevalidateInstallation(ctx, root)
	})
	syncs := stageClaimTestSyncs(t)
	err := apply(s)
	if abort {
		if !errors.Is(err, errUpdateStageClaim) {
			t.Fatalf("abort writer error = %v; want refusal", err)
		}
		if revalidations != 0 || len(syncs) != 0 {
			t.Fatalf("abort writer reached the store or a sync: %d revalidations, %d synced directories", revalidations, len(syncs))
		}
		if !maps.Equal(before, stageClaimTestTree(t, s)) {
			t.Fatal("abort writer changed the staging tree")
		}
		return
	}
	updateHoldCheck(t, err)
	if revalidations == 0 || syncs[wantSync] == 0 {
		t.Fatal("ordinary writer did not read through the held store and sync the expected parent")
	}
	if wantRemoved != "" {
		stageClaimTestAbsent(t, wantRemoved)
	}
	if wantWritten != "" {
		_, err := os.Stat(wantWritten)
		updateHoldCheck(t, err)
	}
}

func stageClaimTestCutTicketUnlink(t *testing.T, s updateStore, ticket update.StageTicket, absent update.StageObservation) {
	t.Helper()
	ticketPath := stageClaimTestTicketFile(s, ticket, "ticket")
	retiringPath := stageClaimTestTicketFile(s, ticket, "retiring")
	sync := syncUpdateJournalDirectory
	defer func() { syncUpdateJournalDirectory = sync }()
	cut := errors.New("interrupted ticket unlink sync")
	interrupted := false
	syncUpdateJournalDirectory = func(dir string) error {
		if dir == filepath.Dir(ticketPath) {
			_, ticketErr := os.Lstat(ticketPath)
			_, retiringErr := os.Lstat(retiringPath)
			if errors.Is(ticketErr, fs.ErrNotExist) && errors.Is(retiringErr, fs.ErrNotExist) {
				interrupted = true
				return cut
			}
		}
		return sync(dir)
	}
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, absent, false); !interrupted || !errors.Is(err, errUpdateStageClaim) {
		t.Fatalf("ticket retirement did not interrupt at the unlink sync: %v", err)
	}
	stageClaimTestAbsent(t, retiringPath)
	stageClaimTestAbsent(t, ticketPath)
}

func stageClaimTestSyncs(t *testing.T) map[string]int {
	t.Helper()
	journal, store := syncUpdateJournalDirectory, syncUpdateStoreDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory, syncUpdateStoreDirectory = journal, store })
	seen := make(map[string]int)
	syncUpdateJournalDirectory = func(dir string) error {
		seen[dir]++
		return journal(dir)
	}
	syncUpdateStoreDirectory = func(dir string) error {
		seen[dir]++
		return store(dir)
	}
	return seen
}

type stageClaimTestEntry struct {
	mode     fs.FileMode
	modified time.Time
	dev, ino uint64
	data     string
}

func stageClaimTestTree(t *testing.T, s updateStore) map[string]stageClaimTestEntry {
	t.Helper()
	updates := s.cell.path("journal", "updates")
	tickets := filepath.Join(updates, "tickets")
	roots := []string{s.cell.path("payload"), s.cell.path("trust"), tickets}
	ops, err := os.ReadDir(updates)
	updateHoldCheck(t, err)
	for _, op := range ops {
		if op.IsDir() && validUpdateOperationID(op.Name()) {
			for _, leaf := range []string{"build", "sweep", "claims"} {
				roots = append(roots, filepath.Join(updates, op.Name(), leaf))
			}
		}
	}
	tree := make(map[string]stageClaimTestEntry)
	for _, root := range roots {
		updateHoldCheck(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if path == root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			stat := info.Sys().(*syscall.Stat_t)
			item := stageClaimTestEntry{mode: info.Mode(), modified: info.ModTime(), dev: stat.Dev, ino: stat.Ino}
			switch {
			case info.Mode()&fs.ModeSymlink != 0:
				item.data, err = os.Readlink(path)
			case info.Mode().IsRegular():
				var raw []byte
				raw, err = os.ReadFile(path)
				item.data = string(raw)
			}
			tree[path] = item
			return err
		}))
	}
	return tree
}

func TestUpdateStageClaimAbortTerminalClosure(t *testing.T) {
	for _, name := range []string{"empty", "opaque_staging", "second_cut"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, updateTerminalAborted, 5)
			f.bindStopped(t)
			if name != "empty" {
				for _, path := range []string{f.cell.path("payload", "foreign"), f.cell.path("trust", ".trust-state-7"),
					filepath.Join(f.dir, "build", "partial"), filepath.Join(f.dir, "sweep", "object"),
					filepath.Join(f.dir, "claims", "introduced.json"), f.cell.path("journal", "updates", "tickets", "ticket-cut.json")} {
					updateHoldCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
					updateHoldCheck(t, os.WriteFile(path, []byte("leftover"), 0o600))
				}
				updateHoldCheck(t, os.Symlink("foreign", f.cell.path("payload", "foreign-link")))
			}
			before := stageClaimTestTree(t, f.updateStore)
			syncs := stageClaimTestSyncs(t)
			f.step(t, updateTerminalFenceReplayed)
			f.step(t, updateTerminalWritten)
			record, _ := f.terminal(t)
			f.successor(t)
			f.step(t, updateTerminalFenceRemoved)
			f.assertFence(t, false)
			if name == "second_cut" {
				// Lose the removal receipt with the holder and settle the absent fence again.
				f.successor(t)
				f.step(t, updateTerminalFenceReplayed)
				f.step(t, updateTerminalFenceRemoved)
			}
			f.step(t, updateTerminalClosed)
			f.step(t, updateTerminalClosed)
			f.assertFence(t, false)
			f.assertEnd(t, record)
			for dir := range syncs {
				if dir != f.dir && dir != f.cell.path("journal") && dir != f.cell.cfg.Root {
					t.Fatal("terminal closure synced staging instead of only the terminal, fence and log parents")
				}
			}
			if !maps.Equal(before, stageClaimTestTree(t, f.updateStore)) {
				t.Fatal("terminal closure changed the staging tree")
			}
		})
	}
}

func TestUpdateStageClaimInterruptedUnlinkSync(t *testing.T) {
	s, claim, ticket := stageClaimTestFixture(t, update.StageBuilder)
	whole := stageClaimTestWhole(ticket)
	absence := stageClaimTestAbsence(claim.Object(), ticket.ID)
	updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
	claimPath := stageClaimTestFile(s, claim)
	claimDir := filepath.Dir(claimPath)
	originalSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = originalSync })
	cut := false
	syncUpdateJournalDirectory = func(dir string) error {
		if dir == claimDir {
			if _, err := os.Lstat(claimPath); errors.Is(err, fs.ErrNotExist) {
				cut = true
				return errors.New("interrupted claim directory sync")
			}
		}
		return originalSync(dir)
	}
	if err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, absence, false); err == nil || !cut {
		t.Fatal("claim removal did not expose its post-unlink parent sync")
	}
	stageClaimTestAbsent(t, stageClaimTestTicketFile(s, ticket, "consumed"))
	s = stageClaimTestResume(t, s)
	seen := 0
	syncUpdateJournalDirectory = func(dir string) error {
		if dir == claimDir {
			seen++
		}
		return originalSync(dir)
	}
	stageClaimTestClassify(t, stageClaimTestSettle(t, s, claim), absence, false, update.StageWS, update.StageConsume)
	updateHoldCheck(t, s.advanceUpdateStageTicket(t.Context(), ticket.ID, absence, false))
	if seen == 0 {
		t.Fatal("the next holder did not settle the already-visible claim unlink")
	}
	stageClaimTestClassify(t, stageClaimTestSettle(t, s, claim), absence, false, update.StageWC, update.StageRetire)
}

func TestUpdateStageClaimRevalidatesAfterLeasedRead(t *testing.T) {
	s, claim, ticket := stageClaimTestFixture(t, update.StageBuilder)
	whole := stageClaimTestWhole(ticket)
	absence := stageClaimTestAbsence(claim.Object(), ticket.ID)
	updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, whole, false))
	claimPath := stageClaimTestFile(s, claim)
	ticketDir := filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket"))
	originalSync := syncFile
	t.Cleanup(func() { syncFile = originalSync })
	var lost <-chan error
	syncFile = func(f *os.File) error {
		if err := originalSync(f); err != nil {
			return err
		}
		if lost == nil && filepath.Dir(f.Name()) == ticketDir {
			lost = loseUpdateStorePairAtLease(t, s, claimPath)
		}
		return nil
	}
	err := s.advanceUpdateStageTicket(t.Context(), ticket.ID, absence, false)
	if lost == nil {
		t.Fatal("absence mark did not reach its file sync")
	}
	updateHoldCheck(t, <-lost)
	if _, err := os.Lstat(claimPath); err != nil {
		t.Fatal("claim unlinked after the operation pair was lost while reading it")
	}
	if err == nil {
		t.Fatal("claim consumption succeeded without the operation pair")
	}
	stageClaimTestAbsent(t, stageClaimTestTicketFile(s, ticket, "consumed"))
}

func TestUpdateStageClaimMarkerLossBeforeRename(t *testing.T) {
	s := stageClaimTestNew(t)
	claim := stageClaimTestPrepare(t, &s, update.StageBuilder)
	path := stageClaimTestFile(s, claim)
	originalSync := syncFile
	t.Cleanup(func() { syncFile = originalSync })
	var before map[string]updateHoldTreeEntry
	s.installation = updateStoreTestInstallation(func(ctx context.Context, _ string) error {
		if before != nil {
			return errUpdateStoreScope
		}
		return ctx.Err()
	})
	syncFile = func(f *os.File) error {
		err := originalSync(f)
		if err == nil && filepath.Dir(f.Name()) == filepath.Dir(path) {
			before = updateHoldTree(t, s.cell)
		}
		return err
	}
	if err := s.writeUpdateStageClaim(t.Context(), claim); err == nil {
		t.Fatal("claim publication succeeded after losing the installation marker hold")
	}
	if before == nil {
		t.Fatal("claim publication did not reach the file sync")
	}
	updateHoldUnchanged(t, s.cell, before)
	stageClaimTestAbsent(t, path)
}

func TestUpdateStageClaimTicketNeedsDurableClaim(t *testing.T) {
	s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
	whole := stageClaimTestWhole(ticket)
	claimDir := filepath.Dir(stageClaimTestFile(s, claim))
	originalSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = originalSync })
	syncUpdateJournalDirectory = func(dir string) error {
		if dir == claimDir {
			return errors.New("interrupted prior claim directory sync")
		}
		return originalSync(dir)
	}
	if err := s.writeUpdateStageTicket(t.Context(), ticket, whole, false); err == nil {
		t.Fatal("a ticket was published before settling its live claim")
	}
	stageClaimTestAbsent(t, stageClaimTestTicketFile(s, ticket, "ticket"))
}

func TestUpdateStageClaimStandaloneUnlinkSync(t *testing.T) {
	s, claim, _ := stageClaimTestFixture(t, update.StageBuilder)
	absence := stageClaimTestAbsence(claim.Object(), "")
	claimPath := stageClaimTestFile(s, claim)
	claimDir := filepath.Dir(claimPath)
	originalSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = originalSync })
	syncUpdateJournalDirectory = func(dir string) error {
		if dir == claimDir {
			return errors.New("interrupted claim directory sync")
		}
		return originalSync(dir)
	}
	if err := s.consumeUpdateStageClaim(t.Context(), claim, absence, false); err == nil {
		t.Fatal("the unlink cut unexpectedly reported durable success")
	}
	stageClaimTestAbsent(t, claimPath)
	s = stageClaimTestResume(t, s)
	seen := false
	syncUpdateJournalDirectory = func(dir string) error {
		seen = seen || dir == claimDir
		return originalSync(dir)
	}
	if err := s.consumeUpdateStageClaim(t.Context(), claim, absence, false); err != nil || !seen {
		t.Fatal("the next holder did not sync the standalone claim's already-visible unlink")
	}
	stageClaimTestAbsent(t, claimPath)
}

func TestUpdateStageClaimTicketNeedsSettledIssuer(t *testing.T) {
	for _, form := range []string{"missing", "earlier", "closed", "torn", "sync_cut"} {
		t.Run(form, func(t *testing.T) {
			s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
			logPath := s.cell.path(repairLog)
			switch form {
			case "missing":
				updateHoldCheck(t, os.Remove(logPath))
			case "earlier":
				stageClaimTestSeedLog(t, s, journalUpdateTestOpen(claim.Operation))
			case "closed":
				stageClaimTestSeedLog(t, s, journalUpdateTestOpen(ticket.Operation)+journalUpdateTestStep("operation", "done"))
			case "torn":
				opener := journalUpdateTestOpen(ticket.Operation)
				stageClaimTestSeedLog(t, s, opener[:len(opener)-1])
			case "sync_cut":
				syncLog := syncFile
				t.Cleanup(func() { syncFile = syncLog })
				syncFile = func(f *os.File) error {
					if f.Name() == logPath {
						return errors.New("issuer opener sync cut")
					}
					return syncLog(f)
				}
			}
			if err := s.writeUpdateStageTicket(t.Context(), ticket, stageClaimTestWhole(ticket), false); err == nil {
				t.Fatal("ticket issuance accepted an unsettled issuer opener")
			}
			stageClaimTestAbsent(t, stageClaimTestTicketFile(s, ticket, "ticket"))
		})
	}
}

func TestUpdateStageClaimVisibleTicketNeedsIndependentSettlement(t *testing.T) {
	s, claim, ticket := stageClaimTestFixture(t, update.StageIntroduced)
	path := stageClaimTestTicketFile(s, ticket, "ticket")
	dir := filepath.Dir(path)
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	stageClaimTestWriteJSON(t, path, ticket)
	obs := stageClaimTestWhole(ticket)
	obs.StageTicketID = ticket.ID
	stageClaimTestClassify(t, stageClaimTestRead(t, s, claim), obs, false, update.StageWT, update.StageSettle)
	originalSync := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = originalSync })
	for range 2 {
		s = stageClaimTestResume(t, s)
		syncUpdateJournalDirectory = func(path string) error {
			if path == dir {
				return errors.New("visible ticket directory sync cut")
			}
			return originalSync(path)
		}
		if member, err := s.settleUpdateStageTicket(t.Context(), claim.Object()); err == nil || member.TicketDurable {
			t.Fatal("visible ticket acquired durability across a failed directory sync")
		}
	}
	s = stageClaimTestResume(t, s)
	syncUpdateJournalDirectory = func(dir string) error {
		if err := originalSync(dir); err != nil {
			return err
		}
		if dir == filepath.Dir(path) {
			changed := ticket
			changed.Digest = update.Digest([]byte("different tree"))
			stageClaimTestWriteJSON(t, path, changed)
		}
		return nil
	}
	if m, err := s.settleUpdateStageTicket(t.Context(), claim.Object()); err == nil || m.TicketDurable {
		t.Fatal("ticket durability was reported without rereading the exact record")
	}
	s = stageClaimTestResume(t, s)
	stageClaimTestWriteJSON(t, path, ticket)
	syncUpdateJournalDirectory = originalSync
	stageClaimTestClassify(t, stageClaimTestSettle(t, s, claim), obs, false, update.StageWT, update.StageMove)
}

func TestUpdateStageClaimPublicationAtCapacity(t *testing.T) {
	s := stageClaimTestNew(t)
	current := stageClaimTestPrepare(t, &s, update.StageBuilder)
	var retired string
	for i := range updateStageLimit {
		old := current
		old.Operation = fmt.Sprintf("update_aaaaaaaaaaaaaa%c%c", 'a'+i/26, 'a'+i%26)
		retired = stageClaimTestFile(s, old)
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(retired), 0o700))
		stageClaimTestWriteJSON(t, retired, old)
	}
	if err := s.writeUpdateStageClaim(t.Context(), current); err == nil {
		t.Fatal("the writer published a 257th open claim")
	}
	stageClaimTestAbsent(t, stageClaimTestFile(s, current))
	updateHoldCheck(t, os.Remove(retired))
	updateHoldCheck(t, s.writeUpdateStageClaim(t.Context(), current))
	updateHoldCheck(t, s.writeUpdateStageClaim(t.Context(), current))
}

// This store test checks the capacity arithmetic and the real consume operation.
// The sweep and staging tests cover the retention decision that permits consumption.
func TestUpdateStageClaimCapacityAcrossFinishedUpdates(t *testing.T) {
	for _, row := range []struct {
		name    string
		updates int
		consume bool
	}{
		{"consume_previous_builder", 130, true},
		{"keep_previous_builder", 129, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := stageClaimTestNew(t)
			current := stageClaimTestPrepare(t, &s, update.StageBuilder)
			ctx := t.Context()
			var previous update.StageClaim
			introduced := make([]update.StageClaim, 0, row.updates)
			for i := range row.updates {
				if row.consume && i > 0 {
					updateHoldCheck(t, s.consumeUpdateStageClaim(ctx, previous, stageClaimTestAbsence(previous.Object(), ""), false))
				}
				builder := current
				builder.Operation = fmt.Sprintf("update_aaaaaaaaaaaaaa%c%c", 'a'+i/26, 'a'+i%26)
				builder.Generation = fmt.Sprintf("stable-%d-%s", i+2, builder.Document[:16])
				final := builder
				final.Location = update.StageIntroduced
				for _, claim := range []update.StageClaim{builder, final} {
					path := stageClaimTestFile(s, claim)
					updateHoldCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
					stageClaimTestWriteJSON(t, path, claim)
				}
				previous = builder
				introduced = append(introduced, final)
				if !row.consume && i+1 == 128 {
					members, err := s.readUpdateStageClaims(ctx)
					if err != nil || len(members) != 256 {
						t.Fatalf("read after 128 finished updates without consumption returned %d members, error %v", len(members), err)
					}
				}
			}
			members, err := s.readUpdateStageClaims(ctx)
			if !row.consume {
				if err != errUpdateStageClaim {
					t.Fatalf("read after 129 finished updates without consumption returned %v, want a capacity refusal", err)
				}
				return
			}
			if err != nil || len(members) != 131 {
				t.Fatalf("read after 130 finished updates with consumption returned %d members, error %v", len(members), err)
			}
			for i, want := range append(introduced, previous) {
				member := members[want.Object()]
				if member.Invalid || !slices.Equal(member.Claims, []update.StageClaim{want}) {
					t.Fatalf("read after 130 finished updates did not preserve expected claim %d", i+1)
				}
			}
		})
	}
}
