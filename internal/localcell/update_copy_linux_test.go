//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// The owner opts in on a native host. Ordinary package runs never call initdb.
func TestUpdateCopyNativePostgres(t *testing.T) {
	binaries := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "postgres", "pg_controldata", "initdb", "pg_ctl", "psql")
	c, m := unitCell(t)
	c.cfg.Binaries.PostgresDir = binaries
	c.cfg.Timeout = 15 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	pg := c.path("pg")
	if updateColdNativeCommand(ctx, c, "initdb", "--no-locale", "--encoding=UTF8", "--auth=trust", "--username=postgres", "-D", pg) != nil {
		t.Fatal("cannot initialize the native cold-copy fixture")
	}
	updateHoldCheck(t, c.configurePostgres(m))
	socket := t.TempDir()
	stopSource := startUpdateCopyNative(ctx, t, c, pg, socket, "source")
	updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "CREATE TABLE cold_copy_proof (v int); INSERT INTO cold_copy_proof VALUES (41);")
	stopSource()

	// Backdate access times, so an unguarded read is visible on relatime filesystems.
	// The product walk refuses a member whose change time moves while it is open.
	updateHoldCheck(t, filepath.WalkDir(pg, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(name)
		if err != nil {
			return err
		}
		return os.Chtimes(name, time.Unix(2, 0), info.ModTime())
	}))
	before := snapshotUpdateCopyNative(ctx, t, c)

	f := newUpdateCopyTestFixture(t, c, 96<<20)
	updateHoldCheck(t, f.store.copyUpdateCold(ctx, f.key, f.witness))
	state, err := f.store.readUpdateCopy(ctx, f.key, f.witness)
	updateHoldCheck(t, err)
	if state.phase != updateCopyComplete {
		t.Fatal("the private PostgreSQL copy did not have a complete inventory")
	}
	digest, err := f.store.publishUpdateCopyWitness(ctx, f.key, f.witness)
	updateHoldCheck(t, err)
	if !update.ValidDigest(digest) {
		t.Fatal("the stopped PostgreSQL copy has no witness digest")
	}
	f.expect(t, updateCopyWitnessed)
	updateHoldCheck(t, f.store.verifyUpdateCopyBytes(ctx, f.key, f.witness))
	copiedPG := filepath.Join(f.copyDir, "pg")
	stopCopy := startUpdateCopyNative(ctx, t, c, copiedPG, socket, "copy")
	got := updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "UPDATE cold_copy_proof SET v = v + 1 RETURNING v::text || '|' || current_setting('data_directory');")
	if got != "42|"+copiedPG {
		t.Fatal("the private postmaster did not return the copied relation and private PGDATA")
	}
	stopCopy()
	updateHoldCheck(t, f.store.verifyUpdateSourceBytes(ctx, f.key, f.witness))

	if !maps.Equal(before, snapshotUpdateCopyNative(ctx, t, c)) {
		t.Fatal("copying and running the private postmaster changed the source bytes, identities, or timestamps")
	}
}

func startUpdateCopyNative(ctx context.Context, t *testing.T, c *Cell, pg, socket, fixture string) func() {
	t.Helper()
	stop := func(mode string) error {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return updateColdNativeCommand(cleanup, c, "pg_ctl", "stop", "-D", pg, "-m", mode, "-w", "-t", "12")
	}
	t.Cleanup(func() {
		_, err := os.Lstat(filepath.Join(pg, "postmaster.pid"))
		if !errors.Is(err, os.ErrNotExist) && stop("immediate") != nil {
			t.Error("cannot stop the native cold-copy fixture")
		}
	})
	// pg_ctl passes -o through a shell. Quote the private socket path as a
	// single word and disable TCP even though the copied config enables it.
	options := "-c listen_addresses='' -k '" + strings.ReplaceAll(socket, "'", "'\\''") + "'"
	if updateColdNativeCommand(ctx, c, "pg_ctl", "start", "-D", pg, "-l", c.path("logs", fixture+".log"), "-o", options, "-w", "-t", "20") != nil {
		t.Fatal("cannot start the native cold-copy fixture")
	}
	return func() {
		if stop("fast") != nil {
			t.Fatal("cannot cleanly stop the native cold-copy fixture")
		}
	}
}

func updateCopyNativeSQL(ctx context.Context, t *testing.T, c *Cell, socket string, port int, query string) string {
	t.Helper()
	cmd, err := c.command(ctx, filepath.Join(c.cfg.Binaries.PostgresDir, "psql"), "-X", "-w", "-Atq", "-v", "ON_ERROR_STOP=1",
		"-h", socket, "-p", strconv.Itoa(port), "-U", "postgres", "-d", "template1", "-c", query)
	updateHoldCheck(t, err)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("the native cold-copy SQL did not complete")
	}
	return strings.TrimSpace(string(out))
}

type updateCopyNativeMember struct {
	stat   syscall.Stat_t
	digest [sha256.Size]byte
}

func snapshotUpdateCopyNative(ctx context.Context, t *testing.T, c *Cell) map[string]updateCopyNativeMember {
	t.Helper()
	snapshot := make(map[string]updateCopyNativeMember)
	updateHoldCheck(t, walkUpdateColdPG(ctx, c.cfg.Root, syscall.Fstat, func(f *os.File, stat *syscall.Stat_t) error {
		item := updateCopyNativeMember{stat: *stat}
		if stat.Mode&syscall.S_IFMT == syscall.S_IFREG {
			digest, _, err := checkpointHash(f)
			if err != nil {
				return err
			}
			item.digest = digest
		}
		snapshot[f.Name()] = item
		return nil
	}, nil))
	return snapshot
}

const updateCopyTestRelation = "pg/base/100"

