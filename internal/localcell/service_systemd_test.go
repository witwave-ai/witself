//go:build !windows

package localcell

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func systemdFixture(t *testing.T) (*systemdUserAdapter, ServiceDescriptor, *systemdFixtureManager) {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal("could not make simulated home private")
	}
	runtimeDir := filepath.Join(home, "session")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := ServiceDescriptor{Revision: 1, ResourceProfile: "unconfigured", Version: 1, InstallationID: "fixture-install", UID: "1001", Root: filepath.Join(home, "cell's 日本 space"), Adapter: "systemd-user", Scope: "user", Payload: ServicePayload{Generation: "generation-1", Host: filepath.Join(home, "host's 日本 space"), Args: []string{"run", "--root", filepath.Join(home, "cell's 日本 space")}}, Runtime: "local", DesiredState: "running"}
	c, d := unixServiceFixtureCell(t, "cell's 日本 space", d)
	a := &systemdUserAdapter{uid: d.UID, home: home, runtimeDir: runtimeDir, unitDir: filepath.Join(home, ".config", "systemd", "user"), systemctl: "/fixture/systemctl", busctl: "/fixture/busctl", owned: func(_ string, _ os.FileInfo) bool { return true }}
	m := &systemdFixtureManager{t: t, adapter: a, descriptor: d, cell: c}
	a.removeFile = os.Remove
	a.command = m.command
	a.syncDir = func(path string) error {
		// The older fake does not materialize the enablement link. The
		// filesystem-effect fixture uses the real directory sync here.
		if path == filepath.Join(a.unitDir, "default.target.wants") {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		return syncDirectory(path)
	}
	a.drain = func(_ context.Context, value ServiceDescriptor) error {
		serviceRemovalStopped(t, c, value)
		return nil
	}
	return a, d, m
}

type systemdFixtureModeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i systemdFixtureModeInfo) Mode() os.FileMode { return i.mode }

func systemdFixtureMode(t *testing.T, a *systemdUserAdapter, target string, mode os.FileMode) {
	t.Helper()
	inspect := a.inspectFile
	if inspect == nil {
		inspect = os.Lstat
	}
	a.inspectFile = func(path string) (os.FileInfo, error) {
		info, err := inspect(path)
		if err == nil && path == target {
			return systemdFixtureModeInfo{FileInfo: info, mode: info.Mode()&^os.ModePerm | mode}, nil
		}
		return info, err
	}
}

type systemdFixtureManager struct {
	cell                *Cell
	t                   *testing.T
	adapter             *systemdUserAdapter
	descriptor          ServiceDescriptor
	calls               [][]string
	loaded              bool
	active              bool
	unavailable         bool
	mismatch            string
	failEnable          bool
	disabled            bool
	wrappedBusProperty  bool
	mismatchAfterEnable string
	emptyUserProperty   bool
	failBus             bool
	failExecBus         bool
	failReload          bool
	busLostAfterReload  bool
	busLostAfterEnable  bool
	stayUnloaded        bool
	manageEnablement    bool
	pruneEnablementDir  bool
}

func (m *systemdFixtureManager) command(ctx context.Context, binary string, args ...string) ([]byte, error) {
	// As exec.Cmd.Start in the native runner: a done context starts nothing.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.calls = append(m.calls, append([]string{binary}, args...))
	if m.unavailable {
		return nil, errors.New("fixture unavailable")
	}
	if binary == m.adapter.busctl {
		if m.failBus || (m.failExecBus && args[len(args)-1] != "Version") {
			return nil, errors.New("fixture bus unavailable")
		}
		if args[len(args)-1] == "Version" {
			return []byte(`{"type":"s","data":"fixture"}`), nil
		}
		if args[2] == "call" {
			switch args[6] {
			case "GetUnit":
				if !m.active {
					return nil, &exec.ExitError{Stderr: []byte("org.freedesktop.systemd1.NoSuchUnit: Unit not loaded")}
				}
			case "LoadUnit":
				info, err := os.Lstat(filepath.Join(m.adapter.unitDir, args[8]))
				if err != nil || !info.Mode().IsRegular() {
					return nil, &exec.ExitError{Stderr: []byte("org.freedesktop.systemd1.NoSuchUnit: Unit not loaded")}
				}
			default:
				m.t.Fatal("unexpected fixture manager method")
			}
			return json.Marshal(systemdBusResult{Type: "o", Data: json.RawMessage(`["/org/freedesktop/systemd1/unit/fixture"]`)})
		}
		path := m.descriptor.Payload.Host
		argv := append([]string{path}, m.descriptor.Payload.Args...)
		if m.mismatch == "executable" {
			path += "-foreign"
		}
		if m.mismatch == "arguments" {
			argv = append(argv, "foreign")
		}
		data, _ := json.Marshal([]any{[]any{path, argv, false, 0, 0, 0, 0, 0, 0, 0}})
		if m.wrappedBusProperty {
			data, _ = json.Marshal([]json.RawMessage{data})
		}
		return json.Marshal(systemdBusResult{Type: "a(sasbttttuii)", Data: data})
	}
	if len(args) > 1 && args[1] == "show" {
		if args[2] == "--property=Version" {
			return []byte("fixture\n"), nil
		}
		id, fragment, load, dropins := serviceUnitLabel(m.descriptor), "", "not-found", ""
		if m.loaded {
			fragment = m.adapter.unitPath(m.descriptor)
			load = "loaded"
		}
		switch m.mismatch {
		case "label":
			id = "foreign.service"
		case "fragment":
			fragment += "-foreign"
		case "drop-in":
			dropins = "foreign.conf"
		}
		properties := "Id=" + id + "\nFragmentPath=" + fragment + "\nLoadState=" + load + "\nDropInPaths=" + dropins + "\n"
		if m.emptyUserProperty {
			properties += "User=\n"
		}
		return []byte(properties), nil
	}
	if len(args) > 1 && args[1] == "daemon-reload" {
		if m.failReload {
			return nil, errors.New("fixture reload denied")
		}
		_, err := os.Lstat(m.adapter.unitPath(m.descriptor))
		m.loaded = err == nil && !m.stayUnloaded
		m.failBus = m.busLostAfterReload
		return nil, nil
	}
	if len(args) > 1 && args[1] == "reset-failed" {
		return nil, errors.New("fixture unit not loaded")
	}
	if len(args) > 1 && args[1] == "enable" && m.failEnable {
		return nil, errors.New("fixture registration failure")
	}
	if len(args) > 1 && args[1] == "enable" && m.mismatchAfterEnable != "" {
		m.mismatch = m.mismatchAfterEnable
	}
	if len(args) > 1 && args[1] == "enable" && m.busLostAfterEnable {
		m.failBus = true
	}
	if len(args) > 1 && args[1] == "enable" {
		if m.manageEnablement {
			unit, link := m.adapter.SystemdUnitPaths(m.descriptor)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				return nil, err
			}
			if err := os.Symlink(unit, link); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		}
		if slices.Contains(args, "--now") {
			m.active = true
		}
	}
	if len(args) > 1 && args[1] == "disable" {
		// Some older fixtures create their own link to test path variants.
		_, link := m.adapter.SystemdUnitPaths(m.descriptor)
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if m.pruneEnablementDir {
			if err := os.Remove(filepath.Dir(link)); err != nil {
				return nil, err
			}
		}
		m.disabled = true
		m.active = false
	}
	return nil, nil
}

func TestServiceSystemdBusPropertyMessageEnvelope(t *testing.T) {
	a, d, m := systemdFixture(t)
	m.wrappedBusProperty = true
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
}

func systemdInactiveReloadedFixture(t *testing.T) (*systemdUserAdapter, ServiceDescriptor, *systemdFixtureManager) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	a, d, m := systemdFixture(t)
	if err := a.inspectDirectories(true); err != nil {
		t.Fatal(err)
	}
	unit, err := RenderSystemdUserUnit(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.unitPath(d), unit, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(t.Context(), a.systemctl, "--user", "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	return a, d, m
}

func TestServiceSystemdInactiveUnitUsesLoadUnit(t *testing.T) {
	a, d, m := systemdInactiveReloadedFixture(t)
	if !m.loaded || m.active {
		t.Fatal("fixture must have a freshly reloaded, inactive unit")
	}
	before, err := os.Stat(a.unitPath(d))
	if err != nil {
		t.Fatal(err)
	}
	// Pin the negative branch that the old always-successful fake omitted.
	_, err = m.command(t.Context(), a.busctl, "--user", "--json=short", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "GetUnit", "s", serviceUnitLabel(d))
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(string(exitErr.Stderr), "org.freedesktop.systemd1.NoSuchUnit") {
		t.Fatal("GetUnit incorrectly found an inactive unit in the fixture")
	}
	start := len(m.calls)
	observation, err := a.Inspect(t.Context(), d)
	if err != nil || !observation.Available || !observation.Registered || !observation.Owned {
		t.Fatal("LoadUnit did not inspect the freshly reloaded inactive unit")
	}
	loads, reads := 0, 0
	for _, call := range m.calls[start:] {
		if call[0] == a.busctl && call[3] == "call" {
			if call[7] != "LoadUnit" || call[8] != "s" || call[9] != serviceUnitLabel(d) {
				t.Fatal("inspection used the wrong unit-loading method or signature")
			}
			loads++
		}
		if call[0] == a.busctl && call[len(call)-1] == "ExecStart" {
			reads++
		}
		if call[0] == a.systemctl && call[2] != "show" {
			t.Fatal("inspection mutated manager state")
		}
	}
	after, err := os.Stat(a.unitPath(d))
	if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) || m.active || loads != 1 || reads != 1 {
		t.Fatal("inspection changed the unit or did not load/read it exactly once")
	}
	unit, err := os.ReadFile(a.unitPath(d))
	want, renderErr := RenderSystemdUserUnit(d)
	if err != nil || renderErr != nil || !reflect.DeepEqual(unit, want) {
		t.Fatal("inspection changed the unit bytes")
	}
	_, err = m.command(t.Context(), a.busctl, "--user", "--json=short", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "LoadUnit", "s", "absent.service")
	if !errors.As(err, &exitErr) || !strings.Contains(string(exitErr.Stderr), "org.freedesktop.systemd1.NoSuchUnit") {
		t.Fatal("LoadUnit incorrectly found an absent unit in the fixture")
	}
}

