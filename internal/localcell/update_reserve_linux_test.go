//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The native exhaustion proof uses a bounded, disposable ext4 volume. The test
// never fills the volume holding the worktree or uses sudo to obtain a mount.
func updateReserveTestVolume(t *testing.T) string {
	t.Helper()
	_, control := os.Stat("/dev/loop-control")
	_, device := os.Stat("/dev/loop0")
	if errors.Is(control, os.ErrNotExist) && errors.Is(device, os.ErrNotExist) {
		t.Skip("native reserve exhaustion requires a small loop volume: no loop devices are exposed")
	}
	for _, command := range []string{"mke2fs", "mount", "umount"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skipf("native reserve exhaustion requires a small loop volume: %s unavailable", command)
		}
	}
	base := t.TempDir()
	image := filepath.Join(base, "volume.img")
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	updateHoldCheck(t, err)
	updateHoldCheck(t, errors.Join(f.Truncate(8<<20), f.Close()))
	owner := fmt.Sprintf("root_owner=%d:%d", os.Geteuid(), os.Getegid())
	if err := exec.CommandContext(t.Context(), "mke2fs", "-q", "-F", "-t", "ext4", "-b", "4096", "-m", "0", "-N", "128", "-E", owner, image).Run(); err != nil {
		t.Fatalf("could not format the small reserve test volume: %v", err)
	}
	point := filepath.Join(base, "mount")
	updateHoldCheck(t, os.Mkdir(point, 0o700))
	if output, err := exec.CommandContext(t.Context(), "mount", "-n", "-t", "ext4", "-o", "loop,nodev,nosuid,noexec", image, point).CombinedOutput(); err != nil {
		message := strings.ToLower(string(output))
		for _, unavailable := range []string{"permission denied", "operation not permitted", "must be superuser", "failed to setup loop device"} {
			if strings.Contains(message, unavailable) {
				t.Skip("native reserve exhaustion requires a small loop volume mount without elevated rights")
			}
		}
		t.Fatalf("could not mount the small reserve test volume: %v", err)
	}
	t.Cleanup(func() {
		if err := exec.Command("umount", "-n", point).Run(); err != nil {
			t.Errorf("could not unmount the small reserve test volume: %v", err)
		}
	})
	updateHoldCheck(t, os.Chmod(point, 0o700))
	return point
}

func updateReserveTestStoreOnVolume(t *testing.T, point string) updateStore {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, err := New(Config{Root: filepath.Join(point, "cell")})
	updateHoldCheck(t, err)
	for _, name := range []string{".", "run", "journal"} {
		updateHoldCheck(t, os.Mkdir(c.path(name), 0o700))
	}
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile} {
		updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
	}
	writeUpdateStoreFixtureOwner(t, c, "store-installation")
	return openUpdateStoreFixture(t, c)
}

func updateReserveTestFill(t *testing.T, point string) {
	t.Helper()
	fill := filepath.Join(point, "fill")
	updateHoldCheck(t, os.Mkdir(fill, 0o700))
	f, err := os.OpenFile(filepath.Join(fill, "blocks"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, f.Close()) }()
	// Spend the inodes first so putting names in this directory can use any
	// metadata blocks it needs before the block fill spends the remainder.
	for i := range 256 {
		name := filepath.Join(fill, strconv.Itoa(i))
		err := os.WriteFile(name, nil, 0o600)
		if errors.Is(err, unix.ENOSPC) {
			break
		}
		updateHoldCheck(t, err)
	}
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(point, &volume))
	if volume.Blocks > 2048 || volume.Ffree != 0 {
		t.Fatalf("bounded fill did not exhaust the inodes (free = %d)", volume.Ffree)
	}
	for offset := int64(0); offset <= 8<<20; offset += volume.Frsize {
		err := unix.Fallocate(int(f.Fd()), 0, offset, volume.Frsize)
		if errors.Is(err, unix.ENOSPC) {
			break
		}
		updateHoldCheck(t, err)
	}
	updateHoldCheck(t, f.Sync())
	updateHoldCheck(t, unix.Statfs(point, &volume))
	if volume.Bavail != 0 || volume.Ffree != 0 {
		t.Fatalf("bounded fill left %d blocks and %d inodes available", volume.Bavail, volume.Ffree)
	}
}

