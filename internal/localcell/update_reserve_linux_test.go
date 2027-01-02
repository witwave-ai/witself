//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func updateReserveTestVolume(t *testing.T) string {
	t.Helper()
	return updateReserveTestLoopVolume(t, "ext4")
}

// The native proofs use bounded, disposable volumes. They never fill the
// worktree's filesystem or use sudo to obtain a mount.
func updateReserveTestLoopVolume(t *testing.T, kind string) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("native reserve proof requires a nonroot update store owner")
	}
	_, control := os.Stat("/dev/loop-control")
	_, device := os.Stat("/dev/loop0")
	if errors.Is(control, os.ErrNotExist) && errors.Is(device, os.ErrNotExist) {
		t.Skip("native reserve exhaustion requires a small loop volume: no loop devices are exposed")
	}
	base := t.TempDir()
	image := filepath.Join(base, "volume.img")
	owner := fmt.Sprintf("root_owner=%d:%d", os.Geteuid(), os.Getegid())
	size := int64(8 << 20)
	format, args := "mke2fs", []string{"-q", "-F", "-t", "ext4", "-b", "4096", "-m", "0", "-N", "128", "-E", owner}
	if kind == "xfs" {
		size = 320 << 20 // XFS requires at least 300 MiB. Keep the inode ceiling at 1%.
		prototype := filepath.Join(base, "prototype")
		data := fmt.Appendf(nil, "unused\n0 0\nd--700 %d %d\n$\n", os.Geteuid(), os.Getegid())
		updateHoldCheck(t, os.WriteFile(prototype, data, 0o600))
		format, args = "mkfs.xfs", []string{"-q", "-f", "-b", "size=4096", "-i", "maxpct=1", "-p", prototype}
	}
	for _, command := range []string{format, "mount", "umount"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skipf("native reserve exhaustion requires a small loop volume: %s unavailable", command)
		}
	}
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	updateHoldCheck(t, err)
	updateHoldCheck(t, errors.Join(f.Truncate(size), f.Close()))
	if err := exec.CommandContext(t.Context(), format, append(args, image)...).Run(); err != nil {
		t.Fatalf("could not format the small reserve test volume: %v", err)
	}
	point := filepath.Join(base, "mount")
	updateHoldCheck(t, os.Mkdir(point, 0o700))
	if output, err := exec.CommandContext(t.Context(), "mount", "-n", "-t", kind, "-o", "loop,nodev,nosuid,noexec", image, point).CombinedOutput(); err != nil {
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
	updateReserveTestFillTo(t, point, 0, 0)
}

func updateReserveTestFillTo(t *testing.T, point string, blocks, names uint64) {
	t.Helper()
	fill := filepath.Join(point, "fill")
	updateHoldCheck(t, os.Mkdir(fill, 0o700))
	f, err := os.OpenFile(filepath.Join(fill, "blocks"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, f.Close()) }()
	// Spend the inodes first so putting names in this directory can use any
	// metadata blocks it needs before the block fill spends the remainder.
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(point, &volume))
	if volume.Blocks > 2048 || volume.Bavail < blocks || volume.Ffree < names {
		t.Fatal("bounded fill did not begin on the small test volume with enough space")
	}
	for i := 0; i < 256 && volume.Ffree > names; i++ {
		name := filepath.Join(fill, strconv.Itoa(i))
		updateHoldCheck(t, os.WriteFile(name, nil, 0o600))
		updateHoldCheck(t, unix.Statfs(point, &volume))
	}
	for offset := int64(0); offset < 8<<20 && volume.Bavail > blocks; offset += volume.Frsize {
		updateHoldCheck(t, unix.Fallocate(int(f.Fd()), 0, offset, volume.Frsize))
		updateHoldCheck(t, unix.Statfs(point, &volume))
	}
	updateHoldCheck(t, f.Sync())
	updateReserveTestFree(t, point, blocks, names)
}

func updateReserveTestFree(t *testing.T, point string, blocks, names uint64) {
	t.Helper()
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(point, &volume))
	if volume.Bavail != blocks || volume.Ffree != names {
		t.Fatalf("test volume has %d blocks and %d inodes available, want %d blocks and %d inodes", volume.Bavail, volume.Ffree, blocks, names)
	}
}

type updateReserveTestFixture struct {
	store updateStore
	key   updateTxnKey
	dir   string
	block uint64
}

const updateReserveTestPieces = 32

var updateReserveTestNames = func() [updateReserveTestPieces + 1]string {
	var names [updateReserveTestPieces + 1]string
	for i := range updateReserveTestPieces {
		names[i] = fmt.Sprintf("settlement-%d", i+1)
	}
	names[updateReserveTestPieces] = "working"
	return names
}()

func newUpdateReserveTestFixture(t *testing.T, s updateStore) updateReserveTestFixture {
	t.Helper()
	return newUpdateReserveTestFixtureWithLayout(t, s, 3, 2)
}

func newUpdateReserveTestFixtureWithLayout(t *testing.T, s updateStore, workingBlocks, pieceBlocks uint64) updateReserveTestFixture {
	t.Helper()
	p := updateStorePreparationFixture(t, &s)
	key := updateTxnKey{installation: s.scope.InstallationID, operation: p.OperationID, generation: p.Initial.Counter}
	dir := s.cell.path("journal", "updates", key.operation, "reserve")
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Fstatfs(int(s.hold.directories[0].Fd()), &volume))
	if volume.Frsize <= 0 {
		t.Fatal("reserve fixture volume has no positive block size")
	}
	block := uint64(volume.Frsize)
	bindUpdateReserveTestLayout(t, &p, block, workingBlocks*block, pieceBlocks*updateReserveTestPieces*block)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	return updateReserveTestFixture{s, key, dir, block}
}

func bindUpdateReserveTestLayout(t *testing.T, p *updatePreparationInput, block, working, settlement uint64) {
	t.Helper()
	layout, reason := update.ReserveAllocation(working, settlement, block)
	if reason != update.BudgetFits {
		t.Fatalf("reserve fixture layout does not fit: %s", reason)
	}
	p.plan.ReserveBlockSize, p.plan.ReservedBytes, p.plan.SettlementBytes = block, layout.WorkingBytes, layout.SettlementBytes
	bindUpdatePlanFixture(t, &p.updatePreparation, p.plan, p.journal)
}

func (f *updateReserveTestFixture) fresh(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.store.hold.Close())
	f.store = openUpdateStoreFixture(t, f.store.cell)
}

func (f updateReserveTestFixture) create(ctx context.Context) error {
	return f.store.createUpdateReserve(ctx, f.key, f.block, 3*f.block, 2*updateReserveTestPieces*f.block)
}

func (f updateReserveTestFixture) physicalReserve(ctx context.Context, t *testing.T, shortage port.Shortage) (update.NextProof, bool, error) {
	t.Helper()
	var fact update.NextProof
	var short bool
	var cause error
	updateHoldCheck(t, f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, prep updatePreparation) error {
		fact, short, cause = f.store.readUpdatePhysicalReserve(ctx, f.key, parent, prep, shortage)
		return nil
	}))
	return fact, short, cause
}