func TestServiceSystemdExecStartReloadRetry(t *testing.T) {
	for _, tc := range []struct {
		name, stderr, step string
		reloadResponse     string
		failures           int
		failReload         bool
		mismatch           bool
		loads, reads       int
		wantErr            error
	}{
		{name: "dbus-error-name", stderr: "org.freedesktop.systemd1.NoSuchUnit", failures: 1, loads: 2, reads: 2},
		{name: "not-loaded-text", stderr: "Unit fixture.service not loaded", failures: 1, loads: 2, reads: 2},
		{name: "retry-exhausted", stderr: "org.freedesktop.systemd1.NoSuchUnit: Unit not loaded", failures: 2, loads: 2, reads: 2, wantErr: ErrServiceManagerUnavailable, step: "inspect:busctl_exec_start"},
		{name: "unrelated-error", stderr: "Access denied", failures: 1, loads: 1, reads: 1, wantErr: ErrServiceManagerUnavailable, step: "inspect:busctl_exec_start"},
		{name: "sanitized-error", stderr: "FIXTURE_SECRET=not loaded", failures: 1, loads: 1, reads: 1, wantErr: ErrServiceManagerUnavailable, step: "inspect:busctl_exec_start"},
		{name: "reload-failure", stderr: "Unit not loaded", failures: 1, failReload: true, loads: 2, reads: 1, wantErr: ErrServiceManagerUnavailable, step: "inspect:busctl_load_unit"},
		{name: "reload-missing-type", stderr: "Unit not loaded", failures: 1, reloadResponse: `{}`, loads: 2, reads: 1, wantErr: ErrServiceOwnershipConflict, step: "inspect:busctl_load_unit"},
		{name: "reload-missing-object", stderr: "Unit not loaded", failures: 1, reloadResponse: `{"type":"o"}`, loads: 2, reads: 1, wantErr: ErrServiceOwnershipConflict, step: "inspect:busctl_load_unit"},
		{name: "retry-argv-mismatch", stderr: "Unit not loaded", failures: 1, mismatch: true, loads: 2, reads: 2, wantErr: ErrServiceOwnershipConflict, step: "inspect:exec_start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, m := systemdInactiveReloadedFixture(t)
			var steps []string
			loads, reads := 0, 0
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				if binary == a.busctl && args[2] == "call" {
					if args[6] != "LoadUnit" {
						t.Fatal("retry did not use LoadUnit")
					}
					loads++
					steps = append(steps, "load")
					if loads == 2 {
						if tc.failReload {
							return nil, &exec.ExitError{Stderr: []byte("fixture reload denied")}
						}
						if tc.reloadResponse != "" {
							return []byte(tc.reloadResponse), nil
						}
						// The retry must use the newly returned object, not the old one.
						return []byte(`{"type":"o","data":["/org/freedesktop/systemd1/unit/reloaded"]}`), nil
					}
				}
				if binary == a.busctl && args[len(args)-1] == "ExecStart" {
					reads++
					steps = append(steps, "read")
					if reads <= tc.failures {
						return []byte("not loaded"), &exec.ExitError{Stderr: []byte(tc.stderr)}
					}
					if reads == 2 && args[4] != "/org/freedesktop/systemd1/unit/reloaded" {
						t.Fatal("retry used the stale object path")
					}
					if tc.mismatch {
						m.mismatch = "arguments"
					}
				}
				return m.command(ctx, binary, args...)
			}
			err := a.inspectExecStart(t.Context(), d)
			if !errors.Is(err, tc.wantErr) || (err != nil && !strings.Contains(err.Error(), tc.step)) {
				t.Fatal("ExecStart retry lost its expected outcome, sentinel, or command step")
			}
			wantSteps := []string{"load", "read", "load", "read"}
			if loads != tc.loads || reads != tc.reads || !reflect.DeepEqual(steps, wantSteps[:tc.loads+tc.reads]) {
				t.Fatal("ExecStart did not perform the exact bounded load/read sequence")
			}
		})
	}
}

func TestServiceSystemdLoadUnitFailuresPreserveSanitizedCause(t *testing.T) {
	for _, tc := range []struct {
		name         string
		loads, reads int
		steps        []string
	}{
		{name: "initial-load", loads: 1, reads: 0, steps: []string{"load"}},
		{name: "retry-load", loads: 2, reads: 1, steps: []string{"load", "read", "load"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, m := systemdInactiveReloadedFixture(t)
			privateHex := strings.Repeat("a", 64)
			const suffix = "load unit refusal tail"
			stderr := "denied " + d.Root + "\n" + a.home + "\n" + privateHex + "\nFIXTURE_SECRET=private-fixture-value\n" + suffix
			var steps []string
			loads, reads := 0, 0
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				if binary == a.busctl && args[2] == "call" {
					if args[6] != "LoadUnit" {
						t.Fatal("inspection did not use LoadUnit")
					}
					loads++
					steps = append(steps, "load")
					if loads == tc.loads {
						return nil, &exec.ExitError{Stderr: []byte(stderr)}
					}
				}
				if binary == a.busctl && args[len(args)-1] == "ExecStart" {
					reads++
					steps = append(steps, "read")
					return nil, &exec.ExitError{Stderr: []byte("org.freedesktop.systemd1.NoSuchUnit: Unit not loaded")}
				}
				return m.command(ctx, binary, args...)
			}
			err := a.inspectExecStart(t.Context(), d)
			if !errors.Is(err, ErrServiceManagerUnavailable) || !strings.Contains(err.Error(), "inspect:busctl_load_unit") {
				t.Fatal("LoadUnit refusal lost its unavailable sentinel or command step")
			}
			for _, private := range []string{d.Root, a.home, privateHex, "FIXTURE_SECRET", "private-fixture-value"} {
				if strings.Contains(err.Error(), private) {
					t.Fatal("LoadUnit refusal exposed an unsanitized diagnostic")
				}
			}
			for _, want := range []string{"<root>", "<home>", "<hex>", "<environment>"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatal("LoadUnit refusal discarded sanitized stderr detail")
				}
			}
			if !strings.HasSuffix(err.Error(), suffix) {
				t.Fatal("LoadUnit refusal discarded its harmless diagnostic suffix")
			}
			if loads != tc.loads || reads != tc.reads || !reflect.DeepEqual(steps, tc.steps) {
				t.Fatal("LoadUnit refusal did not stop at the exact expected load/read sequence")
			}
		})
	}
}

// The unit names its installation on an unquoted line beside the runtime,
// so an identity that would need quoting must never render.
func TestServiceSystemdUnitInstallation(t *testing.T) {
	_, d, _ := systemdFixture(t)
	unit, err := RenderSystemdUserUnit(d)
	if err != nil {
		t.Fatal(err)
	}
	want := "\nEnvironment=WITSELF_RUNTIME=local\nEnvironment=WITSELF_LOCALCELL_INSTALLATION=" + d.InstallationID + "\nExecStart="
	if ServiceInstallationEnvironment != "WITSELF_LOCALCELL_INSTALLATION" || strings.Count(string(unit), "Environment=") != 2 || !strings.Contains(string(unit), want) {
		t.Fatal("unit does not name its installation beside the local runtime")
	}
	for _, id := range []string{"lc a", `lc"a`, `lc\a`, "lc%a", "lc$a", "lc=a", "lc'a", "lc;a", "lc\na", "lc\ta", "lc\x00a", "lc日a"} {
		bad := d
		bad.InstallationID = id
		if unit, err := RenderSystemdUserUnit(bad); unit != nil || !errors.Is(err, ErrServiceOwnershipConflict) {
			t.Fatalf("rendered identity %q that would need quoting", id)
		}
	}
}

func TestServiceSystemdUnitArgumentEscaping(t *testing.T) {
	_, d, _ := systemdFixture(t)
	d.Payload.Args = append(d.Payload.Args, `literal%value$dollar"quoted\slash`)
	unit, err := RenderSystemdUserUnit(d)
	if err != nil {
		t.Fatal(err)
	}
	text := string(unit)
	for _, want := range []string{"Type=simple\n", "Environment=WITSELF_RUNTIME=local\n", "Restart=no\n", "KillMode=mixed\n", "TimeoutStopSec=90s\n", `"literal%%value$$dollar\"quoted\\slash"`, "cell's 日本 space"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing rendered invariant %q", want)
		}
	}
	if strings.Contains(text, "/bin/sh") || strings.Contains(text, "ExecStop=") || strings.Contains(text, "\nUser=") {
		t.Fatal("unit delegates a shell or competing lifecycle")
	}
	d.Payload.Args = append(d.Payload.Args, "bad\nExecStart=foreign")
	if _, err := RenderSystemdUserUnit(d); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("newline injection accepted")
	}
}

func TestServiceSystemdUnitGenerationInvariant(t *testing.T) {
	baseline, next := serviceGenerationRenderPair(t, "systemd-user")
	baselineUnit, err := RenderSystemdUserUnit(baseline)
	if err != nil || len(baselineUnit) == 0 {
		t.Fatal("baseline systemd unit render failed")
	}
	nextUnit, err := RenderSystemdUserUnit(next)
	if err != nil || len(nextUnit) == 0 {
		t.Fatal("alternate systemd unit render failed")
	}
	if !bytes.Equal(baselineUnit, nextUnit) {
		t.Fatal("systemd unit bytes changed with generation")
	}
	if reflect.DeepEqual(windowsTaskImmutable(baseline), windowsTaskImmutable(next)) {
		t.Fatal("immutable descriptor comparison missed the generation change")
	}
}

func TestServiceSystemdPlanIsSideEffectFree(t *testing.T) {
	a, d, m := systemdFixture(t)
	plan, err := a.Plan(context.Background(), d)
	if err != nil || !plan.Observation.Available || plan.Observation.Registered || plan.RequiredPrivilege != "user" {
		t.Fatal("unexpected plan")
	}
	if _, err := os.Lstat(filepath.Join(a.home, ".config")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("plan created registration directory")
	}
	for _, call := range m.calls {
		if len(call) < 3 || (call[0] == a.systemctl && call[2] != "show") || (call[0] == a.busctl && (call[3] != "get-property" || call[len(call)-1] != "Version")) {
			t.Fatal("plan issued mutating command")
		}
	}
}