type updateReserveTestFixture struct {
	store updateStore
	key   updateTxnKey
	dir   string
	block uint64
}

var updateReserveTestNames = [...]string{"settlement-1", "settlement-2", "settlement-3", "settlement-4", "working"}

func newUpdateReserveTestFixture(t *testing.T, s updateStore) updateReserveTestFixture {
	t.Helper()
	p := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	key := updateTxnKey{installation: s.scope.InstallationID, operation: p.OperationID, generation: p.Initial.Counter}
	dir := s.cell.path("journal", "updates", key.operation, "reserve")
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(filepath.Dir(dir), &volume))
	if volume.Frsize <= 0 {
		t.Fatal("reserve fixture volume has no positive block size")
	}
	return updateReserveTestFixture{s, key, dir, uint64(volume.Frsize)}
}

func (f *updateReserveTestFixture) fresh(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.store.hold.Close())
	f.store = openUpdateStoreFixture(t, f.store.cell)
}

func (f updateReserveTestFixture) create(ctx context.Context) error {
	return f.store.createUpdateReserve(ctx, f.key, f.block, 3*f.block, 8*f.block)
}

func (f updateReserveTestFixture) read(t *testing.T) updateReserveState {
	t.Helper()
	state, err := f.store.readUpdateReserve(t.Context(), f.key)
	updateHoldCheck(t, err)
	return state
}

func (f updateReserveTestFixture) wantDiskState(t *testing.T) updateReserveState {
	t.Helper()
	var want updateReserveState
	_, err := os.Lstat(f.dir)
	if errors.Is(err, os.ErrNotExist) {
		want.phase = updateReserveAbsent
		return want
	}
	updateHoldCheck(t, err)
	want.phase = updateReserveStarted
	want.files = make(map[string]uint64)
	_, err = os.Lstat(filepath.Join(f.dir, "reserve.json"))
	complete := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	for i, name := range updateReserveTestNames {
		info, err := os.Lstat(filepath.Join(f.dir, name))
		if errors.Is(err, os.ErrNotExist) {
			complete = false
			continue
		}
		updateHoldCheck(t, err)
		want.files[name] = uint64(info.Size())
		full := 2 * f.block
		if i == len(updateReserveTestNames)-1 {
			full = 3 * f.block
		}
		complete = complete && want.files[name] == full
	}
	if complete {
		want.phase = updateReserveComplete
	}
	return want
}

func (f updateReserveTestFixture) checkDiskState(t *testing.T) updateReserveState {
	t.Helper()
	want, got := f.wantDiskState(t), f.read(t)
	if got.phase != want.phase || !maps.Equal(got.files, want.files) {
		t.Fatalf("reserve readback phase=%v with files %v, wanted phase=%v with files %v", got.phase, got.files, want.phase, want.files)
	}
	return got
}

func (f updateReserveTestFixture) hasReleased(got updateReserveState, removed int, working uint64) bool {
	want := map[string]uint64{"working": working}
	for _, name := range updateReserveTestNames[removed:4] {
		want[name] = 2 * f.block
	}
	return maps.Equal(got.files, want)
}

func updateReserveTestHook(t *testing.T, hook func(string) error) {
	t.Helper()
	previous := beforeUpdateReserveEffect
	beforeUpdateReserveEffect = hook
	t.Cleanup(func() { beforeUpdateReserveEffect = previous })
}

