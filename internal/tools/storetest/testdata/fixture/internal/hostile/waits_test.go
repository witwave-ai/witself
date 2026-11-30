//go:build !windows

package hostile

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The process closes this end when it exits, starting the child's delay.
var exitPipe *os.File

func startPipeHolder(t *testing.T) {
	t.Helper()
	child, err := os.Executable()
	if err != nil {
		t.Fatal("fixture could not find the pipe holder executable")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("fixture could not create the exit pipe")
	}
	defer func() { _ = reader.Close() }()
	cmd := exec.Command(child)
	cmd.Stdin, cmd.Stdout = reader, os.Stdout
	cmd.Env = append(cmd.Environ(), "STORE_FIXTURE_PIPE_CHILD=1")
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		t.Fatal("fixture could not start the pipe holder")
	}
	exitPipe = writer
	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	if strings.HasPrefix(scenario, "f2-") || scenario == "f6-term-held-pipe" {
		write(t, "pipe-holder", strconv.Itoa(cmd.Process.Pid))
	}
	if err := cmd.Process.Release(); err != nil {
		t.Fatal("fixture could not release the pipe holder")
	}
}

func holdOutputPipe() int {
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		return 3
	}
	delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_HOLD"))
	if err != nil || delay <= 0 {
		return 3
	}
	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	if strings.HasPrefix(scenario, "f2-") && putFixtureEvidence("pipe-owner-exited", "closed") != nil {
		return 3
	}
	if scenario == "f2-trickle-pipe" {
		for range 3 {
			if _, err := fmt.Fprintln(os.Stdout, "fixture pipe holder is active"); err != nil {
				return 3
			}
			time.Sleep(delay)
		}
	} else {
		time.Sleep(delay)
	}
	_, err = fmt.Fprintln(os.Stdout, "fixture pipe holder's last line")
	if err != nil {
		return 3
	}
	return 0
}

func f2BeforeMain() {
	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	wait := false
	for _, arg := range os.Args[1:] {
		wait = wait || (scenario == "f2-list-parent-death" && strings.HasPrefix(arg, "-test.list")) ||
			(scenario == "f2-denominator-parent-death" && arg == "-test.run=^$")
	}
	if wait || (scenario == "f2-close-output" && !preflight()) {
		if putFixtureEvidence("ready", fmt.Sprintf("%d %d", os.Getpid(), os.Getppid())) != nil {
			os.Exit(3)
		}
	}
	if wait {
		delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_WINDOW"))
		if err == nil {
			time.Sleep(delay)
		}
		os.Exit(3)
	}
}

func f2DoubleSignal(t *testing.T) {
	t.Helper()
	notices := make(chan os.Signal, 2)
	signal.Notify(notices, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(notices)
	receipt(t)
	deadline := time.NewTimer(fixtureWindow(t))
	defer deadline.Stop()
	for i, want := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		select {
		case got := <-notices:
			if got != want {
				t.Fatal("fixture received signals in the wrong order")
			}
			write(t, "signal-"+strconv.Itoa(i), got.String())
		case <-deadline.C:
			t.Fatal("fixture waited for a second signal")
		}
	}
	t.Fail()
}

func f2Output(kib int) string {
	return strings.Repeat(strings.Repeat("o", 1023)+"\n", kib)
}

func f2WriteOutput(t *testing.T, kib int) {
	t.Helper()
	if _, err := io.WriteString(os.Stdout, f2Output(kib)); err != nil {
		t.Fatal("fixture could not write process output")
	}
}

func finishAfterTERM(t *testing.T) {
	t.Helper()
	delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_HOLD"))
	if err != nil || delay <= 0 {
		t.Fatal("fixture has no positive signal hold")
	}
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGTERM)
	defer signal.Stop(notices)
	receipt(t)
	select {
	case <-notices:
		time.Sleep(delay)
		if err := os.WriteFile(filepath.Join(os.Getenv("STORE_FIXTURE_COORD"), "term-complete"), nil, 0600); err != nil {
			t.Fatal("record completed TERM handler")
		}
		fmt.Fprintln(os.Stdout, "fixture finished after SIGTERM")
		t.Fail()
	case <-time.After(fixtureWindow(t)):
		t.Fatal("fixture waited for SIGTERM")
	}
}

func makeTimeoutTrace() {
	// The trace exceeds a pipe buffer even before its recognizable final goroutine.
	for range 1500 {
		go parkForTimeout()
	}
	startTimeoutTraceTail()
	select {}
}

func parkForTimeout() { select {} }

func startTimeoutTraceTail() {
	go parkForTimeout()
}
