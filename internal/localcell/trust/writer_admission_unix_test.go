//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func requireWritersRefused(ctx context.Context, t *testing.T, f payloadFixtureInput, root, parent string, want Reason) {
	t.Helper()
	name := "stable-1-" + digestBytes(f.set.Document)[:16]
	receipt := channelTestReceipt(root, "shell")
	receipt.OwnedPaths = nil
	before := installationSnapshot(t, parent)
	for _, row := range []struct {
		name string
		run  func() error
	}{
		{"stage", func() error {
			_, err := StageGeneration(ctx, f.v, f.state, f.set, f.components, f.archives, root)
			return err
		}},
		{"activate", func() error { _, _, err := Activate(ctx, root, name, f.clock); return err }},
		{"inspect", func() error { _, err := InspectHandoff(ctx, root); return err }},
		{"discard", func() error { return DiscardPendingActivation(ctx, root, name, HandoffPredecessor{}) }},
		{"retire", func() error { return Retire(ctx, root, name) }},
		{"republish", func() error { _, err := Republish(ctx, root, testInstallationID, allowRepublish); return err }},
		{"receipt", func() error { return WriteChannelReceipt(ctx, root, receipt) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := row.run(); err != want {
				t.Fatalf("writer admission returned %s, want %s", reasonOf(err), want)
			}
			requireUnchangedInstallation(t, parent, before)
		})
	}
}

func TestInstallationWriterAdmission(t *testing.T) {
	t.Run("unclean-receipt-root", func(t *testing.T) {
		root := installedRoot(t)
		r := channelTestReceipt(root, "shell")
		if err := WriteChannelReceipt(t.Context(), root+"/.", r); err != ReasonChannelReceiptInvalid {
			t.Fatalf("unclean receipt write root returned %s", reasonOf(err))
		}
		if _, err := ReadChannelReceipt(root + "/."); err != ReasonChannelReceiptInvalid {
			t.Fatalf("unclean receipt read root returned %s", reasonOf(err))
		}
	})
	f := payloadInput(t)
	for _, kind := range []string{"absent", "empty", "legacy", "partial", "linked", "public", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			parent := installationParent(t)
			root := filepath.Join(parent, "cell")
			want := ReasonInstallationInvalid
			ctx := t.Context()
			switch kind {
			case "absent":
				want = ReasonStateIO
			case "empty":
				requireInstallationPublishFixture(t, os.Mkdir(root, 0700))
			case "legacy":
				createTestInstallation(t, root)
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, installationMarker)))
				for _, name := range sessionFenceTestNames() {
					requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, name)))
				}
			case "partial":
				createTestInstallation(t, root)
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, ".service-host.lock")))
			case "linked":
				createTestInstallation(t, root)
				alias := filepath.Join(parent, "alias")
				requireInstallationPublishFixture(t, os.Symlink(parent, alias))
				root = filepath.Join(alias, "cell")
				requireWriterRoundTrip(t, root)
				want = ReasonStateIO
			case "public":
				createTestInstallation(t, root)
				requireInstallationPublishFixture(t, os.Chmod(root, 0755))
				want = ReasonStateIO
			case "cancelled":
				createTestInstallation(t, root)
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = ReasonStateIO
			}
			requireWritersRefused(ctx, t, f, root, parent, want)
			if kind == "cancelled" {
				return
			}
			before := installationSnapshot(t, parent)
			if _, err := ReadInstallationTrust(root); err != want {
				t.Fatalf("trust read returned %s, want %s", reasonOf(err), want)
			}
			if _, err := observeHostStart(ctx, root, "stable-1-0000000000000001", ""); err != want {
				t.Fatalf("host admission returned %s, want %s", reasonOf(err), want)
			}
			requireUnchangedInstallation(t, parent, before)
		})
	}
}