func TestUpdateReserveCuts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	for _, stage := range []string{"creation", "working", "settlement", "disposal"} {
		t.Run(stage, func(t *testing.T) {
			var effects []string
			t.Run("complete", func(t *testing.T) {
				f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
				run := updateReserveTestStage(t, f, stage)
				var recorded bool
				var allocated int
				updateReserveTestHook(t, func(effect string) error {
					if stage == "creation" {
						if effect == "allocate" {
							if _, err := os.Lstat(filepath.Join(f.dir, "reserve.json")); err != nil || !recorded {
								t.Fatal("allocation preceded the durable reserve record")
							}
							if allocated >= len(updateReserveTestNames) {
								t.Fatal("unexpected extra reserve allocation")
							}
							if info, err := os.Stat(filepath.Join(f.dir, updateReserveTestNames[allocated])); err != nil || info.Size() != 0 {
								t.Fatal("allocation did not start with the next exclusive settlement or working file")
							}
							allocated++
						}
						if effect == "directory-sync" {
							_, err := os.Lstat(filepath.Join(f.dir, "reserve.json"))
							recorded = recorded || err == nil
						}
					}
					if stage == "disposal" && effect == "record-unlink" {
						entries, err := os.ReadDir(f.dir)
						if err != nil || len(entries) != 1 || entries[0].Name() != "reserve.json" {
							t.Fatal("disposal removed the record before its allocated files")
						}
					}
					effects = append(effects, effect)
					return nil
				})
				updateHoldCheck(t, run())
				f.checkDiskState(t)
				updateReserveTestEffectOrder(t, stage, effects)
			})
			if len(effects) == 0 {
				t.Fatal("no filesystem effects observed")
			}
			for cut, name := range effects {
				t.Run(fmt.Sprintf("%02d_before_%s", cut+1, name), func(t *testing.T) {
					f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
					run := updateReserveTestStage(t, f, stage)
					touched := 0
					updateReserveTestHook(t, func(effect string) error {
						if touched > cut || effect != effects[touched] {
							t.Fatalf("unexpected effect %s at interruption %d", effect, touched)
						}
						touched++
						if touched == cut+1 {
							return unix.EIO
						}
						return nil
					})
					if err := run(); err == nil || touched != cut+1 {
						t.Fatalf("interrupted operation returned %v after %d effects", err, touched)
					}
					beforeUpdateReserveEffect = nil
					f.fresh(t)
					seen := f.checkDiskState(t)
					updateReserveResumeTestStage(t, f, stage, seen)
				})
			}
		})
	}
}

func updateReserveTestEffectOrder(t *testing.T, stage string, got []string) {
	t.Helper()
	var want []string
	switch stage {
	case "creation":
		want = []string{"mkdir", "parent-sync", "record-create", "record-write", "record-sync", "record-rename", "directory-sync"}
		for range 5 {
			want = append(want, "create", "allocate", "file-sync", "directory-sync")
		}
	case "working":
		want = []string{"truncate", "file-sync"}
	case "settlement":
		want = []string{"directory-sync", "file-sync", "unlink", "directory-sync", "unlink", "directory-sync"}
	default:
		return
	}
	if !slices.Equal(got, want) {
		t.Fatalf("filesystem effect sequence = %v; want %v", got, want)
	}
}

func updateReserveWantAbsent(t *testing.T, f updateReserveTestFixture) {
	t.Helper()
	if got := f.checkDiskState(t); got.phase != updateReserveAbsent {
		t.Fatal("disposed reserve remains observable")
	}
}

func updateReserveTestStage(t *testing.T, f updateReserveTestFixture, stage string) func() error {
	t.Helper()
	ctx := t.Context()
	if stage != "creation" {
		updateHoldCheck(t, f.create(ctx))
	}
	switch stage {
	case "creation":
		return func() error { return f.create(ctx) }
	case "working":
		return func() error { return f.store.shrinkUpdateReserve(ctx, f.key, f.block) }
	case "settlement":
		updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
		return func() error { return f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, 4*f.block, 2) }
	default:
		return func() error { return f.store.disposeUpdateReserve(ctx, f.key) }
	}
}

func updateReserveResumeTestStage(t *testing.T, f updateReserveTestFixture, stage string, seen updateReserveState) {
	t.Helper()
	ctx := t.Context()
	switch stage {
	case "creation", "disposal":
		for range 2 {
			updateHoldCheck(t, f.store.disposeUpdateReserve(ctx, f.key))
			updateReserveWantAbsent(t, f)
		}
	case "working":
		for range 2 {
			updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, f.block))
			if got := f.checkDiskState(t); !f.hasReleased(got, 0, 2*f.block) {
				t.Fatal("replayed working release did not stop at its original target")
			}
		}
	case "settlement":
		removed := uint64(0)
		for _, name := range updateReserveTestNames[:4] {
			if _, present := seen.files[name]; !present {
				removed++
			}
		}
		if removed > 2 {
			t.Fatal("interrupted release returned excess settlement space")
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, (2-removed)*2*f.block, 2-removed))
		if got := f.checkDiskState(t); !f.hasReleased(got, 2, 0) {
			t.Fatal("replayed settlement release did not stop after the first two files")
		}
	}
}

