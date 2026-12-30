//go:build linux

package localcell

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const updateCapacityTestBlock = 4096

func updateCapacityFixture(t *testing.T) (*os.File, string) {
	t.Helper()
	box := t.TempDir()
	tree := filepath.Join(box, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, filepath.Join(tree, "member")
}

func TestUpdateCapacityVolume(t *testing.T) {
	root, member := updateCapacityFixture(t)
	// Use the opened root even after its pathname stops naming it.
	original := root.Name()
	moved := original + "-moved"
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(root.Fd()), &stat); err != nil {
		t.Fatal(err)
	}
	got, err := observeUpdateCapacityVolume(root)
	if err != nil || got.blockSize != uint64(stat.Frsize) {
		t.Fatalf("reopened name no longer names the held volume: %+v, %v", got, err)
	}
	file, err := os.OpenFile(filepath.Join(moved, "tree", filepath.Base(member)), os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if got, err := observeUpdateCapacityVolume(file); got != (updateCapacityVolume{}) || !errors.Is(err, errUpdateCapacityUnknown) {
		t.Fatalf("file descriptor is not a volume root: %+v, %v", got, err)
	}
}

func TestUpdateCapacityVolumeUnits(t *testing.T) {
	stat := unix.Statfs_t{Frsize: 4096, Bsize: 8192, Blocks: 10, Bfree: 8, Bavail: 6, Files: 9, Ffree: 7}
	got, err := updateCapacityVolumeFromStat(stat)
	if err != nil || got != (updateCapacityVolume{4096, 6, 7}) {
		t.Fatalf("want allocation fragment, available blocks and free inodes: %+v, %v", got, err)
	}
	stat.Bavail, stat.Ffree = 0, 0
	got, err = updateCapacityVolumeFromStat(stat)
	if err != nil || got != (updateCapacityVolume{4096, 0, 0}) {
		t.Fatalf("exhausted free space and inodes are observed zeroes: %+v, %v", got, err)
	}
	for _, row := range []struct {
		name   string
		change func(*unix.Statfs_t)
	}{
		{"block_size_missing", func(s *unix.Statfs_t) { s.Frsize = 0 }},
		{"available_blocks_invalid", func(s *unix.Statfs_t) { s.Bavail = s.Blocks + 1 }},
		{"inode_accounting_missing", func(s *unix.Statfs_t) { s.Files = 0 }},
		{"free_inodes_invalid", func(s *unix.Statfs_t) { s.Ffree = s.Files + 1 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := stat
			row.change(&input)
			got, err := updateCapacityVolumeFromStat(input)
			if got != (updateCapacityVolume{}) || !errors.Is(err, errUpdateCapacityUnknown) {
				t.Fatalf("missing or inconsistent volume measurement must refuse: %+v, %v", got, err)
			}
		})
	}
}

func TestUpdateCapacityTree(t *testing.T) {
	t.Run("independent_directories", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		stage := filepath.Join(root.Name(), "staging")
		if err := os.Mkdir(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{member, filepath.Join(stage, "builder"), filepath.Join(stage, "ticket")} {
			if err := os.WriteFile(file, []byte("entry"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string]uint64{"tree": 2, "staging": 3} {
			got, err := measureUpdateCapacityTree(t.Context(), root, name, updateCapacityTestBlock)
			if err != nil || got.inodes != want {
				t.Fatalf("each named tree has its own footprint: want %d inodes, got %+v, %v", want, got, err)
			}
		}
	})
	t.Run("directory_root", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		if err := os.WriteFile(member, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		usage, err := measureUpdateCapacityTree(t.Context(), root, "tree/member", updateCapacityTestBlock)
		if usage != (updateCapacityUsage{}) || !errors.Is(err, errUpdateCapacityUnknown) {
			t.Fatalf("top entry must be a directory: %+v, %v", usage, err)
		}
		dir, err := os.Open(filepath.Dir(member))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = dir.Close() }()
		usage, err = measureUpdateCapacityTree(t.Context(), dir, ".", updateCapacityTestBlock)
		if err != nil || usage.inodes != 2 {
			t.Fatalf("held directory itself can be measured: %+v, %v", usage, err)
		}
	})
	t.Run("sparse", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		const size = 8<<20 + 1
		if err := os.WriteFile(member, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(member, size); err != nil {
			t.Fatal(err)
		}
		got, err := measureUpdateCapacityTree(t.Context(), root, "tree", updateCapacityTestBlock)
		if err != nil || got.copyBytes < size-1+2*updateCapacityTestBlock || got.copyBytes%updateCapacityTestBlock != 0 ||
			got.occupiedBytes >= size || got.inodes != 2 {
			t.Fatalf("sparse member must charge its rounded dense copy and both inodes: %+v, %v", got, err)
		}
	})
	for _, row := range []struct {
		name  string
		plant func(path string) error
	}{
		{"hard_link", func(path string) error { return os.Link(path, path+"-alias") }},
		{"symlink", func(path string) error { return os.Symlink(filepath.Base(path), path+"-alias") }},
		{"device_like_fifo", func(path string) error { return unix.Mkfifo(path+"-fifo", 0o600) }},
		{"public_file", func(path string) error { return os.Chmod(path, 0o644) }},
		{"public_directory", func(path string) error { return os.Chmod(filepath.Dir(path), 0o755) }},
		{"pending_name", func(path string) error { return os.Rename(path, filepath.Join(filepath.Dir(path), ".pending-left")) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, member := updateCapacityFixture(t)
			if err := os.WriteFile(member, []byte("member"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := row.plant(member); err != nil {
				t.Fatal(err)
			}
			got, err := measureUpdateCapacityTree(t.Context(), root, "tree", updateCapacityTestBlock)
			if got != (updateCapacityUsage{}) || !errors.Is(err, errUpdateCapacityUnknown) {
				t.Fatalf("unsupported member must give an unknown tree: %+v, %v", got, err)
			}
		})
	}
	t.Run("growth_of_closed_member", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		if err := os.WriteFile(member, []byte("member"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Two entries were read and closed before the second descent begins.
		ctx := &updateCapacityCutContext{Context: t.Context(), when: 3, cut: func() {
			if err := os.Truncate(member, 2*updateCapacityTestBlock); err != nil {
				t.Fatal(err)
			}
		}}
		got, err := measureUpdateCapacityTree(ctx, root, "tree", updateCapacityTestBlock)
		if got != (updateCapacityUsage{}) || !errors.Is(err, errUpdateCapacityChanged) {
			t.Fatalf("growth during measurement must refuse: %+v, %v", got, err)
		}
	})
	t.Run("directory_changes_after_listing", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		if err := os.WriteFile(member, []byte("member"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Unix(1, 0)
		if err := os.Chtimes(filepath.Dir(member), old, old); err != nil {
			t.Fatal(err)
		}
		// Add an entry after the second enumeration but before visiting its child.
		ctx := &updateCapacityCutContext{Context: t.Context(), when: 4, cut: func() {
			if err := os.WriteFile(member+"-added", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}}
		got, err := measureUpdateCapacityTree(ctx, root, "tree", updateCapacityTestBlock)
		if got != (updateCapacityUsage{}) || !errors.Is(err, errUpdateCapacityChanged) {
			t.Fatalf("post-listing change must refuse: %+v, %v", got, err)
		}
	})
}

type updateCapacityCutContext struct {
	context.Context
	calls, when int
	cut         func()
}

func (c *updateCapacityCutContext) Err() error {
	c.calls++
	if c.calls == c.when {
		c.cut()
	}
	return c.Context.Err()
}

func TestUpdateCapacityMount(t *testing.T) {
	root, member := updateCapacityFixture(t)
	source := filepath.Join(root.Name(), "outside")
	for _, dir := range []string{source, member} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A same-device bind proves that comparing device numbers would miss this cut.
	if err := unix.Mount(source, member, "", unix.MS_BIND, ""); err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
			t.Skipf("bind mount unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(member, unix.MNT_DETACH); err != nil {
			t.Error(err)
		}
	})
	got, err := measureUpdateCapacityTree(t.Context(), root, "tree", updateCapacityTestBlock)
	if got != (updateCapacityUsage{}) || !errors.Is(err, errUpdateCapacityUnknown) {
		t.Fatalf("same-device second mount must be refused: %+v, %v", got, err)
	}
}

func TestUpdateCapacityArithmetic(t *testing.T) {
	for _, row := range []struct {
		name  string
		usage updateCapacityUsage
		stat  unix.Stat_t
		block uint64
	}{
		{"allocation", updateCapacityUsage{}, unix.Stat_t{Blocks: math.MaxInt64}, 1},
		{"rounding", updateCapacityUsage{}, unix.Stat_t{Blocks: (math.MaxUint64 / 512)}, 1 << 63},
		{"occupied_sum", updateCapacityUsage{occupiedBytes: math.MaxUint64}, unix.Stat_t{Blocks: 1}, 1},
		{"copy_sum", updateCapacityUsage{copyBytes: math.MaxUint64}, unix.Stat_t{Size: 1, Blocks: 1}, 1},
		{"inode_sum", updateCapacityUsage{inodes: math.MaxUint64}, unix.Stat_t{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.usage.addUpdateCapacityStat(row.stat, row.block) {
				t.Fatal("overflow must make the size unobservable")
			}
		})
	}
}
