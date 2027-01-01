//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	updateLandOldPayload = "database A"
	updateLandNewPayload = "database B"
)

func updateLandTreeDigest(t *testing.T, root string) string {
	t.Helper()
	dir, err := os.Open(root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	digest, err := digestUpdateLandTree(t.Context(), dir)
	updateHoldCheck(t, err)
	return digest
}

func TestUpdateLandTreeDigestCanonical(t *testing.T) {
	root := t.TempDir()
	updateHoldCheck(t, os.Chmod(root, 0o700))
	updateHoldCheck(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, "a", "x"), []byte("three"), 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, "a-b"), nil, 0o600))
	empty, payload := sha256.Sum256(nil), sha256.Sum256([]byte("three"))
	canonical := fmt.Sprintf("%q 16384 700 0 %x\n%q 16384 700 0 %x\n%q 32768 600 0 %x\n%q 32768 600 5 %x\n",
		".", empty, "a", empty, "a-b", empty, "a/x", payload)
	if updateLandTreeDigest(t, root) != updateLandFixtureDigest([]byte(canonical)) {
		t.Fatal("canonical tree record differs")
	}
}

func TestUpdateLandTreeDigestMembers(t *testing.T) {
	for _, row := range []struct {
		name   string
		before string
		alter  func(string) error
	}{
		{"name", "same", func(file string) error { return os.Rename(file, file+" moved") }},
		{"mode", "same", func(file string) error { return os.Chmod(file, 0o600) }},
		{"kind", "", func(file string) error {
			if err := os.Remove(file); err != nil {
				return err
			}
			return os.Mkdir(file, 0o700)
		}},
		{"size", "same", func(file string) error { return os.Truncate(file, 5) }},
		{"bytes", "same", func(file string) error { return os.WriteFile(file, []byte("else"), 0o700) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "member")
			updateHoldCheck(t, os.WriteFile(file, []byte(row.before), 0o700))
			before := updateLandTreeDigest(t, root)
			updateHoldCheck(t, row.alter(file))
			if updateLandTreeDigest(t, root) == before {
				t.Fatal("changed member kept the original digest")
			}
		})
	}
}

func TestUpdateLandTreeDigestStable(t *testing.T) {
	parent := t.TempDir()
	root, renamed, copied := filepath.Join(parent, "root"), filepath.Join(parent, "renamed"), filepath.Join(parent, "copy")
	updateLandFixtureTree(t, root, updateLandOldPayload)
	want := updateLandTreeDigest(t, root)
	held, err := os.Open(root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, held.Close()) }()
	updateHoldCheck(t, os.Rename(root, renamed))
	updateLandFixtureTree(t, root, updateLandNewPayload)
	got, err := digestUpdateLandTree(t.Context(), held)
	updateHoldCheck(t, err)
	if got != want {
		t.Fatal("digest followed the reused name of an opened tree")
	}
	if updateLandTreeDigest(t, renamed) != want {
		t.Fatal("rename changed the tree digest")
	}
	updateLandFixtureTree(t, copied, updateLandOldPayload)
	if updateLandTreeDigest(t, copied) != want {
		t.Fatal("independent copy changed the tree digest")
	}
}

func TestUpdateLandTreeDigestIgnoresTimestamps(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pg")
	updateLandFixtureTree(t, root, updateLandOldPayload)
	want := updateLandTreeDigest(t, root)
	past := time.Unix(100, 0)
	updateHoldCheck(t, os.Chtimes(filepath.Join(root, "payload"), past, past))
	updateHoldCheck(t, os.Chtimes(root, past, past))
	if updateLandTreeDigest(t, root) != want {
		t.Fatal("new times changed the tree digest")
	}
}