func TestServiceSystemdUnavailableNamesForegroundFallback(t *testing.T) {
	a, d, m := systemdFixture(t)
	m.unavailable = true
	plan, err := a.Plan(context.Background(), d)
	if !errors.Is(err, ErrServiceManagerUnavailable) || plan.Observation.Reason != "service_manager_unavailable" || plan.Observation.Fallback != "run the installed service host in the foreground" {
		t.Fatal("missing explicit capability outcome")
	}
	if _, err := os.Lstat(filepath.Join(a.home, ".config")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unavailable manager mutated home")
	}
}

func TestServiceSystemdUnitDirectoryResolution(t *testing.T) {
	home, config := t.TempDir(), t.TempDir()
	config, err := filepath.EvalSymlinks(config)
	if err != nil {
		t.Fatal("cannot canonicalize external config fixture")
	}
	missingHome := func() (string, error) { return "", errors.New("fixture HOME absent") }
	passwdHome := func() (string, error) { return home, nil }
	for _, test := range []struct {
		name, config, wantBase, wantUnit string
	}{
		{"passwd-fallback", "", home, filepath.Join(home, ".config", "systemd", "user")},
		{"xdg-home", filepath.Join(home, "config"), home, filepath.Join(home, "config", "systemd", "user")},
		{"xdg-external", filepath.Join(config, "missing"), config, filepath.Join(config, "missing", "systemd", "user")},
		{"relative-xdg-refused", "relative-config", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			gotHome, base, unit := systemdUserDirectories(missingHome, passwdHome, test.config)
			if gotHome != home || base != test.wantBase || unit != test.wantUnit {
				t.Fatal("unit directory resolution differed from explicit home/config contract")
			}
		})
	}
	if gotHome, base, unit := systemdUserDirectories(missingHome, missingHome, ""); gotHome != "" || base != "" || unit != "" {
		t.Fatal("unresolvable home accepted")
	}
}

func TestServiceSystemdCapabilityRequiresUsableStorageAndBus(t *testing.T) {
	for _, failure := range []string{"home-unresolved", "home-missing", "unit-unresolved", "parent-unwritable", "unit-unwritable", "parent-unsearchable", "busctl-unreachable"} {
		t.Run(failure, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			switch failure {
			case "home-unresolved":
				a.home = ""
			case "home-missing":
				a.home = filepath.Join(a.home, "missing-home")
				a.unitDir = filepath.Join(a.home, ".config", "systemd", "user")
			case "unit-unresolved":
				a.unitDir = ""
			case "unit-unwritable":
				if err := a.inspectDirectories(true); err != nil {
					t.Fatal(err)
				}
				a.accessible = func(path string, write bool) bool { return path != a.unitDir || !write }
			case "parent-unwritable":
				a.accessible = func(_ string, write bool) bool { return !write }
			case "parent-unsearchable":
				a.accessible = func(string, bool) bool { return false }
			case "busctl-unreachable":
				m.failBus = true
			}
			if err := a.capability(t.Context()); !errors.Is(err, ErrServiceManagerUnavailable) {
				t.Fatal("direct capability accepted an unavailable manager")
			}
			plan, err := a.Plan(t.Context(), d)
			if !errors.Is(err, ErrServiceManagerUnavailable) || plan.Observation.Available || plan.Observation.Reason != "service_manager_unavailable" || plan.Observation.Fallback != serviceForegroundFallback {
				t.Fatal("unusable capability did not select the explicit foreground fallback")
			}
			if err := a.Apply(t.Context(), plan); !errors.Is(err, ErrServiceManagerUnavailable) {
				t.Fatal("Apply did not repeat capability refusal")
			}
			for _, call := range m.calls {
				if call[0] == a.systemctl && call[2] != "show" {
					t.Fatal("unavailable capability mutated manager state")
				}
			}
			if a.unitDir != "" {
				if _, err := os.Lstat(a.unitPath(d)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unavailable capability wrote a registration")
				}
			}
		})
	}
}

func TestServiceSystemdDirectoryWalkRefusalsAgree(t *testing.T) {
	for _, refusal := range []struct{ name, step string }{
		{"group-writable", "unit_dir_walk:3:mode"},
		{"foreign-owner", "unit_dir_walk:3:owner"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			a, _, _ := systemdFixture(t)
			if err := a.inspectDirectories(true); err != nil {
				t.Fatal(err)
			}
			if refusal.name == "group-writable" {
				systemdFixtureMode(t, a, a.unitDir, 0o770)
			} else {
				a.owned = func(path string, _ os.FileInfo) bool { return path != a.unitDir }
			}
			createErr, recheckErr := a.inspectDirectories(true), a.inspectDirectories(false)
			for _, err := range []error{createErr, recheckErr, a.capability(t.Context())} {
				if !errors.Is(err, ErrServiceOwnershipConflict) || !strings.Contains(err.Error(), refusal.step) {
					t.Fatal("unsafe unit directory lost its ownership sentinel or exact refusal step")
				}
			}
			if createErr.Error() != recheckErr.Error() {
				t.Fatal("create and recheck disagree about the same unsafe unit directory")
			}
			if refusal.name == "group-writable" && !strings.Contains(createErr.Error(), "0770") {
				t.Fatal("directory mode refusal omitted the offending mode bits")
			}
		})
	}
}

// A login with a group-writable default gives test folders that the directory
// walk rightly refuses, so its fixtures state their own mode.
func systemdTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestServiceSystemdDirectoryWalkSyncsParents(t *testing.T) {
	for _, row := range []struct {
		name     string
		create   bool
		existing bool
	}{
		{name: "create_missing", create: true},
		{name: "create_existing", create: true, existing: true},
		{name: "inspect_missing"},
		{name: "inspect_existing", existing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("WITSELF_HOME", t.TempDir())
			base := systemdTempDir(t)
			unitDir := filepath.Join(base, ".config", "systemd", "user")
			if row.existing {
				if err := os.MkdirAll(unitDir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var checked string
			var synced []string
			a := &systemdUserAdapter{
				home: base, unitDir: unitDir,
				owned: func(string, os.FileInfo) bool { return true },
				accessible: func(path string, _ bool) bool {
					checked = path
					return true
				},
				syncDir: func(path string) error {
					if filepath.Dir(checked) != path || checked == base {
						t.Fatal("systemd directory sync did not follow its child's access check")
					}
					rel, err := filepath.Rel(base, path)
					if err != nil {
						t.Fatal(err)
					}
					synced = append(synced, rel)
					return syncDirectory(path)
				},
			}
			if err := a.inspectDirectories(row.create); err != nil {
				t.Fatal(err)
			}
			var want []string
			if row.create {
				want = []string{".", ".config", filepath.Join(".config", "systemd")}
			}
			if !slices.Equal(synced, want) {
				t.Fatalf("systemd directory walk synced %v, want %v", synced, want)
			}
			if !row.create && !row.existing {
				if _, err := os.Lstat(filepath.Join(base, ".config")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("inspection created a configuration directory")
				}
			}
		})
	}
}

func TestServiceSystemdDirectoryWalkSyncFailure(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	base := systemdTempDir(t)
	configDir := filepath.Join(base, ".config")
	a := &systemdUserAdapter{
		home: base, unitDir: filepath.Join(configDir, "systemd", "user"),
		owned: func(string, os.FileInfo) bool { return true },
		syncDir: func(path string) error {
			if path == base {
				return os.ErrPermission
			}
			return syncDirectory(path)
		},
	}
	err := a.inspectDirectories(true)
	if !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "unit_dir_walk:1:sync: permission denied") {
		t.Fatalf("systemd directory walk lost the parent sync error: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(configDir, "systemd")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the directory walk continued after the parent sync failed")
	}
}

func TestServiceSystemdExternalBaseRetry(t *testing.T) {
	a, d, manager := systemdEnablementFixture(t)
	parent := systemdTempDir(t)
	config := filepath.Join(parent, "config")
	home := func() (string, error) { return a.home, nil }
	a.resolveDirectories(home, home, config)
	if a.unitBase != parent {
		t.Fatal("first adapter did not start at the existing external parent")
	}
	a.syncDir = func(path string) error {
		if path == parent {
			if info, err := os.Lstat(config); err != nil || !info.IsDir() {
				t.Fatal("first adapter reached the flush before creating the external config")
			}
			return errors.New("interrupted external config flush")
		}
		return syncDirectory(path)
	}
	plan := ServicePlan{Spec: d, RequiredPrivilege: "user"}
	if err := a.Apply(t.Context(), plan); !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "unit_dir_walk:1:sync: interrupted external config flush") {
		t.Fatalf("first adapter did not interrupt registration at the external config flush: %v", err)
	}

	retry := &systemdUserAdapter{
		uid: a.uid, runtimeDir: a.runtimeDir, systemctl: a.systemctl, busctl: a.busctl,
		owned: a.owned, command: manager.command,
	}
	manager.adapter = retry
	retry.resolveDirectories(home, home, config)
	if retry.unitBase != config {
		t.Fatal("fresh adapter did not start at the interrupted external config")
	}
	var opened, synced bool
	retry.openDirForSync = func(path string) (*os.File, error) {
		opened = true
		return os.Open(path)
	}
	retry.syncDir = func(path string) error {
		if path == parent {
			if _, err := os.Lstat(filepath.Dir(retry.unitDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retry did not flush the external base before making descendants")
			}
			synced = true
		}
		return syncDirectory(path)
	}
	if _, err := retry.Inspect(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	plan, err := retry.Plan(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if opened || synced {
		t.Fatal("Inspect or Plan opened a directory for flush")
	}
	if err := retry.Apply(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if !synced {
		t.Fatal("fresh adapter did not flush the external base's parent")
	}
}

type systemdFixtureDeviceInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i systemdFixtureDeviceInfo) Sys() any { return &i.stat }

func TestServiceSystemdExternalBaseMount(t *testing.T) {
	for _, row := range []struct {
		name      string
		different bool
	}{
		{name: "different_device", different: true},
		{name: "same_device"},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, d, _ := systemdEnablementFixture(t)
			parent := systemdTempDir(t)
			config := filepath.Join(parent, "config")
			if err := os.Mkdir(config, 0o700); err != nil {
				t.Fatal(err)
			}
			home := func() (string, error) { return a.home, nil }
			a.resolveDirectories(home, home, config)
			if row.different {
				a.inspectFile = func(path string) (os.FileInfo, error) {
					info, err := os.Lstat(path)
					if err != nil || path != config {
						return info, err
					}
					stat := *info.Sys().(*syscall.Stat_t)
					stat.Dev++
					return systemdFixtureDeviceInfo{FileInfo: info, stat: stat}, nil
				}
			}
			var parentFlushes int
			var descendantFlushes []string
			systemd := filepath.Dir(a.unitDir)
			a.syncDir = func(path string) error {
				if path == parent {
					parentFlushes++
					return syscall.EINVAL
				}
				if path == config || path == systemd {
					descendantFlushes = append(descendantFlushes, path)
				}
				return syncDirectory(path)
			}
			err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"})
			if row.different {
				if parentFlushes != 0 {
					t.Fatal("registration flushed the external base's parent across a device boundary")
				}
				if err != nil {
					t.Fatal(err)
				}
				if want := []string{config, systemd}; !slices.Equal(descendantFlushes, want) {
					t.Fatalf("registration flushed descendant parents %v, want %v", descendantFlushes, want)
				}
				if info, err := os.Stat(a.unitDir); err != nil || !info.IsDir() {
					t.Fatal("registration did not finish below the external mount")
				}
				return
			}
			if parentFlushes != 1 || !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "unit_dir_walk:0:sync: "+syscall.EINVAL.Error()) {
				t.Fatalf("registration did not refuse the same-device parent flush: flushes %d, error %v", parentFlushes, err)
			}
			if _, err := os.Lstat(filepath.Dir(a.unitDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("registration created descendants after the same-device parent flush failed")
			}
		})
	}
}