func TestUpdatePhysicalReserveShortages(t *testing.T) {
	for _, state := range []struct {
		name                  string
		create                bool
		proof                 update.NextProof
		workingBlocks, pieces uint64
		prepare               func(*testing.T, updateReserveTestFixture)
	}{
		{name: "absent", proof: update.NextAbsent},
		{name: "whole", create: true, proof: update.NextExact, workingBlocks: 3, pieces: updateReserveTestPieces},
		{name: "working_partly_returned", create: true, proof: update.NextExact, workingBlocks: 2, pieces: updateReserveTestPieces},
		{name: "working_fully_returned", create: true, proof: update.NextExact, pieces: updateReserveTestPieces},
		{name: "some_pieces_gone", create: true, proof: update.NextExact, pieces: updateReserveTestPieces - 2},
		{name: "all_pieces_gone", create: true, proof: update.NextExact},
		{name: "empty_folder", proof: update.NextExact, prepare: func(t *testing.T, f updateReserveTestFixture) {
			updateHoldCheck(t, os.Mkdir(f.dir, 0o700))
		}},
		{name: "unfinished_ledger", proof: update.NextExact, prepare: func(t *testing.T, f updateReserveTestFixture) {
			updateReserveInterrupt(t, "record-sync", 1, func() error { return f.create(t.Context()) })
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			ctx := t.Context()
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			if state.create {
				updateHoldCheck(t, f.create(ctx))
				updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, (3-state.workingBlocks)*f.block))
				if removed := updateReserveTestPieces - state.pieces; removed != 0 {
					updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveForward, 2*removed*f.block, removed))
				}
			}
			if state.prepare != nil {
				state.prepare(t, f)
				f.fresh(t)
			}
			capacity := port.Shortage{Bytes: (state.workingBlocks + 2*state.pieces) * f.block, Inodes: state.pieces}
			exact := state.proof
			if capacity != (port.Shortage{}) {
				exact = update.NextPending
			}
			byteOver := port.Shortage{Bytes: capacity.Bytes + 1, Inodes: capacity.Inodes}
			inodeOver := port.Shortage{Bytes: capacity.Bytes, Inodes: capacity.Inodes + 1}
			before := updateHoldTree(t, f.store.cell)
			for _, row := range []struct {
				name     string
				shortage port.Shortage
				want     update.NextProof
				short    bool
			}{
				{"none", port.Shortage{}, state.proof, false},
				{"exact", capacity, exact, false},
				{"byte_over", byteOver, state.proof, true},
				{"inode_over", inodeOver, state.proof, true},
			} {
				t.Run(row.name, func(t *testing.T) {
					updateReserveTestHook(t, func(effect string) error {
						t.Fatalf("physical reserve read reached %s", effect)
						return unix.EIO
					})
					got, short, err := f.physicalReserve(ctx, t, row.shortage)
					if err != nil || got != row.want || short != row.short {
						t.Fatalf("reserve for %+v = (%v, %t, %v), want (%v, %t, nil)", row.shortage, got, short, err, row.want, row.short)
					}
				})
			}
			updateHoldUnchanged(t, f.store.cell, before)
			if !state.create {
				return // No finished ledger to release from.
			}
			updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
			working := state.workingBlocks * f.block
			release := func(need port.Shortage) error {
				return f.store.releaseUpdateReserve(ctx, f.key, updateReserveForward, need.Bytes-min(working, need.Bytes), need.Inodes)
			}
			for _, need := range []port.Shortage{byteOver, inodeOver} {
				before := updateHoldTree(t, f.store.cell)
				if err := release(need); !errors.Is(err, errUpdateReserveInsufficient) {
					t.Fatalf("release for %+v = %v, want insufficient reserve", need, err)
				}
				updateHoldUnchanged(t, f.store.cell, before)
			}
			updateHoldCheck(t, release(capacity))
			if !f.hasReleased(f.checkDiskState(t), updateReserveTestPieces, 0) {
				t.Fatal("release of the exact remainder did not leave an empty working file and no settlement pieces")
			}
		})
	}
}

func TestUpdatePhysicalReserveFileAccess(t *testing.T) {
	ctx := t.Context()
	f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
	updateHoldCheck(t, f.create(ctx))
	updateHoldCheck(t, updateCopyTestHooks(nil, func(effect string) error {
		t.Fatalf("reserve observation reached %s", effect)
		return unix.EIO
	}, func() error {
		return f.store.withUpdateOperation(ctx, f.key, func(parent *os.File, prep updatePreparation) error {
			return f.store.useUpdateReserve(ctx, f.key, parent, prep, false, func(session *updateReserveSession, _ updateReserveState) error {
				file := session.pinned[updateReserveWorkingName]
				if file == nil {
					t.Fatal("working file was not pinned")
				}
				flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
				updateHoldCheck(t, err)
				if flags&unix.O_ACCMODE != unix.O_RDONLY {
					t.Fatal("reserve observation pinned the working file for writing")
				}
				return nil
			})
		})
	}))
	// SPACEPLAN1 opens a writable descriptor for the truncation itself.
	if err := f.store.shrinkUpdateReserve(ctx, f.key, f.block); err != nil {
		t.Fatalf("working return could not truncate the reserve: %v", err)
	}
	if !f.hasReleased(f.checkDiskState(t), 0, 2*f.block) {
		t.Fatal("working return did not truncate the reserved extent")
	}
}

func TestUpdatePhysicalReserveUnread(t *testing.T) {
	for _, name := range []string{"ended_context", "lost_hold", "operation_without_extents"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			ctx := t.Context()
			updateReserveTestHook(t, func(effect string) error {
				t.Fatalf("unread reserve reached %s", effect)
				return unix.EIO
			})
			updateHoldCheck(t, f.store.withUpdateOperation(ctx, f.key, func(parent *os.File, prep updatePreparation) error {
				readCtx := ctx
				var want error
				switch name {
				case "ended_context":
					var cancel context.CancelFunc
					readCtx, cancel = context.WithCancel(ctx)
					cancel()
					want = context.Canceled
				case "lost_hold":
					f.store.installation = updateStoreTestInstallation(func(context.Context, string) error { return errUpdateStoreScope })
				case "operation_without_extents":
					clearUpdateReserveTestOperationExtents(t, parent)
					want = errUpdateReserveUnsupported
				}
				got, short, err := f.store.readUpdatePhysicalReserve(readCtx, f.key, parent, prep, port.Shortage{Bytes: 1, Inodes: 1})
				if err == nil || want != nil && !errors.Is(err, want) || got != 0 || short {
					t.Fatalf("unproved reserve = (%v, %t, %v), want unread with a cause", got, short, err)
				}
				return nil
			}))
		})
	}
}

