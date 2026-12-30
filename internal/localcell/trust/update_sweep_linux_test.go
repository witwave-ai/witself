package trust

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	sweepOrigin = "update_aaaaaaaaaaaaaaaa"
	sweepIssuer = "update_bbbbbbbbbbbbbbbb"
	sweepID     = "update_cccccccccccccccc"
)

type sweepFixture struct {
	root, object, old, slot string
	member                  update.StageMember
	marker                  *InstallationHold
	pair                    UpdateOperationPair
}

func newSweepFixture(t *testing.T, root string, g Generation, location update.StageLocation) sweepFixture {
	t.Helper()
	var source string
	if location == update.StageBuilder {
		prepared, actual, _ := payloadFixture(t)
		if g.Name != "" && g.Name != actual.Name {
			t.Fatal("the private builder fixture must use the same generation")
		}
		g, source = actual, filepath.Join(prepared, "payload", actual.Name)
	}
	claim := update.StageClaim{Installation: testInstallationID, Operation: sweepOrigin, Maintenance: 2,
		Generation: g.Name, Document: g.ManifestDigest, Location: location}
	ticket := &update.StageTicket{Claims: []update.StageClaim{claim}, ID: sweepID, Operation: sweepIssuer}
	f := sweepFixture{root: root, object: claim.Object(), slot: filepath.Join(root, "journal", "updates", ticket.SweepPlace()),
		member: update.StageMember{Claims: ticket.Claims, Ticket: ticket, TicketDurable: true}}
	dir, leaf, _ := stageObjectName(f.object)
	f.old = filepath.Join(root, dir, leaf)
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, "journal", "updates", sweepIssuer), 0700))
	if location == update.StageBuilder {
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(f.old), 0700))
		requireInstallationPublishFixture(t, os.Chmod(source, 0700))
		requireInstallationPublishFixture(t, os.Rename(source, f.old))
		requireInstallationPublishFixture(t, os.Chmod(f.old, 0500))
		t.Cleanup(func() { _ = os.Chmod(f.old, 0700); _ = os.Chmod(f.slot, 0700) })
	}
	f.marker, f.pair = updateSessionHolds(t, root)
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		m := update.StageMember{Claims: []update.StageClaim{claim}}
		all, err := s.ObserveStages([]string{sweepOrigin}, map[string]update.StageMember{f.object: m})
		if err == nil {
			obs := all[f.object]
			f.member.Ticket.Digest = obs.Digest
			if obs.Kind != update.StageWhole || !f.member.Ticket.Valid() {
				t.Fatal("fixture did not produce a ticketable fingerprint")
			}
		}
		return err
	}))
	return f
}

func (f sweepFixture) read() (update.StageMember, error) { return f.member, nil }

func (f sweepFixture) sweep(t *testing.T, pair UpdateOperationPair, want update.StageForm, wantStep update.StageStep) update.StageObservation {
	t.Helper()
	var result update.StageObservation
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		form, step, obs, err := s.Sweep(f.object, f.read, false)
		result = obs
		if err == nil && (form != want || step != wantStep) {
			t.Fatalf("sweep decision (%v, %v), want (%v, %v)", form, step, want, wantStep)
		}
		return err
	}))
	return result
}

func sweepExists(t *testing.T, name string) bool {
	t.Helper()
	_, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	requireInstallationPublishFixture(t, err)
	return true
}

func (f sweepFixture) cut(t *testing.T, index int) {
	t.Helper()
	arm, seen := false, 0
	lost := errors.New("sweep hold lost")
	proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if arm {
			seen++
			if seen == index {
				return lost
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	err := WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		arm = true
		_, _, obs, err := s.Sweep(f.object, f.read, false)
		if err != lost || obs != (update.StageObservation{}) {
			t.Fatal("hold loss returned an observation or missed its effect")
		}
		_, _, _, err = s.Sweep(f.object, f.read, false)
		return err
	})
	if err != lost {
		t.Fatal("the failed writer session revived")
	}
}

func sweepAbsence(obs update.StageObservation) bool {
	return obs.Kind == update.StageAbsent && obs.TicketKind == update.StageAbsent && obs.OriginalSynced && obs.TicketSynced
}