func TestUpdateLandTreeRejectsUnsafeMembers(t *testing.T) {
	for _, kind := range []string{"symbolic link", "second link", "FIFO", "foreign owner", "mount"} {
		t.Run(kind, func(t *testing.T) {
			outside := filepath.Join(t.TempDir(), "outside")
			updateHoldCheck(t, os.WriteFile(outside, nil, 0o600))
			root := t.TempDir()
			member := filepath.Join(root, "member")
			switch kind {
			case "symbolic link":
				updateHoldCheck(t, os.WriteFile(filepath.Join(root, "inside"), nil, 0o600))
				updateHoldCheck(t, os.Symlink("inside", member))
			case "second link":
				updateHoldCheck(t, os.Link(outside, member))
			case "FIFO":
				updateHoldCheck(t, unix.Mkfifo(member, 0o600))
			case "foreign owner":
				updateHoldCheck(t, os.WriteFile(member, nil, 0o600))
				uid := 65534
				if uid == os.Geteuid() {
					uid--
				}
				if err := os.Chown(member, uid, -1); err != nil {
					t.Skip("requires permission to change file owner")
				}
			case "mount":
				updateHoldCheck(t, os.WriteFile(member, nil, 0o600))
				if err := unix.Mount(outside, member, "", unix.MS_BIND, ""); err != nil {
					t.Skip("requires permission to bind mount a test file")
				}
				t.Cleanup(func() { updateHoldCheck(t, unix.Unmount(member, 0)) })
			}
			dir, err := os.Open(root)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, dir.Close()) }()
			if _, err := digestUpdateLandTree(t.Context(), dir); err != errUpdateLandDirectory {
				t.Fatal("unsafe member did not refuse")
			}
		})
	}
}

func TestUpdateLandTreeReadChange(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "member")
	updateHoldCheck(t, os.WriteFile(file, []byte("same"), 0o600))
	old := time.Unix(100, 0)
	updateHoldCheck(t, os.Chtimes(file, old, old))
	dir, err := os.Open(root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	err = walkUpdateTree(t.Context(), dir, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error {
		if f.Name() == "member" {
			if _, err := io.Copy(io.Discard, f); err != nil {
				return err
			}
			return os.WriteFile(file, []byte("else"), 0o600)
		}
		return nil
	})
	if err != errUpdateLandIdentity {
		t.Fatal("change during member read did not refuse")
	}
}

func TestUpdateLandTreeSyncAndCancellation(t *testing.T) {
	root := t.TempDir()
	updateHoldCheck(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, "a", "x"), nil, 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, "b"), nil, 0o600))
	dir, err := os.Open(root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	t.Run("sync children first", func(t *testing.T) {
		var synced []string
		updateHoldCheck(t, walkUpdateTree(t.Context(), dir, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error {
			synced = append(synced, f.Name())
			return f.Sync()
		}))
		if !slices.Equal(synced, []string{"a/x", "a", "b", "."}) {
			t.Fatal("members were not synced before their parents")
		}
	})
	t.Run("sync failure", func(t *testing.T) {
		err := walkUpdateTree(t.Context(), dir, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error {
			if f.Name() != "a/x" {
				t.Fatal("continued after the failed sync")
			}
			return unix.ENOSPC
		})
		if err != unix.ENOSPC {
			t.Fatal("sync failure did not refuse")
		}
	})
	t.Run("cancellation between files", func(t *testing.T) {
		b := filepath.Join(root, "b")
		updateHoldCheck(t, os.Remove(b))
		updateHoldCheck(t, unix.Mkfifo(b, 0o600))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := walkUpdateTree(ctx, dir, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error {
			if f.Name() == "a" {
				cancel()
			}
			return f.Sync()
		})
		if err != context.Canceled {
			t.Fatal("cancellation did not end the walk")
		}
	})
	t.Run("cancellation before sync", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		nested, err := os.Open(filepath.Join(root, "a"))
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, nested.Close()) }()
		err = walkUpdateTree(ctx, nested, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error {
			if f.Name() != "x" {
				t.Fatal("sync after cancellation")
			}
			cancel()
			return f.Sync()
		})
		if err != context.Canceled {
			t.Fatal("cancellation did not refuse sync")
		}
	})
}

type updateLandFixture struct {
	store       updateStore
	host        *lockfile.Guard
	ticket      update.MoveTicket
	ticketBytes []byte
	ticketInfo  os.FileInfo
	parent      string
	places      [3]string
	inputs      [2]os.FileInfo
	manifest    []byte
}