func TestServiceSystemdExternalDescendantRetry(t *testing.T) {
	a, d, manager := systemdEnablementFixture(t)
	config := systemdTempDir(t)
	home := func() (string, error) { return a.home, nil }
	a.resolveDirectories(home, home, config)
	if a.unitBase != config {
		t.Fatal("first adapter did not start at the existing external config")
	}
	a.syncDir = func(path string) error {
		if path == config {
			if info, err := os.Stat(filepath.Dir(a.unitDir)); err != nil || !info.IsDir() {
				t.Fatal("first adapter did not create systemd before flushing config")
			}
			return errors.New("interrupted external systemd flush")
		}
		return syncDirectory(path)
	}
	plan := ServicePlan{Spec: d, RequiredPrivilege: "user"}
	if err := a.Apply(t.Context(), plan); !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "unit_dir_walk:1:sync: interrupted external systemd flush") {
		t.Fatalf("first adapter did not interrupt at the external systemd flush: %v", err)
	}
	if _, err := os.Lstat(a.unitDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("first adapter made user after the config flush failed")
	}

	retry := &systemdUserAdapter{
		uid: a.uid, runtimeDir: a.runtimeDir, systemctl: a.systemctl, busctl: a.busctl,
		owned: a.owned, command: manager.command,
	}
	manager.adapter = retry
	retry.resolveDirectories(home, home, config)
	var synced bool
	retry.syncDir = func(path string) error {
		if path == config {
			if _, err := os.Lstat(retry.unitDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fresh adapter did not flush config before making user")
			}
			synced = true
		}
		return syncDirectory(path)
	}
	plan, err := retry.Plan(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := retry.Apply(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if !synced {
		t.Fatal("fresh adapter did not flush config for the interrupted systemd creation")
	}
	if info, err := os.Stat(retry.unitDir); err != nil || !info.IsDir() {
		t.Fatal("fresh adapter did not finish creating user")
	}
}

func TestServiceSystemdExternalDirectoryWalk(t *testing.T) {
	for _, row := range []struct {
		name            string
		existing        bool
		openErr         error
		syncErr         error
		closeBeforeSync bool
		pathOnly        bool // a handle that can be asked for its device but not flushed
		wantErr         string
	}{
		{name: "creation_denied", openErr: os.ErrPermission, wantErr: "unit_dir_walk:1:sync: cannot open local cell directory for sync"},
		{name: "raced_creation", syncErr: os.ErrPermission, wantErr: "unit_dir_walk:1:sync: permission denied"},
		{name: "existing_open_denied", existing: true, openErr: os.ErrPermission},
		{name: "existing_other_open_error", existing: true, openErr: os.ErrNotExist, wantErr: "unit_dir_walk:0:sync: cannot open local cell directory for sync"},
		{name: "existing_sync_denied", existing: true, syncErr: os.ErrPermission, wantErr: "unit_dir_walk:0:sync: permission denied"},
		{name: "existing_handle_stat_error", existing: true, closeBeforeSync: true, wantErr: "unit_dir_walk:0:sync: cannot sync local cell directory"},
		{name: "existing_handle_sync_error", existing: true, pathOnly: true, wantErr: "unit_dir_walk:0:sync: cannot sync local cell directory"},
	} {
		if row.pathOnly && runtime.GOOS != "linux" {
			continue // Only Linux opens a directory by its path alone.
		}
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("WITSELF_HOME", t.TempDir())
			parent := systemdTempDir(t)
			config := filepath.Join(parent, "config")
			if row.existing {
				if err := os.Mkdir(config, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			resolve := func() (string, error) { return home, nil }
			a := &systemdUserAdapter{owned: func(string, os.FileInfo) bool { return true }}
			a.resolveDirectories(resolve, resolve, config)
			a.openDirForSync = func(path string) (*os.File, error) {
				if filepath.Clean(path) == parent {
					if !row.existing {
						if _, err := os.Lstat(config); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("config existed before its parent was opened")
						}
					}
					if row.openErr != nil {
						return nil, row.openErr
					}
					flag := os.O_RDONLY
					if row.pathOnly {
						flag = 0x200000 // O_PATH
					}
					dir, err := os.OpenFile(path, flag, 0)
					if err != nil {
						return nil, err
					}
					if row.name == "raced_creation" {
						// The first lstat missed config, but a second writer wins mkdir.
						if err := os.Mkdir(config, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					if row.closeBeforeSync {
						if err := dir.Close(); err != nil {
							t.Fatal(err)
						}
					}
					return dir, nil
				}
				return os.Open(path)
			}
			a.syncDir = func(path string) error {
				if path == parent {
					if row.openErr != nil {
						t.Fatal("flushed a parent after its open failed")
					}
					return row.syncErr
				}
				return syncDirectory(path)
			}
			if row.closeBeforeSync || row.pathOnly {
				a.syncDir = nil // Use the native path for the invalid parent handle.
			}
			err := a.inspectDirectories(true)
			if row.wantErr == "" {
				if err != nil {
					t.Fatalf("an existing base requires only search access to its parent: %v", err)
				}
				if info, err := os.Stat(a.unitDir); err != nil || !info.IsDir() {
					t.Fatal("walk did not finish creating user after the parent permission exception")
				}
				return
			}
			if row.name == "creation_denied" {
				if _, err := os.Lstat(config); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("created the external config despite the failed parent open")
				}
			}
			if !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), row.wantErr) {
				t.Fatalf("external walk returned %v, want %s", err, row.wantErr)
			}
		})
	}
}

func TestServiceSystemdCapabilityCauseSurvivesPlan(t *testing.T) {
	for _, failure := range []struct{ name, step string }{
		{"runtime-mode", "runtime_dir_mode"},
		{"unit-access", "unit_dir_walk:3:access"},
		{"systemctl-unreachable", "bus:systemctl_show"},
		{"busctl-unreachable", "bus:busctl_version"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			switch failure.name {
			case "runtime-mode":
				systemdFixtureMode(t, a, a.runtimeDir, 0o755)
			case "unit-access":
				if err := a.inspectDirectories(true); err != nil {
					t.Fatal(err)
				}
				a.accessible = func(path string, write bool) bool { return path != a.unitDir || !write }
			case "systemctl-unreachable":
				m.unavailable = true
			case "busctl-unreachable":
				m.failBus = true
			}
			plan, err := a.Plan(t.Context(), d)
			if !errors.Is(err, ErrServiceManagerUnavailable) || !strings.Contains(err.Error(), failure.step) {
				t.Fatal("Plan discarded the exact capability refusal step")
			}
			if plan.Observation.Reason != "service_manager_unavailable" || plan.Observation.Fallback != serviceForegroundFallback || plan.Observation.Available {
				t.Fatal("capability detail changed the closed observation reason or foreground fallback")
			}
			if failure.name == "runtime-mode" && !strings.Contains(err.Error(), "0755") {
				t.Fatal("runtime mode refusal omitted the offending mode bits")
			}
		})
	}
}

func TestServiceSystemdEmptyUserPropertyDoesNotConferOwnership(t *testing.T) {
	a, d, m := systemdFixture(t)
	m.emptyUserProperty = true
	plan, err := a.Plan(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(t.Context(), plan); err != nil {
		t.Fatal("empty manager User property prevented exact current-user registration")
	}
	for _, call := range m.calls {
		for _, arg := range call {
			if strings.HasPrefix(arg, "--property=") && strings.Contains(arg, "User") {
				t.Fatal("ownership inspection still requests the manager User property")
			}
		}
	}
	foreign := d
	foreign.UID = "1002"
	if _, err := a.Inspect(t.Context(), foreign); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("empty User property permitted a foreign process UID")
	}
	if err := a.Remove(t.Context(), d); err != nil {
		t.Fatal("empty User property prevented exact registration cleanup")
	}
}

func TestServiceSystemdRegistrationFailuresAreNotOwnershipConflicts(t *testing.T) {
	for _, failure := range []string{"reload-denied", "enable-denied", "not-found-enable-denied", "bus-after-reload", "exec-bus-unavailable", "bus-after-enable"} {
		t.Run(failure, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			switch failure {
			case "reload-denied":
				m.failReload = true
			case "enable-denied":
				m.failEnable = true
			case "not-found-enable-denied":
				m.stayUnloaded, m.failEnable = true, true
			case "bus-after-reload":
				m.busLostAfterReload = true
			case "exec-bus-unavailable":
				m.failExecBus = true
			case "bus-after-enable":
				m.busLostAfterEnable = true
			}
			plan, err := a.Plan(t.Context(), d)
			if err != nil {
				t.Fatal("capability incorrectly requires registration permission")
			}
			if err := a.Apply(t.Context(), plan); !errors.Is(err, ErrServiceRegistrationFailed) || errors.Is(err, ErrServiceOwnershipConflict) {
				t.Fatal("registration failure was lost or mislabeled as ownership conflict")
			}
		})
	}
}

