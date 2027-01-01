//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/bridge"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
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
	// A first update carries on from the installed data, as the evidence checks.
	input.Initial.Lineage, input.Initial.Data = update.FirstReference(installation, source, plan.SourceReceipt)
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
	readWithoutEffect := func(t *testing.T, scope *updateCommandScope, subject port.Subject) (port.Switch, error) {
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
	updateHoldCheck(t, trust.WithUpdateSession(ctx, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		scope := updateCommandScope{store: &store, ctx: ctx}
		read := func(t *testing.T, subject port.Subject) (port.Switch, error) {
			t.Helper()
			return readWithoutEffect(t, &scope, subject)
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
					if !errors.Is(err, errUpdatePartialState) || got != (port.Switch{}) {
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
			got, err := read(t, port.Subject{})
			switchTestRefused(t, got, err, update.ReasonRecordsNotReadable, errUpdatePartialState)
		})
		return nil
	}))
	t.Run("starting_count_16", func(t *testing.T) {
		f.seedPrefix(t, 16)
		store, _ := startingUpdateTestStore(t, f.updateStore, nil, false)
		scope := updateCommandScope{store: &store, ctx: t.Context()}
		want := f.want
		want.Count, want.Binding = 16, binding
		got, err := readWithoutEffect(t, &scope, port.Subject{})
		if err != nil {
			t.Fatalf("starting switch reader refused the bound image: %v", err)
		}
		assertCommandSwitch(t, got, want, err)
	})
}

func TestReadCommandSwitchClosedPair(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	store := bindStoppedUpdateStore(t, f.updateStore)
	scope := updateCommandScope{store: &store, ctx: t.Context()}
	updateHoldCheck(t, f.hold.Close())
	got, err := scope.readCommandSwitch(t.Context(), port.Subject{})
	switchTestRefused(t, got, err, update.ReasonLockLost, errUpdateStoreScope)
}

func TestReadCommandSwitchClosedUpdate(t *testing.T) {
	for _, row := range []struct {
		direction string
		events    int
	}{
		{updateTerminalCommitted, 18},
		{updateTerminalAborted, 16},
	} {
		t.Run(row.direction, func(t *testing.T) {
			f := newCommandSwitchTestFixture(t)
			f.seedIntent(t)
			f.seedPrefix(t, row.events)
			scope := normalizeTestScope(t, f.updateStore)
			open, err := scope.readCommandSwitch(t.Context(), f.want.Subject)
			updateHoldCheck(t, err)
			if open.Count != uint64(row.events) || !open.Binding.ValidHealth() {
				t.Fatal("open switch fixture did not supply the expected progress")
			}
			var removal updateTerminalRemoval
			for _, want := range []updateTerminalStep{updateTerminalWritten, updateTerminalFenceRemoved, updateTerminalClosed} {
				got, err := scope.store.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
					updateSettled{operationID: f.preparation.OperationID}, row.direction, &removal)
				if err != nil || got != want {
					t.Fatalf("closing step = %v with %v, want %v", got, err, want)
				}
			}
			closed := open.Subject
			closed.Generation = 0
			want := open
			want.Subject, want.Later = closed, true
			read := func(t *testing.T, subject port.Subject) (port.Switch, error) {
				t.Helper()
				before := updateHoldTree(t, f.cell)
				syncs := countUpdateRecoverySyncs(t, nil)
				got, err := scope.readCommandSwitch(t.Context(), subject)
				updateHoldUnchanged(t, f.cell, before)
				if *syncs != (updateRecoverySyncCount{}) {
					t.Error("closed switch reading made a sync")
				}
				return got, err
			}
			t.Run("closed", func(t *testing.T) {
				got, err := read(t, closed)
				assertCommandSwitch(t, got, want, err)
			})
			for _, wrong := range []struct {
				name    string
				subject port.Subject
			}{
				{"other_operation", port.Subject{ID: "update_different"}},
				{"preparation_generation", open.Subject},
				{"zero_subject", port.Subject{}},
			} {
				t.Run(wrong.name, func(t *testing.T) {
					got, err := read(t, wrong.subject)
					switchTestRefused(t, got, err, update.ReasonRecordsNotReadable, errUpdatePartialState)
				})
			}
			t.Run("ordinary_work_changed_owner", func(t *testing.T) {
				updateHoldCheck(t, f.hold.Close())
				f.editManifest(t, func(m *Manifest) { m.CreatedAt = m.CreatedAt.Add(time.Second) })
				scope = normalizeTestScope(t, openUpdateStoreFixture(t, f.cell))
				if scope.store.owner == f.preparation.Owner.Evidence() {
					t.Fatal("fixture did not change the owner's evidence")
				}
				got, err := read(t, closed)
				assertCommandSwitch(t, got, want, err)
			})
		})
	}
}

func switchTestRefused(t *testing.T, got port.Switch, err error, reason update.ResultReason, cause error) {
	t.Helper()
	var refusal *update.Refusal
	if !errors.As(err, &refusal) || refusal.Token != update.ResultUnfinished || refusal.Reason != reason {
		t.Fatalf("switch refusal = %v, want unfinished with %s", err, reason)
	}
	if !errors.Is(err, cause) || got != (port.Switch{}) {
		t.Fatal("switch refusal lost its cause or returned evidence")
	}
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

type discardTestFixture struct {
	cell     *Cell
	switchAt port.Switch
	image    trust.HandoffJournal
	request  run.DiscardRequest
}

func newDiscardTestFixture(t *testing.T, state string) discardTestFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	const installation = "lc_abcdefghijklmnop"
	c := newCommandUpdateTestCell(t, installation)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	source, target := stageUpdateSwitchGenerations(t, c.cfg.Root, clock)
	before, err := trust.InspectHandoff(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	subject := port.Subject{ID: "update_discard_a", Generation: 7}
	anchor := before.Generations[target].StagingAnchor
	_, member := commandSwitchTestGeneration(t, c.cfg.Root, target)
	binding := update.Binding{
		Intent: update.Digest([]byte("discard test intent")), Installation: installation, Operation: subject.ID,
		Generation: uint64(subject.Generation), CandidateData: update.Digest([]byte("discard test candidate")),
		HealthLink: update.Digest([]byte("discard test link")), HealthRevision: 16, HealthProof: update.Digest([]byte("discard test proof")),
	}
	count := uint64(16)
	if state == "old" {
		// The named target has no journal row. The signed member and anchor
		// still belong to the candidate supplied by the plan.
		target = "stable-999-0000000000000000"
		count = 9
		binding = update.Binding{}
	}
	saved, err := os.ReadFile(c.path("payload", "handoff.json"))
	updateHoldCheck(t, err)
	f := discardTestFixture{
		cell: c, image: before,
		switchAt: port.Switch{
			Subject: subject, Before: string(saved), Source: source, Target: target,
			Document: anchor.Document, Installed: anchor.Installed, Member: member,
			Limit: before.Revision + 3, Count: count, Binding: binding,
		},
		request: run.DiscardRequest{Operation: subject.ID, Confirmation: "discard-pending-update"},
	}
	if state == "old" || state == "staged" {
		return f
	}
	predecessor := trust.HandoffPredecessor{Generation: source, Revision: before.Generations[source].Revision}
	commitment := update.BindingCommitment(binding)
	f.image, err = trust.HandoffUpdateIntent(before, predecessor, target, commitment)
	updateHoldCheck(t, err)
	f.image = switchTestImage(t, c, state, f.image, predecessor, f.switchAt)
	raw, err := trust.HandoffCanonical(f.image)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.journalPath(), []byte(raw), 0o600))
	return f
}

// switchTestImage takes the bound intent to the image that a row needs.
func switchTestImage(t *testing.T, c *Cell, state string, image trust.HandoffJournal, predecessor trust.HandoffPredecessor, seen port.Switch) trust.HandoffJournal {
	t.Helper()
	commitment := update.BindingCommitment(seen.Binding)
	var err error
	switch state {
	case "activating":
	case "faulted":
		image, err = trust.HandoffUpdateFault(image, predecessor, seen.Target, commitment)
	case "activated":
		member := seen.Member
		host := c.path("payload", seen.Target, member.Role, filepath.FromSlash(member.Path))
		info, statErr := os.Stat(host)
		updateHoldCheck(t, statErr)
		stat := info.Sys().(*syscall.Stat_t)
		receipt := trust.ActivationReceipt{
			Version: 1, Generation: seen.Target, Host: host, ActivatedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			Identity: trust.HostIdentity{Device: stat.Dev, Inode: stat.Ino, Size: info.Size(), Digest: member.Digest},
		}
		signed := trust.HandoffHostMember{
			Generation: seen.Target, Document: seen.Document, Path: member.Path,
			Role: member.Role, Size: member.Size, Digest: member.Digest,
		}
		image, err = trust.HandoffUpdateCommit(image, predecessor, seen.Target, commitment, c.cfg.Root, receipt, signed)
	default:
		t.Fatal("unknown discard fixture image")
	}
	updateHoldCheck(t, err)
	return image
}