func TestUpdateReserveInvalidEntries(t *testing.T) {
	working := func(f updateReserveTestFixture) string { return filepath.Join(f.dir, "working") }
	for _, row := range []struct {
		name  string
		plant func(*testing.T, updateReserveTestFixture)
	}{
		{"foreign_name", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Rename(working(f), filepath.Join(f.dir, "foreign")))
		}},
		{"symbolic_link", func(t *testing.T, f updateReserveTestFixture) {
			target := filepath.Join(filepath.Dir(f.dir), "allocated")
			updateHoldCheck(t, os.Rename(working(f), target))
			updateHoldCheck(t, os.Symlink(target, working(f)))
		}},
		{"hard_link", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Link(working(f), filepath.Join(filepath.Dir(f.dir), "shared")))
		}},
		{"working_mode", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Chmod(working(f), 0o644))
		}},
		{"record_mode", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Chmod(filepath.Join(f.dir, "reserve.json"), 0o644))
		}},
		{"directory_mode", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Chmod(f.dir, 0o755))
		}},
		{"longer_proved", func(t *testing.T, f updateReserveTestFixture) {
			fd, err := os.OpenFile(working(f), os.O_RDWR, 0)
			updateHoldCheck(t, err)
			updateHoldCheck(t, errors.Join(unix.Fallocate(int(fd.Fd()), 0, 0, int64(4*f.block)), fd.Close()))
		}},
		{"sparse", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Truncate(working(f), 0))
			updateHoldCheck(t, os.Truncate(working(f), int64(3*f.block)))
		}},
		{"unbound_files", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Remove(filepath.Join(f.dir, "reserve.json")))
		}},
		{"unbound_temporary", func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, ".pending-1"), nil, 0o600))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			updateHoldCheck(t, f.create(t.Context()))
			row.plant(t, f)
			if got, err := f.store.readUpdateReserve(t.Context(), f.key); got.phase != updateReserveInvalid || err == nil {
				t.Fatalf("reader accepted an invalid reserve: phase=%v, err=%v", got.phase, err)
			}
			updateReserveTestHook(t, func(effect string) error {
				t.Fatalf("invalid reserve reached %s", effect)
				return unix.EIO
			})
			if err := f.store.disposeUpdateReserve(t.Context(), f.key); err == nil {
				t.Fatal("disposal accepted an invalid reserve")
			}
		})
	}
	t.Run("foreign_generation", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		path := filepath.Join(f.dir, "reserve.json")
		var record updateReserveRecord
		_, err := readUpdateProgressRecord(t.Context(), path, &record)
		updateHoldCheck(t, err)
		record.Generation++
		body, err := json.Marshal(record)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(path, body, 0o600))
		if got, err := f.store.readUpdateReserve(t.Context(), f.key); got.phase != updateReserveInvalid || err == nil {
			t.Fatal("reader accepted a record from another generation")
		}
	})
	t.Run("missing_preparation", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, os.Remove(filepath.Join(filepath.Dir(f.dir), "preparation.json")))
		if err := f.create(t.Context()); err == nil {
			t.Fatal("reserve creation accepted an operation without durable preparation")
		}
		if _, err := os.Lstat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("reserve creation wrote before proving its operation")
		}
	})
}

