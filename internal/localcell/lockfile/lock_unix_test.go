//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package lockfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const testLockName = ".handoff.lock"
const seededLock = "stable lock bytes\n"

type lockCounts struct {
	admitted int
	attempts int
	unlocks  int
	closes   int
}

type lockObservation struct {
	counts lockCounts
	opened []*os.File
}

func observeLock(t *testing.T) (unixLockOps, *lockObservation) {
	t.Helper()
	obs := &lockObservation{}
	ops := nativeLockOps()
	ops.afterOpen = func(file *os.File) {
		obs.opened = append(obs.opened, file)
		t.Cleanup(func() {
			if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
				_ = file.Close()
			}
		})
	}
	ops.flock = func(file *os.File, flags int) error {
		switch flags {
		case syscall.LOCK_EX | syscall.LOCK_NB:
			obs.counts.attempts++
		case syscall.LOCK_UN:
			obs.counts.unlocks++
		default:
			t.Fatalf("unexpected flock flags %v", flags)
		}
		return nativeFlock(file, flags)
	}
	ops.close = func(file *os.File) error {
		obs.counts.closes++
		return file.Close()
	}
	return ops, obs
}

func (o *lockObservation) result(t *testing.T, guard *Guard, got, want error) {
	t.Helper()
	if guard != nil {
		o.counts.admitted++
		t.Cleanup(func() { _ = guard.Close() })
	}
	if got != want || (guard != nil) != (want == nil) {
		t.Fatalf("guard present %t, error %v, want error %v", guard != nil, got, want)
	}
}

func (o *lockObservation) check(t *testing.T, want lockCounts) {
	t.Helper()
	if o.counts != want || len(o.opened) != want.closes {
		t.Fatalf("counts %+v, opened %d, want %+v", o.counts, len(o.opened), want)
	}
	for _, file := range o.opened {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("opened handle was left live: %v", err)
		}
	}
}

func (o *lockObservation) checkSuccessful(t *testing.T) {
	t.Helper()
	o.check(t, lockCounts{admitted: 1, attempts: 1, unlocks: 1, closes: 1})
}

func lockTestDir(t *testing.T) string {
	t.Helper()
	// A platform's temporary prefix can itself be an alias, such as /var on macOS.
	parent, err := filepath.EvalSymlinks(t.TempDir())
	mustLockTest(t, err)
	dir := filepath.Join(parent, "lock-dir")
	mustLockTest(t, os.Mkdir(dir, 0o700))
	mustLockTest(t, os.Chmod(dir, 0o700))
	info := lockInfo(t, dir)
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("lock directory mode = %v, want a directory with permissions 0700", info.Mode())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		t.Fatal("lock directory is not owned by the effective user")
	}
	return dir
}

func mustLockTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func lockInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	mustLockTest(t, err)
	return info
}

func seedLock(t *testing.T, path, contents string) os.FileInfo {
	t.Helper()
	mustLockTest(t, os.WriteFile(path, []byte(contents), 0o600))
	return lockInfo(t, path)
}

func checkStableLock(t *testing.T, path string, before os.FileInfo, contents string) {
	t.Helper()
	after := lockInfo(t, path)
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatal("lock identity or mode changed")
	}
	raw, err := os.ReadFile(path)
	mustLockTest(t, err)
	if string(raw) != contents {
		t.Fatal("lock contents changed")
	}
}

func checkLockAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absence, got %v", err)
	}
}

func checkEmptyLockDirectory(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	mustLockTest(t, err)
	if len(entries) != 0 {
		t.Fatalf("unexpected directory entries: %d", len(entries))
	}
}

func holdFixtureLock(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	mustLockTest(t, err)
	t.Cleanup(func() { _ = file.Close() })
	mustLockTest(t, nativeFlock(file, syscall.LOCK_EX|syscall.LOCK_NB))
	return file
}

func checkFixtureUnlocked(t *testing.T, path string) {
	t.Helper()
	file := holdFixtureLock(t, path)
	mustLockTest(t, file.Close())
}