func TestUpdateSweepCuts(t *testing.T) {
	effects := []string{"read", "post-read check", "mkdir sweep", "issuer sync", "chmod", "top sync", "rename recheck", "rename",
		"slot sync", "old sync", "app executable unlink", "postgres executable unlink", "server executable unlink",
		"host executable unlink", "worker executable unlink", "app bin unlink", "postgres bin unlink", "server bin unlink",
		"host bin unlink", "worker bin unlink", "app unlink", "receipt unlink", "postgres unlink", "server unlink",
		"host unlink", "worker unlink", "tree unlink",
		"absence old sync", "absence slot sync", "remove sweep", "absence issuer sync", "return"}
	for i, effect := range effects {
		t.Run(effect, func(t *testing.T) {
			f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
			f.cut(t, i+1)
			want, step := update.StageWT, update.StageMove
			switch {
			case i <= 7:
				if !sweepExists(t, filepath.Join(f.old, "app", "bin", "app")) || sweepExists(t, f.slot) {
					t.Fatal("an effect moved or removed contents before the rename")
				}
			case i <= 26:
				want, step = update.StageWX, update.StageSync
				if sweepExists(t, f.old) || !sweepExists(t, f.slot) {
					t.Fatal("the whole renaming step did not precede deletion")
				}
				if i <= 10 && !sweepExists(t, filepath.Join(f.slot, "app", "bin", "app")) {
					t.Fatal("the ticket lost bytes before both move parents were synced")
				}
			default:
				want, step = update.StageWA, update.StageSync
				if sweepExists(t, f.old) || sweepExists(t, f.slot) {
					t.Fatal("object was present after its guarded unlink")
				}
			}
			// Cut the recovering holder after its first effect as well.
			f.cut(t, 4)
			if obs := f.sweep(t, f.pair, want, step); !sweepAbsence(obs) {
				t.Fatal("fresh session did not settle absence")
			}
			if sweepExists(t, f.old) || sweepExists(t, filepath.Dir(f.slot)) {
				t.Fatal("fresh session left the object or empty sweep directory")
			}
		})
	}
}

func TestUpdateSweepDigest(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(string) error
		kind   update.StageObject
	}{
		{"mode", func(file string) error { return os.Chmod(file, 0744) }, update.StagePartial},
		{"size", func(file string) error {
			st, err := os.Stat(file)
			if err != nil {
				return err
			}
			return os.Truncate(file, st.Size()+1)
		}, update.StagePartial},
		{"name", func(file string) error { return os.Rename(file, file+".other") }, update.StageForeign},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, g, _ := payloadFixture(t)
			j, err := loadHandoff(root)
			requireInstallationPublishFixture(t, err)
			delete(j.Generations, g.Name)
			raw, err := encodeHandoffJournal(j)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600))
			f := newSweepFixture(t, root, g, update.StageIntroduced)
			requireInstallationPublishFixture(t, row.change(filepath.Join(f.old, filepath.FromSlash(g.Host))))
			if obs := f.sweep(t, f.pair, update.StageUnexplained, update.StageRefuse); obs.Kind != row.kind ||
				obs.Digest == f.member.Ticket.Digest {
				t.Fatal("changed object did not produce distinct evidence")
			}
			if !sweepExists(t, f.old) || sweepExists(t, f.slot) {
				t.Fatal("deletion moved a tree with a changed fingerprint")
			}
		})
	}
}

func TestUpdateSweepRetention(t *testing.T) {
	for _, source := range []string{"journal", "entry", "binding", "unreadable binding", "descriptor"} {
		t.Run(source, func(t *testing.T) {
			root := installedRoot(t)
			g := Generation{}
			if source == "journal" {
				root, g, _ = payloadFixture(t)
			}
			f := newSweepFixture(t, root, g, update.StageBuilder)
			gen := f.member.Claims[0].Generation
			switch source {
			case "entry":
				requireInstallationPublishFixture(t, os.Symlink("payload/"+gen+"/service_host/bin/program", filepath.Join(root, installationEntryName)))
			case "binding", "unreadable binding":
				raw, _ := servicebinding.Encode(servicebinding.Record{Generation: gen, ActivationRevision: 1, Revision: 1})
				if source == "unreadable binding" {
					raw = []byte("broken")
				}
				requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, "service"), 0700))
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "service", servicebinding.FileName), raw, 0600))
			case "descriptor":
				requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, "service"), 0700))
				raw := []byte(`{"payload":{"generation":"` + gen + `"}}`)
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "service", "descriptor.json"), raw, 0600))
			}
			if obs := f.sweep(t, f.pair, update.StageUnexplained, update.StageRefuse); !obs.Retained || !sweepExists(t, f.old) {
				t.Fatal("a retained generation was not protected")
			}
		})
	}
}

