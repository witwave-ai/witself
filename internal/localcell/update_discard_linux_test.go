//go:build linux

package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type commandSwitchTestFixture struct {
	updateProgressFixture
	marker  *trust.InstallationHold
	journal trust.HandoffJournal
	want    port.Switch
}

func newCommandSwitchTestFixture(t *testing.T) commandSwitchTestFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	const installation = "lc_abcdefghijklmnop"
	ctx := t.Context()
	c := newCommandUpdateTestCell(t, installation)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	source, target := stageUpdateSwitchGenerations(t, c.cfg.Root, clock)
	journal, err := trust.InspectHandoff(ctx, c.cfg.Root)
	updateHoldCheck(t, err)
	saved, err := os.ReadFile(c.path("payload", "handoff.json"))
	updateHoldCheck(t, err)
	sourceSet, sourceMember := commandSwitchTestGeneration(t, c.cfg.Root, source)
	targetSet, targetMember := commandSwitchTestGeneration(t, c.cfg.Root, target)
	updateHoldCheck(t, os.Mkdir(c.path("pg"), 0o700))
	updateHoldCheck(t, os.WriteFile(c.path("pg", "PG_VERSION"), []byte("16\n"), 0o600))
	marker, pair := commandUpdateTestHolds(t, c)
	store, err := newUpdateStore(ctx, c, pair)
	updateHoldCheck(t, err)
	store.installation = marker

	input := updateStorePreparationFixture(t, &store)
	input.StopEpoch = journal.Revision
	input.Target, input.Generation = targetSet, target
	anchor := journal.Generations[target].StagingAnchor
	input.Entry = targetMember.EntryIdentity(target, anchor.Document)
	plan := &input.plan
	plan.Source, plan.SourceGeneration = sourceSet, source
	plan.SourceEntry = sourceMember.EntryIdentity(source, sourceSet.ManifestDigest)
	plan.SourceReceipt = trust.HandoffReceiptIdentity(journal.Generations[source].Receipt)
	plan.OtherRows = update.Digest([]byte("{}"))
	plan.TargetAnchor = updatePlanAnchor{Document: anchor.Document, Installed: anchor.Installed}
	plan.TargetMember, plan.TargetStaged = targetMember, true
	plan.RevisionLimit = journal.Revision + 3
	plan.JournalDigest = update.Digest(saved)
	input.journal = saved
	bindUpdatePlanFixture(t, &input.updatePreparation, *plan, saved)
	updateHoldCheck(t, store.publishUpdatePreparation(ctx, input))

	progress := updateProgressFixture{
		updateStore: store, preparation: input.updatePreparation,
		dir: c.path("journal", "updates", input.OperationID), events: updateTxnFixture(updateTxnEventLimit).progress.entries,
		intent: updateRecord{
			OperationID: input.OperationID, InstallationID: installation,
			MaintenanceGeneration: input.Fence.Generation, Target: input.Target,
			Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
		},
	}
	progress.events[0].previous.id = plan.IntentID
	subject := port.Subject{ID: input.OperationID, Generation: input.Initial.Counter}
	for i := range progress.events {
		progress.events[i].subject = updateTxnSubject{
			intent: plan.IntentID, key: updateTxnKey{installation, subject.ID, subject.Generation}, owner: input.updateTxnOwner(),
		}
		progress.events[i].proof = ""
	}
	updateHoldCheck(t, beginUpdateRecordFixture(t, c, &progress.intent))
	progress.open = updateLogContents(t, c.path(repairLog))
	return commandSwitchTestFixture{
		updateProgressFixture: progress, marker: marker, journal: journal,
		want: port.Switch{
			Subject: subject, Before: string(saved), Source: source, Target: target,
			Document: anchor.Document, Installed: anchor.Installed, Member: targetMember, Limit: journal.Revision + 3,
		},
	}
}

