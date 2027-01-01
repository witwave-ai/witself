//go:build linux || darwin

package trust

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

const (
	updateReadRetired    = "stable-1-0000000000000001"
	updateReadSuperseded = "stable-2-0000000000000002"
	updateReadActivated  = "stable-3-0000000000000003"
	updateReadActivating = "stable-4-0000000000000004"
	updateReadFaulted    = "stable-5-0000000000000005"
	updateReadStaged     = "stable-6-0000000000000006"
)

func updateReadFixture(t *testing.T) (string, HandoffJournal, StateSnapshot, ChannelReceipt) {
	t.Helper()
	root := installedRoot(t)
	journal := HandoffJournal{Version: 2, Generations: make(map[string]HandoffRecord)}
	for _, row := range []struct {
		name, state string
		revision    uint64
	}{
		{updateReadRetired, "retired", 1},
		{updateReadSuperseded, "superseded", 2},
		{updateReadActivated, "activated", 3},
		{updateReadFaulted, "faulted", 5},
		{updateReadActivating, "activating", 7},
		{updateReadStaged, "staged", 8},
	} {
		journal.Revision = row.revision
		funnelSetHandoffRow(&journal, row.name, row.state)
	}
	active := journal.Generations[updateReadActivated]
	active.Receipt.Args = []string{"--observed"}
	active.Predecessor = &HandoffPredecessor{Generation: updateReadSuperseded, Revision: 2}
	journal.Generations[updateReadActivated] = active
	pending := journal.Generations[updateReadActivating]
	pending.Predecessor = &HandoffPredecessor{Generation: updateReadActivated, Revision: active.Revision}
	binding := digestBytes([]byte("update read test binding"))
	pending.UpdateBinding = &binding
	journal.Generations[updateReadActivating] = pending

	state := emptyState()
	state.RootSequence = 4
	state.DelegationSequence = 7
	state.RootHistory = []string{"synthetic root history"}
	state.Delegation = &Delegation{Keys: []PublicKey{{KeyID: "release"}}}
	state.Releases["stable"] = ReleaseRecord{Sequence: 3, AllowedTargets: []uint64{2}}
	for name, row := range journal.Generations {
		installed := InstalledRecord{
			ReleaseTag: name, RootSequence: state.RootSequence, DelegationSequence: state.DelegationSequence,
		}
		state.Installed[row.StagingAnchor.Document] = installed
		row.StagingAnchor.Installed = installedCommitment(installed)
		journal.Generations[name] = row
	}
	updateReadWriteState(t, root, state)
	requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
	channel := ChannelReceipt{
		Channel: "shell", Revision: 1, DeclaredAt: time.Unix(1, 0).UTC(),
		OwnedPaths:         []string{filepath.Join(filepath.Dir(root), "package")},
		InstallingIdentity: strconv.Itoa(os.Geteuid()),
		ComponentSet: &ComponentSetIdentity{
			ManifestDigest: digestBytes([]byte("update read test manifest")), Channel: "stable", Sequence: 3, Tag: "v3",
		},
	}
	requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), root, channel))
	return root, journal, state, channel
}

func updateReadWriteState(t *testing.T, root string, state StateSnapshot) {
	t.Helper()
	store, closeState := fixtureState(t, root)
	defer closeState()
	requireInstallationPublishFixture(t, store.Update(func(next *StateSnapshot) error {
		*next = state
		return nil
	}))
}

// Exercise the reader beneath an already-held host lock and a plain installation
// view. Any attempt to enter a regular writer session conflicts with this hold.
func updateReadHeld(t *testing.T, root string) (*installationView, func(context.Context) error) {
	t.Helper()
	view, err := openInstallationView(root, os.Lstat)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, view.release()) })
	host, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, host.Close()) })
	return view, func(ctx context.Context) error {
		if !view.matches() {
			return ReasonInstallationInvalid
		}
		return host.Revalidate(ctx)
	}
}