func TestUpdateSweepForeign(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, sweepFixture)
		kind   update.StageObject
		slot   update.StageObject
	}{
		{"unexplained name", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.Chmod(f.old, 0700))
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(f.old, "unexpected"), 0700))
		}, update.StageForeign, update.StageAbsent},
		{"link", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.Symlink("bin/program", filepath.Join(f.old, "app", "alias")))
		}, update.StageForeign, update.StageAbsent},
		{"hard link", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.Link(filepath.Join(f.old, "app", "bin", "app"), filepath.Join(f.old, "app", "alias")))
		}, update.StageForeign, update.StageAbsent},
		{"fifo", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, unix.Mkfifo(filepath.Join(f.old, "app", "fifo"), 0600))
		}, update.StageForeign, update.StageAbsent},
		{"foreign ancestor", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.Chmod(filepath.Dir(filepath.Dir(f.old)), 0750))
		}, update.StageForeign, update.StageAbsent},
		{"both places", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.MkdirAll(f.slot, 0700))
		}, update.StageWhole, update.StagePartial},
		{"non-directory slot", func(t *testing.T, f sweepFixture) {
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Dir(f.slot), 0700))
			requireInstallationPublishFixture(t, os.WriteFile(f.slot, nil, 0600))
		}, update.StageWhole, update.StageForeign},
		{"bind mount", func(t *testing.T, f sweepFixture) {
			dir := filepath.Join(f.old, "app", "bin")
			if err := unix.Mount(t.TempDir(), dir, "", unix.MS_BIND, ""); err != nil {
				if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
					t.Skip("bind mounts unavailable")
				}
				requireInstallationPublishFixture(t, err)
			}
			t.Cleanup(func() { requireInstallationPublishFixture(t, unix.Unmount(dir, 0)) })
		}, update.StageForeign, update.StageAbsent},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
			row.change(t, f)
			obs := f.sweep(t, f.pair, update.StageUnexplained, update.StageRefuse)
			if obs.Kind != row.kind || obs.TicketKind != row.slot || !sweepExists(t, f.old) {
				t.Fatal("foreign staging footprint was not protected")
			}
		})
	}
}

func TestUpdateSweepRechecksBeforeRename(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	arm, checks := false, 0
	proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if arm {
			checks++
			if checks == 7 {
				requireInstallationPublishFixture(t, os.Truncate(filepath.Join(f.old, "app", "bin", "app"), 5))
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		arm = true
		_, _, obs, err := s.Sweep(f.object, f.read, false)
		if err != ReasonStateIO || obs.Kind != update.StageUnknown {
			t.Fatal("pre-rename edit did not stop sweep")
		}
		if !sweepExists(t, f.old) || sweepExists(t, f.slot) {
			t.Fatal("pre-rename edit left the old name")
		}
		return nil
	}))
}

func TestUpdateSweepPinsRenamedSource(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	arm, checks := false, 0
	parked := f.old + ".parked"
	proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if arm {
			checks++
			if checks == 8 {
				requireInstallationPublishFixture(t, os.Rename(f.old, parked))
				requireInstallationPublishFixture(t, os.Mkdir(f.old, 0700))
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		arm = true
		_, _, obs, err := s.Sweep(f.object, f.read, false)
		if err != ReasonStateIO || obs != (update.StageObservation{}) || !sweepExists(t, f.old) || sweepExists(t, f.slot) {
			t.Fatal("the move accepted a replacement after measuring the original")
		}
		if !sweepExists(t, filepath.Join(parked, "app", "bin", "app")) {
			t.Fatal("the parked source was altered")
		}
		return nil
	}))
}