func TestUpdateReservePartialRecordAndAllocation(t *testing.T) {
	t.Run("partial_record", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		body, err := os.ReadFile(filepath.Join(f.dir, "reserve.json"))
		updateHoldCheck(t, err)
		updateHoldCheck(t, f.store.disposeUpdateReserve(t.Context(), f.key))
		updateHoldCheck(t, os.Mkdir(f.dir, 0o700))
		pending := filepath.Join(f.dir, ".pending-1")
		updateHoldCheck(t, os.WriteFile(pending, body[:len(body)/2], 0o600))
		f.fresh(t)
		if got := f.checkDiskState(t); got.phase != updateReserveStarted || len(got.files) != 0 {
			t.Fatal("a partial store temporary was not observed as a zero-byte cut")
		}
		updateHoldCheck(t, f.store.disposeUpdateReserve(t.Context(), f.key))
		updateReserveWantAbsent(t, f)
	})
	t.Run("foreign_pending", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, os.Mkdir(f.dir, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, ".pending-1"), []byte(`{"Operation":"foreign-`), 0o600))
		if got, err := f.store.readUpdateReserve(t.Context(), f.key); got.phase != updateReserveInvalid || err == nil {
			t.Fatal("a temporary carrying another operation was attributed to this reserve")
		}
	})
	for _, row := range []struct {
		name string
		mode uint32
	}{
		{"allocation_exhausts", 0},
		{"allocation_exhausts_before_eof_changes", unix.FALLOC_FL_KEEP_SIZE},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			updateReserveTestHook(t, func(effect string) error {
				if effect != "allocate" {
					return nil
				}
				fd, err := os.OpenFile(filepath.Join(f.dir, "settlement-1"), os.O_RDWR, 0)
				updateHoldCheck(t, err)
				updateHoldCheck(t, errors.Join(unix.Fallocate(int(fd.Fd()), row.mode, 0, int64(f.block)), fd.Close()))
				return unix.ENOSPC
			})
			if err := f.create(t.Context()); err == nil {
				t.Fatal("partial allocation reported success")
			}
			beforeUpdateReserveEffect = nil
			f.fresh(t)
			got := f.read(t)
			if got.phase != updateReserveStarted || !maps.Equal(got.files, map[string]uint64{"settlement-1": f.block}) {
				t.Fatal("partly allocated blocks were not retained exactly")
			}
			updateHoldCheck(t, f.store.disposeUpdateReserve(t.Context(), f.key))
			updateReserveWantAbsent(t, f)
		})
	}
}

func TestUpdateReserveExclusiveNames(t *testing.T) {
	for _, row := range []struct{ effect, name string }{{"record-rename", "reserve.json"}, {"create", "settlement-1"}} {
		t.Run(row.effect, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			path := filepath.Join(f.dir, row.name)
			updateReserveTestHook(t, func(effect string) error {
				if effect == row.effect {
					updateHoldCheck(t, os.WriteFile(path, []byte("exclusive"), 0o600))
				}
				return nil
			})
			if err := f.create(t.Context()); err == nil {
				t.Fatal("reserve creation accepted an existing name")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "exclusive" {
				t.Fatal("reserve creation changed the preexisting object")
			}
		})
	}
}

func TestUpdateReserveSecondCut(t *testing.T) {
	t.Run("pending_disposal", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateReserveInterrupt(t, "record-sync", 1, func() error { return f.create(t.Context()) })
		f.fresh(t)
		if got := f.checkDiskState(t); got.phase != updateReserveStarted || got.ledger == "" {
			t.Fatal("first cut did not expose the pending reserve record")
		}
		dispose := func() error { return f.store.disposeUpdateReserve(t.Context(), f.key) }
		updateReserveInterrupt(t, "directory-sync", 2, dispose)
		f.fresh(t)
		if got := f.checkDiskState(t); got.phase != updateReserveStarted || got.ledger != "" {
			t.Fatal("second cut did not expose the cleared reserve directory")
		}
		updateHoldCheck(t, dispose())
		updateReserveWantAbsent(t, f)
	})
	t.Run("settlement", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		release := func(inodes uint64) func() error {
			return func() error {
				return f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveForward, 2*f.block*inodes, inodes)
			}
		}
		updateReserveInterrupt(t, "directory-sync", 2, release(2))
		f.fresh(t)
		if got := f.checkDiskState(t); !f.hasReleased(got, 1, 0) {
			t.Fatal("first cut did not expose the first settlement unlink")
		}
		updateReserveInterrupt(t, "directory-sync", 2, release(1))
		f.fresh(t)
		if got := f.checkDiskState(t); !f.hasReleased(got, 2, 0) {
			t.Fatal("second cut did not expose the second settlement unlink")
		}
		updateHoldCheck(t, release(0)())
		if got := f.checkDiskState(t); !f.hasReleased(got, 2, 0) {
			t.Fatal("final replay released more settlement files after meeting the need")
		}
	})
}