func TestUpdateBudgetRemainingWork(t *testing.T) {
	ctx := t.Context()
	f := newUpdateReserveTestFixture(t, bindStoppedUpdateStore(t, newUpdateStoreFixture(t)))
	scope := &updateCommandScope{store: &f.store, ctx: ctx}
	check := func(due updateRecordBudgetUse, measure func(uint64) (updateRecordBudgetUse, error)) error {
		return scope.checkUpdateWorkRoom(ctx, f.key, due, false, measure)
	}
	updateHoldCheck(t, scope.checkUpdateWorkRoom(ctx, f.key, updateRecordBudgetUse{1, 1}, true, nil))
	for _, due := range []updateRecordBudgetUse{{blocks: math.MaxUint64}, {names: math.MaxUint64}} {
		if err := scope.checkUpdateWorkRoom(ctx, f.key, due, true, nil); err != errUpdateCapacityUnknown {
			t.Fatalf("09a did not add the authenticated reserve to outstanding use: %v", err)
		}
	}
	updateHoldCheck(t, f.create(ctx))
	if err := scope.checkUpdateWorkRoom(ctx, f.key, updateRecordBudgetUse{}, true, nil); err != errUpdateReserveInvalid {
		t.Fatalf("09a answered after allocation began: %v", err)
	}
	updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, f.block))
	if err := check(updateRecordBudgetUse{1, 1}, nil); err != errUpdateReserveInvalid {
		t.Fatalf("10 admitted a partial working return: %v", err)
	}
	updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
	effects := 0
	updateReserveTestHook(t, func(string) error { effects++; return nil })
	updateHoldCheck(t, check(updateRecordBudgetUse{1, 1}, nil)) // 10
	for _, due := range []updateRecordBudgetUse{{blocks: math.MaxUint64}, {names: math.MaxUint64}} {
		calls := 0
		err := check(due, func(unit uint64) (updateRecordBudgetUse, error) {
			calls++
			if unit != f.block {
				t.Fatal("12f inherited the wrong allocation unit")
			}
			return updateRecordBudgetUse{1, 1}, nil
		})
		if err != errUpdateCapacityUnknown || calls != 1 {
			t.Fatalf("12f did not add the freshly measured tree: %v, %d callbacks", err, calls)
		}
	}
	for _, tree := range []updateRecordBudgetUse{{blocks: 1 << 40}, {names: 1 << 50}} {
		err := check(updateRecordBudgetUse{1, 1}, func(uint64) (updateRecordBudgetUse, error) { return tree, nil })
		if err != errUpdateReserveInsufficient {
			t.Fatalf("12f approved the newly measured shortage: %v", err)
		}
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	err := scope.checkUpdateWorkRoom(WithUpdateOperation(work, ctx), f.key, updateRecordBudgetUse{1, 1}, false,
		func(uint64) (updateRecordBudgetUse, error) {
			stop()
			return updateRecordBudgetUse{}, nil
		})
	if err != context.Canceled {
		t.Fatalf("12f approved an ended work context: %v", err)
	}
	updateHoldCheck(t, check(updateRecordBudgetUse{1, 1}, nil)) // 20
	if err := check(updateRecordBudgetUse{0, math.MaxUint64}, nil); err != errUpdateReserveInsufficient {
		t.Fatalf("20 approved a shortage of free inodes: %v", err)
	}
	err = check(updateRecordBudgetUse{1, 1}, func(uint64) (updateRecordBudgetUse, error) {
		updateHoldCheck(t, os.Rename(f.dir, f.dir+"-held"))
		updateHoldCheck(t, os.Mkdir(f.dir, 0o700))
		return updateRecordBudgetUse{1, 1}, nil
	})
	if err != errUpdateCapacityUnknown {
		t.Fatalf("12f approved an exchanged reserve directory: %v", err)
	}
	if effects != 0 {
		t.Fatalf("remaining work took %d reserve effects", effects)
	}
}

func TestUpdateBudgetRemainingExtents(t *testing.T) {
	ctx := t.Context()
	f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
	updateHoldCheck(t, f.create(ctx))
	for _, returned := range []uint64{0, f.block, 3 * f.block} {
		updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, returned))
		updateHoldCheck(t, updateCopyTestHooks(nil, func(stage string) error {
			t.Fatalf("read-only reserve attempted %s", stage)
			return nil
		}, func() error {
			return f.store.withUpdateReserve(ctx, f.key, false, func(r *updateReserveSession, seen updateReserveState) error {
				if want := 3*f.block - returned; seen.files[updateReserveWorkingName] != want {
					t.Fatalf("read-only working extent = %d, want %d", seen.files[updateReserveWorkingName], want)
				}
				for name, file := range r.pinned {
					flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
					updateHoldCheck(t, err)
					if flags&unix.O_ACCMODE != unix.O_RDONLY {
						t.Fatalf("read-only reserve opened %s for writing", name)
					}
				}
				return nil
			})
		}))
	}
	// Fix the available counts independently while reading real extents
	// through FIEMAP after each removal.
	volume := updateCapacityVolume{blockSize: f.block, availableBlocks: 9, freeInodes: 11}
	for remaining := uint64(updateReserveTestPieces); ; remaining-- {
		updateHoldCheck(t, f.store.withUpdateReserve(ctx, f.key, false, func(_ *updateReserveSession, seen updateReserveState) error {
			due := updateRecordBudgetUse{volume.availableBlocks + 2*remaining, volume.freeInodes + remaining}
			for _, release := range []bool{false, true} {
				var want updateBudgetShortage
				if !release {
					want = updateBudgetShortage{Bytes: 2 * remaining * f.block, Inodes: remaining}
				}
				actual, err := calculateUpdateBudgetShortage(volume, due, seen, release)
				if err != nil || actual != want {
					t.Fatalf("remaining %d pieces, release %t: shortage %+v, want %+v: %v", remaining, release, actual, want, err)
				}
			}
			for i, tooMuch := range []updateRecordBudgetUse{{due.blocks + 1, 0}, {0, due.names + 1}} {
				want := [...]updateBudgetShortage{{Bytes: f.block}, {Inodes: 1}}[i]
				actual, err := calculateUpdateBudgetShortage(volume, tooMuch, seen, true)
				if err != nil || actual != want {
					t.Fatalf("remaining %d pieces incorrectly funded %+v: %+v, want %+v: %v", remaining, tooMuch, actual, want, err)
				}
			}
			return nil
		}))
		if remaining == 0 {
			break
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveForward, 2*f.block, 1))
	}
}

func TestUpdateBudgetSettlementHeldOperation(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{"command", "starting"} {
		t.Run(name, func(t *testing.T) {
			work, operation, _, stopWork, stopOperation := updateCancellationContexts(t)
			c := newStartingUpdateTestCell(t, commandAuthorityFirst)
			f := newUpdateReserveTestFixture(t, openUpdateStoreFixture(t, c))
			updateHoldCheck(t, f.create(operation))
			updateHoldCheck(t, f.store.shrinkUpdateReserve(operation, f.key, 3*f.block))
			testRead := func(scope *updateCommandScope) error {
				stopWork()
				return scope.withCommandRead(operation, func() error {
					for _, release := range []bool{false, true} {
						short, err := scope.store.readUpdateSettlementRoom(work, f.key, updateRecordBudgetUse{1, 1}, release)
						if err != nil || short != (updateBudgetShortage{}) {
							t.Fatalf("settlement refused under live OPERATION: %+v, %v", short, err)
						}
					}
					return nil
				})
			}
			if name == "starting" {
				updateHoldCheck(t, f.store.hold.Close())
				host := startingUpdateTestGuard(t, c, updateHoldHostFile)
				pair, err := c.HoldUpdateForStart(operation)
				updateHoldCheck(t, err)
				defer func() { updateHoldCheck(t, pair.Close()) }()
				authority := &startingUpdateHold{root: c.cfg.Root, guard: host, pair: pair, starting: true}
				updateHoldCheck(t, c.withUpdateStore(operation, pair, authority, authority, commandAuthorityFirst, testRead))
			} else {
				bound := bindStoppedUpdateStore(t, f.store)
				updateHoldCheck(t, testRead(&updateCommandScope{store: &bound, ctx: operation}))
				stopOperation()
				if short, err := bound.readUpdateSettlementRoom(work, f.key, updateRecordBudgetUse{}, false); err == nil || short != (updateBudgetShortage{}) {
					t.Fatalf("settlement accepted an ended OPERATION: %+v, %v", short, err)
				}
			}
		})
	}
}