func TestUpdateSweepCensus(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	payload := filepath.Join(f.root, "payload")
	for _, name := range []string{".handoff.json.pending", ".handoff-tmp-21", ".legacy-tmp-21", ".handoff-tmp-22", ".handoff-tmp-unrecognized"} {
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(payload, name), []byte("ignored private bytes"), 0600))
	}
	requireInstallationPublishFixture(t, os.Truncate(filepath.Join(payload, ".handoff-tmp-22"), maxStateBytes+1))
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(f.root, "journal", "updates", sweepIssuer, "build", "other"), 0700))
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(filepath.Dir(f.slot), "unclaimed"), 0700))
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		members := map[string]update.StageMember{f.object: f.member}
		found, err := s.ObserveStages([]string{sweepOrigin}, members)
		if err != nil {
			return err
		}
		for name, kind := range map[string]update.StageObject{
			f.object: update.StageWhole, ".handoff.json.pending": update.StageWhole, ".handoff-tmp-21": update.StageWhole,
			".legacy-tmp-21": update.StageForeign, ".handoff-tmp-22": update.StageForeign, ".handoff-tmp-unrecognized": update.StageForeign,
			sweepIssuer + "/sweep/unclaimed": update.StageForeign,
		} {
			if found[name].Kind != kind {
				t.Fatalf("census kind for test fixture %q is %v, want %v", name, found[name].Kind, kind)
			}
		}
		for _, name := range []string{".handoff.lock", "handoff.json", sweepIssuer + "/other"} {
			if _, exists := found[name]; exists {
				t.Fatal("census included an excluded or unrequested name")
			}
		}
		complete, err := s.ObserveStages(nil, members)
		if err != nil || complete[sweepIssuer+"/other"].Kind != update.StageForeign {
			t.Fatal("complete census overlooked an unclaimed private name")
		}
		for _, name := range []string{".handoff.json.pending", ".handoff-tmp-21"} {
			for _, want := range []update.StageStep{update.StageDelete, update.StageSync} {
				form, step, obs, err := s.Sweep(name, func() (update.StageMember, error) { return update.StageMember{}, nil }, false)
				if err != nil || form != update.StageWP || step != want || !sweepAbsence(obs) {
					t.Fatal("temporary sweep did not remove and settle the eligible file")
				}
			}
			if sweepExists(t, filepath.Join(payload, name)) {
				t.Fatal("temporary file survived the sweep")
			}
		}
		return nil
	}))
}

func TestUpdateSweepCensusOpenLimit(t *testing.T) {
	root := installedRoot(t)
	marker, pair := updateSessionHolds(t, root)
	members := map[string]update.StageMember{"journal/updates/tickets/.pending": {Temporary: true}}
	for n := 1; n <= 256; n++ {
		members[fmt.Sprintf("stable-%d-0123456789abcdef", n)] = update.StageMember{}
	}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(s UpdateSession, _ TrustState) error {
		found, err := s.ObserveStages(nil, members)
		if err != nil || len(found) != 257 {
			t.Fatal("a pending record prevented observing the 256 named objects")
		}
		members["stable-257-0123456789abcdef"] = update.StageMember{}
		if _, err := s.ObserveStages(nil, members); err != ReasonStateInvalid {
			t.Fatal("the census admitted a 257th named object")
		}
		return nil
	}))
}

func TestUpdateSweepThenInstall(t *testing.T) {
	input := payloadInput(t)
	root := input.root
	marker, pair := updateSessionHolds(t, root)
	temp := ".handoff.json.pending"
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", temp), []byte("not a record"), 0600))
	g, err := checkStage(input.v, input.state, input.set, input.components, root)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(s UpdateSession, _ TrustState) error {
		if _, err := s.GenerationCapacity(g, DefaultPayloadBudget); err == nil {
			t.Fatal("capacity admitted a pending publication")
		}
		_, step, obs, err := s.Sweep(temp, func() (update.StageMember, error) { return update.StageMember{}, nil }, false)
		if err != nil || step != update.StageDelete || !sweepAbsence(obs) {
			t.Fatal("temporary was not swept before capacity")
		}
		capacity, err := s.GenerationCapacity(g, DefaultPayloadBudget)
		if err != nil || !capacity.Fits || capacity.Staged || capacity.Generations != 0 || capacity.InventoryBytes != 0 {
			t.Fatal("post-sweep capacity did not admit the clean installation")
		}
		return nil
	}))
	requireInstallationPublishFixture(t, pair.Close())
	requireInstallationPublishFixture(t, marker.Close())
	bundle := SetBundle{Verifier: input.v, State: input.state, Set: input.set, Archives: input.archives}
	bundle.Manifest, err = ParseComponentSet(input.set.Document)
	requireInstallationPublishFixture(t, err)
	bundle.Platform = bundle.Manifest.Platforms[0]
	requireInstallationPublishFixture(t, InstallGeneration(t.Context(), root, testInstallationID, bundle, func(actual Generation) error {
		if actual.Name != g.Name {
			t.Fatal("ordinary installation selected a different generation")
		}
		return nil
	}))
}

