//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func finalSignalResult(t *testing.T, first os.Signal, pending ...os.Signal) int {
	t.Helper()
	t.Setenv("WITSELF_STORE_TEST_LEDGER", "")
	sink, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal("open final-signal fixture output")
	}
	t.Cleanup(func() { _ = sink.Close() })
	control := &runControl{ctx: context.Background(), output: context.Background()}
	output := &consumerOutput{file: sink, control: control}
	run := &routedRun{runControl: control, stdout: output, stderr: output}
	signals := make(chan os.Signal, len(pending))
	for _, sig := range pending {
		signals <- sig
	}
	return run.finish(func() os.Signal { return finalSignal(first, signals) })
}

func TestExecFinalLookFailsOnPendingSignal(t *testing.T) {
	if finalSignalResult(t, nil, syscall.SIGTERM) != 1 {
		t.Fatal("final look passed with a signal waiting in the channel")
	}
}

func TestExecFinalLookFailsOnRelayedSignal(t *testing.T) {
	if finalSignalResult(t, syscall.SIGTERM) != 1 {
		t.Fatal("final look passed with a signal already relayed")
	}
}

func TestExecFinalLookPassesWithoutSignal(t *testing.T) {
	if finalSignalResult(t, nil) != 0 {
		t.Fatal("final look failed with no signal")
	}
}

// A signal sent to the process itself may still be pending in the kernel when
// signal.Stop restores the default disposition; it then ends the process, which
// is the allowed outcome after the look (T69). So the probe runs in a child:
// either the look reports the signal or the signal ends the child. The one
// forbidden outcome is a clean exit, a signal that was lost.
func TestExecStopAndLookNeverLosesSignal(t *testing.T) {
	if os.Getenv("STORE_FIXTURE_STOP_AND_LOOK") == "1" {
		runtime.GOMAXPROCS(1)
		control, stop := interruptionContext(time.Hour)
		if syscall.Kill(os.Getpid(), syscall.SIGTERM) != nil {
			os.Exit(4)
		}
		sig := stop()
		control.stopTimer()
		if sig == syscall.SIGTERM {
			os.Exit(3)
		}
		os.Exit(0)
	}
	const fatal = "stop-and-look lost a signal sent to its own process"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("stop-and-look fixture could not find its own test binary")
	}
	seen, ended := 0, 0
	for range 100 {
		cmd := exec.Command(exe, "-test.run=^TestExecStopAndLookNeverLosesSignal$")
		cmd.Env = append(os.Environ(), "STORE_FIXTURE_STOP_AND_LOOK=1")
		var exit *exec.ExitError
		if !errors.As(cmd.Run(), &exit) {
			t.Fatal(fatal)
		}
		status, ok := exit.Sys().(syscall.WaitStatus)
		switch {
		case ok && status.Signaled() && status.Signal() == syscall.SIGTERM:
			ended++
		case ok && status.Exited() && status.ExitStatus() == 3:
			seen++
		default:
			t.Fatal("stop-and-look fixture ended in an unexpected way")
		}
	}
	t.Logf("the look reported the signal %d times; the signal ended the process %d times", seen, ended)
}

func TestExecStopAndLookReturnsNilWithoutSignal(t *testing.T) {
	control, stop := interruptionContext(time.Hour)
	sig := stop()
	control.stopTimer()
	if sig != nil {
		t.Fatal("stop-and-look returned a signal when none was sent")
	}
}

func TestExecFinalSignalAfterLedgerPublication(t *testing.T) {
	f := newProcessFixture(t)
	const timeout = 50 * time.Second
	delay := testDelay(timeout)
	flags := []string{"-timeout=" + timeout.String()}
	if plain := f.goTest(false, fixtureStore, flags...); plain.status != 0 {
		t.Fatal("plain go test failed the final-signal fixture")
	}
	f.runner = buildFinalSignalProbe(t)
	runnerStatus := f.recordRunnerStatus(t)
	dir := t.TempDir()
	pidFile, trace := filepath.Join(dir, "pid"), filepath.Join(dir, "trace")
	f.env = append(f.env, "STORE_FIXTURE_SIGNAL_PID="+pidFile, "STORE_FIXTURE_SIGNAL_TRACE="+trace)

	const attempts = 100
	var early int
	for range attempts {
		for _, path := range []string{f.ledger, pidFile, trace, runnerStatus} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("reset the final-signal fixture")
			}
		}
		result := runFinalSignalProbe(t, f, pidFile, flags, delay)
		order, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal("final-signal fixture did not record receipt and look")
		}
		if string(order) == "received\nlook\n" {
			early++
			status, err := os.ReadFile(runnerStatus)
			if err != nil || string(status) != "1\n" || result.status != 1 ||
				!strings.Contains(result.output, "store-runner: FAIL interrupted by terminated;") {
				t.Fatal("runner passed a signal received before its final look")
			}
		}
	}
	t.Logf("%d of %d signals were received before the final look", early, attempts)
	if early != attempts {
		t.Fatal("final-signal fixture did not deliver every signal before the look")
	}
}