func TestUpdateBudgetRemainingExactVolume(t *testing.T) {
	for _, name := range []string{"09a", "10", "12f", "20", "28h", "49f"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			point := updateReserveTestVolume(t)
			f := newUpdateReserveTestFixture(t, bindStoppedUpdateStore(t, updateReserveTestStoreOnVolume(t, point)))
			due := updateRecordBudgetUse{8, 8}
			available := due
			beforeAllocation := name == "09a"
			if beforeAllocation {
				available.blocks += 3 + 2*updateReserveTestPieces + 2
				available.names += updateReserveTestPieces + 3
			} else {
				updateHoldCheck(t, f.create(ctx))
				updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
			}
			updateReserveTestFillTo(t, point, available.blocks, available.names)
			if name == "49f" {
				due.blocks += 2 * updateReserveTestPieces
				due.names += updateReserveTestPieces
			}
			scope := &updateCommandScope{store: &f.store, ctx: ctx}
			var measure func(uint64) (updateRecordBudgetUse, error)
			if name == "12f" {
				measure = func(uint64) (updateRecordBudgetUse, error) { return updateRecordBudgetUse{1, 1}, nil }
				due.blocks--
				due.names--
			}
			for _, row := range []struct {
				demand updateRecordBudgetUse
				want   updateBudgetShortage
			}{
				{due, updateBudgetShortage{}},
				{updateRecordBudgetUse{blocks: due.blocks + 1}, updateBudgetShortage{Bytes: f.block}},
				{updateRecordBudgetUse{names: due.names + 1}, updateBudgetShortage{Inodes: 1}},
			} {
				if name == "28h" || name == "49f" {
					release := name == "49f"
					got, err := f.store.readUpdateSettlementRoom(ctx, f.key, row.demand, release)
					if err != nil || got != row.want {
						t.Fatalf("settlement shortage %+v, want %+v: %v", got, row.want, err)
					}
				} else {
					err := scope.checkUpdateWorkRoom(ctx, f.key, row.demand, beforeAllocation, measure)
					if row.want == (updateBudgetShortage{}) && err != nil ||
						row.want != (updateBudgetShortage{}) && err != errUpdateReserveInsufficient {
						t.Fatalf("work shortage %+v returned %v", row.want, err)
					}
				}
			}
		})
	}
}

func (f updateReserveTestFixture) read(t *testing.T) updateReserveState {
	t.Helper()
	state, err := f.store.readUpdateReserve(t.Context(), f.key)
	updateHoldCheck(t, err)
	return state
}

func replaceUpdateReserveTestPreparation(t *testing.T, f updateReserveTestFixture, dir string, change func(*updatePreparation, *updatePlan)) {
	t.Helper()
	ctx := t.Context()
	named := filepath.Dir(f.dir)
	prep, plan, err := f.store.readUpdatePreparationSet(ctx, named)
	updateHoldCheck(t, err)
	journal, err := os.ReadFile(filepath.Join(named, updateOldJournalName))
	updateHoldCheck(t, err)
	change(&prep, &plan)
	bindUpdatePlanFixture(t, &prep, plan, journal)
	records, err := f.store.updatePreparationRecords(prep, plan, journal)
	updateHoldCheck(t, err)
	for i, name := range updatePreparationNames {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), records[i], 0o600))
	}
}

func TestUpdateReserveProtectedPlanLayout(t *testing.T) {
	for _, phase := range []string{"allocation", "reread"} {
		for _, row := range []struct {
			name   string
			change func(*updatePlan, uint64)
		}{
			{"working", func(p *updatePlan, block uint64) { p.ReservedBytes += block }},
			{"settlement", func(p *updatePlan, block uint64) { p.SettlementBytes += updateReserveTestPieces * block }},
			{"block_size", func(p *updatePlan, block uint64) { p.ReserveBlockSize = 2 * block }},
		} {
			t.Run(phase+"/"+row.name, func(t *testing.T) {
				f := newUpdateReserveTestFixtureWithLayout(t, newUpdateStoreFixture(t), 4, 2)
				ctx := t.Context()
				working, settlement := 4*f.block, 2*updateReserveTestPieces*f.block
				if phase == "reread" {
					updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, f.block, working, settlement))
					got := f.read(t)
					if got.phase != updateReserveComplete || got.record.BlockSize != f.block ||
						got.record.WorkingBytes != working || got.record.SettlementBytes != settlement {
						t.Fatal("control ledger did not match the volume and request")
					}
				}
				dir := filepath.Dir(f.dir)
				replaceUpdateReserveTestPreparation(t, f, dir, func(_ *updatePreparation, plan *updatePlan) {
					row.change(plan, f.block)
				})
				_, _, err := f.store.readUpdatePreparationSet(ctx, dir)
				updateHoldCheck(t, err)
				effects := 0
				updateReserveTestHook(t, func(string) error { effects++; return nil })
				if phase == "reread" {
					got, err := f.store.readUpdateReserve(ctx, f.key)
					if got.phase != updateReserveInvalid || !errors.Is(err, errUpdateReserveInvalid) {
						t.Fatalf("reread accepted the ledger for a different protected %s", row.name)
					}
					if row.name == "block_size" && effects != 0 {
						t.Fatalf("reread synced %d times before comparing the protected block size", effects)
					}
					return
				}
				err = f.store.createUpdateReserve(ctx, f.key, f.block, working, settlement)
				if effects != 0 || !errors.Is(err, errUpdateReserveInvalid) {
					t.Fatalf("allocation reached %d reserve effects with a different protected %s: %v", effects, row.name, err)
				}
				if _, err := os.Lstat(f.dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("allocation left a reserve directory")
				}
			})
		}
	}
}

func TestUpdateReservePreparedKey(t *testing.T) {
	for _, member := range []string{"operation", "generation"} {
		t.Run(member, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			key := f.key
			dir := filepath.Dir(f.dir)
			if member == "operation" {
				key.operation = "update_foreignoperation"
				changed := filepath.Join(filepath.Dir(dir), key.operation)
				updateHoldCheck(t, os.Rename(dir, changed))
				dir = changed
			} else {
				key.generation++
			}
			effects := 0
			updateReserveTestHook(t, func(string) error { effects++; return nil })
			err := f.store.createUpdateReserve(t.Context(), key, f.block, 3*f.block, 2*updateReserveTestPieces*f.block)
			if effects != 0 || !errors.Is(err, errUpdateReserveInvalid) {
				t.Fatalf("allocation reached %d effects with a different prepared %s: %v", effects, member, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "reserve")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("allocation left a reserve directory")
			}
		})
	}
}

