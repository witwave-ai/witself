//go:build !windows

package hostile

import (
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func f3ObserveDirectTERM(t *testing.T) {
	t.Helper()
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGTERM)
	defer signal.Stop(notices)

	// The child keeps TERM's default disposition, belongs to our group
	// and inherits no output pipe. Reap it after the observation.
	window := fixtureWindow(t)
	cmd := exec.Command("sleep", strconv.FormatFloat(window.Seconds(), 'f', -1, 64))
	if err := cmd.Start(); err != nil {
		t.Fatal("fixture could not start a TERM-sensitive descendant")
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		_ = cmd.Process.Kill()
		<-exited
	}()
	write(t, "term-descendant", strconv.Itoa(cmd.Process.Pid))
	receipt(t)
	deadline := time.NewTimer(window)
	defer deadline.Stop()
	select {
	case <-notices:
		write(t, "direct-term", "worker")
	case <-deadline.C:
		t.Fatal("fixture worker did not receive TERM")
	}
	observation := time.NewTimer(window / 20)
	defer observation.Stop()
	select {
	case <-exited:
		t.Fatal("fixture descendant received TERM with the worker")
	case <-observation.C:
		write(t, "direct-term-complete", "descendant survived")
	}
	t.Fail()
}

func f5SleepForQUIT(t *testing.T) {
	receipt(t)
	time.Sleep(fixtureWindow(t))
	t.Fatal("fixture waited for SIGQUIT")
}

func f5FailAfterTERM(t *testing.T) {
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGTERM)
	defer signal.Stop(notices)
	receipt(t)
	select {
	case <-notices:
		t.Error("fixture failed after SIGTERM")
	case <-time.After(fixtureWindow(t)):
		t.Fatal("fixture waited for SIGTERM")
	}
}

func f5PreflightSignal() {
	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	for _, arg := range os.Args[1:] {
		if (scenario == "f5-list-term" && strings.HasPrefix(arg, "-test.list")) ||
			(scenario == "f5-denominator-term" && arg == "-test.run=^$") {
			f5WaitInPreflight()
		}
	}
}

func f5WaitInPreflight() {
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGTERM)
	window, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_WINDOW"))
	if err != nil || putFixtureEvidence("ready", strconv.Itoa(os.Getpid())+" "+strconv.Itoa(os.Getppid())) != nil {
		os.Exit(3)
	}
	select {
	case <-notices:
		if putFixtureEvidence("preflight-term", "TERM") == nil {
			os.Exit(1)
		}
	case <-time.After(window):
	}
	os.Exit(3)
}
