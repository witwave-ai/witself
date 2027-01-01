package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func requireUpdateBudgetTestVolume(t *testing.T, scope *updateCommandScope) updateCapacityVolume {
	t.Helper()
	volume, err := observeUpdateCapacityVolume(scope.store.hold.directories[0])
	updateHoldCheck(t, err)
	if volume.kind != unix.EXT4_SUPER_MAGIC {
		t.Skip("the held budget fixture requires ext4")
	}
	return volume
}

func TestUpdateBudgetHeldMeasurement(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		volume := requireUpdateBudgetTestVolume(t, scope)
		updateHoldCheck(t, os.Symlink("not-present", c.path("service", "entry-link")))
		before := updateHoldTree(t, c)
		got, err := scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, nil)
		if err != nil || got.volume.kind != volume.kind || got.volume.blockSize != volume.blockSize ||
			got.copy != (updateCapacityUsage{}) || got.walSegmentBytes != 0 {
			t.Fatalf("pre-cold held volume gate = %+v, %v", got, err)
		}
		updateHoldUnchanged(t, c, before)

		admission, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		updateHoldCheck(t, err)
		got, err = scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, &admission)
		if err != nil || got.volume.kind != volume.kind || got.volume.blockSize != volume.blockSize ||
			got.copy.copyBytes == 0 || got.copy.inodes == 0 || got.walSegmentBytes != 16<<20 {
			t.Fatalf("joined held measurement = %+v, %v", got, err)
		}
		updateHoldUnchanged(t, c, before)

		for _, row := range []struct {
			name   string
			change func(*updateColdAdmission)
		}{
			{"source", func(a *updateColdAdmission) {
				source := *a.source
				a.source = &source
			}},
			{"witness", func(a *updateColdAdmission) {
				a.witness.barrier.SourceDigest = updateCopyEstimateWitness(a.witness.barrier.SourceDigest)
			}},
			{"segment", func(a *updateColdAdmission) { a.walSegmentBytes *= 2 }},
		} {
			t.Run(row.name, func(t *testing.T) {
				changed := admission
				row.change(&changed)
				got, err := scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, &changed)
				if got != (updateBudgetMeasurement{}) || err != errUpdateColdChanged {
					t.Fatalf("changed admission was usable: %+v, %v", got, err)
				}
			})
		}
		got, err = scope.measureUpdateBudget(t.Context(), "lc_differentinstall", &admission)
		if got != (updateBudgetMeasurement{}) || err != errUpdateStoreScope {
			t.Fatalf("wrong installation was usable: %+v, %v", got, err)
		}
		checkpointWrite(t, c, "pg/changed", "a new source member")
		got, err = scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, &admission)
		if got != (updateBudgetMeasurement{}) || !errors.Is(err, errUpdateColdChanged) {
			t.Fatalf("changed PostgreSQL tree was usable: %+v, %v", got, err)
		}
	})
}

func updateCopyEstimateWitness(digest string) string {
	if digest[0] == 'a' {
		return "b" + digest[1:]
	}
	return "a" + digest[1:]
}

func TestUpdateBudgetHeldRootChanged(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		hold := scope.store.hold
		root := hold.directories[0]
		hold.directories[0] = hold.directories[1]
		got, err := scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, nil)
		hold.directories[0] = root
		if got != (updateBudgetMeasurement{}) || err != errUpdateStoreScope {
			t.Fatalf("substitute held descriptor was usable: %+v, %v", got, err)
		}
		original := c.cfg.Root
		moved := original + "-moved"
		updateHoldCheck(t, os.Rename(original, moved))
		defer func() { updateHoldCheck(t, os.Rename(moved, original)) }()
		got, err = scope.measureUpdateBudget(t.Context(), coldAdmissionInstallation, nil)
		if got != (updateBudgetMeasurement{}) || err != errUpdateStoreScope {
			t.Fatalf("moved held root was usable: %+v, %v", got, err)
		}
	})
}

func TestUpdateBudgetFinalCheck(t *testing.T) {
	for _, loseHold := range []bool{false, true} {
		name := "work_ended"
		if loseHold {
			name = "hold_lost"
		}
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(_ *Cell, scope *updateCommandScope) {
				requireUpdateBudgetTestVolume(t, scope)
				work, operation, held, endWork, _ := updateCancellationContexts(t)
				scope.ctx = work
				checks := 0
				want := error(context.Canceled)
				if loseHold {
					want = errUpdateStoreScope
				}
				original := scope.store.installation
				scope.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					if ctx != held {
						t.Fatal("installation hold received a context other than OPERATION")
					}
					checks++
					if checks == 2 && loseHold {
						return errUpdateStoreScope
					}
					if checks == 2 {
						endWork()
					}
					return original.RevalidateInstallation(ctx, root)
				})
				got, err := scope.measureUpdateBudget(work, coldAdmissionInstallation, nil)
				if got != (updateBudgetMeasurement{}) || err != want || checks != 2 {
					t.Fatalf("post-read refusal = %+v, %v, %d hold checks", got, err, checks)
				}
				if !loseHold {
					_, err = scope.measureUpdateBudget(operation, coldAdmissionInstallation, nil)
					updateHoldCheck(t, err)
				}
			})
		})
	}
}