func TestUpdateColdAdmission(t *testing.T) {
	editManifest := func(edit func(*Manifest)) func(*testing.T, *Cell, *Manifest) {
		return func(t *testing.T, c *Cell, m *Manifest) {
			t.Helper()
			edit(m)
			updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
		}
	}
	credential := func(t *testing.T, c *Cell, purpose credentialPurpose) string {
		t.Helper()
		name, err := c.credentialPath(purpose)
		updateHoldCheck(t, err)
		return name
	}
	for _, row := range []struct {
		name   string
		want   string
		change func(*testing.T, *Cell, *Manifest)
	}{
		{"not_installed", "update_manifest_installed", editManifest(func(m *Manifest) { m.Installed = false })},
		{"cleanup_open", "update_manifest_cleanup", editManifest(func(m *Manifest) {
			m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: time.Now().UTC()}
		})},
		{"removal_retained", "update_manifest_removal_retained", editManifest(func(m *Manifest) { m.RemovalRetained = true })},
		{"no_principal_layout", "update_manifest_principal_layout_version", editManifest(func(m *Manifest) {
			m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
		})},
		{"no_account", "update_manifest_account_id", editManifest(func(m *Manifest) { m.AccountID = "" })},
		{"schema_zero", "update_manifest_last_verified_schema_version", editManifest(func(m *Manifest) { m.LastVerifiedSchemaVersion = 0 })},
		{"manifest_duplicate_key", "update_manifest_member", func(t *testing.T, c *Cell, _ *Manifest) {
			path := c.path("manifest.json")
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			duplicate := bytes.Replace(raw, []byte(`"installed": true`), []byte(`"installed": true, "installed": true`), 1)
			if bytes.Equal(raw, duplicate) {
				t.Fatal("could not introduce a duplicate manifest member")
			}
			updateHoldCheck(t, os.WriteFile(path, duplicate, 0o600))
		}},
		{"bootstrap_missing", "local cell password file is unavailable or not private", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Remove(credential(t, c, credentialBootstrap)))
		}},
		{"bootstrap_malformed", "local cell password file is invalid", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointWrite(t, c, "run/postgres.password", "short")
		}},
		{"credential_missing", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Remove(credential(t, c, credentialWorker)))
		}},
		{"credential_malformed", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.WriteFile(credential(t, c, credentialWorker), []byte(strings.Repeat("!", 43)+"\n"), 0o600))
		}},
		{"credential_duplicate", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			for _, purpose := range []credentialPurpose{credentialServer, credentialWorker} {
				updateHoldCheck(t, os.WriteFile(credential(t, c, purpose), []byte(strings.Repeat("A", 43)+"\n"), 0o600))
			}
		}},
		{"credential_seventh", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointWrite(t, c, "run/credentials/extra", "extra")
		}},
		{"recovery_boundary", "local_checkpoint_state_unsupported", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointWrite(t, c, "recovery", "synthetic file at the recovery name")
		}},
		{"checkpoint_incomplete", "local_checkpoint_incomplete", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, locklessTarget, locklessTarget)
			checkpointPlant(t, c, locklessAbsent, "")
		}},
		{"checkpoint_unknown", "local_checkpoint_state_unsupported", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, "unknown", "")
		}},
		{"checkpoint_limit", "local_checkpoint_limit_reached", func(t *testing.T, c *Cell, _ *Manifest) {
			created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			checkpointPlantAt(t, c, locklessTarget, created.Add(time.Hour))
			checkpointPlantAt(t, c, locklessAbsent, created)
		}},
		{"one_checkpoint", "", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, locklessTarget, locklessTarget)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, m := unitCell(t)
			m.AccountID, m.LastVerifiedSchemaVersion = "acc_aaaaaaaaaaaaaaaa", 100
			m.PrincipalLayoutVersion, m.PrincipalRoles = PrincipalLayoutVersion, installerRoleNames()
			updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
			updateHoldCheck(t, c.makePassword())
			updateHoldCheck(t, c.makePrincipalPasswords(t.Context(), m))
			writeUpdateBarrierPG(t, c)
			source, _ := holdUpdateColdSource(t, c)
			source.installationID = m.InstallationID
			updateHoldCheck(t, os.MkdirAll(c.path("service"), 0o700))
			updateHoldCheck(t, writeAtomic(c.path("service", "boot.json"), serviceBootRecord{source.installationID, updateStoppedEarlierBoot}, nil))
			observation, err := source.observeUpdateCold(t.Context(), nil)
			updateHoldCheck(t, err)

			row.change(t, c, m)
			before := updateHoldTree(t, c)
			proc := newCensusFake()
			proc.namespace = "nested"
			reachedBoot := false
			witness, err := observation.syncUpdateColdWith(t.Context(), c.processSurvey(proc), func() (string, error) {
				reachedBoot = true
				return serviceBootID()
			}, true)
			updateHoldUnchanged(t, c, before)
			if row.want == "" {
				if err != nil || !reachedBoot || witness.plan == nil {
					t.Fatal("one complete checkpoint prevented cold admission")
				}
				return
			}
			if !checkpointSameError(err, row.want) || reachedBoot || witness.plan != nil {
				t.Fatal("admission did not give the expected refusal before the barrier")
			}
			reasons := map[string]string{"recovery_boundary": "boundary_not_private", "checkpoint_unknown": "unknown_entries"}
			if reason := reasons[row.name]; reason != "" && ClassifyCheckpointFailure(err).Reason != reason {
				t.Fatal("admission did not identify the expected recovery refusal")
			}
			object := map[string]string{"checkpoint_incomplete": locklessAbsent, "checkpoint_limit": locklessAbsent}[row.name]
			var refusal *update.Refusal
			if errors.As(err, &refusal) != (object != "") || refusal != nil &&
				(refusal.Token != update.ResultRefused || refusal.Reason != update.ReasonCellDiffers || refusal.Object != object) {
				t.Fatalf("admission gave the refusal %#v, want the checkpoint %q named", refusal, object)
			}
		})
	}
}

// checkpointPlantAt plants a complete checkpoint whose witness has this time.
func checkpointPlantAt(t *testing.T, c *Cell, checkpointID string, created time.Time) {
	t.Helper()
	witness := checkpointWitness{Format: 1, CheckpointID: checkpointID, InstallationID: "lc_test", CreatedAt: created, Bytes: 26}
	updateHoldCheck(t, writeAtomic(filepath.Join(checkpointPlant(t, c, checkpointID, ""), checkpointWitnessName), witness, nil))
}

// The second listing only gives the name. Without it the first refusal stays.
func TestUpdateColdAdmissionSecondListing(t *testing.T) {
	for _, name := range []string{"fails", "completed"} {
		t.Run(name, func(t *testing.T) {
			c, m := unitCell(t)
			m.AccountID, m.LastVerifiedSchemaVersion = "acc_aaaaaaaaaaaaaaaa", 100
			m.PrincipalLayoutVersion, m.PrincipalRoles = PrincipalLayoutVersion, installerRoleNames()
			updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
			updateHoldCheck(t, c.makePassword())
			updateHoldCheck(t, c.makePrincipalPasswords(t.Context(), m))
			dir, listings := checkpointPlant(t, c, locklessTarget, ""), 0
			c.checkpointTest = &checkpointOperations{beforeStep: func(step, _ string) {
				if step != "listed" {
					return
				}
				if listings++; listings != 2 {
					return
				}
				if name == "fails" {
					updateHoldCheck(t, os.Rename(dir, c.path("moved")))
				} else {
					checkpointPlant(t, c, locklessTarget, locklessTarget)
				}
			}}
			err := updateColdSource{cell: c}.admitUpdateSource(t.Context())
			var refusal *update.Refusal
			if !checkpointSameError(err, "local_checkpoint_incomplete") || errors.As(err, &refusal) || listings != 2 {
				t.Fatalf("admission gave %v after %d listings, want the first refusal without a name after two", err, listings)
			}
		})
	}
}

