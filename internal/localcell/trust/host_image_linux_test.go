package trust

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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
