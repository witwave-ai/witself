package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func TestHostEntryClosed(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	cell, err := localcell.New(localcell.Config{Root: fixture.root})
	if err != nil {
		t.Fatal("could not construct the stopped cell fixture")
	}
	descriptor, err := cell.ServiceDescriptor()
	if err != nil || descriptor.Root != fixture.root || descriptor.Payload.Host != filepath.Join(fixture.root, "witself-service-host") ||
		descriptor.Payload.Generation != descriptor.InstallationID+"-1" || descriptor.DesiredState != "stopped" ||
		descriptor.UID != strconv.Itoa(os.Geteuid()) || len(descriptor.Payload.Args) != 0 {
		t.Fatal("stopped fixture lacks a valid installation-bound descriptor")
	}
	lock := filepath.Join(fixture.root, ".service-host.lock")
	original, err := os.Lstat(lock)
	if err != nil {
		t.Fatal("missing stable service host lock")
	}
	checkStopped := func(t *testing.T) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(fixture.root, "service", "lease.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("normal launch created a service lease")
		}
		now, err := os.Lstat(lock)
		if err != nil || !os.SameFile(original, now) || original.Mode() != now.Mode() || !original.ModTime().Equal(now.ModTime()) {
			t.Fatal("service host lock changed")
		}
		guard, err := lockfile.AcquireExisting(t.Context(), fixture.root, ".service-host.lock")
		if err != nil || guard.Close() != nil {
			t.Fatal("service host lock unavailable")
		}
	}
	before := fixtureTree(t, fixture.root)
	for _, row := range []struct {
		name, runtime string
		code          int
		stderr        string
	}{
		{"linux_absent", "", 4, runtimeRequired},
		{"linux_wrong", "hosted", 4, runtimeRequired},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkStopped(t)
			child := startStagedHost(t, fixture.host, row.runtime, nil, fixture.root)
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			bound := time.NewTimer(hostHangLimit)
			defer bound.Stop()
			for !child.exited() {
				checkStopped(t)
				select {
				case <-ticker.C:
				case <-child.done:
				case <-bound.C:
					if !child.exited() {
						t.Fatal("staged host exceeded the execution bound")
					}
				}
			}
			checkStopped(t)
			assertHostResult(t, child.result(t), row.code, "", row.stderr)
			assertNoHostRecords(t, fixture.root)
			assertFixtureTree(t, fixture.root, before)
		})
	}
}

func TestHostPostgresEnvironment(t *testing.T) {
	const fixtureMarker = "WITSELF_TEST_HOST_POSTGRES_ENVIRONMENT"
	if os.Getenv(fixtureMarker) == "1" {
		if code := run(nil, os.Stdout, os.Stderr); code != 0 {
			t.Fatal("staged service host did not shut down cleanly")
		}
		for _, name := range []string{"PGSERVICE", "PGSERVICEFILE"} {
			if _, present := os.LookupEnv(name); present {
				t.Fatalf("service host retained %s", name)
			}
		}
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the service host test binary")
	}
	t.Setenv("WITSELF_RUNTIME", "local")
	fixture, _ := stageHost(t, executable, false)
	source, err := os.ReadFile("main.go")
	if err != nil || strings.Count(strings.ReplaceAll(string(source), "\r\n", "\n"), "\n\tlocalcell.ClearPostgresEnvironment()\n\treturn launch(") != 1 {
		t.Fatal("the service host does not drop the login's PostgreSQL settings directly before its launch")
	}
	for _, mode := range []string{"clean", "polluted"} {
		t.Run(mode, func(t *testing.T) {
			environment := append(hostEnvironment(t, "local"), fixtureMarker+"=1")
			if mode == "polluted" {
				environment = append(environment, "PGSERVICE=missing-cell-service", "PGSERVICEFILE="+filepath.Join(t.TempDir(), "missing.conf"))
			}
			child := startStagedHostWith(t, fixture.host, environment, []string{"-test.run=^TestHostPostgresEnvironment$"}, fixture.root)
			waitForStopped(t, fixture, child)
			if child.command.Process.Signal(syscall.SIGTERM) != nil {
				t.Fatal("could not signal stopped host")
			}
			result := child.wait(t)
			if result.code != 0 {
				t.Fatalf("staged host subprocess failed: %s%s", result.stdout, result.stderr)
			}
			requireHostLockFree(t, fixture.root)
		})
	}
}