type updateCopyTestFixture struct {
	store   updateStore
	key     updateTxnKey
	witness updateColdWitness
	host    *lockfile.Guard
	copyDir string
	block   uint64
}

func newUpdateCopyTestFixture(t *testing.T, cell *Cell, working uint64, edit ...func(*updatePreparationInput)) updateCopyTestFixture {
	t.Helper()
	return newUpdateCopyTestFixtureWithLayout(t, cell, func(f updateCopyTestFixture) (uint64, uint64) {
		return working, 8 * f.block
	}, edit...)
}

func newUpdateCopyTestFixtureWithLayout(t *testing.T, cell *Cell, room func(updateCopyTestFixture) (working, settlement uint64), edit ...func(*updatePreparationInput)) updateCopyTestFixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a private update store requires a nonroot owner")
	}
	if cell == nil {
		cell, _ = unitCell(t)
		writeUpdateBarrierPG(t, cell)
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	const installation = "copy-installation"
	writeUpdateStoreFixtureOwner(t, cell, installation)
	manifest, err := readManifest(t.Context(), cell.cfg.Root)
	updateHoldCheck(t, err)
	updateHoldCheck(t, cell.makePassword())
	updateHoldCheck(t, cell.makePrincipalPasswords(t.Context(), manifest))
	source, host := holdUpdateColdSource(t, cell)
	source.installationID = installation
	store := heldUpdateStoreFixture(t, cell, source.hold.(*UpdateHold))
	prep := updateStorePreparationFixture(t, &store)
	updateHoldCheck(t, os.MkdirAll(cell.path("service"), 0o700))
	updateHoldCheck(t, writeAtomic(cell.path("service", "boot.json"), serviceBootRecord{installation, updateStoppedEarlierBoot}, nil))
	cold, err := source.observeUpdateCold(t.Context(), nil)
	updateHoldCheck(t, err)
	proc := newCensusFake()
	proc.namespace = "nested"
	witness, err := cold.syncUpdateColdWith(t.Context(), cell.processSurvey(proc), func() (string, error) {
		return prep.Barrier.BootID, nil
	}, true)
	updateHoldCheck(t, err)
	prep.Barrier = witness.barrier
	prep.SourceInventory = witness.barrier.SourceDigest
	prep.SourceSystem = witness.initial.pg.control.system
	prep.plan.Custody = update.CustodyIdentifier(installation, prep.OperationID, uint64(prep.Initial.Counter), prep.SourceInventory)
	for _, change := range edit {
		change(&prep)
	}
	key := updateTxnKey{installation: installation, operation: prep.OperationID, generation: prep.Initial.Counter}
	copyDir := cell.path("journal", "updates", key.operation, "copy")
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Fstatfs(int(store.hold.directories[0].Fd()), &volume))
	if volume.Frsize <= 0 {
		t.Fatal("copy fixture needs a positive filesystem block size")
	}
	f := updateCopyTestFixture{store: store, key: key, witness: witness, host: host, copyDir: copyDir, block: uint64(volume.Frsize)}
	working, settlement := room(f)
	bindUpdateReserveTestLayout(t, &prep, f.block, max(working, f.block), settlement)
	updateHoldCheck(t, store.publishUpdatePreparation(t.Context(), prep))
	repairSeed(t, cell, journalUpdateTestOpen(prep.OperationID))
	updateHoldCheck(t, writeAtomic(cell.path("journal", "maintenance.json"), prep.Fence, nil))
	if working != 0 {
		updateHoldCheck(t, f.store.createUpdateReserve(t.Context(), f.key, f.block, working, settlement))
	}
	return f
}

// A new holder performs readback and cleanup after the interrupted one ends.
func (f *updateCopyTestFixture) fresh(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.host.Close())
	updateHoldCheck(t, f.store.hold.Close())
	f.store = openUpdateStoreFixture(t, f.store.cell)
	host, err := lockfile.AcquireExisting(t.Context(), f.store.cell.cfg.Root, updateHoldHostFile)
	updateHoldCheck(t, err)
	f.host = host
	t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
	source := &f.witness.initial.source
	source.hold = f.store.hold
	source.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
		return host.RevalidateAt(ctx, root, updateHoldHostFile)
	})
}

func TestUpdateColdAdmissionIsForFreshUpdate(t *testing.T) {
	for _, name := range []string{"manifest", "custody", "room"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, 0)
			c := f.store.cell
			f.fresh(t)
			switch name {
			case "manifest":
				m, err := readManifest(t.Context(), c.cfg.Root)
				updateHoldCheck(t, err)
				m.AccountID, m.LastVerifiedSchemaVersion = "", 0
				updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
			case "custody":
				checkpointWrite(t, c, "run/postgres.password", "short")
			case "room":
				checkpointPlant(t, c, locklessTarget, locklessTarget)
				checkpointPlant(t, c, locklessAbsent, locklessAbsent)
			}

			store, err := f.store.underUpdateColdSource(f.witness.initial.source)
			updateHoldCheck(t, err)
			witness, err := store.rebuildUpdateCopyPlan(t.Context(), f.key)
			if err != nil || witness.plan == nil || witness.barrier != f.witness.barrier {
				t.Fatal("a restarted holder did not recover the stopped source plan")
			}
		})
	}
}

func (f updateCopyTestFixture) expect(t *testing.T, want updateCopyPhase) updateCopyState {
	t.Helper()
	seen, err := f.store.readUpdateCopy(t.Context(), f.key, f.witness)
	if seen.phase != want || want != updateCopyInvalid && err != nil {
		t.Fatalf("copy reader phase=%v error=%v, want phase=%v", seen.phase, err, want)
	}
	return seen
}