func (f discardTestFixture) journalPath() string { return f.cell.path("payload", "handoff.json") }

func (f discardTestFixture) journalBytes(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.journalPath())
	updateHoldCheck(t, err)
	return string(data)
}

func (f discardTestFixture) faultedBytes(t *testing.T) string {
	t.Helper()
	want := f.image
	want.Generations = maps.Clone(f.image.Generations)
	want.Revision++
	row := want.Generations[f.switchAt.Target]
	row.State = "faulted"
	want.Generations[f.switchAt.Target] = row
	raw, err := trust.HandoffCanonical(want)
	updateHoldCheck(t, err)
	return raw
}

func (f discardTestFixture) opening() port.Opening {
	return port.Opening{
		Subject: f.switchAt.Subject, Mark: update.NextAbsent, Operation: update.NextOpen,
		Prefix: update.NextExact, Suffix: update.NextAbsent, Fence: update.NextFenceExact,
	}
}

type discardTestCalls struct {
	trace      []string
	normalized []port.Subject
	read       []port.Subject
}

func (c *discardTestCalls) local(operation context.Context, t *testing.T, f discardTestFixture) port.Local {
	t.Helper()
	var local port.Local
	local.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
		if ctx != operation {
			t.Fatal("Normalize did not receive OPERATION")
		}
		c.trace = append(c.trace, "Normalize")
		c.normalized = append(c.normalized, subject)
		return f.opening(), nil
	}
	local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
		if ctx != operation {
			t.Fatal("ReadSwitch did not receive OPERATION")
		}
		c.trace = append(c.trace, "ReadSwitch")
		c.read = append(c.read, subject)
		return f.switchAt, nil
	}
	return local
}

func (c *discardTestCalls) wrap(session trust.UpdateSession) trust.UpdateSession {
	wrapped := session
	wrapped.Observe = func() (trust.UpdateObservation, error) {
		c.trace = append(c.trace, "Observe")
		return session.Observe()
	}
	wrapped.SettleHandoff = func(o trust.UpdateObservation) trust.UpdateHandoffSettlement {
		c.trace = append(c.trace, "SettleHandoff")
		return session.SettleHandoff(o)
	}
	wrapped.FaultBound = func(o trust.UpdateObservation, source trust.HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent) (trust.UpdateSwitchResult, error) {
		c.trace = append(c.trace, "FaultBound")
		return session.FaultBound(o, source, target, operation, binding, consent)
	}
	return wrapped
}

func (c *discardTestCalls) wantTrace(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(c.trace, want) {
		t.Fatalf("discard calls = %v, want %v", c.trace, want)
	}
}

func discardTestRefusal(t *testing.T, err error, reason update.DiscardConsentReason, admission update.DiscardAdmission) {
	t.Helper()
	value := reflect.ValueOf(err)
	if value.Kind() != reflect.Struct || value.Type().Name() != "discardRefusal" {
		t.Fatalf("discard refusal error = %v, want the normalization refusal type", err)
	}
	if value.FieldByName("reason").Uint() != uint64(reason) || value.FieldByName("admission").Uint() != uint64(admission) {
		t.Errorf("discard refusal reason/admission = %d/%d, want %d/%d",
			value.FieldByName("reason").Uint(), value.FieldByName("admission").Uint(), reason, admission)
	}
}

func discardTestUnproved(t *testing.T, err error) {
	t.Helper()
	if err == nil || err.Error() != "update discard evidence is unproved" {
		t.Fatalf("discard evidence error = %v, want the fixed unproved error", err)
	}
}

func TestDiscardRefusals(t *testing.T) {
	for _, row := range []struct {
		name, image string
		changeWords func(*run.DiscardRequest)
		reason      update.DiscardConsentReason
		admission   update.DiscardAdmission
		read        bool
	}{
		{"confirmation", "activating", func(r *run.DiscardRequest) { r.Confirmation += " " }, update.DiscardConfirmRequired, update.DiscardAdmissionNoConsent, false},
		{"operation", "activating", func(r *run.DiscardRequest) { r.Operation = "update_discard_b" }, update.DiscardOperationRequired, update.DiscardAdmissionNoConsent, false},
		{"old", "old", nil, update.DiscardConsentGranted, update.DiscardNothingToDiscard, true},
		{"staged", "staged", nil, update.DiscardConsentGranted, update.DiscardNothingToDiscard, true},
		{"faulted_same_words_again", "faulted", nil, update.DiscardConsentGranted, update.DiscardNothingToDiscard, true},
		{"committed", "activated", nil, update.DiscardConsentGranted, update.DiscardAlreadyCommitted, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, row.image)
			if row.changeWords != nil {
				row.changeWords(&f.request)
			}
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local := calls.local(operation, t, f)
				before := updateHoldTree(t, f.cell)
				result, err := run.Discard(t.Context(), operation, local, calls.wrap(session), f.request)
				discardTestRefusal(t, err, row.reason, row.admission)
				if result.Read != update.DiscardReadUnknown {
					t.Fatal("refusal claimed a discard readback")
				}
				if row.read {
					calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch")
				} else {
					calls.wantTrace(t, "Normalize")
				}
				if !slices.Equal(calls.normalized, []port.Subject{{}}) {
					t.Fatal("refusal attempted to normalize the authenticated subject")
				}
				updateHoldUnchanged(t, f.cell, before)
				return nil
			}))
		})
	}
}

func TestDiscardPublishesBoundFault(t *testing.T) {
	for _, name := range []string{"present_target", "missing_target"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activating")
			marker, pair := commandUpdateTestHolds(t, f.cell)
			if name == "missing_target" {
				target := f.cell.path("payload", f.switchAt.Target)
				updateHoldCheck(t, os.Rename(target, target+".aside"))
				t.Cleanup(func() { updateHoldCheck(t, os.Rename(target+".aside", target)) })
			}
			operation := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local := calls.local(operation, t, f)
				result, err := run.Discard(t.Context(), operation, local, calls.wrap(session), f.request)
				updateHoldCheck(t, err)
				calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "FaultBound", "SettleHandoff")
				wantSubjects := []port.Subject{{}, f.switchAt.Subject}
				if !slices.Equal(calls.normalized, wantSubjects) || !slices.Equal(calls.read, wantSubjects) {
					t.Error("discard did not pass the authenticated subject to the second normalization and switch reading")
				}
				if result.Opening != f.opening() || result.Switch != f.switchAt {
					t.Error("discard did not keep the final opening and switch evidence")
				}
				if result.Publication.Outcome != trust.UpdateSwitchReplaced || result.Read != update.DiscardReadHappened {
					t.Fatal("bound fault was not proved")
				}
				requireDiscardTestSettlement(t, result, f.faultedBytes(t))
				if got := f.journalBytes(t); got != f.faultedBytes(t) {
					t.Fatal("fault changed more than the target state and journal revision")
				}
				return nil
			}))
		})
	}
}

func requireDiscardTestSettlement(t *testing.T, result run.DiscardResult, want string) {
	t.Helper()
	journal, good := result.Observed.SettledHandoff(result.Settled)
	if !good {
		t.Fatal("discard did not keep evidence of the settled observation")
	}
	got, err := trust.HandoffCanonical(journal)
	updateHoldCheck(t, err)
	if got != want {
		t.Fatal("discard kept a settlement for the wrong journal")
	}
}

func TestDiscardChecksFinalOpening(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*port.Opening)
	}{
		{"mark", func(o *port.Opening) { o.Mark = update.NextExact }},
		{"operation", func(o *port.Opening) { o.Operation = update.NextForeign }},
		{"prefix", func(o *port.Opening) { o.Prefix = update.NextPending }},
		{"suffix", func(o *port.Opening) { o.Suffix = update.NextExact }},
		{"fence", func(o *port.Opening) { o.Fence = update.NextFenceForeign }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activating")
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local := calls.local(operation, t, f)
				normalize := local.Normalize
				local.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
					opening, err := normalize(ctx, subject)
					if subject != (port.Subject{}) {
						row.change(&opening)
					}
					return opening, err
				}
				before := f.journalBytes(t)
				_, err := run.Discard(t.Context(), operation, local, calls.wrap(session), f.request)
				discardTestUnproved(t, err)
				calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize")
				if got := f.journalBytes(t); got != before {
					t.Fatal("a held opening allowed a replacement")
				}
				return nil
			}))
		})
	}
}