func TestUpdateReservePinnedPreparationSet(t *testing.T) {
	for _, row := range []string{"different_plan", "different_preparation", "exchanged_directory"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			ctx := t.Context()
			dir := filepath.Dir(f.dir)
			effects := 0
			updateReserveTestHook(t, func(string) error { effects++; return nil })
			err := f.store.withUpdateOperation(ctx, f.key, func(parent *os.File, pinned updatePreparation) error {
				if row == "exchanged_directory" {
					replacement := filepath.Join(filepath.Dir(dir), "replacement")
					updateHoldCheck(t, os.Mkdir(replacement, 0o700))
					replaceUpdateReserveTestPreparation(t, f, replacement, func(*updatePreparation, *updatePlan) {})
					updateHoldCheck(t, os.Rename(dir, filepath.Join(filepath.Dir(dir), "former")))
					updateHoldCheck(t, os.Rename(replacement, dir))
				} else {
					replaceUpdateReserveTestPreparation(t, f, dir, func(p *updatePreparation, plan *updatePlan) {
						if row == "different_plan" {
							plan.ReservedBytes += f.block
						} else {
							p.SourceSystem = "2"
						}
					})
				}
				reopened, _, err := f.store.readUpdatePreparationSet(ctx, dir)
				updateHoldCheck(t, err)
				if reopened.OperationID != pinned.OperationID || reopened.Initial.Counter != pinned.Initial.Counter {
					t.Fatal("replacement set must use the same operation key")
				}
				return f.store.useUpdateReserve(ctx, f.key, parent, pinned, true, func(*updateReserveSession, updateReserveState) error {
					t.Fatal("reserve reader reached a preparation set other than the pinned one")
					return nil
				})
			})
			if effects != 0 || !errors.Is(err, errUpdateReserveInvalid) {
				t.Fatalf("exchanged preparation reached %d reserve effects: %v", effects, err)
			}
		})
	}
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
	for _, name := range updateReserveTestNames[removed:updateReserveTestPieces] {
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

func (f updateReserveTestFixture) checkClosed(t *testing.T) {
	t.Helper()
	previous := beforeUpdateReserveEffect
	defer func() { beforeUpdateReserveEffect = previous }()
	var readEffects []string
	beforeUpdateReserveEffect = func(stage string) error {
		readEffects = append(readEffects, stage)
		return nil
	}
	ctx := t.Context()
	got, err := f.store.readUpdateReserve(ctx, f.key)
	if err == nil || got.phase != updateReserveInvalid {
		t.Fatalf("closed hold classified the reserve: phase=%v err=%v", got.phase, err)
	}
	if len(readEffects) != 0 {
		t.Fatalf("closed hold read entered reserve effects %v", readEffects)
	}
	beforeUpdateReserveEffect = func(stage string) error {
		t.Fatalf("closed hold reached reserve effect %s", stage)
		return unix.EIO
	}
	for _, run := range []func() error{
		func() error { return f.create(ctx) },
		func() error { return f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block) },
		func() error { return f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1) },
		func() error { return f.store.disposeUpdateReserve(ctx, f.key) },
	} {
		if err := run(); err == nil {
			t.Fatal("closed hold admitted a reserve writer")
		}
	}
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
				beforeUpdateReserveEffect = nil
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
					f.checkClosed(t)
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
		for range len(updateReserveTestNames) {
			want = append(want, "create", "allocate", "file-sync", "directory-sync")
		}
	case "working":
		want = []string{"truncate", "file-sync"}
	case "settlement":
		want = []string{"directory-sync", "file-sync", "unlink", "unlink-checked", "directory-sync", "unlink", "unlink-checked", "directory-sync"}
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
		for _, name := range updateReserveTestNames[:updateReserveTestPieces] {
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
		{"settlement_shared_before_observation", func(t *testing.T, f updateReserveTestFixture) {
			name := filepath.Join(f.dir, "settlement-1")
			saved := filepath.Join(filepath.Dir(f.dir), "original")
			shared := filepath.Join(filepath.Dir(f.dir), "shared")
			updateHoldCheck(t, os.Rename(name, saved))
			updateHoldCheck(t, os.WriteFile(shared, nil, 0o600))
			updateHoldCheck(t, os.Link(shared, name))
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
			requireInvalidPhysicalReserve(t, f)
			if err := f.store.disposeUpdateReserve(t.Context(), f.key); err == nil {
				t.Fatal("disposal accepted an invalid reserve")
			}
		})
	}
	for _, row := range []struct {
		name    string
		corrupt func(*updateReserveRecord)
	}{
		{"foreign_operation", func(r *updateReserveRecord) { r.Operation = "update_foreignoperation" }},
		{"foreign_generation", func(r *updateReserveRecord) { r.Generation++ }},
		{"wrong_piece_count", func(r *updateReserveRecord) { r.Pieces-- }},
		{"unrounded_working_extent", func(r *updateReserveRecord) { r.WorkingBytes++ }},
		{"unrounded_settlement_extent", func(r *updateReserveRecord) { r.SettlementBytes++ }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			updateHoldCheck(t, f.create(t.Context()))
			path := filepath.Join(f.dir, "reserve.json")
			var record updateReserveRecord
			_, err := readUpdateProgressRecord(t.Context(), path, &record)
			updateHoldCheck(t, err)
			row.corrupt(&record)
			body, err := json.Marshal(record)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, body, 0o600))
			if got, err := f.store.readUpdateReserve(t.Context(), f.key); got.phase != updateReserveInvalid || err == nil {
				t.Fatal("reader accepted the corrupted reserve record")
			}
			requireInvalidPhysicalReserve(t, f)
		})
	}
	t.Run("missing_preparation", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		ctx := t.Context()
		updateHoldCheck(t, f.store.withUpdateOperation(ctx, f.key, func(parent *os.File, prep updatePreparation) error {
			updateHoldCheck(t, os.Remove(filepath.Join(filepath.Dir(f.dir), "preparation.json")))
			got, short, err := f.store.readUpdatePhysicalReserve(ctx, f.key, parent, prep, port.Shortage{Bytes: 1})
			if got != update.NextOther || short || err != errUpdateReserveInvalid {
				t.Fatalf("lost preparation in a held reserve = (%v, %t, %v), want other with the reserve cause", got, short, err)
			}
			return nil
		}))
		if err := f.create(t.Context()); err == nil {
			t.Fatal("reserve creation accepted an operation without durable preparation")
		}
		if _, err := os.Lstat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("reserve creation wrote before proving its operation")
		}
	})
}