func newUpdateLandFixture(t *testing.T) *updateLandFixture {
	t.Helper()
	f := &updateLandFixture{store: newUpdateStoreFixture(t)}
	preparation := updateStorePreparationFixture(t, &f.store)
	updateHoldCheck(t, f.store.publishUpdatePreparation(t.Context(), preparation))
	cell := f.store.cell
	f.setUpDisk(t, cell.cfg.Root, preparation.OperationID)
	f.ticket.InstallationID = f.store.scope.InstallationID
	f.ticket.Generation = preparation.Initial.Counter
	f.ticket.Lineage = preparation.Initial.Lineage
	f.ticket.OldData = preparation.Initial.Data
	f.ticket.NewData = preparation.Data
	ticketBytes, err := f.ticket.Canonical()
	updateHoldCheck(t, err)
	f.ticketBytes = ticketBytes
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.parent, "move.json"), ticketBytes, 0o600))
	f.ticketInfo, err = os.Lstat(filepath.Join(f.parent, "move.json"))
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(cell.path("journal", "maintenance.json"), updateMaintenanceBytes(preparation.Fence), 0o600))
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldHostFile), nil, 0o600))
	f.takeHost(t)
	manifest, err := os.ReadFile(cell.path("manifest.json"))
	updateHoldCheck(t, err)
	f.manifest = manifest
	return f
}

func (f *updateLandFixture) setUpDisk(t *testing.T, root, operation string) {
	t.Helper()
	f.parent = filepath.Join(root, "journal", "updates", operation)
	f.places = [3]string{filepath.Join(root, "pg"), filepath.Join(f.parent, "source", "pg"), filepath.Join(f.parent, "copy", "pg")}
	updateHoldCheck(t, os.MkdirAll(filepath.Dir(f.places[2]), 0o700))
	f.inputs[0] = updateLandFixtureTree(t, f.places[0], updateLandOldPayload)
	f.inputs[1] = updateLandFixtureTree(t, f.places[2], updateLandNewPayload)
	f.ticket = update.MoveTicket{
		Version: 1, InstallationID: "landing-installation", Root: root, OperationID: operation, Generation: 2,
		Lineage: "lineage", OldData: "old-data", NewData: "new-data",
		OldMove:      update.DataMove{From: "pg", To: "source/pg"},
		NewMove:      update.DataMove{From: "copy/pg", To: "pg"},
		OldInventory: updateLandFixtureDigest([]byte(updateLandOldPayload)),
		NewInventory: updateLandFixtureDigest([]byte(updateLandNewPayload)),
		Target: update.ManifestTuple{
			PostgreSQLVersion: "postgres test", ServerVersion: "server test", WorkerVersion: "worker test",
			LastVerifiedSchemaVersion: 1,
		},
	}
}

func (f *updateLandFixture) land(ctx context.Context, t *testing.T, inventory updateLandInventory, hooks updateLandHooks) error {
	t.Helper()
	err := f.store.landUpdateData(ctx, f.ticket, inventory, hooks)
	file := filepath.Join(f.parent, "move.json")
	info, readErr := os.Lstat(file)
	updateHoldCheck(t, readErr)
	got, readErr := os.ReadFile(file)
	updateHoldCheck(t, readErr)
	if !os.SameFile(info, f.ticketInfo) || !bytes.Equal(got, f.ticketBytes) {
		t.Fatal("landing changed the immutable move ticket")
	}
	return err
}

func (f *updateLandFixture) takeHost(t *testing.T) {
	t.Helper()
	host, err := lockfile.AcquireExisting(t.Context(), f.store.cell.cfg.Root, updateHoldHostFile)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
	f.host = host
	source := updateColdSource{cell: f.store.cell, hold: f.store.hold, installationID: f.store.scope.InstallationID,
		hostSession: updateColdTestHost(func(ctx context.Context, root string) error {
			return host.RevalidateAt(ctx, root, updateHoldHostFile)
		})}
	f.store, err = f.store.underUpdateColdSource(source)
	updateHoldCheck(t, err)
}

func (f *updateLandFixture) fresh(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.host.Close())
	updateHoldCheck(t, f.store.hold.Close())
	f.store = openUpdateStoreFixture(t, f.store.cell)
	f.takeHost(t)
}