func TestDiscardRechecksSettlementAndEvidence(t *testing.T) {
	for _, name := range []string{"settlement", "later_record", "source"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activating")
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local, wrapped := calls.local(operation, t, f), calls.wrap(session)
				var sourceErr error
				switch name {
				case "settlement":
					settle := wrapped.SettleHandoff
					wrapped.SettleHandoff = func(observed trust.UpdateObservation) trust.UpdateHandoffSettlement {
						settled := settle(observed)
						if _, ok := observed.SettledHandoff(settled); !ok {
							t.Fatal("fixture did not really settle the activating journal")
						}
						return trust.UpdateHandoffSettlement{}
					}
				case "later_record":
					read := local.ReadSwitch
					local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
						seen, err := read(ctx, subject)
						if len(calls.read) == 2 {
							seen.Later = true
						}
						return seen, err
					}
				case "source":
					empty := t.TempDir()
					_, sourceErr = trust.LoadGeneration(empty, f.switchAt.Source)
					if sourceErr == nil {
						t.Fatal("fixture unexpectedly supplied a source generation")
					}
					observe := wrapped.Observe
					wrapped.Observe = func() (trust.UpdateObservation, error) {
						observed, err := observe()
						if len(calls.normalized) == 2 {
							observed.Root = empty
						}
						return observed, err
					}
				}
				before := f.journalBytes(t)
				_, err := run.Discard(t.Context(), operation, local, wrapped, f.request)
				switch name {
				case "settlement":
					discardTestUnproved(t, err)
					calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize", "Observe", "SettleHandoff")
				case "later_record":
					discardTestRefusal(t, err, update.DiscardConsentGranted, update.DiscardAdmissionUnknown)
					calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize", "Observe", "SettleHandoff", "ReadSwitch")
				case "source":
					if err != sourceErr {
						t.Fatalf("missing source returned %v, want %v", err, sourceErr)
					}
				}
				if slices.Contains(calls.trace, "FaultBound") || f.journalBytes(t) != before {
					t.Fatal("failed second check allowed a bound fault")
				}
				return nil
			}))
		})
	}
}

func TestDiscardWorkCancellation(t *testing.T) {
	for _, name := range []string{"before_fault", "during_fault"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activating")
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation, endOperation := context.WithCancel(t.Context())
			defer endOperation()
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local, wrapped := calls.local(operation, t, f), calls.wrap(session)
				read := local.ReadSwitch
				local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
					seen, err := read(ctx, subject)
					if name == "before_fault" && len(calls.read) == 2 {
						cancel()
					}
					return seen, err
				}
				fault := wrapped.FaultBound
				wrapped.FaultBound = func(o trust.UpdateObservation, source trust.HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent) (trust.UpdateSwitchResult, error) {
					if name == "during_fault" {
						cancel()
					}
					return fault(o, source, target, operation, binding, consent)
				}
				before := f.journalBytes(t)
				result, err := run.Discard(work, operation, local, wrapped, f.request)
				if name == "before_fault" {
					if err != context.Canceled || slices.Contains(calls.trace, "FaultBound") || f.journalBytes(t) != before {
						t.Fatal("work cancellation before the fault did not prevent publication")
					}
				} else {
					updateHoldCheck(t, err)
					if work.Err() != context.Canceled || result.Read != update.DiscardReadHappened || f.journalBytes(t) != f.faultedBytes(t) {
						t.Fatal("work cancellation inside the fault lost the proved publication")
					}
				}
				return nil
			}))
		})
	}
}

func TestDiscardPublicationJudgment(t *testing.T) {
	first := errors.New("test publication error")
	second := errors.New("test observation error")
	for _, row := range []struct {
		name               string
		outcome            trust.UpdateSwitchOutcome
		first, second      error
		wantRead           update.DiscardReadback
		wantErr            error
		publish, omitAfter bool
	}{
		{"replaced_with_activating_image", trust.UpdateSwitchReplaced, nil, nil, update.DiscardReadStillBound, nil, false, false},
		{"not_replaced", trust.UpdateSwitchNotReplaced, first, nil, update.DiscardReadStillBound, first, false, false},
		{"not_replaced_empty_observation", trust.UpdateSwitchNotReplaced, first, nil, update.DiscardReadUnknown, first, false, true},
		{"unproved_first_error", trust.UpdateSwitchUnproved, first, second, update.DiscardReadUnknown, first, true, false},
		{"unproved_second_error", trust.UpdateSwitchUnproved, nil, second, update.DiscardReadUnknown, second, true, false},
		{"unproved_no_error", trust.UpdateSwitchUnproved, nil, nil, update.DiscardReadUnknown, nil, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activating")
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local, wrapped := calls.local(operation, t, f), calls.wrap(session)
				wrapped.FaultBound = func(o trust.UpdateObservation, source trust.HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent) (trust.UpdateSwitchResult, error) {
					calls.trace = append(calls.trace, "FaultBound")
					publication := trust.UpdateSwitchResult{After: o}
					if row.publish {
						var err error
						publication, err = session.FaultBound(o, source, target, operation, binding, consent)
						updateHoldCheck(t, err)
						if publication.Outcome != trust.UpdateSwitchReplaced {
							t.Fatal("fixture did not write a real bound fault")
						}
					}
					if row.omitAfter {
						publication.After = trust.UpdateObservation{}
					}
					publication.Outcome, publication.Publication.FirstError = row.outcome, row.first
					return publication, row.second
				}
				before := f.journalBytes(t)
				result, err := run.Discard(t.Context(), operation, local, wrapped, f.request)
				if row.wantErr == nil {
					discardTestUnproved(t, err)
				} else if err != row.wantErr {
					t.Fatalf("discard error = %v, want %v", err, row.wantErr)
				}
				calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "FaultBound")
				if result.Read != row.wantRead || result.Publication.Outcome != row.outcome || result.Consent == (update.DiscardConsent{}) {
					t.Errorf("discard readback/outcome = %d/%d, want %d/%d with retained consent", result.Read, result.Publication.Outcome, row.wantRead, row.outcome)
				}
				if row.publish {
					before = f.faultedBytes(t)
				}
				if f.journalBytes(t) != before {
					t.Fatal("fixture did not leave the expected journal on disk")
				}
				return nil
			}))
		})
	}
}

func TestDiscardKeepsProvedFaultWhenSettlementFails(t *testing.T) {
	f := newDiscardTestFixture(t, "activating")
	marker, pair := commandUpdateTestHolds(t, f.cell)
	operation := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		var calls discardTestCalls
		local, wrapped := calls.local(operation, t, f), calls.wrap(session)
		settle := wrapped.SettleHandoff
		wrapped.SettleHandoff = func(o trust.UpdateObservation) trust.UpdateHandoffSettlement {
			if slices.Contains(calls.trace, "FaultBound") {
				calls.trace = append(calls.trace, "SettleHandoff")
				return trust.UpdateHandoffSettlement{}
			}
			return settle(o)
		}
		result, err := run.Discard(t.Context(), operation, local, wrapped, f.request)
		discardTestUnproved(t, err)
		calls.wantTrace(t, "Normalize", "Observe", "ReadSwitch", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "FaultBound", "SettleHandoff")
		if result.Read != update.DiscardReadHappened || f.journalBytes(t) != f.faultedBytes(t) {
			t.Fatal("failed settlement erased a proved fault")
		}
		return nil
	}))
}

type discardTestCutPair struct {
	*UpdateHold
	beforeCheck func() error
}

func (p discardTestCutPair) RevalidatePair(ctx context.Context, root string) error {
	if err := p.beforeCheck(); err != nil {
		return err
	}
	return p.UpdateHold.RevalidatePair(ctx, root)
}

func (f discardTestFixture) publishAtCut(t *testing.T, beforeCheck func() error) (run.DiscardResult, error, error) {
	t.Helper()
	marker, pair := commandUpdateTestHolds(t, f.cell)
	operation := t.Context()
	var result run.DiscardResult
	var discardErr error
	sessionErr := trust.WithUpdateSession(operation, marker, discardTestCutPair{pair, beforeCheck}, marker.ID(),
		func(session trust.UpdateSession, _ trust.TrustState) error {
			var calls discardTestCalls
			result, discardErr = run.Discard(t.Context(), operation, calls.local(operation, t, f), calls.wrap(session), f.request)
			return nil
		})
	updateHoldCheck(t, pair.Close())
	updateHoldCheck(t, marker.Close())
	return result, discardErr, sessionErr
}