func updateReserveInterrupt(t *testing.T, effect string, occurrence int, run func() error) {
	t.Helper()
	previous := beforeUpdateReserveEffect
	defer func() { beforeUpdateReserveEffect = previous }()
	seen := 0
	beforeUpdateReserveEffect = func(stage string) error {
		if stage == effect {
			seen++
			if seen == occurrence {
				return unix.EIO
			}
		}
		return nil
	}
	if err := run(); err == nil || seen != occurrence {
		t.Fatalf("operation was not interrupted at %s occurrence %d: err=%v", effect, occurrence, err)
	}
}

func TestUpdateReserveReleaseRules(t *testing.T) {
	t.Run("working_first", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		updateReserveTestHook(t, func(effect string) error {
			t.Fatalf("settlement entered effect %s with working bytes still present", effect)
			return unix.EIO
		})
		if err := f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveAbort, 1, 1); err == nil {
			t.Fatal("settlement space was released with working bytes still present")
		}
		if got := f.checkDiskState(t); got.phase != updateReserveComplete {
			t.Fatal("refused settlement release changed the reserve")
		}
	})
	t.Run("working_absent", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateReserveInterrupt(t, "create", 5, func() error { return f.create(t.Context()) })
		f.fresh(t)
		if got := f.checkDiskState(t); got.phase != updateReserveStarted || len(got.files) != 4 {
			t.Fatal("allocation cut did not leave only the four settlement files")
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveAbort, f.block, 1))
		if got := f.checkDiskState(t); !maps.Equal(got.files, map[string]uint64{
			"settlement-2": 2 * f.block, "settlement-3": 2 * f.block, "settlement-4": 2 * f.block,
		}) {
			t.Fatal("interrupted allocation with no working file did not release the first settlement file")
		}
	})
	for _, row := range []struct {
		name           string
		reason         updateReserveReason
		blocks, inodes uint64
		removed        int
		refuse         bool
	}{
		{"unknown_reason", updateReserveReason(0), 1, 1, 0, true},
		{"zero_need", updateReserveAbort, 0, 0, 0, false},
		{"bytes_control", updateReserveForward, 3, 1, 2, false},
		{"inodes_control", updateReserveDisposal, 1, 3, 3, false},
		{"all_available", updateReserveAbort, 20, 10, 4, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			updateHoldCheck(t, f.create(t.Context()))
			updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
			err := f.store.releaseUpdateReserve(t.Context(), f.key, row.reason, row.blocks*f.block, row.inodes)
			if (err != nil) != row.refuse {
				t.Fatalf("settlement release returned %v", err)
			}
			if got := f.checkDiskState(t); !f.hasReleased(got, row.removed, 0) {
				t.Fatal("release did not return the requested reserve prefix")
			}
		})
	}
}

func TestUpdateReserveStopsBetweenEffects(t *testing.T) {
	t.Run("lost_holds", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		lock := f.store.cell.path(updateHoldOwnerFile)
		moved := lock + ".fixture"
		unlinks := 0
		updateReserveTestHook(t, func(effect string) error {
			if effect == "unlink" {
				unlinks++
				if unlinks == 2 {
					updateHoldCheck(t, os.Rename(lock, moved))
				}
			}
			return nil
		})
		err := f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveForward, 4*f.block, 2)
		if err == nil || unlinks != 2 {
			t.Fatalf("release did not stop at the lost pair: err=%v, removals=%d", err, unlinks)
		}
		beforeUpdateReserveEffect = nil
		updateHoldCheck(t, os.Rename(moved, lock))
		f.fresh(t)
		if got := f.checkDiskState(t); !f.hasReleased(got, 1, 0) {
			t.Fatal("settlement changed after loss of the pair")
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveForward, 2*f.block, 1))
		if got := f.checkDiskState(t); !f.hasReleased(got, 2, 0) {
			t.Fatal("fresh holder did not recover interrupted settlement")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		updateReserveTestHook(t, func(effect string) error {
			if effect == "file-sync" {
				cancel()
			}
			return nil
		})
		if err := f.store.shrinkUpdateReserve(ctx, f.key, f.block); !errors.Is(err, context.Canceled) {
			t.Fatalf("shrinking over context end returned %v", err)
		}
		beforeUpdateReserveEffect = nil
		f.fresh(t)
		if got := f.checkDiskState(t); !f.hasReleased(got, 0, 2*f.block) {
			t.Fatal("failed shrink did not preserve the observed working length")
		}
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, f.block))
		if got := f.checkDiskState(t); !f.hasReleased(got, 0, 2*f.block) {
			t.Fatal("recovery shortened the working file twice")
		}
	})
}