func updateLandFixtureTree(t *testing.T, path, payload string) os.FileInfo {
	t.Helper()
	updateHoldCheck(t, os.Mkdir(path, 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(path, "payload"), []byte(payload), 0o600))
	info, err := os.Lstat(path)
	updateHoldCheck(t, err)
	return info
}

func updateLandFixtureDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// The test witness intentionally reads through the provided descriptor. The
// pathname might have been renamed or replaced by the time we use the handle.
func updateLandFixtureInventory(dir *os.File) (string, error) {
	fd, err := unix.Openat(int(dir.Fd()), "payload", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(fd), "fixture inventory")
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	return updateLandFixtureDigest(data), err
}

func (f *updateLandFixture) assertArrangement(t *testing.T, want [3]string) {
	t.Helper()
	for i, content := range want {
		info, err := os.Lstat(f.places[i])
		if content == "" {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("place %d still has an entry", i)
			}
			continue
		}
		updateHoldCheck(t, err)
		switch content {
		case updateLandOldPayload:
			if !os.SameFile(info, f.inputs[0]) {
				t.Fatalf("place %d lost the original A tree", i)
			}
		case updateLandNewPayload:
			if !os.SameFile(info, f.inputs[1]) {
				t.Fatalf("place %d lost the original B tree", i)
			}
		}
		data, err := os.ReadFile(filepath.Join(f.places[i], "payload"))
		updateHoldCheck(t, err)
		if string(data) != content {
			t.Fatalf("place %d carries the wrong tree", i)
		}
	}
	manifest, err := os.ReadFile(f.store.cell.path("manifest.json"))
	updateHoldCheck(t, err)
	if !bytes.Equal(manifest, f.manifest) {
		t.Fatal("landing modified the manifest")
	}
	if _, err := os.Lstat(f.store.cell.path("journal", "operations.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("landing modified the journal")
	}
}

var updateLandFixtureArrangements = [3][3]string{
	{updateLandOldPayload, "", updateLandNewPayload},
	{"", updateLandOldPayload, updateLandNewPayload},
	{updateLandNewPayload, updateLandOldPayload, ""},
}

var updateLandEffectOrder = []string{
	"source-mkdir", "operation-sync",
	"first-rename", "source-sync", "first-root-sync",
	"second-rename", "second-root-sync", "copy-sync",
}

func updateLandAssertTrace(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("effects = %v, want %v", got, want)
	}
}

func updateLandArrangementAfter(effects []string) int {
	if slices.Contains(effects, "second-rename") {
		return 2
	}
	if slices.Contains(effects, "first-rename") {
		return 1
	}
	return 0
}

func (f *updateLandFixture) finish(t *testing.T, from int) {
	t.Helper()
	start := []int{1, 3, 6}[from]
	if from == 0 {
		if _, err := os.Lstat(filepath.Dir(f.places[1])); errors.Is(err, os.ErrNotExist) {
			start = 0
		} else {
			updateHoldCheck(t, err)
		}
	}
	f.fresh(t)
	var trace []string
	updateHoldCheck(t, f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
		apply: func(effect string, run func() error) error {
			trace = append(trace, effect)
			return run()
		},
	}))
	updateLandAssertTrace(t, trace, updateLandEffectOrder[start:])
	f.assertArrangement(t, updateLandFixtureArrangements[2])
}

func (f *updateLandFixture) cut(t *testing.T, cutAfter string) (trace []string) {
	t.Helper()
	cut := new(int)
	defer func() {
		if stopped := recover(); stopped != cut {
			if stopped == nil {
				t.Fatalf("cut at %s was never exercised", cutAfter)
			}
			panic(stopped)
		}
	}()
	err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
		apply: func(effect string, run func() error) error {
			trace = append(trace, effect)
			updateHoldCheck(t, run())
			if effect == cutAfter {
				panic(cut)
			}
			return nil
		},
	})
	t.Fatalf("landing finished before cut at %s: %v", cutAfter, err)
	return nil
}

