package trust

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateProjectionFixture struct {
	root           string
	source, target Generation
	member         update.HostMember
	journal        HandoffJournal
	marker         *InstallationHold
	pair           *localcell.UpdateHold
}

func newUpdateProjectionFixture(t *testing.T) updateProjectionFixture {
	t.Helper()
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	root, source, target := handoffSupersededFixture(t)
	host, err := HandoffSignedHost(target)
	requireInstallationPublishFixture(t, err)
	member := update.HostMember{Path: host.Path, Role: host.Role, Size: host.Size, Digest: host.Digest}
	j := claimJournal(t, root)
	row := j.Generations[target.Name]
	binding := strings.Repeat("c", 64)
	row.UpdateBinding = &binding
	j.Generations[target.Name] = row
	updateProjectionPutJournal(t, root, j)
	marker, pair := updateSessionHolds(t, root)
	return updateProjectionFixture{root, source, target, member, j, marker, pair}
}

func updateProjectionPutJournal(t *testing.T, root string, journal HandoffJournal) {
	t.Helper()
	raw, err := encodeHandoffJournal(journal)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600))
}

func (f updateProjectionFixture) run(t *testing.T, probe func(string) error, work func(UpdateSession) error) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
		verify.(*updateSession).projectionProbe = probe
		return work(s)
	})
}

func (f updateProjectionFixture) entry(s UpdateSession) error {
	return s.ProjectEntry(f.journal, f.source.Name, f.target.Name, update.ProjectionTarget, f.member)
}

func (f updateProjectionFixture) binding(s UpdateSession) error {
	return s.ProjectBinding(f.journal, f.source.Name, f.target.Name, update.ProjectionTarget, f.member)
}

func updateProjectionText(g Generation) string { return installationEntryText(g.Name, g.Host) }

func (f updateProjectionFixture) putEntry(t *testing.T, text string) {
	t.Helper()
	err := os.Remove(filepath.Join(f.root, installationEntryName))
	if !errors.Is(err, os.ErrNotExist) {
		requireInstallationPublishFixture(t, err)
	}
	entryTestLink(t, f.root, installationEntryName, text)
}

func (f updateProjectionFixture) requireEntry(t *testing.T, g Generation) {
	t.Helper()
	if got, exists := entryTestLeaf(t, f.root, installationEntryName); !exists || got != updateProjectionText(g) {
		t.Fatal("entry does not name the expected release")
	}
}

func (f updateProjectionFixture) record(g Generation, publication uint64) servicebinding.Record {
	return servicebinding.Record{Generation: g.Name, ActivationRevision: f.journal.Generations[g.Name].Revision, Revision: publication}
}

func (f updateProjectionFixture) putRecord(t *testing.T, record servicebinding.Record) {
	t.Helper()
	bindingTestPut(t, f.root, servicebinding.FileName, bindingTestEncode(t, record))
}

func (f updateProjectionFixture) descriptor(t *testing.T, args bool) {
	t.Helper()
	raw := bindingTestDescriptor(bindingTestSystemd, f.source.Name, filepath.Join(f.root, installationEntryName))
	if args {
		raw = strings.Replace(raw, `"args":[]`, `"args":["unexpected"]`, 1)
	}
	bindingTestPut(t, f.root, bindingTestDescriptorName, raw)
}

