//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

const testInstallationID = "lc_abcdefghijklmnop"

func installationParent(t *testing.T) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.Chmod(parent, 0o700))
	return parent
}

func installedRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(installationParent(t), "cell")
	requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, testInstallationID))
	return root
}

// Preserve the names, identities and contents of even intentionally malformed
// fixtures without following a link or opening an irregular file.
type installationEntry struct {
	mode         os.FileMode
	uid          uint32
	inode, links uint64
	data         string
}

func installationSnapshot(t *testing.T, parent string) map[string]installationEntry {
	t.Helper()
	tree := make(map[string]installationEntry)
	err := filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		v := installationEntry{mode: info.Mode(), uid: stat.Uid, inode: uint64(stat.Ino), links: uint64(stat.Nlink)}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			v.data = string(b)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			v.data, err = os.Readlink(path)
			if err != nil {
				return err
			}
		}
		name, err := filepath.Rel(parent, path)
		tree[name] = v
		return err
	})
	requireInstallationPublishFixture(t, err)
	return tree
}

func requireUnchangedInstallation(t *testing.T, parent string, before map[string]installationEntry) {
	t.Helper()
	if !maps.Equal(before, installationSnapshot(t, parent)) {
		t.Fatal("tree changed during refusal or session")
	}
}

func withInstallationMask(mask int, run func()) {
	old := unix.Umask(mask)
	defer unix.Umask(old)
	run()
}

func TestInstallationPublishMasked(t *testing.T) {
	f := newInstallationPublishFixture(t)
	withInstallationMask(0o777, func() {
		if publishInstallationMarker(f.root, f.marker, nil) != installationPublishOK {
			t.Fatal("publication failed under mask")
		}
	})
	installationPublishFile(t, f.dir, installationPublishTestDestination, f.marker)
}

func TestCreateInstallationLayout(t *testing.T) {
	for _, mask := range []int{0o077, 0o177, 0o777} {
		for _, existing := range []bool{false, true} {
			for _, alias := range []bool{false, true} {
				t.Run(fmt.Sprintf("mask_%03o/existing_%t/alias_%t", mask, existing, alias), func(t *testing.T) {
					parent := installationParent(t)
					root := filepath.Join(parent, "cell")
					if existing {
						makeSessionFenceDirectory(t, root)
					}
					proposed := root
					if alias {
						link := filepath.Join(parent, "alias")
						requireInstallationPublishFixture(t, os.Symlink(parent, link))
						proposed = filepath.Join(link, "cell")
					}
					withInstallationMask(mask, func() {
						if err := CreateInstallation(t.Context(), proposed, testInstallationID); err != nil {
							t.Fatalf("create: %v", err)
						}
					})
					checkInstallationLayout(t, root)
					s, err := openWriterSession(t.Context(), proposed)
					requireInstallationPublishFixture(t, err)
					if s.root != root || s.id != testInstallationID {
						t.Error("session lost the physical root or installation ID")
					}
					requireInstallationPublishFixture(t, s.close())
				})
			}
		}
	}
}

func TestCreateInstallationSetGroupIDParent(t *testing.T) {
	for _, row := range []string{"new", "new_masked", "existing"} {
		t.Run(row, func(t *testing.T) {
			parent := installationParent(t)
			requireInstallationPublishFixture(t, os.Chmod(parent, os.ModeSetgid|0o755))
			root := filepath.Join(parent, "cell")
			if row == "existing" {
				requireInstallationPublishFixture(t, os.Mkdir(root, 0o700))
				requireInstallationPublishFixture(t, os.Chmod(root, os.ModeSetgid|0o700))
				before := installationSnapshot(t, parent)
				if err := CreateInstallation(t.Context(), root, testInstallationID); err != ReasonInstallationInvalid {
					t.Fatalf("existing set-group-ID root: got %v, want installation_invalid", err)
				}
				requireUnchangedInstallation(t, parent, before)
				return
			}
			mask := 0o077
			if row == "new_masked" {
				mask = 0o777
			}
			withInstallationMask(mask, func() {
				requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, testInstallationID))
			})
			checkInstallationLayout(t, root)
			if info, err := os.Stat(parent); err != nil || info.Mode() != os.ModeDir|os.ModeSetgid|0o755 {
				t.Fatal("creation changed the parent or the fixture did not retain set-group-ID")
			}
		})
	}
}