func (f updateCopyTestFixture) expectedCutPhase(t *testing.T) updateCopyPhase {
	t.Helper()
	_, err := os.Lstat(f.copyDir)
	if errors.Is(err, fs.ErrNotExist) {
		return updateCopyAbsent
	}
	updateHoldCheck(t, err)
	_, err = os.Lstat(filepath.Join(f.copyDir, "inventory.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return updateCopyPartial
	}
	updateHoldCheck(t, err)
	return updateCopyComplete
}

type updateCopyCutMember struct {
	mode   fs.FileMode
	size   int64
	blocks int64
}

func (f updateCopyTestFixture) cutMembers(t *testing.T) map[string]updateCopyCutMember {
	t.Helper()
	members := make(map[string]updateCopyCutMember)
	err := filepath.WalkDir(f.copyDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		members[name] = updateCopyCutMember{mode: info.Mode(), size: info.Size(), blocks: info.Sys().(*syscall.Stat_t).Blocks}
		return nil
	})
	if !errors.Is(err, fs.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(f.copyDir), "reserve", "working"))
	updateHoldCheck(t, err)
	members["working"] = updateCopyCutMember{mode: info.Mode(), size: info.Size(), blocks: info.Sys().(*syscall.Stat_t).Blocks}
	return members
}

func updateCopyTestHooks(copyHook, reserveHook func(string) error, run func() error) error {
	copyPrior, reservePrior := beforeUpdateCopyEffect, beforeUpdateReserveEffect
	beforeUpdateCopyEffect, beforeUpdateReserveEffect = copyHook, reserveHook
	defer func() { beforeUpdateCopyEffect, beforeUpdateReserveEffect = copyPrior, reservePrior }()
	return run()
}

const updateCopyTestWorking = 1 << 20

func TestUpdateCopyColdCuts(t *testing.T) {
	var effects []string
	t.Run("complete", func(t *testing.T) {
		f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
		f.expect(t, updateCopyAbsent)
		note := func(stage string) error {
			effects = append(effects, stage)
			return nil
		}
		updateHoldCheck(t, updateCopyTestHooks(note, func(stage string) error {
			return note("reserve-" + stage)
		}, func() error {
			return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
		}))
		f.expect(t, updateCopyComplete)
	})
	for _, needed := range []string{"mkdir", "create", "reserve-truncate", "reserve-file-sync", "allocate", "write", "file-sync", "file-close", "directory-sync", "record-create", "record-write", "record-sync", "record-close", "record-rename", "operation-sync"} {
		if !slices.Contains(effects, needed) {
			t.Errorf("successful trace lacks %s", needed)
		}
	}
	for cut, stage := range effects {
		t.Run(fmt.Sprintf("%03d_%s", cut, stage), func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			at := 0
			var before map[string]updateCopyCutMember
			var want updateCopyPhase
			hook := func(stage string) error {
				if at >= len(effects) || stage != effects[at] {
					t.Fatalf("effect %d diverged from the completed copy at %s", at, stage)
				}
				at++
				if at == cut+1 {
					want, before = f.expectedCutPhase(t), f.cutMembers(t)
					cancel()
				}
				return nil
			}
			err := updateCopyTestHooks(hook, func(stage string) error {
				return hook("reserve-" + stage)
			}, func() error {
				return f.store.copyUpdateCold(ctx, f.key, f.witness)
			})
			if err == nil || at != cut+1 {
				t.Fatalf("cancellation permitted an effect or reported success at cut %d (visited %d)", cut, at)
			}
			if !maps.Equal(before, f.cutMembers(t)) {
				t.Fatal("copy or working reserve changed after cancellation")
			}
			f.fresh(t)
			f.expect(t, want)
			disposal := newDisposalFixtureFromCopy(t, f)
			if want != updateCopyAbsent {
				disposal.ticket(t)
				afterUpdateDisposalEffect = func(site string) error {
					if site == "unlink-sync" {
						return unix.EIO
					}
					return nil
				}
				t.Cleanup(func() { afterUpdateDisposalEffect = nil })
				err := disposal.apply(t, update.NextRemoveCandidate)
				afterUpdateDisposalEffect = nil
				if !errors.Is(err, errUpdateDisposalEffect) {
					t.Fatalf("cleanup passed the second cut: %v", err)
				}
				disposal.renew(t)
			}
			disposal.runToTerminal(t, false)
			disposal.expect(t, updateCopyAbsent)
		})
	}
}

func TestUpdateCopyContentAndReserve(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	// A mostly zero relation larger than one release chunk exercises both
	// incremental transfer and the requirement to allocate physical data.
	relation := make([]byte, 3<<20)
	relation[len(relation)-1] = 13
	updateHoldCheck(t, os.WriteFile(cell.path(updateCopyTestRelation), relation, 0o600))
	f := newUpdateCopyTestFixture(t, cell, 8<<20)
	before, err := f.store.readUpdateReserve(t.Context(), f.key)
	updateHoldCheck(t, err)
	var beforeRelease, greatestRelease uint64
	var allocations int
	truncate := false
	reserveFile := filepath.Join(filepath.Dir(f.copyDir), "reserve", "working")
	relationCopy := filepath.Join(f.copyDir, updateCopyTestRelation)
	workingSize := func() uint64 {
		info, err := os.Stat(reserveFile)
		updateHoldCheck(t, err)
		return uint64(info.Size())
	}
	updateHoldCheck(t, updateCopyTestHooks(func(stage string) error {
		if stage != "allocate" {
			return nil
		}
		info, err := os.Stat(relationCopy)
		inRelation := err == nil && info.Size() < int64(len(relation))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			updateHoldCheck(t, err)
		}
		if inRelation {
			if !truncate || workingSize() >= beforeRelease {
				t.Fatal("relation allocation did not follow a working-reserve reduction")
			}
			greatestRelease = max(greatestRelease, beforeRelease-workingSize())
			allocations++
		}
		truncate = false
		return nil
	}, func(stage string) error {
		if stage == "truncate" {
			info, err := os.Stat(relationCopy)
			truncate = err == nil && info.Size() < int64(len(relation))
			beforeRelease = workingSize()
		}
		return nil
	}, func() error {
		return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
	}))
	if allocations < 2 || greatestRelease >= uint64(len(relation)) {
		t.Fatalf("large relation used %d allocations and released up to %d bytes in one step", allocations, greatestRelease)
	}
	seen := f.expect(t, updateCopyComplete)
	if seen.inventory.CheckpointID != f.key.operation || seen.inventory.Format != 1 {
		t.Fatal("inventory did not bind checkpoint format and operation")
	}
	var paths []string
	for _, entry := range seen.inventory.Entries {
		paths = append(paths, entry.Path)
		sourcePath, copyPath := cell.path(entry.Path), filepath.Join(f.copyDir, entry.Path)
		source, err := os.Lstat(sourcePath)
		updateHoldCheck(t, err)
		copyInfo, err := os.Lstat(copyPath)
		updateHoldCheck(t, err)
		if os.SameFile(source, copyInfo) {
			t.Fatal("copy shares an inode with the source")
		}
		switch entry.Type {
		case "dir":
			if copyInfo.Mode() != fs.ModeDir|0o700 || !source.IsDir() || entry.Size != nil || entry.SHA256 != "" {
				t.Fatal("directory does not have the planned kind and private mode")
			}
		case "file":
			got, err := os.ReadFile(copyPath)
			updateHoldCheck(t, err)
			want, err := os.ReadFile(sourcePath)
			updateHoldCheck(t, err)
			digest := sha256.Sum256(want)
			if copyInfo.Mode() != 0o600 || !bytes.Equal(got, want) || entry.Size == nil || *entry.Size != int64(len(want)) || entry.SHA256 != hex.EncodeToString(digest[:]) {
				t.Fatal("copied file did not match planned source, digest, and mode")
			}
		default:
			t.Fatal("inventory reported an unexpected kind")
		}
	}
	manifest, err := readManifest(t.Context(), cell.cfg.Root)
	updateHoldCheck(t, err)
	planned, err := cell.planCheckpoint(manifest)
	updateHoldCheck(t, err)
	var expected []string
	for _, entry := range planned.entries {
		expected = append(expected, entry.path)
	}
	slices.Sort(expected)
	if !slices.Equal(paths, expected) {
		t.Fatal("copy inventory diverged from the sorted checkpoint plan")
	}
	var copied unix.Stat_t
	updateHoldCheck(t, unix.Stat(relationCopy, &copied))
	if copied.Blocks*512 < copied.Size {
		t.Fatal("the independent copy skipped zeroed blocks")
	}
	after, err := f.store.readUpdateReserve(t.Context(), f.key)
	updateHoldCheck(t, err)
	if after.files["working"] >= before.files["working"] {
		t.Fatal("copy did not return any working reservation")
	}
	for _, name := range updateReserveTestNames[:updateReserveTestPieces] {
		if after.files[name] != before.files[name] {
			t.Fatal("copy changed the settlement reservation")
		}
	}
	if _, err := os.Lstat(cell.recoveryDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("private copy created a public checkpoint folder")
	}
}

