package trust

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func installationHoldUser(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
}

func writeHeldInstallationMarker(t *testing.T, path, root, uid, id string) []byte {
	t.Helper()
	raw, err := lockfile.EncodeInstallationRecord(root, uid, id)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.WriteFile(path, raw, 0600))
	return raw
}

func installationHoldFixture(t *testing.T) (root, marker string, raw []byte) {
	t.Helper()
	root = filepath.Join(installationParent(t), "cell")
	requireInstallationPublishFixture(t, os.Mkdir(root, 0700))
	marker = filepath.Join(root, installationMarker)
	raw = writeHeldInstallationMarker(t, marker, root, strconv.Itoa(os.Geteuid()), testInstallationID)
	return root, marker, raw
}

func installationHoldDirectoryTimes(t *testing.T, parent string) map[string][2]syscall.Timespec {
	t.Helper()
	times := make(map[string][2]syscall.Timespec)
	err := filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		times[path] = [2]syscall.Timespec{stat.Ctim, stat.Mtim}
		return nil
	})
	requireInstallationPublishFixture(t, err)
	return times
}

func TestInstallationHoldRefusals(t *testing.T) {
	installationHoldUser(t)
	for _, row := range []struct {
		name   string
		change func(t *testing.T, root, marker string)
		want   error
	}{
		{"missing_root", func(t *testing.T, root, _ string) {
			requireInstallationPublishFixture(t, os.RemoveAll(root))
		}, os.ErrNotExist},
		{"missing_marker", func(t *testing.T, _, marker string) {
			requireInstallationPublishFixture(t, os.Remove(marker))
		}, os.ErrNotExist},
		{"foreign_file", func(t *testing.T, root, marker string) {
			requireInstallationPublishFixture(t, os.Rename(marker, filepath.Join(root, "foreign")))
		}, os.ErrNotExist},
		{"marker_symlink", func(t *testing.T, root, marker string) {
			outside := filepath.Join(filepath.Dir(root), "target")
			requireInstallationPublishFixture(t, os.Rename(marker, outside))
			requireInstallationPublishFixture(t, os.Symlink(outside, marker))
		}, ReasonInstallationInvalid},
		{"marker_hardlink", func(t *testing.T, root, marker string) {
			requireInstallationPublishFixture(t, os.Link(marker, filepath.Join(root, "extra")))
		}, ReasonInstallationInvalid},
		{"marker_mode", func(t *testing.T, _, marker string) {
			requireInstallationPublishFixture(t, os.Chmod(marker, 0644))
		}, ReasonInstallationInvalid},
		{"marker_special_mode", func(t *testing.T, _, marker string) {
			requireInstallationPublishFixture(t, os.Chmod(marker, os.ModeSetuid|0600))
		}, ReasonInstallationInvalid},
		{"wrong_record_root", func(t *testing.T, root, marker string) {
			writeHeldInstallationMarker(t, marker, root+"-other", strconv.Itoa(os.Geteuid()), testInstallationID)
		}, ReasonInstallationInvalid},
		{"wrong_record_uid", func(t *testing.T, root, marker string) {
			writeHeldInstallationMarker(t, marker, root, strconv.Itoa(os.Geteuid()+1), testInstallationID)
		}, ReasonInstallationInvalid},
		{"malformed_record", func(t *testing.T, _, marker string) {
			requireInstallationPublishFixture(t, os.WriteFile(marker, []byte("{}"), 0600))
		}, ReasonInstallationInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, marker, _ := installationHoldFixture(t)
			row.change(t, root, marker)
			parent := filepath.Dir(root)
			before := installationSnapshot(t, parent)
			times := installationHoldDirectoryTimes(t, parent)
			hold, err := HoldInstallation(t.Context(), root)
			if hold != nil || err != row.want {
				_ = hold.Close()
				t.Fatalf("record admission returned %v, want %v", err, row.want)
			}
			requireUnchangedInstallation(t, parent, before)
			if !maps.Equal(times, installationHoldDirectoryTimes(t, parent)) {
				t.Fatal("record refusal changed directory modification or change times")
			}
			if row.name == "malformed_record" {
				record := writeHeldInstallationMarker(t, marker, root, strconv.Itoa(os.Geteuid()), testInstallationID)
				runInstallationHoldPeer(t, root, "open")
				if got, err := os.ReadFile(marker); err != nil || string(got) != string(record) {
					t.Fatal("acquiring a corrected record modified its bytes")
				}
			}
		})
	}
}

func TestInstallationHoldRejectsRootUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root-user refusal requires effective UID 0")
	}
	root := filepath.Join(installationParent(t), "missing")
	hold, err := HoldInstallation(t.Context(), root)
	if hold != nil || err != ReasonInstallationInvalid {
		_ = hold.Close()
		t.Fatalf("root-user record admission returned %v, want %v", err, ReasonInstallationInvalid)
	}
}

