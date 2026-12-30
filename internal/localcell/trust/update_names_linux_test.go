package trust

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const updateNamesAbsentTarget = "stable-3-0123456789abcdef"

func TestUpdateNamesFacts(t *testing.T) {
	type setupNames func(*testing.T, updateProjectionFixture)
	for _, row := range []struct {
		name    string
		setup   setupNames
		entry   update.NextVersion
		binding update.NextVersion
		step    update.NextStep
		reason  update.NextReason
	}{
		{"33-source-entry", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.source))
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextOriginal, update.NextResult, update.NextWriteEntry, "service entry"},
		{"34-source-binding", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			f.putRecord(t, f.record(f.source, 4))
		}, update.NextResult, update.NextOriginal, update.NextWriteBinding, "service binding"},
		{"35-target-names", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.source))
			f.putRecord(t, f.record(f.source, 4))
			requireInstallationPublishFixture(t, f.run(t, nil, f.entry))
			requireInstallationPublishFixture(t, f.run(t, nil, f.binding))
		}, update.NextResult, update.NextResult, update.NextPublishForwardTerminal, "terminal record"},
		{"35-binding-not-applicable", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
		}, update.NextResult, update.NextNotApplicable, update.NextPublishForwardTerminal, "terminal record"},
		{"38b-entry-missing", func(t *testing.T, f updateProjectionFixture) {
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextMissingVersion, update.NextResult, update.NextHold, "service entry"},
		{"49-binding-missing", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			f.descriptor(t, false)
		}, update.NextResult, update.NextMissingVersion, update.NextHold, "service binding"},
		{"49-stranger-entry", func(t *testing.T, f updateProjectionFixture) {
			f.putRecord(t, f.record(f.target, 4))
			path := filepath.Join(f.root, installationEntryName)
			requireInstallationPublishFixture(t, os.WriteFile(path, []byte("foreign"), 0600))
		}, update.NextOtherVersion, update.NextResult, update.NextHold, "service entry"},
		{"49-unknown-generation-entry", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, installationEntryText(updateNamesAbsentTarget, f.target.Host))
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextOtherVersion, update.NextResult, update.NextHold, "service entry"},
		{"49-wrong-binding-revision", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			binding := f.record(f.target, 4)
			binding.ActivationRevision++
			f.putRecord(t, binding)
		}, update.NextResult, update.NextOtherVersion, update.NextHold, "service binding"},
		{"49-foreign-descriptor", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			raw := bindingTestDescriptor(`"adapter":"launchd",`, f.source.Name, filepath.Join(f.root, installationEntryName))
			bindingTestPut(t, f.root, bindingTestDescriptorName, raw)
		}, update.NextResult, update.NextOtherVersion, update.NextHold, "service binding"},
		{"49-damaged-binding", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			bindingTestPut(t, f.root, servicebinding.FileName, "{")
		}, update.NextResult, update.NextOtherVersion, update.NextHold, "service binding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			row.setup(t, f)
			facts := updateNamesForwardFacts()
			requireUpdateNamesRead(t, f, f.source.Name, f.target.Name, facts, row.entry, row.binding, nil, row.step, row.reason)
		})
	}
}