func TestInstallationWriterMissingRecord(t *testing.T) {
	t.Run("channel-directory", func(t *testing.T) {
		root := installedRoot(t)
		requireInstallationPublishFixture(t, os.RemoveAll(filepath.Join(root, "channel")))
		if _, err := ReadChannelReceipt(root); err != ReasonInstallationInvalid {
			t.Fatal("missing channel directory read as undeclared")
		}
	})
	t.Run("marker-lookup", func(t *testing.T) {
		// A file as the parent makes the marker lookup fail with ENOTDIR,
		// even for privileged callers. Exercise the missing-receipt decision
		// directly because the public entry point first validates the root.
		root := filepath.Join(installedRoot(t), installationMarker)
		if _, err := os.Lstat(filepath.Join(root, installationMarker)); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture did not force a marker lookup error")
		}
		if _, err := missingChannelReceipt(root); err != ReasonInstallationInvalid {
			t.Fatal("marker lookup failure read as undeclared")
		}
	})
	f := payloadInput(t)
	for _, name := range installationRecordNames() {
		t.Run(filepath.Base(name), func(t *testing.T) {
			root := installedRoot(t)
			requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, name)))
			before := installationSnapshot(t, root)
			requireWritersRefused(t.Context(), t, f, root, root, ReasonInstallationInvalid)
			if _, err := ReadInstallationTrust(root); err != ReasonInstallationInvalid {
				t.Fatal("trust reader accepted incomplete installation")
			}
			if _, err := observeHostStart(t.Context(), root, "stable-1-0000000000000001", ""); err != ReasonInstallationInvalid {
				t.Fatal("host accepted incomplete installation")
			}
			switch name {
			case "payload/handoff.json":
				if _, err := loadHandoff(root); err != ReasonInstallationInvalid {
					t.Fatal("missing journal read as empty")
				}
			case "trust/trust-state.json":
				if _, err := loadTrustState(filepath.Join(root, "trust"), true); err != ReasonInstallationInvalid {
					t.Fatal("missing trust read as empty")
				}
			case "channel/receipt.json":
				if _, err := ReadChannelReceipt(root); err != ReasonInstallationInvalid {
					t.Fatal("missing receipt read as undeclared")
				}
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestInstallationWriterLocation(t *testing.T) {
	f := payloadInput(t)
	parent := installationParent(t)
	root := filepath.Join(parent, "cell")
	createTestInstallation(t, root)
	link := filepath.Join(parent, "alias")
	requireInstallationPublishFixture(t, os.Symlink(root, link))
	t.Chdir(parent)
	c := f.components[0]
	extract := func(dir string) error { return ExtractVerified(t.Context(), f.archives[c.Role], c, dir) }
	before := installationSnapshot(t, parent)
	if err := ExtractVerified(t.Context(), "", Component{}, root); err != ExtractInvalidInventory {
		t.Fatalf("directory refusal masked invalid inventory (%s)", reasonOf(err))
	}
	for _, spelling := range []string{link + "/", link + "/."} {
		if _, err := NewFileState(spelling); err != ReasonInstallationManaged {
			t.Fatalf("managed directory link returned %s", reasonOf(err))
		}
		if err := extract(spelling); err != ReasonInstallationManaged {
			t.Fatalf("managed extraction link returned %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, parent, before)
	}
	for _, base := range []string{".", "payload", "trust", "channel"} {
		for _, target := range []string{filepath.Join(root, base), filepath.Join(root, base, "new"), filepath.Join(root, base, "missing", "new"), filepath.Join(link, base, "new"), filepath.Join("cell", base, "new"), filepath.Join(root, base) + "/alias/../new"} {
			if state, err := NewFileState(target); state != nil || err != ReasonInstallationManaged {
				t.Fatalf("managed state location returned %s", reasonOf(err))
			}
			if err := extract(target); err != ReasonInstallationManaged {
				t.Fatalf("managed extraction location returned %s", reasonOf(err))
			}
			requireUnchangedInstallation(t, parent, before)
		}
	}
	for _, target := range []string{"", link, filepath.Join(root, installationMarker)} {
		if _, err := NewFileState(target); err != ReasonStateIO {
			t.Fatal("unsafe state path reason changed")
		}
		if extract(target) != ExtractStagingNotFresh {
			t.Fatal("unsafe extraction path reason changed")
		}
	}
	// The kernel would follow this link into payload and then walk up to
	// the installation root. Joining cleans it to a sibling of the installation.
	requireInstallationPublishFixture(t, os.Symlink(filepath.Join(root, "payload"), "jump"))
	inside := installationSnapshot(t, root)
	state, err := NewFileState("jump/../state")
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, state.Update(func(next *StateSnapshot) error { next.RootSequence = 2; return nil }))
	requireInstallationPublishFixture(t, extract("jump/../unpacked"))
	requireInstallationPublishFixture(t, RecheckInventory("unpacked", c))
	if _, err := os.Stat("state/trust-state.json"); err != nil {
		t.Fatal("relative state did not use checked spelling")
	}
	requireUnchangedInstallation(t, root, inside)
	outside, err := NewFileState("later")
	requireInstallationPublishFixture(t, err)
	createTestInstallation(t, filepath.Join(parent, "later"))
	prior := installationSnapshot(t, parent)
	if err := outside.Update(func(*StateSnapshot) error { t.Fatal("managed state reached update callback"); return nil }); err != ReasonInstallationManaged {
		t.Fatal("open adapter crossed into installation")
	}
	requireUnchangedInstallation(t, parent, prior)
	t.Run("before-lock", func(t *testing.T) {
		later := filepath.Join(installationParent(t), "future")
		dir := filepath.Join(later, "trust")
		state, err := NewFileState(dir)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, os.Remove(dir))
		createTestInstallation(t, later)
		before := installationSnapshot(t, later)
		// A late check would collide with the permanent .trust-state.lock.
		err = state.Update(func(*StateSnapshot) error { t.Fatal("managed update reached callback"); return nil })
		if err != ReasonInstallationManaged {
			t.Fatalf("standalone update reached installation lock (%s)", reasonOf(err))
		}
		requireUnchangedInstallation(t, later, before)
	})
}

func TestInstallationWriterStandaloneSpelling(t *testing.T) {
	for _, spelling := range []string{"../state", ".", "link/", "link/."} {
		t.Run(spelling, func(t *testing.T) {
			parent := installationParent(t)
			wd := filepath.Join(parent, "physical", "work")
			requireInstallationPublishFixture(t, os.MkdirAll(wd, 0700))
			link := filepath.Join(parent, "link")
			requireInstallationPublishFixture(t, os.Symlink(wd, link))
			target := wd
			if spelling == "../state" {
				target = filepath.Join(parent, "physical", "state")
			}
			original, err := NewFileState(target)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, original.Update(func(s *StateSnapshot) error {
				s.RootSequence = 7
				return nil
			}))
			if spelling == "../state" || spelling == "." {
				t.Chdir(link)
			} else {
				t.Chdir(parent)
			}
			state, err := NewFileState(spelling)
			if err != nil {
				t.Fatalf("directory spelling refused (%s)", reasonOf(err))
			}
			requireInstallationPublishFixture(t, state.Update(func(s *StateSnapshot) error {
				if s.RootSequence != 7 {
					t.Fatal("directory spelling lost the high-water mark")
				}
				s.RootSequence++
				return nil
			}))
			got, err := original.Load()
			if err != nil || got.RootSequence != 8 {
				t.Fatal("state update missed the physical directory")
			}
			if _, err := os.Stat(filepath.Join(parent, "state")); !os.IsNotExist(err) {
				t.Fatal("created a second state at the logical parent")
			}
		})
	}
}

