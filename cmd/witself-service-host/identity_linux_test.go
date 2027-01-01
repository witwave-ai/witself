package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell"
)

const identityDiffers = "localcell: installation identity differs\n"

func stagedInstallation(t *testing.T, fixture stagedHost) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture.root, "manifest.json"))
	var m localcell.Manifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.InstallationID == "" {
		t.Fatal("could not read the fixture installation")
	}
	return m.InstallationID
}

// A present identity must name this root's installation. The command's own
// start passes the identity after checking it against the manifest.
func TestHostInstallationIdentity(t *testing.T) {
	// The observing control client is a local-runtime client too.
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, row := range []string{"other", "empty", "same"} {
		t.Run(row, func(t *testing.T) {
			// Keep the fixture root within 86 bytes for the control socket
			// even when the gate supplies a long temporary directory.
			short, err := os.MkdirTemp("/tmp", "hi-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.RemoveAll(short); err != nil {
					t.Error(err)
				}
			})
			t.Setenv("TMPDIR", short)
			t.Setenv("GOTMPDIR", "")
			fixture, _ := stageHost(t, binary, false)
			installed := stagedInstallation(t, fixture)
			value := map[string]string{"other": "lc_abcdefghijklmnox", "empty": "", "same": installed}[row]
			if row != "same" && value == installed {
				t.Fatal("fixture identity collides with the row")
			}
			environment := append(hostEnvironment(t, "local"), localcell.ServiceInstallationEnvironment+"="+value)
			if row == "same" {
				child := startStagedHostWith(t, fixture.host, environment, nil, fixture.root)
				waitForStopped(t, fixture, child)
				if child.command.Process.Signal(syscall.SIGTERM) != nil {
					t.Fatal("could not signal the admitted host")
				}
				requireHostShutdown(t, fixture.root, child)
				return
			}
			before := fixtureTree(t, fixture.root)
			child := startStagedHostWith(t, fixture.host, environment, nil, fixture.root)
			assertHostResult(t, child.wait(t), 6, "", identityDiffers)
			assertFixtureTree(t, fixture.root, before)
			requireHostLockFree(t, fixture.root)
		})
	}
}

type unitPather interface {
	SystemdUnitPaths(localcell.ServiceIdentity) (unit, link string)
}

