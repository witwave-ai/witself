package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestCaptureFlushGroupIsolation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "append_conflict", status: http.StatusConflict},
		{name: "append_server_failure", status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{
				append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
					if rows[0].TranscriptID == "receipt-transcript-1" {
						w.WriteHeader(tc.status)
						return
					}
					writeCaptureReceiptRows(w, rows)
				},
			}
			newCaptureReceiptFixture(t, f)
			first := f.queue(1, "first")
			second := f.queue(2, "second")
			if !f.pendingMatches(first, second) {
				t.Fatal("both independent groups must be pending before the flush")
			}

			code, _ := f.flush()
			if code != 1 {
				t.Fatal("the unresolved first group did not fail the flush")
			}
			if _, err := os.Stat(first.Path); err != nil {
				t.Fatal("the unresolved first group was not retained")
			}
			_, _, appends := f.counts()
			if appends == 1 && f.pendingMatches(first, second) {
				t.Fatal("B was not delivered while A failed")
			}
			if appends != 2 || !f.pendingMatches(first) {
				t.Fatal("the flush did not attempt both groups once and retain only the first")
			}
		})
	}
	t.Run("interleaved", testCaptureInterleavedGroups)
}

func testCaptureInterleavedGroups(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		create       bool
		transport    bool
		wantB        bool
		wantLaterA   bool
		wantConflict bool
	}{
		{name: "success", wantB: true, wantLaterA: true},
		{name: "bad_request", status: http.StatusBadRequest, wantB: true, wantLaterA: true},
		{name: "append_409", status: http.StatusConflict, wantB: true, wantConflict: true},
		{name: "append_500", status: http.StatusInternalServerError, wantB: true},
		{name: "append_599", status: 599, wantB: true},
		{name: "create_conflict", status: http.StatusConflict, create: true, wantB: true, wantConflict: true},
		{name: "create_500", status: http.StatusInternalServerError, create: true, wantB: true},
		{name: "unclassified_499", status: 499},
		{name: "truncated_success", transport: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for pass := 0; pass < 2; pass++ {
				f := &captureReceiptFixture{}
				f.create = func(w http.ResponseWriter, tr client.Transcript) {
					if tc.create && tr.ID == "receipt-transcript-1" {
						w.WriteHeader(tc.status)
					} else {
						writeReceiptTestTranscript(w, tr)
					}
				}
				f.append = func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
					switch {
					case rows[0].TranscriptID != "receipt-transcript-1":
						writeCaptureReceiptRows(w, rows)
					case tc.transport:
						_, _ = io.WriteString(w, "{")
					case !tc.create && tc.status != 0 && strings.HasPrefix(rows[0].ExternalID, "evt_receipt_01:"):
						w.WriteHeader(tc.status)
					default:
						writeCaptureReceiptRows(w, rows)
					}
				}
				newCaptureReceiptFixture(t, f)
				a0, b, a1 := f.queue(1, "A"), f.queue(2, "B"), f.queue(3, "A")
				code, output := f.flush()
				want := []transcriptcapture.PendingEvent{}
				if tc.status != 0 || tc.transport {
					want = append(want, a0)
				}
				if !tc.wantB {
					want = append(want, b)
				}
				if !tc.wantLaterA {
					want = append(want, a1)
				}
				if !f.pendingMatches(want...) || (code != 0) != (len(want) != 0) {
					t.Fatal("incorrect retention or result for an interleaved group")
				}
				_, creates, appends := f.counts()
				if creates != 2 || appends != 1+capturePacingBoolCount(tc.wantB)+capturePacingBoolCount(tc.wantLaterA)-capturePacingBoolCount(tc.create) {
					t.Fatalf("unexpected logical attempts: creates=%d appends=%d", creates, appends)
				}
				if tc.wantConflict && !strings.Contains(output, "ledger-conflict") {
					t.Error("a confirmed conflict did not park the group")
				}
				if tc.create && tc.wantConflict {
					if !captureTestPacing(t, f, a0).Parked {
						t.Fatal("create conflict did not persist a park")
					}
					f.clock.advance(time.Hour)
					f.queue(4, b.Event.SessionID)
					code, output = f.flush()
					if code != 1 || !f.pendingMatches(a0, a1) || !strings.Contains(output, "parked") {
						t.Fatal("fresh owner failed to respect create park or drain the independent group")
					}
					if activity, nextCreates, nextAppends := f.counts(); activity != 3 || nextCreates != creates+1 || nextAppends != appends+1 {
						t.Fatalf("fresh owner operation counts differed: activity=%d create=%d append=%d", activity, nextCreates, nextAppends)
					}
				}
			}
		})
	}
}

func capturePacingBoolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

type captureTestClock struct {
	nanos atomic.Int64
}

func newCaptureTestClock() *captureTestClock {
	c := &captureTestClock{}
	c.nanos.Store(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *captureTestClock) now() time.Time {
	return time.Unix(0, c.nanos.Load()).UTC()
}

func (c *captureTestClock) advance(d time.Duration) {
	c.nanos.Add(int64(d))
}

func writeReceiptTestTranscript(w http.ResponseWriter, transcript client.Transcript) {
	_ = json.NewEncoder(w).Encode(map[string]client.Transcript{"transcript": transcript})
}

func assertCaptureAppendTrace(t *testing.T, f *captureReceiptFixture, want ...captureReceiptCall) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var appends []captureReceiptCall
	for _, call := range f.calls {
		if call.kind == "append" {
			appends = append(appends, call)
		}
	}
	if len(appends) != len(want) {
		t.Fatalf("logical appends = %d, want %d", len(appends), len(want))
	}
	for i, call := range appends {
		if call.id != want[i].id || !slices.Equal(call.keys, want[i].keys) {
			t.Errorf("logical append %d had the wrong group or event order", i+1)
		}
	}
}

func captureTestPacing(t *testing.T, f *captureReceiptFixture, item transcriptcapture.PendingEvent) captureGroupPacing {
	t.Helper()
	pacing := loadCapturePacing(f.cfg.Runtime)
	if pacing.problem != "" {
		t.Fatal("synthetic pacing could not be read")
	}
	return pacing.Groups[captureGroupKey(item.Event)]
}

