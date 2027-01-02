package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func TestUpdatePGSettingsCleanup(t *testing.T) {
	const ownOptions = "private launch options\n"
	makeFixture := func(t *testing.T) (*os.File, string, string, checkpointInventory) {
		t.Helper()
		op := t.TempDir()
		updateHoldCheck(t, os.Chmod(op, 0o700))
		pg := filepath.Join(op, "copy", "pg")
		config := filepath.Join(op, updatePGConfigDir)
		updateHoldCheck(t, os.MkdirAll(pg, 0o700))
		updateHoldCheck(t, os.MkdirAll(filepath.Join(config, updatePGSocketDir), 0o700))
		files := map[string]string{
			updatePGMain: "# ordinary config\n", updatePGHBA: "# ordinary access\n", updatePGIdent: "",
		}
		for name, data := range files {
			updateHoldCheck(t, os.WriteFile(filepath.Join(pg, name), []byte(data), 0o600))
			updateHoldCheck(t, os.WriteFile(filepath.Join(config, name), []byte("private"), 0o600))
		}
		bootstrap, _ := updatePGRoleName(updatePGBootstrap)
		updateHoldCheck(t, os.WriteFile(filepath.Join(config, updatePGRecoveryHBA), []byte(updatePGAccessLine(bootstrap)), 0o600))
		updateHoldCheck(t, os.WriteFile(filepath.Join(pg, "postmaster.opts"), []byte(ownOptions), 0o600))
		updateHoldCheck(t, os.WriteFile(filepath.Join(op, "postgres.log"), []byte("keep the log"), 0o600))
		folder, err := openUpdatePGDir(unix.AT_FDCWD, op)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, folder.Close()) })
		return folder, pg, config, testUpdatePGConfigInventory(files)
	}
	knownOptions := func(data []byte) bool { return string(data) == ownOptions }
	alwaysHeld := func() bool { return true }
	for cut := range 11 {
		t.Run(fmt.Sprintf("cut_%d", cut), func(t *testing.T) {
			op, pg, config, inventory := makeFixture(t)
			effects := 0
			held := func() bool { effects++; return effects <= cut }
			err := removeUpdatePGProfile(t.Context(), op, inventory, held, knownOptions)
			if cut < 10 && (err != errUpdatePGProfile || effects != cut+1) || cut == 10 && (err != nil || effects != 10) {
				t.Fatal("cleanup did not stop immediately at the cut")
			}
			_, err = os.Lstat(filepath.Join(pg, "postmaster.opts"))
			if cut == 0 && err != nil || cut > 0 && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cleanup removed command options on the wrong side of the cut")
			}
			children, err := os.ReadDir(config)
			if cut < 9 && (err != nil || len(children) != 5-min(max(cut-2, 0), 5)) ||
				cut >= 9 && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cleanup removed configuration on the wrong side of the cut")
			}
			updateHoldCheck(t, removeUpdatePGProfile(t.Context(), op, inventory, alwaysHeld, knownOptions))
			updateHoldCheck(t, removeUpdatePGProfile(t.Context(), op, inventory, alwaysHeld, knownOptions))
			for _, name := range []string{config, filepath.Join(pg, "postmaster.opts")} {
				if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("an operation-owned file survived replay")
				}
			}
			if data, err := os.ReadFile(filepath.Join(filepath.Dir(config), "postgres.log")); err != nil || string(data) != "keep the log" {
				t.Fatal("cleanup changed the operation log")
			}
		})
	}
	t.Run("retained_ordinary_options", func(t *testing.T) {
		op, pg, _, inventory := makeFixture(t)
		name := filepath.Join(pg, "postmaster.opts")
		const ordinaryOptions = "ordinary options\n"
		updateHoldCheck(t, os.WriteFile(name, []byte(ordinaryOptions), 0o600))
		more := testUpdatePGConfigInventory(map[string]string{"postmaster.opts": ordinaryOptions})
		inventory.Entries = append(inventory.Entries, more.Entries...)
		slices.SortFunc(inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
		if err := removeUpdatePGProfile(t.Context(), op, inventory, alwaysHeld, knownOptions); err != nil {
			t.Fatal("cleanup refused the inventory-matched ordinary options")
		}
		if data, err := os.ReadFile(name); err != nil || string(data) != ordinaryOptions {
			t.Fatal("cleanup changed the inventory-matched ordinary options")
		}
	})
	for _, row := range []struct {
		name string
		file func(pg, config string) string
	}{
		{"main_bytes", func(pg, _ string) string { return filepath.Join(pg, updatePGMain) }},
		{"hba_bytes", func(pg, _ string) string { return filepath.Join(pg, updatePGHBA) }},
		{"ident_bytes", func(pg, _ string) string { return filepath.Join(pg, updatePGIdent) }},
		{"unrecorded_auto", func(pg, _ string) string { return filepath.Join(pg, "postgresql.auto.conf") }},
		{"private_copy_file", func(pg, _ string) string { return filepath.Join(pg, updatePGRecoveryHBA) }},
		{"foreign_options", func(pg, _ string) string { return filepath.Join(pg, "postmaster.opts") }},
		{"foreign_name", func(_, config string) string { return filepath.Join(config, "foreign") }},
		{"foreign_socket_member", func(_, config string) string { return filepath.Join(config, updatePGSocketDir, "foreign") }},
		{"foreign_recovery_hba", func(_, config string) string { return filepath.Join(config, updatePGRecoveryHBA) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			op, pg, config, inventory := makeFixture(t)
			updateHoldCheck(t, os.WriteFile(row.file(pg, config), []byte("foreign"), 0o600))
			effects := 0
			if err := removeUpdatePGProfile(t.Context(), op, inventory, func() bool { effects++; return true }, knownOptions); err != errUpdatePGProfile || effects != 0 {
				t.Fatal("cleanup accepted a foreign file or began an effect before refusal")
			}
		})
	}
	for _, row := range []string{"copy/pg", updatePGConfigDir} {
		t.Run("rebound_"+row, func(t *testing.T) {
			op, pg, config, inventory := makeFixture(t)
			target := filepath.Join(filepath.Dir(config), row)
			rebound := false
			if err := removeUpdatePGProfile(t.Context(), op, inventory, func() bool {
				if !rebound {
					updateHoldCheck(t, os.Rename(target, target+"-away"))
					updateHoldCheck(t, os.Mkdir(target, 0o700))
					rebound = true
				}
				return true
			}, knownOptions); err != errUpdatePGProfile {
				t.Fatal("cleanup used a rebound directory")
			}
			if row == "copy/pg" {
				pg += "-away"
			}
			if _, err := os.Lstat(filepath.Join(pg, "postmaster.opts")); err != nil {
				t.Fatal("cleanup changed a held directory after its name was rebound")
			}
		})
	}
}

func testUpdatePGConfigInventory(files map[string]string) checkpointInventory {
	var entries []checkpointInventoryEntry
	for name, data := range files {
		size := int64(len(data))
		entries = append(entries, checkpointInventoryEntry{Path: "pg/" + name, Size: &size, SHA256: update.Digest([]byte(data)), Type: "file"})
	}
	slices.SortFunc(entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
	return checkpointInventory{Format: 1, Entries: entries}
}

func TestUpdatePGPIDFile(t *testing.T) {
	dir := t.TempDir()
	const pid = 678
	header := []string{strconv.Itoa(pid), dir, "1790000123", "5432", updatePGSocketRelative, "", "83 10", "ready   ", ""}
	for _, tc := range []struct {
		name  string
		field int
		value string
		epoch int64
		want  error
	}{
		{"ready", -1, "", 1790000123, nil},
		{"foreign_pid", 0, "679", 0, errUpdatePGReadyPID},
		{"other_pgdata", 1, dir + "/foreign", 0, errUpdatePGReadyPID},
		{"invalid_start", 2, "0", 0, errUpdatePGReadyPID},
		{"port", 3, "5433", 0, errUpdatePGReadyPID},
		{"socket", 4, "../../foreign", 0, errUpdatePGReadyPID},
		{"network_address", 5, "127.0.0.1", 0, errUpdatePGReadyPID},
		{"still_starting", 7, "starting", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string(nil), header...)
			if tc.field >= 0 {
				lines[tc.field] = tc.value
			}
			got, err := updatePGReadPID([]byte(strings.Join(lines, "\n")), nil, dir, pid)
			if got != tc.epoch || err != tc.want {
				t.Fatalf("PID file gives %d and %v, want %d and %v", got, err, tc.epoch, tc.want)
			}
		})
	}
	t.Run("partial_record", func(t *testing.T) {
		if epoch, err := updatePGReadPID([]byte(strings.Join(header[:7], "\n")), nil, dir, pid); epoch != 0 || err != nil {
			t.Fatal("partial PID write supplied readiness")
		}
	})
	t.Run("left_by_the_ended_server", func(t *testing.T) {
		// The number can be another one, or by chance the new server's own.
		for _, number := range []int{pid + 1, pid} {
			lines := slices.Clone(header)
			lines[0] = strconv.Itoa(number)
			left := []byte(strings.Join(lines, "\n"))
			if epoch, err := updatePGReadPID(left, left, dir, pid); epoch != 0 || err != nil {
				t.Fatal("the file of the ended server was not waited out")
			}
		}
	})
	t.Run("foreign_beside_the_left_file", func(t *testing.T) {
		lines := slices.Clone(header)
		lines[0] = strconv.Itoa(pid + 1)
		left := []byte(strings.Join(lines, "\n"))
		lines[0] = strconv.Itoa(pid + 2)
		if _, err := updatePGReadPID([]byte(strings.Join(lines, "\n")), left, dir, pid); err != errUpdatePGReadyPID {
			t.Fatal("the file of a third server was waited out")
		}
		if epoch, err := updatePGReadPID([]byte(strings.Join(header, "\n")), left, dir, pid); epoch == 0 || err != nil {
			t.Fatal("the new server's own file was not read")
		}
	})
}

