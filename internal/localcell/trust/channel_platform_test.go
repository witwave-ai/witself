//go:build linux || darwin || windows

package trust

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

func TestChannelWritePlatformBoundary(t *testing.T) {
	t.Run("missing_root", func(t *testing.T) {
		parent, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil || !channelCleanAbsolute(parent) || channelNoSymlinks(parent) != nil {
			t.Fatal("channel parent must be a resolved absolute path")
		}
		windows := runtime.GOOS == "windows"
		if !windows {
			if err := os.Chmod(parent, 0700); err != nil {
				t.Fatal("cannot prepare private channel parent")
			}
		}
		before := handoffPlatformDirectory(t, parent)
		if !windows && (before.Mode().Perm() != 0700 || !privateOwned(before)) {
			t.Fatal("channel parent must be private and owned")
		}
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
			t.Fatal("channel parent must start empty")
		}

		root := filepath.Join(parent, "root")
		if filepath.Dir(root) != parent || !channelCleanAbsolute(root) || privatePathComponents(root) != nil {
			t.Fatal("channel root must be a clean direct child")
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("channel root must start absent")
		}

		channel := "shell"
		if windows {
			channel = "msi"
		}
		receipt := channelTestReceipt(root, channel)
		if receipt.Revision != 1 || receipt.InstallingIdentity != channelTestIdentity() ||
			receipt.ComponentSet == nil || len(receipt.OwnedPaths) == 0 ||
			validateChannelReceipt(receipt, false) != nil {
			t.Fatal("first channel declaration must be complete and valid")
		}
		for _, name := range receipt.OwnedPaths {
			if status, err := channelPathStatus(name, receipt.InstallingIdentity); err != nil || status != "absent" {
				t.Fatal("declared package path must have absent status")
			}
			if err := channelNoSymlinks(name); err != nil {
				t.Fatal("declared package path must have symlink-free ancestry")
			}
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("channel root must remain absent after readiness checks")
		}

		snapshot := receipt
		snapshot.OwnedPaths = slices.Clone(receipt.OwnedPaths)
		componentSet := *receipt.ComponentSet
		snapshot.ComponentSet = &componentSet

		if !windows {
			if err := WriteChannelReceipt(t.Context(), root, receipt); err != ReasonStateIO {
				t.Fatal("channel writer accepted missing root")
			}
			createTestInstallation(t, root)
		}
		writeErr := WriteChannelReceipt(t.Context(), root, receipt)
		if !reflect.DeepEqual(receipt, snapshot) {
			t.Fatal("channel writer changed the declaration")
		}
		after := handoffPlatformDirectory(t, parent)
		if !os.SameFile(before, after) {
			t.Fatal("channel writer replaced the parent directory")
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal("cannot inspect channel parent after the write")
		}
		if windows {
			if writeErr != ReasonStateIO {
				t.Fatal("Windows channel writer must return ReasonStateIO")
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("Windows channel writer must leave the root absent")
			}
			if len(entries) != 0 {
				t.Fatal("Windows channel writer must leave the parent empty")
			}
			return
		}

		if writeErr != nil {
			t.Fatal("Unix channel writer must accept the first declaration")
		}
		if len(entries) != 1 || entries[0].Name() != filepath.Base(root) {
			t.Fatal("Unix channel writer must leave only the root in the parent")
		}
		dir := filepath.Join(root, "channel")
		for _, path := range []string{root, dir} {
			info := handoffPlatformDirectory(t, path)
			if info.Mode().Perm() != 0700 || !privateOwned(info) {
				t.Fatal("created channel directories must be private and owned")
			}
		}
		info, err := os.Lstat(filepath.Join(dir, "receipt.json"))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !privateOwned(info) {
			t.Fatal("created channel receipt must be a regular private file")
		}
		if got, err := ReadChannelReceipt(root); err != nil || !reflect.DeepEqual(got, snapshot) {
			t.Fatal("persisted channel receipt must match the original declaration")
		}
	})
}