func TestUpdateProjectionRepairResidues(t *testing.T) {
	t.Run("binding-ahead", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.source))
		binding := f.record(f.target, 4)
		f.putRecord(t, binding)
		before := installationSnapshot(t, f.root)
		started := false
		if err := f.run(t, func(string) error { started = true; return nil }, f.binding); err != ReasonEntryInvalid {
			t.Fatalf("binding before right entry = %v, want entry refusal", err)
		}
		if started {
			t.Fatal("binding reached a publication or settlement stage before the entry was right")
		}
		requireUnchangedInstallation(t, f.root, before)
		requireInstallationPublishFixture(t, f.run(t, nil, f.entry))
		f.requireEntry(t, f.target)
		before = installationSnapshot(t, f.root)
		requireInstallationPublishFixture(t, f.run(t, nil, f.binding))
		bindingTestIs(t, f.root, binding)
		requireUnchangedInstallation(t, f.root, before)
	})
	t.Run("binding-behind", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.target))
		binding := f.record(f.source, 4)
		f.putRecord(t, binding)
		before := installationSnapshot(t, f.root)
		requireInstallationPublishFixture(t, f.run(t, nil, f.entry))
		requireUnchangedInstallation(t, f.root, before)
		requireInstallationPublishFixture(t, f.run(t, nil, f.binding))
		bindingTestIs(t, f.root, f.record(f.target, binding.Revision+1))
	})
	t.Run("entry-absent", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		err := os.Remove(filepath.Join(f.root, installationEntryName))
		if !errors.Is(err, os.ErrNotExist) {
			requireInstallationPublishFixture(t, err)
		}
		if err := f.run(t, nil, f.entry); err != nil {
			t.Fatalf("absent entry = %v, want publication", err)
		}
		f.requireEntry(t, f.target)
	})
	t.Run("entry-ahead-of-source-selection", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.target))
		source, target := f.journal.Generations[f.source.Name], f.journal.Generations[f.target.Name]
		source.State = "activated"
		target.State, target.Receipt, target.Revision = "faulted", nil, 0
		f.journal.Generations[f.source.Name], f.journal.Generations[f.target.Name] = source, target
		updateProjectionPutJournal(t, f.root, f.journal)
		binding := f.record(f.source, 4)
		f.putRecord(t, binding)
		requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
			return s.ProjectEntry(f.journal, f.source.Name, f.target.Name, update.ProjectionSource, f.member)
		}))
		f.requireEntry(t, f.source)
		bindingTestIs(t, f.root, binding)
	})
}

func TestUpdateProjectionRecordedPredecessor(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 4))
	// The active release now becomes the source of a subsequent operation.
	// Its recorded predecessor is outside the new pair.
	const absentTarget = "stable-3-0123456789abcdef"
	if err := f.run(t, nil, func(s UpdateSession) error {
		return s.ProjectEntry(f.journal, f.target.Name, absentTarget, update.ProjectionSource)
	}); err != nil {
		t.Fatalf("entry from recorded predecessor = %v, want success", err)
	}
	f.requireEntry(t, f.target)
	requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
		return s.ProjectBinding(f.journal, f.target.Name, absentTarget, update.ProjectionSource)
	}))
	bindingTestIs(t, f.root, f.record(f.target, 5))
}

func TestUpdateProjectionTargetMember(t *testing.T) {
	for _, name := range []string{"missing-folder", "unreadable-folder", "member-disagrees", "missing-member", "multiple-members", "invalid-member-role", "invalid-member-digest", "malformed-record"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			source, target := f.journal.Generations[f.source.Name], f.journal.Generations[f.target.Name]
			source.State = "activated"
			target.State, target.Receipt, target.Revision = "faulted", nil, 0
			f.journal.Generations[f.source.Name], f.journal.Generations[f.target.Name] = source, target
			updateProjectionPutJournal(t, f.root, f.journal)
			dir := filepath.Join(f.root, "payload", f.target.Name)
			var want error
			members := []update.HostMember{f.member}
			if name == "missing-folder" || name == "invalid-member-role" || name == "invalid-member-digest" {
				gone := dir + ".discarded"
				requireInstallationPublishFixture(t, os.Rename(dir, gone))
				t.Cleanup(func() { requireInstallationPublishFixture(t, os.Rename(gone, dir)) })
			}
			wantEntry := updateProjectionText(f.target)
			switch name {
			case "unreadable-folder":
				requireInstallationPublishFixture(t, os.Chmod(dir, 0))
				t.Cleanup(func() { requireInstallationPublishFixture(t, os.Chmod(dir, 0500)) })
			case "member-disagrees":
				members[0].Size++
				want = ReasonGenerationInvalid
			case "missing-member":
				members = nil
				want = ReasonEntryInvalid
			case "multiple-members":
				members = append(members, f.member)
				want = ReasonEntryInvalid
			case "invalid-member-role":
				members[0].Role = "foreign"
				wantEntry = members[0].EntryText(f.target.Name)
				f.putEntry(t, wantEntry)
				want = ReasonEntryInvalid
			case "invalid-member-digest":
				members[0].Digest = "invalid"
				want = ReasonEntryInvalid
			case "malformed-record":
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, "generation.json"), []byte("{"), 0600))
				want = ReasonStateInvalid
			}
			got := f.run(t, nil, func(s UpdateSession) error {
				return s.ProjectEntry(f.journal, f.source.Name, f.target.Name, update.ProjectionSource, members...)
			})
			if got != want {
				t.Fatalf("target member projection = %v, want %v", got, want)
			}
			if want == nil {
				f.requireEntry(t, f.source)
			} else if got, _ := entryTestLeaf(t, f.root, installationEntryName); got != wantEntry {
				t.Fatal("refused target projection changed the entry")
			}
		})
	}
}