// A unit rendered for one installation, whose program belongs to a root that
// now holds another, must fail under the real user manager and leave the root
// as it was. The row writes one unit file of the current login and removes it.
func TestHostUnitOtherInstallation(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	adapter, ok := localcell.NewServiceAdapter().(unitPather)
	if !ok {
		t.Fatal("native adapter does not name systemd unit paths")
	}
	fixture, _ := stageHost(t, buildHost(t), false)
	installed := stagedInstallation(t, fixture)
	other, err := id.New("lc")
	if err != nil || other == installed {
		t.Fatal("could not choose another installation")
	}
	d := localcell.ServiceDescriptor{Version: 1, InstallationID: other, UID: strconv.Itoa(os.Getuid()), Root: fixture.root,
		Scope: "user", Adapter: "systemd-user", Runtime: "local", DesiredState: "running", ResourceProfile: "unconfigured", Revision: 1,
		Payload: localcell.ServicePayload{Generation: other + "-1", Host: filepath.Join(fixture.root, "witself-service-host"), Args: []string{}}}
	preflight, cancelPreflight := context.WithTimeout(t.Context(), hostHangLimit)
	plan, err := localcell.NewServiceAdapter().Plan(preflight, d)
	preflightErr := preflight.Err()
	cancelPreflight()
	if errors.Is(err, localcell.ErrServiceManagerUnavailable) && preflightErr == nil {
		_, _ = fmt.Fprintln(os.Stderr, "NOT RUN TestHostUnitOtherInstallation: no user manager")
		t.Skip("no user manager")
	}
	if err != nil || !plan.Observation.Available || plan.Observation.Registered {
		if advice := localcell.ServiceDirectoryFailure(err).Message(); advice != "" {
			t.Fatal("user manager preflight failed:", advice)
		}
		t.Fatal("user manager preflight failed")
	}
	unit, _ := adapter.SystemdUnitPaths(d)
	label := filepath.Base(unit)
	rendered, err := localcell.RenderSystemdUserUnit(d)
	if err != nil {
		t.Fatal("could not render the unit")
	}
	var unitInfo os.FileInfo
	var ownershipFailed bool
	systemctl := func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	}
	managerStep := func(parent context.Context, args ...string) ([]byte, error) {
		limit := hostHangLimit
		if args[0] == "stop" {
			limit = 2 * time.Minute
		}
		step, cancel := context.WithTimeout(parent, limit)
		defer cancel()
		raw, err := systemctl(step, args...)
		if step.Err() != nil {
			return nil, step.Err()
		}
		return raw, err
	}
	proveUnit := func(ctx context.Context) (loaded, owned bool) {
		raw, err := managerStep(ctx, "show", label, "--property=LoadState,FragmentPath,DropInPaths", "--no-pager")
		loaded, owned = hostUnitOwned(unit, unitInfo, rendered, raw)
		if err != nil || !owned {
			ownershipFailed = true
			t.Error("could not prove ownership of the test unit; leaving its manager state and unit file")
			return false, false
		}
		return loaded, true
	}
	directories, mkdirErr := createUnitDirectories(filepath.Dir(unit), os.Mkdir)
	t.Cleanup(func() { removeUnitDirectories(t, directories) })
	t.Cleanup(func() {
		if unitInfo == nil || ownershipFailed {
			return
		}
		cleanup := context.WithoutCancel(t.Context())
		if loaded, owned := proveUnit(cleanup); !owned {
			return
		} else if loaded {
			if _, err := managerStep(cleanup, "stop", label); err != nil {
				t.Error("could not stop the test unit")
				return
			}
		}
		if loaded, owned := proveUnit(cleanup); !owned {
			return
		} else if loaded {
			if raw, err := managerStep(cleanup, "reset-failed", label); err != nil && !hostUnitNotLoaded(label, raw, err) {
				t.Error("could not reset the test unit's failed state")
				return
			}
		}
		if _, owned := proveUnit(cleanup); !owned {
			return
		}
		if err := os.Remove(unit); err != nil {
			t.Error("could not remove the test unit file")
			return
		}
		if _, err := managerStep(cleanup, "daemon-reload"); err != nil {
			t.Error("could not reload the manager after removing the test unit")
		}
		raw, err := managerStep(cleanup, "show", label, "--property=ActiveState", "--no-pager")
		if err != nil || string(raw) != "ActiveState=inactive\n" {
			t.Error("could not confirm the test unit left the failed state")
		}
	})
	if mkdirErr != nil {
		t.Fatal("could not create the unit folder")
	}
	file, err := os.OpenFile(unit, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("unit file already exists")
	}
	unitInfo, err = file.Stat()
	_, writeErr := file.Write(rendered)
	if closeErr := file.Close(); err != nil || writeErr != nil || closeErr != nil {
		t.Fatal("could not write the unit file")
	}
	if _, owned := proveUnit(t.Context()); !owned {
		return
	}
	if _, err := managerStep(t.Context(), "daemon-reload"); err != nil {
		t.Fatal("manager did not reload")
	}
	before := fixtureTree(t, fixture.root)
	if _, owned := proveUnit(t.Context()); !owned {
		return
	}
	// A simple unit can report its start before the program refuses.
	since := time.Now().Unix()
	if _, err := managerStep(t.Context(), "start", label); errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("manager did not finish the start request")
	}
	stateCtx, cancelState := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancelState()
	var state string
	for {
		out, err := systemctl(stateCtx, "show", label, "--property=ActiveState,Result,ExecMainStatus", "--no-pager")
		state = string(out)
		if err == nil && bytes.Contains(out, []byte("ActiveState=failed\n")) {
			break
		}
		select {
		case <-stateCtx.Done():
			t.Fatal("unit for another installation did not end")
		case <-time.After(50 * time.Millisecond):
		}
	}
	cancelState()
	if !bytes.Contains([]byte(state), []byte("ExecMainStatus=6\n")) || !bytes.Contains([]byte(state), []byte("Result=exit-code\n")) {
		t.Fatal("unit for another installation did not end with the start refusal")
	}
	// The journal reads a line's unit and invocation from its sender's control
	// group. This program ends at once, so on a busy machine both can be missing
	// for good. The sender's process ID comes from the socket and is always there.
	out, err := managerStep(t.Context(), "show", label, "--property=ExecMainPID", "--value")
	pid := strings.TrimSpace(string(out))
	if number, parseErr := strconv.Atoi(pid); err != nil || parseErr != nil || number <= 1 {
		t.Fatal("could not identify this start of the test unit")
	}
	logCtx, cancelLog := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancelLog()
	for {
		log, err := exec.CommandContext(logCtx, "journalctl", "--no-pager", "-o", "cat", "--since=@"+strconv.FormatInt(since, 10),
			"_UID="+d.UID, "_PID="+pid).Output()
		if err == nil && strings.Contains("\n"+string(log), "\n"+identityDiffers) {
			break
		}
		select {
		case <-logCtx.Done():
			t.Fatal("this unit start did not print the installation identity diagnostic")
		case <-time.After(50 * time.Millisecond):
		}
	}
	assertFixtureTree(t, fixture.root, before)
	requireHostLockFree(t, fixture.root)
}