func TestUpdatePGControlState(t *testing.T) {
	measure := updatePGSettings{connections: 75, workers: 4, walSenders: 2, prepared: 5, locks: 95}
	inventory := updatePGInventory{system: "12345", settings: measure, walSegmentBytes: 16 << 20}
	for _, row := range []struct {
		name, state, role string
		edit              func(*updatePGInventory)
		want              error
	}{
		{"clean_start", "shut down", "postmaster", nil, nil},
		{"dirty_start", "in production", "postmaster", nil, errUpdatePGDirty},
		{"dirty_recovery", "in crash recovery", "recovery", nil, nil},
		{"clean_recovery", "shut down", "recovery", nil, nil},
		{"standby", "shut down in recovery", "recovery", nil, errUpdatePGControl},
		{"system", "shut down", "postmaster", func(observed *updatePGInventory) { observed.system = "54321" }, errUpdatePGSystem},
		{"settings", "shut down", "postmaster", func(observed *updatePGInventory) { observed.settings.locks++ }, errUpdatePGSystem},
	} {
		t.Run(row.name, func(t *testing.T) {
			observed := inventory
			if row.edit != nil {
				row.edit(&observed)
			}
			control := pgControlData{SystemIdentifier: observed.system, State: row.state}
			if err := checkUpdatePGControl(control, observed, inventory, row.role, nil); err != row.want {
				t.Fatalf("control refused with %v, want %v", err, row.want)
			}
		})
	}
}

func TestUpdatePGPrevious(t *testing.T) {
	dir := t.TempDir()
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	intent := updatePermitIntent{Boot: boot, Namespace: "pid:[42]", Attempt: "attempt_aaaaaaaaaaaaaaaa"}
	prior := updatePermitIntent{Boot: boot, Namespace: intent.Namespace, Attempt: "attempt_bbbbbbbbbbbbbbbb", Role: "postmaster"}
	pid := os.Getpid()
	identity, alive, err := processIdentity(pid)
	if err != nil || !alive {
		t.Fatal("cannot identify fixture process")
	}
	named := []byte(fmt.Sprintf("%d\n%s\n", pid, dir))
	bound := updatePermitObservation{Intent: prior, State: updatePermitPermitted, Binding: updatePermitBinding{PID: pid, Identity: identity}}
	t.Run("unbound_postmaster_file", func(t *testing.T) {
		if got := checkUpdatePGPrevious(intent, nil, dir, named, nil); got != errUpdatePGForeign {
			t.Fatalf("foreign file returned %v", got)
		}
	})
	t.Run("already_live", func(t *testing.T) {
		if got := checkUpdatePGPrevious(intent, nil, dir, named, map[string]updatePermitObservation{prior.Attempt: bound}); got != errUpdatePGSecond {
			t.Fatalf("second start returned %v", got)
		}
	})
	t.Run("foreign_namespace", func(t *testing.T) {
		foreign := bound
		foreign.Intent.Namespace = "pid:[43]"
		if got := checkUpdatePGPrevious(intent, nil, dir, named, map[string]updatePermitObservation{prior.Attempt: foreign}); got != errUpdatePGForeign {
			t.Fatalf("foreign namespace returned %v", got)
		}
	})
	t.Run("attempt_reused", func(t *testing.T) {
		if got := checkUpdatePGPrevious(intent, nil, dir, nil, map[string]updatePermitObservation{intent.Attempt: {State: updatePermitBound, Intent: updatePermitIntent{Role: "helper"}}}); got != errUpdatePGSecond {
			t.Fatalf("reused attempt returned %v", got)
		}
	})
	t.Run("recovery_proof_missing_attempt", func(t *testing.T) {
		recovery := intent
		recovery.Role = "recovery"
		if got := checkUpdatePGPrevious(recovery, []string{"attempt_cccccccccccccccc"}, dir, named, map[string]updatePermitObservation{prior.Attempt: bound}); got != errUpdatePGForeign {
			t.Fatalf("unproved attempt returned %v", got)
		}
	})
	t.Run("recovery_reused_pid", func(t *testing.T) {
		recovery := intent
		recovery.Role = updatePGPermitRole(true)
		departed := bound
		departed.Intent.Boot = updateExitOldBoot
		departed.Binding.Identity = updateExitOldBoot + ":1"
		if got := checkUpdatePGPrevious(recovery, []string{prior.Attempt}, dir, named, map[string]updatePermitObservation{prior.Attempt: departed}); got != nil {
			t.Fatalf("proved departure with a reused process number returned %v", got)
		}
	})
	t.Run("recovery_lost_permit_record", func(t *testing.T) {
		recovery := intent
		recovery.Role = "recovery"
		if got := checkUpdatePGPrevious(recovery, []string{prior.Attempt}, dir, nil, nil); got != errUpdatePGForeign {
			t.Fatalf("missing permit record returned %v", got)
		}
	})
	t.Run("recovery_after_unbound_attempt", func(t *testing.T) {
		recovery := intent
		recovery.Role = "recovery"
		unbound := map[string]updatePermitObservation{prior.Attempt: {Intent: prior, State: updatePermitIntentOnly}}
		if got := checkUpdatePGPrevious(recovery, []string{prior.Attempt}, dir, nil, unbound); got != nil {
			t.Fatalf("proved unbound attempt prevented recovery: %v", got)
		}
	})
	t.Run("initial_after_unbound_attempt", func(t *testing.T) {
		unbound := map[string]updatePermitObservation{prior.Attempt: {Intent: prior, State: updatePermitIntentOnly}}
		if got := checkUpdatePGPrevious(intent, nil, dir, nil, unbound); got != errUpdatePGSecond {
			t.Fatalf("an unbound attempt did not block an initial start: %v", got)
		}
	})
}

func TestUpdatePGPeerAndBackend(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	updateHoldCheck(t, err)
	defer func() { _ = dir.Close() }()
	listener, err := net.Listen("unix", updatePGSocketPath(dir))
	updateHoldCheck(t, err)
	defer func() { _ = listener.Close() }()
	updateHoldCheck(t, os.Chmod(updatePGSocketPath(dir), 0o700))
	child := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestUpdatePGIdleChild$")
	child.Env = []string{"WITSELF_UPDATE_PG_IDLE_TEST=1"}
	updateHoldCheck(t, child.Start())
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	self, pid := os.Getpid(), child.Process.Pid
	birth, alive, err := processIdentity(self)
	if err != nil || !alive {
		t.Fatal("cannot identify fixture listener")
	}
	other, alive, err := processIdentity(pid)
	if err != nil || !alive {
		t.Fatal("cannot identify other process")
	}
	t.Run("listener", func(t *testing.T) {
		conn, id, err := dialUpdatePG(t.Context(), dir, updateLaunchedProcess{PID: self, Identity: birth})
		updateHoldCheck(t, err)
		_ = conn.Close()
		if id.inode == 0 {
			t.Fatal("listener evidence lacks a socket inode")
		}
	})
	t.Run("foreign_listener", func(t *testing.T) {
		conn, _, err := dialUpdatePG(t.Context(), dir, updateLaunchedProcess{PID: pid, Identity: other})
		if conn != nil {
			_ = conn.Close()
		}
		if err != errUpdatePGPeer || conn != nil {
			t.Fatal("socket whose listener was a different live process was accepted")
		}
	})
	t.Run("changed_birth", func(t *testing.T) {
		conn, _, err := dialUpdatePG(t.Context(), dir, updateLaunchedProcess{PID: self, Identity: other})
		if conn != nil {
			_ = conn.Close()
		}
		if err != errUpdatePGPeer || conn != nil {
			t.Fatal("listener PID without its exact birth identity was accepted")
		}
	})
	t.Run("backend", func(t *testing.T) {
		if !checkUpdatePGBackend(pid, self) {
			t.Fatal("live child of this user was refused")
		}
	})
	t.Run("foreign_backend_parent", func(t *testing.T) {
		if checkUpdatePGBackend(pid, os.Getppid()) {
			t.Fatal("live backend with a foreign parent was accepted")
		}
	})
	t.Run("backend_is_listener", func(t *testing.T) {
		if checkUpdatePGBackend(self, self) {
			t.Fatal("the listener was accepted as its own backend")
		}
	})
}