func TestUpdateCopySourceChanges(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, *Cell, string)
	}{
		{"size", func(t *testing.T, _ *Cell, path string) {
			updateHoldCheck(t, os.Truncate(path, 1))
		}},
		{"content_same_size", func(t *testing.T, _ *Cell, path string) {
			info, err := os.Stat(path)
			updateHoldCheck(t, err)
			changed := bytes.Repeat([]byte{13}, int(info.Size()))
			updateHoldCheck(t, os.WriteFile(path, changed, 0o600))
			updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
		}},
		{"identity_same_size", func(t *testing.T, cell *Cell, path string) {
			info, err := os.Stat(path)
			updateHoldCheck(t, err)
			data, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			replacement := cell.path("tmp", "replacement")
			updateHoldCheck(t, os.WriteFile(replacement, data, 0o600))
			updateHoldCheck(t, os.Chtimes(replacement, info.ModTime(), info.ModTime()))
			updateHoldCheck(t, os.Rename(replacement, path))
		}},
		{"entry_appears", func(t *testing.T, _ *Cell, path string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(filepath.Dir(path), "new-relation"), nil, 0o600))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			cell := f.store.cell
			changed, directorySynced := false, false
			err := updateCopyTestHooks(func(stage string) error {
				if stage == "directory-sync" {
					directorySynced = true
				}
				if stage == "write" && !changed {
					if _, err := os.Stat(filepath.Join(f.copyDir, updateCopyTestRelation)); err == nil {
						changed = true
						row.edit(t, cell, cell.path(updateCopyTestRelation))
					}
				}
				return nil
			}, nil, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if !changed || !errors.Is(err, errUpdateColdChanged) {
				t.Fatalf("writer did not refuse the %s mutation at the source check: %v", row.name, err)
			}
			if directorySynced != (row.name == "entry_appears") {
				t.Fatal("mutation was refused at the wrong source check")
			}
			f.expect(t, updateCopyPartial)
			newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
			f.expect(t, updateCopyAbsent)
		})
	}
}

func TestUpdateCopyRefusesExistingAndIncompleteReserve(t *testing.T) {
	for _, row := range []string{"absent_reserve", "started_reserve", "insufficient_reserve", "empty_copy", "file_at_copy", "link_at_copy", "changed_before_copy", "absent_opener", "closed_opener", "absent_fence", "wrong_preparation", "wrong_key"} {
		t.Run(row, func(t *testing.T) {
			working := uint64(updateCopyTestWorking)
			switch row {
			case "absent_reserve":
				working = 0
			case "insufficient_reserve":
				working = 1
			}
			f := newUpdateCopyTestFixture(t, nil, working)
			var expect = updateCopyAbsent
			switch row {
			case "started_reserve":
				updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, f.block))
			case "empty_copy":
				updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
				expect = updateCopyPartial
			case "file_at_copy":
				updateHoldCheck(t, os.WriteFile(f.copyDir, nil, 0o600))
				expect = updateCopyInvalid
			case "link_at_copy":
				updateHoldCheck(t, os.Symlink(f.store.cell.path("pg"), f.copyDir))
				expect = updateCopyInvalid
			case "changed_before_copy":
				updateHoldCheck(t, os.Truncate(f.store.cell.path(updateCopyTestRelation), 1))
			case "absent_opener":
				updateHoldCheck(t, os.Remove(f.store.cell.path(repairLog)))
			case "closed_opener":
				repairSeed(t, f.store.cell, journalUpdateTestOpen(f.key.operation)+journalUpdateTestStep("operation", "done"))
			case "absent_fence":
				updateHoldCheck(t, os.Remove(f.store.cell.path("journal", "maintenance.json")))
			case "wrong_preparation":
				f.witness.barrier.EarlierBootID = f.witness.barrier.BootID
			case "wrong_key":
				f.key.generation++
			}
			effects := 0
			err := updateCopyTestHooks(func(string) error {
				effects++
				return nil
			}, nil, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if err == nil || effects != 0 {
				t.Fatalf("ineligible copy attempted %d effects before refusing: %v", effects, err)
			}
			if row != "wrong_preparation" && row != "wrong_key" {
				f.expect(t, expect)
			}
		})
	}
}