func TestUpdateReadComplete(t *testing.T) {
	root, journal, state, channel := updateReadFixture(t)
	view, check := updateReadHeld(t, root)
	before := installationSnapshot(t, root)
	got, err := readUpdateTrust(t.Context(), view, check)
	requireInstallationPublishFixture(t, err)
	t.Run("installation", func(t *testing.T) {
		rootInfo := managedTestStat(t, root)
		markerInfo := managedTestStat(t, filepath.Join(root, installationMarker))
		rootID, err := hostFileIdentity(nil, rootInfo)
		requireInstallationPublishFixture(t, err)
		markerID, err := hostFileIdentity(nil, markerInfo)
		requireInstallationPublishFixture(t, err)
		if got.Root != root || got.InstallationID != testInstallationID || got.UID != os.Geteuid() ||
			got.RootIdentity != (UpdateFileIdentity{Device: rootID.Device, Inode: rootID.Inode}) ||
			got.MarkerIdentity != (UpdateFileIdentity{Device: markerID.Device, Inode: markerID.Inode}) {
			t.Fatal("observation did not identify the pinned installation")
		}
	})
	t.Run("journal-header", func(t *testing.T) {
		if got.Journal.Version != journal.Version || got.Journal.Revision != journal.Revision ||
			len(got.Journal.Generations) != len(journal.Generations) {
			t.Fatal("observation lost journal header or membership")
		}
	})
	for name, want := range journal.Generations {
		t.Run(want.State, func(t *testing.T) {
			if row, ok := got.Journal.Generations[name]; !ok || !reflect.DeepEqual(row, want) {
				t.Fatal("observation lost or changed the complete row")
			}
		})
	}
	t.Run("selection", func(t *testing.T) {
		if got.Activated != updateReadActivated || got.Activating != updateReadActivating {
			t.Fatal("observation classified the wrong active or pending generation")
		}
	})
	t.Run("trust", func(t *testing.T) {
		if !reflect.DeepEqual(got.Trust, state) {
			t.Fatal("observation lost or changed the installed trust state")
		}
	})
	t.Run("channel", func(t *testing.T) {
		if !reflect.DeepEqual(got.Channel, channel) {
			t.Fatal("observation lost or changed the channel receipt")
		}
	})
	t.Run("detached", func(t *testing.T) {
		other, err := readUpdateTrust(t.Context(), view, check)
		requireInstallationPublishFixture(t, err)
		active := got.Journal.Generations[updateReadActivated]
		active.Receipt.Host = "changed"
		active.Receipt.Args[0] = "changed"
		active.Predecessor.Revision++
		*got.Journal.Generations[updateReadActivating].UpdateBinding = "other binding"
		delete(got.Journal.Generations, updateReadStaged)
		got.Trust.RootHistory[0] = "other history"
		got.Trust.Delegation.Keys[0].KeyID = "other key"
		got.Trust.Releases["stable"].AllowedTargets[0] = 0
		delete(got.Trust.Releases, "stable")
		clear(got.Trust.Installed)
		got.Channel.OwnedPaths[0] = "other path"
		got.Channel.ComponentSet.Sequence++
		if !reflect.DeepEqual(other.Journal, journal) || !reflect.DeepEqual(other.Trust, state) ||
			!reflect.DeepEqual(other.Channel, channel) {
			t.Fatal("editing the observation changed a different read")
		}
	})
	requireUnchangedInstallation(t, root, before)
}

