//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	capturePacingInterruptMarker = "interrupt-activity"
	capturePacingInterruptHeader = "X-Capture-Test-Deadline"
)

type capturePacingDeadlineTransport struct {
	http.RoundTripper
	expire context.CancelCauseFunc
}

func (transport capturePacingDeadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.RoundTripper.RoundTrip(request)
	if err != nil || response.Header.Get(capturePacingInterruptHeader) != "1" {
		return response, err
	}
	_ = response.Body.Close()
	transport.expire(context.DeadlineExceeded)
	return nil, context.DeadlineExceeded
}

func runCapturePacingHelper(t *testing.T, dir, instant string) {
	t.Helper()
	nanos, err := strconv.ParseInt(instant, 10, 64)
	if err != nil {
		t.Fatal("synthetic child clock was invalid")
	}
	startCaptureFlushProcess = func(*exec.Cmd) error {
		_ = os.WriteFile(filepath.Join(dir, "unexpected-successor"), []byte("attempted"), 0o600)
		return errors.New("synthetic child cannot launch another successor")
	}
	newContext := transcriptFlushContext
	var deadlineContext context.Context
	if _, err := os.Stat(filepath.Join(dir, capturePacingInterruptMarker)); err == nil {
		ctx, expire := context.WithCancelCause(context.Background())
		defer expire(context.Canceled)
		deadlineContext = ctx
		newContext = func(bool) (context.Context, context.CancelFunc) {
			return ctx, func() { expire(context.Canceled) }
		}
		previous := http.DefaultTransport
		defer func() { http.DefaultTransport = previous }()
		http.DefaultTransport = capturePacingDeadlineTransport{RoundTripper: previous, expire: expire}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check pacing deadline control")
	}
	code := transcriptFlushWithClock([]string{"--runtime", os.Getenv("WITSELF_TEST_PACING_RUNTIME")},
		func() time.Time { return time.Unix(0, nanos).UTC() }, newContext)
	if deadlineContext != nil && !errors.Is(context.Cause(deadlineContext), context.DeadlineExceeded) {
		t.Fatal("pacing helper missed the activity deadline")
	}
	if err := os.WriteFile(filepath.Join(dir, "finished"), []byte(strconv.Itoa(code)), 0o600); err != nil {
		t.Fatal("could not record the synthetic child result")
	}
}

type capturePacingChild struct {
	dir, executable string
	f               *captureReceiptFixture
}

func newCapturePacingChild(t *testing.T, f *captureReceiptFixture) capturePacingChild {
	t.Helper()
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the synthetic test child")
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("DSH_HOME", dir)
	t.Setenv("WITSELF_HANDOFF_FIXTURE_DIR", dir)
	t.Setenv("WITSELF_HANDOFF_FIXTURE_BINARY", executable)
	wrapper := filepath.Join(dir, "capture-child")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$WITSELF_HANDOFF_FIXTURE_BINARY\" -test.run='^TestCaptureFlushHandoffHelper$' -test.timeout=15s\n"), 0o700); err != nil {
		t.Fatal("could not create the synthetic subprocess wrapper")
	}
	t.Setenv(witselfExecutableTestEnv, wrapper)
	return capturePacingChild{dir: dir, executable: executable, f: f}
}

func (c capturePacingChild) start(cmd *exec.Cmd) error {
	return c.startWithStderr(cmd, io.Discard)
}

func (c capturePacingChild) startWithStderr(cmd *exec.Cmd, stderr io.Writer) error {
	finished := filepath.Join(c.dir, "finished")
	if err := os.Remove(finished); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not clear the synthetic result marker")
	}
	cmd.Env = append(os.Environ(), captureDetachedFlushEnv+"=1",
		"WITSELF_HANDOFF_FIXTURE_CLOCK="+strconv.FormatInt(c.f.clock.now().UnixNano(), 10), "WITSELF_TEST_PACING_RUNTIME="+c.f.cfg.Runtime)
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return errors.New("synthetic subprocess returned an unexpected process result")
	}
	return nil
}

func (c capturePacingChild) run(t *testing.T, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.executable, "-test.run=^TestCaptureFlushHandoffHelper$", "-test.timeout=15s")
	if err := c.start(cmd); err != nil {
		t.Fatal("could not complete the synthetic subprocess")
	}
	c.check(t, want)
}