func checkInstallationLayout(t *testing.T, root string) {
	t.Helper()
	records, err := InitialInstallationRecords()
	requireInstallationPublishFixture(t, err)
	uid := strconv.Itoa(os.Geteuid())
	marker, err := lockfile.EncodeInstallationRecord(root, uid, testInstallationID)
	requireInstallationPublishFixture(t, err)
	files := map[string]string{
		"payload/handoff.json":       string(records.Journal),
		"trust/trust-state.json":     string(records.State),
		"channel/receipt.json":       string(records.Receipt),
		".witself-installation.json": string(marker),
	}
	for _, name := range sessionFenceTestNames() {
		files[name] = ""
	}
	tree := installationSnapshot(t, root)
	if len(tree) != 12 {
		t.Fatalf("found %d entries including the root, want 12", len(tree))
	}
	for _, name := range []string{".", "payload", "trust", "channel"} {
		v := tree[name]
		if v.mode != os.ModeDir|0o700 || int(v.uid) != os.Geteuid() {
			t.Errorf("wrong private directory: %s", name)
		}
	}
	for name, data := range files {
		v := tree[name]
		if v.mode != 0o600 || int(v.uid) != os.Geteuid() || v.links != 1 || v.data != data {
			t.Errorf("wrong file, mode, owner, links or bytes: %s", name)
		}
	}
	if id, err := lockfile.DecodeInstallationRecord([]byte(tree[".witself-installation.json"].data), root, uid); err != nil || id != testInstallationID {
		t.Fatal("marker does not identify the physical installation")
	}
}

func TestCreateInstallationRefusals(t *testing.T) {
	for _, name := range []string{"relative", "unclean", "missing_parent", "file", "link", "dangling", "mode", "special", "nonempty", "at_installation", "below", "linked_ancestor", "postgres", "below_postgres", "bad_id", "long_id", "bad_path", "superuser"} {
		t.Run(name, func(t *testing.T) {
			parent := installationParent(t)
			root := filepath.Join(parent, "cell")
			id, uid := testInstallationID, os.Geteuid()
			switch name {
			case "relative":
				var err error
				root, err = filepath.Rel("/", root)
				requireInstallationPublishFixture(t, err)
			case "unclean":
				root = parent + "/./cell"
			case "missing_parent":
				root = filepath.Join(root, "missing")
			case "file":
				writeSessionFenceFile(t, root)
			case "link", "dangling":
				target := filepath.Join(parent, "target")
				if name == "link" {
					makeSessionFenceDirectory(t, target)
				}
				requireInstallationPublishFixture(t, os.Symlink(target, root))
			case "mode", "special", "nonempty", "postgres":
				makeSessionFenceDirectory(t, root)
				switch name {
				case "mode":
					requireInstallationPublishFixture(t, os.Chmod(root, 0o750))
				case "special":
					requireInstallationPublishFixture(t, os.Chmod(root, os.ModeSticky|0o700))
				case "nonempty":
					writeSessionFenceFile(t, filepath.Join(root, ".other"))
				case "postgres":
					writeSessionFenceFile(t, filepath.Join(root, "PG_VERSION"))
				}
			case "at_installation", "below", "linked_ancestor":
				requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, id))
				if name == "linked_ancestor" {
					link := filepath.Join(parent, "alias")
					requireInstallationPublishFixture(t, os.Symlink(root, link))
					root = link
				}
				if name != "at_installation" {
					root = filepath.Join(root, "nested")
				}
			case "below_postgres":
				writeSessionFenceFile(t, filepath.Join(parent, "PG_VERSION"))
			case "bad_id":
				id = "bad/id"
			case "long_id":
				id = strings.Repeat("x", 65)
			case "bad_path":
				root += "\xff"
			case "superuser":
				uid = 0
			}
			before := installationSnapshot(t, parent)
			if err := createInstallation(t.Context(), root, id, uid, nil, nil); err != ReasonInstallationInvalid {
				t.Fatalf("create refusal: got %v, want installation_invalid", err)
			}
			requireUnchangedInstallation(t, parent, before)
		})
	}
}