func TestGuardRevalidateAt(t *testing.T) {
	ctx := context.Background()
	dir := lockTestDir(t)
	guard, err := AcquireFirstUse(ctx, dir, testLockName)
	mustLockTest(t, err)
	t.Cleanup(func() { _ = guard.Close() })

	for _, row := range []struct {
		label string
		dir   string
		name  string
		want  error
	}{
		{label: "exact-location", dir: dir, name: testLockName},
		{label: "different-directory-spelling", dir: dir + "/.", name: testLockName, want: ErrUnsafe},
		{label: "different-name", dir: dir, name: ".other.lock", want: ErrUnsafe},
	} {
		t.Run(row.label, func(t *testing.T) {
			if got := guard.RevalidateAt(ctx, row.dir, row.name); got != row.want {
				t.Fatalf("revalidation at requested location = %v, want %v", got, row.want)
			}
		})
	}
}

func TestStableLockFirstUseMode(t *testing.T) {
	ctx := context.Background()
	t.Run("owner_mask", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("first-use lock path must start absent")
		}

		guard, err := func() (*Guard, error) {
			saved := syscall.Umask(0o277)
			defer syscall.Umask(saved)
			return AcquireFirstUse(ctx, dir, testLockName)
		}()
		if err != nil || guard == nil || guard.state == nil {
			t.Fatal("first use under the owner mask failed")
		}
		defer func() { _ = guard.Close() }()

		created, err := os.Lstat(path)
		if err != nil {
			t.Fatal("could not inspect the created lock")
		}
		if created.Mode() != 0o600 {
			t.Fatal("created lock mode differs from regular 0600")
		}
		held, ok := guard.state.lock.(*unixLock)
		if !ok || held.file == nil {
			t.Fatal("first-use guard lacks the Unix lock descriptor")
		}
		opened, err := held.file.Stat()
		if err != nil {
			t.Fatal("could not inspect the first-use descriptor")
		}
		if !os.SameFile(created, opened) {
			t.Fatal("first-use descriptor and path identities differ")
		}
		if guard.Revalidate(ctx) != nil {
			t.Fatal("first-use guard revalidation failed")
		}
		if guard.Close() != nil {
			t.Fatal("first-use guard close failed")
		}

		reopened, err := AcquireExisting(ctx, dir, testLockName)
		if err != nil || reopened == nil {
			t.Fatal("ordinary acquisition of the created lock failed")
		}
		if reopened.Close() != nil {
			t.Fatal("reopened guard close failed")
		}
		after, err := os.Lstat(path)
		if err != nil {
			t.Fatal("could not inspect the reopened lock after close")
		}
		if !os.SameFile(created, after) {
			t.Fatal("ordinary acquisition changed the created lock identity")
		}
		if after.Mode() != 0o600 {
			t.Fatal("ordinary acquisition changed the created lock mode")
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("could not read the reopened lock after close")
		}
		if len(contents) != 0 {
			t.Fatal("the reopened lock contains data")
		}
	})

	t.Run("existing_mode", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		const contents = "existing lock"
		if os.WriteFile(path, []byte(contents), 0o600) != nil {
			t.Fatal("could not write the existing lock fixture")
		}
		if os.Chmod(path, 0o640) != nil {
			t.Fatal("could not set the existing lock fixture mode")
		}
		original, err := os.Lstat(path)
		if err != nil || original.Mode() != 0o640 {
			t.Fatal("existing lock fixture must be regular 0640")
		}

		for _, check := range []struct {
			name    string
			acquire func(context.Context, string, string) (*Guard, error)
		}{
			{name: "first-use collision", acquire: AcquireFirstUse},
			{name: "ordinary acquisition", acquire: AcquireExisting},
		} {
			guard, err := check.acquire(ctx, dir, testLockName)
			if guard != nil {
				_ = guard.Close()
				t.Fatal(check.name + " returned a guard for the existing lock")
			}
			if err != ErrUnsafe {
				t.Fatal(check.name + " failed to report the existing lock as unsafe")
			}
			after, err := os.Lstat(path)
			if err != nil {
				t.Fatal("could not inspect the existing lock after " + check.name)
			}
			if !os.SameFile(original, after) {
				t.Fatal(check.name + " changed the existing lock identity")
			}
			if after.Mode() != original.Mode() {
				t.Fatal(check.name + " changed the existing lock mode")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("could not read the existing lock after " + check.name)
			}
			if string(data) != contents {
				t.Fatal(check.name + " changed the existing lock contents")
			}
		}
	})
}