func (c capturePacingChild) check(t *testing.T, want int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.dir, "finished"))
	if err != nil || string(raw) != strconv.Itoa(want) {
		t.Fatalf("synthetic owner did not report exit %d", want)
	}
	c.checkNoHandoff(t)
}

func (c capturePacingChild) checkNoHandoff(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(c.dir, "unexpected-successor")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the successor attempted to start another generation")
	}
}

func runCapturePacingRestart(t *testing.T, f *captureReceiptFixture, interruptActivity bool) (code int, cooling bool) {
	t.Helper()
	child := newCapturePacingChild(t, f)
	if interruptActivity {
		if err := os.WriteFile(filepath.Join(child.dir, capturePacingInterruptMarker), nil, 0o600); err != nil {
			t.Fatal("write pacing deadline control")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, child.executable, "-test.run=^TestCaptureFlushHandoffHelper$", "-test.timeout=15s")
	var stderr bytes.Buffer
	if err := child.startWithStderr(cmd, &stderr); err != nil || ctx.Err() != nil {
		t.Fatal("restart helper process did not exit successfully")
	}
	raw, err := os.ReadFile(filepath.Join(child.dir, "finished"))
	if err != nil {
		t.Fatal("restart helper did not report a flush result")
	}
	code, err = strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal("restart helper reported an invalid flush result")
	}
	child.checkNoHandoff(t)
	return code, bytes.Contains(stderr.Bytes(), []byte("deferred group 1: cooling"))
}

func TestCaptureFlushPacingHandoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  int
		arrive bool
		held   bool
	}{
		{name: "normal_unlock", arrive: true},
		{name: "paced_unlock", first: http.StatusServiceUnavailable, arrive: true},
		{name: "failed_unlock", first: -1, arrive: true},
		{name: "only_cooling_at_unlock", first: http.StatusServiceUnavailable},
		{name: "only_held_arrival_at_failed_unlock", first: -1, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
				if attempt == 1 && tc.first == -1 {
					_, _ = io.WriteString(w, "{")
					return
				}
				status := 0
				if attempt == 1 {
					status = tc.first
				}
				writeCapturePacingReply(w, rows, status)
			}}
			newCaptureReceiptFixture(t, f)
			child := newCapturePacingChild(t, f)
			a := f.queue(1, "A")
			var b transcriptcapture.PendingEvent
			var calls atomic.Int32
			previous := startCaptureFlushProcess
			t.Cleanup(func() { startCaptureFlushProcess = previous })
			startCaptureFlushProcess = func(cmd *exec.Cmd) error {
				calls.Add(1)
				return child.start(cmd)
			}
			acquire := func(runtime string) (func(), bool, error) {
				release, acquired, err := transcriptcapture.AcquireFlushLock(runtime)
				if !acquired || err != nil {
					return release, acquired, err
				}
				return func() {
					defer release()
					if tc.arrive {
						b = f.queue(2, "B")
					} else if tc.held {
						event := identityHeldForeign(identityHeldFixture(f.cfg, "late-held", "B", "synthetic held arrival"))
						writeIdentityHeldFixture(t, f.home, f.cfg.Runtime, "99999999999999999997-late-held.json", event)
					}
					child.run(t, 0)
					_, _, appends := f.counts()
					if appends != 1 {
						t.Error("the contending subprocess sent while the parent owned the lease")
					}
				}, true, nil
			}
			var code int
			_ = captureExportStderr(t, func() {
				code = transcriptFlushWithLease([]string{"--runtime", f.cfg.Runtime}, f.clock.now, transcriptFlushContext, acquire)
			})
			if calls.Load() != int32(capturePacingBoolCount(tc.arrive)) || code != capturePacingBoolCount(tc.first != 0) {
				t.Fatal("unlock made an incorrect handoff or flush exit decision")
			}
			want := []captureReceiptCall{receiptAppendCall(1, receiptEventKeys(a)...)}
			if tc.arrive {
				child.check(t, capturePacingBoolCount(tc.first == http.StatusServiceUnavailable))
				if tc.first == -1 {
					want = append(want, receiptAppendCall(1, receiptEventKeys(a)...))
				}
				want = append(want, receiptAppendCall(2, receiptEventKeys(b)...))
			}
			assertCaptureAppendTrace(t, f, want...)
			if tc.first == http.StatusServiceUnavailable {
				if !f.pendingMatches(a) {
					t.Fatal("a fresh owner discarded outstanding cooldown work")
				}
				f.clock.advance(-capturePacingClockSkew)
				child.run(t, 1)
				assertCaptureAppendTrace(t, f, want...)
				f.clock.advance(capturePacingClockSkew + 30*time.Second - time.Nanosecond)
				child.run(t, 1)
				assertCaptureAppendTrace(t, f, want...)
				f.clock.advance(time.Nanosecond)
				child.run(t, 0)
				assertCaptureAppendTrace(t, f, append(want, receiptAppendCall(1, receiptEventKeys(a)...))...)
				if !f.pendingMatches() {
					t.Fatal("the due subprocess did not acknowledge the retained event")
				}
			}
		})
	}
	t.Run("empty_and_pathless_release_arrivals", func(t *testing.T) {
		for _, mode := range []string{"ready", "pathless", "pathless_after_work"} {
			t.Run(mode, func(t *testing.T) {
				f := &captureReceiptFixture{}
				newCaptureReceiptFixtureForRuntime(t, f, transcriptcapture.RuntimeCodex)
				child := newCapturePacingChild(t, f)
				var prior transcriptcapture.PendingEvent
				if mode == "pathless_after_work" {
					prior = f.queue(1, "persisted")
					prior.Event.SourceTranscriptPath = filepath.Join(f.home, "synthetic-source.jsonl")
					if _, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, filepath.Base(prior.Path), prior.Event); err != nil {
						t.Fatal("could not prepare persisted synthetic capture")
					}
				}
				var arrival transcriptcapture.PendingEvent
				var starts int
				previous := startCaptureFlushProcess
				t.Cleanup(func() { startCaptureFlushProcess = previous })
				startCaptureFlushProcess = func(cmd *exec.Cmd) error {
					starts++
					return child.start(cmd)
				}
				acquire := func(runtime string) (func(), bool, error) {
					release, acquired, err := transcriptcapture.AcquireFlushLock(runtime)
					if !acquired || err != nil {
						return release, acquired, err
					}
					return func() {
						defer release()
						arrival = f.queue(2, "release-arrival")
						if mode == "ready" {
							arrival.Event.SourceTranscriptPath = filepath.Join(f.home, "synthetic-source.jsonl")
							if _, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, filepath.Base(arrival.Path), arrival.Event); err != nil {
								t.Fatal("could not prepare eligible synthetic arrival")
							}
						}
						child.run(t, 0)
					}, true, nil
				}
				var code int
				output := captureExportStderr(t, func() {
					code = transcriptFlushWithLease([]string{"--runtime", f.cfg.Runtime}, f.clock.now, transcriptFlushContext, acquire)
				})
				if code != 0 || starts != 1 || !f.pendingMatches() {
					t.Fatal("release arrival failed to complete through exactly one successor")
				}
				child.check(t, 0)
				switch mode {
				case "ready":
					f.assertTrace(receiptActivityCallFor(arrival), receiptCreateCall(arrival), receiptAppendCall(1, receiptEventKeys(arrival)...))
				case "pathless_after_work":
					f.assertTrace(receiptActivityCallFor(prior), receiptCreateCall(prior), receiptAppendCall(1, receiptEventKeys(prior)...))
				default:
					f.assertTrace()
				}
				if mode != "ready" {
					skipped, err := transcriptcapture.SkippedSessions(f.cfg.Runtime)
					if err != nil || len(skipped) != 1 || skipped[0].Events != 1 || !strings.Contains(output, "skipped") {
						t.Fatal("quarantine and the skipped summary did not account for the release arrival")
					}
				}
			})
		}
	})
	t.Run("only_matching_terminal_reopens_release_readiness", func(t *testing.T) {
		for _, matching := range []bool{true, false} {
			name := "matching"
			if !matching {
				name = "different_turn"
			}
			t.Run(name, func(t *testing.T) {
				f := &captureReceiptFixture{}
				newCaptureReceiptFixture(t, f)
				child := newCapturePacingChild(t, f)
				prompt := f.queue(1, "fenced")
				prompt.Event.TurnID = "current-turn"
				prompt.Event.HookEvent = "UserPromptSubmit"
				if _, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, filepath.Base(prompt.Path), prompt.Event); err != nil {
					t.Fatal("could not prepare readiness fixture")
				}
				var terminal transcriptcapture.PendingEvent
				var starts int
				previous := startCaptureFlushProcess
				t.Cleanup(func() { startCaptureFlushProcess = previous })
				startCaptureFlushProcess = func(cmd *exec.Cmd) error {
					starts++
					return child.start(cmd)
				}
				acquire := func(runtime string) (func(), bool, error) {
					release, acquired, err := transcriptcapture.AcquireFlushLock(runtime)
					if !acquired || err != nil {
						return release, acquired, err
					}
					return func() {
						defer release()
						terminal = f.queue(2, prompt.Event.SessionID)
						terminal.Event.TurnID = prompt.Event.TurnID
						terminal.Event.RunID = prompt.Event.RunID
						terminal.Event.HookEvent = "Stop"
						if !matching {
							terminal.Event.TurnID = "different-turn"
						}
						if _, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, filepath.Base(terminal.Path), terminal.Event); err != nil {
							t.Fatal("could not prepare terminal fixture")
						}
						child.run(t, 0)
						pending, err := transcriptcapture.Pending(f.cfg.Runtime)
						if err != nil {
							t.Fatal("could not read synthetic readiness fixture")
						}
						// The matching arrival must not lift a real group error,
						// and a recorded attempt is not grounds for succession.
						drain := captureDrain{runtime: f.cfg.Runtime, now: f.clock.now}
						known := map[string]struct{}{prompt.Path: {}}
						blocked := map[string]error{prompt.Event.TranscriptExternalID(): errors.New("synthetic local failure")}
						if drain.handoff(pending, known, blocked, nil) {
							t.Error("a real readiness error authorized succession")
						}
						drain.attempted = map[string]struct{}{terminal.Path: {}}
						blocked[prompt.Event.TranscriptExternalID()] = nil
						if drain.handoff(pending, known, blocked, nil) {
							t.Error("an attempted event authorized succession")
						}
					}, true, nil
				}
				var code int
				_ = captureExportStderr(t, func() {
					code = transcriptFlushWithLease([]string{"--runtime", f.cfg.Runtime}, f.clock.now, transcriptFlushContext, acquire)
				})
				if code != capturePacingBoolCount(!matching) || starts != capturePacingBoolCount(matching) {
					t.Fatal("release spawned the wrong number of readiness successors")
				}
				if matching {
					child.check(t, 0)
					if !f.pendingMatches() {
						t.Fatal("matching terminal did not unblock the pending prompt")
					}
					f.assertTrace(receiptActivityCallFor(terminal), receiptCreateCall(prompt),
						receiptAppendCall(1, receiptEventKeys(prompt, terminal)...))
				} else {
					if !f.pendingMatches(prompt, terminal) {
						t.Fatal("a different terminal changed the retained events")
					}
					f.assertTrace()
				}
			})
		}
	})

	t.Run("restart_rederives_lost_park", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
			if rows[0].TranscriptID == "receipt-transcript-1" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		child := newCapturePacingChild(t, f)
		a := f.queue(1, "A")
		child.run(t, 1)
		if err := os.Remove(filepath.Join(filepath.Dir(a.Path), capturePacingFile)); err != nil {
			t.Fatal("could not drop the synthetic park between owners")
		}
		b := f.queue(2, "B")
		child.run(t, 1)
		if !f.pendingMatches(a) || !captureTestPacing(t, f, a).Parked {
			t.Fatal("a fresh subprocess did not re-derive the conflict park")
		}
		assertCaptureAppendTrace(t, f, receiptAppendCall(1, receiptEventKeys(a)...),
			receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...))
	})

	t.Run("restart_mismatch_due", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			// The first batch and the first individual attempt return decoded mismatches.
			if (attempt == 1 || attempt == 3) && len(rows) != 0 {
				rows[0].ExternalID += "-mismatch"
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		a0, a1, b := f.queue(1, "a"), f.queue(2, "a"), f.queue(3, "b")
		chargedAt := f.clock.now()
		due := chargedAt.Add(30 * time.Second)
		want := []captureReceiptCall{
			receiptActivityCallFor(a1), receiptActivityCallFor(b),
			receiptCreateCall(a0), receiptCreateCall(b),
			receiptAppendCall(1, receiptEventKeys(a0, a1)...),
			receiptAppendCall(2, receiptEventKeys(b)...),
			receiptAppendCall(1, receiptEventKeys(a0)...),
			receiptAppendCall(1, receiptEventKeys(a1)...),
		}
		assertCharge := func() {
			t.Helper()
			state := captureTestPacing(t, f, a0)
			ledger := state.Ledger
			if ledger.Step != 1 || ledger.Failures != 2 || !ledger.Due.Equal(due) ||
				len(ledger.Events) != 1 || ledger.Events[0] != captureEventKey(a0) ||
				state.Parked || state.Activity.Step != 0 {
				t.Fatal("restart did not preserve the original ledger charge")
			}
		}

		code, cooling := runCapturePacingRestart(t, f, false)
		f.assertTrace(want...)
		if code != 1 || !cooling || !f.pendingMatches(a0) {
			t.Fatal("mismatched fallback did not retain exactly one paced event")
		}
		assertCharge()

		f.clock.advance(due.Sub(f.clock.now()) - time.Nanosecond)
		earlyB := f.queue(4, "b")
		code, cooling = runCapturePacingRestart(t, f, false)
		want = append(want, receiptActivityCallFor(earlyB), receiptCreateCall(earlyB),
			receiptAppendCall(2, receiptEventKeys(earlyB)...))
		f.assertTrace(want...)
		if code != 1 || !cooling || !f.pendingMatches(a0) {
			t.Fatal("pre-due restart did not drain only the eligible group")
		}
		assertCharge()

		f.clock.advance(time.Nanosecond)
		code, cooling = runCapturePacingRestart(t, f, false)
		if code != 0 || cooling || !f.pendingMatches() {
			t.Fatal("retained fallback was not serviced at the exact due time")
		}
		f.assertTrace(append(want, receiptActivityCallFor(a0), receiptCreateCall(a0),
			receiptAppendCall(1, receiptEventKeys(a0)...))...)
		ledger := captureTestPacing(t, f, a0).Ledger
		if ledger.Step != 0 || ledger.Failures != 0 || !ledger.Due.IsZero() || len(ledger.Events) != 0 {
			t.Fatal("correlated retry did not reset ledger pacing")
		}
	})

	t.Run("restart_deadline_tail", func(t *testing.T) {
		f := &captureReceiptFixture{activity: func(w http.ResponseWriter, attempt int) {
			if attempt == 1 {
				// The response synchronizes expiry in the owner while this activity is in flight.
				w.Header().Set(capturePacingInterruptHeader, "1")
			}
			writeCaptureReceiptActivity(w)
		}}
		newCaptureReceiptFixture(t, f)
		first, second, third := f.queue(1, "a"), f.queue(2, "b"), f.queue(3, "c")
		code, cooling := runCapturePacingRestart(t, f, true)
		f.assertTrace(receiptActivityCallFor(first))
		if code != 1 || cooling || !f.pendingMatches(first, second, third) {
			t.Fatal("activity deadline did not leave the full snapshot pending")
		}

		arrival := f.queue(0, "d")
		if !f.pendingMatches(arrival, first, second, third) {
			t.Fatal("arrival does not precede the interrupted snapshot on disk")
		}
		code, cooling = runCapturePacingRestart(t, f, false)
		assertCaptureAppendTrace(t, f,
			receiptAppendCall(1, receiptEventKeys(second)...),
			receiptAppendCall(2, receiptEventKeys(third)...),
			receiptAppendCall(3, receiptEventKeys(first)...),
			receiptAppendCall(4, receiptEventKeys(arrival)...))
		f.assertTrace(
			receiptActivityCallFor(first),
			receiptActivityCallFor(second),
			receiptActivityCallFor(third),
			receiptActivityCallFor(first),
			receiptActivityCallFor(arrival),
			receiptCreateCall(second),
			receiptCreateCall(third),
			receiptCreateCall(first),
			receiptCreateCall(arrival),
			receiptAppendCall(1, receiptEventKeys(second)...),
			receiptAppendCall(2, receiptEventKeys(third)...),
			receiptAppendCall(3, receiptEventKeys(first)...),
			receiptAppendCall(4, receiptEventKeys(arrival)...))
		if code != 0 || cooling || !f.pendingMatches() {
			t.Fatal("resumed owner did not empty the interrupted snapshot and arrival")
		}
	})
}
