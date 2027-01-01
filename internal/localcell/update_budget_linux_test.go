package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func TestUpdateBudgetPreparationWidths(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	c, err := New(Config{Root: filepath.Join(testPrivateRoot(t), "cell<&\"")})
	updateHoldCheck(t, err)
	for _, name := range []string{".", "run", "journal"} {
		updateHoldCheck(t, os.Mkdir(c.path(name), 0o700))
	}
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile} {
		updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
	}
	writeUpdateStoreFixtureOwner(t, c, "budget-installation")
	s := openUpdateStoreFixture(t, c)
	seedUpdateStoreCounter(t, s, updateCounter{s.scope, math.MaxInt - 1})
	issued := updateStorePreparationFixture(t, &s)
	issued.Fence.Since = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	issued.Witness = update.PreparationWitness{
		BootID:        issued.Witness.BootID,
		StartIdentity: issued.Witness.BootID + "-18446744073709551615",
		PID:           math.MaxInt,
	}
	issued.Barrier.Observer = issued.Witness
	const blockSize = 4096
	issued.plan.ReservedBytes = math.MaxInt64 &^ (blockSize - 1)
	issued.plan.ReserveBlockSize = blockSize
	issued.plan.SettlementBytes = math.MaxUint64 &^ (blockSize*32 - 1)
	issued.journal = makeUpdatePlanJournal(&issued.plan, issued.updatePreparation, updatePlanJournalMaxBytes)
	bindUpdatePlanFixture(t, &issued.updatePreparation, issued.plan, issued.journal)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), issued))

	prospective := issued
	prospective.Initial.Counter, prospective.Fence.Generation = 2, 2
	prospective.OperationID, prospective.Fence.OperationID = "", ""
	prospective.Fence.Since = time.Time{}
	prospective.Witness.StartIdentity, prospective.Witness.PID = "", 0
	prospective.plan.JournalDigest = ""
	prospective.plan.OperationDigest, prospective.plan.Custody, prospective.BindingPlan = "", "", ""
	estimated, sizes, err := s.estimateUpdatePreparationRecordBytes(prospective, blockSize)
	updateHoldCheck(t, err)
	if len(sizes) != len(updatePreparationNames) {
		t.Fatal("the estimate must include all three protected publications")
	}
	estimatedPlan, err := json.Marshal(estimated.plan)
	updateHoldCheck(t, err)
	if estimated.BindingPlan != update.Digest(estimatedPlan) || estimated.plan.Custody != updatePlanFixtureCustody(estimated.updatePreparation) ||
		estimated.plan.OperationDigest != updatePlanOperationDigest(estimated.Initial.Scope, estimated.OperationID) {
		t.Fatal("the estimate is missing a dependent digest")
	}
	dir := s.cell.path("journal", "updates", issued.OperationID)
	expectedPreparation, err := json.Marshal(issued.updatePreparation)
	updateHoldCheck(t, err)
	expectedPlan, err := json.Marshal(issued.plan)
	updateHoldCheck(t, err)
	if !bytes.Contains(expectedPreparation, []byte("\\u003c\\u0026\\\"")) {
		t.Fatal("fixture did not exercise path escaping")
	}
	for i, expected := range [3][]byte{issued.journal, expectedPlan, expectedPreparation} {
		raw, err := readUpdateStoreBytes(t.Context(), filepath.Join(dir, updatePreparationNames[i]))
		updateHoldCheck(t, err)
		if !bytes.Equal(raw, expected) || uint64(len(raw)) != *sizes[i] {
			t.Fatalf("protected publication %d did not match its estimate and independent encoding", i)
		}
	}
	short := issued.updatePreparation
	short.OperationID = short.OperationID[:len(short.OperationID)-1]
	short.Fence.OperationID = short.OperationID
	if !validUpdateOperationID(short.OperationID) {
		t.Fatal("the shorter nonce is a valid control")
	}
	shortPlan := issued.plan
	shortPlan.OperationDigest = updatePlanOperationDigest(short.Initial.Scope, short.OperationID)
	shortPlan.Custody = update.CustodyIdentifier(short.Initial.Scope.InstallationID, short.OperationID, uint64(short.Initial.Counter), short.SourceInventory)
	bindUpdatePlanFixture(t, &short, shortPlan, issued.journal)
	shortRaw, err := s.updatePreparationBytes(short)
	updateHoldCheck(t, err)
	// The operation appears in the preparation and its fence.
	limit := uint64(len(expectedPreparation)) - 1
	if uint64(len(shortRaw))+2 != *sizes[2] || uint64(len(shortRaw)) > limit || *sizes[2] <= limit {
		t.Fatal("the shortened nonce did not change which side of the record boundary the estimate falls on")
	}
}