func TestCaptureFlushPacingBoundaries(t *testing.T) {
	var accept atomic.Bool
	f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
		if rows[0].TranscriptID == "receipt-transcript-1" && !accept.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writeCaptureReceiptRows(w, rows)
	}}
	newCaptureReceiptFixture(t, f)
	a := f.queue(1, "A")
	b := f.queue(2, "B")
	want := []captureReceiptCall{receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...)}
	code, stderr := f.flush()
	f.assertOutcome(code, 1, stderr, "ledger server failures 1", a)
	assertCaptureAppendTrace(t, f, want...)
	delays := []time.Duration{30 * time.Second, 5 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, delay := range delays {
		before := f.clock.now()
		state := captureTestPacing(t, f, a).Ledger
		if state.Step != min(i+1, 3) || state.Failures != uint64(i+1) || !state.Due.Equal(before.Add(delay)) {
			t.Fatalf("incorrect durable pacing at ladder index %d", i+1)
		}
		f.clock.advance(delay - time.Nanosecond)
		beforeActivity, beforeCreate, _ := f.counts()
		b = f.queue(3+i, "B")
		want = append(want, receiptAppendCall(2, receiptEventKeys(b)...))
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "cooling", a)
		if activity, creates, _ := f.counts(); activity != beforeActivity+1 || creates != beforeCreate+1 {
			t.Fatal("a pre-due trigger sent activity or create for the cooling group")
		}
		assertCaptureAppendTrace(t, f, want...)
		if state := captureTestPacing(t, f, a).Ledger; !state.Due.Equal(before.Add(delay)) || state.Failures != uint64(i+1) {
			t.Fatal("new work or a different group's success changed the delay")
		}
		f.clock.advance(time.Nanosecond)
		accept.Store(i == len(delays)-1)
		code, stderr = f.flush()
		want = append(want, receiptAppendCall(1, receiptEventKeys(a)...))
		assertCaptureAppendTrace(t, f, want...)
		if accept.Load() {
			f.assertOutcome(code, 0, stderr, "flushed 1")
		} else {
			f.assertOutcome(code, 1, stderr, "server failure", a)
		}
	}
	if captureTestPacing(t, f, a).Ledger.Step != 0 {
		t.Fatal("correlated deferred work did not reset pacing")
	}
	accept.Store(false)
	a = f.queue(9, "A")
	code, stderr = f.flush()
	f.assertOutcome(code, 1, stderr, "server failure", a)
	if state := captureTestPacing(t, f, a).Ledger; state.Step != 1 || state.Failures != 1 {
		t.Fatal("a new failure did not start at the first step")
	}
}

func TestCaptureFlushRotatesEligibleGroups(t *testing.T) {
	t.Run("chunks_and_arrivals", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 1 {
				barrier.hold()
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		a := f.queueEntries(1, "A", 2*maxCaptureAppendBatchEntries+1)
		b := f.queueEntries(2, "B", maxCaptureAppendBatchEntries+1)
		ak, bk := receiptEventKeys(a), receiptEventKeys(b)
		var c transcriptcapture.PendingEvent
		code, stderr := f.flushAtBarrier(barrier, func() (err error) {
			c, err = f.enqueueEntries(3, "C", 1)
			return err
		})
		f.assertOutcome(code, 0, stderr, "flushed 3")
		n := maxCaptureAppendBatchEntries
		f.assertTrace(
			receiptActivityCallFor(a), receiptActivityCallFor(b), receiptCreateCall(a), receiptCreateCall(b),
			receiptAppendCall(1, ak[:n]...), receiptAppendCall(2, bk[:n]...),
			receiptAppendCall(1, ak[n:2*n]...), receiptAppendCall(2, bk[n:]...),
			receiptAppendCall(1, ak[2*n:]...), receiptActivityCallFor(c), receiptCreateCall(c),
			receiptAppendCall(3, receiptEventKeys(c)...),
		)
	})
	t.Run("deadline_preserves_waiting_tail", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		ctx, expire := context.WithCancelCause(context.Background())
		defer expire(context.Canceled)
		f := &captureReceiptFixture{activity: func(w http.ResponseWriter, attempt int) {
			if attempt == 1 {
				barrier.hold()
			}
			writeCaptureReceiptActivity(w)
		}}
		newCaptureReceiptFixture(t, f)
		a, b, c := f.queue(1, "A"), f.queue(2, "B"), f.queue(3, "C")
		done := make(chan int, 1)
		go func() {
			code, _ := f.flushWithContext(func(bool) (context.Context, context.CancelFunc) {
				return ctx, func() {}
			})
			done <- code
		}()
		select {
		case <-barrier.reached:
		case <-time.After(10 * time.Second):
			close(barrier.resume)
			<-done
			t.Fatal("deadline control did not reach its request barrier")
		}
		expire(context.DeadlineExceeded)
		close(barrier.resume)
		if code := <-done; code != 1 || !f.pendingMatches(a, b, c) {
			t.Fatal("deadline did not retain the finite snapshot")
		}
		d := f.queue(0, "D")
		code, stderr := f.flush()
		f.assertOutcome(code, 0, stderr, "flushed 4")
		assertCaptureAppendTrace(t, f,
			receiptAppendCall(1, receiptEventKeys(b)...), receiptAppendCall(2, receiptEventKeys(c)...),
			receiptAppendCall(3, receiptEventKeys(a)...), receiptAppendCall(4, receiptEventKeys(d)...))
	})
	t.Run("successive_deadlines_preserve_operation_turns", func(t *testing.T) {
		type interruption struct {
			kind            string
			cancel          context.CancelCauseFunc
			ownerReturned   chan struct{}
			handlerReturned chan struct{}
		}
		var current atomic.Pointer[interruption]
		interrupt := func(kind string) bool {
			stop := current.Load()
			if stop == nil || stop.kind != kind {
				return false
			}
			stop.cancel(context.DeadlineExceeded)
			<-stop.ownerReturned
			close(stop.handlerReturned)
			return true
		}
		f := &captureReceiptFixture{
			activity: func(w http.ResponseWriter, _ int) {
				if !interrupt("activity") {
					writeCaptureReceiptActivity(w)
				}
			},
			create: func(w http.ResponseWriter, tr client.Transcript) {
				if !interrupt("create") {
					writeReceiptTestTranscript(w, tr)
				}
			},
			append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
				if !interrupt("append") {
					writeCaptureReceiptRows(w, rows)
				}
			},
		}
		newCaptureReceiptFixture(t, f)
		a := f.queueEntries(1, "deadline-first", maxCaptureAppendBatchEntries+1)
		b := f.queue(2, "deadline-second")
		c := f.queue(3, "deadline-third")
		run := func(kind string) {
			t.Helper()
			deadline, limit := context.WithTimeout(context.Background(), 10*time.Second)
			defer limit()
			ctx, cancel := context.WithCancelCause(deadline)
			defer cancel(context.Canceled)
			stop := &interruption{kind: kind, cancel: cancel,
				ownerReturned: make(chan struct{}), handlerReturned: make(chan struct{})}
			current.Store(stop)
			code, stderr := f.flushWithContext(func(bool) (context.Context, context.CancelFunc) {
				return ctx, func() {}
			})
			current.Store(nil)
			close(stop.ownerReturned)
			select {
			case <-stop.handlerReturned:
			case <-deadline.Done():
				t.Fatal("deadline fixture handler did not join")
			}
			f.assertOutcome(code, 1, stderr, "", a, b, c)
		}
		run("activity")
		want := []captureReceiptCall{receiptActivityCallFor(a)}
		f.assertTrace(want...)

		run("create")
		want = append(want, receiptActivityCallFor(b), receiptActivityCallFor(c),
			receiptActivityCallFor(a), receiptCreateCall(b))
		f.assertTrace(want...)

		run("append")
		want = append(want, receiptActivityCallFor(c), receiptActivityCallFor(a), receiptActivityCallFor(b),
			receiptCreateCall(c), receiptCreateCall(a), receiptCreateCall(b), receiptAppendCall(2, receiptEventKeys(c)...))
		f.assertTrace(want...)

		code, stderr := f.flush()
		f.assertOutcome(code, 0, stderr, "")
		keys := receiptEventKeys(a)
		f.assertTrace(append(want, receiptActivityCallFor(a), receiptActivityCallFor(b), receiptActivityCallFor(c),
			receiptCreateCall(a), receiptCreateCall(b), receiptCreateCall(c),
			receiptAppendCall(3, keys[:maxCaptureAppendBatchEntries]...), receiptAppendCall(1, receiptEventKeys(b)...),
			receiptAppendCall(2, receiptEventKeys(c)...), receiptAppendCall(3, keys[maxCaptureAppendBatchEntries:]...))...)
	})
	t.Run("bounded_overflow_continues_past_retained_prefix", func(t *testing.T) {
		for _, limit := range []int{3, maxCapturePacingKeys} {
			size := limit + 2
			if limit == 3 {
				size = 11
			}
			stable := make([]string, size)
			for i := range stable {
				stable[i] = capturePacingKey("stable", strconv.Itoa(i))
			}
			var resume []string
			var cursor string
			for turn, expected := range stable {
				// A new queue entry sorts ahead of all groups on each restart.
				keys := append([]string{capturePacingKey("arrival", strconv.Itoa(turn))}, stable...)
				if turn == 0 {
					keys = stable
				}
				groups := make([]*captureWorkGroup, 0, len(keys))
				byKey := make(map[string]*captureWorkGroup, len(keys))
				for position, key := range keys {
					group := &captureWorkGroup{key: key, position: position}
					groups = append(groups, group)
					byKey[key] = group
				}
				queue := orderCaptureGroups(groups, byKey, resume, cursor, limit)
				if queue[0].key != expected {
					t.Fatalf("stable group missed turn %d with capacity %d", turn+1, limit)
				}
				cursor = queue[limit].key
				resume = captureResumeAfterTurn(queue[1:], queue[0], limit)
				if len(resume) != limit {
					t.Fatal("resume exceeded or failed to fill capacity")
				}
			}
		}
	})

}

