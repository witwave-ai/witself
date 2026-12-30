package trust

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

const runningImageHelperArgument = "read-running-image-twice"

type runningImageReading struct {
	Path  string
	Image HostIdentity
}

func TestRunningImage(t *testing.T) {
	t.Run("own", func(t *testing.T) {
		path, err := os.Executable()
		if err != nil {
			t.Fatal("I1 could not identify the test executable")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("I1 could not read the named executable")
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal("I1 could not stat the named executable")
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || info.Size() != int64(len(data)) {
			t.Fatal("I1 could not establish the named file identity")
		}
		sum := sha256.Sum256(data)
		want := HostIdentity{Device: uint64(stat.Dev), Inode: uint64(stat.Ino), Size: info.Size(), Digest: hex.EncodeToString(sum[:])}
		got, err := readLoadedHost(loadedHostLink)
		if err != nil || got != want {
			t.Fatalf("I1 kernel image differs from the named executable: %s", reasonOf(err))
		}
	})
	t.Run("renamed", func(t *testing.T) {
		checkRunningImageAfterUnlink(t, true)
	})
	t.Run("deleted", func(t *testing.T) {
		checkRunningImageAfterUnlink(t, false)
	})
}

func checkRunningImageAfterUnlink(t *testing.T, replace bool) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("I6 %s could not identify the executable to copy", t.Name())
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatalf("I6 %s could not read the executable to copy", t.Name())
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("I6 %s could not resolve the directory of the copy", t.Name())
	}
	path := filepath.Join(dir, "image")
	if os.WriteFile(path, data, 0700) != nil {
		t.Fatalf("I6 %s could not copy the test executable", t.Name())
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-test.run=^TestRunningImageHelper$", "--", runningImageHelperArgument)
	cmd.Env = []string{"TMPDIR=" + dir}
	childInput, input, err := os.Pipe()
	if err != nil {
		t.Fatalf("I6 %s could not open helper input", t.Name())
	}
	defer func() {
		_ = childInput.Close()
		_ = input.Close()
	}()
	output, childOutput, err := os.Pipe()
	if err != nil {
		t.Fatalf("I6 %s could not open helper output", t.Name())
	}
	defer func() {
		_ = output.Close()
		_ = childOutput.Close()
	}()
	cmd.Stdin, cmd.Stdout = childInput, childOutput
	if cmd.Start() != nil {
		t.Fatalf("I6 %s could not start the helper", t.Name())
	}
	_ = childInput.Close()
	_ = childOutput.Close()
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	scanner := bufio.NewScanner(output)
	read := func(which string) runningImageReading {
		var reading runningImageReading
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &reading) != nil {
			t.Fatalf("I6 %s helper did not report its %s kernel image", t.Name(), which)
		}
		if reading.Path != path {
			t.Fatalf("I6 %s helper reported the wrong %s executable name", t.Name(), which)
		}
		if reading.Image.Size != int64(len(data)) || reading.Image.Digest != digest {
			t.Fatalf("I6 %s helper reported the wrong %s image bytes", t.Name(), which)
		}
		return reading
	}
	before := read("first")
	if replace {
		replacement := path + ".replacement"
		if os.WriteFile(replacement, []byte("different"), 0700) != nil || os.Rename(replacement, path) != nil {
			t.Fatal("I6 renamed could not replace the executable name")
		}
	} else if os.Remove(path) != nil {
		t.Fatal("I6 deleted could not remove the executable name")
	}
	if _, err := io.WriteString(input, "again\n"); err != nil {
		t.Fatalf("I6 %s could not resume the helper", t.Name())
	}
	if after := read("second"); before.Image != after.Image {
		t.Fatalf("I6 %s the loaded identity changed after unlinking", t.Name())
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatalf("I6 %s helper did not exit cleanly", t.Name())
	}
}

func TestRunningImageHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" || os.Args[len(os.Args)-1] != runningImageHelperArgument {
		return
	}
	emit := func(which string) {
		path, pathErr := os.Executable()
		image, imageErr := readLoadedHost(loadedHostLink)
		if pathErr != nil || imageErr != nil {
			t.Fatalf("I6 helper could not obtain its %s image", which)
		}
		if json.NewEncoder(os.Stdout).Encode(runningImageReading{Path: path, Image: image}) != nil {
			t.Fatalf("I6 helper could not report its %s image", which)
		}
	}
	emit("first")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatal("I6 helper did not receive the second-read request")
	}
	emit("second")
}