func requireInvalidPhysicalReserve(t *testing.T, f updateReserveTestFixture) {
	t.Helper()
	for _, shortage := range []port.Shortage{{}, {Bytes: 1, Inodes: 1}} {
		got, short, err := f.physicalReserve(t.Context(), t, shortage)
		if got != update.NextOther || short || err != errUpdateReserveInvalid {
			t.Fatalf("invalid reserve for %+v = (%v, %t, %v), want other with the reserve cause", shortage, got, short, err)
		}
	}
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
		updateHoldCheck(t, os.Truncate(pending, int64(len(body))))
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
	t.Run("foreign_pending_amount", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		foreign := updateReserveRecord{f.key.operation, f.key.generation, f.block, 4 * f.block, 2 * updateReserveTestPieces * f.block, updateReserveTestPieces}
		if !foreign.valid(f.key, f.block) {
			t.Fatal("replacement pending record must contain a valid layout")
		}
		raw, err := json.Marshal(foreign)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.Mkdir(f.dir, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, ".pending-1"), raw, 0o600))
		got, err := f.store.readUpdateReserve(t.Context(), f.key)
		if got.phase != updateReserveInvalid || !errors.Is(err, errUpdateReserveInvalid) {
			t.Fatal("a pending ledger became attributable with a different protected working extent")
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
			f.checkClosed(t)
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
			f.checkClosed(t)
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
		beforeUpdateReserveEffect = nil
		if got := f.checkDiskState(t); got.phase != updateReserveComplete {
			t.Fatal("refused settlement release changed the reserve")
		}
	})
	t.Run("working_absent", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateReserveInterrupt(t, "create", updateReserveTestPieces+1, func() error { return f.create(t.Context()) })
		f.fresh(t)
		if got := f.checkDiskState(t); got.phase != updateReserveStarted || len(got.files) != updateReserveTestPieces {
			t.Fatal("allocation cut did not leave only the settlement files")
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(t.Context(), f.key, updateReserveAbort, f.block, 1))
		got := f.checkDiskState(t)
		if _, present := got.files["working"]; present {
			t.Fatal("settlement release created a missing working file")
		}
		got.files["working"] = 0
		if !f.hasReleased(got, 1, 0) {
			t.Fatal("interrupted allocation with no working file did not release the first settlement file")
		}
	})
	t.Run("partly_allocated_pieces", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		ctx := t.Context()
		updateHoldCheck(t, f.create(ctx))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
		updateHoldCheck(t, os.Truncate(filepath.Join(f.dir, "settlement-1"), 0))
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
		got := f.checkDiskState(t)
		first, firstPresent := got.files["settlement-1"]
		_, secondPresent := got.files["settlement-2"]
		if len(got.files) != updateReserveTestPieces || !firstPresent || first != 0 || secondPresent {
			t.Fatal("release spent a zero-byte piece when one full piece could meet the request")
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
		{"all_available", updateReserveAbort, 2 * updateReserveTestPieces, updateReserveTestPieces, updateReserveTestPieces, false},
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

func TestUpdateReserveInsufficientLeavesRemainder(t *testing.T) {
	for _, row := range []struct {
		name           string
		blocks, inodes uint64
	}{
		{"one_block_over_remaining", 2*(updateReserveTestPieces-1) + 1, 1},
		{"one_name_over_remaining", 1, updateReserveTestPieces},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			ctx := t.Context()
			updateHoldCheck(t, f.create(ctx))
			updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
			updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
			var effects []string
			updateReserveTestHook(t, func(effect string) error {
				effects = append(effects, effect)
				return nil
			})
			err := f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, row.blocks*f.block, row.inodes)
			if !errors.Is(err, errUpdateReserveInsufficient) || len(effects) != 0 {
				t.Fatalf("insufficient release entered effects %v and returned %v", effects, err)
			}
			beforeUpdateReserveEffect = nil
			if got := f.checkDiskState(t); !f.hasReleased(got, 1, 0) {
				t.Fatal("insufficient release changed the remaining pieces")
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
		f.checkClosed(t)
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
		f.checkClosed(t)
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

func TestUpdateReserveObserverSettles(t *testing.T) {
	f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
	updateHoldCheck(t, f.create(t.Context()))
	f.fresh(t)
	updateReserveInterrupt(t, "observe-sync", 2, func() error {
		got, err := f.store.readUpdateReserve(t.Context(), f.key)
		if got.phase == updateReserveComplete {
			t.Fatal("observer classified a complete reserve after sync failed")
		}
		return err
	})
	f.checkClosed(t)
	f.fresh(t)
	if got := f.checkDiskState(t); got.phase != updateReserveComplete {
		t.Fatal("independent observer did not settle and reread the complete reserve")
	}
}

func TestUpdateReservePinnedMembers(t *testing.T) {
	for _, row := range []struct {
		name, member, stage string
		occurrence          int
		wantOld             int64
	}{
		{"settlement_swap_before_unlink", "settlement-1", "unlink", 1, 2},
		{"settlement_name_reused_after_unlink", "settlement-1", "directory-sync", 2, -1},
		{"working_swap_before_truncate", "working", "truncate", 1, 3},
		{"working_swap_after_truncate", "working", "file-sync", 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			updateHoldCheck(t, f.create(ctx))
			size := uint64(2)
			var change func() error
			if row.member == "working" {
				size = uint64(row.wantOld)
				// For the post-truncate swap, give the replacement
				// the wanted size so the size check alone cannot detect it.
				change = func() error { return f.store.shrinkUpdateReserve(ctx, f.key, f.block) }
			} else {
				updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
				change = func() error { return f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1) }
			}
			member := filepath.Join(f.dir, row.member)
			old, err := os.Open(member)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, old.Close()) }()
			replacement := filepath.Join(filepath.Dir(f.dir), "replacement")
			replaced, err := os.OpenFile(replacement, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
			updateHoldCheck(t, err)
			updateHoldCheck(t, errors.Join(unix.Fallocate(int(replaced.Fd()), 0, 0, int64(size*f.block)), replaced.Close()))
			saved := filepath.Join(filepath.Dir(f.dir), "saved")
			var occurs int
			updateReserveTestHook(t, func(stage string) error {
				if stage != row.stage {
					return nil
				}
				occurs++
				if occurs == row.occurrence {
					if row.wantOld >= 0 {
						updateHoldCheck(t, os.Rename(member, saved))
					}
					updateHoldCheck(t, os.Rename(replacement, member))
				}
				return nil
			})
			changeErr := change()
			info, err := old.Stat()
			updateHoldCheck(t, err)
			if row.wantOld >= 0 && info.Size() != row.wantOld*int64(f.block) {
				t.Fatalf("effect changed the displaced member to %d bytes", info.Size())
			}
			got, err := os.Lstat(member)
			if err != nil || uint64(got.Size()) != size*f.block || os.SameFile(info, got) {
				t.Fatalf("effect changed or removed the replacement: %v", err)
			}
			if changeErr == nil || occurs != row.occurrence {
				t.Fatalf("effect credited a swapped member, err=%v, hook calls=%d", changeErr, occurs)
			}
			f.checkClosed(t)
			beforeUpdateReserveEffect = nil
			updateHoldCheck(t, os.Remove(member))
			if row.wantOld >= 0 {
				updateHoldCheck(t, os.Rename(saved, member))
			}
			f.fresh(t)
			if row.wantOld < 0 {
				if !f.hasReleased(f.checkDiskState(t), 1, 0) {
					t.Fatal("fresh holder did not observe the earlier unlink")
				}
				return
			}
			updateHoldCheck(t, change())
			f.checkDiskState(t)
		})
	}
	t.Run("settlement_link_survives_unlink", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		ctx := t.Context()
		updateHoldCheck(t, f.create(ctx))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
		member := filepath.Join(f.dir, "settlement-1")
		alias := filepath.Join(filepath.Dir(f.dir), "retained")
		updateReserveTestHook(t, func(stage string) error {
			if stage == "unlink-checked" {
				updateHoldCheck(t, os.Link(member, alias))
			}
			return nil
		})
		err := f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1)
		if _, nameErr := os.Lstat(member); !errors.Is(nameErr, os.ErrNotExist) {
			t.Fatalf("fixture did not unlink the settlement name: %v", nameErr)
		}
		if info, linkErr := os.Stat(alias); linkErr != nil || uint64(info.Size()) != 2*f.block {
			t.Fatalf("fixture did not retain the still-allocated settlement inode: %v", linkErr)
		}
		if err == nil {
			t.Fatal("effect credited space while another name kept the allocation")
		}
		f.checkClosed(t)
		beforeUpdateReserveEffect = nil
		updateHoldCheck(t, os.Rename(alias, member))
		f.fresh(t)
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
		if !f.hasReleased(f.checkDiskState(t), 1, 0) {
			t.Fatal("fresh holder did not release the now unshared piece")
		}
	})
	t.Run("settlement_allocation_changed_before_unlink", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		ctx := t.Context()
		updateHoldCheck(t, f.create(ctx))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, 3*f.block))
		member := filepath.Join(f.dir, "settlement-1")
		updateReserveTestHook(t, func(stage string) error {
			if stage == "unlink" {
				updateHoldCheck(t, os.Truncate(member, int64(f.block)))
			}
			return nil
		})
		err := f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, 2*f.block, 1)
		if info, statErr := os.Stat(member); err == nil || statErr != nil || uint64(info.Size()) != f.block {
			t.Fatalf("effect spent a settlement piece whose allocation changed: %v", err)
		}
		f.checkClosed(t)
		beforeUpdateReserveEffect = nil
		f.fresh(t)
		if got := f.read(t); got.files["settlement-1"] != f.block {
			t.Fatal("fresh holder did not measure the smaller allocation")
		}
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
	})
	t.Run("working_size_changed_after_truncate", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		ctx := t.Context()
		updateHoldCheck(t, f.create(ctx))
		updateReserveTestHook(t, func(stage string) error {
			if stage == "file-sync" {
				updateHoldCheck(t, os.Truncate(filepath.Join(f.dir, "working"), 0))
			}
			return nil
		})
		if err := f.store.shrinkUpdateReserve(ctx, f.key, f.block); err == nil {
			t.Fatal("effect credited a working file with the wrong final length")
		}
		f.checkClosed(t)
		beforeUpdateReserveEffect = nil
		f.fresh(t)
		if !f.hasReleased(f.checkDiskState(t), 0, 0) {
			t.Fatal("fresh holder did not observe the changed working size")
		}
	})
}