func TestUpdatePGIdleChild(_ *testing.T) {
	if os.Getenv("WITSELF_UPDATE_PG_IDLE_TEST") == "1" {
		time.Sleep(20 * time.Second)
	}
}

func TestUpdatePGReadinessEnvelope(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		dir := t.TempDir()
		birth, _, err := processIdentity(os.Getpid())
		updateHoldCheck(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		if got, err := f.store.waitUpdatePG(ctx, updateLaunchedProcess{PID: os.Getpid(), Identity: birth}, dir, nil, nil, nil, "12345", false); got != (updatePGIncarnation{}) || err != errUpdatePGReady {
			t.Fatalf("missing PID file returned %v", err)
		}
		if elapsed := time.Since(start); elapsed < 120*time.Millisecond || elapsed > 2*time.Second {
			t.Fatal("readiness did not wait within the context bound")
		}
	})
	for _, name := range []string{"ended", "number_reused"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			child := exec.Command("/bin/cat")
			input, err := child.StdinPipe()
			updateHoldCheck(t, err)
			updateHoldCheck(t, child.Start())
			birth, alive, err := processIdentity(child.Process.Pid)
			_ = input.Close()
			updateHoldCheck(t, child.Wait())
			if err != nil || !alive {
				t.Fatal("fixture child had no identity")
			}
			process := updateLaunchedProcess{PID: child.Process.Pid, Identity: birth}
			if name == "number_reused" {
				process.PID = os.Getpid()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			got, err := f.store.waitUpdatePG(ctx, process, t.TempDir(), nil, nil, nil, "12345", false)
			if got != (updatePGIncarnation{}) || err != errUpdatePGReady {
				t.Fatalf("ended server returned %v", err)
			}
			if ctx.Err() != nil {
				t.Fatal("readiness waited out its limit for a server that had ended")
			}
		})
	}
	for _, row := range []struct {
		name string
		want error
	}{{"torn_readings", errUpdatePGReady}, {"unreadable", errUpdatePGReadyPID}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "postmaster.pid")
			// The reader refuses this mode, as it refuses a file that changes under it.
			updateHoldCheck(t, os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600))
			updateHoldCheck(t, os.Chmod(pidFile, 0o644))
			birth, _, err := processIdentity(os.Getpid())
			updateHoldCheck(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			original, polls := f.store.installation, 0
			f.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				if polls++; row.want == errUpdatePGReady {
					switch polls {
					case updatePGUnreadLimit:
						updateHoldCheck(t, os.Chmod(pidFile, 0o600))
					case updatePGUnreadLimit + 1:
						updateHoldCheck(t, os.Chmod(pidFile, 0o644))
					case 2 * updatePGUnreadLimit:
						cancel()
					}
				}
				return original.RevalidateInstallation(ctx, root)
			})
			got, err := f.store.waitUpdatePG(ctx, updateLaunchedProcess{PID: os.Getpid(), Identity: birth}, dir, nil, nil, nil, "12345", false)
			if got != (updatePGIncarnation{}) || err != row.want {
				t.Fatalf("a process file that could not be read returned %v", err)
			}
			if row.want == errUpdatePGReadyPID && (polls != updatePGUnreadLimit || ctx.Err() != nil) {
				t.Fatalf("an unreadable process file was read %d times", polls)
			}
		})
	}
	t.Run("ambient_pg_settings", func(t *testing.T) {
		t.Setenv("PGOPTIONS", "")
		if cfg, err := updatePGClientConfig("fixture"); cfg != nil || err != errUpdatePGLogin {
			t.Fatal("ambient PostgreSQL service was admitted")
		}
	})
	t.Run("rebound_directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "held")
		updateHoldCheck(t, os.Mkdir(dir, 0o700))
		held, err := openUpdatePGDir(unix.AT_FDCWD, dir)
		updateHoldCheck(t, err)
		defer func() { _ = held.Close() }()
		updateHoldCheck(t, os.Rename(dir, dir+".old"))
		updateHoldCheck(t, os.Mkdir(dir, 0o700))
		if sameUpdatePGDir(held, dir) {
			t.Fatal("replacement directory matched the held directory")
		}
	})
	t.Run("symlink_to_held_directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "held")
		updateHoldCheck(t, os.Mkdir(dir, 0o700))
		held, err := openUpdatePGDir(unix.AT_FDCWD, dir)
		updateHoldCheck(t, err)
		defer func() { _ = held.Close() }()
		updateHoldCheck(t, os.Rename(dir, dir+".old"))
		updateHoldCheck(t, os.Symlink(dir+".old", dir))
		if sameUpdatePGDir(held, dir) {
			t.Fatal("a symlink to the held directory was accepted")
		}
	})
}

func TestUpdatePGProfileLostHold(t *testing.T) {
	for i, name := range []string{"settings_mkdir", "settings_sync", "socket_mkdir", "socket_sync", "main_record"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			checks := 0
			host := updateColdTestHost(func(context.Context, string) error {
				checks++
				if checks == i+1 {
					return errUpdateColdHold
				}
				return nil
			})
			store, err := f.store.underUpdateColdSource(updateColdSource{f.store.cell, f.store.hold, f.store.scope.InstallationID, host})
			updateHoldCheck(t, err)
			config := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updatePGConfigDir)
			endpoint := filepath.Join(config, updatePGSocketDir)
			syncs := 0
			syncDir := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = syncDir })
			syncUpdateJournalDirectory = func(name string) error {
				syncs++
				return syncDir(name)
			}
			profile := updatePGConfig{main: []byte("main"), hba: []byte("access")}
			if err := store.prepareUpdatePGProfile(t.Context(), config, endpoint, profile, false); err == nil {
				t.Fatal("profile was published after the host hold failed")
			}
			if want := i / 2; syncs != want {
				t.Fatalf("profile synced %d parents after hold loss, want %d", syncs, want)
			}

			for _, artifact := range []struct {
				path      string
				permitted bool
			}{
				{config, i > 0}, {endpoint, i > 2}, {filepath.Join(config, updatePGMain), false},
			} {
				_, err := os.Lstat(artifact.path)
				if artifact.permitted && err != nil || !artifact.permitted && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("profile changed beyond the last held boundary")
				}
			}
		})
	}
}
func TestUpdatePGRecoveryProfile(t *testing.T) {
	f := newUpdateProcessFixture(t)
	store, err := f.store.underUpdateColdSource(updateColdSource{f.store.cell, f.store.hold, f.store.scope.InstallationID,
		updateColdTestHost(func(context.Context, string) error { return nil })})
	updateHoldCheck(t, err)
	config := store.cell.path("journal", "updates", f.intent.Scope.Operation, updatePGConfigDir)
	endpoint := filepath.Join(config, updatePGSocketDir)
	first, err := renderUpdatePGConfig(updatePGConfigFixture, []updatePGRole{updatePGBootstrap, updatePGProof})
	updateHoldCheck(t, err)
	recovery, err := renderUpdatePGConfig(updatePGConfigFixture, []updatePGRole{updatePGBootstrap})
	updateHoldCheck(t, err)
	ctx := t.Context()
	updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, endpoint, first, false))
	initial := make(map[string]os.FileInfo)
	for _, row := range []struct {
		file string
		want []byte
	}{
		{"pg_hba.conf", first.hba},
		{"pg_hba.recovery.conf", recovery.hba},
	} {
		actual, err := os.ReadFile(filepath.Join(config, row.file))
		if err != nil || string(actual) != string(row.want) {
			t.Fatal("first preparation did not publish both exact access profiles")
		}
		initial[row.file], err = os.Stat(filepath.Join(config, row.file))
		updateHoldCheck(t, err)
	}
	updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, endpoint, recovery, true))
	for name, prior := range initial {
		current, err := os.Stat(filepath.Join(config, name))
		if err != nil || !os.SameFile(prior, current) {
			t.Fatal("recovery replaced an access file")
		}
	}
	if err := store.prepareUpdatePGProfile(ctx, config, endpoint, first, true); err == nil {
		t.Fatal("recovery replaced a different published access file")
	}
}