func TestStableLockAdmission(t *testing.T) {
	ctx := context.Background()
	t.Run("missing-existing-only", func(t *testing.T) {
		dir := lockTestDir(t)
		ops, obs := observeLock(t)
		openCalls := 0
		ops.beforeOpen = func() { openCalls++ }
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrAbsent)
		if openCalls != 1 {
			t.Fatalf("open-stage calls = %d, want 1", openCalls)
		}
		obs.check(t, lockCounts{})
		checkEmptyLockDirectory(t, dir)
	})

	for _, name := range []string{testLockName, ".trust-state.lock", ".channel-receipt.lock", ".owner.lock", "operation.lock"} {
		t.Run("seeded-reuse/"+name, func(t *testing.T) {
			dir := lockTestDir(t)
			path := filepath.Join(dir, name)
			before := seedLock(t, path, seededLock)
			ops, obs := observeLock(t)
			guard, err := ops.acquireExisting(ctx, dir, name)
			obs.result(t, guard, err, nil)
			mustLockTest(t, guard.Revalidate(ctx))

			otherOps, other := observeLock(t)
			busy, err := otherOps.acquireExisting(ctx, dir, name)
			other.result(t, busy, err, ErrBusy)
			other.check(t, lockCounts{attempts: 1, closes: 1})
			checkStableLock(t, path, before, seededLock)

			mustLockTest(t, guard.Close())
			mustLockTest(t, guard.Close())
			obs.checkSuccessful(t)
			checkStableLock(t, path, before, seededLock)
			reused, err := AcquireExisting(ctx, dir, name)
			mustLockTest(t, err)
			mustLockTest(t, reused.Close())
		})
	}

	t.Run("first-use", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		checkEmptyLockDirectory(t, dir)
		ops, obs := observeLock(t)
		guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
		obs.result(t, guard, err, nil)
		created := lockInfo(t, path)
		if !privateFile(created) {
			t.Fatal("first use did not create a private one-link regular file")
		}
		mustLockTest(t, guard.Close())
		obs.checkSuccessful(t)
		second, err := AcquireFirstUse(ctx, dir, testLockName)
		mustLockTest(t, err)
		mustLockTest(t, second.Close())
		checkStableLock(t, path, created, "")
	})

	t.Run("collision", func(t *testing.T) {
		for _, row := range []struct {
			name string
			want error
			lock bool
			mode os.FileMode
		}{
			{name: "unlocked-winner", mode: 0o600},
			{name: "busy-winner", mode: 0o600, lock: true, want: ErrBusy},
			{name: "unsafe-winner", mode: 0o640, want: ErrUnsafe},
		} {
			t.Run(row.name, func(t *testing.T) {
				dir := lockTestDir(t)
				path := filepath.Join(dir, testLockName)
				ops, obs := observeLock(t)
				collisions := 0
				ops.afterCollision = func() { collisions++ }
				var winner os.FileInfo
				ops.afterParentOpen = func() {
					checkLockAbsent(t, path)
					seedLock(t, path, seededLock)
					mustLockTest(t, os.Chmod(path, row.mode))
					winner = lockInfo(t, path)
					if row.lock {
						holdFixtureLock(t, path)
					}
				}
				guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
				obs.result(t, guard, err, row.want)
				switch row.want {
				case nil:
					mustLockTest(t, guard.Close())
					obs.checkSuccessful(t)
				case ErrBusy:
					obs.check(t, lockCounts{attempts: 1, closes: 1})
				case ErrUnsafe:
					obs.check(t, lockCounts{closes: 1})
				}
				if winner == nil || collisions != 1 {
					t.Fatalf("wanted one exclusive-create collision, got %d", collisions)
				}
				checkStableLock(t, path, winner, seededLock)
			})
		}

		t.Run("winner-removed-from-name", func(t *testing.T) {
			dir := lockTestDir(t)
			path, moved := filepath.Join(dir, testLockName), filepath.Join(dir, "moved")
			ops, obs := observeLock(t)
			before := seedLock(t, path, seededLock)
			collisions := 0
			ops.afterCollision = func() {
				collisions++
				mustLockTest(t, os.Rename(path, moved))
			}
			guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
			obs.result(t, guard, err, ErrAbsent)
			obs.check(t, lockCounts{})
			if collisions != 1 {
				t.Fatalf("wanted one exclusive-create collision, got %d", collisions)
			}
			checkLockAbsent(t, path)
			checkStableLock(t, moved, before, seededLock)
			checkFixtureUnlocked(t, moved)
		})
	})

	t.Run("cancellation", func(t *testing.T) {
		for _, stage := range []string{"before-open", "after-open", "after-lock"} {
			t.Run(stage, func(t *testing.T) {
				dir := lockTestDir(t)
				path := filepath.Join(dir, testLockName)
				ctx, cancel := context.WithCancel(ctx)
				t.Cleanup(cancel)
				ops, obs := observeLock(t)
				if stage == "before-open" {
					cancel()
					guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
					obs.result(t, guard, err, context.Canceled)
					obs.check(t, lockCounts{})
					checkEmptyLockDirectory(t, dir)
					return
				}

				before := seedLock(t, path, seededLock)
				want := lockCounts{closes: 1}
				if stage == "after-open" {
					observedOpen := ops.afterOpen
					ops.afterOpen = func(file *os.File) {
						observedOpen(file)
						cancel()
					}
				} else {
					observedFlock := ops.flock
					ops.flock = func(file *os.File, flags int) error {
						err := observedFlock(file, flags)
						if flags != syscall.LOCK_UN {
							cancel()
						}
						return err
					}
					want.attempts, want.unlocks = 1, 1
				}
				guard, err := ops.acquireExisting(ctx, dir, testLockName)
				obs.result(t, guard, err, context.Canceled)
				obs.check(t, want)
				checkStableLock(t, path, before, seededLock)
				checkFixtureUnlocked(t, path)
			})
		}
	})
}