func TestUpdateNamesSourceSide(t *testing.T) {
	for _, row := range []struct {
		name           string
		predecessor    bool
		entry, binding update.NextVersion
		step           update.NextStep
		reason         update.NextReason
	}{
		{"41b-ahead-entry-and-binding", false, update.NextResult, update.NextResult, update.NextWriteEntry, "service entry"},
		{"42-lost-commit-binding", false, update.NextOriginal, update.NextResult, update.NextWriteBinding, "service binding"},
		{"43-source-names", false, update.NextOriginal, update.NextOriginal, update.NextPublishAbortTerminal, "terminal record"},
		{"49-wrong-lost-commit-revision", false, update.NextOriginal, update.NextOtherVersion, update.NextHold, "service binding"},
		{"49-source-predecessor-entry", true, update.NextOtherVersion, update.NextOriginal, update.NextHold, "service entry"},
		{"49-source-predecessor-binding", true, update.NextOriginal, update.NextOtherVersion, update.NextHold, "service binding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			source, target := f.source.Name, f.target.Name
			facts := updateNamesAbortFacts()
			if row.predecessor {
				source, target = target, updateNamesAbsentTarget
				facts.Selection, facts.Events = update.NextUntouched, 1
				entry, binding := f.target, f.target
				if row.entry == update.NextOtherVersion {
					entry = f.source
				} else {
					binding = f.source
				}
				f.putEntry(t, updateProjectionText(entry))
				f.putRecord(t, f.record(binding, 4))
			} else {
				// Reconstruct X from the fixture's C, keeping its predecessor and commitment.
				a, b := f.journal.Generations[source], f.journal.Generations[target]
				a.State, b.State, b.Revision, b.Receipt = "activated", "faulted", 0, nil
				f.journal.Generations[source], f.journal.Generations[target] = a, b
				updateProjectionPutJournal(t, f.root, f.journal)
				entry, binding := f.source, f.record(f.source, 4)
				if row.entry == update.NextResult {
					entry = f.target
				}
				if row.binding != update.NextOriginal {
					binding.Generation, binding.ActivationRevision = target, f.journal.Revision
					if row.binding == update.NextOtherVersion {
						binding.ActivationRevision++
					}
				}
				f.putEntry(t, updateProjectionText(entry))
				f.putRecord(t, binding)
			}
			requireUpdateNamesRead(t, f, source, target, facts, row.entry, row.binding, nil, row.step, row.reason)
		})
	}
}

func TestUpdateNamesReadErrorsAreIndependent(t *testing.T) {
	t.Run("entry-unreadable", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.source))
		f.putRecord(t, f.record(f.target, 4))
		// The journal's source row still exists, but its host member cannot be read.
		dir := filepath.Join(f.root, "payload", f.source.Name)
		requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
		requireInstallationPublishFixture(t, os.Remove(filepath.Join(dir, "generation.json")))
		requireInstallationPublishFixture(t, os.Chmod(dir, 0500))
		requireUpdateNamesRead(t, f, f.source.Name, f.target.Name, updateNamesForwardFacts(),
			"", update.NextResult, os.ErrNotExist, update.NextUnfinished, "service entry")
	})
	t.Run("target-files-missing", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.target))
		f.putRecord(t, f.record(f.target, 4))
		// The target's signed member still explains the entry's exact text.
		dir := filepath.Join(f.root, "payload", f.target.Name)
		requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
		requireInstallationPublishFixture(t, os.Remove(filepath.Join(dir, "generation.json")))
		requireInstallationPublishFixture(t, os.Chmod(dir, 0500))
		requireUpdateNamesRead(t, f, f.source.Name, f.target.Name, updateNamesForwardFacts(),
			update.NextResult, update.NextResult, nil, update.NextPublishForwardTerminal, "terminal record")
	})
	t.Run("binding-unreadable", func(t *testing.T) {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.target))
		// An invalid service directory makes the binding read fail, including under root.
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, "service"), []byte("not a directory"), 0600))
		requireUpdateNamesRead(t, f, f.source.Name, f.target.Name, updateNamesForwardFacts(),
			update.NextResult, "", ReasonStateIO, update.NextUnfinished, "service entry")
	})
}

func TestUpdateNamesActivatingGivesNoNames(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	facts := updateNamesForwardFacts()
	facts.Selection, facts.Events = update.NextIntent, 17
	requireInstallationPublishFixture(t, f.run(t, func(s UpdateSession, _ *updateSession) {
		intent := f.apply(s, false, f.ready(t, s, false), nil)
		requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
		before, metadata := installationSnapshot(t, f.root), updateNamesMetadata(t, f.root)
		entry, binding, err := s.ObserveNames(intent.After, f.source.Generation, f.target.Name, update.HostMember{})
		assertUpdateNames(t, facts, entry, binding, err, "", "", nil, update.NextHold, "handoff selection")
		requireUpdateNamesUnchanged(t, f.root, before, metadata)
	}))
}

