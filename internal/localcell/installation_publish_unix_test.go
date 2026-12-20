//go:build linux || darwin

package localcell

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

const installationPublishTestDestination = ".witself-installation.json"

type installationPublishFixture struct {
	root   *os.File
	dir    string
	marker []byte
}

func newInstallationPublishFixture(t *testing.T) installationPublishFixture {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	requireInstallationPublishFixture(t, err)
	dir := filepath.Join(parent, "installation")
	requireInstallationPublishFixture(t, os.Mkdir(dir, 0o700))
	root, err := os.Open(dir)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, root.Close()) })
	id, err := newLocalCellInstallationID(runtime.GOOS)
	requireInstallationPublishFixture(t, err)
	marker, err := json.Marshal(map[string]any{
		"format":          1,
		"root":            dir,
		"uid":             strconv.Itoa(os.Geteuid()),
		"installation_id": id,
	})
	requireInstallationPublishFixture(t, err)
	return installationPublishFixture{root: root, dir: dir, marker: append(marker, '\n')}
}

func requireInstallationPublishFixture(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("fixture operation failed (%T)", err)
	}
}

func installationPublishFile(t *testing.T, dir, leaf string, want []byte) os.FileInfo {
	t.Helper()
	path := filepath.Join(dir, leaf)
	entry, err := os.Lstat(path)
	requireInstallationPublishFixture(t, err)
	if entry.Mode() != 0o600 {
		t.Fatalf("file must be regular and private, mode %v", entry.Mode())
	}
	reopened, err := os.Open(path)
	requireInstallationPublishFixture(t, err)
	defer func() { requireInstallationPublishFixture(t, reopened.Close()) }()
	opened, err := reopened.Stat()
	requireInstallationPublishFixture(t, err)
	read, err := io.ReadAll(reopened)
	requireInstallationPublishFixture(t, err)
	if !os.SameFile(entry, opened) || !bytes.Equal(read, want) {
		t.Fatal("independently reopened entry has different identity or contents")
	}
	return entry
}

func installationPublishOnly(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	requireInstallationPublishFixture(t, err)
	if len(entries) != len(want) {
		t.Fatalf("found %d entries, want %d", len(entries), len(want))
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatal("directory contains an unexpected entry")
		}
	}
}

func (fixture installationPublishFixture) checkHeld(t *testing.T, at string) {
	t.Helper()
	held, err := fixture.root.Stat()
	requireInstallationPublishFixture(t, err)
	named, err := os.Stat(at)
	requireInstallationPublishFixture(t, err)
	if !held.IsDir() || !os.SameFile(held, named) {
		t.Fatal("caller descriptor no longer holds the original directory")
	}
}

func (fixture installationPublishFixture) checkPublish(t *testing.T, want installationPublishResult, steps []installationPublishStep, hook installationPublishHook) {
	t.Helper()
	var observed []installationPublishStep
	var temporary string
	got := publishInstallationMarker(fixture.root, fixture.marker, func(step installationPublishStep, leaf string, run func() error) error {
		if filepath.Base(leaf) != leaf || leaf == "." || leaf == ".." || leaf == installationPublishTestDestination {
			t.Fatal("staging must use a separate temporary leaf")
		}
		if len(observed) == 0 {
			temporary = leaf
		} else if leaf != temporary {
			t.Fatal("publication switched temporary leaves")
		}
		observed = append(observed, step)
		if hook != nil {
			return hook(step, leaf, run)
		}
		return run()
	})
	if got != want {
		t.Fatalf("result %d, want %d", got, want)
	}
	if !slices.Equal(observed, steps) {
		t.Fatalf("operations %v, want %v", observed, steps)
	}
}

