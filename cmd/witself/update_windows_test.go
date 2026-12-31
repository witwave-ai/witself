package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func updateTestInstallation(t *testing.T, dir string) string {
	t.Helper()
	updateTestFile(t, filepath.Join(dir, "ws.exe"))
	return updateTestFile(t, filepath.Join(dir, "witself.exe"))
}

func TestUpdateOriginNeedsTheInstallersPair(t *testing.T) {
	for _, row := range []struct {
		name, program, alias string
		want                 updateOrigin
	}{
		{"program", "witself.exe", "synthetic program\n", updateOriginInstaller},
		{"alias", "WS.EXE", "synthetic program\n", updateOriginInstaller},
		{"other alias", "witself.exe", "another program\n", updateOriginUnknown},
		{"other program", "copy.exe", "synthetic program\n", updateOriginUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := updateTestDirectory(t)
			updateTestInstallation(t, dir)
			if err := os.WriteFile(filepath.Join(dir, "ws.exe"), []byte(row.alias), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := originOf(filepath.Join(dir, row.program)); got != row.want {
				t.Fatalf("origin %d, want %d", got, row.want)
			}
		})
	}
}

// TestUpdateRunsTheInstaller runs the built-in installer for real, from a local
// release directory, while the program that it replaces is running.
func TestUpdateRunsTheInstaller(t *testing.T) {
	root := updateTestDirectory(t)
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte(`package main

import (
	"fmt"
	"io"
	"os"
)

var version string

func main() {
	if len(os.Args) > 1 && os.Args[1] == "wait" {
		fmt.Println("running")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	fmt.Println("witself " + version + " (commit synthetic, built synthetic)")
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	releases := filepath.Join(root, "releases")
	build := func(version string) []byte {
		t.Helper()
		path := filepath.Join(root, version+".exe")
		command := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", path, source)
		command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOFLAGS=")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, output)
		}
		program, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return program
	}
	publish := func(version string) {
		t.Helper()
		var archive bytes.Buffer
		files := zip.NewWriter(&archive)
		entry, err := files.Create("witself.exe")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(build(version)); err != nil || files.Close() != nil {
			t.Fatal("could not finish the synthetic archive")
		}
		asset := "witself_" + version + "_windows_amd64.zip"
		dir := filepath.Join(releases, "v"+version)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if os.WriteFile(filepath.Join(dir, asset), archive.Bytes(), 0o600) != nil ||
			os.WriteFile(filepath.Join(dir, "checksums.txt"), fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(archive.Bytes()), asset), 0o600) != nil {
			t.Fatal("could not write the synthetic release")
		}
	}
	dir := filepath.Join(root, "program directory")
	program := updateTestInstallation(t, dir)
	previous := build("9.9.8")
	for _, path := range []string{program, filepath.Join(dir, "ws.exe")} {
		if err := os.WriteFile(path, previous, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	update := func(version string) string {
		t.Helper()
		publish(version)
		// PowerShell 7 leaves such a module path to the programs it starts.
		environ := append(os.Environ(), "WS_VERSION=v0.0.1", "PSModulePath="+filepath.Join(root, "no modules"))
		command, err := installerProcess(t.Context(), append(installerEnvironment(environ, dir, "v"+version), "WS_RELEASE_ROOT="+releases))
		if err != nil {
			t.Fatal(err)
		}
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("installer: %v\n%s", err, output)
		}
		for _, name := range []string{"witself.exe", "ws.exe"} {
			answer, err := exec.Command(filepath.Join(dir, name), "version").Output()
			if err != nil || !strings.HasPrefix(string(answer), "witself "+version+" ") {
				t.Fatalf("%s answered %q, %v", name, answer, err)
			}
		}
		return string(output)
	}
	kept := func(want int) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, entry := range entries {
			switch name := entry.Name(); {
			case name == "witself.exe", name == "ws.exe", name == ".witself-install.lock":
			case strings.HasPrefix(name, ".witself.replaced."):
				found++
			default:
				t.Fatalf("unexpected file %s", name)
			}
		}
		if found != want {
			t.Fatalf("%d replaced programs are kept, want %d", found, want)
		}
	}

	running := exec.Command(program, "wait")
	input, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := running.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = running.Process.Kill() })
	if _, err := io.ReadFull(output, make([]byte, len("running"))); err != nil {
		t.Fatal(err)
	}

	if said := update("9.9.9"); !strings.Contains(said, "still in use") || strings.Contains(said, "Next:") || strings.Contains(said, "PATH") {
		t.Fatalf("installer said %q", said)
	}
	kept(1)
	// It is still running, so the next update keeps the file too.
	update("9.9.10")
	kept(1)
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := running.Wait(); err != nil {
		t.Fatal(err)
	}
	update("9.9.11")
	kept(0)
}
