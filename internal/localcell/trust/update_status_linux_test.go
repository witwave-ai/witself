package trust

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// A reading looks at the three records when it opens the view and in each of its
// two checks.
const (
	updateStatusOpened  = 3
	updateStatusChecked = 2 * updateStatusOpened
	updateStatusRead    = 3 * updateStatusOpened
)

func TestObserveUpdateStatusMatchesHost(t *testing.T) {
	installationHoldUser(t)
	root, _, _, _ := updateReadFixture(t)
	host, pair := updateHostFixture(t, root)
	var want UpdateObservation
	var settled UpdateHandoffSettlement
	requireInstallationPublishFixture(t, WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
		func(o UpdateObservation, _ func(HandoffJournal) error, _ func(UpdatePublicationRecord) UpdatePublicationEvidence) error {
			want, settled = o, o.SettleHandoff()
			if _, good := o.SettledHandoff(settled); !good {
				t.Fatal("the host's own settlement is not proved")
			}
			return nil
		}))
	before, metadata := installationSnapshot(t, root), updateNamesMetadata(t, root)
	got, err := ObserveUpdateStatus(t.Context(), root, testInstallationID)
	requireInstallationPublishFixture(t, err)
	typ := reflect.TypeFor[UpdateObservation]()
	for i := range typ.NumField() {
		if field := typ.Field(i); field.IsExported() &&
			!reflect.DeepEqual(reflect.ValueOf(got).Field(i).Interface(), reflect.ValueOf(want).Field(i).Interface()) {
			t.Errorf("the passive observation differs from the host's in %s", field.Name)
		}
	}
	refused := got.SettleHandoff()
	if refused.FirstError != ReasonStateInvalid || refused.Stages != (UpdatePublicationStages{}) {
		t.Error("the passive observation settled the journal")
	}
	for _, settlement := range []UpdateHandoffSettlement{refused, settled} {
		if _, good := got.SettledHandoff(settlement); good {
			t.Error("the passive observation accepted a settlement")
		}
	}
	requireUpdateNamesUnchanged(t, root, before, metadata)
}

func TestObserveUpdateStatusNames(t *testing.T) {
	for _, row := range []struct {
		name           string
		setup          func(*testing.T, updateProjectionFixture)
		entry, binding update.NextVersion
	}{
		{"source_entry", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.source))
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextOriginal, update.NextResult},
		{"source_binding", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			f.putRecord(t, f.record(f.source, 4))
		}, update.NextResult, update.NextOriginal},
		{"target_names", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.source))
			f.putRecord(t, f.record(f.source, 4))
			requireInstallationPublishFixture(t, f.run(t, nil, f.entry))
			requireInstallationPublishFixture(t, f.run(t, nil, f.binding))
		}, update.NextResult, update.NextResult},
		{"binding_not_applicable", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
		}, update.NextResult, update.NextNotApplicable},
		{"entry_missing", func(t *testing.T, f updateProjectionFixture) {
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextMissingVersion, update.NextResult},
		{"binding_missing", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			f.descriptor(t, false)
		}, update.NextResult, update.NextMissingVersion},
		{"stranger_entry", func(t *testing.T, f updateProjectionFixture) {
			f.putRecord(t, f.record(f.target, 4))
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, installationEntryName), []byte("foreign"), 0o600))
		}, update.NextOtherVersion, update.NextResult},
		{"unknown_generation_entry", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, installationEntryText(updateNamesAbsentTarget, f.target.Host))
			f.putRecord(t, f.record(f.target, 4))
		}, update.NextOtherVersion, update.NextResult},
		{"wrong_binding_revision", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			binding := f.record(f.target, 4)
			binding.ActivationRevision++
			f.putRecord(t, binding)
		}, update.NextResult, update.NextOtherVersion},
		{"foreign_descriptor", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			raw := bindingTestDescriptor(`"adapter":"launchd",`, f.source.Name, filepath.Join(f.root, installationEntryName))
			bindingTestPut(t, f.root, bindingTestDescriptorName, raw)
		}, update.NextResult, update.NextOtherVersion},
		{"damaged_binding", func(t *testing.T, f updateProjectionFixture) {
			f.putEntry(t, updateProjectionText(f.target))
			bindingTestPut(t, f.root, servicebinding.FileName, "{")
		}, update.NextResult, update.NextOtherVersion},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			row.setup(t, f)
			before, metadata := installationSnapshot(t, f.root), updateNamesMetadata(t, f.root)
			// The session and the fixture keep every lock of the installation meanwhile.
			requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
				held, err := s.Observe()
				requireInstallationPublishFixture(t, err)
				entry, binding, err := s.ObserveNames(held, f.source.Name, f.target.Name, f.member)
				if entry != row.entry || binding != row.binding || err != nil {
					t.Fatalf("session names = %q, %q, error %v", entry, binding, err)
				}
				seen, err := ObserveUpdateStatus(t.Context(), f.root, testInstallationID)
				requireInstallationPublishFixture(t, err)
				entry, binding, err = seen.ObserveNames(f.source.Name, f.target.Name, f.member)
				if entry != row.entry || binding != row.binding || err != nil {
					t.Errorf("passive names = %q, %q, error %v, want %q, %q", entry, binding, err, row.entry, row.binding)
				}
				return nil
			}))
			requireUpdateNamesUnchanged(t, f.root, before, metadata)
		})
	}
}