func runFinalSignalProbe(t *testing.T, f *processFixture, pidFile string, flags []string, delay time.Duration) fixtureResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := f.command(ctx, true, fixtureStore, flags...)
	outcome := make(chan fixtureResult, 1)
	go func() {
		output, err := cmd.CombinedOutput()
		outcome <- completedProcess(output, err)
	}()

	ticker := time.NewTicker(delay / 1000)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			<-outcome
			t.Fatal("final-signal fixture did not publish its ledger")
		case result := <-outcome:
			result.log(t, "final-signal fixture")
			t.Fatal("runner exited before the final-signal fixture sent TERM")
		case <-ticker.C:
			if _, err := os.Stat(f.ledger); err != nil {
				continue
			}
			pid, err := os.ReadFile(pidFile)
			if err != nil {
				continue
			}
			entries, err := os.ReadDir(f.tmp)
			if err != nil {
				cancel()
				<-outcome
				t.Fatal("inspect runner scratch at ledger publication")
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "store-runner-") {
					cancel()
					<-outcome
					t.Fatal("ledger appeared before the runner removed its scratch directory")
				}
			}
			number, err := strconv.Atoi(string(pid))
			if err != nil || number <= 0 {
				cancel()
				<-outcome
				t.Fatal("final-signal fixture did not record a valid runner PID")
			}
			process, err := os.FindProcess(number)
			if err != nil {
				cancel()
				<-outcome
				t.Fatal("final-signal fixture could not find its runner")
			}
			err = process.Signal(syscall.SIGTERM)
			_ = process.Release()
			if err != nil {
				cancel()
				<-outcome
				t.Fatal("final-signal fixture could not send TERM")
			}
			return <-outcome
		}
	}
}

// The overlay adds a rendezvous after rename so the harness can send TERM
// inside the publication window. The real receiver, look and exit path run.
func buildFinalSignalProbe(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal("locate final-signal fixture sources")
	}
	replacements := map[string]string{}
	for _, file := range []string{"exec_control_unix.go", "exec_stream_unix.go"} {
		path := filepath.Join(root, file)
		sourceBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read final-signal fixture sources")
		}
		source := strings.ReplaceAll(string(sourceBytes), "\r\n", "\n")
		switch file {
		case "exec_control_unix.go":
			source = strings.Replace(source, "case sig := <-signals:", "case sig := <-signals:\nfinalProbeNote(\"received\\n\")\nclose(finalProbeReceived)", 1)
			source = strings.Replace(source, "signals <-chan os.Signal) os.Signal {", "signals <-chan os.Signal) os.Signal {\nfinalProbeNote(\"look\\n\")", 1)
		case "exec_stream_unix.go":
			source = strings.Replace(source, "return os.Rename(file.Name(), path)", "return finalProbeRename(file.Name(), path)", 1)
			source += finalSignalProbeCode
		}
		replacement := filepath.Join(dir, file)
		if err := os.WriteFile(replacement, []byte(source), 0o600); err != nil {
			t.Fatal("write final-signal fixture sources")
		}
		replacements[path] = replacement
	}
	overlay := filepath.Join(dir, "overlay.json")
	body, err := json.Marshal(struct{ Replace map[string]string }{replacements})
	if err != nil {
		t.Fatal("encode final-signal fixture overlay")
	}
	if err := os.WriteFile(overlay, body, 0o600); err != nil {
		t.Fatal("write final-signal fixture overlay")
	}
	runner := filepath.Join(dir, "runner")
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixtureGo(), "build", "-buildvcs=false", "-overlay", overlay, "-o", runner, ".")
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Log(string(hexValue.ReplaceAll(output, []byte("<hex>"))))
		t.Fatal("build final-signal fixture runner")
	}
	return runner
}

const finalSignalProbeCode = `
var finalProbeReceived = make(chan struct{})

func finalProbeNote(event string) {
	trace, err := os.OpenFile(os.Getenv("STORE_FIXTURE_SIGNAL_TRACE"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer trace.Close()
	trace.WriteString(event)
}

func finalProbeRename(source, target string) error {
	if err := os.Rename(source, target); err != nil {
		return err
	}
	if target == os.Getenv("WITSELF_STORE_TEST_LEDGER") {
		// Announce the PID atomically so the reader never sees a partial write.
		path := os.Getenv("STORE_FIXTURE_SIGNAL_PID")
		if err := os.WriteFile(path+".tmp", []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
			return err
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			return err
		}
		select {
		case <-finalProbeReceived:
		case <-time.After(2 * testDelay(50 * time.Second)):
			return errors.New("final-signal fixture did not receive TERM")
		}
	}
	return nil
}
`