func TestUpdateCopyReaderRefusesForeign(t *testing.T) {
	for _, row := range []string{"foreign_name", "symbolic_link", "hard_link", "wrong_mode", "wrong_kind", "oversized_file", "foreign_inventory", "malformed_digest"} {
		t.Run(row, func(t *testing.T) {
			var cell *Cell
			if row == "symbolic_link" {
				cell, _ = unitCell(t)
				writeUpdateBarrierPG(t, cell)
				updateHoldCheck(t, os.WriteFile(cell.path("pg", "base", "101"), nil, 0o600))
			}
			f := newUpdateCopyTestFixture(t, cell, updateCopyTestWorking)
			updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
			relation := filepath.Join(f.copyDir, updateCopyTestRelation)
			switch row {
			case "foreign_name":
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "foreign"), nil, 0o600))
			case "symbolic_link":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, "inventory.json")))
				updateHoldCheck(t, os.Remove(relation))
				updateHoldCheck(t, os.Symlink("101", relation))
			case "hard_link":
				updateHoldCheck(t, os.Link(relation, f.store.cell.path("tmp", "other-link")))
			case "wrong_mode":
				updateHoldCheck(t, os.Chmod(relation, 0o644))
			case "wrong_kind":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, "inventory.json")))
				updateHoldCheck(t, os.Remove(relation))
				updateHoldCheck(t, unix.Mkfifo(relation, 0o600))
			case "oversized_file":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, "inventory.json")))
				updateHoldCheck(t, os.Truncate(relation, 8192))
			case "foreign_inventory", "malformed_digest":
				inventory := f.expect(t, updateCopyComplete).inventory
				if row == "foreign_inventory" {
					inventory.CheckpointID = "other-operation"
				} else {
					for i := range inventory.Entries {
						if inventory.Entries[i].Path == updateCopyTestRelation {
							inventory.Entries[i].SHA256 = "malformed"
						}
					}
				}
				data, err := json.Marshal(inventory)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "inventory.json"), append(data, '\n'), 0o600))
			}
			f.expect(t, updateCopyInvalid)
		})
	}
}

type updateCopyTestPair func(context.Context, string) error

func (f updateCopyTestPair) RevalidatePair(ctx context.Context, root string) error {
	return f(ctx, root)
}

func TestUpdateCopyHoldsBeforeEveryEffect(t *testing.T) {
	for _, row := range []string{"store", "pair", "host", "host_inside_reserve"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			marker := f.store.cell.path(updateHoldMarker)
			pairLost := false
			if row == "pair" {
				f.witness.initial.source.hold = updateCopyTestPair(func(ctx context.Context, root string) error {
					if pairLost {
						return os.ErrPermission
					}
					return f.store.hold.RevalidatePair(ctx, root)
				})
			}
			var lost, advanced bool
			var atLoss map[string]updateCopyCutMember
			err := updateCopyTestHooks(func(stage string) error {
				if lost {
					advanced = true
				}
				if stage != "write" || row == "host_inside_reserve" {
					return nil
				}
				lost = true
				atLoss = f.cutMembers(t)
				switch row {
				case "host":
					updateHoldCheck(t, f.host.Close())
				case "store":
					updateHoldCheck(t, os.Chmod(marker, 0o644))
				case "pair":
					pairLost = true
				}
				return nil
			}, func(stage string) error {
				if lost {
					advanced = true
				}
				if row == "host_inside_reserve" && stage == "truncate" {
					if _, statErr := os.Lstat(f.copyDir); statErr == nil {
						lost = true
						atLoss = f.cutMembers(t)
						updateHoldCheck(t, f.host.Close())
					}
				}
				return nil
			}, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if row == "store" {
				updateHoldCheck(t, os.Chmod(marker, 0o600))
			}
			if !lost {
				t.Fatal("test never reached the hold loss")
			}
			if !maps.Equal(atLoss, f.cutMembers(t)) {
				t.Fatal("copy or working reserve changed after hold loss")
			}
			f.fresh(t)
			f.expect(t, updateCopyPartial)
			if err == nil || advanced {
				t.Fatalf("operation advanced with missing authority: advanced=%t error=%v", advanced, err)
			}
		})
	}
}

func TestUpdateCopyVolumeExhaustion(t *testing.T) {
	for _, kind := range []string{"injected", "native"} {
		t.Run(kind, func(t *testing.T) {
			var cell *Cell
			var point string
			if kind == "native" {
				point = updateReserveTestVolume(t)
				var err error
				cell, err = New(Config{Root: filepath.Join(point, "copy-cell")})
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.Mkdir(cell.cfg.Root, 0o700))
				updateHoldCheck(t, cell.layout())
				writeUpdateBarrierPG(t, cell)
			}
			f := newUpdateCopyTestFixture(t, cell, updateCopyTestWorking)
			visited := false
			err := updateCopyTestHooks(func(stage string) error {
				if stage != "mkdir" || visited {
					return nil
				}
				if _, err := os.Stat(f.copyDir); errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				visited = true
				if kind == "native" {
					updateReserveTestFill(t, point)
					return nil
				}
				return unix.ENOSPC
			}, nil, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if !visited || err == nil {
				t.Fatalf("exhaustion after the private root was created did not stop the writer: %v", err)
			}
			f.fresh(t)
			f.expect(t, updateCopyPartial)
			newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
			f.expect(t, updateCopyAbsent)
		})
	}
}

func TestUpdateCopyReaderMemberBoundary(t *testing.T) {
	owner := uint32(os.Geteuid())
	for _, row := range []struct {
		name   string
		device uint64
		uid    uint32
		want   bool
	}{
		{"owned_device", 8, owner, true},
		{"foreign_device", 9, owner, false},
		{"foreign_owner", 8, owner + 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			st := unix.Stat_t{Dev: row.device, Uid: row.uid, Mode: unix.S_IFREG | 0o600, Nlink: 1, Size: 4}
			if got := updateCopyMember(st, 8, false, 4); got != row.want {
				t.Fatalf("private member shape admitted=%t, want %t", got, row.want)
			}
		})
	}
}

func TestUpdateCopyReaderUsesMetadata(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
	updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
	f.expect(t, updateCopyComplete)
	path := filepath.Join(f.copyDir, updateCopyTestRelation)
	info, err := os.Stat(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(path, bytes.Repeat([]byte{13}, int(info.Size())), 0o600))
	f.expect(t, updateCopyComplete)
}

func TestUpdateCopyInventoryCutPrefix(t *testing.T) {
	for _, row := range []string{"valid_prefix", "foreign_prefix", "truncated_final"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
			final := filepath.Join(f.copyDir, "inventory.json")
			pending := filepath.Join(f.copyDir, ".pending-inventory")
			switch row {
			case "valid_prefix":
				info, err := os.Stat(final)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.Rename(final, pending))
				updateHoldCheck(t, os.Truncate(pending, info.Size()/2))
				f.expect(t, updateCopyPartial)
				newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
				f.expect(t, updateCopyAbsent)
			case "foreign_prefix":
				updateHoldCheck(t, os.Rename(final, pending))
				updateHoldCheck(t, os.WriteFile(pending, []byte("foreign"), 0o600))
				f.expect(t, updateCopyInvalid)
			case "truncated_final":
				info, err := os.Stat(final)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.Truncate(final, info.Size()/2))
				f.expect(t, updateCopyInvalid)
			}
		})
	}
}

