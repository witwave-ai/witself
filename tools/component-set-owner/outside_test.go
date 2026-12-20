//go:build linux || darwin

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOutside(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "probe")
	probe := `#!/bin/sh
if read -r line; then exit 2; fi
`
	for _, key := range []string{"GIT_OTHER", "COSIGN_OTHER", "SIGSTORE_OTHER", "TUF_OTHER", "GH_HOST", "GH_REPO", "GH_DEBUG", "GH_FORCE_TTY", "CLICOLOR_FORCE"} {
		t.Setenv(key, "fixture")
		probe += fmt.Sprintf("[ -z \"${%s+x}\" ] || exit 3\n", key)
	}
	t.Setenv("KEEP_THIS_ONE", "fixture")
	probe += `[ "$KEEP_THIS_ONE" = fixture ] || exit 4
case "$1" in
ok) printf ok ;;
limit) dd if=/dev/zero bs=1048576 count=8 2>/dev/null ;;
overflow) dd if=/dev/zero bs=1048576 count=8 2>/dev/null; printf x ;;
cancel) exec sleep 15 ;;
fail) exit 23 ;;
esac
`
	must(t, os.WriteFile(p, []byte(probe), 0700))
	if b, status := outside(t.Context(), dir, p, "ok"); status != 0 || string(b) != "ok" {
		t.Fatalf("input or environment (exit %d)", status)
	}
	if b, status := outside(t.Context(), dir, p, "limit"); status != 0 || len(b) != 8<<20 {
		t.Fatal("exact output limit")
	}
	if b, status := outside(t.Context(), dir, p, "overflow"); status == 0 || len(b) > 8<<20 {
		t.Fatal("overflow accepted")
	}
	if _, status := outside(t.Context(), dir, p, "fail"); status != 23 {
		t.Fatal("lost exit status")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, status := outside(ctx, dir, p, "cancel"); status == 0 || time.Since(start) > 5*time.Second {
		t.Fatal("cancelled program not stopped")
	}
}

func TestInstallCheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN: Linux installer check")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("MUST_NOT_REACH_INSTALLER", "sentinel")
	for _, fail := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "test folder")
		must(t, os.Mkdir(dir, 0700))
		for _, file := range []string{docFile, docFile + sig, rootFile} {
			must(t, write(filepath.Join(dir, file), []byte(file)))
		}
		script := filepath.Join(dir, "install-check.sh")
		must(t, write(script, installCheck))
		stub := `#!/bin/sh
set -eu
[ "$1 $2" = "witself v0.0.999" ]
[ "$PATH" = "/usr/bin:/bin" ]
[ "$HOME" = "$PWD/installed" ]
[ "$WS_INSTALL_DIR" = "$HOME" ]
[ "$WS_COMPONENT_SET_DIR" = "$PWD" ]
[ "$WS_RELEASE_DIR" = "$PWD" ]
[ "$WS_TRUST_ROOT_PEM_FILE" = "$PWD/root.pem" ]
[ -z "${MUST_NOT_REACH_INSTALLER+x}" ]
printf '#!/bin/sh\n[ "$1" = version ] || exit 2\necho "witself 0.0.999 (commit 0123456, built today)"\n' > installed/witself
chmod 755 installed/witself
echo accepted
`
		if fail {
			stub += "exit 9\n"
		}
		must(t, write(filepath.Join(dir, installer), []byte(stub)))
		run := func() error { return exec.CommandContext(t.Context(), "sh", script, testTag).Run() }
		if (run() != nil) != fail {
			t.Fatal("installer status ignored")
		}
		result := filepath.Join(dir, "result.txt")
		if fail {
			if _, err := os.Stat(result); !os.IsNotExist(err) {
				t.Fatal("result after failed install")
			}
		} else {
			lines := strings.Split(string(load(t, result)), "\n")
			if len(lines) != 9 || lines[6] != "accepted" || !versionLine.MatchString(lines[7]) {
				t.Fatal("script result layout")
			}
			for i, file := range []string{docFile, docFile + sig, rootFile, "installed/witself"} {
				if lines[i+2] != sum(load(t, filepath.Join(dir, file)))+"  "+file {
					t.Fatal("script digest")
				}
			}
			must(t, os.Remove(result))
		}
		if err := run(); err == nil {
			t.Fatal("reused installed directory")
		}
	}
}

// Feed the parent actual input so inheriting stdin would be observable even
// when the test suite itself has been started with stdin closed.
func TestNoInput(t *testing.T) {
	if os.Getenv("OWNER_STDIN_PROBE") == "yes" {
		_, status := outside(t.Context(), t.TempDir(), "sh", "-c", "if read -r line; then exit 7; fi")
		if status != 0 {
			t.Fatal("child inherited input")
		}
		return
	}
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestNoInput$")
	cmd.Env = append(os.Environ(), "OWNER_STDIN_PROBE=yes")
	cmd.Stdin = strings.NewReader("probe\n")
	if err = cmd.Run(); err != nil {
		t.Fatal("input isolation failed")
	}
}
