//go:build linux && amd64

package hostentry

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestOwnerPairOpen(t *testing.T) {
	for _, row := range []struct {
		state string
		want  error
	}{
		{"S1", lockfile.ErrAbsent},
		{"S2", lockfile.ErrAbsent},
		{"S3", trust.ReasonHandoffTransition},
		{"S4", lockfile.ErrAbsent},
	} {
		t.Run(row.state, func(t *testing.T) {
			parent, root := ownerPairFixture(t, row.state)
			const generation = "stable-1-0011223344556677"
			executable := filepath.Join(root, "payload", generation, "service_host", "service_host", BinaryName)
			if gotRoot, gotGeneration, ok := ExecutableLayout(executable); !ok || gotRoot != root || gotGeneration != generation {
				t.Fatal("fixture executable layout did not round-trip")
			}
			before := ownerPairTree(t, parent)

			start, err := Open(t.Context(), root, generation, executable)
			if start != nil {
				if start.Guard != nil && start.Close() != nil {
					t.Error("unexpected host guard failed to close")
				}
				t.Error("Open returned a Start on a non-cell root")
			}
			if err != row.want {
				switch {
				case errors.Is(err, lockfile.ErrAbsent):
					t.Error("Open returned unexpected or wrapped lock_absent")
				case errors.Is(err, trust.ReasonHandoffTransition):
					t.Error("Open returned unexpected or wrapped handoff_transition_invalid")
				case err == nil:
					t.Error("Open returned no refusal")
				default:
					t.Error("Open returned a different refusal class")
				}
			}
			ownerPairCompareTree(t, before, ownerPairTree(t, parent))
		})
	}
}

const ownerPairInstallation = "lc_owner_pair"

func ownerPairFixture(t *testing.T, state string) (parent, root string) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "owner-pair-test")

	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal("fixture temp directory is unavailable")
	}
	// MkdirTemp adds up to ten decimal digits. Keep the service socket
	// address within its Linux limit even with a long caller-supplied TMPDIR.
	if len(filepath.Join(base, "p0123456789", "r", "service", "control.sock")) > 107 {
		base, err = filepath.EvalSymlinks("/tmp")
		if err != nil {
			t.Fatal("short fixture temp directory is unavailable")
		}
	}
	parent, err = os.MkdirTemp(base, "p")
	if err != nil {
		t.Fatal("cannot create fixture parent")
	}
	binding := ownerPairPrivateDirectory(t, parent)
	t.Cleanup(func() {
		now, err := os.Lstat(parent)
		if err != nil || !os.SameFile(binding, now) {
			t.Error("fixture parent changed identity before cleanup")
			return
		}
		if os.RemoveAll(parent) != nil {
			t.Error("cannot clean fixture parent")
		}
	})
	root = filepath.Join(parent, "r")
	if len(filepath.Join(root, "service", "control.sock")) > 107 {
		t.Fatal("fixture service socket would exceed its address limit")
	}
	if os.Mkdir(root, 0700) != nil {
		t.Fatal("cannot create fixture root")
	}
	ownerPairPrivateDirectory(t, root)
	ownerPairWrite(t, filepath.Join(parent, "sibling"), "sibling sentinel")
	switch state {
	case "S1":
	case "S2":
		ownerPairWrite(t, filepath.Join(root, "unrelated"), "unrelated data")
	case "S3":
		if trust.CreateInstallation(t.Context(), root, ownerPairInstallation) != nil {
			t.Fatal("cannot publish fixture installation marker and fences")
		}
	case "S4":
		owner := filepath.Join(root, ".owner.lock")
		ownerPairWrite(t, owner, "")
		// Hold a reference without taking a lock so unlink-and-create cannot
		// recycle the original inode before the comparison.
		file, err := os.OpenFile(owner, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			t.Fatal("cannot retain the fixture owner lock inode")
		}
		t.Cleanup(func() {
			if file.Close() != nil {
				t.Error("cannot close the fixture owner lock reference")
			}
		})
	default:
		t.Fatal("unknown fixture state")
	}
	return parent, root
}

func ownerPairPrivateDirectory(t *testing.T, path string) fs.FileInfo {
	t.Helper()
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || physical != path {
		t.Fatal("fixture directory is not physical and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != fs.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("fixture directory lacks private mode or ownership")
	}
	return info
}

func ownerPairWrite(t *testing.T, path, body string) {
	t.Helper()
	if os.WriteFile(path, []byte(body), 0600) != nil {
		t.Fatal("cannot write private fixture file")
	}
}

type ownerPairEntry struct {
	info fs.FileInfo
	body string
}

func ownerPairTree(t *testing.T, parent string) map[string]ownerPairEntry {
	t.Helper()
	tree := make(map[string]ownerPairEntry)
	err := filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		label, err := filepath.Rel(parent, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := ownerPairEntry{info: info}
		switch {
		case info.Mode().IsRegular():
			file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(file)
			if err := errors.Join(readErr, file.Close()); err != nil {
				return err
			}
			item.body = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			item.body, err = os.Readlink(path)
			if err != nil {
				return err
			}
		}
		tree[label] = item
		return nil
	})
	if err != nil {
		t.Fatal("cannot snapshot the fixture tree")
	}
	return tree
}

func ownerPairCompareTree(t *testing.T, before, after map[string]ownerPairEntry) {
	t.Helper()
	for _, label := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[label]; !ok {
			t.Fatalf("fixture tree added %s", ownerPairLabel(label))
		}
	}
	for _, label := range slices.Sorted(maps.Keys(before)) {
		previous := before[label]
		current, ok := after[label]
		if !ok {
			t.Fatalf("fixture tree removed %s", ownerPairLabel(label))
		}
		if previous.info.Mode() != current.info.Mode() || previous.info.Size() != current.info.Size() ||
			!os.SameFile(previous.info, current.info) || previous.body != current.body {
			t.Fatalf("fixture tree changed %s", ownerPairLabel(label))
		}
	}
}

func ownerPairLabel(label string) string {
	switch label {
	case ".", "sibling", "r", "r/unrelated", "r/.owner.lock", "r/.service-host.lock",
		"r/run", "r/run/operation.lock", "r/owner-pair-extra":
		return label
	default:
		return "<other fixture entry>"
	}
}
