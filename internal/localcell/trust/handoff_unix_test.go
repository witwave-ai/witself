//go:build !windows

package trust

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"
)

var handoffHostBuild struct {
	once sync.Once
	body []byte
	err  error
}

const handoffFixtureHostSource = `package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		os.Exit(1)
	}
	fmt.Println("input closed")
}
`

func handoffFixtureHost(t *testing.T) []byte {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("NOT_RUN go_unavailable_for_process_fixture")
	}
	handoffHostBuild.once.Do(func() {
		dir := t.TempDir()
		source := filepath.Join(dir, "fixture.go")
		binary := filepath.Join(dir, "fixture-host")
		if err := os.WriteFile(source, []byte(handoffFixtureHostSource), 0600); err != nil {
			handoffHostBuild.err = errors.New("fixture_source_write_failed")
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, goTool, "build", "-o", binary, source)
		if err := cmd.Run(); err != nil {
			handoffHostBuild.err = errors.New("fixture_host_build_failed_or_timed_out")
			return
		}
		handoffHostBuild.body, err = os.ReadFile(binary)
		if err != nil {
			handoffHostBuild.err = errors.New("fixture_host_read_failed")
		}
	})
	if handoffHostBuild.err != nil {
		t.Fatal(handoffHostBuild.err)
	}
	return handoffHostBuild.body
}

func TestRetireRunningFixtureHostIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT_RUN process_executable_identity_unavailable_on_host")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	body := handoffFixtureHost(t)
	t.Run("present_executable_after_replacement", func(t *testing.T) {
		testRetireRunningFixtureHostIdentity(t, body, false)
	})
	t.Run("recorded_executable_after_replacement", func(t *testing.T) {
		testRetireRunningFixtureHostIdentity(t, body, true)
	})
}

func testRetireRunningFixtureHostIdentity(t *testing.T, body []byte, runRecorded bool) {
	t.Helper()
	f := payloadInput(t)
	manifest, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("fixture manifest parse failed")
	}
	manifest.ReleaseSequence = 2
	manifest.Platforms[0].Arch = runtime.GOARCH
	f.v.options.Arch = runtime.GOARCH
	foundHost := false
	for i := range manifest.Platforms[0].Components {
		component := &manifest.Platforms[0].Components[i]
		if component.Role != "service_host" {
			continue
		}
		foundHost = true
		entry := &component.Inventory[0]
		entry.Size, entry.SHA256 = uint64(len(body)), digestBytes(body)
		archive := payloadArchive(t, entry.Path, body)
		component.Archive.Size, component.Archive.SHA256 = uint64(len(archive)), digestBytes(archive)
		if os.WriteFile(f.archives[component.Role], archive, 0600) != nil {
			t.Fatal("fixture host archive write failed")
		}
	}
	if !foundHost {
		t.Fatal("fixture lacks host component")
	}
	release, _ := verifierFixtureKey(t, "release-1")
	f.set.Document, f.set.Envelope = verifierSign(t, manifest, "component_set", release)
	manifest, err = ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("signed fixture manifest parse failed")
	}
	f.components = manifest.Platforms[0].Components
	if out := f.v.AcceptSet(f.set.Document, f.set.Envelope, f.components); !out.Accepted {
		t.Fatalf("fixture host acceptance: %s", out.Reason)
	}
	first, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatalf("fixture host stage: %s", reasonOf(err))
	}
	payload, receipt, err := Activate(t.Context(), f.root, first.Name, f.clock)
	if err != nil || VerifyPayloadIdentity(payload, receipt) != nil {
		t.Fatal("fixture host activation failed")
	}
	// Keep the recorded inode allocated even in the row that never runs it.
	original, err := os.Open(payload.Host)
	if err != nil {
		t.Fatal("fixture original executable unavailable")
	}
	t.Cleanup(func() { _ = original.Close() })
	info, err := original.Stat()
	if err != nil {
		t.Fatal("fixture original executable stat failed")
	}
	var child *exec.Cmd
	if runRecorded {
		child = startHandoffFixtureHost(t, payload)
	}
	replacement := filepath.Join(f.root, "replacement-host")
	mode := info.Mode().Perm()
	if os.WriteFile(replacement, body, mode) != nil || os.Chmod(replacement, mode) != nil || os.Rename(replacement, payload.Host) != nil {
		t.Fatal("fixture identical executable replacement failed")
	}
	present, err := readHostIdentity(payload.Host)
	if err != nil || present.Inode == receipt.Identity.Inode || present.Device != receipt.Identity.Device ||
		present.Size != receipt.Identity.Size || present.Digest != receipt.Identity.Digest {
		t.Fatal("fixture replacement must have a different inode and identical contents")
	}
	want := receipt.Identity
	if !runRecorded {
		want = present
		child = startHandoffFixtureHost(t, payload)
	}
	loaded, err := os.Stat(filepath.Join("/proc", strconv.Itoa(child.Process.Pid), "exe"))
	if err != nil {
		t.Fatal("fixture process executable unavailable")
	}
	running, err := hostFileIdentity(nil, loaded)
	if err != nil || running.Device != want.Device || running.Inode != want.Inode {
		t.Fatal("fixture process must run the expected executable inode")
	}

	f = payloadNext(t, f, 3)
	second, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatalf("next fixture host stage: %s", reasonOf(err))
	}
	if _, _, err := Activate(t.Context(), f.root, second.Name, f.clock); err != nil {
		t.Fatalf("next fixture activation: %s", reasonOf(err))
	}
	journal, err := loadHandoff(f.root)
	if err != nil || journal.Generations[first.Name].State != "superseded" {
		t.Fatal("running generation not retained as superseded")
	}
	if err := Retire(t.Context(), f.root, first.Name); !errors.Is(err, ReasonGenerationReferenced) {
		t.Fatalf("running executable identity not protected: got %s, want %s", reasonOf(err), ReasonGenerationReferenced)
	}
	if _, err := LoadGeneration(f.root, first.Name); err != nil {
		t.Fatal("retirement refusal damaged running generation")
	}
}

func startHandoffFixtureHost(t *testing.T, payload ServicePayload) *exec.Cmd {
	t.Helper()
	// The cleanup releases the child through stdin after the test context ends.
	child := exec.Command(payload.Host, payload.Args...)
	child.Env = []string{}
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal("fixture host input pipe failed")
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal("fixture host output pipe failed")
	}
	if err := child.Start(); err != nil {
		_ = input.Close()
		t.Fatal("fixture host start failed")
	}
	scanner := bufio.NewScanner(stdout)
	readyConfirmed := false
	t.Cleanup(func() {
		watchdog := time.AfterFunc(30*time.Second, func() { _ = child.Process.Kill() })
		defer watchdog.Stop()
		closeErr := input.Close()
		if !readyConfirmed {
			_ = child.Process.Kill()
			_ = child.Wait()
			return
		}
		closed := scanner.Scan() && scanner.Text() == "input closed"
		if waitErr := child.Wait(); closeErr != nil || !closed || waitErr != nil {
			t.Error("fixture host did not acknowledge input closure and exit cleanly")
		}
	})
	ready := make(chan bool, 1)
	go func() {
		ready <- scanner.Scan() && scanner.Text() == "ready"
	}()
	select {
	case readyConfirmed = <-ready:
		if !readyConfirmed {
			t.Fatal("fixture host did not report ready")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fixture host readiness timeout")
	}
	return child
}