func TestUpdateProjectionLostCommit(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	source, target := f.journal.Generations[f.source.Name], f.journal.Generations[f.target.Name]
	source.State = "activated"
	staged := HandoffJournal{Version: f.journal.Version, Revision: f.journal.Revision - 2, Generations: map[string]HandoffRecord{
		f.source.Name: source, f.target.Name: {State: "staged", StagingAnchor: target.StagingAnchor},
	}}
	predecessor := HandoffPredecessor{Generation: f.source.Name, Revision: source.Revision}
	intent, err := HandoffUpdateIntent(staged, predecessor, f.target.Name, *target.UpdateBinding)
	requireInstallationPublishFixture(t, err)
	member, err := HandoffSignedHost(f.target)
	requireInstallationPublishFixture(t, err)
	f.journal, err = HandoffUpdateCommit(intent, predecessor, f.target.Name, *target.UpdateBinding, f.root, *target.Receipt, member)
	requireInstallationPublishFixture(t, err)
	updateProjectionPutJournal(t, f.root, f.journal)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 7))
	requireInstallationPublishFixture(t, f.run(t, nil, f.entry))
	requireInstallationPublishFixture(t, f.run(t, nil, f.binding))
	bindingTestIs(t, f.root, f.record(f.target, 8))

	// The cut returns the durable intent while the projected names survive.
	updateProjectionPutJournal(t, f.root, intent)
	f.journal, err = HandoffUpdateFault(intent, predecessor, f.target.Name, *target.UpdateBinding)
	requireInstallationPublishFixture(t, err)
	updateProjectionPutJournal(t, f.root, f.journal)
	requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
		if err := s.ProjectEntry(f.journal, f.source.Name, f.target.Name, update.ProjectionSource, f.member); err != nil {
			return err
		}
		return s.ProjectBinding(f.journal, f.source.Name, f.target.Name, update.ProjectionSource, f.member)
	}))
	f.requireEntry(t, f.source)
	bindingTestIs(t, f.root, f.record(f.source, 9))
}

func TestUpdateProjectionEntryRefusals(t *testing.T) {
	for _, name := range []string{"foreign-link", "other-root", "foreign-file", "foreign-temporary"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			switch name {
			case "foreign-link":
				f.putEntry(t, entryTestLeftover)
			case "other-root":
				other, _, target := handoffSupersededFixture(t)
				f.putEntry(t, filepath.Join(other, updateProjectionText(target)))
			case "foreign-file":
				err := os.Remove(filepath.Join(f.root, installationEntryName))
				if !errors.Is(err, os.ErrNotExist) {
					requireInstallationPublishFixture(t, err)
				}
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, installationEntryName), []byte("foreign"), 0600))
			case "foreign-temporary":
				f.putEntry(t, updateProjectionText(f.source))
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, installationEntryTemporary), []byte("foreign"), 0600))
			}
			before := installationSnapshot(t, f.root)
			if err := f.run(t, nil, f.entry); err != ReasonEntryInvalid {
				t.Fatalf("entry = %v, want entry refusal", err)
			}
			requireUnchangedInstallation(t, f.root, before)
		})
	}
}