func TestObserveUpdateStatusNamesKeepJournal(t *testing.T) {
	setup := func(t *testing.T) updateProjectionFixture {
		f := newUpdateProjectionFixture(t)
		f.putEntry(t, updateProjectionText(f.target))
		f.putRecord(t, f.record(f.target, 4))
		return f
	}
	t.Run("replaced", func(t *testing.T) {
		f := setup(t)
		seen, err := ObserveUpdateStatus(t.Context(), f.root, testInstallationID)
		requireInstallationPublishFixture(t, err)
		// The same bytes in another file are another record.
		replaceUpdateHostJournal(t, f.root, f.journal)
		entry, binding, err := seen.ObserveNames(f.source.Name, f.target.Name, f.member)
		if entry != "" || binding != "" || err != ReasonStateInvalid {
			t.Fatalf("names beside a replaced journal = %q, %q, error %v", entry, binding, err)
		}
	})
	t.Run("one_reading", func(t *testing.T) {
		f := setup(t)
		looks, broken := 0, false
		seen, err := observeUpdateStatus(t.Context(), f.root, testInstallationID, func(path string) (os.FileInfo, error) {
			looks++
			if broken {
				return nil, os.ErrNotExist
			}
			return os.Lstat(path)
		})
		requireInstallationPublishFixture(t, err)
		looks, broken = 0, true
		entry, binding, err := seen.ObserveNames(f.source.Name, f.target.Name, f.member)
		if entry != "" || binding != "" || err != ReasonInstallationInvalid || looks != 1 {
			t.Fatalf("names = %q, %q, error %v after %d looks, want one", entry, binding, err, looks)
		}
	})
}

func TestObserveUpdateStatusBesidePeers(t *testing.T) {
	installationHoldUser(t)
	root, _, _, _ := updateReadFixture(t)
	pair := updateHostPair(t, updateHostCell(t, root))
	marker, err := HoldInstallation(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, marker.Close()) })
	places := InstallationFenceLocations(root)
	for _, place := range places {
		guard, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, guard.Close()) })
	}
	if len(places) != 4 {
		t.Fatalf("%d fences are held, want all four", len(places))
	}
	before, metadata := installationSnapshot(t, root), updateNamesMetadata(t, root)
	got, err := ObserveUpdateStatus(t.Context(), root, testInstallationID)
	if err != nil || got.Activated != updateReadActivated || got.Activating != updateReadActivating {
		t.Fatalf("held locks changed the passive observation: %v", err)
	}
	if entry, binding, err := got.ObserveNames(updateReadActivated, updateReadActivating, update.HostMember{}); entry != "" || binding != "" || err != nil {
		t.Errorf("names beside an activating row = %q, %q, error %v", entry, binding, err)
	}
	requireUpdateNamesUnchanged(t, root, before, metadata)
	for _, place := range places {
		other, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
		_ = other.Close()
		if err != lockfile.ErrBusy {
			t.Errorf("a peer lost its fence: %v", err)
		}
	}
	if other, err := HoldInstallation(t.Context(), root); err != ReasonInstallationBusy {
		_ = other.Close()
		t.Errorf("a peer lost the installation record: %v", err)
	}
	cell, err := localcell.New(localcell.Config{Root: root})
	requireInstallationPublishFixture(t, err)
	if other, err := cell.HoldUpdate(t.Context()); err == nil {
		_ = other.Close()
		t.Error("a peer lost the operation pair")
	}
	requireInstallationPublishFixture(t, pair.RevalidatePair(t.Context(), root))
}

