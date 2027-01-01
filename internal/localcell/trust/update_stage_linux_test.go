package trust

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type stageCutFixture struct {
	input    payloadFixtureInput
	setDir   string
	next     Generation
	marker   *InstallationHold
	pair     *localcell.UpdateHold
	records  map[string]update.StageMember
	request  UpdateStageRequest
	tickets  int
	steps    []update.StageStep
	stageErr error
}

func newStageCutFixture(t *testing.T) *stageCutFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	input := payloadInput(t)
	_, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
	requireInstallationPublishFixture(t, err)
	input = payloadNext(t, input, 2)
	next, err := checkStage(input.v, input.state, input.set, input.components, input.root)
	requireInstallationPublishFixture(t, err)
	archives := make(map[string]*os.File)
	for role, name := range input.archives {
		file, err := os.Open(name)
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, file.Close()) })
		archives[role] = file
	}
	for _, operation := range []string{sweepOrigin, sweepIssuer} {
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(input.root, "journal", "updates", operation), 0700))
	}
	marker, pair := updateSessionHolds(t, input.root)
	f := &stageCutFixture{input: input, setDir: writeUpdateInput(t, input), next: next, marker: marker, pair: pair, records: map[string]update.StageMember{}}
	f.request = UpdateStageRequest{
		Operation: sweepOrigin, Maintenance: 2, Set: input.set, Components: input.components,
		Archives: archives, Budget: DefaultPayloadBudget,
		ReadMembers: func() (map[string]update.StageMember, error) { return maps.Clone(f.records), nil },
		WriteClaim: func(claim update.StageClaim) error {
			if _, exists := f.records[claim.Object()]; exists || !claim.Valid() {
				return ReasonStateInvalid
			}
			f.records[claim.Object()] = update.StageMember{Claims: []update.StageClaim{claim}}
			return nil
		},
		StageRecord: f.record,
	}
	return f
}

func (f *stageCutFixture) record(name string, member update.StageMember, o update.StageObservation, step update.StageStep) (update.StageMember, error) {
	f.steps = append(f.steps, step)
	if !reflect.DeepEqual(f.records[name], member) {
		return update.StageMember{}, ReasonStateInvalid
	}
	if step != update.StageSettle {
		if _, want := update.ClassifyStageClaim(member, o, false); step != want {
			return update.StageMember{}, ReasonStateInvalid
		}
	}
	switch step {
	case update.StageIssue:
		f.tickets++
		id := "update_" + strings.Repeat(string(rune('d'+f.tickets)), 16)
		member.Ticket = &update.StageTicket{ID: id, Operation: f.request.Operation, Digest: o.Digest, Claims: member.Claims}
		if !member.Ticket.Valid() {
			return update.StageMember{}, ReasonStateInvalid
		}
	case update.StageSettle:
		if member.Ticket == nil {
			return update.StageMember{}, ReasonStateInvalid
		}
		member.TicketDurable = true
	case update.StageConsume:
		if !o.StageAbsence(name, o.StageTicketID) {
			return update.StageMember{}, ReasonStateInvalid
		}
		if member.Ticket == nil {
			delete(f.records, name)
			return update.StageMember{}, nil
		}
		member.Absent, member.Consumed, member.Claims = true, true, nil
	case update.StageRetire:
		delete(f.records, name)
		return update.StageMember{}, nil
	default:
		return update.StageMember{}, ReasonStateInvalid
	}
	f.records[name] = member
	return member, nil
}

func (f *stageCutFixture) resetHolds(t *testing.T) {
	t.Helper()
	requireInstallationPublishFixture(t, f.pair.Close())
	requireInstallationPublishFixture(t, f.marker.Close())
	var err error
	cell, err := localcell.New(localcell.Config{Root: f.input.root})
	requireInstallationPublishFixture(t, err)
	f.marker, err = HoldInstallation(t.Context(), f.input.root)
	requireInstallationPublishFixture(t, err)
	f.pair, err = cell.HoldUpdate(t.Context())
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() {
		requireInstallationPublishFixture(t, f.pair.Close())
		requireInstallationPublishFixture(t, f.marker.Close())
	})
}