func TestUpdateProjectionBindingApplicability(t *testing.T) {
	for _, name := range []string{"no-descriptor", "matching-descriptor", "descriptor-with-args"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			if name != "no-descriptor" {
				f.descriptor(t, name == "descriptor-with-args")
			}
			before := installationSnapshot(t, f.root)
			got := f.run(t, nil, f.binding)
			switch name {
			case "matching-descriptor":
				requireInstallationPublishFixture(t, got)
				bindingTestIs(t, f.root, f.record(f.target, 1))
			case "no-descriptor":
				if got != nil {
					t.Fatalf("absent binding without a descriptor = %v, want satisfaction", got)
				}
				requireUnchangedInstallation(t, f.root, before)
			case "descriptor-with-args":
				if got != ReasonServiceBindingInvalid {
					t.Fatalf("binding = %v, want descriptor refusal", got)
				}
				requireUnchangedInstallation(t, f.root, before)
			}
		})
	}
}

func TestUpdateProjectionBindingRefusals(t *testing.T) {
	for _, name := range []string{"foreign-file", "damaged", "unexplained-revision", "exhausted-revision", "right-at-limit"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			f.descriptor(t, false)
			var want error = ReasonServiceBindingInvalid
			switch name {
			case "foreign-file":
				bindingTestPut(t, f.root, servicebinding.FileName, "foreign")
				requireInstallationPublishFixture(t, os.Chmod(bindingTestPath(f.root), 0644))
			case "damaged":
				bindingTestPut(t, f.root, servicebinding.FileName, "{")
			case "unexplained-revision":
				record := f.record(f.target, 4)
				record.ActivationRevision++
				f.putRecord(t, record)
			case "exhausted-revision":
				f.putRecord(t, f.record(f.source, math.MaxUint64))
				want = ReasonStateInvalid
			case "right-at-limit":
				f.putRecord(t, f.record(f.target, math.MaxUint64))
				want = nil
			}
			before := installationSnapshot(t, f.root)
			if got := f.run(t, nil, f.binding); got != want {
				t.Fatalf("binding = %v, want %v", got, want)
			}
			requireUnchangedInstallation(t, f.root, before)
		})
	}
}

