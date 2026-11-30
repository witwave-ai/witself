//go:build !windows

package hostile

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

var f2PackageOutput string

// TestMain keeps setup and shutdown output outside the running test.
func TestMain(m *testing.M) {
	if os.Getenv("STORE_FIXTURE_PIPE_CHILD") == "1" {
		os.Exit(holdOutputPipe())
	}
	f2BeforeMain()
	f5PreflightSignal()
	if os.Getenv("STORE_FIXTURE_SCENARIO") == "unusable-coverdir" && !preflight() {
		// Plant the obstruction only in the go test command's private TMPDIR.
		root := os.TempDir()
		dir := os.Getenv("GOCOVERDIR")
		if !strings.HasPrefix(dir, root+string(os.PathSeparator)) || os.RemoveAll(dir) != nil ||
			os.WriteFile(dir, nil, 0600) != nil {
			fmt.Fprintln(os.Stdout, "fixture did not obstruct coverage directory")
			os.Exit(3)
		}
	}
	streamF3BeforeRun()
	code := m.Run()
	if f2PackageOutput != "" {
		if _, err := io.WriteString(os.Stdout, f2PackageOutput); err != nil {
			code = 3
		}
	}
	if os.Getenv("STORE_FIXTURE_SCENARIO") == "tail" && !preflight() {
		fmt.Fprintln(os.Stdout, "fixture output after PASS")
	}
	runtime.KeepAlive(exitPipe)
	os.Exit(code)
}

func preflight() bool {
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "-test.list") || arg == "-test.run=^$" {
			return true
		}
	}
	return false
}

func TestFixture(t *testing.T) {
	const blockSize = 512
	const mib = 1024 * 1024
	if !coverageSentinel() {
		t.Fatal("fixture could not cover its sentinel")
	}
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "unconverted":
		t.Run(strings.Repeat("fixture-subtest-name-", 256), func(*testing.T) {})
	case "die":
		if syscall.Kill(os.Getpid(), syscall.SIGKILL) != nil {
			t.Fatal("fixture could not signal itself")
		}
	case "relay", "ignore":
		prepareSignal(t)
	case "hold-output-pipe":
		startPipeHolder(t)
	case "slow-term":
		finishAfterTERM(t)
	case "f3-direct-term":
		f3ObserveDirectTERM(t)
	case "f5-quit":
		f5SleepForQUIT(t)
	case "f5-term":
		f5FailAfterTERM(t)
	case "f6-term-held-pipe":
		startPipeHolder(t)
		f5FailAfterTERM(t)
	case "timeout-trace":
		makeTimeoutTrace()
	case "rss-small":
		emit(t, 16*blockSize, blockSize)
	case "rss-large":
		emit(t, 64*mib, blockSize)
	case "f2-slow-forward":
		f2WriteOutput(t, 80)
	case "f2-slow-render":
		// The passing test arranges package-level output so the runner's
		// non-verbose renderer can retain the bytes for the proxy to receive.
		f2PackageOutput = f2Output(80)
	case "f2-fail-output":
		signal.Ignore(syscall.SIGTERM)
		t.Fail()
		receipt(t)
		f2WriteOutput(t, 400)
	case "f2-close-output":
		t.Fail()
		f2WriteOutput(t, 80)
		if os.Getenv("STORE_FIXTURE_WAIT_FOR_READER") == "1" {
			time.Sleep(fixtureWindow(t))
			t.Fatal("fixture waited for its closed reader to stop the run")
		}
	case "f2-double-signal":
		f2DoubleSignal(t)
	case "f2-silent-pipe", "f2-trickle-pipe":
		startPipeHolder(t)
	case "f2-cross-exit":
		writeAcrossExit(t)
	case "f3-replay":
		writeReplayOutput(t)
	case "f3-close-prefix":
		t.Fail()
	case "f6-failed-converter-drain", "f6-failed-replay":
		f6FailBeforeSignal(t)
	}
}

func prepareSignal(t *testing.T) {
	// The ready marker means that receiving dispositions are already installed.
	// Record the signal before re-raising it with its default disposition.
	if os.Getenv("STORE_FIXTURE_SCENARIO") == "ignore" {
		signal.Ignore(syscall.SIGTERM)
		receipt(t)
		<-time.After(fixtureWindow(t))
		t.Fatal("fixture waited for a kill")
	}
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	receipt(t)
	select {
	case got := <-notices:
		write(t, "relayed", got.String())
		signal.Reset(got)
		if syscall.Kill(os.Getpid(), got.(syscall.Signal)) != nil {
			t.Fatal("fixture could not re-raise signal")
		}
		<-time.After(fixtureWindow(t))
		t.Fatal("fixture survived its signal")
	case <-time.After(fixtureWindow(t)):
		t.Fatal("fixture waited for a signal")
	}
}

func emit(t *testing.T, total, size int) {
	receipt(t)
	line := strings.Repeat("o", size-1) + "\n"
	for sent := 0; sent < total; sent += size {
		if _, err := io.WriteString(os.Stdout, line); err != nil {
			t.Fatal("fixture could not write output")
		}
	}
	write(t, "printed", "done")
	deadline := time.NewTimer(fixtureWindow(t))
	defer deadline.Stop()
	tick := time.NewTicker(fixtureWindow(t) / 500)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filepath.Join(os.Getenv("STORE_FIXTURE_COORD"), "release")); err == nil {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("fixture waited for output release")
		case <-tick.C:
		}
	}
}

func fixtureWindow(t *testing.T) time.Duration {
	t.Helper()
	delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_WINDOW"))
	if err != nil || delay <= 0 {
		t.Fatal("fixture has no positive wait window")
	}
	return delay
}

func receipt(t *testing.T) {
	t.Helper()
	write(t, "ready", fmt.Sprintf("%d %d", os.Getpid(), os.Getppid()))
}

func write(t *testing.T, name, value string) {
	t.Helper()
	if putFixtureEvidence(name, value) != nil {
		t.Fatal("fixture could not publish process evidence")
	}
}

func putFixtureEvidence(name, value string) error {
	file := filepath.Join(os.Getenv("STORE_FIXTURE_COORD"), name)
	if err := os.WriteFile(file+".tmp", []byte(value), 0600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}