func TestUpdateSweepNoReplace(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	arm, checks := false, 0
	proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if arm {
			checks++
			if checks == 8 {
				requireInstallationPublishFixture(t, os.Mkdir(f.slot, 0700))
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		arm = true
		_, _, obs, err := s.Sweep(f.object, f.read, false)
		if err != ReasonStateIO || obs.Kind != update.StageUnknown {
			t.Fatal("no-replace rename accepted late ticket occupancy")
		}
		if !sweepExists(t, f.old) || !sweepExists(t, f.slot) {
			t.Fatal("a late ticket slot was overwritten")
		}
		return nil
	}))
}

func TestUpdateSweepSealedRemainder(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	requireInstallationPublishFixture(t, os.Mkdir(filepath.Dir(f.slot), 0700))
	requireInstallationPublishFixture(t, os.Chmod(f.old, 0700))
	requireInstallationPublishFixture(t, os.Rename(f.old, f.slot))
	requireInstallationPublishFixture(t, os.Remove(filepath.Join(f.slot, "app", "bin", "app")))
	requireInstallationPublishFixture(t, os.Chmod(filepath.Join(f.slot, "app"), 0500))
	requireInstallationPublishFixture(t, os.Chmod(f.slot, 0500))
	t.Cleanup(func() {
		_ = os.Chmod(f.slot, 0700)
		_ = os.Chmod(filepath.Join(f.slot, "app"), 0700)
	})
	lost := errors.New("recovery write hold lost")
	armed, checks := false, 0
	proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if armed {
			checks++
			if checks == 6 {
				return lost
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	err := WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		armed = true
		_, _, obs, err := s.Sweep(f.object, f.read, false)
		if obs.Kind != update.StageUnknown {
			t.Fatal("interrupted recovery certified absence")
		}
		return err
	})
	if err != lost || !sweepExists(t, f.slot) {
		t.Fatal("second cut did not leave the remainder")
	}
	if obs := f.sweep(t, f.pair, update.StageWX, update.StageSync); !sweepAbsence(obs) {
		t.Fatal("a sealed remainder did not reach durable absence")
	}
}

func TestUpdateSweepFreshRecords(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		read := func() (update.StageMember, error) { return update.StageMember{}, nil }
		_, step, _, err := s.Sweep(f.object, read, false)
		if err != nil || step != update.StageRefuse || !sweepExists(t, f.old) {
			t.Fatal("an earlier ticket authorized the sweep after it was withdrawn")
		}
		form, step, _, err := s.Sweep(f.object, f.read, true)
		if err != nil || form != update.StageWT || step != update.StageKeep || !sweepExists(t, f.old) {
			t.Fatal("abort did not leave the ticket and its object in place")
		}
		return nil
	}))
}

func TestUpdateSweepRequiresSettledTicket(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	f.member.TicketDurable = false
	obs := f.sweep(t, f.pair, update.StageWT, update.StageSettle)
	if obs.Object != f.object || obs.StageTicketID != sweepID || obs.Kind != update.StageWhole || obs.TicketKind != update.StageAbsent {
		t.Fatal("the observation did not name the visible ticket and its two places")
	}
	if !sweepExists(t, f.old) || sweepExists(t, filepath.Dir(f.slot)) {
		t.Fatal("the visible ticket authorized an effect before settlement")
	}
	mode, err := os.Stat(f.old)
	requireInstallationPublishFixture(t, err)
	if mode.Mode().Perm() != 0500 {
		t.Fatal("the visible ticket unsealed the original before settlement")
	}
}

func TestUpdateSweepReaderRevalidatesHost(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		read := func() (update.StageMember, error) {
			return f.member, s.HostSession.RevalidateHostSession(t.Context(), f.root)
		}
		_, step, obs, err := s.Sweep(f.object, read, false)
		if err != nil || step != update.StageMove || !sweepAbsence(obs) {
			t.Fatal("the ticket read could not revalidate the held host session")
		}
		return nil
	}))
}