func TestUpdateLandNativeCuts(t *testing.T) {
	t.Run("whole", func(t *testing.T) {
		f := newUpdateLandFixture(t)
		var trace []string
		updateHoldCheck(t, f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
			apply: func(effect string, run func() error) error {
				trace = append(trace, effect)
				return run()
			},
		}))
		updateLandAssertTrace(t, trace, updateLandEffectOrder)
		f.assertArrangement(t, updateLandFixtureArrangements[2])
	})
	for i, cut := range updateLandEffectOrder {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			trace := f.cut(t, cut)
			updateLandAssertTrace(t, trace, updateLandEffectOrder[:i+1])
			arrangement := updateLandArrangementAfter(trace)
			f.assertArrangement(t, updateLandFixtureArrangements[arrangement])
			f.finish(t, arrangement)
		})
	}
	t.Run("cut_during_recovery_of_first_move", func(t *testing.T) {
		f := newUpdateLandFixture(t)
		f.cut(t, "first-rename")
		f.fresh(t)
		trace := f.cut(t, "source-sync")
		updateLandAssertTrace(t, trace, []string{"source-sync"})
		f.assertArrangement(t, updateLandFixtureArrangements[1])
		f.finish(t, 1)
	})
	t.Run("cut_during_recovery_of_second_move", func(t *testing.T) {
		f := newUpdateLandFixture(t)
		f.cut(t, "second-rename")
		f.fresh(t)
		trace := f.cut(t, "second-root-sync")
		updateLandAssertTrace(t, trace, []string{"second-root-sync"})
		f.assertArrangement(t, updateLandFixtureArrangements[2])
		f.finish(t, 2)
	})
}

func TestUpdateLandNativeSyncFailures(t *testing.T) {
	for _, i := range []int{1, 3, 4, 6, 7} {
		effect := updateLandEffectOrder[i]
		t.Run(effect, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			var trace []string
			err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
				apply: func(name string, run func() error) error {
					trace = append(trace, name)
					if name == effect {
						return unix.EIO
					}
					return run()
				},
			})
			if !errors.Is(err, errUpdateLandSync) {
				t.Fatalf("%s failure = %v, want sync refusal", effect, err)
			}
			updateLandAssertTrace(t, trace, updateLandEffectOrder[:i+1])
			arrangement := updateLandArrangementAfter(trace)
			f.assertArrangement(t, updateLandFixtureArrangements[arrangement])
			err = f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
				apply: func(name string, _ func() error) error {
					t.Errorf("the holder of a failed sync reached %s again", name)
					return nil
				},
			})
			if !errors.Is(err, errUpdateLandScope) {
				t.Fatalf("second landing under the failed hold = %v, want scope refusal", err)
			}
			f.finish(t, arrangement)
		})
	}
}

func TestUpdateLandNativeHoldLoss(t *testing.T) {
	for i, effect := range updateLandEffectOrder {
		for _, hold := range []string{"pair", "host"} {
			t.Run(effect+"/"+hold, func(t *testing.T) {
				f := newUpdateLandFixture(t)
				var trace []string
				err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
					before: func(name string) {
						if name != effect {
							return
						}
						if hold == "host" {
							updateHoldCheck(t, f.host.Close())
						} else {
							updateHoldCheck(t, f.store.hold.Close())
						}
					},
					apply: func(name string, run func() error) error {
						trace = append(trace, name)
						return run()
					},
				})
				if !errors.Is(err, errUpdateLandScope) {
					t.Fatalf("lost %s before %s returned %v, want exclusion refusal", hold, effect, err)
				}
				updateLandAssertTrace(t, trace, updateLandEffectOrder[:i])
				arrangement := updateLandArrangementAfter(trace)
				f.assertArrangement(t, updateLandFixtureArrangements[arrangement])
				f.finish(t, arrangement)
			})
		}
	}
}