func installationSteps() []string {
	return []string{"mkdir .", "mkdir payload", "mkdir trust", "mkdir channel",
		"lock .handoff.lock", "lock .trust-state.lock", "lock .channel-receipt.lock", "lock .service-host.lock",
		"write payload/handoff.json", "sync payload/handoff.json", "write trust/trust-state.json", "sync trust/trust-state.json", "write channel/receipt.json", "sync channel/receipt.json",
		"sync payload", "sync trust", "sync channel", "sync .", "sync ..",
		"create marker", "write marker", "sync marker", "close marker", "publish", "sync published"}
}

// Every sync of a creation in order, named below the parent of the root. The
// marker is synced under its temporary name and keeps its identity afterwards.
func installationSyncs() []string {
	return []string{"cell/payload/.handoff.lock", "cell/trust/.trust-state.lock", "cell/channel/.channel-receipt.lock", "cell/.service-host.lock",
		"cell/payload/handoff.json", "cell/trust/trust-state.json", "cell/channel/receipt.json",
		"cell/payload", "cell/trust", "cell/channel", "cell", ".", "cell/" + installationMarker, "cell"}
}

func TestCreateInstallationOrder(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_%t", existing), func(t *testing.T) {
			steps := installationSteps()
			if existing {
				steps = steps[1:]
			}
			root := filepath.Join(installationParent(t), "cell")
			if existing {
				makeSessionFenceDirectory(t, root)
			}
			var seen []string
			var synced []os.FileInfo
			var last installationSyncTarget
			locks := 0
			// Make the chmod observable on every file.
			oldMask := unix.Umask(0o777)
			defer unix.Umask(oldMask)
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(step string) error {
				seen = append(seen, step)
				for _, name := range sessionFenceTestNames()[:locks] {
					requireSessionFenceProbe(t.Context(), t, filepath.Join(root, name), lockfile.ErrBusy)
				}
				if strings.HasPrefix(step, "lock ") {
					locks++
				}
				_, err := os.Lstat(filepath.Join(root, installationMarker))
				if (step == "sync published") != (err == nil) {
					t.Fatal("marker visible at wrong step")
				}
				// The marker's file is closed by now, and nothing else is.
				if step == "publish" && !errors.Is(last.Sync(), os.ErrClosed) {
					t.Fatal("marker sync does not belong to the marker's file")
				}
				return nil
			}, func(target installationSyncTarget) error {
				info, err := target.Stat()
				requireInstallationPublishFixture(t, err)
				synced, last = append(synced, info), target
				return target.Sync()
			})
			if err != nil || !slices.Equal(seen, steps) {
				t.Fatalf("wrong order or result: %q, %v", seen, err)
			}
			want := installationSyncs()
			if len(synced) != len(want) {
				t.Fatalf("creation made %d syncs, want %d", len(synced), len(want))
			}
			for i, name := range want {
				info, err := os.Lstat(filepath.Join(filepath.Dir(root), name))
				requireInstallationPublishFixture(t, err)
				if !os.SameFile(synced[i], info) {
					t.Fatalf("sync %d reached the wrong file or directory", i+1)
				}
				if info.Mode().IsRegular() && (synced[i].Size() != info.Size() || synced[i].Mode() != info.Mode()) {
					t.Fatalf("sync %d came before the file was complete", i+1)
				}
			}
			requireAvailableSessionFences(t, root, "")
		})
	}
}

func TestCreateInstallationLockSyncFailures(t *testing.T) {
	for _, name := range sessionFenceTestNames() {
		t.Run(filepath.Base(name), func(t *testing.T) {
			root := filepath.Join(installationParent(t), "cell")
			path := filepath.Join(root, name)
			injected := false
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), nil, func(target installationSyncTarget) error {
				if injected {
					t.Fatalf("creation continued syncing after the sync of %s failed", name)
				}
				want, err := os.Lstat(path)
				if errors.Is(err, os.ErrNotExist) {
					return target.Sync()
				}
				requireInstallationPublishFixture(t, err)
				info, err := target.Stat()
				requireInstallationPublishFixture(t, err)
				if os.SameFile(want, info) {
					injected = true
					return unix.EIO
				}
				return target.Sync()
			})
			if !injected {
				t.Fatalf("creation did not sync the lock file %s", name)
			}
			if err != ReasonInstallationIncomplete {
				t.Fatalf("failed sync of %s: got %v, want %v", name, err, ReasonInstallationIncomplete)
			}
			requireWriterRefusal(t, root, ReasonInstallationInvalid)
		})
	}
}