func TestInstallationHoldNeverCreatesRecord(t *testing.T) {
	installationHoldUser(t)
	root, marker, _ := installationHoldFixture(t)
	parent := filepath.Dir(root)
	var before map[string]installationEntry
	var times map[string][2]syscall.Timespec
	ctx := &removalLockLook{Context: t.Context(), first: func() {
		// Remove the name after the initial lookup and before the real lock open.
		requireInstallationPublishFixture(t, os.Remove(marker))
		before = installationSnapshot(t, parent)
		times = installationHoldDirectoryTimes(t, parent)
	}}
	hold, err := HoldInstallation(ctx, root)
	if hold != nil || err != os.ErrNotExist {
		_ = hold.Close()
		t.Fatalf("record admission after disappearance returned %v, want %v", err, os.ErrNotExist)
	}
	requireUnchangedInstallation(t, parent, before)
	if !maps.Equal(times, installationHoldDirectoryTimes(t, parent)) {
		t.Fatal("record refusal changed directory modification or change times")
	}
}

func TestInstallationHoldRevalidate(t *testing.T) {
	installationHoldUser(t)
	for _, row := range []struct {
		name   string
		change func(t *testing.T, root, marker string, raw []byte) func()
	}{
		{"marker_bytes", func(t *testing.T, _, marker string, raw []byte) func() {
			requireInstallationPublishFixture(t, os.WriteFile(marker, append(raw, '\n'), 0600))
			return func() { requireInstallationPublishFixture(t, os.WriteFile(marker, raw, 0600)) }
		}},
		{"marker_replaced", func(t *testing.T, root, marker string, _ []byte) func() {
			old := marker + ".old"
			requireInstallationPublishFixture(t, os.Rename(marker, old))
			writeHeldInstallationMarker(t, marker, root, strconv.Itoa(os.Geteuid()), "other-installation")
			return func() { requireInstallationPublishFixture(t, os.Rename(old, marker)) }
		}},
		{"ancestor_replaced", func(t *testing.T, root, _ string, _ []byte) func() {
			parent := filepath.Dir(root)
			old := parent + ".old"
			requireInstallationPublishFixture(t, os.Rename(parent, old))
			t.Cleanup(func() { requireInstallationPublishFixture(t, os.RemoveAll(old)) })
			requireInstallationPublishFixture(t, os.Mkdir(parent, 0700))
			moved := filepath.Join(old, filepath.Base(root))
			requireInstallationPublishFixture(t, os.Rename(moved, root))
			return func() {
				requireInstallationPublishFixture(t, os.Rename(root, moved))
				requireInstallationPublishFixture(t, os.Remove(parent))
				requireInstallationPublishFixture(t, os.Rename(old, parent))
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, marker, raw := installationHoldFixture(t)
			hold, err := HoldInstallation(t.Context(), root)
			requireInstallationPublishFixture(t, err)
			t.Cleanup(func() { requireInstallationPublishFixture(t, hold.Close()) })
			requireInstallationPublishFixture(t, hold.Revalidate(t.Context()))
			restore := row.change(t, root, marker, raw)
			if err := hold.Revalidate(t.Context()); err != ReasonInstallationInvalid {
				t.Fatalf("record revalidation after change returned %v, want %v", err, ReasonInstallationInvalid)
			}
			restore()
			if err := hold.Revalidate(t.Context()); err != ReasonInstallationInvalid {
				t.Fatalf("record revalidation after restoration returned %v, want %v", err, ReasonInstallationInvalid)
			}
		})
	}
}

func TestInstallationHoldProcess(t *testing.T) {
	installationHoldUser(t)
	if len(os.Args) == 5 && os.Args[2] == "--" {
		hold, err := HoldInstallation(t.Context(), os.Args[3])
		if os.Args[4] == "busy" {
			if hold != nil || err != ReasonInstallationBusy {
				_ = hold.Close()
				t.Fatalf("contended record returned %v, want %v", err, ReasonInstallationBusy)
			}
			return
		}
		requireInstallationPublishFixture(t, err)
		if hold.ID() != testInstallationID {
			t.Fatal("hold returned the wrong installation ID")
		}
		requireInstallationPublishFixture(t, hold.Close())
		return
	}
	root, marker, raw := installationHoldFixture(t)
	// The marker is usable irrespective of any surrounding removal admission.
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "foreign"), []byte("keep"), 0600))
	hold, err := HoldInstallation(t.Context(), root)
	if err != nil {
		t.Fatalf("independent record admission returned %v", err)
	}
	t.Cleanup(func() { requireInstallationPublishFixture(t, hold.Close()) })
	if hold.ID() != testInstallationID {
		t.Fatal("hold returned the wrong installation ID")
	}
	// A contender must meet the record lock before decoding the marker.
	requireInstallationPublishFixture(t, os.WriteFile(marker, []byte("{}"), 0600))
	runInstallationHoldPeer(t, root, "busy")
	requireInstallationPublishFixture(t, os.WriteFile(marker, raw, 0600))
	requireInstallationPublishFixture(t, hold.Close())
	requireInstallationPublishFixture(t, hold.Close())
	if err := hold.Revalidate(t.Context()); err != ReasonInstallationInvalid {
		t.Fatalf("closed record revalidation returned %v, want %v", err, ReasonInstallationInvalid)
	}
	runInstallationHoldPeer(t, root, "open")
}

func runInstallationHoldPeer(t *testing.T, root, outcome string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	executable, err := os.Executable()
	requireInstallationPublishFixture(t, err)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestInstallationHoldProcess$", "--", root, outcome)
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(), "GORACE=atexit_sleep_ms=0"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("record peer expected %s, exited with %v\n%s", outcome, err, output)
	}
}