func hostUnitOwned(unit string, created os.FileInfo, rendered, shown []byte) (loaded, owned bool) {
	state := strings.Split(strings.TrimSuffix(string(shown), "\n"), "\n")
	if len(state) != 3 || !slices.Contains(state, "DropInPaths=") {
		return false, false
	}
	loaded = slices.Contains(state, "LoadState=loaded")
	if loaded {
		if !slices.Contains(state, "FragmentPath="+unit) {
			return false, false
		}
	} else if !slices.Contains(state, "LoadState=not-found") || !slices.Contains(state, "FragmentPath=") {
		return false, false
	}
	info, err := os.Lstat(unit)
	if err != nil || created == nil || !info.Mode().IsRegular() || !os.SameFile(created, info) {
		return false, false
	}
	raw, err := os.ReadFile(unit)
	current, statErr := os.Lstat(unit)
	return loaded, err == nil && statErr == nil && os.SameFile(info, current) && bytes.Equal(raw, rendered)
}

func hostUnitNotLoaded(label string, raw []byte, err error) bool {
	var failure *exec.ExitError
	return errors.As(err, &failure) && strings.TrimSpace(string(raw)) ==
		"Failed to reset failed state of unit "+label+": Unit "+label+" not loaded."
}

type createdUnitDirectory struct {
	path string
	info os.FileInfo
}

// missingDirectories lists missing directory paths, outermost first.
func missingDirectories(dir string) []string {
	var missing []string
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			break
		}
		missing = append(missing, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	slices.Reverse(missing)
	return missing
}

// createUnitDirectories records only directories this call created.
func createUnitDirectories(dir string, mkdir func(string, os.FileMode) error) ([]createdUnitDirectory, error) {
	var created []createdUnitDirectory
	for _, path := range missingDirectories(dir) {
		err := mkdir(path, 0700)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return created, err
		}
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return created, statErr
		}
		if !info.IsDir() {
			return created, errors.New("unit directory path is not a directory")
		}
		if err == nil {
			created = append(created, createdUnitDirectory{path, info})
		}
	}
	return created, nil
}

// removeUnitDirectories removes the recorded directories from the inside out.
func removeUnitDirectories(t *testing.T, created []createdUnitDirectory) {
	t.Helper()
	for i := len(created) - 1; i >= 0; i-- {
		dir := created[i]
		info, err := os.Lstat(dir.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || !os.SameFile(dir.info, info) {
			t.Error("could not prove ownership of a remaining test unit directory")
			continue
		}
		if err := syscall.Rmdir(dir.path); err != nil {
			t.Error("could not remove a test-created unit directory")
		}
	}
}

func TestHostUnitCleanupOwnership(t *testing.T) {
	for _, row := range []string{"loaded", "unloaded", "other_fragment", "drop_in", "replacement", "edited"} {
		t.Run(row, func(t *testing.T) {
			unit := filepath.Join(t.TempDir(), "test.service")
			rendered := []byte("[Service]\n")
			if err := os.WriteFile(unit, rendered, 0600); err != nil {
				t.Fatal(err)
			}
			original, err := os.Lstat(unit)
			if err != nil {
				t.Fatal(err)
			}
			load, fragment, dropIn := "loaded", unit, ""
			switch row {
			case "unloaded":
				load, fragment = "not-found", ""
			case "other_fragment":
				fragment += ".other"
			case "drop_in":
				dropIn = unit + ".d/other.conf"
			case "replacement":
				if err := os.Rename(unit, unit+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(unit, rendered, 0600); err != nil {
					t.Fatal(err)
				}
			case "edited":
				if err := os.WriteFile(unit, []byte("[Unit]\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			properties := fmt.Appendf(nil, "LoadState=%s\nFragmentPath=%s\nDropInPaths=%s\n", load, fragment, dropIn)
			wantOwned := row == "loaded" || row == "unloaded"
			loaded, owned := hostUnitOwned(unit, original, rendered, properties)
			if owned != wantOwned || owned && loaded != (row == "loaded") {
				t.Fatal("fixture ownership proof accepted the wrong unit")
			}
		})
	}
}

func TestHostUnitCleanupDirectories(t *testing.T) {
	parent := t.TempDir()
	raced := filepath.Join(parent, "already-created")
	dir := filepath.Join(raced, "systemd", "user")
	created, err := createUnitDirectories(dir, func(path string, mode os.FileMode) error {
		if path == raced {
			if err := os.Mkdir(path, mode); err != nil {
				return err
			}
		}
		return os.Mkdir(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 || created[0].path != filepath.Dir(dir) || created[1].path != dir {
		t.Fatal("directory creation recorded a directory it did not make or recorded the wrong order")
	}
	removeUnitDirectories(t, created)
	if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("directory cleanup retained a parent it created")
	}
	if info, err := os.Stat(raced); err != nil || !info.IsDir() {
		t.Fatal("directory cleanup removed a directory it did not create")
	}
}