func commandSwitchTestGeneration(t *testing.T, root, generation string) (updateComponentSetIdentity, update.HostMember) {
	t.Helper()
	record, err := trust.LoadGeneration(root, generation)
	updateHoldCheck(t, err)
	host, err := trust.HandoffSignedHost(record)
	updateHoldCheck(t, err)
	return updateComponentSetIdentity{ManifestDigest: record.ManifestDigest, Channel: record.Channel, Sequence: record.Sequence, Tag: record.Tag},
		update.HostMember{Path: host.Path, Role: host.Role, Size: host.Size, Digest: host.Digest}
}

func (f commandSwitchTestFixture) seedPrefix(t *testing.T, count int) string {
	t.Helper()
	log := f.open
	for i, event := range f.events {
		if i < count {
			line := progressTestLine(event)
			f.seed(t, event, line, true)
			log += line
			continue
		}
		for _, kind := range []string{"proof", "event"} {
			if err := os.Remove(f.path(kind, i+1)); !errors.Is(err, os.ErrNotExist) {
				updateHoldCheck(t, err)
			}
		}
	}
	repairSeed(t, f.cell, log)
	fence := f.cell.path("journal", "maintenance.json")
	if count != 0 {
		updateHoldCheck(t, os.WriteFile(fence, updateMaintenanceBytes(f.preparation.Fence), 0o600))
	} else if err := os.Remove(fence); !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	return log
}

func (f commandSwitchTestFixture) seedIntent(t *testing.T) update.Binding {
	t.Helper()
	f.seedPrefix(t, 16)
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	health := seen.progress.entries[15]
	p := f.preparation
	binding := update.Binding{
		Intent: f.events[0].subject.intent, Installation: f.scope.InstallationID, Operation: p.OperationID,
		Generation: uint64(p.Initial.Counter), CandidateData: p.Data,
		HealthLink: health.link.id, HealthRevision: health.link.revision, HealthProof: health.proof,
	}
	if !binding.ValidHealth() {
		t.Fatal("fixture did not record a complete health event")
	}
	source := f.want.Source
	predecessor := trust.HandoffPredecessor{Generation: source, Revision: f.journal.Generations[source].Revision}
	intent, err := trust.HandoffUpdateIntent(f.journal, predecessor, f.want.Target, update.BindingCommitment(binding))
	updateHoldCheck(t, err)
	raw, err := trust.HandoffCanonical(intent)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.cell.path("payload", "handoff.json"), []byte(raw), 0o600))
	return binding
}