func TestInstallationWriterHostRead(t *testing.T) {
	for _, change := range []string{"second-link", "trust-mode"} {
		t.Run(change, func(t *testing.T) {
			f := activatedHostStartFixture(t)
			calls := 0
			got, err := observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity, func(root string) (ChannelReceipt, error) {
				r, err := ReadChannelReceipt(root)
				calls++
				if calls == 2 {
					if change == "second-link" {
						requireInstallationPublishFixture(t, os.Link(filepath.Join(root, "channel", "receipt.json"), filepath.Join(root, "second")))
					} else {
						requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, "trust"), 0500))
					}
				}
				return r, err
			}, nil)
			if calls != 2 {
				t.Fatal("host did not finish exactly two receipt reads")
			}
			assertHostStartRefused(t, change, got, err, ReasonInstallationInvalid)
		})
	}
	f := activatedHostStartFixture(t)
	release := holdTestLock(t, filepath.Join(f.root, ".service-host.lock"))
	defer release()
	before := installationSnapshot(t, f.root)
	for _, reason := range []Reason{ReasonStateIO, ReasonInstallationInvalid} {
		t.Run("single-read-"+string(reason), func(t *testing.T) {
			calls := 0
			got, err := observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity, func(string) (ChannelReceipt, error) {
				calls++
				return ChannelReceipt{}, reason
			}, nil)
			if calls != 1 {
				t.Fatal("host retried a fenced read")
			}
			assertHostStartRefused(t, "single read", got, err, reason)
		})
	}
	got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
	assertHostStartAccepted(t, f, got, err)
	state, err := ReadInstallationTrust(f.root)
	if err != nil || !reflect.DeepEqual(state, f.generation.Trust) {
		t.Fatal("unfenced trust reader lost committed state")
	}
	requireUnchangedInstallation(t, f.root, before)
	for _, lock := range InstallationFenceLocations(f.root) {
		path := filepath.Join(lock.Dir, lock.Name)
		for _, late := range []bool{false, true} {
			calls := 0
			invalidate := func() { requireInstallationPublishFixture(t, os.Chmod(path, 0644)) }
			if !late {
				invalidate()
			}
			_, err := observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity, func(root string) (ChannelReceipt, error) {
				calls++
				if calls == 2 {
					invalidate()
				}
				return ReadChannelReceipt(root)
			}, nil)
			if err != ReasonInstallationInvalid || (!late && calls != 0) || (late && calls != 2) {
				t.Fatal("lock metadata was not checked around host reads")
			}
			requireInstallationPublishFixture(t, os.Chmod(path, 0600))
		}
	}
	marker := filepath.Join(f.root, installationMarker)
	calls := 0
	got, err = observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity, func(root string) (ChannelReceipt, error) {
		calls++
		if calls == 2 {
			requireInstallationPublishFixture(t, os.Remove(marker))
			before = installationSnapshot(t, root)
		}
		return ReadChannelReceipt(root)
	}, nil)
	if calls != 2 {
		t.Fatal("did not reach final host reads")
	}
	assertHostStartRefused(t, "marker disappeared", got, err, ReasonInstallationInvalid)
	requireUnchangedInstallation(t, f.root, before)
	got, err = observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
	assertHostStartRefused(t, "marker absent", got, err, ReasonInstallationInvalid)
	requireUnchangedInstallation(t, f.root, before)
}