func TestUpdateLandNativeCancellation(t *testing.T) {
	t.Run("already_ended", func(t *testing.T) {
		f := newUpdateLandFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := f.land(ctx, t, updateLandFixtureInventory, updateLandHooks{
			apply: func(string, func() error) error {
				t.Fatal("ended context reached a filesystem effect")
				return nil
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ended context returned %v", err)
		}
		f.assertArrangement(t, updateLandFixtureArrangements[0])
	})
	for i, effect := range updateLandEffectOrder {
		t.Run(effect, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var trace []string
			err := f.land(ctx, t, updateLandFixtureInventory, updateLandHooks{
				before: func(name string) {
					if name == effect {
						cancel()
					}
				},
				apply: func(name string, run func() error) error {
					trace = append(trace, name)
					return run()
				},
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation before %s returned %v", effect, err)
			}
			// A renamed tree's two parents are flushed together despite
			// cancellation. A cut before any rename may return right away.
			end := i
			switch effect {
			case "source-sync", "first-root-sync":
				end = 5
			case "second-root-sync", "copy-sync":
				end = 8
			}
			updateLandAssertTrace(t, trace, updateLandEffectOrder[:end])
			arrangement := updateLandArrangementAfter(trace)
			f.assertArrangement(t, updateLandFixtureArrangements[arrangement])
			f.finish(t, arrangement)
		})
	}
}

func TestUpdateLandNativeDestinationRace(t *testing.T) {
	for _, row := range []struct {
		effect            string
		move, destination int
	}{
		{"first-rename", 0, 1},
		{"second-rename", 1, 0},
	} {
		t.Run(row.effect, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			var created os.FileInfo
			var renameErr error
			err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
				apply: func(name string, run func() error) error {
					if name != row.effect {
						return run()
					}
					loc := f.places[row.destination]
					updateHoldCheck(t, os.Mkdir(loc, 0o700))
					var err error
					created, err = os.Lstat(loc)
					updateHoldCheck(t, err)
					renameErr = run()
					return renameErr
				},
			})
			if !errors.Is(renameErr, unix.EEXIST) {
				t.Fatalf("racing destination reached rename with result %v, want EEXIST", renameErr)
			}
			if err == nil {
				t.Fatal("racing arrangement was accepted")
			}
			if created == nil {
				t.Fatal("racing destination was never created")
			}
			info, err := os.Lstat(f.places[row.destination])
			updateHoldCheck(t, err)
			if !os.SameFile(info, created) {
				t.Fatal("racing destination was replaced")
			}
			updateHoldCheck(t, os.Remove(f.places[row.destination]))
			f.assertArrangement(t, updateLandFixtureArrangements[row.move])
			f.finish(t, row.move)
		})
	}
}

func TestUpdateLandNativeRenameReadback(t *testing.T) {
	for _, effect := range []string{"first-rename", "second-rename"} {
		t.Run(effect, func(t *testing.T) {
			t.Run("failed_and_moved", func(t *testing.T) {
				f := newUpdateLandFixture(t)
				var trace []string
				updateHoldCheck(t, f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
					apply: func(name string, run func() error) error {
						trace = append(trace, name)
						err := run()
						if name == effect && err == nil {
							return unix.EIO
						}
						return err
					},
				}))
				updateLandAssertTrace(t, trace, updateLandEffectOrder)
				f.assertArrangement(t, updateLandFixtureArrangements[2])
			})
			t.Run("failed_and_unmoved", func(t *testing.T) {
				f := newUpdateLandFixture(t)
				var readsAfterRename, attempts int
				err := f.land(t.Context(), t, func(dir *os.File) (string, error) {
					if attempts > 0 {
						readsAfterRename++
					}
					return updateLandFixtureInventory(dir)
				}, updateLandHooks{
					apply: func(name string, run func() error) error {
						if name == effect {
							attempts++
							if attempts > 1 {
								t.Fatal("same failed rename was repeated without returning")
							}
							return unix.EIO
						}
						return run()
					},
				})
				if !errors.Is(err, errUpdateLandRename) || readsAfterRename < 2 {
					t.Fatalf("failed rename = %v with %d readback inventories, want rename refusal after readback", err, readsAfterRename)
				}
				arrangement := 0
				if effect == "second-rename" {
					arrangement = 1
				}
				f.assertArrangement(t, updateLandFixtureArrangements[arrangement])
				f.finish(t, arrangement)
			})
		})
	}
}