func TestReadCommandSwitch(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	binding := f.seedIntent(t)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		scope := updateCommandScope{store: &store, ctx: ctx}
		read := func(t *testing.T, subject port.Subject) (port.Switch, error) {
			t.Helper()
			before := updateHoldTree(t, f.cell)
			syncs := countUpdateRecoverySyncs(t, nil)
			got, err := scope.readCommandSwitch(t.Context(), subject)
			updateHoldUnchanged(t, f.cell, before)
			if *syncs != (updateRecoverySyncCount{}) {
				t.Errorf("switch read made file, journal or store sync calls: %d, %d, %d", syncs.file, syncs.journal, syncs.record)
			}
			return got, err
		}
		for _, count := range []int{0, 9, 15, 16, 17, 18} {
			t.Run("count_"+strconv.Itoa(count), func(t *testing.T) {
				f.seedPrefix(t, count)
				want := f.want
				want.Count = uint64(count)
				if count >= 16 {
					want.Binding = binding
				}
				want.Later = count >= 17
				got, err := read(t, port.Subject{})
				assertCommandSwitch(t, got, want, err)
			})
		}
		t.Run("torn_16", func(t *testing.T) {
			prefix := f.seedPrefix(t, 15)
			event := f.events[15]
			line := progressTestLine(event)
			f.seed(t, event, line, true)
			repairSeed(t, f.cell, prefix+line[:len(line)/2])
			want := f.want
			want.Count = 15
			got, err := read(t, port.Subject{})
			assertCommandSwitch(t, got, want, err)
		})
		t.Run("missing_fence_orphan_proof_17", func(t *testing.T) {
			f.seedPrefix(t, 16)
			updateHoldCheck(t, os.Remove(f.cell.path("journal", "maintenance.json")))
			event := f.events[16]
			f.seed(t, event, progressTestLine(event), false)
			want := f.want
			want.Count, want.Binding, want.Later = 16, binding, true
			got, err := read(t, port.Subject{})
			assertCommandSwitch(t, got, want, err)
		})
		t.Run("missing_target_directory", func(t *testing.T) {
			f.seedPrefix(t, 16)
			path := f.cell.path("payload", f.want.Target)
			parked := path + ".aside"
			updateHoldCheck(t, os.Rename(path, parked))
			t.Cleanup(func() { updateHoldCheck(t, os.Rename(parked, path)) })
			want := f.want
			want.Count, want.Binding = 16, binding
			got, err := read(t, port.Subject{})
			assertCommandSwitch(t, got, want, err)
		})
		for _, row := range []struct {
			name    string
			subject port.Subject
			wantErr bool
		}{
			{"matching_subject", f.want.Subject, false},
			{"different_operation", port.Subject{ID: "update_different", Generation: f.want.Subject.Generation}, true},
			{"different_generation", port.Subject{ID: f.want.Subject.ID, Generation: f.want.Subject.Generation + 1}, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				f.seedPrefix(t, 0)
				got, err := read(t, row.subject)
				if row.wantErr {
					if err != errUpdatePartialState || got != (port.Switch{}) {
						t.Fatal("switch read accepted a foreign subject or returned evidence on refusal")
					}
					return
				}
				assertCommandSwitch(t, got, f.want, err)
			})
		}
		for _, name := range []string{"journal-before.json", "plan.json"} {
			t.Run("damaged_"+name, func(t *testing.T) {
				f.seedPrefix(t, 0)
				path := filepath.Join(f.dir, name)
				original, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, original, 0o600)) })
				damaged := append([]byte(nil), original...)
				damaged[0] = ' '
				updateHoldCheck(t, os.WriteFile(path, damaged, 0o600))
				if got, err := read(t, port.Subject{}); err == nil || got != (port.Switch{}) {
					t.Fatal("damaged switch record supplied evidence")
				}
			})
		}
		t.Run("without_open_update", func(t *testing.T) {
			f.seedPrefix(t, 0)
			repairSeed(t, f.cell, "")
			if got, err := read(t, port.Subject{}); err != errUpdatePartialState || got != (port.Switch{}) {
				t.Fatal("switch reader returned evidence without an open update")
			}
		})
		return nil
	}))
}

func assertCommandSwitch(t *testing.T, got, want port.Switch, err error) {
	t.Helper()
	updateHoldCheck(t, err)
	if got.Count != want.Count || got.Later != want.Later {
		t.Fatalf("switch count and later = %d, %t, want %d, %t", got.Count, got.Later, want.Count, want.Later)
	}
	if got.Binding != want.Binding {
		t.Fatal("switch did not preserve the binding from complete event 16")
	}
	if got != want {
		t.Fatal("switch did not preserve the subject, saved journal, generations, target anchor, signed member or revision limit")
	}
}

func TestUpdateSwitchLater(t *testing.T) {
	for _, name := range []string{"empty", "event-17.json", "proof-17.json", "terminal.json", "abort.json", "dispose.json", "disposed.json", "dangling_name", "non_directory"} {
		t.Run(name, func(t *testing.T) {
			cell := &Cell{cfg: Config{Root: filepath.Join(t.TempDir(), "operation")}}
			dir := cell.cfg.Root
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			switch name {
			case "empty":
			case "dangling_name":
				updateHoldCheck(t, os.Symlink("missing", filepath.Join(dir, "event-17.json")))
			case "non_directory":
				file := filepath.Join(dir, "regular")
				updateHoldCheck(t, os.WriteFile(file, nil, 0o600))
				dir = filepath.Join(file, "operation")
			default:
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			before := updateHoldTree(t, cell)
			syncs := countUpdateRecoverySyncs(t, nil)
			if got, want := updateSwitchLater(dir), name != "empty"; got != want {
				t.Errorf("later = %t, want %t", got, want)
			}
			updateHoldUnchanged(t, cell, before)
			if *syncs != (updateRecoverySyncCount{}) {
				t.Error("later-name observation made a sync call")
			}
		})
	}
}
