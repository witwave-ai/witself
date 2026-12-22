package local

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

// Reuse the test binary. Pipes keep the holder alive and put each route
// update at the start line without depending on process startup time.
func TestConfigLockChild(t *testing.T) {
	input := bufio.NewScanner(os.Stdin)
	switch os.Getenv("WITSELF_TEST_CONFIG_LOCK_CHILD") {
	case "hold":
		home, err := Home()
		signInCheck(t, err)
		file, _, err := openLocalLockFileNoFollow(filepath.Join(home, "config.lock"), true)
		signInCheck(t, err)
		defer func() { _ = file.Close() }()
		signInCheck(t, lockLocalFile(file))
		fmt.Println("locked")
		input.Scan()
	case "route":
		for range configLockRounds {
			fmt.Println("ready")
			if !input.Scan() {
				t.Fatal("start signal missing")
			}
			signInCheck(t, SetRoute("second", signInTestAccount().Route))
			fmt.Println("done")
		}
	}
}

type configChild struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Scanner
}

func startConfigChild(t *testing.T, home, mode string) *configChild {
	t.Helper()
	exe, err := os.Executable()
	signInCheck(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestConfigLockChild$")
	cmd.Env = []string{"WITSELF_TEST_CONFIG_LOCK_CHILD=" + mode, "WITSELF_HOME=" + home,
		"DSH_HOME=" + t.TempDir(), "GORACE=atexit_sleep_ms=0"}
	in, err := cmd.StdinPipe()
	signInCheck(t, err)
	out, err := cmd.StdoutPipe()
	signInCheck(t, err)
	signInCheck(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return &configChild{cmd, in, bufio.NewScanner(out)}
}

func (child *configChild) expect(t *testing.T, want string) {
	t.Helper()
	if !child.output.Scan() || child.output.Text() != want {
		t.Fatalf("child did not signal %s", want)
	}
}

func TestConfigLockTwoProcesses(t *testing.T) {
	home := configTestHome(t)
	cfg := &Config{Accounts: map[string]Account{"first": {ID: "a"}, "second": {ID: "b"}}}
	child := startConfigChild(t, home, "route")
	for round := range configLockRounds {
		signInCheck(t, write(cfg))
		child.expect(t, "ready")
		_, err := fmt.Fprintln(child.input, "start")
		signInCheck(t, err)
		signInCheck(t, SetEmail("first", "new@example.invalid"))
		child.expect(t, "done")
		got, err := Load()
		signInCheck(t, err)
		if got.Accounts["first"].Email != "new@example.invalid" || !sameConfigRoute(got.Accounts["second"].Route) {
			t.Fatalf("lost a cross-process update in round %d", round)
		}
	}
	signInCheck(t, child.cmd.Wait())
}

func sameConfigRoute(r *Route) bool {
	return r != nil && *r == *signInTestAccount().Route
}

func TestConfigLockFallback(t *testing.T) {
	for _, kind := range []string{"directory", "held", "linked", "group-readable"} {
		for _, w := range configWriters() {
			t.Run(kind+"/"+w.name, func(t *testing.T) {
				home := configTestHome(t)
				cfg := &Config{Accounts: map[string]Account{}}
				w.prepare(t, home, "test", cfg)
				signInCheck(t, replaceProvisionConfig(home, cfg))
				switch kind {
				case "directory":
					signInCheck(t, os.Mkdir(filepath.Join(home, "config.lock"), 0700))
					if w.name == "SaveProvisionedAccountDurable" {
						before := deletionSnapshot(t, home)
						checkSignupLockRefusal(t, home, before, w.run("test"))
						return
					}
					if w.name == "Delete" {
						before := deletionSnapshot(t, home)
						checkDeleteLockRefusal(t, home, before, w.run("test"), false)
						return
					}
				case "held":
					checkConfigLockTimeout(t, home, w)
					if w.name == "Delete" || w.name == "SaveProvisionedAccountDurable" {
						return
					}
				case "linked":
					link := filepath.Join(t.TempDir(), "link")
					if err := os.Symlink(home, link); err != nil {
						t.Skipf("cannot create a directory link: %v", err)
					}
					t.Setenv("WITSELF_HOME", link)
				case "group-readable":
					if runtime.GOOS == "windows" {
						t.Skip("Windows does not use Unix directory modes")
					}
					signInCheck(t, os.Chmod(home, 0750))
				}
				if kind != "held" {
					err := w.run("test")
					if w.journaled() && kind != "directory" {
						if !errors.Is(err, ErrAccountProvisionJournalUnsafe) {
							t.Fatalf("expected existing private-home refusal, got %v", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("writer failed with %s lock fixture: %v", kind, err)
					}
				}
				if kind == "linked" || kind == "group-readable" {
					if _, err := os.Stat(filepath.Join(home, "config.lock")); err != nil {
						t.Fatal("ordinary writer did not lock the actual config directory")
					}
				}
				got, err := Load()
				signInCheck(t, err)
				w.check(t, "test", got)
			})
		}
	}
}

func checkConfigLockTimeout(t *testing.T, home string, w configWriter) {
	t.Helper()
	if configLockWait != 10*time.Second {
		t.Fatal("wrong default config lock limit")
	}
	shortConfigLockWait(t)
	var before map[string]string
	var refusal error
	if w.name == "Delete" || w.name == "SaveProvisionedAccountDurable" {
		// Windows locks the first byte. Read the lock file only outside the hold.
		file, _, err := openLocalLockFileNoFollow(filepath.Join(home, configLockFile), true)
		signInCheck(t, err)
		signInCheck(t, file.Close())
		before = deletionSnapshot(t, home)
	}
	child := startConfigChild(t, home, "hold")
	child.expect(t, "locked")
	// The child stays parked in the OS while only the writer's clock moves.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- w.run("test") }()
		select {
		case err := <-done:
			if before != nil {
				refusal = err
			} else if err != nil {
				t.Fatalf("writer refused after lock timeout: %v", err)
			}
			if elapsed := time.Since(start); elapsed != configLockWait {
				t.Fatalf("waited %s, want %s", elapsed, configLockWait)
			}
		case <-time.After(2 * configLockWait):
			_ = child.cmd.Process.Kill()
			<-done
			t.Fatal("writer exceeded config lock wait limit")
		}
	})
	signInCheck(t, child.input.Close())
	signInCheck(t, child.cmd.Wait())
	switch w.name {
	case "Delete":
		checkDeleteLockRefusal(t, home, before, refusal, true)
	case "SaveProvisionedAccountDurable":
		checkSignupLockRefusal(t, home, before, refusal)
	}
}

func TestConfigLockKilledHolder(t *testing.T) {
	home := configTestHome(t)
	child := startConfigChild(t, home, "hold")
	child.expect(t, "locked")
	file, _, err := openLocalLockFileNoFollow(filepath.Join(home, "config.lock"), false)
	signInCheck(t, err)
	defer func() { _ = file.Close() }()
	if locked, err := tryLockLocalFile(file); err != nil || locked {
		t.Fatal("child did not hold the lock")
	}
	signInCheck(t, child.cmd.Process.Kill())
	if child.cmd.Wait() == nil {
		t.Fatal("holder exited normally")
	}
	if locked, err := tryLockLocalFile(file); err != nil || !locked {
		t.Fatal("killed holder still blocked the next writer")
	}
	signInCheck(t, unlockLocalFile(file))
	signInCheck(t, Save("new", Account{ID: "new"}, signInOperator))
}