func TestUpdatePGRecoveryPreparation(t *testing.T) {
	for _, row := range []struct {
		name, missing string
		cut           int
		edit          bool
	}{
		{name: "missing_settings", missing: "."},
		{name: "missing_socket", missing: updatePGSocketDir},
		{name: "missing_main", missing: updatePGMain},
		{name: "missing_initial_hba", missing: updatePGHBA},
		{name: "missing_recovery_hba", missing: updatePGRecoveryHBA},
		{name: "missing_ident", missing: updatePGIdent},
		{name: "cut_operation_sync", cut: 1},
		{name: "cut_settings_parent_sync", cut: 2},
		{name: "cut_settings_sync", cut: 3},
		{name: "change_during_settings_sync", edit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			store, _, op, pg := newUpdatePGPreflightFixture(t)
			config := filepath.Join(op, updatePGConfigDir)
			endpoint := filepath.Join(config, updatePGSocketDir)
			roles := []updatePGRole{updatePGBootstrap}
			first, err := renderUpdatePGConfig(updatePGConfigFixture, append(slices.Clone(roles), updatePGProof))
			updateHoldCheck(t, err)
			recovery, err := renderUpdatePGConfig(updatePGConfigFixture, roles)
			updateHoldCheck(t, err)
			ctx := t.Context()
			updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, endpoint, first, false))
			if row.missing != "" {
				path := filepath.Join(config, row.missing)
				updateHoldCheck(t, os.RemoveAll(path))
				if err := store.prepareUpdatePGProfile(ctx, config, endpoint, recovery, true); err != errUpdatePGProfile {
					t.Fatalf("missing profile member returned %v", err)
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recovery created the missing member")
				}
				return
			}

			syncDir := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = syncDir })
			syncs := 0
			hba := filepath.Join(config, updatePGRecoveryHBA)
			syncUpdateJournalDirectory = func(path string) error {
				if err := syncDir(path); err != nil {
					return err
				}
				syncs++
				if syncs == row.cut {
					return errors.New("simulated interruption after sync")
				}
				if row.edit && syncs == 3 {
					return os.WriteFile(hba, []byte("changed access"), 0o600)
				}
				return nil
			}
			wantSyncs := row.cut
			if row.edit {
				wantSyncs = 3
			}
			if err := store.prepareUpdatePGProfile(ctx, config, endpoint, recovery, true); err != errUpdatePGProfile || syncs != wantSyncs {
				t.Fatalf("recovery returned %v after %d syncs, want refusal after %d", err, syncs, wantSyncs)
			}
			syncUpdateJournalDirectory = syncDir
			if row.edit {
				updateHoldCheck(t, os.WriteFile(hba, recovery.hba, 0o600))
			}
			updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, endpoint, recovery, true))
			inventory := writeUpdatePGOrdinaryProfile(t, pg)
			dir, err := openUpdatePGDir(unix.AT_FDCWD, op)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, dir.Close()) })
			updateHoldCheck(t, removeUpdatePGProfile(ctx, dir, inventory, func() bool { return true }, func([]byte) bool { return false }))
			if _, err := os.Lstat(config); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("profile cleanup left a name after recovery retry")
			}
		})
	}
}

func TestUpdatePGStartupAccessFile(t *testing.T) {
	profile := t.TempDir()
	for _, row := range []struct {
		name, hba  string
		recovering bool
		want       error
	}{
		{"initial", "pg_hba.conf", false, nil},
		{"recovery", "pg_hba.recovery.conf", true, nil},
		{"initial_using_recovery", "pg_hba.recovery.conf", false, errUpdatePGConfig},
		{"recovery_using_initial", "pg_hba.conf", true, errUpdatePGConfig},
	} {
		t.Run(row.name, func(t *testing.T) {
			observed := [][]byte{[]byte("12345"), []byte(filepath.Join(profile, "postgresql.conf")),
				[]byte(filepath.Join(profile, row.hba)), []byte(filepath.Join(profile, "pg_ident.conf")), []byte("true"), []byte("123456789")}
			started, err := checkUpdatePGStartup(observed, profile, "12345", row.recovering)
			if err != row.want || (err == nil && started != 123456789) {
				t.Fatal("startup observation accepted a different access profile or rejected the expected one")
			}
		})
	}
}

func TestUpdatePGDescriptorPath(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal("cannot hold the socket directory fixture")
	}
	defer func() { _ = dir.Close() }()
	want := fmt.Sprintf("/proc/self/fd/%d/.s.PGSQL.5432", dir.Fd())
	if got := updatePGSocketPath(dir); got != want || len(got) > 107 {
		t.Fatal("client address must fit the Linux socket limit and name the held directory")
	}
}

const updatePGNativeHostImage = "#!/bin/sh\nexit 0\n"

type updatePGNativeFixture struct {
	ctx                            context.Context
	store                          updateStore
	holds                          *updatePGNativeHolds
	progress                       updateProgressFixture
	plan                           updatePlan
	start                          updatePGStart
	process                        updateLaunchedProcess
	inc                            updatePGIncarnation
	copyDir, profileDir, socketDir string
	prove                          func(updateExitReason) *updateAllGone
	register                       func(updateLaunchedProcess)
	poison                         map[string]string
}

type updatePGNativeHolds struct {
	cell          *Cell
	store         updateStore
	host          *lockfile.Guard
	targetControl string
	starting      bool // The next acquisition is a starting host's.
}

func (h *updatePGNativeHolds) acquire(ctx context.Context) error {
	if h.starting {
		return h.acquireStarting(ctx)
	}
	pair, err := h.cell.HoldUpdate(ctx)
	if err != nil {
		return err
	}
	store, err := newUpdateStore(ctx, h.cell, pair)
	if err != nil {
		return errors.Join(err, pair.Close())
	}
	host, err := lockfile.AcquireExisting(ctx, store.scope.Root, updateHoldHostFile)
	if err != nil {
		return errors.Join(err, pair.Close())
	}
	revalidate := func(ctx context.Context, root string) error {
		return host.RevalidateAt(ctx, root, updateHoldHostFile)
	}
	store.installation = updateStoreTestInstallation(revalidate)
	bound, err := store.underUpdateColdSource(updateColdSource{
		cell: h.cell, hold: pair, installationID: store.scope.InstallationID, hostSession: updateColdTestHost(revalidate),
	})
	if err == nil && h.targetControl != "" {
		bound, err = bound.underUpdateTarget(h.targetControl)
	}
	if err != nil {
		return errors.Join(err, host.Close(), pair.Close())
	}
	h.store, h.host = bound, host
	return nil
}

// A starting host holds H before it waits for OP, and proves the store with both.
func (h *updatePGNativeHolds) acquireStarting(ctx context.Context) error {
	root := h.cell.cfg.Root
	host, err := lockfile.AcquireExisting(ctx, root, updateHoldHostFile)
	if err != nil {
		return err
	}
	pair, err := h.cell.HoldUpdateForStart(ctx)
	if err != nil {
		return errors.Join(err, host.Close())
	}
	store, err := newUpdateStore(ctx, h.cell, pair)
	if err == nil {
		authority := &startingUpdateHold{root: root, guard: host, pair: pair, starting: true}
		store.installation = authority
		store, err = store.underUpdateColdSource(updateColdSource{
			cell: h.cell, hold: pair, installationID: store.scope.InstallationID, hostSession: authority,
		})
	}
	if err == nil && h.targetControl != "" {
		store, err = store.underUpdateTarget(h.targetControl)
	}
	if err != nil {
		return errors.Join(err, host.Close(), pair.Close())
	}
	h.store, h.host = store, host
	return nil
}

func (h *updatePGNativeHolds) release() error {
	if h.host == nil {
		return nil
	}
	err := errors.Join(h.host.Close(), h.store.hold.Close())
	h.store, h.host = updateStore{}, nil
	return err
}

func (f *updatePGNativeFixture) reacquire(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.holds.release())
	updateHoldCheck(t, f.holds.acquire(f.ctx))
	f.store = f.holds.store
	f.progress.updateStore = f.store
}