func TestUpdateReadExactRecordEvidence(t *testing.T) {
	root, journal, state, _ := updateReadFixture(t)
	for _, row := range []struct {
		name, directory, file string
		record                func(UpdateObservation) updateObservedRecord
	}{
		{"handoff", "payload", "handoff.json", func(got UpdateObservation) updateObservedRecord { return got.handoffRecord }},
		{"trust-state", "trust", "trust-state.json", func(got UpdateObservation) updateObservedRecord { return got.trustRecord }},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(root, row.directory, row.file)
			canonical, err := os.ReadFile(path)
			requireInstallationPublishFixture(t, err)
			want := " \t" + string(canonical) + "\r\n"
			requireInstallationPublishFixture(t, os.WriteFile(path, []byte(want), 0600))
			identity, err := hostFileIdentity(nil, managedTestStat(t, path))
			requireInstallationPublishFixture(t, err)
			view, check := updateReadHeld(t, root)
			got, err := readUpdateTrust(t.Context(), view, check)
			requireInstallationPublishFixture(t, err)
			if row.record(got).bytes != want {
				t.Fatal("observation lost the exact record bytes")
			}
			if row.record(got).identity != (UpdateFileIdentity{Device: identity.Device, Inode: identity.Inode}) {
				t.Fatal("observation lost the identity of the record read")
			}
			if !reflect.DeepEqual(got.Journal, journal) || !reflect.DeepEqual(got.Trust, state) {
				t.Fatal("noncanonical record bytes decoded to different values")
			}
			clear(got.Journal.Generations)
			clear(got.Trust.Installed)
			if row.record(got).bytes != want {
				t.Fatal("editing decoded values changed the exact record bytes")
			}
		})
	}
}

func TestUpdateReadRecordAdmission(t *testing.T) {
	const validState = `{"format_version":1,"releases":{},"installed":{}}`
	for _, row := range []struct {
		name, data string
		handoff    bool
		want       error
	}{
		{"missing-handoff", "", true, ReasonInstallationInvalid},
		{"legacy-handoff", `{"version": 1}`, true, ReasonInstallationOutdated},
		{"missing-trust-state", "", false, ReasonInstallationInvalid},
		{"noncanonical-trust-state", " \t" + validState + "\r\n", false, nil},
		{"oversized-profile-string", `{"format_version":1,"releases":{},"installed":{},"initial_root_id":"` + strings.Repeat("x", 4097) + `"}`, false, ReasonStateInvalid},
		{"unknown-field", `{"format_version":1,"releases":{},"installed":{},"unknown":null}`, false, ReasonStateInvalid},
		{"trailing-value", validState + `{}`, false, ReasonStateInvalid},
		{"incorrect-version", `{"format_version":2,"releases":{},"installed":{}}`, false, ReasonStateInvalid},
		{"missing-releases", `{"format_version":1,"installed":{}}`, false, ReasonStateInvalid},
		{"missing-installed", `{"format_version":1,"releases":{}}`, false, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			view, check := updateReadHeld(t, root)
			path := filepath.Join(root, "trust", "trust-state.json")
			if row.handoff {
				path = filepath.Join(root, "payload", "handoff.json")
			}
			if row.data == "" {
				requireInstallationPublishFixture(t, os.Remove(path))
			} else {
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte(row.data), 0600))
			}
			got, readErr := readUpdateTrust(t.Context(), view, check)
			var previousErr error
			var previous StateSnapshot
			if row.handoff {
				_, previousErr = loadHandoff(root)
			} else {
				previous, previousErr = loadTrustState(filepath.Dir(path), true)
			}
			if previousErr != row.want || readErr != row.want {
				t.Fatalf("record admission changed: update read=%v, existing reader=%v, want=%v", readErr, previousErr, row.want)
			}
			if !row.handoff && readErr == nil && !reflect.DeepEqual(got.Trust, previous) {
				t.Fatal("update read decoded a different state")
			}
		})
	}
}