func clearUpdateReserveTestOperationExtents(t *testing.T, parent *os.File) {
	t.Helper()
	fd := int(parent.Fd())
	flags, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
	updateHoldCheck(t, err)
	if flags&drillExtentInodeFlag == 0 {
		t.Fatal("reserve fixture operation did not begin with extents enabled")
	}
	updateHoldCheck(t, unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(flags&^drillExtentInodeFlag)))
}

func TestUpdateReserveUnsupportedVolume(t *testing.T) {
	t.Run("operation_without_extents", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		parent, err := os.Open(filepath.Dir(f.dir))
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, parent.Close()) }()
		clearUpdateReserveTestOperationExtents(t, parent)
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

func TestUpdateReserveVolumeKinds(t *testing.T) {
	for _, row := range []struct {
		name string
		kind uint64
		want bool
	}{
		{"ext4", unix.EXT4_SUPER_MAGIC, true},
		{"xfs_withheld", unix.XFS_SUPER_MAGIC, false},
		{"btrfs", unix.BTRFS_SUPER_MAGIC, false},
		{"tmpfs", unix.TMPFS_MAGIC, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if updateReserveVolumeKind(row.kind) != row.want {
				t.Fatalf("filesystem admission want %t", row.want)
			}
		})
	}
}

func TestUpdateReserveXFSVolumeUnit(t *testing.T) {
	fd, err := unix.Open(t.TempDir(), unix.O_PATH|unix.O_CLOEXEC, 0)
	updateHoldCheck(t, err)
	dir := os.NewFile(uintptr(fd), "directory without ioctl access")
	t.Cleanup(func() { updateHoldCheck(t, dir.Close()) })
	const unit = 4096
	if got, err := updateReserveVolumeUnit(dir, unix.Statfs_t{Type: unix.XFS_SUPER_MAGIC, Frsize: unit}); got != unit || err != nil {
		t.Fatalf("XFS unit reading depends on the ext4 inode proof: %d, %v", got, err)
	}
	if got, err := updateReserveVolumeUnit(dir, unix.Statfs_t{Type: unix.EXT4_SUPER_MAGIC, Frsize: unit}); got != 0 || !errors.Is(err, errUpdateReserveUnsupported) {
		t.Fatalf("ext4 accepted a directory without a proved extent inode: %d, %v", got, err)
	}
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

// These proofs run on the same bounded loop fixtures for each filesystem. The
// XFS exhaustion rows exercise a proof build with XFS admission enabled.
func TestUpdateReserveNativeKinds(t *testing.T) {
	for _, kind := range []string{"ext4", "xfs"} {
		t.Run(kind, func(t *testing.T) {
			t.Run("landing", func(t *testing.T) {
				t.Setenv("TMPDIR", updateReserveTestLoopVolume(t, kind))
				TestUpdateLandNativeCuts(t)
			})
			t.Run("staging", func(t *testing.T) {
				point := updateReserveTestLoopVolume(t, kind)
				binary := filepath.Join(t.TempDir(), "trust-test")
				if err := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", binary, "./trust").Run(); err != nil {
					t.Fatalf("cannot build native staging proof: %v", err)
				}
				t.Setenv("TMPDIR", point)
				command := exec.CommandContext(t.Context(), binary, "-test.run=^TestUpdateStageNativeMoveBeforeSeal$", "-test.v")
				output, err := command.CombinedOutput()
				if err != nil || strings.Contains(string(output), "--- SKIP:") || !strings.Contains(string(output), "--- PASS: TestUpdateStageNativeMoveBeforeSeal") {
					t.Fatalf("native staging proof did not complete: %v", err)
				}
			})
			for _, resource := range []string{"blocks", "inodes"} {
				t.Run(resource, func(t *testing.T) {
					point := updateReserveTestLoopVolume(t, kind)
					if kind == "xfs" && !updateReserveXFSAdmitted {
						t.Skip("native reserve proofs require a scratch build with XFS admission enabled")
					}
					updateReserveTestNativeShortage(t, point, resource)
				})
			}
		})
	}
}

func updateReserveTestNativeShortage(t *testing.T, point, resource string) {
	t.Helper()
	const working, piece = 3, 8
	f := newUpdateReserveTestFixtureWithLayout(t, updateReserveTestStoreOnVolume(t, point), working, piece)
	ctx := t.Context()
	updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, f.block, working*f.block, piece*updateReserveTestPieces*f.block))
	updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, working*f.block))
	updateReserveTestFillResource(t, point, resource)
	name := filepath.Join(filepath.Dir(f.dir), "settlement-proof.json")
	data := []byte(`{"settled":true}`)
	if err := f.store.writeUpdateStoreRecord(ctx, name, nil, data); err == nil {
		t.Fatalf("%s exhaustion still admitted a record before release", resource)
	}
	f.fresh(t)
	updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, piece*f.block, 1))
	updateHoldCheck(t, f.store.writeUpdateStoreRecord(ctx, name, nil, data))
	got, err := readUpdateStoreBytes(ctx, name)
	if err != nil || string(got) != string(data) {
		t.Fatalf("after releasing one piece, durable store record did not read back: %v", err)
	}
	seen := f.checkDiskState(t)
	if _, present := seen.files["settlement-1"]; present || len(seen.files) != updateReserveTestPieces {
		t.Fatal("usable settlement did not consume exactly one piece")
	}
}