func (f *updatePGNativeFixture) appendProgress(t *testing.T, number int, kind string, body []byte) {
	t.Helper()
	event := f.progress.events[number-1]
	var ack updateFenceAcknowledgment
	if number == 6 {
		var err error
		ack, err = f.store.acknowledgeUpdateMaintenance(f.ctx, f.progress.preparation, f.progress.preparation.StopEpoch, event.subject)
		updateHoldCheck(t, err)
	}
	updateHoldCheck(t, f.store.appendUpdateProgress(f.ctx, event, progressTestLine(event), kind, body, ack))
	if number == 1 {
		updateHoldCheck(t, f.store.publishUpdateMaintenance(f.ctx, f.progress.preparation, updateLogObserve(t, f.store.cell)))
	}
}

func newUpdatePGNativeFixture(t *testing.T, roles []updatePGRole, schemas ...update.Schemas) updatePGNativeFixture {
	t.Helper()
	return newUpdatePGNativeFixtureWithPlan(t, roles, func(p *updatePlan) {
		if len(schemas) != 0 {
			p.SchemaFrom, p.SchemaTo = schemas[0], schemas[0]
		}
	})
}

func newUpdatePGNativeFixtureWithPlan(t *testing.T, roles []updatePGRole, plan func(*updatePlan)) updatePGNativeFixture {
	t.Helper()
	return newUpdatePGNativeFixtureWithCopy(t, roles, plan, false)
}

func newUpdatePGNativeFixtureWithCopy(t *testing.T, roles []updatePGRole, plan func(*updatePlan), witnessed bool) updatePGNativeFixture {
	t.Helper()
	f := newUpdatePGNativeStoppedFixture(t, roles, plan, witnessed, 11)
	var err error
	f.process, f.inc, err = f.store.startUpdatePostgres(f.ctx, f.start)
	f.register(f.process)
	updateHoldCheck(t, err)
	return f
}

// newUpdatePGNativeStoppedFixture has the first lines of the operation and
// everything that the private start takes, but it starts no server.
func newUpdatePGNativeStoppedFixture(t *testing.T, roles []updatePGRole, plan func(*updatePlan), witnessed bool, lines int) updatePGNativeFixture {
	t.Helper()
	bin := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "initdb", "postgres", "pg_controldata")
	if os.Geteuid() == 0 {
		t.Skip("the native PostgreSQL lifecycle requires an ordinary user")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	base, err := os.MkdirTemp("/tmp", "upg-")
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(base)) })
	const rootLimit = 107 - len("/service/control.sock")
	root := filepath.Join(base, strings.Repeat("r", rootLimit-len(base)-1))
	cell, err := New(Config{Root: root, Binaries: Binaries{PostgresDir: bin}, Timeout: 20 * time.Second})
	updateHoldCheck(t, err)
	if cell.processSurvey(processCensusProc{}).blind() != "" {
		t.Skip("native departure requires a complete Linux process census")
	}
	for _, name := range []string{".", "run", "journal"} {
		updateHoldCheck(t, os.Mkdir(cell.path(name), 0o700))
	}
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile, updateHoldHostFile} {
		updateHoldCheck(t, os.WriteFile(cell.path(name), nil, 0o600))
	}
	const installation = "native-pg-installation"
	writeUpdateStoreFixtureOwner(t, cell, installation)
	holds := &updatePGNativeHolds{cell: cell}
	updateHoldCheck(t, holds.acquire(t.Context()))
	t.Cleanup(func() { updateHoldCheck(t, holds.release()) })
	store := holds.store
	prep := updateStorePreparationFixture(t, &store)
	versionProgram := exec.CommandContext(t.Context(), filepath.Join(bin, "postgres"), "--version")
	versionProgram.Env = []string{"LC_ALL=C", "LANG=C"}
	versionLine, err := versionProgram.Output()
	fields := strings.Fields(string(versionLine))
	if err != nil || len(fields) < 3 {
		t.Fatal("could not measure the PostgreSQL fixture version")
	}
	prep.plan.SourcePostgreSQL, prep.plan.TargetPostgreSQL = fields[2], fields[2]
	prep.plan.TargetMember.Size = uint64(len(updatePGNativeHostImage))
	prep.plan.TargetMember.Digest = update.Digest([]byte(updatePGNativeHostImage))
	prep.Entry = prep.plan.TargetMember.EntryIdentity(prep.Generation, prep.plan.TargetAnchor.Document)
	plan(&prep.plan)
	scope := updatePermitScope{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
	op := cell.path("journal", "updates", scope.Operation)
	copyDir := filepath.Join(op, "copy", "pg")
	profileDir := filepath.Join(op, updatePGConfigDir)
	socketDir := filepath.Join(profileDir, updatePGSocketDir)
	if len(root) != rootLimit || len(filepath.Join(socketDir, updatePGSocketName)) <= 107 {
		t.Fatal("native fixture must require the short socket name at the Linux installation limit")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	const fixturePassword = "native-pg-only-fixture-password"
	source := cell.path("pg")
	run := func(tool, input string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, tool), args...)
		cmd.Env = []string{"LC_ALL=C", "LANG=C"}
		cmd.Stdin = strings.NewReader(input)
		if err := cmd.Run(); err != nil {
			t.Fatal("native PostgreSQL fixture command failed")
		}
	}
	run("initdb", "", "-D", source, "--username=localcell", "--auth=trust", "--no-locale", "--encoding=UTF8")
	run("postgres", "ALTER ROLE localcell PASSWORD '"+fixturePassword+"';\nCREATE DATABASE witself;\n", "--single", "-D", source,
		"-c", "max_connections=31", "-c", "max_worker_processes=5", "-c", "max_wal_senders=3", "-c", "max_locks_per_transaction=71", "postgres")
	// The checks of the original database accept only the settings that an installation writes.
	updateHoldCheck(t, cell.configurePostgres(&Manifest{PrincipalLayoutVersion: PrincipalLayoutVersion, Ports: Ports{Postgres: 15432}}))
	control, inventory, err := cell.readUpdatePGControl(ctx, source)
	if err != nil || control.State != "shut down" || control.SystemIdentifier == "" || inventory.walSegmentBytes == 0 {
		t.Fatal("fixture source has no clean measured PostgreSQL control state")
	}
	prep.SourceSystem = control.SystemIdentifier
	evaluator, err := currentUpdateEvaluator()
	updateHoldCheck(t, err)
	prep.Witness = update.PreparationWitness(evaluator)
	prep.Barrier.Observer = prep.Witness
	prep.Barrier.BootID = "linux:" + strings.TrimPrefix(evaluator.BootID, "linux-")
	bindUpdatePlanFixture(t, &prep.updatePreparation, prep.plan, prep.journal)
	updateHoldCheck(t, store.publishUpdatePreparation(ctx, prep))
	prep.updatePreparation, prep.plan, err = store.readUpdatePreparationSet(ctx, op)
	updateHoldCheck(t, err)
	holds.store = store
	progress := updateProgressFixture{
		updateStore: store, preparation: prep.updatePreparation, dir: op,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries,
		intent: updateRecord{
			OperationID: scope.Operation, InstallationID: scope.Installation, MaintenanceGeneration: scope.Generation,
			Target: prep.Target, Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
		},
	}
	progress.events[0].previous.id = prep.plan.IntentID
	for i := range progress.events {
		progress.events[i].subject = updateTxnSubject{prep.plan.IntentID,
			updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, prep.updateTxnOwner()}
		progress.events[i].proof = ""
	}
	updateHoldCheck(t, beginUpdateRecordFixture(t, cell, &progress.intent))
	updateHoldCheck(t, os.Mkdir(filepath.Dir(copyDir), 0o700))
	updateHoldCheck(t, filepath.WalkDir(source, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, name)
		if err != nil {
			return err
		}
		out := filepath.Join(copyDir, rel)
		if entry.IsDir() {
			return os.Mkdir(out, 0o700)
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected object in native PostgreSQL source")
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o600)
	}))
	poison := map[string]string{
		updatePGMain:           "listen_addresses='127.0.0.1'\ninclude='missing.conf'\n",
		updatePGHBA:            "local all all reject\n",
		updatePGIdent:          "invalid identity fixture\n",
		"postgresql.auto.conf": "# inert configuration from the source\n",
	}
	var witnessDigest string
	if witnessed {
		witnessDigest = writeUpdatePGNativeCopyWitness(t, store, progress.events[0].subject.key, prep.updatePreparation, filepath.Dir(copyDir), fixturePassword)
	} else {
		for name, data := range poison {
			updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, name), []byte(data), 0o600))
		}
	}
	image, err := os.ReadFile(filepath.Join(bin, "postgres"))
	updateHoldCheck(t, err)
	digest := sha256.Sum256(image)
	updateHoldCheck(t, os.WriteFile(cell.path("postgres"), image, 0o700))
	controlImage, err := os.ReadFile(filepath.Join(bin, "pg_controldata"))
	updateHoldCheck(t, err)
	writeUpdateTargetControl(t, &store, "postgres", controlImage)
	holds.store, holds.targetControl, progress.updateStore = store, store.targetControlDigest, store
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	start := updatePGStart{intent: updatePermitIntent{Scope: scope, Program: "postgres", ProgramDigest: hex.EncodeToString(digest[:]),
		Attempt: "attempt_aaaaaaaaaaaaaaaa", Boot: boot}, inventory: inventory,
		roles: roles, password: fixturePassword}
	prove := func(reason updateExitReason) *updateAllGone {
		t.Helper()
		for {
			if done := holds.store.proveUpdateExit(ctx, scope, reason, nil, nil); done.allGone != nil {
				return done.allGone
			}
			select {
			case <-ctx.Done():
				t.Fatal("native PostgreSQL departure was unproved")
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	register := func(process updateLaunchedProcess) {
		t.Helper()
		if process.Handle == nil {
			return
		}
		// Keep the durable departure protocol available even after a fatal row.
		t.Cleanup(func() {
			cleanupCtx, stop := context.WithTimeout(context.Background(), 25*time.Second)
			defer stop()
			defer func() { updateHoldCheck(t, process.Handle.Close()) }()
			if holds.host != nil && !updateProcessHolds(cleanupCtx, holds.store) {
				updateHoldCheck(t, holds.release())
			}
			if holds.host == nil {
				updateHoldCheck(t, holds.acquire(cleanupCtx))
			}
			for {
				if result := holds.store.proveUpdateExit(cleanupCtx, scope, updateExitAbort, nil, nil); result.allGone != nil {
					break
				}
				select {
				case <-cleanupCtx.Done():
					t.Error("native fixture cleanup could not prove departure")
				case <-time.After(25 * time.Millisecond):
					continue
				}
				break
			}
		})
	}
	f := updatePGNativeFixture{
		ctx: ctx, store: store, holds: holds, progress: progress, plan: prep.plan, start: start,
		copyDir: copyDir, profileDir: profileDir, socketDir: socketDir, prove: prove, register: register, poison: poison,
	}
	for number := 1; number <= lines; number++ {
		kind, body := progressTestBody(uint64(number))
		if number == 10 && witnessed {
			kind, body = updateTicketProgressBody(10, witnessDigest)
		}
		f.appendProgress(t, number, kind, body)
	}
	return f
}

func writeUpdatePGNativeCopyWitness(t *testing.T, store updateStore, key updateTxnKey, prep updatePreparation, copyDir, password string) string {
	t.Helper()
	updateHoldCheck(t, os.Mkdir(filepath.Join(copyDir, "run"), 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, "run", "postgres.password"), []byte(password+"\n"), 0o600))
	inventory := checkpointInventory{Format: 1, CheckpointID: key.operation}
	session := updateCopySession{store: store, key: key, prep: prep}
	updateHoldCheck(t, filepath.WalkDir(copyDir, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || name == copyDir {
			return walkErr
		}
		rel, err := filepath.Rel(copyDir, name)
		if err != nil {
			return err
		}
		member := checkpointInventoryEntry{Path: rel, Type: "dir"}
		if !entry.IsDir() {
			raw, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			size := int64(len(raw))
			member.Type, member.Size, member.SHA256 = "file", &size, update.Digest(raw)
			if rel == "pg/global/pg_control" {
				session.witness.initial.pg.controlDigest = sha256.Sum256(raw)
			}
		}
		inventory.Entries = append(inventory.Entries, member)
		return nil
	}))
	slices.SortFunc(inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
	_, _, total, err := checkpointInventoryShape(inventory)
	updateHoldCheck(t, err)
	raw, err := json.Marshal(inventory)
	updateHoldCheck(t, err)
	raw = append(raw, '\n')
	updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, checkpointInventoryName), raw, 0o600))
	_, witness := session.copyWitnessBytes(raw, total)
	updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, checkpointWitnessName), witness, 0o600))
	return update.Digest(witness)
}