func TestServiceSystemdLoadedUnitBusFailurePreventsEnableAndRemove(t *testing.T) {
	a, d, m := systemdFixture(t)
	// The Version probe is usable, but the loaded-unit LoadUnit request fails.
	// This reproduces a loaded, never-enabled unit without a failed reload or
	// any disagreement between the create and capability directory walks.
	m.failExecBus = true
	plan, err := a.Plan(t.Context(), d)
	if err != nil {
		t.Fatal("read-only Version probe incorrectly required loaded-unit access")
	}
	err = a.Apply(t.Context(), plan)
	if !errors.Is(err, ErrServiceRegistrationFailed) || !errors.Is(err, ErrServiceManagerUnavailable) ||
		!strings.Contains(err.Error(), "post_reload") || !strings.Contains(err.Error(), "inspect:busctl_load_unit") {
		t.Fatal("post-reload failure lost its registration prefix or loaded-unit bus cause")
	}
	if !m.loaded {
		t.Fatal("fixture manager did not successfully load the written unit")
	}
	if info, err := os.Lstat(a.unitPath(d)); err != nil || !info.Mode().IsRegular() {
		t.Fatal("failed loaded-unit inspection did not retain the unit for diagnostics")
	}
	if err := a.capability(t.Context()); err != nil {
		t.Fatal("the same capability and directory recheck no longer accepts the created tree")
	}
	if err := a.Remove(t.Context(), d); !errors.Is(err, ErrServiceManagerUnavailable) ||
		errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "inspect:busctl_load_unit") {
		t.Fatal("Remove lost the same loaded-unit bus refusal")
	}
	reloads := 0
	for _, call := range m.calls {
		if call[0] != a.systemctl || len(call) < 3 {
			continue
		}
		switch call[2] {
		case "daemon-reload":
			reloads++
		case "enable", "disable":
			t.Fatal("loaded-unit inspection failure enabled or disabled an unverified unit")
		}
	}
	if reloads != 1 {
		t.Fatal("fixture did not complete exactly the initial daemon-reload")
	}
}

func TestServiceSystemdCommandFailuresPreserveSanitizedCause(t *testing.T) {
	for _, failure := range []struct{ command, step string }{
		{"daemon-reload", "daemon_reload"},
		{"enable", "enable_now"},
	} {
		t.Run(failure.command, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			privateHex := strings.Repeat("a", 64)
			stderr := "denied " + d.Root + "\n" + a.home + "\n" + privateHex + "\nFIXTURE_SECRET=private-fixture-value\nmanager failure tail"
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				if binary == a.systemctl && len(args) >= 2 && args[1] == failure.command {
					return nil, &exec.ExitError{Stderr: []byte(stderr)}
				}
				return m.command(ctx, binary, args...)
			}
			plan, err := a.Plan(t.Context(), d)
			if err != nil {
				t.Fatal("read-only capability unexpectedly needs registration permission")
			}
			err = a.Apply(t.Context(), plan)
			prefix := "service_registration_failed: " + failure.step + ": "
			if !errors.Is(err, ErrServiceRegistrationFailed) || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatal("registration command error lost its sentinel or command step")
			}
			detail := strings.TrimPrefix(err.Error(), prefix)
			for _, private := range []string{d.Root, a.home, privateHex, "private-fixture-value"} {
				if strings.Contains(detail, private) {
					t.Fatal("registration command error exposed an unsanitized diagnostic")
				}
			}
			for _, want := range []string{"<root>", "<home>", "<hex>", "manager failure tail"} {
				if !strings.Contains(detail, want) {
					t.Fatal("registration command error omitted its sanitized stderr detail")
				}
			}
			if len(detail) > 400 {
				t.Fatal("registration command error exceeded the diagnostic byte limit")
			}
		})
	}
}

func TestServiceSystemdDiagnosticTailBound(t *testing.T) {
	root, home := "/fixture/home/cell", "/fixture/home"
	privateHex := strings.Repeat("b", 64)
	text := strings.Repeat("prefix ", 100) + root + " " + home + " " + privateHex + "\nFIXTURE_SECRET=private-fixture-value\nfinal diagnostic tail"
	detail := sanitizeServiceSystemdDetail(text, root, home)
	if len(detail) > 400 || !strings.HasSuffix(detail, "final diagnostic tail") {
		t.Fatal("diagnostic did not retain its bounded stderr tail")
	}
	for _, private := range []string{root, home, privateHex, "private-fixture-value"} {
		if strings.Contains(detail, private) {
			t.Fatal("bounded diagnostic exposed private fixture data")
		}
	}
	for _, marker := range []string{"<root>", "<home>", "<hex>"} {
		if !strings.Contains(detail, marker) {
			t.Fatal("bounded diagnostic lost a redaction marker from its tail")
		}
	}
}

func TestServiceSystemdExactRegistrationAndRemovalRetainsData(t *testing.T) {
	a, d, m := systemdFixture(t)
	dataPath := filepath.Join(d.Root, "retained-data")
	if err := os.WriteFile(dataPath, []byte("persistent fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(a.unitPath(d))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatal("registration is not private")
	}
	observation, err := a.Inspect(context.Background(), d)
	if err != nil || !observation.Registered || !observation.Owned {
		t.Fatal("loaded ownership not verified")
	}
	if err := a.Remove(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if !m.disabled {
		t.Fatal("manager registration not disabled")
	}
	if _, err := os.Stat(a.unitPath(d)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unit retained")
	}
	if data, err := os.ReadFile(dataPath); err != nil || string(data) != "persistent fixture" {
		t.Fatal("removal changed durable data")
	}
}

func systemdEnablementFixture(t *testing.T) (*systemdUserAdapter, ServiceDescriptor, *systemdFixtureManager) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	a, d, m := systemdFixture(t)
	m.manageEnablement = true
	a.syncDir = syncDirectory
	return a, d, m
}

func systemdStartCut(t *testing.T, c *Cell, kind string) error {
	t.Helper()
	if kind == "fence" {
		serviceMaintenanceFence(t, c, "Valid")
		return errMaintenanceFenceActive
	}
	line := journalUpdateTestOpen(journalUpdateTestID)
	if kind == "torn" {
		line = strings.TrimSuffix(line, "\n")
	}
	if err := os.WriteFile(c.path("journal", "operations.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if kind == "torn" {
		return nil
	}
	return ErrUpdateOpen
}

func systemdObserveStartEffects(a *systemdUserAdapter, m *systemdFixtureManager, events *[]string) {
	a.writeUnit = func(file *os.File, data []byte) error {
		*events = append(*events, "stage")
		if _, err := file.Write(data); err != nil {
			return err
		}
		return file.Sync()
	}
	a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		if binary == a.systemctl && (args[1] == "daemon-reload" || args[1] == "enable" || args[1] == "disable") {
			*events = append(*events, strings.Join(args[1:], " "))
		}
		return m.command(ctx, binary, args...)
	}
	a.syncDir = func(path string) error {
		name := filepath.Base(path)
		if path == a.home {
			name = "home"
		}
		*events = append(*events, "sync "+name)
		return syncDirectory(path)
	}
}

func systemdEffectPathPresent(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func systemdArmStartCut(t *testing.T, a *systemdUserAdapter, c *Cell, at, kind string) (*error, *[]string) {
	t.Helper()
	var refused error
	var boundaries []string
	if at == "early" || kind == "torn" {
		refused = systemdStartCut(t, c, kind)
	}
	other := unixServiceContender(t, c)
	a.beforeStartEffect = func(effect string) {
		boundaries = append(boundaries, effect)
		if effect != at {
			return
		}
		lock, err := other.own(t.Context(), false)
		if lock != nil {
			_ = lock.Close()
		}
		if err != ErrLocked {
			t.Fatal("Adapter released ownership before the effect")
		}
		refused = systemdStartCut(t, c, kind)
	}
	return &refused, &boundaries
}

func TestServiceSystemdApplyStartGuards(t *testing.T) {
	for _, row := range []struct {
		name                              string
		dirs, pending, unit, loaded, live bool
		effects                           int
	}{
		{name: "early"},
		{name: "unit_directories"},
		{name: "unit_stage", dirs: true, effects: 3},
		{name: "unit_publish", dirs: true, pending: true, effects: 4},
		{name: "unit_reload", dirs: true, unit: true, effects: 5},
		{name: "unit_enable_start", dirs: true, unit: true, loaded: true, effects: 6},
		{name: "unit_enable_sync", dirs: true, unit: true, loaded: true, live: true, effects: 7},
		{name: "healthy", dirs: true, unit: true, loaded: true, live: true, effects: 9},
	} {
		kinds := []string{"line", "fence"}
		if row.name == "healthy" {
			kinds = []string{"clear", "torn"}
		}
		for _, kind := range kinds {
			t.Run(row.name+"/"+kind, func(t *testing.T) {
				a, d, m := systemdEnablementFixture(t)
				unit, link := a.SystemdUnitPaths(d)
				refused, boundaries := systemdArmStartCut(t, a, m.cell, row.name, kind)
				var events []string
				systemdObserveStartEffects(a, m, &events)
				err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"})
				wantEvents := []string{"sync home", "sync .config", "sync systemd", "stage", "sync user", "daemon-reload", "enable --now " + serviceUnitLabel(d), "sync default.target.wants", "sync user"}
				if !slices.Equal(events, wantEvents[:row.effects]) || systemdEffectPathPresent(t, a.unitDir) != row.dirs ||
					systemdEffectPathPresent(t, a.pendingUnitPath(d)) != row.pending || systemdEffectPathPresent(t, unit) != row.unit ||
					systemdEffectPathPresent(t, link) != row.live || m.loaded != row.loaded || m.active != row.live || m.disabled {
					t.Fatalf("Apply effects crossed %s: %v", row.name, events)
				}
				if row.name == "early" && len(*boundaries) != 0 {
					t.Fatal("Apply passed early admission")
				}
				if row.name != "healthy" && *refused == nil {
					t.Fatal("Apply did not reach the selected refusal boundary")
				}
				if !errors.Is(err, *refused) {
					t.Fatalf("Apply returned %v, want %v", err, *refused)
				}
			})
		}
	}
}

func TestServiceSystemdRepairStartGuards(t *testing.T) {
	for _, row := range []struct {
		name, at                string
		existing, dirs, enabled bool
		changed, syncs          bool
	}{
		{name: "early", at: "early"},
		{name: "repair_directories", at: "repair_directories"},
		{name: "repair_enable", at: "repair_enable", dirs: true, changed: true},
		{name: "repair_enable_sync", at: "repair_enable_sync", dirs: true, enabled: true, changed: true},
		{name: "repair_existing_sync", at: "repair_enable_sync", existing: true, dirs: true, enabled: true},
		{name: "healthy_repair", dirs: true, enabled: true, changed: true, syncs: true},
		{name: "healthy_existing", existing: true, dirs: true, enabled: true, syncs: true},
	} {
		kinds := []string{"line", "fence"}
		if row.syncs {
			kinds = []string{"clear", "torn"}
		}
		for _, kind := range kinds {
			t.Run(row.name+"/"+kind, func(t *testing.T) {
				a, d, m := systemdEnablementFixture(t)
				if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
					t.Fatal(err)
				}
				unit, link := a.SystemdUnitPaths(d)
				if !row.existing {
					for _, path := range []string{link, filepath.Dir(link)} {
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
					}
				}
				refused, boundaries := systemdArmStartCut(t, a, m.cell, row.at, kind)
				var events []string
				systemdObserveStartEffects(a, m, &events)
				changed, err := a.RepairEnablement(t.Context(), d)
				var wantEvents []string
				if row.syncs {
					wantEvents = []string{"sync default.target.wants", "sync user"}
				}
				if !slices.Equal(events, wantEvents) || systemdEffectPathPresent(t, filepath.Dir(link)) != row.dirs ||
					systemdEffectPathPresent(t, link) != row.enabled || !m.active || m.disabled {
					t.Fatalf("Repair effects crossed %s: %v", row.name, events)
				}
				if row.enabled {
					if target, err := os.Readlink(link); err != nil || target != unit {
						t.Fatal("Repair did not preserve the owned link")
					}
				}
				if row.name == "early" && len(*boundaries) != 0 {
					t.Fatal("Repair passed early admission")
				}
				if row.at != "" && *refused == nil {
					t.Fatal("Repair did not reach the selected refusal boundary")
				}
				if changed != row.changed || !errors.Is(err, *refused) {
					t.Fatalf("Repair returned %t, %v, want %t, %v", changed, err, row.changed, *refused)
				}
			})
		}
	}
}

func TestServiceSystemdSyncAfterEnable(t *testing.T) {
	for _, row := range []struct{ name, failure, step string }{
		{name: "success"},
		{name: "wants_sync_fails", failure: "default.target.wants", step: "enablement_dir:sync_enabled"},
		{name: "unit_dir_sync_fails", failure: "user", step: "unit_dir:sync_enabled"},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			unit, link := a.SystemdUnitPaths(d)
			var events []string
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				out, err := m.command(ctx, binary, args...)
				if err == nil && binary == a.systemctl && args[1] == "enable" {
					events = append(events, "enable")
				}
				return out, err
			}
			a.syncDir = func(path string) error {
				if m.active {
					name := filepath.Base(path)
					events = append(events, name)
					if name == row.failure {
						return errors.New("fixture sync failure")
					}
				}
				return syncDirectory(path)
			}
			err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"})
			wantEvents := []string{"enable", "default.target.wants", "user"}
			if row.failure == "default.target.wants" {
				wantEvents = wantEvents[:2]
			}
			if !slices.Equal(events, wantEvents) {
				t.Fatalf("enablement sync order was %v, want %v", events, wantEvents)
			}
			if row.step == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), row.step+": fixture sync failure") {
				t.Fatal("post-enable sync failure lost its registration step")
			}
			if target, err := os.Readlink(link); err != nil || target != unit {
				t.Fatal("enablement link missing after Apply")
			}
			if _, err := os.Stat(unit); err != nil || !m.active || m.disabled {
				t.Fatal("Apply undid the running unit after enabling it")
			}
		})
	}
}