func TestUpdateSweepPartialBuilder(t *testing.T) {
	f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.old, "generation.json"), []byte("{"), 0600))
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		m := update.StageMember{Claims: f.member.Claims}
		found, err := s.ObserveStages(nil, map[string]update.StageMember{f.object: m})
		obs := found[f.object]
		if err != nil || obs.Kind != update.StagePartial {
			t.Fatal("torn metadata hid the attributable partial builder")
		}
		if form, step := update.ClassifyStageClaim(m, obs, false); form != update.StageWB || step != update.StageIssue {
			t.Fatal("a later staging could not ticket the exact partial builder")
		}
		if form, step := update.ClassifyStageClaim(m, obs, true); form != update.StageWB || step != update.StageKeep {
			t.Fatal("aborting staging could sweep the partial builder")
		}
		f.member.Ticket.Digest = obs.Digest
		return nil
	}))
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		form, step, obs, err := s.Sweep(f.object, f.read, false)
		if err != nil || form != update.StageWT || step != update.StageMove || !sweepAbsence(obs) {
			t.Fatal("a ticketed partial builder did not reach durable absence")
		}
		return nil
	}))
}

func TestUpdateSweepUnsealedIntroduction(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(string) error
		kind   update.StageObject
	}{
		{"complete", func(string) error { return nil }, update.StageUnsealed},
		{"missing", os.Remove, update.StagePartial},
		{"size", func(file string) error { return os.Truncate(file, 3) }, update.StagePartial},
		{"mode", func(file string) error { return os.Chmod(file, 0644) }, update.StagePartial},
		{"bytes", func(file string) error { return os.WriteFile(file, []byte("edit"), 0755) }, update.StagePartial},
		{"sealed_bytes", func(file string) error { return os.WriteFile(file, []byte("edit"), 0755) }, update.StagePartial},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, g, _ := payloadFixture(t)
			j, err := loadHandoff(root)
			requireInstallationPublishFixture(t, err)
			delete(j.Generations, g.Name)
			raw, err := encodeHandoffJournal(j)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600))
			f := newSweepFixture(t, root, g, update.StageIntroduced)
			if row.name != "sealed_bytes" {
				requireInstallationPublishFixture(t, os.Chmod(f.old, 0700))
			}
			requireInstallationPublishFixture(t, row.change(filepath.Join(f.old, filepath.FromSlash(g.Host))))
			requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
				m := update.StageMember{Claims: f.member.Claims}
				found, err := s.ObserveStages(nil, map[string]update.StageMember{f.object: m})
				obs := found[f.object]
				if err != nil || obs.Kind != row.kind {
					t.Fatal("unsealed observation did not establish the signed inventory")
				}
				if row.kind == update.StageUnsealed {
					if form, step := update.ClassifyStageClaim(m, obs, false); form != update.StageWR || step != update.StageIssue {
						t.Fatal("complete unsealed tree could not receive a sweep ticket")
					}
					if _, step := update.ClassifyStageClaim(update.StageMember{}, obs, false); step != update.StageRefuse {
						t.Fatal("a complete unsealed tree was attributed without a claim")
					}
				}
				f.member.Ticket.Digest = obs.Digest
				return nil
			}))
			if row.kind == update.StageUnsealed {
				if obs := f.sweep(t, f.pair, update.StageWT, update.StageMove); !sweepAbsence(obs) {
					t.Fatal("the complete introduced tree did not reach durable absence")
				}
				return
			}
			if obs := f.sweep(t, f.pair, update.StageUnexplained, update.StageRefuse); obs.Kind != row.kind || !sweepExists(t, f.old) {
				t.Fatal("an incomplete introduced tree was eligible for deletion")
			}
		})
	}
}

func TestUpdateSweepCensusRefusesBothIntroductionNames(t *testing.T) {
	root, g, _ := payloadFixture(t)
	j, err := loadHandoff(root)
	requireInstallationPublishFixture(t, err)
	delete(j.Generations, g.Name)
	raw, err := encodeHandoffJournal(j)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600))
	f := newSweepFixture(t, root, g, update.StageBuilder)
	claim := f.member.Claims[0]
	claim.Location = update.StageIntroduced
	requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, "payload", g.Name), 0700))
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		found, err := s.ObserveStages(nil, map[string]update.StageMember{
			f.object: {Claims: f.member.Claims}, g.Name: {Claims: []update.StageClaim{claim}},
		})
		if err != nil || found[f.object].Kind != update.StageWhole || found[g.Name].Kind != update.StageForeign {
			t.Fatal("both occupied introduction names established false custody of the final name")
		}
		return nil
	}))
}