func TestCreateInstallationSyncFailures(t *testing.T) {
	last := len(installationSyncs())
	for failing := len(sessionFenceTestNames()) + 1; failing <= last; failing++ {
		t.Run(strconv.Itoa(failing), func(t *testing.T) {
			root := filepath.Join(installationParent(t), "cell")
			calls := 0
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), nil, func(target installationSyncTarget) error {
				if calls++; calls == failing {
					return unix.EIO
				}
				return target.Sync()
			})
			want := ReasonInstallationIncomplete
			if failing == last {
				want = ReasonInstallationUnconfirmed
			}
			if err != want || calls != failing {
				t.Fatalf("failed sync: got %v after %d syncs, want %v", err, calls, want)
			}
			if failing == last {
				checkInstallationLayout(t, root)
				requireWriterRoundTrip(t, root)
			} else {
				requireWriterRefusal(t, root, ReasonInstallationInvalid)
			}
		})
	}
}

type countedInstallationSync struct {
	installationSyncTarget
	calls int
}

func (s *countedInstallationSync) Sync() error {
	s.calls++
	return unix.EIO
}

func TestInstallationSyncWithoutHook(t *testing.T) {
	target := &countedInstallationSync{}
	if err := installationSyncHook(nil).run(target); err != unix.EIO || target.calls != 1 {
		t.Fatal("a creation without a hook lost the real sync or its error")
	}
}

func TestCreateInstallationFailures(t *testing.T) {
	for _, existing := range []bool{false, true} {
		steps := installationSteps()
		if existing {
			steps = steps[1:]
		}
		for i, step := range steps {
			t.Run(fmt.Sprintf("existing_%t/%s", existing, step), func(t *testing.T) {
				parent := installationParent(t)
				root := filepath.Join(parent, "cell")
				if existing {
					makeSessionFenceDirectory(t, root)
				}
				before := installationSnapshot(t, parent)
				err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
					if at == step {
						return unix.EIO
					}
					return nil
				}, nil)
				want := ReasonInstallationIncomplete
				if i == 0 {
					want = ReasonInstallationInvalid
				}
				if step == "sync published" {
					want = ReasonInstallationUnconfirmed
				}
				if err != want {
					t.Fatalf("step %s: got %v, want %v", step, err, want)
				}
				if i == 0 {
					requireUnchangedInstallation(t, parent, before)
				}
				if want == ReasonInstallationUnconfirmed {
					checkInstallationLayout(t, root)
					requireWriterRoundTrip(t, root)
					return
				}
				tree := installationSnapshot(t, parent)
				for path := range tree {
					if strings.HasPrefix(filepath.Base(path), ".witself-installation") {
						t.Fatal("marker or staging file survived")
					}
				}
				requireWriterRefusal(t, root, ReasonInstallationInvalid)
				requireUnchangedInstallation(t, parent, tree)
				if step == "mkdir payload" && tree["cell"].mode != os.ModeDir|0o700 {
					t.Fatal("empty root was removed")
				}
				if i == 0 || step == "mkdir payload" {
					requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, testInstallationID))
				} else {
					if len(tree) < 3 {
						t.Fatal("failed creation cleaned up the tree")
					}
					if err := CreateInstallation(t.Context(), root, testInstallationID); err != ReasonInstallationInvalid {
						t.Fatalf("retry repaired the tree: %v", err)
					}
					requireUnchangedInstallation(t, parent, tree)
				}
			})
		}
	}
}

func TestCreateInstallationConcurrent(t *testing.T) {
	for _, existing := range []bool{true, false} {
		root := filepath.Join(installationParent(t), "cell")
		if existing {
			makeSessionFenceDirectory(t, root)
		}
		ready := make(chan struct{}, 2)
		start := make(chan struct{})
		done := make(chan error, 2)
		for range 2 {
			go func() {
				done <- createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(step string) error {
					if (!existing && step == "mkdir .") || (existing && step == "mkdir payload") {
						ready <- struct{}{}
						<-start
					}
					return nil
				}, nil)
			}()
		}
		for range 2 {
			select {
			case <-ready:
			case err := <-done:
				close(start)
				t.Fatalf("creator exited before rendezvous: %v", err)
			}
		}
		close(start)
		a, b := <-done, <-done
		if a != nil {
			a, b = b, a
		}
		if a != nil || b != ReasonInstallationInvalid {
			t.Fatalf("concurrent creation results: %v, %v", a, b)
		}
		checkInstallationLayout(t, root)
		requireWriterRoundTrip(t, root)
	}
}