func TestReadDiscardedAfterUnprovedPublication(t *testing.T) {
	t.Run("faulted_bytes", func(t *testing.T) {
		f := newDiscardTestFixture(t, "activating")
		want := f.faultedBytes(t)
		cut := errors.New("test interruption before payload directory sync")
		reached := false
		result, discardErr, sessionErr := f.publishAtCut(t, func() error {
			if !reached && f.journalBytes(t) == want {
				reached = true
				return cut
			}
			return nil
		})
		stages := result.Publication.Publication.Stages
		if !reached || discardErr != cut || sessionErr != cut || f.journalBytes(t) != want ||
			result.Publication.Outcome != trust.UpdateSwitchUnproved || result.Read != update.DiscardReadUnknown ||
			!stages.Renamed || !stages.ParentOpened || stages.ParentSynced {
			t.Fatal("fixture did not leave a renamed, unproved fault before the payload directory sync")
		}
		checkDiscardLaterHolder(t, f, result.Consent, update.DiscardReadHappened, want)
	})
	t.Run("activating_bytes", func(t *testing.T) {
		calibration := newDiscardTestFixture(t, "activating")
		last := 0
		result, discardErr, sessionErr := calibration.publishAtCut(t, func() error {
			if discardTestPending(t, calibration) {
				last++
			}
			return nil
		})
		updateHoldCheck(t, discardErr)
		updateHoldCheck(t, sessionErr)
		if last == 0 || result.Read != update.DiscardReadHappened {
			t.Fatal("calibration did not find a pending publication")
		}
		f := newDiscardTestFixture(t, "activating")
		old := f.journalBytes(t)
		checks := 0
		result, discardErr, sessionErr = f.publishAtCut(t, func() error {
			if discardTestPending(t, f) {
				checks++
				if checks == last {
					return os.Remove(f.cell.path("payload", ".handoff.json.pending"))
				}
			}
			return nil
		})
		updateHoldCheck(t, sessionErr)
		stages := result.Publication.Publication.Stages
		if checks != last || discardErr == nil || result.Publication.Outcome != trust.UpdateSwitchUnproved ||
			result.Read != update.DiscardReadUnknown || !stages.RenameTried || stages.Renamed || f.journalBytes(t) != old {
			t.Fatal("fixture did not leave the old bytes after an attempted, unproved rename")
		}
		checkDiscardLaterHolder(t, f, result.Consent, update.DiscardReadStillBound, old)
	})
}

func discardTestPending(t *testing.T, f discardTestFixture) bool {
	t.Helper()
	_, err := os.Lstat(f.cell.path("payload", ".handoff.json.pending"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	updateHoldCheck(t, err)
	return true
}

func checkDiscardLaterHolder(t *testing.T, f discardTestFixture, consent update.DiscardConsent, wantRead update.DiscardReadback, wantJournal string) {
	t.Helper()
	marker, pair := commandUpdateTestHolds(t, f.cell)
	operation := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		before := updateHoldTree(t, f.cell)
		for range 2 {
			var calls discardTestCalls
			result, err := run.ReadDiscarded(operation, calls.local(operation, t, f), calls.wrap(session), consent)
			updateHoldCheck(t, err)
			if result.Read != wantRead || result.Consent != consent {
				t.Fatalf("later holder readback = %d, want %d with the same consent", result.Read, wantRead)
			}
			requireDiscardTestSettlement(t, result, wantJournal)
			calls.wantTrace(t, "Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch")
		}
		updateHoldUnchanged(t, f.cell, before)
		return nil
	}))
}

func TestReadDiscardedChecksOpeningAndSettlement(t *testing.T) {
	for _, row := range []struct {
		name, image string
		want        update.DiscardReadback
		wantErr     bool
	}{
		{"empty_settlement", "faulted", update.DiscardReadUnknown, true},
		{"foreign_consent", "faulted", update.DiscardReadUnknown, false},
		{"committed", "activated", update.DiscardReadUnknown, false},
		{"no_open_update", "faulted", update.DiscardReadUnknown, true},
		{"torn_prefix", "faulted", update.DiscardReadHappened, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, row.image)
			marker, pair := commandUpdateTestHolds(t, f.cell)
			operation := t.Context()
			consentOperation := update.DiscardOperation(f.switchAt.Subject)
			if row.name == "foreign_consent" {
				consentOperation.ID = "update_discard_b"
			}
			consent, reason := update.ConsentToDiscard(consentOperation.ID, f.request.Confirmation, consentOperation)
			if reason != update.DiscardConsentGranted {
				t.Fatal("fixture failed to acquire consent")
			}
			updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				var calls discardTestCalls
				local, wrapped := calls.local(operation, t, f), calls.wrap(session)
				switch row.name {
				case "empty_settlement":
					settle := wrapped.SettleHandoff
					wrapped.SettleHandoff = func(observed trust.UpdateObservation) trust.UpdateHandoffSettlement {
						settled := settle(observed)
						if _, good := observed.SettledHandoff(settled); !good {
							t.Fatal("fixture did not really settle the faulted journal")
						}
						return trust.UpdateHandoffSettlement{}
					}
				case "no_open_update", "torn_prefix":
					normalize := local.Normalize
					local.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
						opening, err := normalize(ctx, subject)
						if row.name == "no_open_update" {
							return port.Opening{Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceAbsent}, err
						}
						if len(calls.normalized) <= 2 {
							opening.Prefix = update.NextPending
							opening.Changed = subject != (port.Subject{})
						}
						return opening, err
					}
				}
				before := updateHoldTree(t, f.cell)
				result, err := run.ReadDiscarded(operation, local, wrapped, consent)
				if row.wantErr {
					discardTestUnproved(t, err)
				} else {
					updateHoldCheck(t, err)
				}
				if result.Read != row.want || slices.Contains(calls.trace, "FaultBound") {
					t.Fatalf("later readback = %d, want %d without a publication", result.Read, row.want)
				}
				if row.name == "torn_prefix" {
					if !slices.Equal(calls.normalized, []port.Subject{{}, f.switchAt.Subject, f.switchAt.Subject}) {
						t.Fatal("later holder missed the torn-prefix settlement for the authenticated subject")
					}
					calls.wantTrace(t, "Normalize", "Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch")
				}
				if row.name == "no_open_update" {
					calls.wantTrace(t, "Normalize")
				}
				updateHoldUnchanged(t, f.cell, before)
				return nil
			}))
		})
	}
}

func TestDiscardWithCommandSwitch(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	f.seedIntent(t)
	fence := f.cell.path("journal", "maintenance.json")
	updateHoldCheck(t, os.Remove(fence))
	operation := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(operation, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		scope := updateCommandScope{store: &store, ctx: operation}
		var local port.Local
		local.Normalize, local.ReadSwitch = scope.normalizeCommandOpening, scope.readCommandSwitch
		request := run.DiscardRequest{Operation: f.want.Subject.ID, Confirmation: "discard-pending-update"}
		result, err := run.Discard(t.Context(), operation, local, session, request)
		updateHoldCheck(t, err)
		if result.Read != update.DiscardReadHappened || result.Opening.Fence != update.NextFenceExact {
			t.Fatal("discard did not restore the missing fence and prove the fault")
		}
		raw, err := os.ReadFile(fence)
		updateHoldCheck(t, err)
		if string(raw) != string(updateMaintenanceBytes(f.preparation.Fence)) {
			t.Fatal("discard did not restore the exact operation fence")
		}
		journal, good := result.Observed.SettledHandoff(result.Settled)
		if !good || journal.Generations[f.want.Target].State != "faulted" || journal.Revision != f.journal.Revision+2 {
			t.Fatal("discard and the real switch reading did not preserve a proved fault")
		}
		return nil
	}))
}