func TestServiceSystemdSyncAfterDisable(t *testing.T) {
	for _, row := range []struct {
		name     string
		prune    bool
		failSync bool
	}{
		{name: "directory_retained"},
		{name: "directory_pruned", prune: true},
		{name: "directory_sync_fails_then_retry", failSync: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
				t.Fatal(err)
			}
			m.pruneEnablementDir = row.prune
			unit, link := a.SystemdUnitPaths(d)
			var events []string
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				out, err := m.command(ctx, binary, args...)
				if err == nil && binary == a.systemctl && (args[1] == "disable" || args[1] == "daemon-reload") {
					events = append(events, args[1])
				}
				return out, err
			}
			a.syncDir = func(path string) error {
				if row.failSync && path == filepath.Dir(link) {
					return errors.New("fixture sync failure")
				}
				err := syncDirectory(path)
				if err == nil {
					events = append(events, filepath.Base(path))
				}
				return err
			}
			a.removeFile = func(path string) error {
				events = append(events, "unlink unit")
				return os.Remove(path)
			}
			if row.failSync {
				err := a.Remove(t.Context(), d)
				if !errors.Is(err, ErrServiceRemovalFailed) || !strings.Contains(err.Error(), "enablement_dir:sync_disabled: fixture sync failure") {
					t.Fatalf("remove returned %v after the disablement flush failed", err)
				}
				if !slices.Equal(events, []string{"disable"}) {
					t.Fatalf("remove continued after the disablement flush failed: %v", events)
				}
				if _, err := os.Lstat(unit); err != nil {
					t.Fatal("remove deleted the unit after the disablement flush failed")
				}
				if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("manager did not remove the link before the flush failed")
				}
				row.failSync = false
				events = nil
			}
			if err := a.Remove(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			wantEvents := []string{"disable", "default.target.wants", "unlink unit", "user", "daemon-reload"}
			if row.prune {
				wantEvents = slices.Delete(wantEvents, 1, 2)
			}
			if !slices.Equal(events, wantEvents) {
				t.Fatalf("removal sync order was %v, want %v", events, wantEvents)
			}
			for _, path := range []string{unit, link} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("removal retained the unit or its enablement link")
				}
			}
		})
	}
}

// Observe the scope read immediately before an admission without modifying it.
type removalAdmissionTestContext struct {
	context.Context
	beforeLook func()
}

func (ctx removalAdmissionTestContext) Value(key any) any {
	if _, marker := key.(guardedRemovalKey); marker {
		ctx.beforeLook()
	}
	return ctx.Context.Value(key)
}

func TestServiceSystemdRemoveChecksUpdateAfterDrain(t *testing.T) {
	for _, block := range []struct {
		name  string
		cause error
	}{{"open_line", ErrUpdateOpen}, {"fence", errMaintenanceFenceActive}} {
		t.Run(block.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
				t.Fatal(err)
			}
			unitBefore := unixServiceArtifactSnapshot(t, a.unitDir)
			var cellBefore map[string]serviceMaintenanceEntry
			ctx := removalAdmissionTestContext{Context: WithGuardedRemoval(t.Context()), beforeLook: func() {
				if cellBefore != nil {
					t.Fatal("systemd removal reached the admission more than once")
				}
				serviceRemovalLocksHeld(t, m.cell)
				plantServiceRemovalBlock(t, m.cell, block.cause)
				cellBefore = serviceMaintenanceSnapshot(t, m.cell)
			}}
			err := a.Remove(ctx, d)
			if cellBefore == nil {
				t.Fatal("systemd removal never reached the admission")
			}
			if m.disabled || !reflect.DeepEqual(unitBefore, unixServiceArtifactSnapshot(t, a.unitDir)) {
				t.Fatal("systemd removal disabled the registration or changed its artifacts")
			}
			serviceMaintenanceUnchanged(t, m.cell, cellBefore)
			if !errors.Is(err, ErrRemovalBlocked) || !errors.Is(err, block.cause) || !errors.Is(err, ErrServiceRemovalFailed) {
				t.Fatalf("systemd removal admission returned %v", err)
			}
			serviceRemovalLocksFree(t, m.cell)
		})
	}
}

func TestServiceSystemdRemovePreservesDrainRefusal(t *testing.T) {
	for _, block := range []struct {
		name  string
		cause error
	}{{"open_line", ErrUpdateOpen}, {"fence", errMaintenanceFenceActive}} {
		t.Run(block.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			owner, err := serviceOwner()
			if err != nil {
				t.Fatal("could not identify the fixture owner")
			}
			d.UID, a.uid = owner, owner
			m.descriptor = d
			unixServicePersistDescriptor(t, m.cell, d)
			if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
				t.Fatal(err)
			}
			a.drain = nil
			plantServiceRemovalBlock(t, m.cell, block.cause)
			cellBefore := serviceMaintenanceSnapshot(t, m.cell)
			unitBefore := unixServiceArtifactSnapshot(t, a.unitDir)
			err = a.Remove(WithGuardedRemoval(t.Context()), d)
			if !errors.Is(err, ErrRemovalBlocked) || !errors.Is(err, block.cause) || errors.Is(err, ErrServiceRemovalFailed) {
				t.Fatalf("systemd adapter changed its pre-effect drain refusal: %v", err)
			}
			if m.disabled || !reflect.DeepEqual(unitBefore, unixServiceArtifactSnapshot(t, a.unitDir)) {
				t.Fatal("systemd drain refusal changed the registration")
			}
			serviceMaintenanceUnchanged(t, m.cell, cellBefore)
		})
	}
}

func TestServiceSystemdRemoveLateEnablement(t *testing.T) {
	a, d, m := systemdEnablementFixture(t)
	if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
		t.Fatal(err)
	}
	unit, link := a.SystemdUnitPaths(d)
	restore := true
	a.syncDir = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == filepath.Dir(link) && restore {
			restore = false
			// Simulate a manager enable request that outlived its caller.
			return os.Symlink(unit, link)
		}
		return nil
	}
	m.calls = nil
	err := a.Remove(t.Context(), d)
	if !errors.Is(err, ErrServiceRemovalFailed) || !strings.Contains(err.Error(), "enablement_link:present_after_disable") {
		t.Fatalf("remove did not refuse the late enablement link: %v", err)
	}
	if _, err := os.Lstat(unit); err != nil {
		t.Fatal("remove deleted the unit with its enablement link still present")
	}
	if target, err := os.Readlink(link); err != nil || target != unit {
		t.Fatal("late enablement link did not point to the retained unit")
	}
	if err := a.Remove(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	disables := 0
	for _, call := range m.calls {
		if slices.Equal(call, []string{a.systemctl, "--user", "disable", "--now", serviceUnitLabel(d)}) {
			disables++
		}
	}
	if disables != 2 {
		t.Fatalf("remove issued %d disable commands over two attempts", disables)
	}
	for _, path := range []string{unit, link} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("second removal retained the unit or link")
		}
	}
}