// The first creator has made the empty root. A second one takes it over and
// finishes, so the first one's failure says nothing about the directory.
func TestCreateInstallationTakenOver(t *testing.T) {
	const secondID = "lc_ponmlkjihgfedcba"
	root := filepath.Join(installationParent(t), "cell")
	second := errors.New("second creation did not run")
	first := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(step string) error {
		if step == "mkdir payload" {
			second = CreateInstallation(t.Context(), root, secondID)
		}
		return nil
	}, nil)
	if first != ReasonInstallationIncomplete {
		t.Errorf("first creator: got %v, want installation_incomplete", first)
	}
	if second != nil {
		t.Errorf("second creator: %v", second)
	}
	s, err := openWriterSession(t.Context(), root)
	if err != nil {
		t.Fatalf("the second creator's installation did not survive: %v", err)
	}
	if s.id != secondID {
		t.Error("session does not belong to the second creator")
	}
	requireInstallationPublishFixture(t, s.close())
}

func TestCreateInstallationParentRefused(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_%t", existing), func(t *testing.T) {
			parent := installationParent(t)
			root := filepath.Join(parent, "cell")
			if existing {
				makeSessionFenceDirectory(t, root)
			}
			before := installationSnapshot(t, parent)
			// Names below the parent can be used but not listed.
			requireInstallationPublishFixture(t, os.Chmod(parent, 0o300))
			err := CreateInstallation(t.Context(), root, testInstallationID)
			requireInstallationPublishFixture(t, os.Chmod(parent, 0o700))
			if err != ReasonInstallationInvalid {
				t.Fatalf("unlistable parent: got %v, want installation_invalid", err)
			}
			requireUnchangedInstallation(t, parent, before)
			requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, testInstallationID))
			checkInstallationLayout(t, root)
			requireWriterRoundTrip(t, root)
		})
	}
}

// The parent may lose its read permission after the creation has begun. The
// sync uses the directory that was opened at the start.
func TestCreateInstallationParentHeld(t *testing.T) {
	parent := installationParent(t)
	root := filepath.Join(parent, "cell")
	err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(step string) error {
		if step == "sync .." {
			return os.Chmod(parent, 0o300)
		}
		return nil
	}, nil)
	requireInstallationPublishFixture(t, os.Chmod(parent, 0o700))
	if err != nil {
		t.Fatalf("parent was opened again by its name: %v", err)
	}
	checkInstallationLayout(t, root)
}

// watchedInstallationContext reports each look at the context, which lets a
// test act between two operations of the same step.
type watchedInstallationContext struct {
	context.Context
	look func()
}

func (c watchedInstallationContext) Err() error {
	c.look()
	return c.Context.Err()
}

// A lock file of another process appears at one moment of the lock step, one
// moment after the other. The first one lies directly before the create. At
// the later ones the name must already belong to this creation.
func TestCreateInstallationForeignLock(t *testing.T) {
	appeared := 0
	for moment := 1; ; moment++ {
		root := filepath.Join(installationParent(t), "cell")
		path := filepath.Join(root, "trust", ".trust-state.lock")
		looks, locking, foreign := 0, false, false
		ctx := watchedInstallationContext{t.Context(), func() {
			if !locking {
				return
			}
			if looks++; looks != moment {
				return
			}
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				return
			}
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, file.Close())
			foreign = true
		}}
		err := createInstallation(ctx, root, testInstallationID, os.Geteuid(), func(step string) error {
			locking = step == "lock .trust-state.lock"
			return nil
		}, func(installationSyncTarget) error { return nil })
		if foreign {
			appeared++
			if err != ReasonInstallationIncomplete {
				t.Fatalf("creation adopted a foreign lock file at moment %d: %v", moment, err)
			}
		} else if err != nil {
			t.Fatalf("undisturbed creation at moment %d: %v", moment, err)
		}
		if looks < moment {
			break
		}
	}
	if appeared == 0 {
		t.Fatal("no foreign lock file ever appeared")
	}
}