func TestUpdateReadAnchorAdmission(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*StateSnapshot, string, string)
		want   error
	}{
		{"row-without-record", func(state *StateSnapshot, active, _ string) { delete(state.Installed, active) }, ReasonInstallationRegressed},
		{"record-without-row", func(state *StateSnapshot, active, _ string) {
			state.Installed[digestBytes([]byte("prestaged document"))] = state.Installed[active]
		}, nil},
		{"root-floor", func(state *StateSnapshot, _, _ string) { state.RootSequence-- }, ReasonInstallationRegressed},
		{"delegation-floor", func(state *StateSnapshot, _, _ string) { state.DelegationSequence-- }, ReasonInstallationRegressed},
		{"unrelated-retired-record-regression", func(state *StateSnapshot, _, retired string) {
			record := state.Installed[retired]
			record.ReleaseSequence++
			state.Installed[retired] = record
		}, ReasonInstallationRegressed},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, journal, state, _ := updateReadFixture(t)
			row.mutate(&state, journal.Generations[updateReadActivated].StagingAnchor.Document,
				journal.Generations[updateReadRetired].StagingAnchor.Document)
			updateReadWriteState(t, root, state)
			view, check := updateReadHeld(t, root)
			before := installationSnapshot(t, root)
			got, err := readUpdateTrust(t.Context(), view, check)
			if err != row.want {
				t.Fatalf("anchor admission got %v, want %v", err, row.want)
			}
			if err == nil && !reflect.DeepEqual(got.Trust.Installed, state.Installed) {
				t.Fatal("read discarded a persisted installed record that has no row")
			}
			if err != nil && !reflect.DeepEqual(got, UpdateObservation{}) {
				t.Fatal("refused read returned partial evidence")
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestUpdateReadChannelAdmission(t *testing.T) {
	t.Run("undeclared", func(t *testing.T) {
		root := installedRoot(t)
		view, check := updateReadHeld(t, root)
		got, err := readUpdateTrust(t.Context(), view, check)
		if err != nil || !reflect.DeepEqual(got.Channel, ChannelReceipt{Channel: "unmanaged"}) {
			t.Fatalf("read did not preserve the installation's undeclared receipt: %v", err)
		}
	})
	for _, row := range []struct {
		name string
		edit func(*ChannelReceipt, string)
		want Reason
	}{
		{"receipt-invalid", func(channel *ChannelReceipt, _ string) { channel.InstallingIdentity = "" }, ReasonChannelReceiptInvalid},
		{"installation-overlap", func(channel *ChannelReceipt, root string) { channel.OwnedPaths[0] = root }, ReasonOwnershipOverlap},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _, channel := updateReadFixture(t)
			row.edit(&channel, root)
			requireInstallationPublishFixture(t, writePrivateJSON(filepath.Join(root, "channel"), "receipt.json", channel))
			view, check := updateReadHeld(t, root)
			before := installationSnapshot(t, root)
			if got, err := readUpdateTrust(t.Context(), view, check); err != row.want || !reflect.DeepEqual(got, UpdateObservation{}) {
				t.Fatalf("unexpected channel admission error %v", err)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestUpdateReadRevalidatesBothSides(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(strconv.Itoa(failAt), func(t *testing.T) {
			root, _, _, _ := updateReadFixture(t)
			if failAt == 1 {
				channelDir := filepath.Join(root, "channel")
				requireInstallationPublishFixture(t, writePrivateJSON(channelDir, "receipt.json", ChannelReceipt{}))
			}
			view, check := updateReadHeld(t, root)
			calls := 0
			got, err := readUpdateTrust(t.Context(), view, func(ctx context.Context) error {
				calls++
				if calls == failAt {
					return ReasonInstallationInvalid
				}
				return check(ctx)
			})
			if err != ReasonInstallationInvalid || calls != failAt || !reflect.DeepEqual(got, UpdateObservation{}) {
				t.Fatalf("held read did not stop at check %d: calls=%d error=%v", failAt, calls, err)
			}
		})
	}
}

func TestUpdateReadAfterPublicationCut(t *testing.T) {
	root, want, _, _ := updateReadFixture(t)
	prior, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
	requireInstallationPublishFixture(t, err)
	want.Revision++
	faulted := want.Generations[updateReadActivating]
	faulted.State = "faulted"
	want.Generations[updateReadActivating] = faulted
	next, err := encodeHandoffJournal(want)
	requireInstallationPublishFixture(t, err)
	dst := managedTestDestination{"journal", "payload", "handoff.json", ".handoff.json.pending", managedHandoff}
	requireInstallationPublishFixture(t, withWriterSession(t.Context(), root, func(s *writerSession) error {
		target := dst.open(t, root)
		managedTestPublish(t, target, managedPublicationChange{previous: prior, next: next}, managedPublicationProbe{
			at: func(point managedPublicationPoint) error {
				if point == managedRenamed {
					return ReasonStateIO
				}
				return nil
			},
		}, managedPublishedWithError, ReasonStateIO)
		return s.revalidate(t.Context())
	}))

	view, check := updateReadHeld(t, root)
	before := installationSnapshot(t, root)
	got, err := readUpdateTrust(t.Context(), view, check)
	requireInstallationPublishFixture(t, err)
	if !reflect.DeepEqual(got.Journal, want) || got.Activating != "" {
		t.Fatal("read failed to preserve the valid named target after the publication cut")
	}
	requireUnchangedInstallation(t, root, before)
}

// The settlement and the repeated read of the journal have product callers on
// Linux only. Their rules hold on each system that can read an installation.
func TestUpdateReadSettledHandoff(t *testing.T) {
	root, want, _, _ := updateReadFixture(t)
	view, check := updateReadHeld(t, root)
	o, err := readUpdateTrust(t.Context(), view, check)
	requireInstallationPublishFixture(t, err)
	if o.observeNames != nil || o.switchSeal != nil {
		t.Fatal("a plain read gave out a session's evidence")
	}
	o.switchSeal = &updateObservationSeal{issuer: new(byte), fields: sha256.Sum256(nil), handoff: o.handoffRecord, trust: o.trustRecord}
	evidence := UpdatePublicationEvidence{Record: UpdatePublicationHandoff, PriorPresent: true, Holds: true,
		Prior: sha256.Sum256([]byte(o.handoffRecord.bytes)), Stages: UpdatePublicationStages{
			FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true,
		}}
	held := error(nil)
	settle := func(evidence UpdatePublicationEvidence) UpdateHandoffSettlement {
		return sealUpdateHandoff(o, root, evidence, func(use func() error) error { return use() }, func() error { return held })
	}
	settlement := settle(evidence)
	got, settled := o.SettledHandoff(settlement)
	if !settled || !reflect.DeepEqual(got, want) {
		t.Fatal("the settled journal was refused")
	}
	if err := revalidateUpdateJournal(t.Context(), root, want, check); err != nil {
		t.Fatalf("the same journal was refused: %v", err)
	}
	if err := revalidateUpdateJournal(t.Context(), root, want, func(context.Context) error { return ReasonInstallationInvalid }); err != ReasonInstallationInvalid {
		t.Fatalf("a lost hold was passed over: %v", err)
	}
	failed := evidence
	failed.FirstError = ReasonStateIO
	if _, settled := o.SettledHandoff(settle(failed)); settled {
		t.Fatal("a failed settlement was accepted")
	}
	held = ReasonInstallationInvalid
	if _, settled := o.SettledHandoff(settlement); settled {
		t.Fatal("a settlement outlived its hold")
	}
	held = nil
	path := filepath.Join(root, "payload", "handoff.json")
	requireInstallationPublishFixture(t, os.WriteFile(path+".copy", []byte(o.handoffRecord.bytes), 0o600))
	requireInstallationPublishFixture(t, os.Rename(path+".copy", path))
	if _, settled := o.SettledHandoff(settlement); settled {
		t.Fatal("the same bytes in another file were accepted")
	}
	want.Revision++
	if err := revalidateUpdateJournal(t.Context(), root, want, check); err != ReasonStateInvalid {
		t.Fatalf("another journal was accepted: %v", err)
	}
}