func TestObserveRunningHostProcess(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the observation helper executable")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("could not read the observation helper executable")
	}
	// The signed program and the other one differ in their last byte only.
	other := append(bytes.Clone(data), 1)
	data = append(data, 0)
	previous, active := runningHostProcessFixtures(t, data)
	entryTestLink(t, active.root, installationEntryName, filepath.Join("payload", active.generation.Name, active.generation.Host))
	before, err := readHostIdentity(previous.host)
	now, activeErr := readHostIdentity(active.host)
	if err != nil || activeErr != nil || previous.host == active.host ||
		before.Size != now.Size || before.Digest != now.Digest {
		t.Fatal("the generation fixtures do not have identical programs at distinct paths")
	}
	t.Run("identical_predecessor", func(t *testing.T) {
		runHostObservationHelper(t, previous, "", active.host)
	})
	t.Run("replaced_after_load", func(t *testing.T) {
		// Run the helper with different bytes at the active path. Once the helper
		// has loaded, it exchanges that file for the genuine, signed program.
		original := filepath.Join(active.root, "genuine-host")
		dir := filepath.Dir(active.host)
		info, err := os.Stat(dir)
		if err != nil || os.Chmod(dir, 0700) != nil {
			t.Fatal("could not open the fixture directory for replacement")
		}
		if os.Rename(active.host, original) != nil ||
			os.WriteFile(active.host, other, 0700) != nil ||
			os.Chmod(dir, info.Mode().Perm()) != nil {
			t.Fatal("could not install the different program")
		}
		runHostObservationHelper(t, active, original, "")
	})
}

func runningHostProcessFixtures(t *testing.T, data []byte) (hostStartFixture, hostStartFixture) {
	t.Helper()
	f := payloadInput(t)
	set, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("could not parse the host fixture set")
	}
	set.ReleaseSequence++
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		if component.Role != "service_host" {
			continue
		}
		member := &component.Inventory[0]
		member.Size, member.SHA256 = uint64(len(data)), digestBytes(data)
		archive := payloadArchive(t, member.Path, data)
		component.Archive.Size, component.Archive.SHA256 = uint64(len(archive)), digestBytes(archive)
		if os.WriteFile(f.archives[component.Role], archive, 0600) != nil {
			t.Fatal("could not write the executable fixture archive")
		}
	}
	release, _ := verifierFixtureKey(t, "release-1")
	f.set.Document, f.set.Envelope = verifierSign(t, set, "component_set", release)
	parsed, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("could not parse the signed fixture set")
	}
	f.components = parsed.Platforms[0].Components
	if out := f.v.AcceptSet(f.set.Document, f.set.Envelope, f.components); !out.Accepted {
		t.Fatalf("could not accept the executable fixture: %s", out.Reason)
	}
	stageAndActivate := func(f payloadFixtureInput) hostStartFixture {
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("could not stage the executable fixture: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("could not activate the executable fixture: %s", reasonOf(err))
		}
		return hostStartFixtureFor(f.root, g)
	}
	previous := stageAndActivate(f)
	active := stageAndActivate(payloadNext(t, f, set.ReleaseSequence+1))
	return previous, active
}

func runHostObservationHelper(t *testing.T, f hostStartFixture, original, next string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.host, "-test.run=^TestHostObservationHelper$", "--", "observe-running-host", f.root, f.generation.Name, original, next)
	cmd.Env = []string{"TMPDIR=" + f.root}
	if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), hostObservationDone+"\n") {
		t.Fatalf("host observation helper failed: %s", output)
	}
}

const hostObservationDone = "host observation compared"

func TestHostObservationHelper(t *testing.T) {
	if len(os.Args) != 8 || os.Args[2] != "--" || os.Args[3] != "observe-running-host" {
		return
	}
	root, generation, original, next := os.Args[4], os.Args[5], os.Args[6], os.Args[7]
	name, err := os.Executable()
	if err != nil {
		t.Fatal("could not identify the running observation helper")
	}
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil {
		t.Fatal("could not acquire the fixture host lock")
	}
	defer func() { _ = guard.Close() }()
	if original != "" {
		dir := filepath.Dir(name)
		info, err := os.Stat(dir)
		if err != nil || os.Chmod(dir, 0700) != nil || os.Rename(original, name) != nil ||
			os.Chmod(dir, info.Mode().Perm()) != nil {
			t.Fatal("could not restore the genuine program after the helper loaded")
		}
		if _, err := ObserveHostStart(t.Context(), root, generation, name); err != nil {
			t.Fatalf("the restored named program did not pass full observation: %s", reasonOf(err))
		}
	}
	got, err := ObserveRunningHost(t.Context(), root, generation, name, false)
	if next != "" {
		requireHandoverStart(t, got, err, next)
	} else {
		requireRunningRefusal(t, "loaded program", got, err, ReasonPayloadIdentity)
	}
	fmt.Println(hostObservationDone)
}