func updateReserveTestFillResource(t *testing.T, point, resource string) {
	t.Helper()
	var volume unix.Statfs_t
	var stat unix.Stat_t
	updateHoldCheck(t, unix.Statfs(point, &volume))
	updateHoldCheck(t, unix.Stat(point, &stat))
	var parent unix.Stat_t
	updateHoldCheck(t, unix.Stat(filepath.Dir(point), &parent))
	if stat.Dev == parent.Dev || volume.Frsize != 4096 || volume.Blocks > (320<<20)/4096 {
		t.Fatal("exhaustion fixture must live on a bounded loop volume")
	}
	fill := filepath.Join(point, "fill")
	updateHoldCheck(t, os.Mkdir(fill, 0o700))
	if resource == "inodes" {
		for i := 0; i < 8192; i++ {
			err := os.WriteFile(filepath.Join(fill, strconv.Itoa(i)), nil, 0o600)
			if errors.Is(err, unix.ENOSPC) {
				updateHoldCheck(t, unix.Statfs(point, &volume))
				if volume.Bavail <= 8 {
					t.Fatal("inode exhaustion also exhausted the blocks")
				}
				return
			}
			updateHoldCheck(t, err)
		}
		t.Fatal("bounded inode fixture never exhausted")
	}
	f, err := os.OpenFile(filepath.Join(fill, "blocks"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, f.Close()) }()
	for offset, size := int64(0), int64(256*4096); offset <= 320<<20 && size >= 4096; {
		err := unix.Fallocate(int(f.Fd()), 0, offset, size)
		if errors.Is(err, unix.ENOSPC) {
			size /= 2
			continue
		}
		updateHoldCheck(t, err)
		offset += size
	}
	updateHoldCheck(t, f.Sync())
	updateHoldCheck(t, unix.Statfs(point, &volume))
	if volume.Bavail > 8 || volume.Ffree <= 1 {
		t.Fatal("block exhaustion fixture did not leave only the blocks exhausted")
	}
}

func TestUpdateReserveExhaustion(t *testing.T) {
	t.Run("injected", func(t *testing.T) {
		f := newUpdateReserveTestFixtureWithLayout(t, newUpdateStoreFixture(t), 3, 1)
		updateHoldCheck(t, f.store.createUpdateReserve(t.Context(), f.key, f.block, 3*f.block, f.block))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		previousSync := syncFile
		t.Cleanup(func() { syncFile = previousSync })
		writes, synced := 0, 0
		var settlement string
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
		updateReservePublishAfterRelease(t, f, "", func(name string) {
			settlement = filepath.Join(f.dir, name)
		})
		if writes != 2*updateReserveTestPieces || synced != updateReserveTestPieces {
			t.Fatalf("store record write attempts = %d, synced = %d: want %d, %d", writes, synced, 2*updateReserveTestPieces, updateReserveTestPieces)
		}
	})
	t.Run("native", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("native reserve exhaustion requires a nonroot update store owner")
		}
		point := updateReserveTestVolume(t)
		f := newUpdateReserveTestFixtureWithLayout(t, updateReserveTestStoreOnVolume(t, point), 3, 1)
		updateHoldCheck(t, f.store.createUpdateReserve(t.Context(), f.key, f.block, 3*f.block, f.block))
		updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
		updateReserveTestFill(t, point)
		updateReservePublishAfterRelease(t, f, point, func(string) {})
	})
}

func updateReservePublishAfterRelease(t *testing.T, f updateReserveTestFixture, point string, before func(string)) {
	t.Helper()
	ctx := t.Context()
	data := []byte(`{"settled":true}`)
	for i, name := range updateReserveTestNames[:updateReserveTestPieces] {
		before(name)
		path := filepath.Join(filepath.Dir(f.dir), fmt.Sprintf("settlement-proof-%d.json", i+1))
		if point != "" {
			updateReserveTestFree(t, point, 0, 0)
		}
		if err := f.store.writeUpdateStoreRecord(ctx, path, nil, data); err == nil {
			t.Fatalf("test volume admitted durable store record %d before release", i+1)
		}
		updateHoldCheck(t, f.store.hold.Close())
		f.store = openUpdateStoreFixture(t, f.store.cell)
		updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, f.block, 1))
		if point != "" {
			updateReserveTestFree(t, point, 1, 1)
		}
		updateHoldCheck(t, f.store.writeUpdateStoreRecord(ctx, path, nil, data))
		got, err := readUpdateStoreBytes(ctx, path)
		if err != nil || string(got) != string(data) {
			t.Fatalf("after releasing piece %d, durable store record did not read back", i+1)
		}
		seen := f.checkDiskState(t)
		if len(seen.files) != updateReserveTestPieces-i || seen.files["working"] != 0 {
			t.Fatalf("durable write %d used more than one settlement piece", i+1)
		}
		if _, exists := seen.files[name]; exists {
			t.Fatalf("release %d did not remove its settlement piece", i+1)
		}
	}
	if point != "" {
		updateReserveTestFree(t, point, 0, 0)
	}
}

func TestUpdateReserveExactFit(t *testing.T) {
	t.Run("accounted", func(t *testing.T) {
		f := newUpdateReserveTestFixtureWithLayout(t, newUpdateStoreFixture(t), 3, 1)
		updateReserveAssertExactFit(t, f, "")
	})
	t.Run("native", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("native reserve exhaustion requires a nonroot update store owner")
		}
		point := updateReserveTestVolume(t)
		f := newUpdateReserveTestFixtureWithLayout(t, updateReserveTestStoreOnVolume(t, point), 3, 1)
		updateReserveAssertExactFit(t, f, point)
	})
}

func updateReserveAssertExactFit(t *testing.T, f updateReserveTestFixture, point string) {
	t.Helper()
	working := 3 * f.block
	settlement := updateReserveTestPieces*f.block - 1
	layout, reason := update.ReserveAllocation(working, settlement, f.block)
	if reason != update.BudgetFits || layout.Blocks != updateReserveTestPieces+5 || layout.Names != updateReserveTestPieces+3 {
		t.Fatalf("round-up must include the working file, one block per piece, the record and the directory: allocation=%+v, reason=%v", layout, reason)
	}
	if point != "" {
		updateReserveTestFillTo(t, point, layout.Blocks, layout.Names)
	}
	if err := f.store.createUpdateReserve(t.Context(), f.key, f.block, working, settlement); err != nil {
		t.Fatalf("creation refused the exact-fit layout: %v", err)
	}
	got := f.read(t)
	if got.phase != updateReserveComplete || got.record.Pieces != updateReserveTestPieces || len(got.files) != updateReserveTestPieces+1 {
		t.Fatalf("exact-fit reserve is incomplete: phase=%v pieces=%d names=%d", got.phase, got.record.Pieces, len(got.files))
	}
	for _, name := range updateReserveTestNames[:updateReserveTestPieces] {
		if got.files[name] != f.block {
			t.Fatalf("exact-fit settlement piece must occupy one block, got %d bytes", got.files[name])
		}
	}
	if got.files["working"] != working {
		t.Fatal("exact-fit reserve has the wrong working size")
	}
	entries, err := os.ReadDir(f.dir)
	updateHoldCheck(t, err)
	names := []string{f.dir}
	for _, entry := range entries {
		names = append(names, filepath.Join(f.dir, entry.Name()))
	}
	var usedBytes uint64
	for _, name := range names {
		var st unix.Stat_t
		updateHoldCheck(t, unix.Lstat(name, &st))
		usedBytes += uint64(st.Blocks) * 512
	}
	if uint64(len(names)) != layout.Names || usedBytes != layout.Blocks*f.block {
		t.Fatalf("creation consumed %d bytes and %d names, budget allowed %d bytes and %d names", usedBytes, len(names), layout.Blocks*f.block, layout.Names)
	}
	if point != "" {
		updateReserveTestFree(t, point, 0, 0)
	}
}
