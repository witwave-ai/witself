//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecCreditsOnlyPostExitWriteTime(t *testing.T) {
	const fatal = "a downstream write extended the wait by time before the process exited"
	var wait outputWait
	origin := time.Now()
	wait.trackWrite(true, origin)
	wait.trackWrite(false, origin.Add(f2Delay/4))
	wait.trackWrite(true, origin.Add(f2Delay/2))
	wait.exited = origin.Add(f2Delay)
	wait.trackWrite(false, origin.Add(3*f2Delay/2))
	if wait.credited != f2Delay/2 {
		t.Fatal(fatal)
	}
}

func TestExecUnionsOverlappingWritesAcrossDescriptors(t *testing.T) {
	const fatal = "overlapping writes across stdout and stderr were counted more than once or lost"
	var wait outputWait
	origin := time.Now()
	wait.exited = origin
	first := wait.trackWrite(true, origin.Add(f2Delay/4))
	overlap := wait.trackWrite(true, origin.Add(f2Delay/2))
	firstDone := wait.trackWrite(false, origin.Add(3*f2Delay/4))
	lastDone := wait.trackWrite(false, origin.Add(f2Delay))
	wait.trackWrite(true, origin.Add(3*f2Delay/2))
	wait.trackWrite(false, origin.Add(7*f2Delay/4))
	if !first || overlap || firstDone || !lastDone || wait.credited != f2Delay || wait.writers != 0 {
		t.Fatal(fatal)
	}
}

func TestExecSuspendsBothReadDeadlinesWhileWriting(t *testing.T) {
	const fatal = "a child output descriptor kept its deadline while the other was writing downstream"
	const untilDeadline = f2Delay / 100
	deadline := time.Now().Add(untilDeadline)
	child := process{silence: f2Delay, waiting: outputWait{exited: deadline.Add(-f2Delay)}}
	for range 2 {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(fatal)
		}
		t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
		if reader.SetReadDeadline(deadline) != nil {
			t.Fatal(fatal)
		}
		child.output = append(child.output, &processPipe{reader: reader, writer: writer})
	}
	child.writing(true)
	time.Sleep(time.Until(deadline.Add(untilDeadline)))
	for _, output := range child.output {
		if _, err := output.writer.Write([]byte{'x'}); err != nil {
			t.Fatal(fatal)
		}
		var one [1]byte
		if _, err := output.reader.Read(one[:]); err != nil || one[0] != 'x' {
			t.Fatal(fatal)
		}
	}
	child.writing(false)
}

func TestExecPausesInheritedPipeWaitOnlyForPostExitBackpressure(t *testing.T) {
	const fatal = "the inherited pipe wait credited downstream backpressure before the worker exited"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f2-cross-exit")
		pause := 4 * f2Delay / 5
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(2*f2Delay).String(), "STORE_FIXTURE_WORK_PAUSE="+pause.String())
		if routed {
			installOutputProxy(t, f, "pause", fatal)
		}
		started := startHostile(t, f, routed, fatal, "-json", f2TimeoutFlag)
		trackFixturePipeHolder(t, coord, fatal)
		awaitHostile(t, 2*f2Delay, func() bool {
			_, err := os.Stat(filepath.Join(coord, "pipe-owner-exited"))
			return err == nil
		}, fatal)
		exited := fixtureEvidenceTime(t, coord, "pipe-owner-exited", fatal)
		result := started.result(t, fatal)
		elapsed := time.Since(exited)
		written := fixtureEvidenceTime(t, coord, "pause-written", fatal)
		const tolerance = f2Delay / 10
		var afterExit time.Duration
		if routed {
			resumed := fixtureEvidenceTime(t, coord, "proxy-resumed", fatal)
			afterExit = resumed.Sub(exited)
			if afterExit < f2Delay/2 || afterExit >= f2Delay {
				t.Logf("downstream resumed %s after exit", afterExit)
				t.Fatal(fatal)
			}
		}
		expected := f2Delay + afterExit
		t.Logf("routed=%t worker pause=%s downstream stall after exit=%s elapsed since exit=%s", routed, exited.Sub(written), afterExit, elapsed)
		if !result.packageStatus(1, hostileImport) || result.hasOutput(f2HolderTail) ||
			exited.Sub(written) < pause-tolerance || elapsed < expected-tolerance || elapsed > expected+tolerance {
			result.log(t, "inherited output pipe")
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func fixtureEvidenceTime(t *testing.T, coord, name, fatal string) time.Time {
	t.Helper()
	info, err := os.Stat(filepath.Join(coord, name))
	if err != nil {
		t.Fatal(fatal)
	}
	return info.ModTime()
}

func TestExecInterruptedReplayStopsWithinDelay(t *testing.T) {
	const fatal = "SIGTERM during the replay of 300 MiB of passing output did not end the runner within one delay"
	f, coord := newHostileFixture(t, "f3-replay")
	plain := f.goTest(false, hostilePkg, f2TimeoutFlag)
	if !plain.packageStatus(0, hostileImport) || os.Remove(filepath.Join(coord, "ready")) != nil {
		plain.log(t, "plain")
		t.Fatal(fatal)
	}
	installOutputProxy(t, f, "replay", fatal)
	routed := f.goTest(true, hostilePkg, f2TimeoutFlag)
	elapsed, err := time.ParseDuration(string(readProcessFile(t, filepath.Join(coord, "replay-interruption"), fatal)))
	if !routed.packageStatus(1, hostileImport) || err != nil || elapsed >= f2Delay ||
		!strings.Contains(routed.output, "store-runner: FAIL interrupted by terminated; 0 results missing") {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	t.Logf("runner reaped %s after replay interruption, delay %s", elapsed, f2Delay)
	f.checkScratch(t, fatal)
}

type cancelOnReplayWrite struct {
	strings.Builder
	cancel context.CancelFunc
}

func (w *cancelOnReplayWrite) Write(p []byte) (int, error) {
	w.cancel()
	return w.Builder.Write(p)
}

func (w *cancelOnReplayWrite) WriteString(s string) (int, error) {
	w.cancel()
	return w.Builder.WriteString(s)
}

func TestExecChecksCancellationBeforeDecodingNextReplayRecord(t *testing.T) {
	const fatal = "replay read the next spool record after cancellation"
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(fatal)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	renderer.observe(Event{Action: "output", Output: "first record\n"})
	if _, err := renderer.file.WriteString("{"); err != nil {
		t.Fatal(fatal)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := cancelOnReplayWrite{cancel: cancel}
	if err := renderer.render(ctx, &out, ""); err != nil || out.String() != "first record\n" {
		t.Fatal(fatal)
	}
}

func TestExecCloseProxyKeepsBoundedFirstLinePrefix(t *testing.T) {
	const fatal = "the close-mode proxy kept more than a bounded prefix of its first line"
	f, coord := newHostileFixture(t, "f3-close-prefix")
	plain := f.goTest(false, hostilePkg, f2TimeoutFlag)
	installOutputProxy(t, f, "close", fatal)
	routed := f.goTest(true, hostilePkg, f2TimeoutFlag)
	prefix := readProcessFile(t, filepath.Join(coord, "first-line"), fatal)
	if !plain.packageStatus(1, hostileImport) || !routed.packageStatus(1, hostileImport) || string(prefix) != strings.Repeat("p", 1024) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}