func TestUpdateProjectionCuts(t *testing.T) {
	cut := errors.New("interrupted projection")
	for _, row := range []struct {
		stage   string
		binding bool
		right   bool
		after   bool
	}{
		{stage: "entry clear"},
		{stage: "entry link"},
		{stage: "entry rename"},
		{stage: "entry sync", after: true},
		{stage: "entry readback", after: true},
		{stage: "settle entry sync", right: true, after: true},
		{stage: "settle entry readback", right: true, after: true},
		{stage: "temporary binding.json", binding: true},
		{stage: "write binding.json", binding: true},
		{stage: "sync temporary binding.json", binding: true},
		{stage: "rename binding.json", binding: true},
		{stage: "sync binding.json", binding: true, after: true},
		{stage: "binding readback", binding: true, after: true},
		{stage: "settle binding sync", binding: true, right: true, after: true},
		{stage: "settle binding readback", binding: true, right: true, after: true},
	} {
		t.Run(strings.ReplaceAll(row.stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			step := f.entry
			old, next := f.source, f.target
			if row.binding {
				step = f.binding
				f.putEntry(t, updateProjectionText(f.target))
				if row.right {
					old = next
				}
				f.putRecord(t, f.record(old, 7))
			} else {
				if row.right {
					old = next
				} else {
					entryTestLink(t, f.root, installationEntryTemporary, updateProjectionText(f.target))
				}
				f.putEntry(t, updateProjectionText(old))
			}
			var pending string
			var pendingBytes []byte
			got := f.run(t, func(stage string) error {
				if stage == row.stage {
					if stage == "rename binding.json" {
						files, err := filepath.Glob(filepath.Join(f.root, "service", ".handoff-tmp-*"))
						requireInstallationPublishFixture(t, err)
						if len(files) != 1 {
							t.Fatal("binding rename did not leave one prepared temporary")
						}
						pending = files[0]
						pendingBytes, err = os.ReadFile(pending)
						requireInstallationPublishFixture(t, err)
					}
					return cut
				}
				return nil
			}, step)
			if got != cut {
				t.Fatalf("first projection returned %v, want the injected cut", got)
			}
			if pending != "" {
				got, err := os.ReadFile(pending)
				if err != nil || string(got) != string(pendingBytes) {
					t.Fatal("refused rename removed or changed its attributable temporary")
				}
			}
			visible, revision := old, uint64(7)
			if row.after {
				visible = next
				if !row.right {
					revision++
				}
			}
			if row.binding {
				bindingTestIs(t, f.root, f.record(visible, revision))
			} else {
				f.requireEntry(t, visible)
			}
			if row.after {
				incomplete := "settle entry readback"
				if row.binding {
					incomplete = "settle binding readback"
				}
				before := installationSnapshot(t, f.root)
				if err := f.run(t, func(stage string) error {
					if stage == incomplete {
						return cut
					}
					return nil
				}, step); err != cut {
					t.Fatalf("interrupted recovery returned %v, want the second cut", err)
				}
				requireUnchangedInstallation(t, f.root, before)
			}
			var recovery []string
			requireInstallationPublishFixture(t, f.run(t, func(stage string) error {
				recovery = append(recovery, stage)
				return nil
			}, step))
			if row.after {
				want := []string{"settle entry sync", "settle entry readback"}
				if row.binding {
					want = []string{"settle binding sync", "settle binding readback"}
				}
				if !slices.Equal(recovery, want) {
					t.Fatalf("next session steps = %v, want %v for already-visible name", recovery, want)
				}
			}
			if row.binding {
				revision = 8
				if row.right {
					revision = 7
				}
				bindingTestIs(t, f.root, f.record(next, revision))
			} else {
				f.requireEntry(t, next)
				if _, exists := entryTestLeaf(t, f.root, installationEntryTemporary); exists {
					t.Fatal("temporary entry remains after recovery")
				}
			}
		})
	}
}

func TestUpdateProjectionBindingLostHold(t *testing.T) {
	for _, row := range []struct {
		stage         string
		wantTemporary bool
		wantBytes     bool
	}{
		{stage: "temporary binding.json"},
		{stage: "write binding.json", wantTemporary: true},
		{stage: "sync temporary binding.json", wantTemporary: true, wantBytes: true},
		{stage: "rename binding.json", wantTemporary: true, wantBytes: true},
	} {
		t.Run(strings.ReplaceAll(row.stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			prior := f.record(f.source, 7)
			f.putRecord(t, prior)
			got := f.run(t, func(stage string) error {
				if stage == row.stage {
					return f.pair.Close()
				}
				return nil
			}, f.binding)
			if got != ReasonInstallationInvalid {
				t.Fatalf("lost hold at %s returned %v, want installation_invalid", row.stage, got)
			}
			bindingTestIs(t, f.root, prior)
			files, err := filepath.Glob(filepath.Join(f.root, "service", ".handoff-tmp-*"))
			requireInstallationPublishFixture(t, err)
			if !row.wantTemporary {
				if len(files) != 0 {
					t.Fatal("temporary was created after loss of the hold")
				}
				return
			}
			if len(files) != 1 {
				t.Fatal("attributable temporary was removed after loss of the hold")
			}
			gotBytes, err := os.ReadFile(files[0])
			requireInstallationPublishFixture(t, err)
			var wantBytes string
			if row.wantBytes {
				wantBytes = bindingTestEncode(t, f.record(f.target, 8))
			}
			if string(gotBytes) != wantBytes {
				t.Fatal("attributable temporary bytes changed after loss of the hold")
			}
		})
	}
}