func TestServiceSystemdRemoveRefusesReplacedArtifact(t *testing.T) {
	for _, row := range []struct{ name, step string }{
		{name: "unit", step: "unit_file:content"},
		{name: "link", step: "enablement_link:type"},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
				t.Fatal(err)
			}
			unit, link := a.SystemdUnitPaths(d)
			target := unit
			if row.name == "link" {
				target = link
			}
			const foreign = "fixture foreign replacement"
			replacement := target + ".foreign"
			if err := os.WriteFile(replacement, []byte(foreign), 0o600); err != nil {
				t.Fatal(err)
			}
			drain := a.drain
			replaced := false
			a.drain = func(ctx context.Context, d ServiceDescriptor) error {
				if err := drain(ctx, d); err != nil {
					return err
				}
				if err := os.Rename(replacement, target); err != nil {
					return err
				}
				replaced = true
				return nil
			}
			contender := unixServiceContender(t, m.cell)
			checked := false
			a.inspectFile = func(path string) (os.FileInfo, error) {
				if path == target && replaced {
					lock, err := contender.own(t.Context(), false)
					_ = lock.Close()
					if !errors.Is(err, ErrLocked) {
						t.Fatal("remove inspected the replacement without the operation lock")
					}
					checked = true
				}
				return os.Lstat(path)
			}
			err := a.Remove(t.Context(), d)
			if !checked || !errors.Is(err, ErrServiceOwnershipConflict) || !strings.Contains(err.Error(), row.step) || m.disabled {
				t.Fatalf("remove did not refuse the replaced %s under lock before disabling: %v", row.name, err)
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != foreign {
				t.Fatalf("remove changed the foreign %s", row.name)
			}
		})
	}
}

func TestServiceSystemdLoadedOwnershipConflicts(t *testing.T) {
	for _, mismatch := range []string{"label", "process-uid", "fragment", "drop-in", "executable", "arguments"} {
		t.Run(mismatch, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			plan, err := a.Plan(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Apply(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			m.mismatch = mismatch
			if mismatch == "process-uid" {
				d.UID = "1002"
				plan.Spec = d
			}
			before := len(m.calls)
			if _, err := a.Inspect(context.Background(), d); !errors.Is(err, ErrServiceOwnershipConflict) {
				t.Fatal("foreign registration accepted")
			}
			if err := a.Remove(context.Background(), d); !errors.Is(err, ErrServiceOwnershipConflict) {
				t.Fatal("foreign registration removed")
			}
			if err := a.Apply(context.Background(), plan); !errors.Is(err, ErrServiceOwnershipConflict) {
				t.Fatal("stale plan took over foreign registration")
			}
			for _, call := range m.calls[before:] {
				if len(call) > 2 && (call[2] == "disable" || call[2] == "enable" || call[2] == "daemon-reload" || call[2] == "reset-failed") {
					t.Fatal("ownership conflict caused manager mutation")
				}
			}
		})
	}
}

func TestServiceSystemdForeignFileRefusedBeforeManagerMutation(t *testing.T) {
	a, d, m := systemdFixture(t)
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.inspectDirectories(true); err != nil {
		t.Fatal(err)
	}
	foreign := []byte("[Service]\nExecStart=/foreign\n")
	if err := os.WriteFile(a.unitPath(d), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("foreign file overwritten")
	}
	if err := a.Remove(context.Background(), d); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("foreign file removed")
	}
	got, err := os.ReadFile(a.unitPath(d))
	if err != nil || !reflect.DeepEqual(got, foreign) {
		t.Fatal("foreign file changed")
	}
	if m.disabled {
		t.Fatal("foreign manager registration disabled")
	}
}

func TestServiceSystemdFailedRegistrationRetainsOwnedUnit(t *testing.T) {
	a, d, m := systemdFixture(t)
	m.failEnable = true
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); !errors.Is(err, ErrServiceRegistrationFailed) || !strings.Contains(err.Error(), "enable_now") {
		t.Fatal("enable failure did not retain its fixed registration reason")
	}
	if _, err := os.Stat(a.unitPath(d)); err != nil {
		t.Fatal("owned partial registration removed")
	}
	if m.disabled {
		t.Fatal("partial enabled state disabled")
	}
}

func TestServiceSystemdFailedUnitWriteRemovesOnlyCreatedInode(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		name := "partial"
		if replacement {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			a, d, _ := systemdFixture(t)
			a.writeUnit = func(file *os.File, _ []byte) error {
				if _, err := file.Write([]byte("partial")); err != nil {
					t.Fatal(err)
				}
				if replacement {
					if err := file.Close(); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(file.Name(), file.Name()+".fixture-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file.Name(), []byte("foreign replacement"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return errors.New("fixture write failure")
			}
			plan, err := a.Plan(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Apply(context.Background(), plan); err == nil {
				t.Fatal("write failure accepted")
			}
			if _, err := os.Lstat(a.unitPath(d)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed write left a final unit name")
			}
			pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
			data, err := os.ReadFile(pending)
			if replacement {
				if err != nil || string(data) != "foreign replacement" {
					t.Fatal("failed write did not preserve the foreign private replacement")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed write retained its owned partial private file")
			}
		})
	}
}

func TestServiceSystemdPendingLeftover(t *testing.T) {
	a, d, _ := systemdFixture(t)
	want, err := RenderSystemdUserUnit(d)
	if err != nil || a.inspectDirectories(true) != nil {
		t.Fatal("cannot prepare a partial private unit fixture")
	}
	pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
	if os.WriteFile(pending, want[:len(want)/2], 0o600) != nil {
		t.Fatal("cannot write the partial private unit")
	}
	if a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}) != nil {
		t.Fatal("registration did not replace a leftover private unit")
	}
	final := a.unitPath(d)
	if data, err := os.ReadFile(final); err != nil || !bytes.Equal(data, want) {
		t.Fatal("registration published incorrect final unit bytes")
	}
	if info, err := os.Lstat(final); err != nil || info.Mode() != 0o600 {
		t.Fatal("registration published incorrect final unit mode")
	}
	if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("registration retained a private unit after success")
	}
}

func TestServiceSystemdPendingWrite(t *testing.T) {
	a, d, m := systemdFixture(t)
	pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
	wrote, reloaded := false, false
	a.writeUnit = func(file *os.File, data []byte) error {
		wrote = true
		if file.Name() != pending {
			t.Fatal("registration did not write under the private unit name")
		}
		if _, err := os.Lstat(a.unitPath(d)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("final unit was visible during its write")
		}
		if _, err := file.Write(data); err != nil {
			return err
		}
		return file.Sync()
	}
	a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		if !reloaded && binary == a.systemctl && len(args) > 1 && args[1] == "daemon-reload" {
			reloaded = true
			if _, err := os.Lstat(a.unitPath(d)); err != nil {
				t.Fatal("daemon reload ran before final unit publication")
			}
			if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("daemon reload ran with a private unit still present")
			}
		}
		return m.command(ctx, binary, args...)
	}
	if a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}) != nil {
		t.Fatal("registration of the staged unit failed")
	}
	if !wrote || !reloaded {
		t.Fatal("staged unit test did not observe both write and reload")
	}
}

func TestServiceSystemdPendingLink(t *testing.T) {
	for _, name := range []string{"appeared", "failed"} {
		t.Run(name, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			final := a.unitPath(d)
			pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
			const foreign = "foreign unit"
			a.writeUnit = func(file *os.File, data []byte) error {
				if _, err := file.Write(data); err != nil || file.Sync() != nil {
					t.Fatal("cannot write the link fixture unit")
				}
				if name == "appeared" {
					if err := os.WriteFile(final, []byte(foreign), 0o600); err != nil {
						t.Fatal("cannot publish the competing final unit")
					}
				} else if os.Remove(file.Name()) != nil {
					t.Fatal("cannot remove the link fixture source")
				}
				return nil
			}
			err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"})
			if name == "appeared" {
				if !errors.Is(err, ErrServiceOwnershipConflict) {
					t.Fatal("competing final unit did not produce an ownership conflict")
				}
				if !strings.Contains(err.Error(), "unit_file:link: file exists") {
					t.Fatal("competing final unit lost the path-free link error")
				}
				if data, err := os.ReadFile(final); err != nil || string(data) != foreign {
					t.Fatal("link failure removed or changed the competing final unit")
				}
			} else {
				if !errors.Is(err, ErrServiceRegistrationFailed) || errors.Is(err, ErrServiceOwnershipConflict) {
					t.Fatal("missing private link source did not produce registration failure")
				}
				if !strings.Contains(err.Error(), "unit_file:link: no such file or directory") {
					t.Fatal("missing private link source lost the path-free link error")
				}
				if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing private link source left a final unit")
				}
			}
			if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("link failure retained its owned private unit")
			}
			for _, call := range m.calls {
				if len(call) > 2 && call[0] == a.systemctl && (call[2] == "daemon-reload" || call[2] == "enable") {
					t.Fatal("link failure mutated the service manager")
				}
			}
		})
	}
}

func TestServiceSystemdPendingAlone(t *testing.T) {
	a, d, _ := systemdFixture(t)
	want, err := RenderSystemdUserUnit(d)
	if err != nil || a.inspectDirectories(true) != nil {
		t.Fatal("cannot prepare the unlinked private unit fixture")
	}
	partial := want[:len(want)/2]
	pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
	if os.WriteFile(pending, partial, 0o600) != nil {
		t.Fatal("cannot write the unlinked private unit")
	}
	if observed, err := a.Inspect(t.Context(), d); err != nil || observed.Registered {
		t.Fatal("inspection treated an unlinked private unit as registered")
	}
	if a.Remove(t.Context(), d) != nil {
		t.Fatal("removal refused beside an unlinked private unit")
	}
	if data, err := os.ReadFile(pending); err != nil || !bytes.Equal(data, partial) {
		t.Fatal("removal changed the unlinked private unit")
	}
}