func TestCaptureFlushPacedFallback(t *testing.T) {
	for _, tc := range []struct {
		name              string
		first, second     int
		previous          bool
		wantStep          int
		wantExtraFailures uint64
	}{
		{name: "both_correlate"},
		{name: "first_individual_mismatch", first: -1, wantStep: 1, wantExtraFailures: 1},
		{name: "second_individual_mismatch", second: -1, wantStep: 1, wantExtraFailures: 1},
		{name: "two_bad_responses_at_intermediate_step", first: -1, second: 503, previous: true, wantStep: 2, wantExtraFailures: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			barrier := newCaptureReceiptBarrier()
			var phase atomic.Int32
			var calls atomic.Int32
			var chargedAt time.Time
			var a, a1 transcriptcapture.PendingEvent
			f := &captureReceiptFixture{}
			f.append = func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
				if phase.Load() == 0 {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				if phase.Load() != 1 {
					writeCaptureReceiptRows(w, rows)
					return
				}
				switch calls.Add(1) {
				case 1:
					barrier.hold()
					writeCaptureReceiptRows(w, rows[:1])
				case 2:
					pacing := loadCapturePacing(f.cfg.Runtime)
					state := pacing.Groups[captureGroupKey(a.Event)].Ledger
					if state.Step == 0 || state.Failures != 1+uint64(capturePacingBoolCount(tc.previous)) || !state.Due.Equal(chargedAt.Add(capturePacingDelay(state.Step))) {
						t.Error("the batch mismatch was not charged before the independent request")
					}
					f.clock.advance(7 * time.Second)
					writeCaptureReceiptRows(w, rows)
				case 3, 4:
					attempt := calls.Load()
					if attempt == 4 {
						pacing := loadCapturePacing(f.cfg.Runtime)
						state := pacing.Groups[captureGroupKey(a.Event)].Ledger
						if state.Step == 0 {
							t.Error("pacing reset before both individual receipts had arrived")
						}
						if tc.first == 0 {
							if _, err := os.Stat(a.Path); !errors.Is(err, os.ErrNotExist) {
								t.Error("the first correlated individual receipt did not acknowledge its event")
							}
						}
						if _, err := os.Stat(a1.Path); err != nil {
							t.Error("the last event was removed before its reply")
						}
					}
					reply := tc.first
					if attempt == 4 {
						reply = tc.second
					}
					writeCapturePacingReply(w, rows, reply)
				default:
					t.Error("the owner started another batch or repeated an individual attempt")
					writeCaptureReceiptRows(w, rows)
				}
			}
			newCaptureReceiptFixture(t, f)
			a, a1 = f.queue(1, "A"), f.queue(2, "A")
			var want []captureReceiptCall
			if tc.previous {
				code, stderr := f.flush()
				f.assertOutcome(code, 1, stderr, "server failure", a, a1)
				want = append(want, receiptAppendCall(1, receiptEventKeys(a, a1)...))
				f.clock.advance(30 * time.Second)
			}
			b := f.queue(3, "B")
			chargedAt = f.clock.now()
			phase.Store(1)
			var newA transcriptcapture.PendingEvent
			code, stderr := f.flushAtBarrier(barrier, func() (err error) {
				newA, err = f.enqueueEntries(4, "A", 1)
				return err
			})
			want = append(want, receiptAppendCall(1, receiptEventKeys(a, a1)...), receiptAppendCall(2, receiptEventKeys(b)...),
				receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(1, receiptEventKeys(a1)...))
			assertCaptureAppendTrace(t, f, want...)
			state := captureTestPacing(t, f, a).Ledger
			if tc.wantStep == 0 {
				f.assertOutcome(code, 0, stderr, "flushed 3", newA)
				if state.Step != 0 {
					t.Fatal("fully correlated fallback did not reset pacing")
				}
				phase.Store(2)
				code, stderr = f.flush()
				f.assertOutcome(code, 0, stderr, "flushed 1")
				assertCaptureAppendTrace(t, f, append(want, receiptAppendCall(1, receiptEventKeys(newA)...))...)
				return
			}
			var retained []transcriptcapture.PendingEvent
			if tc.first != 0 {
				retained = append(retained, a)
			}
			if tc.second != 0 {
				retained = append(retained, a1)
			}
			retained = append(retained, newA)
			f.assertOutcome(code, 1, stderr, "cooling", retained...)
			due := chargedAt.Add(capturePacingDelay(tc.wantStep))
			if state.Step != tc.wantStep || !state.Due.Equal(due) ||
				state.Failures != 1+uint64(capturePacingBoolCount(tc.previous))+tc.wantExtraFailures {
				t.Fatal("multiple bad replies changed the charge time or counted as multiple pacing steps")
			}
			phase.Store(2)
			f.clock.advance(due.Sub(f.clock.now()) - time.Nanosecond)
			earlyB := f.queue(5, "B")
			code, stderr = f.flush()
			f.assertOutcome(code, 1, stderr, "cooling", retained...)
			want = append(want, receiptAppendCall(2, receiptEventKeys(earlyB)...))
			assertCaptureAppendTrace(t, f, want...)
			f.clock.advance(time.Nanosecond)
			code, stderr = f.flush()
			f.assertOutcome(code, 0, stderr, "flushed ")
			assertCaptureAppendTrace(t, f, append(want, receiptAppendCall(1, receiptEventKeys(retained...)...))...)
		})
	}

	t.Run("due_append_then_ordinary_isolation_continues", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			switch attempt {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2, 4:
				w.WriteHeader(http.StatusBadRequest)
			default:
				writeCaptureReceiptRows(w, rows)
			}
		}}
		newCaptureReceiptFixture(t, f)
		a0, a1 := f.queue(1, "isolation"), f.queue(2, "isolation")
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "", a0, a1)
		if state := captureTestPacing(t, f, a0).Ledger; state.Step != 1 || state.Failures != 1 {
			t.Fatal("setup did not establish one append failure")
		}
		f.clock.advance(30 * time.Second)
		b, a2 := f.queue(3, "independent"), f.queue(4, "isolation")
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "", a0)
		f.assertTrace(
			receiptActivityCallFor(a1), receiptCreateCall(a0), receiptAppendCall(1, receiptEventKeys(a0, a1)...),
			receiptActivityCallFor(a2), receiptActivityCallFor(b), receiptCreateCall(a0), receiptCreateCall(b),
			receiptAppendCall(1, receiptEventKeys(a0, a1)...), receiptAppendCall(2, receiptEventKeys(b)...),
			receiptAppendCall(1, receiptEventKeys(a0)...), receiptAppendCall(1, receiptEventKeys(a1)...),
			receiptAppendCall(1, receiptEventKeys(a2)...),
		)
		if state := captureTestPacing(t, f, a0).Ledger; state.Step != 1 || state.Failures != 1 ||
			!state.Due.Equal(f.clock.now()) || !slices.Equal(state.Events, []string{captureEventKey(a0)}) {
			t.Fatal("ordinary isolation advanced, cleared or hid the previous append failure")
		}
	})

	for _, status := range []int{409, 503} {
		t.Run(fmt.Sprintf("bad_request_then_%d", status), func(t *testing.T) {
			f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
				switch attempt {
				case 1:
					w.WriteHeader(http.StatusBadRequest)
				case 4:
					w.WriteHeader(status)
				default:
					writeCaptureReceiptRows(w, rows)
				}
			}}
			newCaptureReceiptFixture(t, f)
			a0, a1, a2, b := f.queue(1, "A"), f.queue(2, "A"), f.queue(3, "A"), f.queue(4, "B")
			code, stderr := f.flush()
			reason := "cooling"
			if status == 409 {
				reason = "ledger-conflict"
			}
			f.assertOutcome(code, 1, stderr, reason, a1, a2)
			want := []captureReceiptCall{
				receiptAppendCall(1, receiptEventKeys(a0, a1, a2)...), receiptAppendCall(2, receiptEventKeys(b)...),
				receiptAppendCall(1, receiptEventKeys(a0)...), receiptAppendCall(1, receiptEventKeys(a1)...),
			}
			assertCaptureAppendTrace(t, f, want...)
			code, stderr = f.flush()
			f.assertOutcome(code, 1, stderr, reason, a1, a2)
			assertCaptureAppendTrace(t, f, want...)
		})
	}

	t.Run("mismatch_then_conflict", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			switch attempt {
			case 1:
				writeCaptureReceiptRows(w, nil)
			case 3:
				w.WriteHeader(http.StatusConflict)
			default:
				writeCaptureReceiptRows(w, rows)
			}
		}}
		newCaptureReceiptFixture(t, f)
		a, a1, b := f.queue(1, "A"), f.queue(2, "A"), f.queue(3, "B")
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "ledger-conflict", a, a1)
		assertCaptureAppendTrace(t, f, receiptAppendCall(1, receiptEventKeys(a, a1)...),
			receiptAppendCall(2, receiptEventKeys(b)...), receiptAppendCall(1, receiptEventKeys(a)...))
	})
}