func TestUpdatePostgresNativeLifecycle(t *testing.T) {
	f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGProof})
	ctx, store, start := f.ctx, f.store, f.start
	first, firstID := f.process, f.inc
	assertUpdatePGNativeSession(ctx, t, first, firstID, f.socketDir, f.profileDir, start, false)
	assertUpdatePGNativeNoTCP(t, first.PID)
	setupUpdateProofNativeSchema(t, f)
	final := testUpdateSQLNative(ctx, t, store, start, first, firstID, f.socketDir)

	second := start
	second.intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	unexpected, _, err := store.startUpdatePostgres(ctx, second)
	f.register(unexpected)
	if err != errUpdatePGSecond {
		t.Fatal("a second postmaster was not refused")
	}
	// This is the deliberate power-loss fault. Both normal cleanup and proof
	// of the dirty postmaster's departure use the production exit protocol.
	updateHoldCheck(t, unix.PidfdSendSignal(int(first.Handle.Fd()), unix.SIGKILL, nil, 0))
	f.prove(updateExitCommit)
	pidPath := filepath.Join(f.copyDir, "postmaster.pid")
	pidBytes, err := os.ReadFile(pidPath)
	updateHoldCheck(t, err)
	_, suffix, ok := strings.Cut(string(pidBytes), "\n")
	if !ok {
		t.Fatal("killed PostgreSQL left no lock record")
	}
	otherPID := strconv.Itoa(os.Getpid()) + "\n" + suffix
	updateHoldCheck(t, os.WriteFile(pidPath, []byte(otherPID), 0o600))
	foreign := store.stopUpdatePostgres(ctx, start.intent.Scope, updateExitAbort, nil, nil)
	if foreign.state != updateExitUnknown || foreign.allGone == nil {
		t.Fatal("foreign postmaster file promoted a departed process to a stopped copy")
	}
	retained, err := os.ReadFile(pidPath)
	updateHoldCheck(t, err)
	if string(retained) != otherPID {
		t.Fatal("private stop changed a foreign postmaster file")
	}
	updateHoldCheck(t, os.WriteFile(pidPath, pidBytes, 0o600))
	firstPermit := updateExitExpectation{first.Attempt, updatePGPermitRole(false), updatePermitPermitted}
	departed := stopUpdatePGNative(t, f, updatePGStopDirty, []updateExitExpectation{firstPermit}, nil).allGone
	unexpected, _, err = store.startUpdatePostgres(ctx, second)
	f.register(unexpected)
	if err != errUpdatePGDirty {
		t.Fatal("a killed PostgreSQL was not classified as dirty")
	}
	unexpected, _, err = store.recoverUpdatePostgres(ctx, second, departed)
	f.register(unexpected)
	if err != errUpdatePGProfile {
		t.Fatal("recovery admitted an access list containing the proof login")
	}
	second.roles = []updatePGRole{updatePGBootstrap}
	second.inventory.walSegmentBytes = 0 // The committed SQL target supplies the system and five settings.
	recovery, recoveredID, err := store.recoverUpdatePostgres(ctx, second, departed)
	f.register(recovery)
	updateHoldCheck(t, err)
	if firstID == recoveredID {
		t.Fatal("recovery reused the previous startup incarnation")
	}
	assertUpdatePGNativeSession(ctx, t, recovery, recoveredID, f.socketDir, f.profileDir, second, true)
	assertUpdatePGNativeNoTCP(t, recovery.PID)
	testUpdateSQLNativeRecovery(ctx, t, store, second, recovery, recoveredID, final)
	recoveryPermit := updateExitExpectation{recovery.Attempt, updatePGPermitRole(true), updatePermitPermitted}
	result := stopUpdatePGNative(t, f, updatePGStopClean, []updateExitExpectation{firstPermit, recoveryPermit},
		updatePGNativeFinalCheck(f, recovery, recoveredID))
	clean, after, err := store.cell.readUpdatePGControl(ctx, f.copyDir)
	if err != nil || clean.State != "shut down" || clean.SystemIdentifier != start.inventory.system || after != start.inventory {
		t.Fatal("native recovery did not leave the original clean control identity")
	}
	if got := nextUpdatePGNativeStep(result, update.NextExact); got != update.NextRestoreSettings {
		t.Fatalf("clean private copy with exact final evidence = %v, want settings restoration", got)
	}
	for name, data := range f.poison {
		actual, err := os.ReadFile(filepath.Join(f.copyDir, name))
		if err != nil || string(actual) != data {
			t.Fatal("copied PostgreSQL configuration changed")
		}
	}
	inventory := testUpdatePGConfigInventory(f.poison)
	inventory.CheckpointID = start.intent.Scope.Operation
	optionsPath := filepath.Join(f.copyDir, "postmaster.opts")
	options, err := os.ReadFile(optionsPath)
	updateHoldCheck(t, err)
	profile := make(map[string][]byte)
	for _, name := range []string{updatePGMain, updatePGHBA, updatePGRecoveryHBA, updatePGIdent} {
		profile[name], err = os.ReadFile(filepath.Join(f.profileDir, name))
		updateHoldCheck(t, err)
	}
	for cut := range 11 {
		t.Run(fmt.Sprintf("settings_cut_%d", cut), func(t *testing.T) {
			if cut > 0 {
				// Restore the exact pre-removal settings image of this clean
				// private run so the next row cuts at a different effect.
				updateHoldCheck(t, os.MkdirAll(f.socketDir, 0o700))
				for name, data := range profile {
					updateHoldCheck(t, os.WriteFile(filepath.Join(f.profileDir, name), data, 0o600))
				}
				updateHoldCheck(t, os.WriteFile(optionsPath, options, 0o600))
			}
			op, err := openUpdatePGDir(unix.AT_FDCWD, filepath.Dir(f.profileDir))
			updateHoldCheck(t, err)
			effects := 0
			err = removeUpdatePGProfile(ctx, op, inventory, func() bool {
				effects++
				return effects <= cut
			}, func(raw []byte) bool { return slices.Equal(raw, options) })
			updateHoldCheck(t, op.Close())
			if cut < 10 && (err != errUpdatePGProfile || effects != cut+1) || cut == 10 && (err != nil || effects != 10) {
				t.Fatal("native cleanup did not reach its cut")
			}
			updateHoldCheck(t, store.removeUpdatePGSettings(ctx, start.intent.Scope, result, inventory))
			for _, name := range []string{f.profileDir, optionsPath} {
				if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("an operation-owned file survived native cleanup replay")
				}
			}
		})
	}
}