func TestUpdateLandNativeMovedIdentity(t *testing.T) {
	for _, row := range []struct {
		effect                   string
		destination, arrangement int
		payload                  string
	}{
		{"first-rename", 1, 1, updateLandOldPayload},
		{"second-rename", 0, 2, updateLandNewPayload},
	} {
		t.Run(row.effect, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			var replaced bool
			err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
				apply: func(name string, run func() error) error {
					if replaced && (name == "first-rename" || name == "second-rename") {
						t.Fatal("rename followed the changed moved identity")
					}
					err := run()
					if name == row.effect && err == nil {
						loc := f.places[row.destination]
						updateHoldCheck(t, os.Rename(loc, loc+"-held"))
						updateLandFixtureTree(t, loc, row.payload)
						replaced = true
					}
					return err
				},
			})
			if !replaced || !errors.Is(err, errUpdateLandIdentity) {
				t.Fatalf("substitution of the moved tree returned %v, want identity refusal", err)
			}
			loc := f.places[row.destination]
			// Remove only the duplicate inserted by this test, then prove the
			// original renamed tree resumes under a fresh pair and host hold.
			updateHoldCheck(t, os.Remove(filepath.Join(loc, "payload")))
			updateHoldCheck(t, os.Remove(loc))
			updateHoldCheck(t, os.Rename(loc+"-held", loc))
			f.finish(t, row.arrangement)
		})
	}
}

func TestUpdateLandNativeInventoryTiming(t *testing.T) {
	f := newUpdateLandFixture(t)
	seen := map[string]bool{}
	read := func(dir *os.File) (string, error) {
		digest, err := updateLandFixtureInventory(dir)
		if err == nil {
			seen[digest] = true
		}
		return digest, err
	}
	checkInventories := func(stage string) {
		t.Helper()
		if !seen[f.ticket.OldInventory] || !seen[f.ticket.NewInventory] {
			t.Fatalf("%s did not verify both inventories", stage)
		}
		clear(seen)
	}
	err := f.land(t.Context(), t, read, updateLandHooks{
		apply: func(name string, run func() error) error {
			if name == "first-rename" || name == "second-rename" {
				checkInventories(name)
			}
			if name == "first-root-sync" || name == "copy-sync" {
				clear(seen)
			}
			return run()
		},
	})
	updateHoldCheck(t, err)
	checkInventories("after last rename")
	f.assertArrangement(t, updateLandFixtureArrangements[2])
}

func TestUpdateLandNativeParentIdentity(t *testing.T) {
	f := newUpdateLandFixture(t)
	source := filepath.Dir(f.places[1])
	moves := 0
	err := f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{
		before: func(name string) {
			if name == "first-rename" {
				updateHoldCheck(t, os.Rename(source, source+"-held"))
				updateHoldCheck(t, os.Mkdir(source, 0o700))
			}
		},
		apply: func(name string, run func() error) error {
			if name == "first-rename" || name == "second-rename" {
				moves++
			}
			return run()
		},
	})
	if !errors.Is(err, errUpdateLandIdentity) || moves != 0 {
		t.Fatalf("changed parent = %v after %d moves, want identity refusal before any move", err, moves)
	}
	f.assertArrangement(t, updateLandFixtureArrangements[0])
}

func TestUpdateLandNativeWitnessRefusals(t *testing.T) {
	for _, row := range []struct {
		name, candidate string
		edit            func(*update.MoveTicket)
		read            updateLandInventory
		want            error
	}{
		{"neither", "foreign database", nil, updateLandFixtureInventory, update.ErrLandingArrangement},
		{"unreadable", updateLandNewPayload, nil, func(*os.File) (string, error) { return "", unix.EIO }, update.ErrLandingUnreadable},
		{"equal_inventory", updateLandOldPayload, func(t *update.MoveTicket) { t.NewInventory = t.OldInventory },
			updateLandFixtureInventory, update.ErrMoveTicket},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateLandFixture(t)
			candidate := filepath.Join(f.places[2], "payload")
			updateHoldCheck(t, os.WriteFile(candidate, []byte(row.candidate), 0o600))
			if row.edit != nil {
				row.edit(&f.ticket)
			}
			moves := 0
			err := runUpdateLanding(t.Context(), f.ticket, row.read, func(context.Context) error { return nil }, updateLandHooks{
				apply: func(name string, run func() error) error {
					if name == "first-rename" || name == "second-rename" {
						moves++
					}
					return run()
				},
			})
			if !errors.Is(err, row.want) || moves != 0 {
				t.Fatalf("witness refusal = %v after %d moves, want %v before any move", err, moves, row.want)
			}
			got, err := os.ReadFile(candidate)
			updateHoldCheck(t, err)
			if string(got) != row.candidate {
				t.Fatal("landing changed the refused database")
			}
			updateHoldCheck(t, os.WriteFile(candidate, []byte(updateLandNewPayload), 0o600))
			f.assertArrangement(t, updateLandFixtureArrangements[0])
		})
	}
}