// The passive answer over signed generations, the store and sixteen events. It is
// given beside every hold of the fixture, and it takes, syncs and changes nothing.
func TestReadStatusWithCommandSwitch(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	binding := f.seedIntent(t)
	journalPath := f.cell.path("payload", "handoff.json")
	predecessor := trust.HandoffPredecessor{Generation: f.want.Source, Revision: f.journal.Generations[f.want.Source].Revision}
	commitment := update.BindingCommitment(binding)
	intent, err := trust.HandoffUpdateIntent(f.journal, predecessor, f.want.Target, commitment)
	updateHoldCheck(t, err)
	faulted, err := trust.HandoffUpdateFault(intent, predecessor, f.want.Target, commitment)
	updateHoldCheck(t, err)
	member := f.want.Member
	host := f.cell.path("payload", f.want.Target, member.Role, filepath.FromSlash(member.Path))
	info, err := os.Stat(host)
	updateHoldCheck(t, err)
	stat := info.Sys().(*syscall.Stat_t)
	committed, err := trust.HandoffUpdateCommit(intent, predecessor, f.want.Target, commitment, f.cell.cfg.Root, trust.ActivationReceipt{
		Version: 1, Generation: f.want.Target, Host: host, ActivatedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		Identity: trust.HostIdentity{Device: stat.Dev, Inode: stat.Ino, Size: info.Size(), Digest: member.Digest},
	}, trust.HandoffHostMember{
		Generation: f.want.Target, Document: f.want.Document, Path: member.Path, Role: member.Role, Size: member.Size, Digest: member.Digest,
	})
	updateHoldCheck(t, err)
	installed, _ := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.want.Source)
	release, _ := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.want.Target)
	if installed.Tag == "" || release.Tag == "" || installed.Tag == release.Tag {
		t.Fatal("the fixture needs two releases with two tags")
	}
	for _, row := range []struct {
		name   string
		image  trust.HandoffJournal
		phase  update.StatusPhase
		token  update.ResultToken
		reason update.ResultReason
	}{
		{"activating", intent, update.StatusHeld, update.ResultHeld, update.ReasonActivationPending},
		{"faulted", faulted, update.StatusDiscarded, update.ResultNotUpdatedNotReady, update.ReasonDiscarded},
		{"activated", committed, update.StatusCommitted, update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw, err := trust.HandoffCanonical(row.image)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(journalPath, []byte(raw), 0o600))
			before := updateHoldTree(t, f.cell)
			syncs := countUpdateRecoverySyncs(t, nil)
			got, err := run.ReadStatus(t.Context(), f.marker.ID(), false, f.cell.ReadUpdateStatus, func(ctx context.Context) (trust.UpdateObservation, error) {
				return trust.ObserveUpdateStatus(ctx, f.cell.cfg.Root, f.marker.ID())
			})
			updateHoldCheck(t, err)
			updateHoldUnchanged(t, f.cell, before)
			if *syncs != (updateRecoverySyncCount{}) {
				t.Error("the passive answer made a sync call")
			}
			want := run.Status{Token: row.token, Reason: row.reason, Reading: update.StatusReading{
				Phase: row.phase, Installation: f.marker.ID(), Operation: update.DiscardOperation(f.want.Subject),
				Installed: installed.Tag, Release: release.Tag,
				Source: f.want.Source, Target: f.want.Target, Member: f.want.Member,
			}}
			if got != want {
				t.Errorf("phase %d, record %q, words %q and %q, want phase %d with %q and %q and this update",
					got.Reading.Phase, got.Reading.Record, got.Token, got.Reason, row.phase, row.token, row.reason)
			}
		})
	}
	updateHoldCheck(t, f.hold.RevalidatePair(t.Context(), f.cell.cfg.Root))
}

// The discard driver keeps its comparison private. Use the same bridge here to
// judge each switch the store supplies, with the journal settled by the driver.
func judgeCommandAbort(result run.DiscardResult) func(port.Switch) (update.HandoffSelection, error) {
	return func(seen port.Switch) (update.HandoffSelection, error) {
		journal, good := result.Observed.SettledHandoff(result.Settled)
		if !good {
			return update.HandoffSelection{}, errors.New("abort test journal is unsettled")
		}
		old, err := trust.DecodeSavedHandoff(seen.Before)
		if err != nil {
			return update.HandoffSelection{}, err
		}
		record, err := trust.LoadGeneration(result.Observed.Root, seen.Source)
		if err != nil {
			return update.HandoffSelection{}, err
		}
		source, err := trust.HandoffSignedHost(record)
		if err != nil {
			return update.HandoffSelection{}, err
		}
		compared, reason := bridge.Handoff(bridge.HandoffPlan{
			Old: old, Source: seen.Source, Target: seen.Target, Limit: seen.Limit,
			TargetAnchor: trust.HandoffAnchor{Document: seen.Document, Installed: seen.Installed},
		}, journal, bridge.HandoffEvidence{
			Root: result.Observed.Root, Trust: result.Observed.Trust, Source: source,
			Count: seen.Count, Binding: seen.Binding,
			Target: trust.HandoffHostMember{
				Generation: seen.Target, Document: seen.Document, Path: seen.Member.Path,
				Role: seen.Member.Role, Digest: seen.Member.Digest, Size: seen.Member.Size,
			},
		})
		if reason != "" {
			return update.HandoffSelection{}, errors.New(string(reason))
		}
		return compared.Projection(), nil
	}
}

func (f commandSwitchTestFixture) checkFaultedAbortRecord(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(f.dir, updateAbortName)
	var got updateAbortDecision
	present, err := readUpdateDisposalRecord(t.Context(), path, &got)
	updateHoldCheck(t, err)
	want := updateAbortDecision{
		Operation: f.want.Subject.ID, Generation: f.want.Subject.Generation, Selected: f.want.Source,
		Events: 16, Revision: f.journal.Revision + 2, Reason: "consent to discard",
	}
	if !present || got != want {
		t.Fatal("abort record did not select the source with consent, sixteen events, and the faulted revision")
	}
	data, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	return data
}

func TestDecideAbortAfterDiscard(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	f.seedIntent(t)
	ctx := t.Context()
	var consent update.DiscardConsent
	var written []byte
	updateHoldCheck(t, f.withCommandAbortTestPort(ctx, f.hold, f.marker, f.hold, func(local port.Local, session trust.UpdateSession) error {
		result, err := run.Discard(ctx, ctx, local, session, run.DiscardRequest{
			Operation: f.want.Subject.ID, Confirmation: "discard-pending-update",
		})
		updateHoldCheck(t, err)
		if result.Read != update.DiscardReadHappened {
			t.Fatal("discard did not prove the fault")
		}
		consent = result.Consent
		judge := judgeCommandAbort(result)
		checks := 0
		updateHoldCheck(t, local.DecideAbort(ctx, result.Switch.Subject, func(seen port.Switch) (update.HandoffSelection, error) {
			checks++
			return judge(seen)
		}))
		if checks < 2 {
			t.Fatal("record writer did not recheck the handoff judgment")
		}
		written = f.checkFaultedAbortRecord(t)
		updateHoldCheck(t, local.DecideAbort(ctx, result.Switch.Subject, judge))
		if !slices.Equal(f.checkFaultedAbortRecord(t), written) {
			t.Fatal("repeating the decision in the same hold changed the record bytes")
		}
		return nil
	}))
	updateHoldCheck(t, f.hold.Close())
	updateHoldCheck(t, f.marker.Close())

	marker, pair := commandUpdateTestHolds(t, f.cell)
	updateHoldCheck(t, f.withCommandAbortTestPort(ctx, pair, marker, pair, func(local port.Local, session trust.UpdateSession) error {
		result, err := run.ReadDiscarded(ctx, local, session, consent)
		updateHoldCheck(t, err)
		if result.Read != update.DiscardReadHappened {
			t.Fatal("fresh holds did not recover the faulted decision")
		}
		updateHoldCheck(t, local.DecideAbort(ctx, result.Switch.Subject, judgeCommandAbort(result)))
		if !slices.Equal(f.checkFaultedAbortRecord(t), written) {
			t.Fatal("repeating the decision under fresh holds changed the record bytes")
		}
		return nil
	}))
}