func TestObserveUpdateStatusRetries(t *testing.T) {
	installationHoldUser(t)
	root, _, _, _ := updateReadFixture(t)
	// A writer replaced this record: its file has no name any more.
	path := filepath.Join(root, "payload", "handoff.json.replaced")
	requireInstallationPublishFixture(t, os.WriteFile(path, nil, 0o600))
	file, err := os.Open(path)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { _ = file.Close() })
	requireInstallationPublishFixture(t, os.Remove(path))
	replaced, err := file.Stat()
	requireInstallationPublishFixture(t, err)
	const strict = updateStatusOpened + installationRecordLooks // Opening accepts one replaced record.
	for _, row := range []struct {
		name  string
		look  func(look int, cancel func(), path string) (os.FileInfo, error)
		want  error
		looks int
	}{
		{"untouched", func(_ int, _ func(), path string) (os.FileInfo, error) { return os.Lstat(path) }, nil, updateStatusRead},
		{"fails_once", func(look int, _ func(), path string) (os.FileInfo, error) {
			if look > updateStatusOpened && look <= strict {
				return replaced, nil
			}
			return os.Lstat(path)
		}, nil, strict + updateStatusRead},
		{"fails_always", func(int, func(), string) (os.FileInfo, error) { return nil, os.ErrNotExist }, ReasonInstallationInvalid, 8},
		{"ends_while_reading", func(look int, cancel func(), path string) (os.FileInfo, error) {
			if look == updateStatusChecked {
				cancel()
			}
			return os.Lstat(path)
		}, ReasonStateIO, updateStatusChecked},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			looks := 0
			got, err := observeUpdateStatus(ctx, root, testInstallationID, func(path string) (os.FileInfo, error) {
				looks++
				return row.look(looks, cancel, path)
			})
			if err != row.want || looks != row.looks {
				t.Errorf("error %v after %d looks, want %v after %d", err, looks, row.want, row.looks)
			}
			if err != nil && !reflect.DeepEqual(got, UpdateObservation{}) || err == nil && got.Activated != updateReadActivated {
				t.Error("the observation does not fit its error")
			}
		})
	}
	t.Run("ended_before", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		looks := 0
		if _, err := observeUpdateStatus(ctx, root, testInstallationID, updateStatusCounted(&looks)); err != ReasonStateIO || looks != updateStatusOpened {
			t.Errorf("error %v after %d looks of an ended context", err, looks)
		}
	})
	t.Run("damaged", func(t *testing.T) {
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte("{"), 0o600))
		_, want := loadHandoff(root)
		if want == nil || want == ReasonStateIO || want == ReasonInstallationInvalid {
			t.Fatalf("the damaged journal has no reason of its own: %v", want)
		}
		looks := 0
		if _, err := observeUpdateStatus(t.Context(), root, testInstallationID, updateStatusCounted(&looks)); err != want || looks != updateStatusChecked {
			t.Errorf("error %v after %d looks, want %v at the first try", err, looks, want)
		}
	})
}

func updateStatusCounted(looks *int) installationLook {
	return func(path string) (os.FileInfo, error) {
		*looks++
		return os.Lstat(path)
	}
}

func TestObserveUpdateStatusIdentity(t *testing.T) {
	installationHoldUser(t)
	root, _, _, _ := updateReadFixture(t)
	t.Run("another_id", func(t *testing.T) {
		if _, err := ObserveUpdateStatus(t.Context(), root, "lc_ponmlkjihgfedcba"); err != ReasonInstallationInvalid {
			t.Errorf("another installation answered: %v", err)
		}
	})
	t.Run("lock_gone", func(t *testing.T) {
		place := InstallationFenceLocations(root)[0]
		defer changeUpdateHostName(t, filepath.Join(place.Dir, place.Name), false)()
		if _, err := ObserveUpdateStatus(t.Context(), root, testInstallationID); err != ReasonInstallationInvalid {
			t.Errorf("an installation without its lock answered: %v", err)
		}
	})
	t.Run("root_replaced", func(t *testing.T) {
		// The copy is the same installation at the same path, in another folder.
		other, aside := root+".other", root+".aside"
		requireInstallationPublishFixture(t, os.CopyFS(other, os.DirFS(root)))
		requireInstallationPublishFixture(t, filepath.WalkDir(other, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return os.Chmod(path, 0o600)
		}))
		looks := 0
		_, err := observeUpdateStatus(t.Context(), root, testInstallationID, func(path string) (os.FileInfo, error) {
			info, err := os.Lstat(path)
			// Behind the last look of each first check.
			if looks++; looks%updateStatusChecked == 0 {
				requireInstallationPublishFixture(t, errors.Join(os.Rename(root, aside), os.Rename(other, root), os.Rename(aside, other)))
			}
			return info, err
		})
		if err != ReasonInstallationInvalid || looks != 8*updateStatusChecked {
			t.Errorf("a replaced root gave error %v after %d looks", err, looks)
		}
	})
}
