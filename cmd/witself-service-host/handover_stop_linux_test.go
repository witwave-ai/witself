package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

const stopProbeEnv = "WITSELF_TEST_HANDOVER_STOP=join"

func TestMain(m *testing.M) {
	if len(os.Args) == 1 && slices.Equal(os.Environ(), []string{stopProbeEnv}) {
		executable, err := os.Executable()
		if err == nil && filepath.Base(executable) == "witself-service-host" && os.Args[0] == executable {
			os.Exit(hostStopJoinProbe())
		}
	}
	os.Exit(m.Run())
}

func hostStopJoinProbe() int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	permit := make(chan struct{})
	_, end := notifyStops(func() {
		close(entered)
		<-permit
		cancel()
	})
	if !writeStopProbe(os.Stdout, 'r') {
		return 1
	}
	<-entered
	if !writeStopProbe(os.Stdout, 'c') || !readStopProbe(os.Stdin, 's') {
		return 2
	}
	started, ended := make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		end()
		close(ended)
	}()
	<-started
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ended:
		_ = writeStopProbe(os.Stdout, 'e')
		return 3
	case <-timer.C:
	}
	if !writeStopProbe(os.Stdout, 'b') || !readStopProbe(os.Stdin, 'g') {
		return 4
	}
	close(permit)
	<-ended
	end()
	if ctx.Err() != context.Canceled {
		_ = writeStopProbe(os.Stdout, 'n')
		return 5
	}
	if !writeStopProbe(os.Stdout, 'd') {
		return 6
	}
	return 0
}

func readStopProbe(reader io.Reader, want byte) bool {
	var observed [1]byte
	_, err := io.ReadFull(reader, observed[:])
	return err == nil && observed[0] == want
}

func writeStopProbe(writer io.Writer, value byte) bool {
	n, err := writer.Write([]byte{value})
	return err == nil && n == 1
}

func TestHostHandoverStop(t *testing.T) {
	t.Run("join", func(t *testing.T) {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal("could not locate the test executable")
		}
		raw, err := os.ReadFile(executable)
		probe := filepath.Join(t.TempDir(), "witself-service-host")
		if err != nil || os.WriteFile(probe, raw, 0700) != nil {
			t.Fatal("could not copy the test executable for the stop probe")
		}
		acks, announce, err := os.Pipe()
		if err != nil {
			t.Fatal("could not open stop acknowledgments")
		}
		defer func() { _ = acks.Close() }()
		defer func() { _ = announce.Close() }()
		waitPermit, permits, err := os.Pipe()
		if err != nil {
			t.Fatal("could not open stop permits")
		}
		defer func() { _ = waitPermit.Close() }()
		defer func() { _ = permits.Close() }()
		deadline := time.Now().Add(hostHangLimit)
		if acks.SetReadDeadline(deadline) != nil || permits.SetWriteDeadline(deadline) != nil {
			t.Fatal("could not bound stop probe exchanges")
		}
		cmd := exec.Command(probe)
		cmd.Env = []string{stopProbeEnv}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		child := &stagedProcess{command: cmd, done: make(chan struct{})}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = waitPermit, announce, &child.stderr
		cmd.WaitDelay = hostHangLimit
		if cmd.Start() != nil {
			t.Fatal("could not start the isolated stop probe")
		}
		go func() {
			child.err = cmd.Wait()
			close(child.done)
		}()
		t.Cleanup(func() { child.stop(t) })
		if announce.Close() != nil || waitPermit.Close() != nil {
			t.Fatal("could not close the child's pipe ends in the parent")
		}
		if !readStopProbe(acks, 'r') {
			t.Fatal("stop probe did not install notification")
		}
		if cmd.Process.Signal(syscall.SIGTERM) != nil || !readStopProbe(acks, 'c') {
			t.Fatal("isolated receiver did not enter its cancellation callback")
		}
		if !writeStopProbe(permits, 's') || !readStopProbe(acks, 'b') {
			t.Fatal("end did not wait for the receiving goroutine while cancellation was blocked")
		}
		if !writeStopProbe(permits, 'g') || !readStopProbe(acks, 'd') {
			t.Fatal("end did not return with the context cancelled after the receiver was released")
		}
		assertHostResult(t, child.wait(t), 0, "", "")
	})

	t.Run("quiet", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stops, end := notifyStops(cancel)
		end()
		end()
		if ctx.Err() != nil {
			t.Fatal("ending a quiet notification cancelled the start")
		}
		select {
		case <-stops:
			t.Fatal("ending a quiet notification closed or filled the stop channel")
		default:
		}
	})
}

func TestHostBadMarkerClosedStderr(t *testing.T) {
	cmd := exec.Command(buildHost(t), "bad-argument")
	cmd.Env = append(hostEnvironment(t, "local"), markerName+"=")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = hostHangLimit
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	reader, err := cmd.StderrPipe()
	if err != nil || reader.Close() != nil {
		t.Fatal("could not close the marker refusal's stderr reader")
	}
	child := &stagedProcess{command: cmd, done: make(chan struct{})}
	if cmd.Start() != nil {
		t.Fatal("could not start host with a closed stderr reader")
	}
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() { child.stop(t) })
	result := child.wait(t)
	result.stdout = stdout.String()
	assertHostResult(t, result, 6, "", "")
}