func TestUpdateSweepReceiptShape(t *testing.T) {
	root, g, _ := payloadFixture(t)
	f := newSweepFixture(t, root, g, update.StageIntroduced)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(filepath.Dir(filepath.Join(f.old, filepath.FromSlash(g.Host))), "undeclared"), nil, 0600))
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		found, err := s.ObserveStages(nil, map[string]update.StageMember{f.object: {Claims: f.member.Claims}})
		if err != nil {
			return err
		}
		if found[f.object].Kind != update.StageForeign {
			t.Fatal("receipt allowed a foreign name inside a declared component")
		}
		if obs := found[".handoff.json.pending"]; obs.Kind != update.StageAbsent || !obs.PayloadTemporary {
			t.Fatal("census lost the fixed sync point for an interrupted temporary unlink")
		}
		return nil
	}))
}

func TestUpdateSweepDoesNotCertifyNewOccupancy(t *testing.T) {
	t.Run("original", testSweepNewOriginalOccupancy)
	for _, kind := range []string{"partial", "foreign", "unknown"} {
		t.Run(kind+" ticket", func(t *testing.T) {
			if kind == "unknown" && os.Geteuid() == 0 {
				t.Skip("unreadable contents require an unprivileged filesystem reader")
			}
			f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
			arm, checks := false, 0
			proof := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if arm {
					checks++
					if checks == 32 {
						if kind == "foreign" {
							requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(f.slot), 0700))
							requireInstallationPublishFixture(t, os.WriteFile(f.slot, nil, 0600))
						} else {
							requireInstallationPublishFixture(t, os.MkdirAll(f.slot, 0700))
						}
						if kind == "unknown" {
							requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(f.slot, "unreadable"), 0))
						}
					}
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, proof, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
				arm = true
				_, _, obs, err := s.Sweep(f.object, f.read, false)
				if err != ReasonStateIO || obs != (update.StageObservation{}) || !sweepExists(t, f.slot) {
					t.Fatal("the newly occupied ticket slot received an absence certificate")
				}
				return nil
			}))
		})
	}
}

func testSweepNewOriginalOccupancy(t *testing.T) {
	root := installedRoot(t)
	marker, pair := updateSessionHolds(t, root)
	name := ".handoff.json.pending"
	file := filepath.Join(root, "payload", name)
	requireInstallationPublishFixture(t, os.WriteFile(file, nil, 0600))
	arm, checks := false, 0
	proof := updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		if arm {
			checks++
			if checks == 5 {
				requireInstallationPublishFixture(t, os.WriteFile(file, nil, 0600))
			}
		}
		return pair.RevalidatePair(ctx, root)
	}}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), marker, proof, marker.ID(), func(s UpdateSession, _ TrustState) error {
		arm = true
		_, _, obs, err := s.Sweep(name, func() (update.StageMember, error) { return update.StageMember{}, nil }, false)
		if err != ReasonStateIO || obs.Kind != update.StageUnknown || !sweepExists(t, file) {
			t.Fatal("a newly occupied name received an absence certificate")
		}
		return nil
	}))
}

func TestUpdateSweepBounds(t *testing.T) {
	for _, check := range []string{"entries", "depth", "bytes"} {
		t.Run(check, func(t *testing.T) {
			f := newSweepFixture(t, installedRoot(t), Generation{}, update.StageBuilder)
			app := filepath.Join(f.old, "app")
			switch check {
			case "entries":
				dir, err := os.Open(app)
				requireInstallationPublishFixture(t, err)
				defer func() { _ = dir.Close() }()
				if _, err := stageNames(dir, 0); err != ReasonGenerationInvalid {
					t.Fatal("enumeration accepted a name beyond its entry budget")
				}
				return
			case "depth":
				deep := app + strings.Repeat("/d", 128)
				requireInstallationPublishFixture(t, os.MkdirAll(deep, 0700))
			case "bytes":
				requireInstallationPublishFixture(t, os.Truncate(filepath.Join(app, "bin", "app"), int64(DefaultPayloadBudget)+maxStateBytes+1))
			}
			if obs := f.sweep(t, f.pair, update.StageUnexplained, update.StageRefuse); obs.Kind != update.StageForeign {
				t.Fatal("object census exceeded its tree bound")
			}
		})
	}
}