func writeCapturePacingReply(w http.ResponseWriter, rows []client.TranscriptEntry, reply int) {
	switch reply {
	case -1:
		writeCaptureReceiptRows(w, nil)
	case 0:
		writeCaptureReceiptRows(w, rows)
	default:
		w.WriteHeader(reply)
	}
}

func TestCaptureFlushPacedChunksAndCreate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chunks     int
		attempt    int
		failure    string
		reply      int
		wantPacing bool
	}{
		{name: "uncorrelated_create", chunks: 1, failure: "create", wantPacing: true},
		{name: "uncorrelated_single", chunks: 1, attempt: 1, reply: -1, wantPacing: true},
		{name: "uncorrelated_middle", chunks: 3, attempt: 2, reply: -1, wantPacing: true},
		{name: "server_failure_middle", chunks: 3, attempt: 2, reply: 503, wantPacing: true},
		{name: "interrupted_middle", chunks: 3, attempt: 2, failure: "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var retry atomic.Bool
			f := &captureReceiptFixture{
				create: func(w http.ResponseWriter, tr client.Transcript) {
					if !retry.Load() && tc.failure == "create" {
						tr.ExternalID = ""
					}
					writeReceiptTestTranscript(w, tr)
				},
				append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
					if !retry.Load() && attempt == tc.attempt {
						if tc.failure == "decode" {
							_, _ = io.WriteString(w, "{")
							return
						}
						writeCapturePacingReply(w, rows, tc.reply)
						return
					}
					writeCaptureReceiptRows(w, rows)
				},
			}
			newCaptureReceiptFixture(t, f)
			a := f.queueEntries(1, "A", (tc.chunks-1)*maxCaptureAppendBatchEntries+1)
			code, _ := f.flush()
			if code != 1 || !f.pendingMatches(a) {
				t.Fatal("a failed create or chunk did not retain the full event")
			}
			_, creates, appends := f.counts()
			if creates != 1 || appends != tc.attempt {
				t.Fatalf("failed create or chunk allowed further requests: creates=%d appends=%d", creates, appends)
			}
			if state := captureTestPacing(t, f, a).Ledger; (state.Step == 1) != tc.wantPacing {
				t.Fatal("failure was classified incorrectly for pacing")
			}
			retry.Store(true)
			if tc.wantPacing {
				f.clock.advance(30*time.Second - time.Nanosecond)
				code, _ = f.flush()
				_, nextCreates, nextAppends := f.counts()
				if code != 1 || nextCreates != creates || nextAppends != appends {
					t.Fatal("a pre-due owner retried a failed operation")
				}
				f.clock.advance(time.Nanosecond)
			}
			code, stderr := f.flush()
			f.assertOutcome(code, 0, stderr, "flushed 1")
			keys := receiptEventKeys(a)
			var all []captureReceiptCall
			var prefix []captureReceiptCall
			for chunk := range slices.Chunk(keys, maxCaptureAppendBatchEntries) {
				call := receiptAppendCall(1, chunk...)
				all = append(all, call)
				if len(all) <= tc.attempt {
					prefix = append(prefix, call)
				}
			}
			assertCaptureAppendTrace(t, f, append(prefix, all...)...)
		})
	}
}