func TestCreateInstallationCancellation(t *testing.T) {
	for i, step := range installationSteps() {
		t.Run(step, func(t *testing.T) {
			root := filepath.Join(installationParent(t), "cell")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := createInstallation(ctx, root, testInstallationID, os.Geteuid(), func(at string) error {
				if at == step {
					cancel()
				}
				return nil
			}, nil)
			var want error = ReasonInstallationIncomplete
			if i == 0 {
				want = ReasonStateIO
			}
			if step == "sync published" {
				want = nil
			}
			if err != want {
				t.Fatalf("cancel: got %v, want %v", err, want)
			}
			if want == nil {
				requireWriterRoundTrip(t, root)
				return
			}
			if _, err := os.Lstat(filepath.Join(root, installationMarker)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published after cancellation")
			}
			op, name, _ := strings.Cut(step, " ")
			switch op {
			case "lock":
				for _, location := range InstallationFenceLocations(root) {
					if location.Name == name {
						name = filepath.Join(location.Dir, name)
						break
					}
				}
			case "mkdir", "write":
				if name == "marker" {
					return
				}
				name = filepath.Join(root, name)
			default:
				return
			}
			if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("created after cancellation")
			}
		})
	}
}

// Supply foreign ownership without chown or a privileged test process.
type foreignInstallationInfo struct{ os.FileInfo }

func (i foreignInstallationInfo) Sys() any {
	stat := *i.FileInfo.Sys().(*syscall.Stat_t)
	stat.Uid ^= 1
	return &stat
}

type linkedInstallationInfo struct {
	os.FileInfo
	links int
}

func (i linkedInstallationInfo) Sys() any {
	stat := *i.FileInfo.Sys().(*syscall.Stat_t)
	// The field has a different integer type on each platform.
	stat.Nlink = 0
	for range i.links {
		stat.Nlink++
	}
	return &stat
}

func TestInstallationStructureLinks(t *testing.T) {
	root := installedRoot(t)
	for _, name := range installationRecordNames() {
		for _, row := range []struct {
			name     string
			links    []int // The last answer repeats.
			accepted bool
			before   bool // Accepted before the locks are held.
			looks    int
		}{
			{"replaced_once", []int{0, 1}, true, true, 2},
			{"always_unlinked", []int{0}, false, true, installationRecordLooks},
			{"second_link", []int{2, 1}, false, false, 1},
			{"unlinked_then_second_link", []int{0, 2, 1}, false, false, 2},
		} {
			for _, when := range []struct {
				name     string
				check    func(os.FileInfo) bool
				accepted bool
			}{
				{"", installationFile, row.accepted},
				{"before_locks/", installationFileOrReplaced, row.before},
			} {
				t.Run(when.name+row.name+"/"+name, func(t *testing.T) {
					looks := 0
					got := installationStructureWith(root, func(path string) (os.FileInfo, error) {
						info, err := os.Lstat(path)
						if err != nil || path != filepath.Join(root, name) {
							return info, err
						}
						looks++
						return linkedInstallationInfo{info, row.links[min(looks, len(row.links))-1]}, nil
					}, when.check)
					if got != when.accepted || looks != row.looks {
						t.Fatalf("accepted %t after %d looks, want %t after %d", got, looks, when.accepted, row.looks)
					}
				})
			}
		}
	}
}

// A replaced record that was never private is no sign of another writer.
func TestInstallationReplacedRecordMode(t *testing.T) {
	root := installedRoot(t)
	path := filepath.Join(root, "channel", "receipt.json")
	for _, mode := range []os.FileMode{0o600, 0o640} {
		requireInstallationPublishFixture(t, os.Chmod(path, mode))
		info, err := os.Lstat(path)
		requireInstallationPublishFixture(t, err)
		if got := installationFileOrReplaced(linkedInstallationInfo{info, 0}); got != (mode == 0o600) {
			t.Fatalf("replaced record with mode %o accepted: %t", mode, got)
		}
	}
}

func TestInstallationOwnership(t *testing.T) {
	root := installedRoot(t)
	dir, err := os.Lstat(root)
	requireInstallationPublishFixture(t, err)
	file, err := os.Lstat(filepath.Join(root, installationMarker))
	requireInstallationPublishFixture(t, err)
	if !installationDirectoryInfo(dir) || installationDirectoryInfo(foreignInstallationInfo{dir}) {
		t.Error("directory ownership not enforced")
	}
	if !installationFile(file) || installationFile(foreignInstallationInfo{file}) {
		t.Error("file ownership not enforced")
	}
}