func TestInstallationWriterClose(t *testing.T) {
	for _, operationErr := range []error{nil, ReasonChannelRevision} {
		root := installedRoot(t)
		err := withWriterSession(t.Context(), root, func(s *writerSession) error {
			if err := writeChannelReceipt(t.Context(), s, channelTestReceipt(root, "shell")); err != nil {
				t.Fatal("receipt did not commit")
			}
			requireInstallationPublishFixture(t, s.fences.guards[0].Close())
			return operationErr
		})
		if operationErr == nil && err != ReasonInstallationInvalid || operationErr != nil && err != operationErr {
			t.Fatal("close error precedence changed")
		}
		if r, err := ReadChannelReceipt(root); err != nil || r.Revision != 1 {
			t.Fatal("close failure lost committed receipt")
		}
		requireWriterRoundTrip(t, root)
	}
}

func TestInstallationWriterUnfencedRead(t *testing.T) {
	t.Run("foreign-replacement", func(t *testing.T) {
		info, err := os.Lstat(filepath.Join(installedRoot(t), "trust", "trust-state.json"))
		requireInstallationPublishFixture(t, err)
		if installationFileOrReplaced(linkedInstallationInfo{foreignInstallationInfo{info}, 0}) {
			t.Fatal("unlinked foreign record accepted as a replacement")
		}
	})
	t.Run("retry", func(t *testing.T) {
		root := installedRoot(t)
		path := filepath.Join(root, "trust", "trust-state.json")
		synctest.Test(t, func(t *testing.T) {
			// Force state_io on a structurally sound but oversized record.
			// The eighth attempt must reopen the view and see the missing marker.
			requireInstallationPublishFixture(t, os.Truncate(path, maxStateBytes+1))
			marker := filepath.Join(root, installationMarker)
			start := time.Now()
			time.AfterFunc(6500*time.Microsecond, func() {
				if os.Rename(marker, marker+".away") != nil {
					t.Error("cannot move marker")
				}
			})
			if _, err := ReadInstallationTrust(root); err != ReasonInstallationInvalid || time.Since(start) != 7*time.Millisecond {
				t.Fatalf("trust retries returned %s after %v", reasonOf(err), time.Since(start))
			}
			start = time.Now()
			time.AfterFunc(time.Microsecond, func() {
				if os.Rename(marker+".away", marker) != nil || os.Truncate(path, 0) != nil {
					t.Error("cannot restore fixture")
				}
			})
			// installation_invalid is retryable. Malformed JSON is final.
			if _, err := ReadInstallationTrust(root); err != ReasonStateInvalid || time.Since(start) != time.Millisecond {
				t.Fatalf("trust retry after marker change returned %s after %v", reasonOf(err), time.Since(start))
			}
		})
	})
	root := installedRoot(t)
	err := withWriterSession(t.Context(), root, func(s *writerSession) error {
		before := installationSnapshot(t, root)
		got, err := ReadInstallationTrust(root)
		if err != nil || !reflect.DeepEqual(got, emptyState()) {
			t.Fatal("reader contended with writer or changed empty state")
		}
		requireUnchangedInstallation(t, root, before)
		for _, path := range sessionFenceTestNames() {
			requireSessionFenceProbe(t.Context(), t, filepath.Join(s.root, path), lockfile.ErrBusy)
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
}

func holdTestLock(t *testing.T, path string) func() {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), filepath.Dir(path), filepath.Base(path))
	if err != nil {
		t.Fatal("cannot hold fixture lock")
	}
	return func() {
		if guard.Close() != nil {
			t.Fatal("cannot release fixture lock")
		}
	}
}