// Every row gives the permission, so that a helper which goes on becomes the
// staged program and shows it: the refusal is proven, not only a helper that
// ends without a permission.
func TestHostEntryHelperBinding(t *testing.T) {
	binary := buildHost(t)
	fixture, alternate := stageHost(t, binary, true)
	other, _ := stageHost(t, binary, false)
	member := filepath.Join(filepath.Dir(fixture.server), "zz-other")
	if os.Chmod(member, 0755) != nil {
		t.Fatal("could not make the other member executable")
	}
	before, otherBefore := fixtureTree(t, fixture.root), fixtureTree(t, other.root)
	for _, row := range []struct {
		name, root, role, binary string
	}{
		{"linux_non_root_path", filepath.Join(fixture.root, "service"), "server", fixture.server},
		{"linux_relative_root", "local cell", "server", fixture.server},
		{"linux_unclean_root", fixture.root + "/.", "server", fixture.server},
		{"linux_different_root", other.root, "server", other.server},
		{"linux_other_generation", fixture.root, "server", alternate},
		{"linux_worker_as_server", fixture.root, "server", fixture.worker},
		{"linux_server_as_worker", fixture.root, "worker", fixture.server},
		{"linux_other_member", fixture.root, "server", member},
		{"linux_unclean_binary", fixture.root, "server", filepath.Dir(fixture.server) + "/./witself-server"},
		{"linux_unknown_role", fixture.root, "app", fixture.host},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertNoHostRecords(t, fixture.root, other.root)
			args := []string{"--localcell-internal-exec", row.root, row.role, row.binary}
			child := startStagedHost(t, fixture.host, "", args, fixture.root, other.root)
			child.givePermit(t)
			assertHostResult(t, child.wait(t), 125, "", "")
			assertNoHostRecords(t, fixture.root, other.root)
			assertFixtureTree(t, fixture.root, before)
			assertFixtureTree(t, other.root, otherBefore)
		})
	}
}

func TestHostEntryHelperIdentity(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	alias := filepath.Join(t.TempDir(), "ancestor")
	if os.Symlink(filepath.Dir(fixture.root), alias) != nil {
		t.Fatal("could not create the fixture ancestor alias")
	}
	relative, err := filepath.Rel(filepath.Dir(fixture.root), fixture.host)
	if err != nil {
		t.Fatal("could not locate the host beneath the fixture ancestor")
	}
	before := fixtureTree(t, fixture.root)
	for _, row := range []struct {
		name, host string
		permit     bool
		code       int
		stdout     string
	}{
		{"linux_symlinked_ancestor", filepath.Join(alias, relative), true, stagedProgramCode, stagedProgramOutput},
		{"linux_symlinked_ancestor_without_permission", filepath.Join(alias, relative), false, 125, ""},
		{"linux_direct", fixture.host, true, stagedProgramCode, stagedProgramOutput},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := []string{"--localcell-internal-exec", fixture.root, "server", fixture.server}
			child := startStagedHost(t, row.host, "", args, fixture.root)
			if row.permit {
				child.givePermit(t)
			} else {
				child.closePermit(t)
			}
			assertHostResult(t, child.wait(t), row.code, row.stdout, "")
			// The start that launches a helper writes the record, never the helper.
			assertNoHostRecords(t, fixture.root)
			assertFixtureTree(t, fixture.root, before)
		})
	}
}