func TestUpdateReserveUnsupportedVolume(t *testing.T) {
	t.Run("operation_without_extents", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		parent, err := os.Open(filepath.Dir(f.dir))
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, parent.Close()) }()
		fd := int(parent.Fd())
		flags, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
		updateHoldCheck(t, err)
		const extent = 0x80000
		if flags&extent == 0 {
			t.Fatal("reserve fixture operation did not begin with extents enabled")
		}
		updateHoldCheck(t, unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(flags&^extent)))
		updateReserveTestHook(t, func(effect string) error {
			t.Fatalf("unsupported operation entered filesystem effect %s", effect)
			return unix.EIO
		})
		if err := f.create(t.Context()); err == nil || err.Error() != "localcell: update reserve allocation proof unavailable" {
			t.Fatalf("unsupported operation returned %v", err)
		}
		if _, err := os.Lstat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unsupported preflight wrote a reserve directory")
		}
	})
	t.Run("tmpfs", testUpdateReserveTmpfs)
}

func testUpdateReserveTmpfs(t *testing.T) {
	f, err := os.Open("/dev/shm")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no native tmpfs directory is available to exercise the reserve volume refusal")
	}
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, f.Close()) }()
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Fstatfs(int(f.Fd()), &volume))
	if uint64(volume.Type) != unix.TMPFS_MAGIC {
		t.Skip("no native tmpfs directory is available to exercise the reserve volume refusal")
	}
	got, err := updateReserveVolume(f)
	if got != 0 || err == nil || err.Error() != "localcell: update reserve allocation proof unavailable" {
		t.Fatalf("unsupported volume returned %d, %v", got, err)
	}
}

func TestUpdateReserveExhaustion(t *testing.T) {
	t.Run("injected", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		previousSync := syncFile
		t.Cleanup(func() { syncFile = previousSync })
		writes, synced := 0, 0
		settlement := filepath.Join(f.dir, "settlement-1")
		syncFile = func(file *os.File) error {
			writes++
			if _, err := os.Lstat(settlement); !errors.Is(err, os.ErrNotExist) {
				return unix.ENOSPC
			}
			if err := previousSync(file); err != nil {
				return err
			}
			synced++
			return nil
		}
		updateReservePublishAfterRelease(t, f)
		if writes != 2 || synced != 1 {
			t.Fatalf("store record write attempts = %d, synced = %d: want 2, 1", writes, synced)
		}
	})
	t.Run("native", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("native reserve exhaustion requires a nonroot update store owner")
		}
		point := updateReserveTestVolume(t)
		f := newUpdateReserveTestFixture(t, updateReserveTestStoreOnVolume(t, point))
		updateHoldCheck(t, f.create(t.Context()))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		updateReserveTestFill(t, point)
		updateReservePublishAfterRelease(t, f)
	})
}

func updateReservePublishAfterRelease(t *testing.T, f updateReserveTestFixture) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(filepath.Dir(f.dir), "settlement-proof.json")
	data := []byte(`{"settled":true}`)
	if err := f.store.writeUpdateStoreRecord(ctx, path, nil, data); err == nil {
		t.Fatal("test volume admitted a durable store record before release")
	}
	updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
	updateHoldCheck(t, f.store.writeUpdateStoreRecord(ctx, path, nil, data))
	got, err := readUpdateStoreBytes(ctx, path)
	if err != nil || string(got) != string(data) {
		t.Fatal("after reserve release, durable store record did not read back")
	}
	if got := f.checkDiskState(t); !f.hasReleased(got, 1, 0) {
		t.Fatal("durable write required more settlement files than requested")
	}
}