func assertUpdatePGNativeSession(ctx context.Context, t *testing.T, process updateLaunchedProcess, incarnation updatePGIncarnation, socketDir, profileDir string, start updatePGStart, recovering bool) {
	t.Helper()
	held, err := openUpdatePGDir(unix.AT_FDCWD, socketDir)
	updateHoldCheck(t, err)
	defer func() { _ = held.Close() }()
	conn, socket, err := dialUpdatePG(ctx, held, process)
	updateHoldCheck(t, err)
	defer func() { _ = conn.Close() }()
	if socket != incarnation.Socket || process.PID != incarnation.PID || process.Identity != incarnation.Birth || incarnation.Started <= 0 {
		t.Fatal("private socket does not identify the ready postmaster")
	}
	config, err := updatePGClientConfig(start.password)
	updateHoldCheck(t, err)
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	session, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal("authenticated PostgreSQL fixture session failed")
	}
	defer func() { _ = session.Close(ctx) }()
	if !checkUpdatePGBackend(int(session.PID()), process.PID) {
		t.Fatal("native authenticated backend is not a postmaster child")
	}
	result, err := session.Exec(ctx, "SELECT name, setting, source, coalesce(sourcefile,'') FROM pg_catalog.pg_settings").ReadAll()
	if err != nil || len(result) != 1 {
		t.Fatal("could not observe effective native PostgreSQL settings")
	}
	profile, err := renderUpdatePGConfig(start.inventory.settings, start.roles)
	updateHoldCheck(t, err)
	rendered := make(map[string]string)
	for line := range strings.SplitSeq(string(profile.main), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			rendered[name] = strings.Trim(value, "'")
		}
	}
	hba := "pg_hba.conf"
	if recovering {
		hba = "pg_hba.recovery.conf"
	}
	selectors := map[string]string{"config_file": updatePGMain, "hba_file": hba, "ident_file": updatePGIdent}
	for _, row := range result[0].Rows {
		name, value, source, file := string(row[0]), string(row[1]), string(row[2]), string(row[3])
		if file != "" && file != filepath.Join(profileDir, updatePGMain) {
			t.Fatal("running PostgreSQL used a setting from an unexpected file")
		}
		if want, ok := rendered[name]; ok {
			if name == "archive_command" && value == "(disabled)" {
				value = "" // The show hook reports the archive_mode state.
			}
			if name == "unix_socket_permissions" && value == "448" {
				value = "0700" // An integer GUC may be reported in decimal.
			}
			if value != want || source != "configuration file" || file != filepath.Join(profileDir, updatePGMain) {
				t.Fatalf("native PostgreSQL setting %s or its source differs", name)
			}
			delete(rendered, name)
		}
		if want, ok := selectors[name]; ok {
			if value != filepath.Join(profileDir, want) || (source != "command line" && source != "override") || file != "" {
				t.Fatalf("native PostgreSQL file selector %s or its source differs", name)
			}
			delete(selectors, name)
		}
	}
	if len(rendered) != 0 || len(selectors) != 0 {
		t.Fatal("native PostgreSQL did not expose every private setting")
	}
}

func assertUpdatePGNativeNoTCP(t *testing.T, pid int) {
	t.Helper()
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	updateHoldCheck(t, err)
	owned := make(map[string]bool)
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		updateHoldCheck(t, err)
		if num, ok := strings.CutPrefix(target, "socket:["); ok {
			owned[strings.TrimSuffix(num, "]")] = true
		}
	}
	if len(owned) == 0 {
		t.Fatal("postmaster has no live socket descriptor")
	}
	for _, name := range []string{"tcp", "tcp6", "udp", "udp6"} {
		table, err := os.ReadFile(filepath.Join(proc, "net", name))
		if strings.HasSuffix(name, "6") && errors.Is(err, os.ErrNotExist) {
			continue
		}
		updateHoldCheck(t, err)
		for line := range strings.SplitSeq(string(table), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 10 && owned[fields[9]] {
				t.Fatal("private PostgreSQL process owns a network socket")
			}
		}
	}
}

func TestUpdatePGStartRefusesBeforeCreatingProfile(t *testing.T) {
	for _, row := range []struct {
		name, file, value string
		want              error
	}{
		{"automatic_setting", "postgresql.auto.conf", "listen_addresses = '127.0.0.1'\n", errUpdatePGConfig},
		{"foreign_pid_file", "postmaster.pid", "", errUpdatePGForeign},
		{"archive_recovery_signal", "recovery.signal", "", errUpdatePGLayout},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			store, err := f.store.underUpdateColdSource(updateColdSource{
				cell: f.store.cell, hold: f.store.hold, installationID: f.store.scope.InstallationID,
				hostSession: updateColdTestHost(func(context.Context, string) error { return nil }),
			})
			updateHoldCheck(t, err)
			op := store.cell.path("journal", "updates", f.intent.Scope.Operation)
			copyDir := filepath.Join(op, "copy", "pg")
			updateHoldCheck(t, os.MkdirAll(copyDir, 0o700))
			updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, "PG_VERSION"), []byte("16\n"), 0o600))
			value := row.value
			if row.file == "postmaster.pid" {
				value = fmt.Sprintf("%d\n%s\n", os.Getpid(), copyDir)
			}
			updateHoldCheck(t, os.WriteFile(filepath.Join(copyDir, row.file), []byte(value), 0o600))
			f.intent.Program = "postgres"
			start := updatePGStart{intent: f.intent}
			process, ready, err := store.startUpdatePostgres(t.Context(), start)
			if process.Handle != nil || ready != (updatePGIncarnation{}) || err != row.want {
				t.Fatalf("preflight returned %v, want %v", err, row.want)
			}
			if _, err := os.Lstat(filepath.Join(op, updatePGConfigDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused start created the private configuration")
			}
		})
	}
}