func TestUpdateCopyRefusesMovedDestination(t *testing.T) {
	for _, row := range []string{"parent_before_create", "file_before_write"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			copyFile := filepath.Join(f.copyDir, updateCopyTestRelation)
			moved := f.store.cell.path("tmp", "moved")
			stage := "create"
			target := filepath.Dir(copyFile)
			if row == "file_before_write" {
				stage, target = "write", copyFile
			}
			movedMember := false
			err := updateCopyTestHooks(func(effect string) error {
				if effect != stage || movedMember {
					return nil
				}
				_, infoErr := os.Stat(target)
				if errors.Is(infoErr, fs.ErrNotExist) {
					return nil
				}
				updateHoldCheck(t, infoErr)
				movedMember = true
				updateHoldCheck(t, os.Rename(target, moved))
				if row != "file_before_write" {
					updateHoldCheck(t, os.Mkdir(target, 0o700))
				} else {
					updateHoldCheck(t, os.WriteFile(target, nil, 0o600))
				}
				return nil
			}, nil, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if !movedMember || err == nil {
				t.Fatalf("held writer accepted a replaced destination: moved=%t error=%v", movedMember, err)
			}
			if row == "file_before_write" {
				info, err := os.Stat(moved)
				updateHoldCheck(t, err)
				if info.Size() != 0 {
					t.Fatal("the copy wrote through a file moved outside its folder")
				}
			} else {
				entries, err := os.ReadDir(moved)
				updateHoldCheck(t, err)
				if len(entries) != 0 {
					t.Fatal("the copy created a member in a directory moved outside its folder")
				}
			}
		})
	}
}

func TestUpdateCopyPublicationOrder(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
	var effects []string
	updateHoldCheck(t, updateCopyTestHooks(func(stage string) error {
		effects = append(effects, stage)
		return nil
	}, nil, func() error {
		return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
	}))
	var dirs int
	for _, e := range f.witness.plan.entries {
		if e.directory {
			dirs++
		}
	}
	firstDir := slices.Index(effects, "directory-sync")
	want := []string{"record-create", "allocate", "record-write", "record-sync", "record-close", "record-rename", "record-directory-sync", "operation-sync"}
	if firstDir < 0 || firstDir+dirs+1+len(want) != len(effects) ||
		!slices.Equal(effects[firstDir+dirs+1:], want) {
		t.Fatal("copy directory syncs and last inventory publication were out of order")
	}
	for _, stage := range effects[firstDir : firstDir+dirs+1] {
		if stage != "directory-sync" {
			t.Fatal("an effect displaced a bottom-up directory sync")
		}
	}
	for i, stage := range effects[:firstDir] {
		if stage == "write" && (i < 1 || i+1 >= firstDir || effects[i-1] != "allocate" || effects[i+1] != "file-sync") {
			t.Fatal("a data write did not follow allocation and precede file sync")
		}
	}
}

func TestUpdateCopyWriterRereadsPublishedInventory(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
	rewritten := false
	err := updateCopyTestHooks(func(stage string) error {
		if stage == "record-directory-sync" {
			location := filepath.Join(f.copyDir, "inventory.json")
			data, err := os.ReadFile(location)
			updateHoldCheck(t, err)
			const prefix = `"sha256":"`
			i := bytes.Index(data, []byte(prefix))
			if i < 0 {
				t.Fatal("published inventory had no file digest")
			}
			i += len(prefix)
			if data[i] == '0' {
				data[i] = '1'
			} else {
				data[i] = '0'
			}
			updateHoldCheck(t, os.WriteFile(location, data, 0o600))
			rewritten = true
		}
		return nil
	}, nil, func() error {
		return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
	})
	if !rewritten || !errors.Is(err, errUpdateCopyInvalid) {
		t.Fatalf("writer acknowledged a different inventory than it published: %v", err)
	}
	f.fresh(t)
	f.expect(t, updateCopyComplete)
}

func TestUpdateCopyBudgetInventory(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	const emptyDirectory, emptyFile = "pg/base/empty-dir", "pg/base/empty-file"
	updateHoldCheck(t, os.Mkdir(cell.path(emptyDirectory), 0o700))
	updateHoldCheck(t, os.WriteFile(cell.path(emptyFile), nil, 0o600))
	f := newUpdateCopyTestFixture(t, cell, updateCopyTestWorking)
	usage, err := measureUpdateCopy(t.Context(), f.store.hold.directories[0], f.witness, f.block)
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
	published, err := os.ReadFile(filepath.Join(f.copyDir, checkpointInventoryName))
	updateHoldCheck(t, err)
	c := updateCopySession{key: updateTxnKey{operation: updateCopyEstimateOperation}, witness: f.witness}
	updateHoldCheck(t, c.setInventoryTemplate())
	t.Run("issued_length_including_lf", func(t *testing.T) {
		if c.inventory.CheckpointID == f.key.operation || len(c.template) != len(published) || c.template[len(c.template)-1] != '\n' {
			t.Fatal("unissued inventory does not have the exact issued wire length")
		}
	})
	t.Run("directory_and_empty_file_entries", func(t *testing.T) {
		members := make(map[string]checkpointInventoryEntry)
		for _, e := range c.inventory.Entries {
			members[e.Path] = e
		}
		file := members[emptyFile]
		if members[emptyDirectory].Type != "dir" || file.Type != "file" || file.Size == nil || *file.Size != 0 || len(file.SHA256) != 64 {
			t.Fatal("inventory template did not include the empty directory and zero-byte file")
		}
	})
	t.Run("full_copy_blocks_and_inodes", func(t *testing.T) {
		var bytes, names uint64
		updateHoldCheck(t, filepath.WalkDir(f.copyDir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			names++
			rel, err := filepath.Rel(f.copyDir, name)
			if err != nil {
				return err
			}
			size := uint64(len(published))
			switch {
			case entry.IsDir() && rel != "pg" && !strings.HasPrefix(rel, "pg/"):
				size = f.block
			case rel != checkpointInventoryName:
				var st unix.Stat_t
				if err := unix.Stat(cell.path(rel), &st); err != nil {
					return err
				}
				size = uint64(max(st.Size, st.Blocks*512))
				if entry.IsDir() {
					size = max(size, f.block)
				}
			}
			bytes += (size + f.block - 1) / f.block * f.block
			return nil
		}))
		if usage.copyBytes != bytes || usage.inodes != names {
			t.Fatalf("full copy needs %d bytes and %d names, measured %d and %d", bytes, names, usage.copyBytes, usage.inodes)
		}
	})
}