func TestDecideAbortAfterUnprovedDiscard(t *testing.T) {
	for _, row := range []struct {
		name     string
		wantRead update.DiscardReadback
	}{
		{"faulted", update.DiscardReadHappened},
		{"activating", update.DiscardReadStillBound},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCommandSwitchTestFixture(t)
			binding := f.seedIntent(t)
			ctx := t.Context()
			consent, reason := update.ConsentToDiscard(f.want.Subject.ID, "discard-pending-update", update.DiscardOperation(f.want.Subject))
			if reason != update.DiscardConsentGranted {
				t.Fatal("fixture did not obtain consent")
			}
			if row.wantRead == update.DiscardReadHappened {
				predecessor := trust.HandoffPredecessor{Generation: f.want.Source, Revision: f.journal.Generations[f.want.Source].Revision}
				intent, err := trust.HandoffUpdateIntent(f.journal, predecessor, f.want.Target, update.BindingCommitment(binding))
				updateHoldCheck(t, err)
				image := discardTestFixture{cell: f.cell, image: intent, switchAt: f.want}
				want := image.faultedBytes(t)
				cut := errors.New("test cut before payload directory sync")
				reached := false
				pair := discardTestCutPair{f.hold, func() error {
					if !reached && image.journalBytes(t) == want {
						reached = true
						return cut
					}
					return nil
				}}
				err = f.withCommandAbortTestPort(ctx, f.hold, f.marker, pair, func(local port.Local, session trust.UpdateSession) error {
					result, err := run.Discard(ctx, ctx, local, session, run.DiscardRequest{
						Operation: f.want.Subject.ID, Confirmation: "discard-pending-update",
					})
					stages := result.Publication.Publication.Stages
					if err != cut || result.Read != update.DiscardReadUnknown || result.Publication.Outcome != trust.UpdateSwitchUnproved ||
						!stages.Renamed || !stages.ParentOpened || stages.ParentSynced || result.Consent != consent {
						t.Fatal("cut did not leave a renamed and unproved fault with the original consent")
					}
					return err
				})
				if !reached || err != cut || image.journalBytes(t) != want {
					t.Fatal("cut did not preserve the faulted bytes for a later holder")
				}
			}
			updateHoldCheck(t, f.hold.Close())
			updateHoldCheck(t, f.marker.Close())
			marker, pair := commandUpdateTestHolds(t, f.cell)
			updateHoldCheck(t, f.withCommandAbortTestPort(ctx, pair, marker, pair, func(local port.Local, session trust.UpdateSession) error {
				result, err := run.ReadDiscarded(ctx, local, session, consent)
				updateHoldCheck(t, err)
				if result.Read != row.wantRead {
					t.Fatalf("later holder readback = %d, want %d", result.Read, row.wantRead)
				}
				err = local.DecideAbort(ctx, result.Switch.Subject, judgeCommandAbort(result))
				if row.wantRead == update.DiscardReadHappened {
					updateHoldCheck(t, err)
					f.checkFaultedAbortRecord(t)
				} else {
					if err != errUpdateRecoverySelection {
						t.Fatalf("activating journal decision = %v, want direction refusal", err)
					}
					requireNoCommandAbortFile(t, filepath.Join(f.dir, updateAbortName))
				}
				return nil
			}))
		})
	}
}

func requireNoCommandAbortFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is still present or could not be checked: %v", filepath.Base(path), err)
	}
}

func commandAbortOldProjection(plan updatePlan, prep updatePreparation) update.HandoffSelection {
	old := update.HandoffProjection{
		Revision: prep.StopEpoch, Other: plan.OtherRows,
		Source: update.HandoffRow{Generation: plan.SourceGeneration, Entry: plan.SourceEntry, State: "activated", Receipt: plan.SourceReceipt},
	}
	return update.HandoffSelection{Current: old, Old: old, Meaning: update.HandoffOld, Revision: old.Revision}
}

func TestCommandAbortSteps(t *testing.T) {
	f := newDisposalFixture(t, nil)
	c, ctx := f.store.cell, t.Context()
	root := filepath.Dir(f.copyDir)
	prep, plan, err := f.store.readUpdatePreparationSet(ctx, root)
	updateHoldCheck(t, err)
	writeRemainderFile(t, c.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence))
	f.seedCopy(t)
	reserve := filepath.Join(root, "reserve")
	block, err := updateReserveVolume(f.store.hold.directories[0])
	if errors.Is(err, errUpdateReserveUnsupported) {
		t.Skip("reserve disposal needs the supported extent filesystem")
	}
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, block, plan.ReservedBytes, plan.SettlementBytes))
	reserveBefore := keptRemainderRecords(t, reserve)
	scope := updateCommandScope{store: &f.store, ctx: ctx}
	subject := port.Subject{ID: f.key.operation, Generation: f.key.generation}
	judge := func(seen port.Switch) (update.HandoffSelection, error) {
		if seen.Subject != subject || seen.Count != 0 || seen.Later {
			t.Fatal("abort step supplied the wrong subject, progress count, or later marker")
		}
		return commandAbortOldProjection(plan, prep), nil
	}
	before := updateHoldTree(t, c)
	if err := scope.backOutCommandAbort(ctx, subject, judge); err != errUpdateRecoverySelection {
		t.Fatalf("backout before the abort record = %v, want direction refusal", err)
	}
	updateHoldUnchanged(t, c, before)
	if err := scope.releaseCommandAbort(ctx, subject, judge); err != errUpdateRecoverySelection {
		t.Fatalf("reserve release before the abort record = %v, want direction refusal", err)
	}
	updateHoldUnchanged(t, c, before)

	if err := scope.decideCommandAbort(ctx, subject, judge); err != nil {
		t.Fatalf("decision step failed before writing the abort record: %v", err)
	}
	abortPath := filepath.Join(root, updateAbortName)
	var decision updateAbortDecision
	present, err := readUpdateDisposalRecord(ctx, abortPath, &decision)
	updateHoldCheck(t, err)
	if !present || decision != f.decision {
		t.Fatal("decision step did not write the old-image abort record")
	}
	after := updateHoldTree(t, c)
	rel, err := filepath.Rel(filepath.Dir(c.cfg.Root), abortPath)
	updateHoldCheck(t, err)
	delete(after, rel)
	directory := filepath.Dir(rel)
	changed := after[directory]
	changed.ctime, changed.mtime = before[directory].ctime, before[directory].mtime
	after[directory] = changed
	if !maps.Equal(before, after) {
		t.Fatal("decision step changed more than the abort record")
	}

	if err := scope.backOutCommandAbort(ctx, subject, judge); err != nil {
		t.Fatalf("backout did not reach complete disposal: %v", err)
	}
	requireNoCommandAbortFile(t, f.copyDir)
	requireRemainderComplete(t, f)
	if !maps.Equal(reserveBefore, keptRemainderRecords(t, reserve)) {
		t.Fatal("backout changed the retained reserve")
	}
	if err := scope.releaseCommandAbort(ctx, subject, judge); err != nil {
		t.Fatalf("reserve release after complete disposal failed: %v", err)
	}
	requireNoCommandAbortFile(t, reserve)
	requireRemainderComplete(t, f)
}

func TestCommandAbortReadRefusals(t *testing.T) {
	f := newDisposalFixture(t, nil)
	ctx := t.Context()
	prep, plan, err := f.store.readUpdatePreparationSet(ctx, filepath.Dir(f.copyDir))
	updateHoldCheck(t, err)
	scope := updateCommandScope{store: &f.store, ctx: ctx}
	subject := port.Subject{ID: f.key.operation, Generation: f.key.generation}
	valid := commandAbortOldProjection(plan, prep)
	marked := errors.New("test handoff judgment failed")
	for _, row := range []struct {
		name  string
		judge func(port.Switch) (update.HandoffSelection, error)
		want  error
		calls int
		tail  updateTxnTail
	}{
		{"judge_error", func(port.Switch) (update.HandoffSelection, error) { return valid, marked }, marked, 1, updateTxnCleanTail},
		{"foreign_source_entry", func(port.Switch) (update.HandoffSelection, error) {
			foreign := valid
			foreign.Current.Source.Entry = update.Digest([]byte("another source entry"))
			return foreign, nil
		}, errUpdateRecoverySelection, 1, updateTxnCleanTail},
		{"nil_judge", nil, errUpdateStoreScope, 0, updateTxnCleanTail},
		{"torn_progress", func(port.Switch) (update.HandoffSelection, error) {
			return valid, nil
		}, errUpdateProgress, 1, updateTxnTornTail},
	} {
		t.Run(row.name, func(t *testing.T) {
			var got updateTxnSelection
			var readErr error
			calls := 0
			err := scope.withCommandAbortStep(ctx, subject, row.judge, func(
				_ updateStore, _ context.Context, _ updateTxnKey, read func(updateProgressObservation) (updateTxnSelection, error),
			) error {
				calls++
				if row.judge == nil {
					return nil
				}
				got, readErr = read(updateProgressObservation{
					progress: updateTxnProgress{head: updateTxnLink{id: plan.IntentID}, tail: row.tail},
				})
				return readErr
			})
			if calls != row.calls {
				t.Fatalf("store step calls = %d, want %d", calls, row.calls)
			}
			if err != row.want || row.calls > 0 && readErr != row.want || got != (updateTxnSelection{}) {
				t.Fatalf("abort step = %v, reader = %v, want %v without a selection", err, readErr, row.want)
			}
		})
	}
}