func newUpdatePGPreflightFixture(t *testing.T) (updateStore, updatePGStart, string, string) {
	t.Helper()
	f := newUpdateProcessFixture(t)
	store, err := f.store.underUpdateColdSource(updateColdSource{
		cell: f.store.cell, hold: f.store.hold, installationID: f.store.scope.InstallationID,
		hostSession: updateColdTestHost(func(context.Context, string) error { return nil }),
	})
	updateHoldCheck(t, err)
	op := store.cell.path("journal", "updates", f.intent.Scope.Operation)
	pg := filepath.Join(op, "copy", "pg")
	for _, folder := range []string{"base", "global", "pg_tblspc"} {
		updateHoldCheck(t, os.MkdirAll(filepath.Join(pg, folder), 0o700))
	}
	updateHoldCheck(t, os.WriteFile(filepath.Join(pg, "PG_VERSION"), []byte("16\n"), 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(pg, "base", "relation"), []byte("relation"), 0o600))
	f.intent.Program = "postgres"
	start := updatePGStart{intent: f.intent,
		inventory: updatePGInventory{"12345", updatePGSettings{10, 1, 0, 0, 64}, 16 << 20},
		roles:     []updatePGRole{updatePGBootstrap}, password: "fixture-password"}
	store.cell.cfg.Binaries.PostgresDir = t.TempDir()
	const control = `#!/bin/sh
: > ../../control-ran
printf '%s\n' 'pg_control version number: 1300' 'Catalog version number: 202307071' \
 'Database system identifier: 12345' 'Database cluster state: in production' 'Latest checkpoint location: 0/12000' \
 'max_connections setting: 10' 'max_worker_processes setting: 1' 'max_wal_senders setting: 0' \
 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64'
`
	updateHoldCheck(t, os.WriteFile(filepath.Join(store.cell.cfg.Binaries.PostgresDir, "pg_controldata"), []byte(control), 0o700))
	writeUpdateTargetControl(t, &store, start.intent.Program, []byte(control))
	return store, start, op, pg
}

func writeUpdateTargetControl(t *testing.T, store *updateStore, program string, image []byte) {
	t.Helper()
	path := store.cell.path(filepath.Dir(program), "pg_controldata")
	updateHoldCheck(t, os.WriteFile(path, image, 0o700))
	digest := update.Digest(image)
	if store.targetControlDigest != "" {
		store.targetControlDigest = digest
		return
	}
	var err error
	*store, err = store.underUpdateTarget(digest)
	updateHoldCheck(t, err)
}

func writeUpdatePGOrdinaryProfile(t *testing.T, pg string) checkpointInventory {
	t.Helper()
	files := map[string]string{updatePGMain: "# normal settings\n", updatePGHBA: "# normal access\n", updatePGIdent: ""}
	for name, body := range files {
		updateHoldCheck(t, os.WriteFile(filepath.Join(pg, name), []byte(body), 0o600))
	}
	return testUpdatePGConfigInventory(files)
}

func assertUpdatePGNoPreflightEffects(t *testing.T, op string) {
	t.Helper()
	for _, name := range []string{"control-ran", updatePGConfigDir, "permits", "postgres.log"} {
		if _, err := os.Lstat(filepath.Join(op, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused start created %s", name)
		}
	}
}

func TestUpdatePGCopyLayoutPreflight(t *testing.T) {
	for _, row := range []string{"link", "hard_link", "tablespace"} {
		for _, kind := range []string{"first", "recovery"} {
			t.Run(row+"/"+kind, func(t *testing.T) {
				store, start, op, pg := newUpdatePGPreflightFixture(t)
				switch row {
				case "link":
					updateHoldCheck(t, os.Remove(filepath.Join(pg, "global")))
					updateHoldCheck(t, os.Symlink(t.TempDir(), filepath.Join(pg, "global")))
				case "hard_link":
					updateHoldCheck(t, os.Link(filepath.Join(pg, "base", "relation"), filepath.Join(op, "second-link")))
				case "tablespace":
					updateHoldCheck(t, os.WriteFile(filepath.Join(pg, "pg_tblspc", "extra"), nil, 0o600))
				}
				launch, want := store.startUpdatePostgres, errUpdatePGLayout
				if kind == "recovery" {
					launch = func(ctx context.Context, start updatePGStart) (updateLaunchedProcess, updatePGIncarnation, error) {
						return store.recoverUpdatePostgres(ctx, start, &updateAllGone{scope: start.intent.Scope, hold: store.hold, reason: updateExitCommit})
					}
					want = errUpdatePGRecoveryLayout
				}
				p, inc, err := launch(t.Context(), start)
				if err != want || p.Handle != nil || inc != (updatePGIncarnation{}) {
					t.Fatalf("unsafe copy returned %v, want %v", err, want)
				}
				assertUpdatePGNoPreflightEffects(t, op)
			})
		}
	}
	t.Run("dirty_recovery", func(t *testing.T) {
		store, start, op, pg := newUpdatePGPreflightFixture(t)
		start.intent.Role = updatePGPermitRole(true)
		start.inventory.walSegmentBytes = 0
		if _, err := os.Stat(store.cell.path("pg")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("recovery fixture must have no readable old database")
		}
		if _, err := store.checkUpdatePGCopy(t.Context(), start, nil, pg); err != nil {
			t.Fatalf("ordinary dirty copy did not reach control admission: %v", err)
		}
		if _, err := os.Stat(filepath.Join(op, "control-ran")); err != nil {
			t.Fatal("ordinary dirty copy did not run the control reader")
		}
	})
}

func TestUpdatePGCopyWALSegment(t *testing.T) {
	for _, row := range []struct {
		name, segment string
		admitted      uint64
		want          error
	}{
		{"exact", "Bytes per WAL segment: 16777216", 16 << 20, nil},
		{"changed", "Bytes per WAL segment: 33554432", 16 << 20, errUpdatePGSystem},
		{"missing", "", 16 << 20, errUpdatePGSystem},
		{"unproved", "", 0, errUpdatePGSystem},
	} {
		t.Run(row.name, func(t *testing.T) {
			store, start, op, pg := newUpdatePGPreflightFixture(t)
			start.intent.Role = updatePGPermitRole(false)
			start.inventory.walSegmentBytes = row.admitted
			tool := store.cell.path("pg_controldata")
			raw, err := os.ReadFile(tool)
			updateHoldCheck(t, err)
			control := strings.Replace(string(raw), "in production", "shut down", 1)
			control += "[ ! -f global/pg_control ] || /bin/cat global/pg_control\n"
			writeUpdateTargetControl(t, &store, start.intent.Program, []byte(control))
			if row.segment != "" {
				updateHoldCheck(t, os.WriteFile(filepath.Join(pg, "global", "pg_control"), []byte(row.segment+"\n"), 0o600))
			}
			if row.want == nil {
				_, err := store.checkUpdatePGCopy(t.Context(), start, nil, pg)
				updateHoldCheck(t, err)
				return
			}
			process, ready, err := store.startUpdatePostgres(t.Context(), start)
			if process.Handle != nil || ready != (updatePGIncarnation{}) || err != row.want {
				t.Fatalf("private start returned %v, want %v", err, row.want)
			}
			if _, err := os.Stat(filepath.Join(op, updatePGConfigDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a segment size refusal created a launch profile")
			}
		})
	}
}

func TestUpdatePGCommitDepartureProof(t *testing.T) {
	for _, row := range []string{"abort", "other_hold", "commit"} {
		t.Run(row, func(t *testing.T) {
			store, start, op, pg := newUpdatePGPreflightFixture(t)
			scope := start.intent.Scope
			gone := &updateAllGone{scope: scope, hold: store.hold, reason: updateExitCommit}
			switch row {
			case "abort":
				gone.reason = updateExitAbort
			case "other_hold":
				gone.hold = new(UpdateHold)
			}
			ctx := t.Context()
			p, inc, err := store.recoverUpdatePostgres(ctx, start, gone)
			if row != "commit" {
				if err != errUpdatePGForeign || p.Handle != nil || inc != (updatePGIncarnation{}) {
					t.Fatalf("invalid recovery departure proof returned %v", err)
				}
				assertUpdatePGNoPreflightEffects(t, op)
			} else if _, err := os.Stat(filepath.Join(op, "control-ran")); err != nil {
				t.Fatal("same-hold commit proof did not reach the control reader")
			}

			config := filepath.Join(op, updatePGConfigDir)
			profile, err := renderUpdatePGConfig(start.inventory.settings, start.roles)
			updateHoldCheck(t, err)
			updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, filepath.Join(config, updatePGSocketDir), profile, false))
			inventory := writeUpdatePGOrdinaryProfile(t, pg)
			inventory.CheckpointID = scope.Operation
			err = store.removeUpdatePGSettings(ctx, scope, updatePGStopResult{
				state: updatePGStopClean, allGone: gone,
			}, inventory)
			_, statErr := os.Stat(filepath.Join(config, updatePGRecoveryHBA))
			if row == "commit" {
				if err != nil || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("same-hold commit proof did not remove settings: %v", err)
				}
			} else if err != errUpdatePGProfile || statErr != nil {
				t.Fatalf("settings removal accepted invalid departure proof: %v", err)
			}
		})
	}
}