func TestCaptureFlushPacedActivity(t *testing.T) {
	t.Run("server_failure_with_independent_ledger", func(t *testing.T) {
		f := &captureReceiptFixture{activity: func(w http.ResponseWriter, attempt int) {
			if attempt == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeCaptureReceiptActivity(w)
		}}
		newCaptureReceiptFixture(t, f)
		a, b := f.queue(1, "A"), f.queue(2, "B")
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "activity server failures 1", a)
		f.assertTrace(receiptActivityCallFor(a), receiptActivityCallFor(b), receiptCreateCall(a),
			receiptCreateCall(b), receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...))
		state := captureTestPacing(t, f, a)
		if state.Activity.Step != 1 || state.Ledger.Step != 0 {
			t.Fatal("activity and ledger backoff were not independent")
		}
		f.clock.advance(30*time.Second - time.Nanosecond)
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "cooling", a)
		if activity, creates, appends := f.counts(); activity != 2 || creates != 2 || appends != 2 {
			t.Fatal("activity cooldown allowed an additional request before its due time")
		}
		f.clock.advance(time.Nanosecond)
		code, stderr = f.flush()
		f.assertOutcome(code, 0, stderr, "flushed 1")
		f.assertTrace(receiptActivityCallFor(a), receiptActivityCallFor(b), receiptCreateCall(a), receiptCreateCall(b),
			receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...),
			receiptActivityCallFor(a), receiptCreateCall(a), receiptAppendCall(1, receiptEventKeys(a)...))
	})
	t.Run("older_activity_route", func(t *testing.T) {
		f := &captureReceiptFixture{activity: func(w http.ResponseWriter, _ int) {
			w.WriteHeader(http.StatusNotFound)
		}}
		newCaptureReceiptFixture(t, f)
		a := f.queue(1, "A")
		code, stderr := f.flush()
		f.assertOutcome(code, 0, stderr, "flushed 1")
		f.assertTrace(receiptActivityCallFor(a), receiptCreateCall(a), receiptAppendCall(1, receiptEventKeys(a)...))
	})
}

func TestCaptureFlushPacingRecovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record []byte
		reason string
	}{
		{name: "missing"},
		{name: "duplicate_version", record: []byte(`{"version":2,"version":1}`), reason: "pacing-invalid"},
		{name: "case_aliased_version", record: []byte(`{"version":2,"Version":1}`), reason: "pacing-invalid"},
		{name: "alias_without_canonical_version", record: []byte(`{"Version":1}`), reason: "pacing-invalid"},
		{name: "malformed", record: []byte("local synthetic canary"), reason: "pacing-invalid"},
		{name: "unsupported", record: []byte(`{"version":42}`), reason: "pacing-unsupported"},
		{name: "partial_publication", record: []byte(`{"version":`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
				if attempt == 1 {
					w.WriteHeader(http.StatusConflict)
					return
				}
				writeCaptureReceiptRows(w, rows)
			}}
			newCaptureReceiptFixture(t, f)
			a, b := f.queue(1, "A"), f.queue(2, "B")
			path := filepath.Join(filepath.Dir(a.Path), capturePacingFile)
			replacedPath := path
			if tc.name == "partial_publication" {
				replacedPath += ".pending"
			}
			if tc.record != nil {
				if err := os.WriteFile(replacedPath, tc.record, 0o600); err != nil {
					t.Fatal("could not create the synthetic advisory input")
				}
			}
			code, stderr := f.flush()
			f.assertOutcome(code, 1, stderr, tc.reason, a)
			if tc.reason != "" {
				raw, err := os.ReadFile(replacedPath)
				if err != nil || !bytes.Equal(raw, tc.record) || strings.Contains(stderr, "local synthetic canary") {
					t.Fatal("an invalid or unsupported record was changed or disclosed")
				}
			} else {
				info, err := os.Stat(path)
				if err != nil || !info.Mode().IsRegular() || !integrationFileModeMatches(info.Mode(), 0o600) || !captureTestPacing(t, f, a).Parked {
					t.Fatal("a confirmed conflict did not publish private pacing")
				}
				if _, err := os.Stat(path + ".pending"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("publication left a staging file")
				}
			}
			assertCaptureAppendTrace(t, f, receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...))
		})
	}
	t.Run("rollback_and_future_boundaries", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		a := f.queue(1, "clock")
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "", a)
		want := []captureReceiptCall{receiptAppendCall(1, receiptEventKeys(a)...)}
		f.clock.advance(-capturePacingClockSkew)
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "", a)
		assertCaptureAppendTrace(t, f, want...)
		f.clock.advance(capturePacingClockSkew + 30*time.Second - time.Nanosecond)
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "", a)
		assertCaptureAppendTrace(t, f, want...)
		f.clock.advance(time.Nanosecond)
		code, stderr = f.flush()
		f.assertOutcome(code, 0, stderr, "")
		want = append(want, receiptAppendCall(1, receiptEventKeys(a)...))
		assertCaptureAppendTrace(t, f, want...)

		for _, offset := range []time.Duration{capturePacingClockSkew + time.Nanosecond, 24 * time.Hour} {
			a = f.queue(2, "clock")
			pacing := loadCapturePacing(f.cfg.Runtime)
			pacing.put(captureGroupKey(a.Event), captureGroupPacing{Ledger: captureBackoff{
				Operation: captureAppend, Step: 1, Failures: 1,
				Due: f.clock.now().Add(30*time.Second + offset), Events: []string{captureEventKey(a)},
			}})
			pacing.publish()
			if captureTestPacing(t, f, a).Ledger.Step != 1 {
				t.Fatal("fixture failed to persist future state")
			}
			want = append(want, receiptAppendCall(1, receiptEventKeys(a)...))
			code, stderr = f.flush()
			f.assertOutcome(code, 0, stderr, "")
			assertCaptureAppendTrace(t, f, want...)
		}
	})
	t.Run("record_capacity_keeps_unrelated_success_durable", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		a, b := f.queue(1, "capacity-a"), f.queue(2, "capacity-b")
		pacing := loadCapturePacing(f.cfg.Runtime)
		for i := 0; i < maxCapturePacingKeys-1; i++ {
			pacing.Groups[capturePacingKey("park", strconv.Itoa(i))] = captureGroupPacing{Parked: true}
		}
		pacing.put(captureGroupKey(b.Event), captureGroupPacing{Ledger: captureBackoff{
			Operation: captureAppend, Step: 1, Failures: 1,
			Due: f.clock.now(), Events: []string{captureEventKey(b)},
		}})
		pacing.publish()
		if loaded := loadCapturePacing(f.cfg.Runtime); len(loaded.Groups) != maxCapturePacingKeys || loaded.problem != "" {
			t.Fatal("full fixture was not published")
		}
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "capture pacing: capacity reached", a)
		loaded := loadCapturePacing(f.cfg.Runtime)
		if len(loaded.Groups) != maxCapturePacingKeys-1 || loaded.problem != "" ||
			loaded.Groups[captureGroupKey(b.Event)].Ledger.Step != 0 {
			t.Fatal("an overflowing record prevented independent success from persisting")
		}
		assertCaptureAppendTrace(t, f, receiptAppendCall(1, receiptEventKeys(a)...), receiptAppendCall(2, receiptEventKeys(b)...))
	})
	t.Run("byte_capacity_can_publish_a_shrink", func(t *testing.T) {
		f := &captureReceiptFixture{}
		newCaptureReceiptFixture(t, f)
		f.queue(1, "byte-budget")
		pacing := loadCapturePacing(f.cfg.Runtime)
		keys := make([]string, maxCapturePacingKeys)
		for i := range keys {
			keys[i] = capturePacingKey("event", strconv.Itoa(i))
		}
		state := captureGroupPacing{Ledger: captureBackoff{
			Operation: captureAppend, Step: 1, Failures: 1, Due: f.clock.now(), Events: keys,
		}}
		first := capturePacingKey("bytes", "first")
		pacing.put(first, state)
		for i := 0; i < maxCapturePacingKeys && !pacing.overflow; i++ {
			pacing.put(capturePacingKey("bytes", strconv.Itoa(i)), state)
		}
		pacing.publish()
		before := loadCapturePacing(f.cfg.Runtime)
		if !pacing.overflow || before.problem != "" || len(before.Groups) < 2 || len(before.Groups) >= maxCapturePacingKeys {
			t.Fatal("fixture did not reach byte capacity with valid persisted records")
		}
		pacing.put(first, captureGroupPacing{})
		pacing.publish()
		if after := loadCapturePacing(f.cfg.Runtime); after.problem != "" ||
			len(after.Groups) != len(before.Groups)-1 || after.Groups[first].Ledger.Step != 0 {
			t.Fatal("byte overflow prevented a later shrink from persisting")
		}
	})

	t.Run("lost_reply_and_lost_park", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			switch attempt {
			case 1:
				_, _ = io.WriteString(w, "{")
			case 2, 3:
				w.WriteHeader(http.StatusConflict)
			default:
				writeCaptureReceiptRows(w, rows)
			}
		}}
		newCaptureReceiptFixture(t, f)
		a := f.queue(1, "A")
		code, stderr := f.flush()
		f.assertOutcome(code, 1, stderr, "decode response", a)
		if state := captureTestPacing(t, f, a); state.Parked || state.Ledger.Step != 0 {
			t.Fatal("a lost reply was counted as a confirmed result")
		}
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "ledger-conflict", a)
		if err := os.Remove(filepath.Join(filepath.Dir(a.Path), capturePacingFile)); err != nil {
			t.Fatal("could not remove the synthetic park record")
		}
		b := f.queue(2, "B")
		code, stderr = f.flush()
		f.assertOutcome(code, 1, stderr, "ledger-conflict", a)
		wantA := receiptAppendCall(1, receiptEventKeys(a)...)
		assertCaptureAppendTrace(t, f, wantA, wantA, wantA, receiptAppendCall(2, receiptEventKeys(b)...))
		if !captureTestPacing(t, f, a).Parked {
			t.Fatal("the next verified conflict did not re-derive the park")
		}
	})
}