func TestCommandAbortRereadsPreparation(t *testing.T) {
	f := newDisposalFixture(t, nil)
	ctx, root := t.Context(), filepath.Dir(f.copyDir)
	prep, plan, err := f.store.readUpdatePreparationSet(ctx, root)
	updateHoldCheck(t, err)
	scope := updateCommandScope{store: &f.store, ctx: ctx}
	subject := port.Subject{ID: f.key.operation, Generation: f.key.generation}
	judgeCalls := 0
	judge := func(port.Switch) (update.HandoffSelection, error) {
		judgeCalls++
		return commandAbortOldProjection(plan, prep), nil
	}
	err = scope.withCommandAbortStep(ctx, subject, judge, func(
		_ updateStore, _ context.Context, _ updateTxnKey, read func(updateProgressObservation) (updateTxnSelection, error),
	) error {
		seen := updateProgressObservation{progress: updateTxnProgress{
			head: updateTxnLink{id: plan.IntentID}, tail: updateTxnCleanTail,
		}}
		first, err := read(seen)
		updateHoldCheck(t, err)
		if first == (updateTxnSelection{}) {
			t.Fatal("first read did not admit the old image")
		}
		writeRemainderFile(t, filepath.Join(root, updateOldJournalName), []byte("{}"))
		second, err := read(seen)
		if err != errUpdateStoreRecord || second != (updateTxnSelection{}) || judgeCalls != 1 {
			t.Fatal("second read reused the first switch after the saved journal changed")
		}
		return nil
	})
	updateHoldCheck(t, err)
}

func TestCommandAbortRefusesAnotherSubject(t *testing.T) {
	f := newDisposalFixture(t, nil)
	ctx := t.Context()
	scope := updateCommandScope{store: &f.store, ctx: ctx}
	before := updateHoldTree(t, f.store.cell)
	for _, row := range []struct {
		name    string
		subject port.Subject
	}{
		{"operation", port.Subject{ID: "update_other", Generation: f.key.generation}},
		{"generation", port.Subject{ID: f.key.operation, Generation: f.key.generation + 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := scope.decideCommandAbort(ctx, row.subject, func(port.Switch) (update.HandoffSelection, error) {
				t.Fatal("foreign subject reached the judge")
				return update.HandoffSelection{}, nil
			})
			if err != errUpdateReserveInvalid {
				t.Fatalf("foreign subject = %v, want the operation authentication refusal", err)
			}
			updateHoldUnchanged(t, f.store.cell, before)
		})
	}
}

func TestCommandAbortRejectsReentrantRead(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	f.seedIntent(t)
	ctx := t.Context()
	updateHoldCheck(t, f.withCommandAbortTestPort(ctx, f.hold, f.marker, f.hold, func(local port.Local, session trust.UpdateSession) error {
		_, err := run.Discard(ctx, ctx, local, session, run.DiscardRequest{
			Operation: f.want.Subject.ID, Confirmation: "discard-pending-update",
		})
		updateHoldCheck(t, err)
		before := updateHoldTree(t, f.cell)
		err = local.DecideAbort(ctx, f.want.Subject, func(port.Switch) (update.HandoffSelection, error) {
			seen, err := local.ReadSwitch(ctx, f.want.Subject)
			switchTestRefused(t, seen, err, update.ReasonLockLost, errUpdateCommandUnavailable)
			return update.HandoffSelection{}, err
		})
		if !errors.Is(err, errUpdateCommandUnavailable) {
			t.Fatalf("abort step returned %v, want the nested read refusal", err)
		}
		updateHoldUnchanged(t, f.cell, before)
		seen, err := local.ReadSwitch(ctx, f.want.Subject)
		updateHoldCheck(t, err)
		if seen.Subject != f.want.Subject || seen.Count != 16 {
			t.Fatal("rejected reentry made the command scope unusable")
		}
		return nil
	}))
}

const (
	finishTestSourceTag = "v1.2.3"
	finishTestTargetTag = "v1.2.4"
)

// newFinishTestFixture has a real journal and sixteen recorded events of the same update. Its manifest carries
// the two versions that both generations are signed with.
func newFinishTestFixture(t *testing.T, state string) commandSwitchTestFixture {
	t.Helper()
	f := newCommandSwitchTestFixture(t)
	f.editManifest(t, func(m *Manifest) { m.PostgreSQLVersion, m.LastVerifiedSchemaVersion = "postgres (PostgreSQL) 16.4", 1 })
	seen := f.want
	seen.Binding = f.seedIntent(t)
	predecessor := trust.HandoffPredecessor{Generation: seen.Source, Revision: f.journal.Generations[seen.Source].Revision}
	intent, err := trust.HandoffUpdateIntent(f.journal, predecessor, seen.Target, update.BindingCommitment(seen.Binding))
	updateHoldCheck(t, err)
	raw, err := trust.HandoffCanonical(switchTestImage(t, f.cell, state, intent, predecessor, seen))
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.cell.path("payload", "handoff.json"), []byte(raw), 0o600))
	return f
}

func (f commandSwitchTestFixture) editManifest(t *testing.T, edit func(*Manifest)) {
	t.Helper()
	manifest, err := readManifest(t.Context(), f.cell.cfg.Root)
	updateHoldCheck(t, err)
	edit(manifest)
	raw, err := json.Marshal(manifest)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(f.cell.path("manifest.json"), raw, 0o600))
}

// newFinishTestClosed closes the aborted update and writes both names in an earlier session.
func newFinishTestClosed(t *testing.T) commandSwitchTestFixture {
	t.Helper()
	f := newFinishTestFixture(t, "faulted")
	store := bindStoppedUpdateStore(t, f.updateStore)
	var removal updateTerminalRemoval
	for step := updateTerminalStep(0); step != updateTerminalClosed; {
		var err error
		step, err = store.advanceUpdateTerminal(t.Context(), f.preparation, f.events[0].subject,
			updateSettled{operationID: f.preparation.OperationID}, updateTerminalAborted, &removal)
		updateHoldCheck(t, err)
	}
	updateHoldCheck(t, trust.WithUpdateSession(t.Context(), f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		observed, err := session.Observe()
		updateHoldCheck(t, err)
		return session.RestoreIdleNames(observed.Journal)
	}))
	return f
}

// finishTestCalls keeps the calls of one answer, and which settlement questions did not say yes.
type finishTestCalls struct {
	trace, absent []string
}

// finish gives the answer over the hand-made scope. Every other member of the session ends the test.
func (f commandSwitchTestFixture) finish(scopeContext, operation context.Context, t *testing.T, ending run.Ending,
	change func(*port.Local, *trust.UpdateSession)) (run.Answer, finishTestCalls) {
	t.Helper()
	var answer run.Answer
	var calls finishTestCalls
	call := func(name string) { calls.trace = append(calls.trace, name) }
	absent := func(name string, yes bool) {
		if !yes {
			calls.absent = append(calls.absent, name)
		}
	}
	updateHoldCheck(t, trust.WithUpdateSession(operation, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		scope := &updateCommandScope{store: &store, ctx: scopeContext}
		var local port.Local
		local.ReadFinal, local.ReadSwitch, local.ReadSource = scope.readCommandFinal, scope.readCommandSwitch, scope.readUpdateSource
		wrapped := session
		if change != nil {
			change(&local, &wrapped)
		}
		final, readSwitch, source := local.ReadFinal, local.ReadSwitch, local.ReadSource
		local.ReadFinal = func(ctx context.Context) (port.Final, error) {
			call("ReadFinal")
			got, err := final(ctx)
			absent("programs", err != nil || got.Stopped == nil)
			return got, err
		}
		local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
			call("ReadSwitch")
			return readSwitch(ctx, subject)
		}
		local.ReadSource = func(ctx context.Context, want port.Source) (port.Layouts, error) {
			call("ReadSource")
			got, err := source(ctx, want)
			absent("database", err == nil)
			return got, err
		}
		inner := wrapped
		members := reflect.ValueOf(&wrapped).Elem()
		for i := range members.NumField() {
			name, field := members.Type().Field(i).Name, members.Field(i)
			if field.Kind() == reflect.Func {
				field.Set(reflect.MakeFunc(field.Type(), func([]reflect.Value) []reflect.Value {
					t.Fatalf("the last readings called %s", name)
					return nil
				}))
			}
		}
		var first *trust.UpdateObservation
		wrapped.Observe = func() (trust.UpdateObservation, error) {
			call("Observe")
			got, err := inner.Observe()
			if first == nil {
				first = &got
			} else if err == nil {
				absent("activating", got.Activating == "")
				absent("selection", got.Activated == first.Activated && reflect.DeepEqual(got.Journal, first.Journal))
			}
			return got, err
		}
		wrapped.SettleHandoff = func(o trust.UpdateObservation) trust.UpdateHandoffSettlement {
			call("SettleHandoff")
			return inner.SettleHandoff(o)
		}
		wrapped.LookIdleNames = func(journal trust.HandoffJournal) (bool, error) {
			call("LookIdleNames")
			exact, err := inner.LookIdleNames(journal)
			absent("names", err == nil && exact)
			return exact, err
		}
		wrapped.ReadUpdateSelection = func(o trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
			call("ReadUpdateSelection")
			got, err := inner.ReadUpdateSelection(o)
			absent("database", err == nil)
			return got, err
		}
		wrapped.Revalidate = func(journal trust.HandoffJournal) error {
			call("Revalidate")
			return inner.Revalidate(journal)
		}
		before := updateHoldTree(t, f.cell)
		answer = run.Finish(operation, local, wrapped, ending)
		updateHoldUnchanged(t, f.cell, before)
		return nil
	}))
	return answer, calls
}