func TestInstallationPublish(t *testing.T) {
	const destination = installationPublishTestDestination
	create, write, syncFile := installationPublishCreate, installationPublishWrite, installationPublishFileSync
	closeFile, rename, syncParent := installationPublishClose, installationPublishRename, installationPublishParentSync
	throughRename := []installationPublishStep{create, write, syncFile, closeFile, rename}
	throughParentSync := []installationPublishStep{create, write, syncFile, closeFile, rename, syncParent}

	t.Run("success", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		var staged os.FileInfo
		fixture.checkPublish(t, installationPublishOK, throughParentSync, func(step installationPublishStep, temporary string, run func() error) error {
			if step == rename {
				staged = installationPublishFile(t, fixture.dir, temporary, fixture.marker)
				installationPublishOnly(t, fixture.dir, temporary)
			}
			return run()
		})
		published := installationPublishFile(t, fixture.dir, destination, fixture.marker)
		if !os.SameFile(staged, published) {
			t.Fatal("publication did not preserve the staged file identity")
		}
		installationPublishOnly(t, fixture.dir, destination)
		fixture.checkHeld(t, fixture.dir)
	})

	t.Run("late_collision", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		competitor := []byte("late competing marker\n")
		var competingEntry os.FileInfo
		fixture.checkPublish(t, installationPublishCollision, throughRename, func(step installationPublishStep, temporary string, run func() error) error {
			if step != rename {
				return run()
			}
			installationPublishFile(t, fixture.dir, temporary, fixture.marker)
			installationPublishOnly(t, fixture.dir, temporary)
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(fixture.dir, destination), competitor, 0o600))
			competingEntry = installationPublishFile(t, fixture.dir, destination, competitor)
			err := run()
			if err != unix.EEXIST {
				t.Fatalf("native no-replace operation must report EEXIST, got %T", err)
			}
			return err
		})
		if !os.SameFile(competingEntry, installationPublishFile(t, fixture.dir, destination, competitor)) {
			t.Fatal("publication replaced the late competitor")
		}
		installationPublishOnly(t, fixture.dir, destination)
		fixture.checkHeld(t, fixture.dir)
	})

	t.Run("moved_parent", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		moved := filepath.Join(filepath.Dir(fixture.dir), "moved")
		decoy := []byte("marker in the replacement directory\n")
		var replacementEntry, staged os.FileInfo
		fixture.checkPublish(t, installationPublishOK, throughParentSync, func(step installationPublishStep, temporary string, run func() error) error {
			switch step {
			case create:
				requireInstallationPublishFixture(t, os.Rename(fixture.dir, moved))
				requireInstallationPublishFixture(t, os.Mkdir(fixture.dir, 0o700))
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(fixture.dir, destination), decoy, 0o600))
				replacementEntry = installationPublishFile(t, fixture.dir, destination, decoy)
			case rename:
				staged = installationPublishFile(t, moved, temporary, fixture.marker)
				installationPublishOnly(t, moved, temporary)
			}
			return run()
		})
		if !os.SameFile(staged, installationPublishFile(t, moved, destination, fixture.marker)) {
			t.Fatal("publication did not move the staged entry inside the held directory")
		}
		if !os.SameFile(replacementEntry, installationPublishFile(t, fixture.dir, destination, decoy)) {
			t.Fatal("publication affected the replacement directory")
		}
		installationPublishOnly(t, moved, destination)
		installationPublishOnly(t, fixture.dir, destination)
		fixture.checkHeld(t, moved)
	})

	t.Run("temporary_collision", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		competitor := []byte("pre-existing staging entry\n")
		var occupied string
		var competingEntry os.FileInfo
		fixture.checkPublish(t, installationPublishCreateFailed, []installationPublishStep{create}, func(step installationPublishStep, temporary string, run func() error) error {
			if step != create {
				t.Fatal("exclusive creation failure reached a later operation")
			}
			occupied = temporary
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(fixture.dir, temporary), competitor, 0o600))
			competingEntry = installationPublishFile(t, fixture.dir, temporary, competitor)
			err := run()
			if err != unix.EEXIST {
				t.Fatalf("native exclusive creation must report EEXIST, got %T", err)
			}
			return err
		})
		if !os.SameFile(competingEntry, installationPublishFile(t, fixture.dir, occupied, competitor)) {
			t.Fatal("exclusive creation affected the incumbent entry")
		}
		installationPublishOnly(t, fixture.dir, occupied)
		fixture.checkHeld(t, fixture.dir)
	})

	for _, failure := range []struct {
		name string
		step installationPublishStep
		want installationPublishResult
		ops  []installationPublishStep
	}{
		{"write_failure", write, installationPublishWriteFailed, []installationPublishStep{create, write, closeFile}},
		{"file_sync_failure", syncFile, installationPublishFileSyncFailed, []installationPublishStep{create, write, syncFile, closeFile}},
		{"close_failure", closeFile, installationPublishCloseFailed, []installationPublishStep{create, write, syncFile, closeFile}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			fixture := newInstallationPublishFixture(t)
			fixture.checkPublish(t, failure.want, failure.ops, func(step installationPublishStep, temporary string, run func() error) error {
				if step != failure.step {
					return run()
				}
				if step == write {
					partial := fixture.marker[:len(fixture.marker)/2]
					requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(fixture.dir, temporary), partial, 0o600))
					installationPublishFile(t, fixture.dir, temporary, partial)
				} else {
					installationPublishFile(t, fixture.dir, temporary, fixture.marker)
					if step == closeFile {
						requireInstallationPublishFixture(t, run())
					}
				}
				return unix.EIO
			})
			installationPublishOnly(t, fixture.dir)
			fixture.checkHeld(t, fixture.dir)
		})
	}

	t.Run("parent_sync_failure", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		var staged os.FileInfo
		fixture.checkPublish(t, installationPublishParentSyncFailed, throughParentSync, func(step installationPublishStep, temporary string, run func() error) error {
			switch step {
			case rename:
				staged = installationPublishFile(t, fixture.dir, temporary, fixture.marker)
			case syncParent:
				if !os.SameFile(staged, installationPublishFile(t, fixture.dir, destination, fixture.marker)) {
					t.Fatal("parent sync was attempted before the staged entry was committed")
				}
				installationPublishOnly(t, fixture.dir, destination)
				return unix.EIO
			}
			return run()
		})
		if !os.SameFile(staged, installationPublishFile(t, fixture.dir, destination, fixture.marker)) {
			t.Fatal("parent sync failure changed the committed marker")
		}
		installationPublishOnly(t, fixture.dir, destination)
		fixture.checkHeld(t, fixture.dir)
	})
}