func TestUpdateCopyDirectoryReserve(t *testing.T) {
	for _, row := range []string{"exact_fit", "one_block_short"} {
		t.Run(row, func(t *testing.T) {
			cell, _ := unitCell(t)
			writeUpdateBarrierPG(t, cell)
			var volume unix.Statfs_t
			updateHoldCheck(t, unix.Statfs(cell.cfg.Root, &volume))
			for i := range max(48, int(volume.Frsize/120)+16) {
				dir := fmt.Sprintf("pg/base/empty-%02d-%s", i, strings.Repeat("x", 120))
				updateHoldCheck(t, os.Mkdir(cell.path(dir), 0o700))
			}
			var working uint64
			var beforeMkdir []uint64
			f := newUpdateCopyTestFixtureWithLayout(t, cell, func(f updateCopyTestFixture) (uint64, uint64) {
				round := func(n uint64) uint64 { return (n + f.block - 1) / f.block * f.block }
				working = f.block
				beforeMkdir = []uint64{working}
				inventory := checkpointInventory{Format: 1, CheckpointID: f.key.operation}
				for _, e := range f.witness.plan.entries {
					item := checkpointInventoryEntry{Path: e.path, Type: "dir"}
					if e.directory {
						bytes := f.block
						if e.path == "pg" || strings.HasPrefix(e.path, "pg/") {
							var st unix.Stat_t
							updateHoldCheck(t, unix.Stat(cell.path(e.path), &st))
							bytes = max(bytes, uint64(max(st.Size, st.Blocks*512)))
							if e.path == "pg/base" && bytes <= f.block {
								t.Fatal("directory fixture did not span multiple blocks")
							}
						}
						working += round(bytes)
						beforeMkdir = append(beforeMkdir, working)
					} else {
						working += round(uint64(e.size))
						item.Type, item.Size, item.SHA256 = "file", &e.size, strings.Repeat("f", 64)
					}
					inventory.Entries = append(inventory.Entries, item)
				}
				slices.SortFunc(inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
				raw, err := json.Marshal(inventory)
				updateHoldCheck(t, err)
				working += round(uint64(len(raw) + 1))
				if row == "one_block_short" {
					working -= f.block
				}
				return working, f.block
			})
			workingName := filepath.Join(filepath.Dir(f.copyDir), "reserve", "working")
			mkdirs, truncates := 0, 0
			err := updateCopyTestHooks(func(stage string) error {
				if stage == "mkdir" {
					if row == "exact_fit" {
						info, err := os.Stat(workingName)
						updateHoldCheck(t, err)
						returned := working - uint64(info.Size())
						if mkdirs >= len(beforeMkdir) || returned != beforeMkdir[mkdirs] {
							t.Fatalf("mkdir %d followed the wrong cumulative working release of %d bytes", mkdirs, returned)
						}
					}
					mkdirs++
				}
				return nil
			}, func(stage string) error {
				if stage == "truncate" {
					truncates++
				}
				return nil
			}, func() error { return f.store.copyUpdateCold(t.Context(), f.key, f.witness) })
			if row == "one_block_short" {
				if !errors.Is(err, errUpdateReserveInsufficient) || mkdirs != 0 || truncates != 0 {
					t.Fatalf("one-block shortage did not refuse before mkdir or shrink (%d mkdir, %d shrink)", mkdirs, truncates)
				}
				f.expect(t, updateCopyAbsent)
				return
			}
			updateHoldCheck(t, err)
			if mkdirs != len(beforeMkdir) {
				t.Fatal("exact-fit fixture did not create every planned directory")
			}
			info, err := os.Stat(workingName)
			updateHoldCheck(t, err)
			if info.Size() != 0 {
				t.Fatal("exact-fit copy left working space behind")
			}
			f.expect(t, updateCopyComplete)
		})
	}
	t.Run("canceled_before_mkdir", func(t *testing.T) {
		f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
		work, operation, _, stopWork, _ := updateCancellationContexts(t)
		err := updateCopyTestHooks(nil, func(stage string) error {
			if stage == "file-sync" {
				stopWork()
			}
			return nil
		}, func() error { return f.store.copyUpdateCold(work, f.key, f.witness) })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled directory creation returned %v", err)
		}
		copyState, err := f.store.readUpdateCopy(operation, f.key, f.witness)
		updateHoldCheck(t, err)
		reserve, err := f.store.readUpdateReserve(operation, f.key)
		updateHoldCheck(t, err)
		if copyState.phase != updateCopyAbsent || reserve.files[updateReserveWorkingName] != updateCopyTestWorking-f.block {
			t.Fatal("canceled copy did not leave exactly the directory release and an absent copy")
		}
	})
}

func TestUpdateCopyMeasurementCancellation(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, 0)
	root := f.store.hold.directories[0]
	pgEntries := 0
	for _, entry := range f.witness.plan.entries {
		if entry.path == "pg" || strings.HasPrefix(entry.path, "pg/") {
			pgEntries++
		}
	}
	for _, row := range []struct {
		name string
		at   int
	}{
		{"first_pg_walk", pgEntries},
		{"second_pg_walk", pgEntries + 2},
		{"managed_members", 2*pgEntries + 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			cut := &updateCapacityCutContext{Context: work, when: row.at, cut: cancel}
			ctx := WithUpdateOperation(cut, t.Context())
			usage, err := measureUpdateCopy(ctx, root, f.witness, f.block)
			if cut.calls != row.at || usage != (updateCapacityUsage{}) || !errors.Is(err, context.Canceled) {
				t.Fatal("copy measurement did not stop with ended work and a live operation")
			}
		})
	}
}

func TestUpdateCopyMeasurementChangedCustody(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, 0)
	cell := f.store.cell
	// Same logical length, different inode and content.
	name := cell.path("run", "postgres.password")
	before, err := os.Stat(name)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Rename(name, name+".previous"))
	updateHoldCheck(t, os.WriteFile(name, bytes.Repeat([]byte{'x'}, int(before.Size())), 0o600))
	usage, err := measureUpdateCopy(t.Context(), f.store.hold.directories[0], f.witness, f.block)
	if usage != (updateCapacityUsage{}) || !errors.Is(err, errUpdateColdChanged) {
		t.Fatal("copy measurement accepted an exchanged custody file")
	}
}