func TestStableLockUnixBoundaries(t *testing.T) {
	ctx := context.Background()
	t.Run("invalid-directories", func(t *testing.T) {
		dir := lockTestDir(t)
		private := filepath.Join(dir, "private")
		public := filepath.Join(dir, "public")
		readonly := filepath.Join(dir, "readonly")
		nonDirectory := filepath.Join(dir, "regular")
		mustLockTest(t, os.Mkdir(private, 0o700))
		mustLockTest(t, os.Mkdir(public, 0o750))
		mustLockTest(t, os.Chmod(public, 0o750))
		if mode := lockInfo(t, public).Mode(); !mode.IsDir() || mode.Perm() != 0o750 {
			t.Fatalf("nonprivate directory mode = %v, want a directory with permissions 0750", mode)
		}
		mustLockTest(t, os.Mkdir(readonly, 0o500))
		seedLock(t, nonDirectory, seededLock)
		missing := filepath.Join(dir, "missing")
		for _, row := range []struct{ label, dir string }{
			{"empty", ""}, {"relative", "relative"}, {"trailing-slash", private + "/"},
			{"redundant-slash", dir + "//private"}, {"dot", private + "/."},
			{"dot-dot", private + "/../private"}, {"nul", private + "\x00"},
			{"nonexistent", missing}, {"public", public}, {"readonly", readonly}, {"regular", nonDirectory},
		} {
			t.Run(row.label, func(t *testing.T) {
				ops, obs := observeLock(t)
				ops.beforeOpen = func() { t.Fatal("refused directory reached the open stage") }
				guard, err := ops.acquireFirstUse(ctx, row.dir, testLockName)
				obs.result(t, guard, err, ErrUnsafe)
				obs.check(t, lockCounts{})
			})
		}
		checkEmptyLockDirectory(t, private)
		checkEmptyLockDirectory(t, public)
		checkEmptyLockDirectory(t, readonly)
		checkLockAbsent(t, missing)
	})

	t.Run("invalid-leaves", func(t *testing.T) {
		dir := lockTestDir(t)
		private := filepath.Join(dir, "private")
		mustLockTest(t, os.Mkdir(private, 0o700))
		for _, row := range []struct{ label, name string }{
			{"empty", ""}, {"dot", "."}, {"dot-dot", ".."}, {"absolute", "/" + testLockName},
			{"escape", "../" + testLockName}, {"slash", "nested/" + testLockName},
			{"backslash", "nested\\" + testLockName}, {"colon", "volume:" + testLockName},
			{"nul", testLockName + "\x00"},
		} {
			t.Run(row.label, func(t *testing.T) {
				ops, obs := observeLock(t)
				ops.beforeOpen = func() { t.Fatal("refused name reached the open stage") }
				guard, err := ops.acquireFirstUse(ctx, private, row.name)
				obs.result(t, guard, err, ErrUnsafe)
				obs.check(t, lockCounts{})
			})
		}
		checkEmptyLockDirectory(t, private)
		checkLockAbsent(t, filepath.Join(dir, testLockName))
	})

	t.Run("directory-links", func(t *testing.T) {
		dir := lockTestDir(t)
		realDir := filepath.Join(dir, "real")
		child := filepath.Join(realDir, "child")
		link := filepath.Join(dir, "alias")
		mustLockTest(t, os.Mkdir(realDir, 0o700))
		mustLockTest(t, os.Mkdir(child, 0o700))
		mustLockTest(t, os.Symlink(realDir, link))
		for _, candidate := range []string{link, filepath.Join(link, "child")} {
			ops, obs := observeLock(t)
			ops.beforeOpen = func() { t.Fatal("linked directory reached the open stage") }
			guard, err := ops.acquireFirstUse(ctx, candidate, testLockName)
			obs.result(t, guard, err, ErrUnsafe)
			obs.check(t, lockCounts{})
		}
		checkEmptyLockDirectory(t, child)
		checkLockAbsent(t, filepath.Join(realDir, testLockName))
	})

	for _, row := range []struct {
		name string
		seed bool
	}{
		{"seeded", true},
		{"dangling", false},
	} {
		t.Run("leaf-link/"+row.name, func(t *testing.T) {
			dir := lockTestDir(t)
			path := filepath.Join(dir, testLockName)
			target := filepath.Join(dir, "target")
			var before os.FileInfo
			if row.seed {
				before = seedLock(t, target, seededLock)
			}
			mustLockTest(t, os.Symlink(target, path))
			link := lockInfo(t, path)
			ops, obs := observeLock(t)
			openCalls := 0
			ops.beforeOpen = func() { openCalls++ }
			for i, acquire := range []func(context.Context, string, string) (*Guard, error){ops.acquireExisting, ops.acquireFirstUse} {
				openCalls = 0
				guard, err := acquire(ctx, dir, testLockName)
				obs.result(t, guard, err, ErrUnsafe)
				if openCalls != 1 {
					t.Fatalf("acquisition %d open-stage calls = %d, want 1", i+1, openCalls)
				}
				obs.check(t, lockCounts{})
			}
			gotTarget, err := os.Readlink(path)
			mustLockTest(t, err)
			if gotTarget != target || !os.SameFile(link, lockInfo(t, path)) {
				t.Fatal("fixed-name link changed")
			}
			if row.seed {
				checkStableLock(t, target, before, seededLock)
				checkFixtureUnlocked(t, target)
			} else {
				checkLockAbsent(t, target)
			}
		})
	}

	t.Run("fifo", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		mustLockTest(t, syscall.Mkfifo(path, 0o600))
		before := lockInfo(t, path)
		if openFlags&syscall.O_NONBLOCK == 0 {
			t.Fatal("existing open can block on an unexpected file type")
		}
		// Some kernels refuse an O_RDWR FIFO open outright. Independently
		// probe the native open to establish whether a handle must be closed.
		var want lockCounts
		file, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err == nil {
			want.closes = 1
			mustLockTest(t, file.Close())
		}
		ops, obs := observeLock(t)
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, want)
		after := lockInfo(t, path)
		if !os.SameFile(before, after) || before.Mode() != after.Mode() || after.Mode()&os.ModeNamedPipe == 0 {
			t.Fatal("FIFO changed")
		}
	})

	t.Run("second-hard-link", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		alias := filepath.Join(dir, "alias")
		before := seedLock(t, path, seededLock)
		mustLockTest(t, os.Link(path, alias))
		ops, obs := observeLock(t)
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{closes: 1})
		checkStableLock(t, path, before, seededLock)
		checkStableLock(t, alias, before, seededLock)
		checkFixtureUnlocked(t, alias)
	})

	t.Run("wrong-file-permissions", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		seedLock(t, path, seededLock)
		mustLockTest(t, os.Chmod(path, 0o644))
		before := lockInfo(t, path)
		ops, obs := observeLock(t)
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{closes: 1})
		checkStableLock(t, path, before, seededLock)
		checkFixtureUnlocked(t, path)
	})

	t.Run("owner-policy", func(t *testing.T) {
		dir := lockTestDir(t)
		file := seedLock(t, filepath.Join(dir, testLockName), seededLock)
		directory := lockInfo(t, dir)
		if !privateFile(file) || !privateDirectory(directory) {
			t.Fatal("private owned controls were refused")
		}
		if privateFile(otherOwner(file)) || privateDirectory(otherOwner(directory)) {
			t.Fatal("owner policy accepted another effective user")
		}
	})

	t.Run("name-change-after-open", func(t *testing.T) {
		for _, row := range []string{"new-regular", "link-to-opened-file"} {
			t.Run(row, func(t *testing.T) {
				dir := lockTestDir(t)
				path := filepath.Join(dir, testLockName)
				oldPath := filepath.Join(dir, "old")
				before := seedLock(t, path, seededLock)
				ops, obs := observeLock(t)
				observedOpen := ops.afterOpen
				var replacement os.FileInfo
				ops.afterOpen = func(file *os.File) {
					observedOpen(file)
					mustLockTest(t, os.Rename(path, oldPath))
					if row == "new-regular" {
						seedLock(t, path, "replacement")
					} else {
						mustLockTest(t, os.Symlink(oldPath, path))
					}
					replacement = lockInfo(t, path)
				}
				guard, err := ops.acquireExisting(ctx, dir, testLockName)
				obs.result(t, guard, err, ErrUnsafe)
				obs.check(t, lockCounts{closes: 1})
				checkStableLock(t, oldPath, before, seededLock)
				checkFixtureUnlocked(t, oldPath)
				if row == "new-regular" {
					checkStableLock(t, path, replacement, "replacement")
					checkFixtureUnlocked(t, path)
				} else if got, err := os.Readlink(path); err != nil || got != oldPath || !os.SameFile(replacement, lockInfo(t, path)) {
					t.Fatal("replacement link changed")
				}
			})
		}
	})

	t.Run("name-gone-after-existing-open", func(t *testing.T) {
		dir := lockTestDir(t)
		path, moved := filepath.Join(dir, testLockName), filepath.Join(dir, "moved")
		before := seedLock(t, path, seededLock)
		ops, obs := observeLock(t)
		observedOpen := ops.afterOpen
		ops.afterOpen = func(file *os.File) {
			observedOpen(file)
			mustLockTest(t, os.Rename(path, moved))
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{closes: 1})
		checkLockAbsent(t, path)
		checkStableLock(t, moved, before, seededLock)
		checkFixtureUnlocked(t, moved)
	})

	t.Run("missing-parent-before-existing-open", func(t *testing.T) {
		base := lockTestDir(t)
		dir, moved := filepath.Join(base, "current"), filepath.Join(base, "moved")
		mustLockTest(t, os.Mkdir(dir, 0o700))
		before := lockInfo(t, dir)
		ops, obs := observeLock(t)
		openCalls := 0
		ops.beforeOpen = func() {
			openCalls++
			mustLockTest(t, os.Rename(dir, moved))
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{})
		if openCalls != 1 {
			t.Fatalf("open stage called %d times, want 1", openCalls)
		}
		checkLockAbsent(t, dir)
		if !os.SameFile(before, lockInfo(t, moved)) {
			t.Fatal("moved directory changed identity")
		}
		checkEmptyLockDirectory(t, moved)
	})

	t.Run("empty-parent-replacement-before-existing-open", func(t *testing.T) {
		base := lockTestDir(t)
		dir, moved := filepath.Join(base, "current"), filepath.Join(base, "moved")
		mustLockTest(t, os.Mkdir(dir, 0o700))
		before := lockInfo(t, dir)
		ops, obs := observeLock(t)
		openCalls := 0
		var replacement os.FileInfo
		ops.beforeOpen = func() {
			openCalls++
			mustLockTest(t, os.Rename(dir, moved))
			mustLockTest(t, os.Mkdir(dir, 0o700))
			replacement = lockInfo(t, dir)
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{})
		if openCalls != 1 {
			t.Fatalf("open stage called %d times, want 1", openCalls)
		}
		if !os.SameFile(before, lockInfo(t, moved)) || !os.SameFile(replacement, lockInfo(t, dir)) {
			t.Fatal("moved or replacement directory changed identity")
		}
		checkEmptyLockDirectory(t, moved)
		checkEmptyLockDirectory(t, dir)
	})

	t.Run("empty-parent-replacement-after-collision", func(t *testing.T) {
		base := lockTestDir(t)
		dir, moved := filepath.Join(base, "current"), filepath.Join(base, "moved")
		mustLockTest(t, os.Mkdir(dir, 0o700))
		parent := lockInfo(t, dir)
		winner := seedLock(t, filepath.Join(dir, testLockName), seededLock)
		ops, obs := observeLock(t)
		collisions := 0
		var replacement os.FileInfo
		ops.afterCollision = func() {
			collisions++
			if collisions != 1 {
				t.Fatalf("collision stage called %d times, want 1", collisions)
			}
			mustLockTest(t, os.Rename(dir, moved))
			mustLockTest(t, os.Mkdir(dir, 0o700))
			replacement = lockInfo(t, dir)
		}
		guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{})
		if collisions != 1 {
			t.Fatalf("collision stage called %d times, want 1", collisions)
		}
		if !os.SameFile(parent, lockInfo(t, moved)) || !os.SameFile(replacement, lockInfo(t, dir)) {
			t.Fatal("moved or replacement directory changed identity")
		}
		entries, err := os.ReadDir(moved)
		mustLockTest(t, err)
		if len(entries) != 1 || entries[0].Name() != testLockName {
			t.Fatal("moved directory should contain only the winner")
		}
		movedWinner := filepath.Join(moved, testLockName)
		checkStableLock(t, movedWinner, winner, seededLock)
		checkFixtureUnlocked(t, movedWinner)
		checkEmptyLockDirectory(t, dir)
	})

	t.Run("parent-swapped-before-existing-open", func(t *testing.T) {
		base := lockTestDir(t)
		dir, oldDir := filepath.Join(base, "current"), filepath.Join(base, "old")
		path := filepath.Join(dir, testLockName)
		mustLockTest(t, os.Mkdir(dir, 0o700))
		before := seedLock(t, path, seededLock)
		ops, obs := observeLock(t)
		var replacement os.FileInfo
		ops.beforeOpen = func() {
			mustLockTest(t, os.Rename(dir, oldDir))
			mustLockTest(t, os.Mkdir(dir, 0o700))
			replacement = seedLock(t, path, "replacement")
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{closes: 1})
		checkStableLock(t, path, replacement, "replacement")
		oldPath := filepath.Join(oldDir, testLockName)
		checkStableLock(t, oldPath, before, seededLock)
		checkFixtureUnlocked(t, path)
		checkFixtureUnlocked(t, oldPath)
	})

	t.Run("parent-swapped-before-create-and-restored", func(t *testing.T) {
		base := lockTestDir(t)
		dir, oldDir, replacement := filepath.Join(base, "current"), filepath.Join(base, "old"), filepath.Join(base, "replacement")
		mustLockTest(t, os.Mkdir(dir, 0o700))
		mustLockTest(t, os.Mkdir(replacement, 0o700))
		before, other := lockInfo(t, dir), lockInfo(t, replacement)
		ops, obs := observeLock(t)
		ops.beforeOpen = func() {
			mustLockTest(t, os.Rename(dir, oldDir))
			mustLockTest(t, os.Rename(replacement, dir))
		}
		ops.afterParentOpen = func() {
			mustLockTest(t, os.Rename(dir, replacement))
			mustLockTest(t, os.Rename(oldDir, dir))
		}
		guard, err := ops.acquireFirstUse(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{})
		if !os.SameFile(before, lockInfo(t, dir)) || !os.SameFile(other, lockInfo(t, replacement)) {
			t.Fatal("fixture did not restore both directory identities")
		}
		checkEmptyLockDirectory(t, dir)
		checkEmptyLockDirectory(t, replacement)
	})

	t.Run("ancestor-swapped-with-same-parent", func(t *testing.T) {
		base := lockTestDir(t)
		ancestor, oldAncestor := filepath.Join(base, "current"), filepath.Join(base, "old")
		dir := filepath.Join(ancestor, "private")
		mustLockTest(t, os.Mkdir(ancestor, 0o700))
		mustLockTest(t, os.Mkdir(dir, 0o700))
		path := filepath.Join(dir, testLockName)
		before, parent := seedLock(t, path, seededLock), lockInfo(t, dir)
		ops, obs := observeLock(t)
		ops.beforeOpen = func() {
			mustLockTest(t, os.Rename(ancestor, oldAncestor))
			mustLockTest(t, os.Mkdir(ancestor, 0o700))
			mustLockTest(t, os.Rename(filepath.Join(oldAncestor, "private"), dir))
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{closes: 1})
		if !os.SameFile(parent, lockInfo(t, dir)) {
			t.Fatal("fixture changed the immediate parent identity")
		}
		checkStableLock(t, path, before, seededLock)
		checkFixtureUnlocked(t, path)
	})

	t.Run("change-after-lock", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		displaced := filepath.Join(dir, "displaced")
		before := seedLock(t, path, seededLock)
		ops, obs := observeLock(t)
		observedFlock := ops.flock
		var replacement os.FileInfo
		ops.flock = func(file *os.File, flags int) error {
			err := observedFlock(file, flags)
			if err == nil && flags != syscall.LOCK_UN {
				mustLockTest(t, os.Rename(path, displaced))
				replacement = seedLock(t, path, "replacement")
			}
			return err
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, ErrUnsafe)
		obs.check(t, lockCounts{attempts: 1, unlocks: 1, closes: 1})
		checkStableLock(t, displaced, before, seededLock)
		checkStableLock(t, path, replacement, "replacement")
		checkFixtureUnlocked(t, displaced)
		checkFixtureUnlocked(t, path)
	})

	t.Run("explicit-revalidation-and-release-error", func(t *testing.T) {
		dir := lockTestDir(t)
		path := filepath.Join(dir, testLockName)
		before := seedLock(t, path, seededLock)
		ops, obs := observeLock(t)
		observedFlock := ops.flock
		ops.flock = func(file *os.File, flags int) error {
			if flags == syscall.LOCK_UN {
				obs.counts.unlocks++
				return &os.PathError{Op: "unlock", Path: path, Err: syscall.EIO}
			}
			return observedFlock(file, flags)
		}
		guard, err := ops.acquireExisting(ctx, dir, testLockName)
		obs.result(t, guard, err, nil)
		mustLockTest(t, os.Chmod(dir, 0o750))
		if got := guard.Revalidate(ctx); got != ErrUnsafe {
			t.Fatalf("revalidation after parent mode change = %v, want refusal", got)
		}
		mustLockTest(t, os.Chmod(dir, 0o700))
		mustLockTest(t, guard.Revalidate(ctx))
		if got := guard.Close(); got != ErrUnsafe {
			t.Fatalf("unlock failure = %v, want refusal", got)
		}
		mustLockTest(t, guard.Close())
		obs.checkSuccessful(t)
		checkStableLock(t, path, before, seededLock)
		checkFixtureUnlocked(t, path)
	})
}

type statOverride struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i statOverride) Sys() any {
	return &i.stat
}

func otherOwner(info os.FileInfo) os.FileInfo {
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid ^= 1
	return statOverride{FileInfo: info, stat: stat}
}