type installationPublishErrorCase struct {
	name  string
	errno error
	want  installationPublishResult
}

func testInstallationPublishErrors(t *testing.T, cases []installationPublishErrorCase) {
	t.Helper()
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newInstallationPublishFixture(t)
			const destination = installationPublishTestDestination
			competitor := []byte("existing installation marker\n")
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(fixture.dir, destination), competitor, 0o600))
			before := installationPublishFile(t, fixture.dir, destination, competitor)
			steps := []installationPublishStep{installationPublishCreate, installationPublishWrite, installationPublishFileSync, installationPublishClose, installationPublishRename}
			fixture.checkPublish(t, test.want, steps, func(step installationPublishStep, temporary string, run func() error) error {
				if step == installationPublishRename {
					installationPublishFile(t, fixture.dir, temporary, fixture.marker)
					return test.errno
				}
				return run()
			})
			if !os.SameFile(before, installationPublishFile(t, fixture.dir, destination, competitor)) {
				t.Fatal("rename failure replaced the existing marker")
			}
			installationPublishOnly(t, fixture.dir, destination)
			fixture.checkHeld(t, fixture.dir)
		})
	}
}

func TestInstallationPublishDirect(t *testing.T) {
	const destination = installationPublishTestDestination

	t.Run("success", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		installationPublishOnly(t, fixture.dir)
		fixture.checkHeld(t, fixture.dir)
		originalRoot, err := fixture.root.Stat()
		requireInstallationPublishFixture(t, err)
		if originalRoot.Mode() != os.ModeDir|0o700 {
			t.Fatal("held directory is not private")
		}
		marker := bytes.Clone(fixture.marker)

		if publishInstallationMarker(fixture.root, fixture.marker, nil) != installationPublishOK {
			t.Fatal("direct publication did not succeed")
		}
		if !bytes.Equal(fixture.marker, marker) {
			t.Fatal("direct publication changed the marker input")
		}
		installationPublishOnly(t, fixture.dir, destination)
		installationPublishFile(t, fixture.dir, destination, marker)
		fixture.checkHeld(t, fixture.dir)
		held, err := fixture.root.Stat()
		requireInstallationPublishFixture(t, err)
		if !os.SameFile(originalRoot, held) || held.Mode() != originalRoot.Mode() {
			t.Fatal("direct publication changed the held directory")
		}
	})

	t.Run("existing_destination", func(t *testing.T) {
		fixture := newInstallationPublishFixture(t)
		installationPublishOnly(t, fixture.dir)
		fixture.checkHeld(t, fixture.dir)
		originalRoot, err := fixture.root.Stat()
		requireInstallationPublishFixture(t, err)
		if originalRoot.Mode() != os.ModeDir|0o700 {
			t.Fatal("held directory is not private")
		}
		marker := bytes.Clone(fixture.marker)
		competitor := []byte("pre-existing destination\n")
		if bytes.Equal(competitor, marker) {
			t.Fatal("competitor must differ from the marker input")
		}
		path := filepath.Join(fixture.dir, destination)
		requireInstallationPublishFixture(t, os.WriteFile(path, competitor, 0o600))
		installationPublishOnly(t, fixture.dir, destination)
		before := installationPublishFile(t, fixture.dir, destination, competitor)

		witness, err := os.Open(path)
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, witness.Close()) })
		original, err := witness.Stat()
		requireInstallationPublishFixture(t, err)
		if !os.SameFile(before, original) || original.Mode() != 0o600 {
			t.Fatal("witness did not open the original private competitor")
		}

		if publishInstallationMarker(fixture.root, fixture.marker, nil) != installationPublishCollision {
			t.Fatal("direct publication did not report a collision")
		}
		if !bytes.Equal(fixture.marker, marker) {
			t.Fatal("direct publication changed the marker input on collision")
		}
		installationPublishOnly(t, fixture.dir, destination)
		after := installationPublishFile(t, fixture.dir, destination, competitor)
		witnessed, err := witness.Stat()
		requireInstallationPublishFixture(t, err)
		if !os.SameFile(original, after) || !os.SameFile(original, witnessed) || witnessed.Mode() != original.Mode() {
			t.Fatal("direct publication changed the original competitor")
		}
		fixture.checkHeld(t, fixture.dir)
		held, err := fixture.root.Stat()
		requireInstallationPublishFixture(t, err)
		if !os.SameFile(originalRoot, held) || held.Mode() != originalRoot.Mode() {
			t.Fatal("direct publication changed the held directory on collision")
		}
	})
}
