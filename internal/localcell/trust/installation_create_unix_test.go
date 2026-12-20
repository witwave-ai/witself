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
			if err := createInstallation(t.Context(), root, id, uid, nil); err != ReasonInstallationInvalid {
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
			locks := 0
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
				return nil
			})
			if err != nil || !slices.Equal(seen, steps) {
				t.Fatalf("wrong order or result: %q, %v", seen, err)
			}
			requireAvailableSessionFences(t, root, "")
		})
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
				})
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
				})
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
			})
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