func updateLandNativeMount(t *testing.T, source, target, fileSystem, options string, flags uintptr) {
	t.Helper()
	err := unix.Mount(source, target, fileSystem, flags, options)
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENODEV) {
		t.Skipf("native mount proof needs mount permission and filesystem support: %v", err)
	}
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, unix.Unmount(target, 0)) })
}

func TestUpdateLandNativeUnsafePlaces(t *testing.T) {
	for i, place := range []string{"root", "source", "copy"} {
		t.Run(place, func(t *testing.T) {
			for _, kind := range []string{"link", "owner", "mode", "filesystem", "same_filesystem_mount"} {
				t.Run(kind, func(t *testing.T) {
					f := &updateLandFixture{}
					f.setUpDisk(t, filepath.Join(testPrivateRoot(t), "cell"), "landing-operation")
					loc := f.places[i]
					if i == 1 {
						updateHoldCheck(t, os.Mkdir(filepath.Dir(loc), 0o700))
						updateHoldCheck(t, os.Rename(f.places[0], loc))
					}
					switch kind {
					case "link":
						updateHoldCheck(t, os.Rename(loc, loc+"-tree"))
						updateHoldCheck(t, os.Symlink(filepath.Base(loc)+"-tree", loc))
					case "owner":
						err := os.Chown(loc, os.Geteuid()+1, -1)
						if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL) {
							t.Skip("native foreign-owner proof needs permission and a mapped foreign UID")
						}
						updateHoldCheck(t, err)
						t.Cleanup(func() { updateHoldCheck(t, os.Chown(loc, os.Geteuid(), -1)) })
					case "mode":
						updateHoldCheck(t, os.Chmod(loc, 0o750))
					case "filesystem":
						updateLandNativeMount(t, "tmpfs", loc, "tmpfs", fmt.Sprintf("size=1m,mode=0700,uid=%d", os.Geteuid()),
							unix.MS_NODEV|unix.MS_NOSUID|unix.MS_NOEXEC)
						payload := updateLandOldPayload
						if i == 2 {
							payload = updateLandNewPayload
						}
						updateHoldCheck(t, os.WriteFile(filepath.Join(loc, "payload"), []byte(payload), 0o600))
					case "same_filesystem_mount":
						updateLandNativeMount(t, loc, loc, "", "", unix.MS_BIND)
					}
					moves := 0
					err := runUpdateLanding(t.Context(), f.ticket, updateLandFixtureInventory,
						func(context.Context) error { return nil }, updateLandHooks{
							apply: func(name string, run func() error) error {
								if name == "first-rename" || name == "second-rename" {
									moves++
								}
								return run()
							},
						})
					if !errors.Is(err, update.ErrLandingUnreadable) || moves != 0 {
						t.Fatalf("%s at %s returned %v after %d moves, want unreadable before any move", kind, place, err, moves)
					}
				})
			}
		})
	}
}

func TestUpdateLandNativeIntermediateLink(t *testing.T) {
	f := &updateLandFixture{}
	f.setUpDisk(t, filepath.Join(testPrivateRoot(t), "cell"), "landing-operation")
	updates := filepath.Dir(f.parent)
	updateHoldCheck(t, os.Rename(updates, updates+"-held"))
	updateHoldCheck(t, os.Symlink(filepath.Base(updates)+"-held", updates))
	err := runUpdateLanding(t.Context(), f.ticket, updateLandFixtureInventory, func(context.Context) error { return nil },
		updateLandHooks{apply: func(string, func() error) error {
			t.Fatal("intermediate symlink was followed to a filesystem effect")
			return nil
		}})
	if !errors.Is(err, errUpdateLandDirectory) {
		t.Fatalf("operation through an intermediate link = %v, want directory refusal", err)
	}
}