func TestUpdateBudgetUnsupportedBeforeWalk(t *testing.T) {
	root, err := os.Open("/dev")
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = root.Close() })
	volume, err := observeUpdateCapacityVolume(root)
	updateHoldCheck(t, err)
	if volume.kind != unix.TMPFS_MAGIC {
		t.Skip("no unsupported installation-volume test fixture")
	}
	ctx := &updateCapacityCutContext{Context: t.Context(), when: 1, cut: func() {
		t.Fatal("unsupported kind entered the installation walk")
	}}
	got, err := measureUpdateBudgetVolume(ctx, root)
	if got != (updateCapacityVolume{}) || err != errUpdateReserveUnsupported {
		t.Fatalf("unsupported volume = %+v, %v", got, err)
	}
}

func TestUpdateCapacityInstallationWalk(t *testing.T) {
	root, member := updateCapacityFixture(t)
	updateHoldCheck(t, os.WriteFile(member, nil, 0o644))
	updateHoldCheck(t, os.Chmod(filepath.Dir(member), 0o755))
	updateHoldCheck(t, os.Symlink("/proc", filepath.Join(filepath.Dir(member), "link")))
	if got, err := measureUpdateCapacityTree(t.Context(), root, ".", updateCapacityTestBlock, updateCapacityInstallation); got != (updateCapacityUsage{}) || err != nil {
		t.Fatalf("installation walk = %+v, %v", got, err)
	}
	t.Run("changed_descendant", func(t *testing.T) {
		ctx := &updateCapacityCutContext{Context: t.Context(), when: 5, cut: func() {
			updateHoldCheck(t, os.Truncate(member, 1))
		}}
		if _, err := measureUpdateCapacityTree(ctx, root, ".", updateCapacityTestBlock, updateCapacityInstallation); err != errUpdateCapacityChanged {
			t.Fatalf("changed descendant = %v", err)
		}
	})
	t.Run("unreadable_descendant", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can enumerate the mode-zero fixture")
		}
		dir := filepath.Dir(member)
		updateHoldCheck(t, os.Chmod(dir, 0))
		defer func() { updateHoldCheck(t, os.Chmod(dir, 0o755)) }()
		if _, err := measureUpdateCapacityTree(t.Context(), root, ".", updateCapacityTestBlock, updateCapacityInstallation); err != errUpdateCapacityUnknown {
			t.Fatalf("unreadable descendant = %v", err)
		}
	})
	for name, call := range map[string]int{"first_walk": 1, "second_walk": 7} {
		t.Run(name, func(t *testing.T) {
			if name == "first_walk" && os.Geteuid() != 0 {
				dir := filepath.Dir(member)
				updateHoldCheck(t, os.Chmod(dir, 0))
				defer func() { updateHoldCheck(t, os.Chmod(dir, 0o755)) }()
			}
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := &updateCapacityCutContext{Context: work, when: call, cut: cancel}
			if _, err := measureUpdateCapacityTree(ctx, root, ".", updateCapacityTestBlock, updateCapacityInstallation); err != context.Canceled {
				t.Fatalf("canceled walk = %v", err)
			}
		})
	}
}

func TestUpdateCapacityInstallationMount(t *testing.T) {
	for _, row := range []struct {
		name, parent, leaf string
		sameDevice         bool
	}{
		{"different_device_dir", "/", "proc", false},
		{"different_device_file", "/dev", "null", false},
		{"same_device_dir", "/", "tmp", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, err := os.Open(row.parent)
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = root.Close() })
			var parent, mounted unix.Stat_t
			updateHoldCheck(t, unix.Fstat(int(root.Fd()), &parent))
			updateHoldCheck(t, unix.Fstatat(int(root.Fd()), row.leaf, &mounted, unix.AT_SYMLINK_NOFOLLOW))
			if (parent.Dev == mounted.Dev) != row.sameDevice {
				t.Skip("the OS fixture lacks the requested mount device relationship")
			}
			if row.sameDevice {
				var parentMount, childMount unix.Statx_t
				fd := int(root.Fd())
				if unix.Statx(fd, ".", 0, unix.STATX_MNT_ID, &parentMount) != nil ||
					unix.Statx(fd, row.leaf, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &childMount) != nil ||
					parentMount.Mask&childMount.Mask&unix.STATX_MNT_ID == 0 || parentMount.Mnt_id == childMount.Mnt_id {
					t.Skip("the scratch directory has no separate same-device mount")
				}
			}
			entry, err := openUpdateCapacityEntry(root, row.leaf, unix.O_PATH|unix.O_NOFOLLOW)
			if entry != nil {
				_ = entry.Close()
			}
			if err != errUpdateCapacityUnknown {
				t.Fatalf("mount crossing = %v", err)
			}
		})
	}
	t.Run("same_device_file_bind", func(t *testing.T) {
		root, member := updateCapacityFixture(t)
		source := filepath.Join(root.Name(), "source")
		updateHoldCheck(t, os.WriteFile(source, nil, 0o600))
		updateHoldCheck(t, os.WriteFile(member, nil, 0o600))
		if err := unix.Mount(source, member, "", unix.MS_BIND, ""); err != nil {
			if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
				t.Skip("bind mount unavailable")
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { updateHoldCheck(t, unix.Unmount(member, unix.MNT_DETACH)) })
		if _, err := measureUpdateCapacityTree(t.Context(), root, ".", updateCapacityTestBlock, updateCapacityInstallation); err != errUpdateCapacityUnknown {
			t.Fatalf("same-device file mount = %v", err)
		}
	})
}