func TestUpdateNamesStartingHost(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.target, 4))
	requireInstallationPublishFixture(t, f.pair.Close())
	requireInstallationPublishFixture(t, f.marker.Close())
	cell, err := localcell.New(localcell.Config{Root: f.root})
	requireInstallationPublishFixture(t, err)
	host, pair := updateHostGuard(t, f.root), updateHostPair(t, cell)
	facts := updateNamesForwardFacts()
	facts.Asker = update.NextHost
	before, metadata := installationSnapshot(t, f.root), updateNamesMetadata(t, f.root)
	var observation UpdateObservation
	requireInstallationPublishFixture(t, WithUpdateHost(t.Context(), host, pair, f.root, testInstallationID,
		func(o UpdateObservation, _ func(HandoffJournal) error, _ func(UpdatePublicationRecord) UpdatePublicationEvidence) error {
			observation = o
			entry, binding, err := o.ObserveNames(f.source.Name, f.target.Name, f.member)
			assertUpdateNames(t, facts, entry, binding, err, update.NextOriginal, update.NextResult, nil,
				update.NextPublishForwardTerminal, "terminal record")
			return nil
		}))
	entry, binding, err := observation.ObserveNames(f.source.Name, f.target.Name, f.member)
	assertUpdateNames(t, facts, entry, binding, err, "", "", ReasonInstallationInvalid,
		update.NextUnfinished, "service entry")
	requireUpdateNamesUnchanged(t, f.root, before, metadata)
}

func TestUpdateNamesHoldAndJournal(t *testing.T) {
	for _, row := range []struct {
		name   string
		change int
	}{
		{"journal-exchanged", 2},
		{"journal-rewritten", 2},
		{"hold-lost-before", 1},
		{"hold-lost-after", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			f.putRecord(t, f.record(f.target, 4))
			checks, armed := 0, false
			lost := errors.New("operation pair no longer held")
			want := lost
			proof := func(ctx context.Context, root string) error {
				if armed {
					checks++
					if checks == row.change {
						path := filepath.Join(f.root, "payload", "handoff.json")
						switch row.name {
						case "journal-exchanged":
							old := managedTestStat(t, path)
							t.Cleanup(changeUpdateHostName(t, path, true))
							if os.SameFile(old, managedTestStat(t, path)) {
								t.Fatal("fixture did not replace the handoff inode")
							}
						case "journal-rewritten":
							old := managedTestStat(t, path)
							f.journal.Revision++
							updateProjectionPutJournal(t, f.root, f.journal)
							if !os.SameFile(old, managedTestStat(t, path)) {
								t.Fatal("fixture replaced the handoff inode instead of its bytes")
							}
						default:
							requireInstallationPublishFixture(t, f.pair.Close())
							if f.pair.RevalidatePair(ctx, root) == nil {
								t.Fatal("the released operation pair remained held")
							}
							return lost
						}
					}
				}
				return f.pair.RevalidatePair(ctx, root)
			}
			if row.name == "journal-exchanged" || row.name == "journal-rewritten" {
				want = ReasonStateInvalid
			}
			err := WithUpdateSession(t.Context(), f.marker, updatePairTestAdapter{f.pair, proof}, f.marker.ID(),
				func(s UpdateSession, _ TrustState) error {
					o, err := s.Observe()
					requireInstallationPublishFixture(t, err)
					armed = true
					entry, binding, err := s.ObserveNames(o, f.source.Name, f.target.Name, f.member)
					assertUpdateNames(t, updateNamesForwardFacts(), entry, binding, err, "", "", want,
						update.NextUnfinished, "service entry")
					return err
				})
			if !errors.Is(err, want) {
				t.Fatalf("scope error = %v, want %v", err, want)
			}
		})
	}
}

func TestUpdateNamesChecksHoldBeforeReading(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.target))
	f.putRecord(t, f.record(f.target, 4))
	var restore func()
	proof := func(ctx context.Context, root string) error {
		if restore != nil {
			restore()
			restore = nil
		}
		return f.pair.RevalidatePair(ctx, root)
	}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, updatePairTestAdapter{f.pair, proof}, f.marker.ID(),
		func(s UpdateSession, _ TrustState) error {
			o, err := s.Observe()
			requireInstallationPublishFixture(t, err)
			restore = changeUpdateHostName(t, filepath.Join(f.root, "payload", "handoff.json"), true)
			defer func() {
				if restore != nil {
					restore()
					restore = nil
				}
			}()
			entry, binding, err := s.ObserveNames(o, f.source.Name, f.target.Name, f.member)
			assertUpdateNames(t, updateNamesForwardFacts(), entry, binding, err, update.NextResult, update.NextResult, nil,
				update.NextPublishForwardTerminal, "terminal record")
			return err
		}))
}

