//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const replayFramesPackage = "example.com/storefixture/internal/replayframes"

func TestExecReplayRealPrivateFrames(t *testing.T) {
	root := t.TempDir()
	copyProcessFixture(t, root)
	binary := filepath.Join(t.TempDir(), "replay-frames.test")
	ctx, cancel := context.WithTimeout(t.Context(), processLimit)
	defer cancel()
	build := exec.CommandContext(ctx, fixtureGo(), "test", "-c", "-cover", "-o", binary, "./internal/replayframes")
	build.Dir = root
	build.Env = append(build.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	if data, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay frame fixture: %v\n%s", err, data)
	}
	converter := fixtureConverterPath(t, "resolve test2json for replay frame fixtures")

	const (
		seed          = "-test.shuffle 23\n"
		receipt       = "coverage: 100.0% of statements\n"
		ordinaryPanic = "coverage: 18.0% of statements\npanic: test timed out after 1ns\npanic: ordinary fixture panic [recovered, repanicked]\n"
		diagnostic    = "interposed package diagnostic\n"
		withSuffix    = "coverage: 100.0% of statements in replay.test/diagnostic\n"
		seedSeparator = "seed relay separator\n"
		sameSeparator = "identical receipt separator\n"
		timeout       = "panic: test timed out after 100ms\n"
	)
	tests := []struct {
		name   string
		status int
		before string
		after  string
	}{
		{"early-exit", 2, seed, seed},
		{"ordinary-panic", 2, seed + ordinaryPanic, ordinaryPanic},
		{"interposed-diagnostic", 0, seed + diagnostic + receipt, diagnostic},
		{"interposed-receipt", 0, seed + withSuffix + receipt, withSuffix},
		{"seed-relay", 0, seed + seedSeparator + seed + receipt, seedSeparator + seed},
		{"identical-position", 0, seed + receipt + sameSeparator + receipt, receipt + sameSeparator},
		{"timeout", 2, seed + receipt + timeout, timeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			closing := closingLine(replayFramesPackage, tc.status, time.Millisecond)
			transcripts := make([][]byte, 2)
			for i := range transcripts {
				transcripts[i] = runReplayFrameFixture(t, binary, converter, tc.name, tc.status, closing)
				if got := replayFrameDiagnostics(t, transcripts[i]); got != tc.before {
					t.Fatalf("worker %d before replay: got %q, want %q", i, got, tc.before)
				}
			}
			for _, mode := range []struct {
				name string
				kind replayMode
			}{{"plain", replayText}, {"marked", replayMarked}, {"json", replayJSON}} {
				t.Run(mode.name, func(t *testing.T) {
					jsonMode := mode.kind == replayJSON
					var workers []workerTranscript
					for i, transcript := range transcripts {
						worker := replayFixtureWorker(t, "parallel", i, jsonMode)
						worker.closing = closing
						worker.renderer.seed = seed
						stream := eventStream{accounting: NewAccounting(replayFramesPackage, []string{"TestReplayFrames"}, 23), renderer: worker.renderer}
						_, _ = stream.Write(transcript)
						// An early exit or a panic need not have a complete accounting result.
						_, _ = stream.finish(tc.status, true)
						if stream.err != nil {
							t.Fatal(stream.err)
						}
						workers = append(workers, worker)
					}
					var replay bytes.Buffer
					if err := replayWorkers(t.Context(), &replay, workers, mode.kind); err != nil {
						t.Fatal(err)
					}
					data := replay.Bytes()
					if mode.kind == replayMarked {
						data = convertReplayFrameFixture(t, converter, data)
					}
					var got string
					if mode.kind == replayText {
						checkFanoutTextControls(t, data)
						for _, line := range strings.SplitAfter(replay.String(), "\n") {
							if replayFrameDiagnostic(line) {
								got += line
							}
						}
					} else {
						got = replayFrameDiagnostics(t, data)
					}
					if want := tc.after + tc.after; got != want {
						t.Fatalf("replayed diagnostics: got %q, want %q", got, want)
					}
				})
			}
		})
	}
}

func runReplayFrameFixture(t *testing.T, binary, converter, scenario string, status int, closing string) []byte {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), processLimit)
	defer cancel()
	timeout := "10s"
	if scenario == "timeout" {
		timeout = "100ms"
	}
	cmd := exec.CommandContext(ctx, binary, "-test.v=test2json", "-test.shuffle=23", "-test.timeout="+timeout,
		"-test.gocoverdir="+dir, "-test.coverprofile="+filepath.Join(dir, "worker.cover"))
	cmd.Env = append(cmd.Environ(), "STORE_REPLAY_FRAME_SCENARIO="+scenario, "TMPDIR="+dir, "GOTRACEBACK=single")
	run := completedProcess(cmd.CombinedOutput())
	if run.status != status {
		t.Fatalf("replay frame fixture exited %d, want %d\n%s", run.status, status, run.output)
	}
	return convertReplayFrameFixture(t, converter, []byte(run.output+"\x16"+closing))
}

func convertReplayFrameFixture(t *testing.T, converter string, input []byte) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, converter, "-p", replayFramesPackage)
	cmd.Stdin = bytes.NewReader(input)
	data, err := cmd.Output()
	if err != nil {
		t.Fatal("test2json did not convert the replay frame fixture")
	}
	return data
}

func replayFrameDiagnostics(t *testing.T, data []byte) string {
	t.Helper()
	var output strings.Builder
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for line := 1; scanner.Scan(); line++ {
		event, err := ParseEvent(scanner.Bytes(), line)
		if err != nil {
			t.Fatal(err)
		}
		if event.Action != "output" {
			continue
		}
		if replayFrameDiagnostic(event.Output) {
			output.WriteString(event.Output)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read replay frame fixture events: %v", err)
	}
	return output.String()
}

func replayFrameDiagnostic(line string) bool {
	return strings.HasPrefix(line, "-test.shuffle ") ||
		strings.HasPrefix(line, "coverage: ") ||
		strings.HasPrefix(line, "panic: ") ||
		line == "interposed package diagnostic\n" ||
		line == "seed relay separator\n" ||
		line == "identical receipt separator\n"
}