func (f *stageCutFixture) run(t *testing.T, pair UpdateOperationPair, probe func(string) error) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		bundle, err := s.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
		if err != nil {
			return err
		}
		state.(*updateSession).stageProbe = probe
		request := f.request
		request.Verifier = bundle.Verifier
		g, err := s.StageUpdate(request)
		f.stageErr = err
		if err == nil && g.Name != f.next.Name {
			t.Fatal("staging returned the wrong generation")
		}
		return err
	})
}

type stageCutRow struct {
	effect, cut            string
	builder, final         update.StageObject
	claimBuild, claimFinal bool
}

func TestUpdateStageCuts(t *testing.T) {
	rows := []stageCutRow{
		{"write stage claim", "11", update.StageAbsent, update.StageAbsent, false, false},
		{"create build parent", "11", update.StageAbsent, update.StageAbsent, true, false},
		{"create builder", "11", update.StageAbsent, update.StageAbsent, true, false},
	}
	archiveEffects := []string{"create component", "mkdir archive directory", "create archive file", "write archive file", "chmod archive file", "sync archive file"}
	for range 5 {
		for _, name := range archiveEffects {
			rows = append(rows, stageCutRow{name, "15", update.StagePartial, update.StageAbsent, true, false})
		}
	}
	rows[len(rows)-5*len(archiveEffects)].cut = "14"
	for _, name := range []string{"create metadata", "write metadata"} {
		rows = append(rows, stageCutRow{name, "15", update.StagePartial, update.StageAbsent, true, false})
	}
	rows = append(rows, stageCutRow{"sync metadata", "16", update.StageWhole, update.StageAbsent, true, false})
	for range 12 {
		rows = append(rows, stageCutRow{"sync builder directory", "16", update.StageWhole, update.StageAbsent, true, false})
	}
	rows = append(rows,
		stageCutRow{"sync operation directory", "16", update.StageWhole, update.StageAbsent, true, false},
		stageCutRow{"write stage claim", "17", update.StageWhole, update.StageAbsent, true, false},
		stageCutRow{"introduce generation", "17", update.StageWhole, update.StageAbsent, true, true},
		stageCutRow{"sync introduction parent", "17a", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"sync introduction parent", "18a", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"seal generation", "18", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"sync sealed generation", "18", update.StageAbsent, update.StageWhole, true, true},
		stageCutRow{"sync sealed parent", "18", update.StageAbsent, update.StageWhole, true, true},
		stageCutRow{"return staged generation", "18", update.StageAbsent, update.StageWhole, true, true},
	)
	for index, row := range rows {
		t.Run(fmt.Sprintf("%02d_%s_%s", index+1, row.cut, row.effect), func(t *testing.T) {
			f := newStageCutFixture(t)
			lost := errors.New("staging effect lost its hold")
			seen, armed := 0, false
			last := index == len(rows)-1
			checksAfterLastProbe := 0
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if last && seen == index {
					checksAfterLastProbe++
					// The sync checks its holds, then checks the held parent before syncing.
					// The third check is the final proof, after the last actual effect.
					armed = checksAfterLastProbe >= 3
				}
				if armed {
					return lost
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, pair, func(effect string) error {
				if seen >= len(rows) {
					t.Fatal("staging attempted an unexpected effect")
				}
				if effect != rows[seen].effect {
					t.Fatalf("effect %d was %q, expected %q", seen+1, effect, rows[seen].effect)
				}
				armed = armed || seen == index
				seen++
				return nil
			})
			if err != lost || f.stageErr != lost || seen != min(index+1, len(rows)-1) {
				t.Fatalf("effect %d did not stop at the first lost hold (%v)", index+1, err)
			}
			f.resetHolds(t)
			f.checkCut(t, row)
			f.request.Operation, f.request.Maintenance = sweepIssuer, 3
			if err := f.run(t, f.pair, nil); err != nil {
				t.Fatalf("later staging stopped after issuing %d tickets, record decisions %v (%s)", f.tickets, f.steps, reasonOf(err))
			}
			if _, err := LoadGeneration(f.input.root, f.next.Name); err != nil {
				t.Fatal("later staging did not seal and verify the target")
			}
			introduced := f.records[f.next.Name].Claims
			if len(f.records) != 2 || len(f.records[sweepIssuer+"/"+f.next.Name].Claims) != 1 || len(introduced) != 1 || introduced[0].Operation != sweepIssuer {
				t.Fatal("later staging did not retire the earlier claims")
			}
		})
	}
}