func liveProcessIdentity(t *testing.T, pid int) string {
	t.Helper()
	start, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatal("could not observe the live helper start time")
	}
	end := bytes.LastIndexByte(start, ')')
	if end < 0 {
		t.Fatal("could not locate the helper start time")
	}
	fields := strings.Fields(string(start[end+1:]))
	if len(fields) <= 19 {
		t.Fatal("could not locate field 22 in the helper process stat")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || ticks == 0 {
		t.Fatal("helper start time was not a positive tick count")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || strings.TrimSpace(string(boot)) == "" {
		t.Fatal("could not observe the fixture boot identity")
	}
	return "linux:" + strings.TrimSpace(string(boot)) + ":" + strconv.FormatUint(ticks, 10)
}

type stagedProcess struct {
	command        *exec.Cmd
	permit         *os.File
	done           chan struct{}
	err            error
	stdout, stderr bytes.Buffer
}

func startStagedHost(t *testing.T, host, targetRuntime string, args []string, roots ...string) *stagedProcess {
	t.Helper()
	return startStagedHostWith(t, host, hostEnvironment(t, targetRuntime), args, roots...)
}

func startStagedHostWith(t *testing.T, host string, environment, args []string, roots ...string) *stagedProcess {
	t.Helper()
	return startStagedHostWithStderr(t, host, environment, args, nil, roots...)
}

func startStagedHostWithStderr(t *testing.T, host string, environment, args []string, stderr io.Writer, roots ...string) *stagedProcess {
	t.Helper()
	child := &stagedProcess{command: exec.Command(host, args...), done: make(chan struct{})}
	child.command.Dir = t.TempDir()
	child.command.Env = environment
	child.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.command.WaitDelay = hostHangLimit
	child.command.Stdout, child.command.Stderr = &child.stdout, &child.stderr
	if stderr != nil {
		child.command.Stderr = io.MultiWriter(&child.stderr, stderr)
	}
	readPermit, writePermit, err := os.Pipe()
	if err != nil {
		t.Fatal("could not open the helper permit pipe")
	}
	defer func() { _ = readPermit.Close() }()
	child.permit = writePermit
	child.command.Stdin = readPermit
	if child.command.Start() != nil {
		_ = writePermit.Close()
		t.Fatal("could not start the staged service host")
	}
	go func() {
		child.err = child.command.Wait()
		close(child.done)
	}()
	t.Cleanup(func() {
		if child.permit != nil {
			_ = child.permit.Close()
		}
		child.stop(t)
		pid := child.command.Process.Pid
		if syscall.Kill(-pid, 0) == nil {
			if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Error("could not terminate a surviving staged process group")
			}
			t.Error("staged service host left a child process")
		}
		if !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			t.Error("staged service host process group survived reaping")
		}
		assertNoStagedProcesses(t, roots)
	})
	return child
}

func (child *stagedProcess) exited() bool {
	select {
	case <-child.done:
		return true
	default:
		return false
	}
}

// givePermit is the byte that lets a helper become its program. A helper that
// has refused by then reads nothing any more.
func (child *stagedProcess) givePermit(t *testing.T) {
	t.Helper()
	if _, err := child.permit.Write([]byte{1}); err != nil && !errors.Is(err, syscall.EPIPE) {
		t.Fatal("could not give the staged helper its permission")
	}
	child.closePermit(t)
}

func (child *stagedProcess) closePermit(t *testing.T) {
	t.Helper()
	if child.permit.Close() != nil {
		t.Fatal("could not close the staged helper permit pipe")
	}
	child.permit = nil
}

func (child *stagedProcess) stop(t *testing.T) {
	t.Helper()
	if child.exited() {
		return
	}
	if err := syscall.Kill(-child.command.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Error("could not terminate the staged host process group")
	}
	if !child.waitForExit() {
		t.Fatal("could not reap the staged service host")
	}
}

func (child *stagedProcess) wait(t *testing.T) hostResult {
	t.Helper()
	if !child.waitForExit() {
		t.Fatal("staged service host exceeded the execution bound")
	}
	return child.result(t)
}

func (child *stagedProcess) waitForExit() bool {
	bound := time.NewTimer(hostHangLimit)
	defer bound.Stop()
	select {
	case <-child.done:
		return true
	case <-bound.C:
		return child.exited()
	}
}

func (child *stagedProcess) result(t *testing.T) hostResult {
	t.Helper()
	return hostResult{hostExitCode(t, child.err), child.stdout.String(), child.stderr.String()}
}

func assertNoStagedProcesses(t *testing.T, roots []string) {
	t.Helper()
	procs, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal("could not inspect process paths after reaping")
	}
	for _, proc := range procs {
		if _, err := strconv.Atoi(proc.Name()); err != nil {
			continue
		}
		for _, link := range []string{"exe", "cwd"} {
			path, err := os.Readlink(filepath.Join("/proc", proc.Name(), link))
			if err != nil {
				continue
			}
			path = strings.TrimSuffix(path, " (deleted)")
			for _, root := range roots {
				if path == root || strings.HasPrefix(path, root+"/") {
					t.Fatal("a process still holds a path below the staged cell root")
				}
			}
		}
	}
}