func TestCaptureFlushPrivateGroupStatus(t *testing.T) {
	t.Run("finalization_block", func(t *testing.T) {
		const remoteDiagnostic = "finalization-block-remote-diagnostic"
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, _ []client.TranscriptEntry) {
			http.Error(w, remoteDiagnostic, http.StatusServiceUnavailable)
		}}
		newCaptureReceiptFixtureForRuntime(t, f, transcriptcapture.RuntimeGrokBuild)
		paced := f.queue(2, "finalization-block-independent")

		const sessionID = "finalization-block-session"
		const promptID = "finalization-block-prompt"
		grokHome := filepath.Join(f.home, "grok")
		t.Setenv("GROK_HOME", grokHome)
		stop := identityHeldFixture(f.cfg, "finalization-block-event", sessionID, "finalization-block-body")
		stop.OccurredAt = paced.Event.OccurredAt.Add(-time.Second)
		stop.TurnID = "finalization-block-turn"
		stop.HookEvent = "Stop"
		stop.NativeHookEvent = "Stop"
		stop.Kind = "turn.completed"
		stop.Data = json.RawMessage(`{"prompt_id":"` + promptID + `"}`)
		stop.SourceTranscriptPath = filepath.Join(grokHome, "sessions", sessionID, "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(stop.SourceTranscriptPath), 0o700); err != nil {
			t.Fatal("could not create private Grok sessions directory")
		}
		basename := fmt.Sprintf("%020d-%s.json", stop.OccurredAt.UnixNano(), stop.ID)
		path, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, basename, stop)
		if err != nil {
			t.Fatal("could not queue the private Grok stop")
		}
		blocked := transcriptcapture.PendingEvent{Path: path, Event: stop}
		pending, err := transcriptcapture.Pending(f.cfg.Runtime)
		if err != nil || len(pending) != 2 || pending[0].Path != blocked.Path || pending[1].Path != paced.Path {
			t.Fatal("expected the two independent pending events in order")
		}
		if captureEventBindingError(pending[0].Event, f.cfg) != nil || captureEventBindingError(pending[1].Event, f.cfg) != nil {
			t.Fatal("both pending events must match the installed binding")
		}
		index := transcriptcapture.NewReadinessIndex(pending)
		if !index.UploadReady(pending[0]) || !index.UploadReady(pending[1]) {
			t.Fatal("both pending events must be upload-ready before finalization")
		}
		_, ready, finalizationErr := transcriptcapture.FinalizePending(pending[0])
		var missing *os.PathError
		if ready || !errors.Is(finalizationErr, os.ErrNotExist) ||
			!errors.As(finalizationErr, &missing) || missing.Path != stop.SourceTranscriptPath {
			t.Fatal("the Grok stop must fail finalization on its absent source transcript")
		}

		code, stderr := f.flush()
		if code != 1 || !f.pendingMatches(blocked, paced) {
			t.Fatal("expected a failed flush retaining both pending events")
		}
		f.assertTrace(receiptActivityCallFor(paced), receiptCreateCall(paced), receiptAppendCall(1, receiptEventKeys(paced)...))
		if !strings.Contains(stderr, "flushed 0 "+f.cfg.Runtime+" transcript event(s); deferred 2 incomplete or mismatched event(s)") {
			t.Fatal("the flush summary must defer exactly two events")
		}
		state := captureTestPacing(t, f, paced)
		if state.Ledger.Failures != 1 || !state.Ledger.cooling(f.clock.now()) || state.Activity.Failures != 0 {
			t.Fatal("only the independent group's ledger request must be paced")
		}

		_, breakdown, found := strings.Cut(stderr, "\ncapture queue ready ")
		if !found {
			t.Fatal("missing automatic queue breakdown")
		}
		for _, value := range []string{stop.ID, stop.SessionID, stop.RunID, stop.TurnID, stop.TranscriptExternalID(),
			promptID, stop.Body, blocked.Path, stop.SourceTranscriptPath, finalizationErr.Error(), missing.Err.Error(), remoteDiagnostic} {
			if value != "" && strings.Contains(breakdown, value) {
				t.Fatal("automatic queue breakdown exposed private finalization or remote information")
			}
		}
		counts, detail, found := strings.Cut(breakdown, "\n")
		if !found || detail != "deferred group 1: cooling, events 1, ledger server failures 1, activity server failures 0\n" {
			t.Fatal("expected exactly one cooling group detail for the independent event")
		}
		if counts == "1, binding-held 0, local-held 0, parked 0, cooling 1, retry-due 0, unresolved 0, deferred groups 1" {
			t.Fatal("automatic status counted the finalization-blocked event ready (ready 1, local-held 0)")
		}
		if counts != "0, binding-held 0, local-held 1, parked 0, cooling 1, retry-due 0, unresolved 0, deferred groups 1" {
			t.Fatal("automatic status must count one local hold and one cooling event exactly once")
		}
	})
	t.Run("overlapping_holds_and_pacing", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
			switch rows[0].TranscriptID {
			case "receipt-transcript-1":
				http.Error(w, "private remote diagnostic", http.StatusConflict)
			case "receipt-transcript-2":
				http.Error(w, "private remote diagnostic", http.StatusServiceUnavailable)
			default:
				writeCaptureReceiptRows(w, rows)
			}
		}}
		newCaptureReceiptFixture(t, f)
		a, b, c := f.queue(1, "private-session-a"), f.queue(2, "private-session-b"), f.queue(3, "private-session-c")
		code, flushOutput := f.flush()
		f.assertOutcome(code, 1, flushOutput, "deferred groups 2", a, b)
		foreign := identityHeldForeign(a.Event)
		foreign.ID = "private-overlap-event"
		foreign.OccurredAt = foreign.OccurredAt.Add(4 * time.Second)
		writeIdentityHeldFixture(t, f.home, f.cfg.Runtime, "99999999999999999999-private-overlap-event.json", foreign)
		path := filepath.Join(filepath.Dir(a.Path), capturePacingFile)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("could not read private fixture metadata")
		}
		activity, creates, appends := f.counts()
		stdout, stderr, code := captureFactDeleteCLI(t, func() int {
			return transcriptStatusWithClock([]string{"--runtime", f.cfg.Runtime}, f.clock.now)
		})
		after, err := os.ReadFile(path)
		afterActivity, afterCreates, afterAppends := f.counts()
		if err != nil || !bytes.Equal(before, after) || code != 0 || stderr != "" ||
			activity != afterActivity || creates != afterCreates || appends != afterAppends {
			t.Fatal("status changed advisory data or sent work")
		}
		if !strings.Contains(stdout, "3 queued event(s)") ||
			!strings.Contains(stdout, "binding-held 1, local-held 0, parked 1") ||
			!strings.Contains(stdout, "deferred groups 2") ||
			!strings.Contains(stdout, "ledger server failures 1, activity server failures 0") ||
			strings.Count(stdout, "events 1, ledger server failures") != 2 {
			t.Error("status did not count the disjoint events and group failures")
		}
		for _, canary := range []string{a.Path, a.Event.ID, b.Event.ID, c.Event.ID, foreign.ID,
			a.Event.SessionID, b.Event.SessionID, a.Event.TranscriptExternalID(),
			"private remote diagnostic", "synthetic receipt control", "receipt-transcript-1"} {
			if strings.Contains(stdout+stderr+flushOutput, canary) || bytes.Contains(before, []byte(canary)) {
				t.Error("output or advisory metadata exposed a private fixture value")
			}
		}
	})
	t.Run("binding_only", func(t *testing.T) {
		f := &captureReceiptFixture{}
		newCaptureReceiptFixture(t, f)
		event := identityHeldForeign(identityHeldFixture(f.cfg, "fixture-held", "fixture", "synthetic held payload"))
		path, raw := writeIdentityHeldFixture(t, f.home, f.cfg.Runtime, "99999999999999999997-fixture-held.json", event)
		code, stderr := f.flush()
		if code != 0 || !strings.Contains(stderr, "identity-mismatch 1") {
			t.Fatal("binding-only hold changed exit semantics")
		}
		assertIdentityHeldBytes(t, path, raw)
		if activity, creates, appends := f.counts(); activity+creates+appends != 0 {
			t.Fatal("a binding hold authorized an outward request")
		}
	})
	t.Run("all_deferred_groups", func(t *testing.T) {
		const groupCount = 34
		const flushLimit = 32
		const runtime = transcriptcapture.RuntimeClaudeCode
		home := t.TempDir()
		t.Setenv("WITSELF_HOME", home)
		t.Setenv(captureDetachedFlushEnv, "")
		var requests atomic.Int64
		server := newCapturePacingLoopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		configureCaptureFlushTest(t, runtime, server.URL)
		cfg, err := transcriptcapture.LoadConfig(runtime)
		if err != nil {
			t.Fatal("could not load synthetic capture binding")
		}

		clock := newCaptureTestClock()
		pacing := loadCapturePacing(runtime)
		var fixture []transcriptcapture.PendingEvent
		var privateValues = []string{home, server.URL, pacing.path}
		var wantRows []string
		addEvent := func(event transcriptcapture.Event) transcriptcapture.PendingEvent {
			t.Helper()
			basename := fmt.Sprintf("%04d-%s.json", len(fixture)+1, event.ID)
			path, _, err := writeCapturePendingFixture(home, runtime, basename, event)
			if err != nil {
				t.Fatal("could not write synthetic queue file")
			}
			item := transcriptcapture.PendingEvent{Path: path, Event: event}
			fixture = append(fixture, item)
			privateValues = append(privateValues, path, basename, event.ID, event.Body,
				event.SessionID, event.RunID, event.TurnID, event.TranscriptExternalID(),
				event.Account, event.AccountID, event.Realm, event.RealmID, event.Agent,
				event.AgentID, event.AgentName, event.Location.ID, event.Location.Name,
				captureGroupKey(event), captureEventKey(item))
			return item
		}
		newEvent := func(group int) transcriptcapture.Event {
			return identityHeldFixture(cfg, fmt.Sprintf("evt_status_fixture_%02d", len(fixture)+1),
				fmt.Sprintf("status-fixture-session-%02d", group), "synthetic deferred status payload")
		}
		addPacing := func(group int, parked bool, items ...transcriptcapture.PendingEvent) {
			keys := make([]string, 0, len(items))
			for _, item := range items {
				keys = append(keys, captureEventKey(item))
			}
			due := clock.now().Add(30 * time.Second)
			pacing.put(captureGroupKey(items[0].Event), captureGroupPacing{
				Parked:   parked,
				Ledger:   captureBackoff{Operation: captureAppend, Step: 1, Failures: uint64(group), Due: due, Events: keys},
				Activity: captureBackoff{Operation: captureActivity, Step: 1, Failures: uint64(100 + group), Due: due, Events: keys[:1]},
			})
		}
		for group := 1; group <= groupCount; group++ {
			items := []transcriptcapture.PendingEvent{addEvent(newEvent(group))}
			reason := "cooling"
			if group == flushLimit {
				items = append(items, addEvent(newEvent(group)))
				reason = "ledger-conflict"
			}
			addPacing(group, group == flushLimit, items...)
			wantRows = append(wantRows, fmt.Sprintf("deferred group %d: %s, events %d, ledger server failures %d, activity server failures %d",
				group, reason, len(items), group, 100+group))
		}
		addPacing(groupCount+1, false, addEvent(identityHeldForeign(newEvent(groupCount+1))))
		localHeld := newEvent(groupCount + 2)
		localHeld.TurnID = "status-fixture-open-turn"
		addPacing(groupCount+2, false, addEvent(localHeld))
		pacing.publish()
		loaded := loadCapturePacing(runtime)
		info, err := os.Stat(pacing.path)
		if err != nil || !info.Mode().IsRegular() || !integrationFileModeMatches(info.Mode(), 0o600) ||
			pacing.hasProblems() || loaded.hasProblems() || !loaded.valid() ||
			len(loaded.Groups) != groupCount+2 {
			t.Fatal("synthetic advisory was invalid, exceeded its bound, or lacked private permissions")
		}

		pending, err := transcriptcapture.Pending(runtime)
		if err != nil || len(pending) != len(fixture) {
			t.Fatal("synthetic queue did not retain its expected size")
		}
		readiness := transcriptcapture.NewReadinessIndex(pending)
		for i, item := range pending {
			bindingErr := captureEventBindingError(item.Event, cfg)
			bindingHeld := i == len(pending)-2
			localHeld := i == len(pending)-1
			if item.Path != fixture[i].Path || item.Event.ID != fixture[i].Event.ID ||
				(bindingErr != nil) != bindingHeld || errors.Is(bindingErr, transcriptcapture.ErrIdentityMismatch) != bindingHeld ||
				readiness.UploadReady(item) == localHeld {
				t.Fatalf("synthetic queue order, binding, or readiness differed at ordinal %d", i+1)
			}
		}

		type fileSnapshot struct {
			path     string
			mode     os.FileMode
			modified time.Time
			content  string
		}
		snapshot := func() []fileSnapshot {
			t.Helper()
			var files []fileSnapshot
			err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				raw, err := os.ReadFile(path)
				if err == nil {
					files = append(files, fileSnapshot{path, info.Mode(), info.ModTime(), string(raw)})
				}
				return err
			})
			if err != nil {
				t.Fatal("could not snapshot synthetic files")
			}
			return files
		}
		readRows := func(output string) []string {
			t.Helper()
			const summary = "capture queue ready 0, binding-held 1, local-held 1, parked 2, cooling 33, retry-due 0, unresolved 0, deferred groups 34\n"
			before, after, found := strings.Cut(output, summary)
			if !found || (before != "" && !strings.HasSuffix(before, "\n")) {
				t.Fatal("disjoint queue totals differed")
			}
			return strings.Split(strings.TrimSuffix(after, "\n"), "\n")
		}
		before := snapshot()
		stdout, stderr, code := captureFactDeleteCLI(t, func() int {
			return transcriptStatusWithClock([]string{"--runtime", runtime}, clock.now)
		})
		if code != 0 || stderr != "" || requests.Load() != 0 || !slices.Equal(before, snapshot()) {
			t.Fatal("explicit status did not complete as a read-only, request-free operation")
		}
		_, flushOutput, flushCode := captureFactDeleteCLI(t, func() int {
			return transcriptFlushWithClock([]string{"--runtime", runtime}, clock.now, transcriptFlushContext)
		})
		if flushCode != 1 || requests.Load() != 0 {
			t.Fatal("automatic flush did not retain deferred work without requests")
		}
		for _, value := range privateValues {
			if value != "" && (strings.Contains(stdout, value) || strings.Contains(flushOutput, value)) {
				t.Fatal("a diagnostic exposed synthetic private data")
			}
		}
		wantFlush := append(slices.Clone(wantRows[:flushLimit]), "additional deferred groups 2")
		if !slices.Equal(readRows(flushOutput), wantFlush) {
			t.Fatal("automatic flush detail cap, counters, order, or omission count differed")
		}
		rows := readRows(stdout)
		if !slices.Equal(rows[:min(len(rows), flushLimit)], wantRows[:flushLimit]) {
			t.Fatal("explicit status counters or order differed through ordinal 32")
		}
		if len(rows) == flushLimit+1 && rows[flushLimit] == "additional deferred groups 2" {
			t.Fatal("explicit status missing group details beyond ordinal 32 with correct totals")
		}
		if !slices.Equal(rows, wantRows) {
			t.Fatal("explicit status detail count, order, or counters differed")
		}
	})
}

func newCapturePacingLoopbackServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("could not bind the synthetic IPv4 listener")
	}
	server := &httptest.Server{
		Listener: listener,
		Config:   &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second},
	}
	server.Start()
	return server
}