func (f *stageCutFixture) checkCut(t *testing.T, row stageCutRow) {
	t.Helper()
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		view, err := s.Observe()
		requireInstallationPublishFixture(t, err)
		if view.Trust.Releases[f.next.Channel].Sequence != f.next.Sequence {
			t.Fatal("staging cut rolled back accepted trust")
		}
		if _, exists := view.Journal.Generations[f.next.Name]; exists {
			t.Fatal("cut introduced a handoff row before the final check")
		}
		all, err := s.ObserveStages(nil, f.records)
		requireInstallationPublishFixture(t, err)
		for _, item := range []struct {
			key, name string
			kind      update.StageObject
			claim     bool
		}{
			{sweepOrigin + "/" + f.next.Name, filepath.Join("journal", "updates", sweepOrigin, "build", f.next.Name), row.builder, row.claimBuild},
			{f.next.Name, filepath.Join("payload", f.next.Name), row.final, row.claimFinal},
		} {
			obs, present := all[item.key]
			member := f.records[item.key]
			if (len(member.Claims) == 1) != item.claim || obs.Kind != item.kind && (present || item.kind != update.StageAbsent) {
				t.Fatalf("cut %s did not leave the expected observation and claim", row.cut)
			}
			info, err := os.Lstat(filepath.Join(f.input.root, item.name))
			if item.kind == update.StageAbsent {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cut %s did not leave the expected absent name", row.cut)
				}
				continue
			}
			requireInstallationPublishFixture(t, err)
			mode := os.FileMode(0700)
			if item.key == f.next.Name && item.kind == update.StageWhole {
				mode = 0500
			}
			if !info.IsDir() || info.Mode().Perm() != mode {
				t.Fatalf("cut %s did not leave the expected container mode", row.cut)
			}
			want := update.StageWB
			if item.key == f.next.Name {
				want = update.StageWR
			}
			if form, step := update.ClassifyStageClaim(member, obs, true); form != want || step != update.StageKeep {
				t.Fatalf("cut %s did not preserve the attributable tree for abort", row.cut)
			}
		}
		return nil
	}))
}

func TestUpdateStageRefusesMissingClaimProof(t *testing.T) {
	for _, location := range []update.StageLocation{update.StageBuilder, update.StageIntroduced} {
		t.Run(fmt.Sprint(location), func(t *testing.T) {
			f := newStageCutFixture(t)
			write := f.request.WriteClaim
			f.request.WriteClaim = func(claim update.StageClaim) error {
				if claim.Location == location {
					return nil
				}
				return write(claim)
			}
			if err := f.run(t, f.pair, nil); err != ReasonStateInvalid {
				t.Fatalf("missing claim reread returned %v", err)
			}
			if sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) {
				t.Fatal("introduction crossed a missing claim")
			}
			builder := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)
			if want := location == update.StageIntroduced; sweepExists(t, builder) != want {
				t.Fatal("the builder crossed the missing proof or was removed on failure")
			}
		})
	}
}

func TestUpdateStageNoReplace(t *testing.T) {
	f := newStageCutFixture(t)
	final := filepath.Join(f.input.root, "payload", f.next.Name)
	var occupied os.FileInfo
	err := f.run(t, f.pair, func(step string) error {
		if step == "introduce generation" {
			requireInstallationPublishFixture(t, os.Mkdir(final, 0700))
			var err error
			occupied, err = os.Stat(final)
			requireInstallationPublishFixture(t, err)
		}
		return nil
	})
	after, inspectErr := os.Stat(final)
	if err == nil || inspectErr != nil || occupied == nil || !os.SameFile(occupied, after) {
		t.Fatal("occupied final name was replaced or accepted")
	}
	if !sweepExists(t, filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)) {
		t.Fatal("refused rename removed its private builder")
	}
}