func updateNamesForwardFacts() update.NextFacts {
	return update.NextFacts{
		Mark: update.NextAbsent, Operation: update.NextOpen, Prefix: update.NextExact, Suffix: update.NextAbsent,
		Fence: update.NextFenceExact, Selection: update.NextCommit, Events: 19,
		Admission: update.NextExact, Reserve: update.NextAbsent, Abort: update.NextAbsent,
		TerminalAbort: update.NextAbsent, TerminalForward: update.NextAbsent, Programs: update.NextDeparted,
		Candidate: update.NextNoCandidate, SQL: update.NextExact, Settings: update.NextExact, Ticket: update.NextExact,
		Layout: update.NextSecondMove, LayoutDurable: update.NextExact, Manifest: update.NextResult,
		Reference: update.NextResult, ReferenceDurable: update.NextExact, Disposal: update.NextNoDisposal,
		Claims: update.NextExact, Asker: update.NextCommand,
	}
}

func updateNamesAbortFacts() update.NextFacts {
	facts := updateNamesForwardFacts()
	facts.Selection, facts.Events, facts.Abort = update.NextDiscarded, 17, update.NextExact
	facts.Layout, facts.Manifest, facts.Reference = update.NextSourceLayout, update.NextOriginal, update.NextOriginal
	facts.Disposal = update.NextDisposalComplete
	return facts
}

func requireUpdateNamesRead(t *testing.T, f updateProjectionFixture, source, target string, facts update.NextFacts,
	entry, binding update.NextVersion, wantErr error, step update.NextStep, reason update.NextReason) {
	t.Helper()
	before, metadata := installationSnapshot(t, f.root), updateNamesMetadata(t, f.root)
	scopeErr := f.run(t, nil, func(s UpdateSession) error {
		o, err := s.Observe()
		requireInstallationPublishFixture(t, err)
		gotEntry, gotBinding, gotErr := s.ObserveNames(o, source, target, f.member)
		assertUpdateNames(t, facts, gotEntry, gotBinding, gotErr, entry, binding, wantErr, step, reason)
		return nil
	})
	if !errors.Is(scopeErr, wantErr) {
		t.Fatalf("scope error = %v, want %v", reasonOf(scopeErr), reasonOf(wantErr))
	}
	requireUpdateNamesUnchanged(t, f.root, before, metadata)
}

func assertUpdateNames(t *testing.T, facts update.NextFacts, entry, binding update.NextVersion, err error,
	wantEntry, wantBinding update.NextVersion, wantErr error, wantStep update.NextStep, wantReason update.NextReason) {
	t.Helper()
	if entry != wantEntry {
		t.Fatalf("entry fact = %q, want %q", entry, wantEntry)
	}
	if binding != wantBinding {
		t.Fatalf("binding fact = %q, want %q", binding, wantBinding)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("name read error = %v, want %v", reasonOf(err), reasonOf(wantErr))
	}
	facts.Entry, facts.Binding = entry, binding
	if step, reason := update.NextUpdateStep(facts); step != wantStep || reason != wantReason {
		t.Fatalf("selector = %v (%s), want %v (%s)", step, reason, wantStep, wantReason)
	}
}

type updateNamesFileMetadata struct {
	size              int64
	modified, changed syscall.Timespec
}

func updateNamesMetadata(t *testing.T, root string) map[string]updateNamesFileMetadata {
	t.Helper()
	metadata := make(map[string]updateNamesFileMetadata)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		// Kernel-managed access times may advance on a read (M630 C).
		metadata[path] = updateNamesFileMetadata{info.Size(), stat.Mtim, stat.Ctim}
		return nil
	})
	requireInstallationPublishFixture(t, err)
	return metadata
}

func requireUpdateNamesUnchanged(t *testing.T, root string, before map[string]installationEntry, metadata map[string]updateNamesFileMetadata) {
	t.Helper()
	requireUnchangedInstallation(t, root, before)
	if !maps.Equal(metadata, updateNamesMetadata(t, root)) {
		t.Fatal("names read changed an object's size, modification time or status change time")
	}
}
