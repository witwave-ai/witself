package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

const updateRefused = startRefused + "update_unfinished\n" +
	"witself-service-host: run witself local status with the same root\n"

// setHostUpdate adds what the recovery scope reads and then the state of an
// update, in the bytes of the host entry's own fixture.
func setHostUpdate(t *testing.T, root, state string) {
	t.Helper()
	path := filepath.Join(root, "manifest.json")
	raw, err := os.ReadFile(path)
	var manifest localcell.Manifest
	if err != nil || json.Unmarshal(raw, &manifest) != nil {
		t.Fatal("could not read the fixture manifest")
	}
	manifest.CreatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if raw, err = json.Marshal(manifest); err != nil || os.WriteFile(path, raw, 0600) != nil {
		t.Fatal("could not date the fixture manifest")
	}
	for _, dir := range []string{"pg", "journal"} {
		if os.Mkdir(filepath.Join(root, dir), 0700) != nil {
			t.Fatal("could not create a directory of the fixture cell")
		}
	}
	name := "operations.jsonl"
	var data string
	switch state {
	case "fence":
		name = "maintenance.json"
		data = `{"generation":1,"operation_id":"update-1","since":"2026-01-01T00:00:00Z"}` + "\n"
	case "line":
		data = `{"operation":"update","step":"operation","state":"started","at":"2026-01-01T00:00:00Z","update_id":"update-1"}` + "\n"
	case "damaged":
		data = "no record\n"
	case "torn":
		data = `{"operation":"update"`
	default:
		t.Fatal("unknown update state")
	}
	for path, data := range map[string]string{
		".owner.lock": "", "run/operation.lock": "", "pg/PG_VERSION": "16\n", "journal/" + name: data,
	} {
		if os.WriteFile(filepath.Join(root, path), []byte(data), 0600) != nil {
			t.Fatal("could not write the update state of the fixture cell")
		}
	}
}

// holdHostOwner keeps the operation pair for the whole test. The result waits
// until the host itself has tried for the pair. No earlier step of a start opens
// this file, and a host that is refused before its recovery never does.
func holdHostOwner(t *testing.T, root string) func(*stagedProcess) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".owner.lock")
	if err != nil {
		t.Fatal("could not hold the operation pair")
	}
	t.Cleanup(func() { _ = guard.Close() })
	watch, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal("could not observe the operation pair")
	}
	t.Cleanup(func() { _ = syscall.Close(watch) })
	if _, err := syscall.InotifyAddWatch(watch, filepath.Join(root, ".owner.lock"), syscall.IN_OPEN); err != nil {
		t.Fatal("could not watch the operation pair")
	}
	return func(child *stagedProcess) {
		t.Helper()
		var events [4096]byte
		for limit := time.Now().Add(hostHangLimit); time.Now().Before(limit); time.Sleep(10 * time.Millisecond) {
			if n, err := syscall.Read(watch, events[:]); err == nil && n > 0 {
				return
			} else if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
				t.Fatal("could not read the watch of the operation pair")
			}
			if child.exited() {
				t.Fatal("host exited before it waited for the operation pair")
			}
		}
		t.Fatal("host did not try for the operation pair")
	}
}

// requireNoHostService refuses every record that an admitted host leaves.
func requireNoHostService(t *testing.T, root string) {
	t.Helper()
	for _, name := range []string{"lease.json", "control.sock", "boot.json"} {
		if _, err := os.Lstat(filepath.Join(root, "service", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a host published its service before the end of the update: %s", name)
		}
	}
}

func stopWaitingHost(t *testing.T, root string, child *stagedProcess) {
	t.Helper()
	if child.exited() || child.command.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("could not stop the waiting host")
	}
	assertHostResult(t, child.wait(t), 0, "", "")
	requireNoHostService(t, root)
	requireHostLockFree(t, root)
}

func TestHostUpdateRefused(t *testing.T) {
	binary := buildHost(t)
	for _, state := range []string{"fence", "line", "damaged"} {
		t.Run(state, func(t *testing.T) {
			fixture, _ := stageHost(t, binary, false)
			setHostUpdate(t, fixture.root, state)
			before := fixtureTree(t, fixture.root)
			for range 2 {
				assertHostResult(t, runHost(t, fixture.host, "local"), 6, "", updateRefused)
				assertFixtureTree(t, fixture.root, before)
				requireNoHostService(t, fixture.root)
				requireHostLockFree(t, fixture.root)
			}
		})
	}
}

func TestHostUpdateTorn(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	fixture, _ := stageHost(t, buildHost(t), false)
	setHostUpdate(t, fixture.root, "torn")
	child := observeStopped(t, fixture, fixture.host)
	if child.command.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("could not signal the host beside a torn line")
	}
	requireHostShutdown(t, fixture.root, child)
}

func TestHostUpdateWait(t *testing.T) {
	binary := buildHost(t)
	t.Run("stop", func(t *testing.T) {
		fixture, _ := stageHost(t, binary, false)
		setHostUpdate(t, fixture.root, "fence")
		waitForPair := holdHostOwner(t, fixture.root)
		child := startStagedHost(t, fixture.host, "local", nil, fixture.root)
		waitForPair(child)
		requireNoHostService(t, fixture.root)
		assertHostResult(t, runHost(t, fixture.host, "local"), 7, "", hostBusy)
		requireNoHostService(t, fixture.root)
		stopWaitingHost(t, fixture.root, child)
	})
	t.Run("handover", func(t *testing.T) {
		f := activateHostHandover(t, binary)
		setHostUpdate(t, f.root, "fence")
		waitForPair := holdHostOwner(t, f.root)
		child := startStagedHost(t, f.entry, "local", nil, f.root)
		image := filepath.Join("/proc", strconv.Itoa(child.command.Process.Pid), "exe")
		for limit := time.Now().Add(hostHangLimit); time.Now().Before(limit); time.Sleep(10 * time.Millisecond) {
			if got, err := os.Readlink(image); child.exited() || err == nil && got == f.next.Host {
				break
			}
		}
		if child.exited() {
			t.Fatal("the older program ended instead of handing over")
		}
		checkHandoverImage(t, child, f.next.Host, f.entry)
		// A stop can meet the new image before its signal handler, so the test
		// waits until the new image tries for the pair.
		waitForPair(child)
		stopWaitingHost(t, f.root, child)
	})
}

func TestHostUpdateOtherInstallation(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	setHostUpdate(t, fixture.root, "fence")
	holdHostOwner(t, fixture.root)
	before := fixtureTree(t, fixture.root)
	environment := append(hostEnvironment(t, "local"), localcell.ServiceInstallationEnvironment+"=lc_abcdefghijklmnox")
	child := startStagedHostWith(t, fixture.host, environment, nil, fixture.root)
	assertHostResult(t, child.wait(t), 6, "", identityDiffers)
	assertFixtureTree(t, fixture.root, before)
	requireNoHostService(t, fixture.root)
	requireHostLockFree(t, fixture.root)
}