func TestUpdateBudgetPreparationInvalid(t *testing.T) {
	s := newUpdatePlanTestStore(t)
	input := updateStorePreparationFixture(t, s)
	for _, row := range []struct {
		name   string
		change func(*updatePreparationInput)
	}{
		{"journal_missing", func(p *updatePreparationInput) { p.journal = nil }},
		{"journal_over_limit", func(p *updatePreparationInput) {
			p.journal = makeUpdatePlanJournal(&p.plan, p.updatePreparation, updatePlanJournalMaxBytes+1)
		}},
		{"plan", func(p *updatePreparationInput) { p.plan.SpaceReservation = "" }},
		{"preparation", func(p *updatePreparationInput) { p.Data = p.Initial.Data }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed)
			if _, sizes, err := s.estimateUpdatePreparationRecordBytes(changed, 4096); err != errUpdateStoreRecord || sizes != nil {
				t.Fatal("an invalid protected publication supplied record amounts")
			}
		})
	}
}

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

func updateRecordBudgetTestInput(t *testing.T) (updatePreparation, updatePlan, []byte) {
	t.Helper()
	const operation = "update_aaaaaaaaaaaaaaaa"
	at := time.Date(9999, time.December, 31, 23, 59, 59, 999999999, time.UTC)
	prep := updatePreparation{
		Initial: updateRetainedReference{
			Scope:   updateStoreScope{InstallationID: "installation", Root: "/quoted/<&\"", UID: "1000"},
			Counter: math.MaxInt, Lineage: "lineage", Data: "previous-data",
		},
		OperationID: operation, SourceInventory: strings.Repeat("a", 64), SourceSystem: "18446744073709551615",
		Generation: "stable-1-0000000000000000", Data: "candidate-data",
		Fence: maintenanceFence{Generation: math.MaxInt, OperationID: operation, Since: at},
		Witness: update.PreparationWitness{
			BootID: "linux-00000000-0000-0000-0000-000000000000", PID: math.MaxInt,
			StartIdentity: "linux-00000000-0000-0000-0000-000000000000-18446744073709551615",
		},
	}
	plan := updatePlan{IntentID: "intent", Custody: strings.Repeat("b", 64), SourceGeneration: "stable-2-0000000000000000"}
	manifest := updateManifestTestOriginal(prep.Initial.Scope.InstallationID)
	raw, err := json.Marshal(manifest)
	updateHoldCheck(t, err)
	return prep, plan, raw
}

func TestUpdateRecordBudgetSettlement(t *testing.T) {
	prep, plan, raw := updateRecordBudgetTestInput(t)
	const block = 4096
	for _, tc := range []struct {
		name          string
		virgin, first bool
		segment       uint64
		forward       updateRecordBudgetUse
		settlement    uint64
	}{
		{"first_landing", true, true, 1 << 20, updateRecordBudgetUse{1571, 21}, 2569 * block},
		{"first_landing_after_spend", false, true, 16 << 20, updateRecordBudgetUse{9251, 21}, 9251 * block},
		{"replacement", false, false, 16 << 20, updateRecordBudgetUse{9250, 20}, 9250 * block},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, use, settlement, ok := measureUpdateRecordBudget(prep, plan, raw, block, tc.segment, tc.virgin, tc.first, updateCapacityUsage{}, updateCapacityUsage{})
			if !ok {
				t.Fatal("record measurements unknown")
			}
			for _, row := range rows {
				if row.bytes > row.limit {
					t.Errorf("%s encoded width %d exceeds %d", row.name, row.bytes, row.limit)
				}
			}
			if use[1] != tc.forward || use[2] != (updateRecordBudgetUse{2569, 11}) {
				t.Fatalf("settlement forward %+v abort %+v, want forward %+v abort {2569 11}", use[1], use[2], tc.forward)
			}
			if use[1].names > update.ReservePieces || use[2].names > update.ReservePieces || settlement != tc.settlement {
				t.Fatalf("settlement bytes %d, want %d within the funded names", settlement, tc.settlement)
			}
		})
	}
}