func TestServiceSystemdPendingLinked(t *testing.T) {
	a, d, _ := systemdFixture(t)
	plan := ServicePlan{Spec: d, RequiredPrivilege: "user"}
	if a.Apply(t.Context(), plan) != nil {
		t.Fatal("cannot register the linked private unit fixture")
	}
	final := a.unitPath(d)
	pending := filepath.Join(a.unitDir, ".witself-cell-fixture-install.service.pending")
	if os.Link(final, pending) != nil {
		t.Fatal("cannot simulate a cut after linking the unit")
	}
	if a.Apply(t.Context(), plan) != nil {
		t.Fatal("registration refused a linked private leftover")
	}
	if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("registration retained a linked private leftover")
	}
	if os.Link(final, pending) != nil {
		t.Fatal("cannot simulate a cut before removing the published unit")
	}
	if a.Remove(t.Context(), d) != nil {
		t.Fatal("removal refused a linked private leftover")
	}
	if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("removal retained the final unit name")
	}
	want, err := RenderSystemdUserUnit(d)
	if data, readErr := os.ReadFile(pending); err != nil || readErr != nil || !bytes.Equal(data, want) {
		t.Fatal("removal changed the linked private leftover")
	}
}

func TestServiceSystemdForeignEnablementRefused(t *testing.T) {
	a, d, m := systemdFixture(t)
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.inspectDirectories(true); err != nil {
		t.Fatal(err)
	}
	wants := filepath.Join(a.unitDir, "default.target.wants")
	if err := os.Mkdir(wants, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wants, serviceUnitLabel(d)), []byte("foreign enablement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("foreign enablement accepted")
	}
	if m.disabled {
		t.Fatal("foreign enablement removed")
	}
}

func TestServiceSystemdRechecksOwnershipAfterEnable(t *testing.T) {
	a, d, m := systemdFixture(t)
	m.mismatchAfterEnable = "arguments"
	plan, err := a.Plan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), plan); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("post-enable ownership drift accepted")
	}
	if m.disabled {
		t.Fatal("foreign service disabled during cleanup")
	}
}

func TestServiceSystemdRepairEnablement(t *testing.T) {
	for _, row := range []struct {
		name    string
		changed bool
		wantErr error
		step    string
		syncs   []string
	}{
		{name: "link_present", syncs: []string{"default.target.wants", "user"}},
		{name: "link_present_sync_fails", wantErr: ErrServiceRegistrationFailed, step: "enablement_dir:sync_enabled", syncs: []string{"default.target.wants"}},
		{name: "link_present_disappears_after_sync", wantErr: ErrServiceRegistrationFailed, step: "post_enablement_repair:link", syncs: []string{"default.target.wants", "user"}},
		{name: "link_present_replaced_after_sync", wantErr: ErrServiceOwnershipConflict, step: "enablement_link:target", syncs: []string{"default.target.wants", "user"}},
		{name: "link_missing", changed: true, syncs: []string{"default.target.wants", "user"}},
		{name: "link_foreign", wantErr: ErrServiceOwnershipConflict, step: "enablement_link:type"},
		{name: "owned_link_arrives_before_create", syncs: []string{"default.target.wants", "user"}},
		{name: "link_created_then_disappears_after_sync", changed: true, wantErr: ErrServiceRegistrationFailed, step: "post_enablement_repair:link", syncs: []string{"default.target.wants", "user"}},
		{name: "link_created_unit_dir_sync_fails", changed: true, wantErr: ErrServiceRegistrationFailed, step: "unit_dir:sync_enabled", syncs: []string{"default.target.wants", "user"}},
		{name: "ownership_lost_before_create", wantErr: ErrServiceOwnershipConflict, step: "pre_enablement_repair"},
		{name: "ownership_lost_after_create", changed: true, wantErr: ErrServiceOwnershipConflict, syncs: []string{"default.target.wants", "user"}},
		{name: "maintenance_refuses", wantErr: errMaintenanceFenceActive},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, d, m := systemdEnablementFixture(t)
			if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
				t.Fatal(err)
			}
			unit, link := a.SystemdUnitPaths(d)
			linkPresent := strings.HasPrefix(row.name, "link_present")
			if !linkPresent {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			const foreign = "foreign enablement file"
			switch row.name {
			case "link_present", "link_present_sync_fails", "link_present_disappears_after_sync", "link_present_replaced_after_sync":
				m.unavailable = true
			case "link_missing", "link_created_unit_dir_sync_fails":
				if err := os.Remove(filepath.Dir(link)); err != nil {
					t.Fatal(err)
				}
			case "link_foreign":
				if err := os.WriteFile(link, []byte(foreign), 0o600); err != nil {
					t.Fatal(err)
				}
			case "ownership_lost_before_create":
				m.mismatch = "drop-in"
			case "maintenance_refuses":
				serviceMaintenanceFence(t, m.cell, "Valid")
			}
			var linkBefore os.FileInfo
			if linkPresent || row.name == "link_foreign" {
				var err error
				linkBefore, err = os.Lstat(link)
				if err != nil {
					t.Fatal(err)
				}
			}
			m.calls = nil
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				if binary == a.systemctl && args[1] != "show" {
					t.Fatalf("repair issued a manager mutation: %v", args)
				}
				out, err := m.command(ctx, binary, args...)
				if err == nil && row.name == "owned_link_arrives_before_create" && linkBefore == nil && binary == a.busctl && args[len(args)-1] == "ExecStart" {
					if err := os.Symlink(unit, link); err != nil {
						t.Fatal(err)
					}
					linkBefore, err = os.Lstat(link)
					if err != nil {
						t.Fatal(err)
					}
				}
				return out, err
			}
			var syncs []string
			a.syncDir = func(path string) error {
				syncs = append(syncs, filepath.Base(path))
				if (row.name == "link_present_sync_fails" && path == filepath.Dir(link)) ||
					(row.name == "link_created_unit_dir_sync_fails" && path == a.unitDir) {
					return errors.New("fixture sync failure")
				}
				if err := syncDirectory(path); err != nil {
					return err
				}
				if path == a.unitDir {
					switch row.name {
					case "link_present_disappears_after_sync", "link_created_then_disappears_after_sync", "link_present_replaced_after_sync":
						if err := os.Remove(link); err != nil {
							t.Fatal(err)
						}
						if row.name == "link_present_replaced_after_sync" {
							if err := os.Symlink(unit+".foreign", link); err != nil {
								t.Fatal(err)
							}
						}
						linkBefore = nil
					case "ownership_lost_after_create":
						m.mismatch = "arguments"
					}
				}
				return nil
			}

			changed, err := a.RepairEnablement(t.Context(), d)
			if linkPresent && len(m.calls) != 0 {
				t.Fatalf("repair with an existing link issued %d manager commands", len(m.calls))
			}
			if changed != row.changed || !errors.Is(err, row.wantErr) || (row.step != "" && (err == nil || !strings.Contains(err.Error(), row.step))) {
				t.Fatalf("repair returned changed=%t and error %v, want changed=%t and %v", changed, err, row.changed, row.wantErr)
			}
			if !slices.Equal(syncs, row.syncs) {
				t.Fatalf("repair sync order was %v, want %v", syncs, row.syncs)
			}
			if !m.active || m.disabled {
				t.Fatal("repair changed the running manager state")
			}
			switch row.name {
			case "link_present", "link_present_sync_fails", "link_missing", "owned_link_arrives_before_create", "link_created_unit_dir_sync_fails", "ownership_lost_after_create":
				if target, err := os.Readlink(link); err != nil || target != unit {
					t.Fatal("repair did not retain the link to the unit")
				}
			case "link_present_replaced_after_sync":
				if target, err := os.Readlink(link); err != nil || target != unit+".foreign" {
					t.Fatal("repair changed the replacement link")
				}
			case "link_foreign":
				if data, err := os.ReadFile(link); err != nil || string(data) != foreign {
					t.Fatal("repair changed the foreign file")
				}
			default:
				if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed repair created an enablement link")
				}
			}
			if linkBefore != nil {
				if after, err := os.Lstat(link); err != nil || !os.SameFile(linkBefore, after) {
					t.Fatal("repair replaced an existing enablement path")
				}
			}
		})
	}
}

func TestServiceSystemdRepairEnablementOwnerLock(t *testing.T) {
	a, d, m := systemdEnablementFixture(t)
	if err := a.Apply(t.Context(), ServicePlan{Spec: d, RequiredPrivilege: "user"}); err != nil {
		t.Fatal(err)
	}
	_, link := a.SystemdUnitPaths(d)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	defer serviceRemovalHoldHost(t, m.cell)()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	holder := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOperationLockHelperProcess$", "--", "localcell-lock-helper", "hold", d.Root)
	holder.Env = []string{}
	input, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	output, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = holder.Process.Kill()
		_ = holder.Wait()
	})
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatal("holder did not acquire the operation lock")
	}

	m.calls = nil
	changed, err := a.RepairEnablement(t.Context(), d)
	if changed || err != ErrLocked {
		t.Fatal("repair took effect while another owner held the operation lock")
	}
	if len(m.calls) != 0 {
		t.Fatal("repair queried the manager while another owner held the operation lock")
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("repair recreated the link while another owner held the operation lock")
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := holder.Wait(); err != nil {
		t.Fatal(err)
	}
	other := unixServiceContender(t, m.cell)
	a.syncDir = func(path string) error {
		probe, err := other.own(t.Context(), false)
		if probe != nil {
			_ = probe.Close()
		}
		if err != ErrLocked {
			t.Fatal("repair released the operation lock before the enablement flush")
		}
		return syncDirectory(path)
	}
	changed, err = a.RepairEnablement(t.Context(), d)
	if !changed || err != nil {
		t.Fatal("repair could not take the free operation lock while the service host held its lock")
	}
}

func TestServiceSystemdRejectsRootAndNonlocalSelection(t *testing.T) {
	_, d, _ := systemdFixture(t)
	for _, mutate := range []func(*ServiceDescriptor){func(d *ServiceDescriptor) { d.UID = "0" }, func(d *ServiceDescriptor) { d.Runtime = "" }, func(d *ServiceDescriptor) { d.Scope = "system" }, func(d *ServiceDescriptor) { d.Payload.Host = "relative-host" }, func(d *ServiceDescriptor) { d.InstallationID = "../foreign" }} {
		candidate := d
		mutate(&candidate)
		if _, err := RenderSystemdUserUnit(candidate); !errors.Is(err, ErrServiceOwnershipConflict) {
			t.Fatal("unsafe scope accepted")
		}
	}
}