func TestUpdateStageTrustMovedAfterClaim(t *testing.T) {
	f := newStageCutFixture(t)
	write := f.request.WriteClaim
	f.request.WriteClaim = func(claim update.StageClaim) error {
		if err := write(claim); err != nil {
			return err
		}
		if claim.Location == update.StageIntroduced {
			name := filepath.Join(f.input.root, "trust", "trust-state.json")
			raw, err := os.ReadFile(name)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, os.WriteFile(name+".substitute", raw, 0600))
			requireInstallationPublishFixture(t, os.Rename(name+".substitute", name))
		}
		return nil
	}
	if err := f.run(t, f.pair, nil); err != ReasonStateInvalid {
		t.Fatalf("exchanged trust inode returned %v", err)
	}
	if sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) {
		t.Fatal("introduction used the authority of an exchanged trust record")
	}
}

func TestUpdateStageKeepsFirstCapacityFailure(t *testing.T) {
	for _, point := range []string{"create builder", "write metadata"} {
		t.Run(point, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.run(t, f.pair, func(step string) error {
				if step == point {
					return unix.ENOSPC
				}
				return nil
			})
			if err != unix.ENOSPC {
				t.Fatalf("out-of-space cause replaced by %v", err)
			}
			builder := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)
			if len(f.records) != 1 || sweepExists(t, builder) != (point == "write metadata") {
				t.Fatal("out-of-space changed builder custody")
			}
		})
	}
}

func TestUpdateStageUsesCallerArchiveHandles(t *testing.T) {
	f := newStageCutFixture(t)
	for _, name := range f.input.archives {
		requireInstallationPublishFixture(t, os.Remove(name))
		requireInstallationPublishFixture(t, os.WriteFile(name, []byte("foreign replacement"), 0600))
	}
	requireInstallationPublishFixture(t, f.run(t, f.pair, nil))
	requireInstallationPublishFixture(t, RecheckGeneration(f.input.root, f.next))
}

func TestUpdateStageCapacityBeforeClaim(t *testing.T) {
	f := newStageCutFixture(t)
	f.request.Budget = f.next.InventoryBytes
	err := f.run(t, f.pair, nil)
	if err != ReasonPayloadBudget || len(f.records) != 0 {
		t.Fatalf("capacity refusal returned %v after %d claims", err, len(f.records))
	}
	current, err := ReadInstallationTrust(f.input.root)
	requireInstallationPublishFixture(t, err)
	if current.Releases[f.next.Channel].Sequence >= f.next.Sequence {
		t.Fatal("capacity refusal published the target trust record")
	}
}

func TestUpdateStageRechecksAfterSeal(t *testing.T) {
	f := newStageCutFixture(t)
	err := f.run(t, f.pair, func(step string) error {
		if step == "sync sealed parent" {
			final := filepath.Join(f.input.root, "payload", f.next.Name, f.next.Host)
			requireInstallationPublishFixture(t, os.WriteFile(final, []byte("edit"), 0755))
		}
		return nil
	})
	if err != ReasonGenerationInvalid {
		t.Fatalf("altered sealed generation returned %v", err)
	}
	if !sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) || len(f.records[f.next.Name].Claims) != 1 {
		t.Fatal("final-check refusal released the generation or its claim")
	}
}

func TestUpdateStageReusesOrdinaryStagingWithoutEffects(t *testing.T) {
	f := newStageCutFixture(t)
	journalName := filepath.Join(f.input.root, "payload", "handoff.json")
	journal, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	if len(journal.Generations) != 1 {
		t.Fatal("expected one ordinary staged generation")
	}
	for name := range journal.Generations {
		f.next, err = LoadGeneration(f.input.root, name)
		requireInstallationPublishFixture(t, err)
	}
	identity, err := os.Stat(journalName)
	requireInstallationPublishFixture(t, err)
	f.request.Set = VerifiedSet{Document: f.next.Document, Envelope: f.next.Envelope}
	input := f.input
	input.set = f.request.Set
	f.setDir = writeUpdateInput(t, input)
	f.request.Components = nil
	for _, component := range f.next.Components {
		f.request.Components = append(f.request.Components, component.Component)
	}
	f.request.Archives = nil
	probe := func(string) error {
		t.Fatal("ordinary staged admission attempted a staging effect")
		return ReasonStateInvalid
	}
	requireInstallationPublishFixture(t, f.run(t, f.pair, probe))
	after, err := os.Stat(journalName)
	requireInstallationPublishFixture(t, err)
	reopened, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	if !os.SameFile(identity, after) || !reflect.DeepEqual(journal, reopened) || len(f.records) != 0 {
		t.Fatal("ordinary staging changed its handoff journal or custody")
	}
}