func (f commandSwitchTestFixture) finishTestAnswer(token update.ResultToken, reason update.ResultReason, success bool) run.Answer {
	return run.Answer{Token: token, Reason: reason, Success: success, Operation: f.want.Subject.ID,
		Installed: finishTestSourceTag, Target: finishTestTargetTag}
}

func (f commandSwitchTestFixture) finishTestDiscarded() run.Ending {
	return run.Ending{Command: update.ResultDiscard, Operation: f.want.Subject.ID, Discarded: true}
}

var (
	finishTestOpenTrace   = []string{"ReadFinal", "ReadSwitch", "Observe", "SettleHandoff", "Revalidate"}
	finishTestClosedTrace = []string{"ReadFinal", "Observe", "SettleHandoff", "Observe", "LookIdleNames", "ReadUpdateSelection", "ReadSource", "Revalidate"}
)

func TestFinishOverOpenUpdate(t *testing.T) {
	for _, row := range []struct {
		state  string
		token  update.ResultToken
		reason update.ResultReason
	}{
		{"activating", update.ResultHeld, update.ReasonActivationPending},
		{"activated", update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished},
		{"faulted", update.ResultNotUpdatedNotReady, update.ReasonDiscarded},
	} {
		t.Run(row.state, func(t *testing.T) {
			f := newFinishTestFixture(t, row.state)
			answer, calls := f.finish(t.Context(), t.Context(), t, run.Ending{Command: update.ResultApply, Operation: f.want.Subject.ID}, nil)
			if want := f.finishTestAnswer(row.token, row.reason, false); answer != want {
				t.Errorf("answer = %+v, want %+v", answer, want)
			}
			if !slices.Equal(calls.trace, finishTestOpenTrace) {
				t.Errorf("last readings = %v, want %v", calls.trace, finishTestOpenTrace)
			}
		})
	}
}

// Each row breaks one thing, and only the one question named in absent says no.
func TestFinishOverClosedAbort(t *testing.T) {
	for _, row := range []struct{ name, absent string }{
		{"complete", ""},
		{"entry_missing", "names"},
		{"source_byte_changed", "database"},
		{"other_core_version", "database"},
		{"living_program", "programs"},
		{"other_journal_revision", "selection"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFinishTestClosed(t)
			var change func(*port.Local, *trust.UpdateSession)
			trace := finishTestClosedTrace
			switch row.name {
			case "entry_missing":
				updateHoldCheck(t, os.Remove(f.cell.path("witself-service-host")))
			case "source_byte_changed":
				trace = slices.DeleteFunc(slices.Clone(trace), func(name string) bool { return name == "ReadSource" })
				path := f.cell.path("payload", f.want.Source, "worker", "bin", "worker")
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				raw[0] ^= 1
				updateHoldCheck(t, os.Chmod(path, 0o700))
				updateHoldCheck(t, os.WriteFile(path, raw, 0o700))
				updateHoldCheck(t, os.Chmod(path, info.Mode().Perm()))
			case "other_core_version":
				f.editManifest(t, func(m *Manifest) { m.LastVerifiedSchemaVersion++ })
			case "living_program":
				birth, live, err := updateColdProcessIdentity(os.Getpid())
				updateHoldCheck(t, err)
				if !live {
					t.Fatal("test process has no live identity")
				}
				updateHoldCheck(t, writeAtomic(f.cell.path("run", "postgres.json"), ProcessRecord{Root: f.cell.cfg.Root,
					Component: "postgres", InstallationID: f.scope.InstallationID, PID: os.Getpid(), StartTime: birth}, nil))
			case "other_journal_revision":
				change = finishTestOtherRevision
			}
			answer, calls := f.finish(t.Context(), t.Context(), t, f.finishTestDiscarded(), change)
			want := f.finishTestAnswer(update.ResultNotUpdated, update.ReasonDiscarded, true)
			var absent []string
			if row.absent != "" {
				want.Token, want.Success, absent = update.ResultNotUpdatedNotReady, false, []string{row.absent}
			}
			if answer != want {
				t.Errorf("answer = %+v, want %+v", answer, want)
			}
			if !slices.Equal(calls.absent, absent) {
				t.Errorf("questions that said no = %v, want %v", calls.absent, absent)
			}
			if !slices.Equal(calls.trace, trace) {
				t.Errorf("last readings = %v, want %v", calls.trace, trace)
			}
		})
	}
}

// Only the second observation shows another revision. Every later question gets the real values back.
func finishTestOtherRevision(_ *port.Local, session *trust.UpdateSession) {
	inner, count := *session, 0
	var seen trust.UpdateObservation
	session.Observe = func() (trust.UpdateObservation, error) {
		got, err := inner.Observe()
		seen = got
		if count++; count == 2 {
			got.Journal.Revision++
		}
		return got, err
	}
	session.LookIdleNames = func(trust.HandoffJournal) (bool, error) { return inner.LookIdleNames(seen.Journal) }
	session.ReadUpdateSelection = func(trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
		return inner.ReadUpdateSelection(seen)
	}
	session.Revalidate = func(trust.HandoffJournal) error { return inner.Revalidate(seen.Journal) }
}

func TestFinishUnprovedReadings(t *testing.T) {
	for _, row := range []struct {
		name   string
		closed bool
		change func(*port.Local, *trust.UpdateSession)
		reason update.ResultReason
		tags   bool
		trace  []string
	}{
		{"empty_settlement", false, func(_ *port.Local, session *trust.UpdateSession) {
			session.SettleHandoff = func(trust.UpdateObservation) trust.UpdateHandoffSettlement { return trust.UpdateHandoffSettlement{} }
		}, update.ReasonRecordsNotReadable, true, finishTestOpenTrace},
		{"first_observation_failed", false, finishTestObserveFails(1), update.ReasonRecordsNotReadable, false, finishTestOpenTrace[:3]},
		{"second_observation_failed", true, finishTestObserveFails(2), update.ReasonRecordsNotReadable, false, finishTestClosedTrace[:4]},
	} {
		t.Run(row.name, func(t *testing.T) {
			var f commandSwitchTestFixture
			if row.closed {
				f = newFinishTestClosed(t)
			} else {
				f = newFinishTestFixture(t, "faulted")
			}
			answer, calls := f.finish(t.Context(), t.Context(), t, f.finishTestDiscarded(), row.change)
			want := f.finishTestAnswer(update.ResultUnfinished, row.reason, false)
			if !row.tags {
				want.Installed, want.Target = "", ""
			}
			if answer != want {
				t.Errorf("answer = %+v, want %+v", answer, want)
			}
			if !slices.Equal(calls.trace, row.trace) {
				t.Errorf("last readings = %v, want %v", calls.trace, row.trace)
			}
		})
	}
}

func finishTestObserveFails(at int) func(*port.Local, *trust.UpdateSession) {
	return func(_ *port.Local, session *trust.UpdateSession) {
		observe, revalidate, count := session.Observe, session.Revalidate, 0
		session.Observe = func() (trust.UpdateObservation, error) {
			if count++; count == at {
				return trust.UpdateObservation{}, errors.New("observation failed")
			}
			return observe()
		}
		// A failed observation ends the real session.
		session.Revalidate = func(journal trust.HandoffJournal) error {
			if count >= at {
				return errors.New("session ended")
			}
			return revalidate(journal)
		}
	}
}

// The work has ended, as after Ctrl-C. The context of the operation still gives the proved answer.
func TestFinishAfterTheWorkEnded(t *testing.T) {
	f := newFinishTestClosed(t)
	work, _, operation, endWork, _ := updateCancellationContexts(t)
	endWork()
	ending := f.finishTestDiscarded()
	ending.Canceled = true
	answer, _ := f.finish(work, operation, t, ending, nil)
	if want := f.finishTestAnswer(update.ResultNotUpdated, update.ReasonDiscarded, true); answer != want {
		t.Errorf("answer after the work ended = %+v, want %+v", answer, want)
	}
}
