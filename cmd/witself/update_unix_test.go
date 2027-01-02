//go:build !windows

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func updateTestInstallation(t *testing.T, dir string) string {
	t.Helper()
	path := updateTestFile(t, filepath.Join(dir, "witself"))
	if err := os.Symlink("witself", filepath.Join(dir, "ws")); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateOriginNeedsTheInstallersLink(t *testing.T) {
	for _, row := range []struct {
		name, program, link string
		want                updateOrigin
	}{
		{"installer", "witself", "witself", updateOriginInstaller},
		{"no link", "witself", "", updateOriginUnknown},
		{"other link", "witself", "/usr/bin/true", updateOriginUnknown},
		{"other program", "witself-copy", "witself", updateOriginUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := updateTestDirectory(t)
			path := updateTestFile(t, filepath.Join(dir, row.program))
			if row.link != "" {
				if err := os.Symlink(row.link, filepath.Join(dir, "ws")); err != nil {
					t.Fatal(err)
				}
			}
			if got := originOf(path); got != row.want {
				t.Fatalf("origin %d, want %d", got, row.want)
			}
		})
	}
	t.Run("Homebrew with its Cellar elsewhere", func(t *testing.T) {
		keg := filepath.Join(updateTestDirectory(t), "kegs", "witself", "0.0.8")
		path := updateTestInstallation(t, filepath.Join(keg, "bin"))
		updateTestFile(t, filepath.Join(keg, "INSTALL_RECEIPT.json"))
		if got := originOf(path); got != updateOriginHomebrew {
			t.Fatalf("origin %d, want %d", got, updateOriginHomebrew)
		}
	})
}

// TestUpdateRunsTheInstaller runs the built-in installer for real. Its
// downloads come from a stand-in curl; nothing leaves the test directory.
func TestUpdateRunsTheInstaller(t *testing.T) {
	const tag = "v9.9.9"
	program := func(version string) string {
		return "#!/bin/sh\necho 'witself " + version + " (commit synthetic, built synthetic)'\n"
	}
	setup := func(t *testing.T) (root, dir string, environ []string) {
		root = updateTestDirectory(t)
		dir = filepath.Join(root, "program directory")
		if err := os.WriteFile(updateTestInstallation(t, dir), []byte(program("9.9.8")), 0o755); err != nil {
			t.Fatal(err)
		}
		var archive bytes.Buffer
		compressed := gzip.NewWriter(&archive)
		files := tar.NewWriter(compressed)
		body := []byte(program("9.9.9"))
		if err := files.WriteHeader(&tar.Header{Name: "witself", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.Write(body); err != nil {
			t.Fatal(err)
		}
		if files.Close() != nil || compressed.Close() != nil {
			t.Fatal("could not finish the synthetic archive")
		}
		asset := fmt.Sprintf("witself_9.9.9_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
		release := filepath.Join(root, "release")
		tools := filepath.Join(root, "tools")
		for path, content := range map[string]string{
			filepath.Join(release, asset):           archive.String(),
			filepath.Join(release, "checksums.txt"): fmt.Sprintf("%x  %s\n", sha256.Sum256(archive.Bytes()), asset),
			filepath.Join(tools, "curl"): `#!/bin/sh
for argument do case "$argument" in https://github.com/witwave-ai/witself/releases/download/v9.9.9/*) url=$argument;; esac; destination=$argument; done
[ -n "${url:-}" ] || exit 98
cp "$RELEASE_FIXTURE/${url##*/}" "$destination"
`,
			filepath.Join(tools, "sudo"): "#!/bin/sh\nexit 1\n",
		} {
			updateTestFile(t, path)
			if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return root, dir, []string{
			"PATH=" + tools + ":/usr/bin:/bin", "HOME=" + filepath.Join(root, "home"), "TMPDIR=" + root, "RELEASE_FIXTURE=" + release,
			// Left from an installation. Any one of them would misdirect the update.
			"WS_VERSION=v0.0.1", "WS_INSTALL_DIR=" + filepath.Join(root, "elsewhere"), "WS_RELEASE_DIR=" + root, "WITSELF_BINARY=witself-infra",
		}
	}
	installed := func(t *testing.T, dir string) string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if !slices.Equal(names, []string{"witself", "ws"}) {
			t.Fatalf("program directory holds %q", names)
		}
		answer, err := exec.Command(filepath.Join(dir, "ws"), "version").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(answer))[1]
	}

	// The whole command, started through a link to the alias. Only the version,
	// the path and the answer of GitHub are stand-ins.
	t.Run("updated", func(t *testing.T) {
		root, dir, environ := setup(t)
		for _, entry := range environ {
			name, value, _ := strings.Cut(entry, "=")
			t.Setenv(name, value)
		}
		// HOME alone names the unit folder then, not the login that runs this test.
		t.Setenv("XDG_CONFIG_HOME", "")
		link := filepath.Join(root, "link")
		if err := os.Symlink(filepath.Join(dir, "ws"), link); err != nil {
			t.Fatal(err)
		}
		var out, progress bytes.Buffer
		updater := newProgramUpdater()
		updater.version = "9.9.8"
		updater.executable = func() (string, error) { return link, nil }
		updater.newest = func(context.Context) (string, error) { return tag, nil }
		updater.out, updater.errOut = &out, &progress
		if code := updater.run(t.Context(), nil); code != 0 {
			t.Fatalf("exit code %d\n%s", code, progress.String())
		}
		if got := installed(t, dir); got != "9.9.9" {
			t.Fatalf("installed version %s", got)
		}
		if !strings.Contains(out.String(), "Updated Witself from 9.9.8 to 9.9.9.") || strings.Contains(progress.String(), "Next:") {
			t.Fatalf("the command said %q and %q", out.String(), progress.String())
		}
		if _, err := os.Lstat(filepath.Join(root, "elsewhere")); !os.IsNotExist(err) {
			t.Fatal("a leftover setting chose the directory")
		}
	})
	t.Run("damaged download", func(t *testing.T) {
		root, dir, environ := setup(t)
		asset, err := filepath.Glob(filepath.Join(root, "release", "*.tar.gz"))
		if err != nil || len(asset) != 1 {
			t.Fatal("synthetic archive is missing")
		}
		file, err := os.OpenFile(asset[0], os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString("x"); err != nil || file.Close() != nil {
			t.Fatal("could not damage the synthetic archive")
		}
		var progress bytes.Buffer
		if err := runInstaller(t.Context(), dir, tag, &progress, environ); err == nil {
			t.Fatal("a damaged download was installed")
		}
		if !strings.Contains(progress.String(), "checksum mismatch") {
			t.Fatalf("installer said %q", progress.String())
		}
		if got := installed(t, dir); got != "9.9.8" {
			t.Fatalf("the previous version became %s", got)
		}
	})
	t.Run("no second copy", func(t *testing.T) {
		root, _, environ := setup(t)
		blocked := filepath.Join(updateTestFile(t, filepath.Join(root, "file")), "below")
		var progress bytes.Buffer
		if err := runInstaller(t.Context(), blocked, tag, &progress, environ); err == nil {
			t.Fatal("an unusable directory was accepted")
		}
		if !strings.Contains(progress.String(), "could not write to "+blocked) {
			t.Fatalf("installer said %q", progress.String())
		}
		if _, err := os.Lstat(filepath.Join(root, "home")); !os.IsNotExist(err) {
			t.Fatal("the update installed a second copy in the home directory")
		}
	})
}