func TestUpdateProjectionSettlementReadback(t *testing.T) {
	for _, stage := range []string{"settle entry readback", "settle binding readback"} {
		t.Run(strings.ReplaceAll(stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			step, want := f.entry, ReasonEntryInvalid
			f.putEntry(t, updateProjectionText(f.target))
			if stage == "settle binding readback" {
				step, want = f.binding, ReasonServiceBindingInvalid
				f.putRecord(t, f.record(f.target, 4))
			}
			got := f.run(t, func(at string) error {
				if at == stage {
					if stage == "settle entry readback" {
						f.putEntry(t, updateProjectionText(f.source))
					} else {
						f.putRecord(t, f.record(f.source, 5))
					}
				}
				return nil
			}, step)
			if got != want {
				t.Fatalf("settlement after readback change = %v, want %v", got, want)
			}
		})
	}
}

func TestUpdateProjectionSettlementSync(t *testing.T) {
	syncErr := errors.New("directory sync interrupted")
	readback := false
	err := settleProjection("entry", func(string) error { return nil }, func() error { return syncErr }, func() error {
		readback = true
		return nil
	})
	if err != ReasonStateIO || readback {
		t.Fatalf("settlement with failed sync = %v, readback = %t", err, readback)
	}
}

func TestUpdateProjectionJournalChange(t *testing.T) {
	for _, stage := range []string{"entry rename", "rename binding.json"} {
		t.Run(strings.ReplaceAll(stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			step := f.entry
			if stage == "entry rename" {
				f.putEntry(t, updateProjectionText(f.source))
			} else {
				step = f.binding
				f.putEntry(t, updateProjectionText(f.target))
			}
			old := f.record(f.source, 4)
			f.putRecord(t, old)
			got := f.run(t, func(at string) error {
				if at == stage {
					other := f.journal
					other.Revision++
					updateProjectionPutJournal(t, f.root, other)
				}
				return nil
			}, step)
			if got != ReasonStateInvalid {
				t.Fatalf("projection after journal change = %v, want exact-image refusal", got)
			}
			if stage == "entry rename" {
				f.requireEntry(t, f.source)
			} else {
				f.requireEntry(t, f.target)
			}
			bindingTestIs(t, f.root, old)
		})
	}
}

func TestUpdateProjectionChangedPrior(t *testing.T) {
	for _, stage := range []string{"entry rename", "rename binding.json"} {
		t.Run(strings.ReplaceAll(stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			step, want := f.entry, ReasonEntryInvalid
			changed := f.record(f.source, 5)
			if stage == "entry rename" {
				f.putEntry(t, updateProjectionText(f.source))
			} else {
				step, want = f.binding, ReasonServiceBindingInvalid
				f.putEntry(t, updateProjectionText(f.target))
				f.putRecord(t, f.record(f.source, 4))
			}
			got := f.run(t, func(at string) error {
				if at == stage {
					if stage == "entry rename" {
						f.putEntry(t, entryTestLeftover)
					} else {
						f.putRecord(t, changed)
					}
				}
				return nil
			}, step)
			if got != want {
				t.Fatalf("projection with changed prior = %v, want %v", got, want)
			}
			if stage == "entry rename" {
				if got, _ := entryTestLeaf(t, f.root, installationEntryName); got != entryTestLeftover {
					t.Fatal("projection overwrote the exchanged link")
				}
			} else {
				bindingTestIs(t, f.root, changed)
			}
		})
	}
}

func TestUpdateProjectionBindingChangedEntry(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.target))
	prior := f.record(f.source, 4)
	f.putRecord(t, prior)
	got := f.run(t, func(stage string) error {
		if stage == "rename binding.json" {
			f.putEntry(t, updateProjectionText(f.source))
		}
		return nil
	}, f.binding)
	if got != ReasonEntryInvalid {
		t.Fatalf("binding with entry changed before rename = %v, want entry refusal", got)
	}
	bindingTestIs(t, f.root, prior)
}