func TestUpdateRecordBudgetCanonicalTicketAndReplacement(t *testing.T) {
	prep, plan, raw := updateRecordBudgetTestInput(t)
	rows, _, _, ok := measureUpdateRecordBudget(prep, plan, raw, 4096, 16<<20, false, true, updateCapacityUsage{}, updateCapacityUsage{})
	if !ok {
		t.Fatal("record measurements unknown")
	}
	version := strings.Repeat("&", 1024)
	target := update.ManifestTuple{
		PostgreSQLVersion: version, ServerVersion: version, WorkerVersion: version, LastVerifiedSchemaVersion: math.MaxInt,
	}
	ticket := update.MoveTicket{
		Version: 1, Generation: prep.Initial.Counter, OperationID: prep.OperationID, InstallationID: prep.Initial.Scope.InstallationID,
		Root: prep.Initial.Scope.Root, Lineage: prep.Initial.Lineage, OldData: prep.Initial.Data, NewData: prep.Data,
		OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
		OldState: update.MoveSourceExact, OldControl: strings.Repeat("c", 64), OldInventory: strings.Repeat("d", 64),
		NewInventory: strings.Repeat("e", 64), Witness: strings.Repeat("f", 64), Target: target,
	}
	ticket.Final.Attempt, ticket.Final.Digest = "attempt_bbbbbbbbbbbbbbbb", strings.Repeat("e", 64)
	canonical, err := ticket.Canonical()
	updateHoldCheck(t, err)
	replacement, err := updateManifestBytes(raw, target)
	updateHoldCheck(t, err)
	want := map[string]uint64{"move ticket": uint64(len(canonical)), "serial manifest, reference, binding and entry replacement": uint64(len(replacement))}
	for _, row := range rows {
		if length, exists := want[row.name]; exists {
			if row.bytes != length || row.copies[1] != 1 {
				t.Errorf("%s width %d copies %d, want %d once", row.name, row.bytes, row.copies[1], length)
			}
			delete(want, row.name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing writer rows %v", want)
	}
}

func TestUpdateRecordBudgetStageAmounts(t *testing.T) {
	prep, plan, raw := updateRecordBudgetTestInput(t)
	const block, segment = 4096, 1 << 20
	measure := func(m, tree updateCapacityUsage) [3]updateRecordBudgetUse {
		t.Helper()
		_, use, _, ok := measureUpdateRecordBudget(prep, plan, raw, block, segment, false, true, m, tree)
		if !ok {
			t.Fatal("record measurements unknown")
		}
		return use
	}
	base := measure(updateCapacityUsage{}, updateCapacityUsage{})
	got := measure(updateCapacityUsage{copyBytes: 3 * block, occupiedBytes: 81 * block, inodes: 2},
		updateCapacityUsage{copyBytes: 4 * block, occupiedBytes: 94 * block, inodes: 6})
	want := base
	want[0].blocks += 7
	want[0].names += 8
	if got != want {
		t.Fatalf("additional generation charges = %+v, want %+v from measured amounts", got, want)
	}
	plan.TargetStaged = true
	got = measure(updateCapacityUsage{}, updateCapacityUsage{})
	if got[0].names+5 != base[0].names || got[1] != base[1] || got[2] != base[2] {
		t.Fatalf("pre-staging changed counts %+v from %+v", got, base)
	}
	for _, stage := range []updateCapacityUsage{{copyBytes: block + 1}, {inodes: math.MaxUint64}} {
		if _, _, _, ok := measureUpdateRecordBudget(prep, plan, raw, block, segment, false, true, stage, updateCapacityUsage{}); ok {
			t.Error("invalid measured generation allocation accepted")
		}
	}
}

func TestUpdateRecordBudgetVirginCounter(t *testing.T) {
	prep, plan, raw := updateRecordBudgetTestInput(t)
	const block, segment = 4096, 16 << 20
	_, afterSpend, _, ok := measureUpdateRecordBudget(prep, plan, raw, block, segment, false, true, updateCapacityUsage{}, updateCapacityUsage{})
	if !ok {
		t.Fatal("first reference after a spend was refused")
	}
	_, virgin, _, ok := measureUpdateRecordBudget(prep, plan, raw, block, segment, true, true, updateCapacityUsage{}, updateCapacityUsage{})
	afterSpend[0].blocks += 2
	afterSpend[0].names += 2
	if !ok || virgin != afterSpend {
		t.Fatalf("virgin counter room %+v, want %+v for directory and simultaneous counter files", virgin, afterSpend)
	}
}
