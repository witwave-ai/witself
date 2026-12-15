package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

type captureReceiptCall struct {
	kind string
	id   string
	keys []string
}

type captureReceiptFixture struct {
	clock    *captureTestClock
	t        *testing.T
	home     string
	cfg      transcriptcapture.Config
	mu       sync.Mutex
	calls    []captureReceiptCall
	created  map[string]string
	create   func(http.ResponseWriter, client.Transcript)
	append   func(http.ResponseWriter, int, []client.TranscriptEntry)
	activity func(http.ResponseWriter, int)
}

func newCaptureReceiptFixture(t *testing.T, f *captureReceiptFixture) {
	t.Helper()
	newCaptureReceiptFixtureForRuntime(t, f, transcriptcapture.RuntimeClaudeCode)
}

func newCaptureReceiptFixtureForRuntime(t *testing.T, f *captureReceiptFixture, runtime string) {
	t.Helper()
	f.t = t
	f.clock = newCaptureTestClock()
	f.home = filepath.Join(t.TempDir(), ".witself")
	t.Setenv("WITSELF_HOME", f.home)
	t.Setenv(captureDetachedFlushEnv, "")
	f.created = make(map[string]string)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("could not open the synthetic receipt listener")
	}
	server := &http.Server{Handler: http.HandlerFunc(f.serveHTTP), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			t.Error("synthetic receipt listener stopped unexpectedly")
		}
	}()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error("could not close the synthetic receipt listener")
		}
		<-done
	})
	configureCaptureFlushTest(t, runtime, "http://"+listener.Addr().String())
	f.cfg, err = transcriptcapture.LoadConfig(runtime)
	if err != nil {
		t.Fatal("could not load the synthetic capture config")
	}
}

func (f *captureReceiptFixture) record(call captureReceiptCall) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	count := 0
	for _, prior := range f.calls {
		if prior.kind == call.kind {
			count++
		}
	}
	return count
}

func (f *captureReceiptFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		f.t.Error("unexpected capture receipt request method")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch {
	case r.URL.Path == "/v1/self/activity":
		var in client.AgentActivityInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error("could not decode synthetic activity request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		attempt := f.record(captureReceiptCall{kind: "activity", id: in.EventID})
		if f.activity != nil {
			f.activity(w, attempt)
			return
		}
		writeCaptureReceiptActivity(w)
	case r.URL.Path == "/v1/transcripts":
		var in client.CreateTranscriptInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error("could not decode the synthetic create request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.record(captureReceiptCall{kind: "create", id: in.ExternalID})
		f.mu.Lock()
		id := f.created[in.ExternalID]
		if id == "" {
			id = fmt.Sprintf("receipt-transcript-%d", len(f.created)+1)
			f.created[in.ExternalID] = id
		}
		f.mu.Unlock()
		out := client.Transcript{ID: id, ExternalID: strings.TrimSpace(in.ExternalID)}
		if f.create != nil {
			f.create(w, out)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"transcript": out})
	case strings.HasPrefix(r.URL.Path, "/v1/transcripts/") && strings.HasSuffix(r.URL.Path, "/entries:batch"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/transcripts/"), "/entries:batch")
		var in struct {
			Entries []client.AppendTranscriptEntryInput `json:"entries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error("could not decode the synthetic append request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		keys := make([]string, len(in.Entries))
		for i, entry := range in.Entries {
			keys[i] = entry.ExternalID
		}
		out := captureReceiptRows(id, keys)
		attempt := f.record(captureReceiptCall{kind: "append", id: id, keys: keys})
		if f.append != nil {
			f.append(w, attempt, out)
			return
		}
		writeCaptureReceiptRows(w, out)
	default:
		f.t.Error("unexpected capture receipt route")
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeCaptureReceiptRows(w http.ResponseWriter, rows []client.TranscriptEntry) {
	_ = json.NewEncoder(w).Encode(map[string]any{"entries": rows})
}

func writeCaptureReceiptActivity(w http.ResponseWriter) {
	_, _ = w.Write([]byte(`{"activity":{"last_activity_at":"2026-10-03T12:00:00Z"}}`))
}

func captureReceiptRows(id string, keys []string) []client.TranscriptEntry {
	rows := make([]client.TranscriptEntry, len(keys))
	for i, key := range keys {
		key = strings.TrimSpace(key)
		rows[i] = client.TranscriptEntry{ID: "receipt-row-" + key, TranscriptID: id, ExternalID: key}
	}
	return rows
}

func writeCaptureFixtureCreateReceipt(t *testing.T, w http.ResponseWriter, r *http.Request, id string) {
	t.Helper()
	var in client.CreateTranscriptInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		t.Error("could not decode the capture fixture create input")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out := client.Transcript{ID: id, ExternalID: strings.TrimSpace(in.ExternalID), Metadata: json.RawMessage(`{}`)}
	_ = json.NewEncoder(w).Encode(map[string]any{"transcript": out})
}

func writeCaptureFixtureAppendReceipt(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	var body struct {
		Entries []struct {
			ExternalID string `json:"external_id"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error("could not decode the capture fixture append input")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	keys := make([]string, len(body.Entries))
	for i, entry := range body.Entries {
		keys[i] = entry.ExternalID
	}
	writeCaptureFixtureAppendKeys(w, r, keys)
}

func writeCaptureFixtureAppendKeys(w http.ResponseWriter, r *http.Request, keys []string) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/transcripts/"), "/entries:batch")
	writeCaptureReceiptRows(w, captureReceiptRows(id, keys))
}

func (f *captureReceiptFixture) queue(index int, session string) transcriptcapture.PendingEvent {
	f.t.Helper()
	return f.queueEntries(index, session, 1)
}

func (f *captureReceiptFixture) queueEntries(index int, session string, entryCount int) transcriptcapture.PendingEvent {
	f.t.Helper()
	event, err := f.enqueueEntries(index, session, entryCount)
	if err != nil {
		f.t.Fatal("could not enqueue capture receipt fixture")
	}
	return event
}

func (f *captureReceiptFixture) enqueueEntries(index int, session string, entryCount int) (transcriptcapture.PendingEvent, error) {
	event := identityHeldFixture(f.cfg, fmt.Sprintf("evt_receipt_%02d", index), session, "synthetic receipt control")
	event.OccurredAt = event.OccurredAt.Add(time.Duration(index) * time.Second)
	for i := 1; i < entryCount; i++ {
		event.RecoveredMessages = append(event.RecoveredMessages, transcriptcapture.RecoveredMessage{
			ID: fmt.Sprintf("%s_child_%03d", event.ID, i), Kind: "message.assistant", Role: "assistant",
			Body: "synthetic recovered message",
		})
	}
	if len(event.Entries()) != entryCount {
		return transcriptcapture.PendingEvent{}, errors.New("synthetic event has an unexpected entry count")
	}
	basename := fmt.Sprintf("%020d-%s.json", event.OccurredAt.UnixNano(), event.ID)
	path, _, err := writeCapturePendingFixture(f.home, f.cfg.Runtime, basename, event)
	if err != nil {
		return transcriptcapture.PendingEvent{}, errors.New("could not write the synthetic pending event")
	}
	return transcriptcapture.PendingEvent{Path: path, Event: event}, nil
}

func (f *captureReceiptFixture) flush() (code int, stderr string) {
	f.t.Helper()
	return f.flushWithContext(transcriptFlushContext)
}

func (f *captureReceiptFixture) flushWithContext(newContext func(bool) (context.Context, context.CancelFunc)) (code int, stderr string) {
	f.t.Helper()
	stderr = captureExportStderr(f.t, func() {
		code = transcriptFlushWithClock([]string{"--runtime", f.cfg.Runtime}, f.clock.now, newContext)
	})
	return code, stderr
}

func (f *captureReceiptFixture) counts() (activity, create, appendCount int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		switch call.kind {
		case "activity":
			activity++
		case "create":
			create++
		case "append":
			appendCount++
		}
	}
	return activity, create, appendCount
}

func (f *captureReceiptFixture) pendingMatches(expected ...transcriptcapture.PendingEvent) bool {
	f.t.Helper()
	pending, err := transcriptcapture.Pending(f.cfg.Runtime)
	if err != nil || len(pending) != len(expected) {
		return false
	}
	for i, item := range pending {
		if item.Path != expected[i].Path || item.Event.ID != expected[i].Event.ID {
			return false
		}
	}
	return true
}

func (f *captureReceiptFixture) assertTrace(want ...captureReceiptCall) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != len(want) {
		f.t.Fatalf("logical capture requests = %d, want %d", len(f.calls), len(want))
	}
	for i, call := range f.calls {
		if want[i].kind == receiptActivityCall.kind && want[i].id == "" {
			call.id = ""
		}
		if !reflect.DeepEqual(call, want[i]) {
			f.t.Errorf("logical capture request %d has a different type or identity", i+1)
		}
	}
}

var receiptActivityCall = captureReceiptCall{kind: "activity"}

func receiptActivityCallFor(event transcriptcapture.PendingEvent) captureReceiptCall {
	call := receiptActivityCall
	call.id = event.Event.ID
	return call
}

func receiptCreateCall(event transcriptcapture.PendingEvent) captureReceiptCall {
	return captureReceiptCall{kind: "create", id: event.Event.TranscriptExternalID()}
}

func receiptAppendCall(group int, keys ...string) captureReceiptCall {
	return captureReceiptCall{kind: "append", id: fmt.Sprintf("receipt-transcript-%d", group), keys: keys}
}

func receiptEventKeys(events ...transcriptcapture.PendingEvent) []string {
	var keys []string
	for _, event := range events {
		for _, entry := range event.Event.Entries() {
			keys = append(keys, entry.ExternalID)
		}
	}
	return keys
}

func (f *captureReceiptFixture) assertOutcome(code, wantCode int, stderr, diagnostic string, pending ...transcriptcapture.PendingEvent) {
	f.t.Helper()
	if code != wantCode || !f.pendingMatches(pending...) {
		f.t.Errorf("flush returned %d, want %d, or retained a different set of paths", code, wantCode)
	}
	if diagnostic != "" && !strings.Contains(stderr, diagnostic) {
		f.t.Error("flush did not report the expected diagnostic")
	}
}

type captureReceiptBarrier struct {
	reached chan struct{}
	resume  chan struct{}
}

func newCaptureReceiptBarrier() captureReceiptBarrier {
	return captureReceiptBarrier{reached: make(chan struct{}), resume: make(chan struct{})}
}

func (b captureReceiptBarrier) hold() {
	close(b.reached)
	<-b.resume
}

func (f *captureReceiptFixture) flushAtBarrier(b captureReceiptBarrier, inspect func() error) (code int, stderr string) {
	f.t.Helper()
	var inspectErr error
	stderr = captureExportStderr(f.t, func() {
		done := make(chan int, 1)
		go func() {
			done <- transcriptFlushWithClock([]string{"--runtime", f.cfg.Runtime}, f.clock.now, transcriptFlushContext)
		}()
		select {
		case <-b.reached:
			func() {
				defer close(b.resume)
				inspectErr = inspect()
			}()
			code = <-done
		case code = <-done:
			close(b.resume)
			f.t.Error("flush returned before the expected synthetic request")
		case <-time.After(5 * time.Second):
			close(b.resume)
			f.t.Error("flush did not reach the synthetic request barrier")
			code = <-done
		}
	})
	if inspectErr != nil {
		f.t.Fatal(inspectErr)
	}
	return code, stderr
}

func TestCaptureFlushCorrelatesCreateReceipt(t *testing.T) {
	t.Run("wrong_external_identity", func(t *testing.T) {
		f := &captureReceiptFixture{create: func(w http.ResponseWriter, out client.Transcript) {
			out.ExternalID = "unrelated"
			_ = json.NewEncoder(w).Encode(map[string]any{"transcript": out})
		}}
		newCaptureReceiptFixture(t, f)
		event := f.queue(1, "same")
		code, _ := f.flush()
		activity, create, appended := f.counts()
		if code != 1 || activity != 1 || create != 1 || appended != 0 || !f.pendingMatches(event) {
			t.Fatalf("uncorrelated create was accepted: exit=%d activity=%d create=%d append=%d", code, activity, create, appended)
		}
	})
	for _, tc := range []struct {
		name string
		edit func(client.Transcript) any
	}{
		{"decoded_empty", func(client.Transcript) any { return map[string]any{} }},
		{"missing_internal_identity", func(out client.Transcript) any {
			return map[string]any{"transcript": map[string]string{"external_id": out.ExternalID}}
		}},
		{"missing_external_identity", func(out client.Transcript) any {
			return map[string]any{"transcript": map[string]string{"id": out.ID}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{create: func(w http.ResponseWriter, out client.Transcript) {
				_ = json.NewEncoder(w).Encode(tc.edit(out))
			}}
			newCaptureReceiptFixture(t, f)
			event := f.queue(1, "same")
			code, stderr := f.flush()
			f.assertTrace(receiptActivityCall, receiptCreateCall(event))
			f.assertOutcome(code, 1, stderr, "uncorrelated capture transcript receipt", event)
			if strings.Contains(stderr, "flushed 1") {
				t.Error("uncorrelated create contributed to the flushed count")
			}
		})
	}
	t.Run("normalized_identity", func(t *testing.T) {
		f := &captureReceiptFixture{}
		newCaptureReceiptFixture(t, f)
		event := f.queue(1, "same ")
		key := event.Event.TranscriptExternalID()
		if key == strings.TrimSpace(key) {
			t.Fatal("synthetic create key does not exercise normalization")
		}
		code, stderr := f.flush()
		f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, receiptEventKeys(event)...))
		f.assertOutcome(code, 0, stderr, "flushed 1 claude-code transcript event(s)")
	})
	t.Run("interleaved_bad_create", func(t *testing.T) {
		var firstCreate sync.Once
		f := captureReceiptFixture{create: func(w http.ResponseWriter, out client.Transcript) {
			firstCreate.Do(func() { out.ExternalID += "-mismatch" })
			_ = json.NewEncoder(w).Encode(map[string]any{"transcript": out})
		}}
		newCaptureReceiptFixture(t, &f)
		first := f.queue(1, "receipt-interleave-session-a")
		independent := f.queue(2, "receipt-interleave-session-b")
		last := f.queue(3, "receipt-interleave-session-a")

		code, stderr := f.flush()
		_, creates, appends := f.counts()
		if creates != 2 || appends != 1 {
			t.Fatalf("interleaved create mismatch allowed a retry or append (creates=%d, appends=%d)", creates, appends)
		}
		want := []captureReceiptCall{
			receiptActivityCallFor(last), receiptActivityCallFor(independent),
			receiptCreateCall(first), receiptCreateCall(independent),
			receiptAppendCall(2, receiptEventKeys(independent)...),
		}
		f.assertTrace(want...)
		f.assertOutcome(code, 1, stderr, "uncorrelated capture transcript receipt", first, last)
		f.assertOutcome(code, 1, stderr, "flushed 1 claude-code transcript event(s); deferred 2", first, last)

		f.clock.advance(30*time.Second - time.Nanosecond)
		code, stderr = f.flush()
		f.assertTrace(want...)
		f.assertOutcome(code, 1, stderr, "cooling", first, last)
		f.clock.advance(time.Nanosecond)
		code, stderr = f.flush()
		f.assertTrace(append(want, receiptActivityCallFor(last),
			receiptCreateCall(first), receiptAppendCall(1, receiptEventKeys(first, last)...))...)
		f.assertOutcome(code, 0, stderr, "flushed 2 claude-code transcript event(s)")
	})
}

func TestCaptureFlushCorrelatesBatchReceipts(t *testing.T) {
	t.Run("swapped_shared_receipt_isolates_both", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 1 && len(rows) == 2 {
				rows[0], rows[1] = rows[1], rows[0]
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		first := f.queue(1, "same")
		second := f.queue(2, "same")
		code, _ := f.flush()
		activity, create, appended := f.counts()
		if code != 0 || activity != 1 || create != 1 || appended != 3 || !f.pendingMatches() {
			t.Fatalf("uncorrelated shared reply was not isolated: exit=%d activity=%d create=%d append=%d", code, activity, create, appended)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		keys := []string{first.Event.Entries()[0].ExternalID, second.Event.Entries()[0].ExternalID}
		if !reflect.DeepEqual(f.calls[2].keys, keys) ||
			!reflect.DeepEqual(f.calls[3].keys, keys[:1]) || !reflect.DeepEqual(f.calls[4].keys, keys[1:]) {
			t.Error("shared and isolated requests did not carry the same keys in order")
		}
	})
	t.Run("matched_shared_receipt", func(t *testing.T) {
		f := &captureReceiptFixture{}
		newCaptureReceiptFixture(t, f)
		first, second := f.queue(1, "same"), f.queue(2, "same")
		code, stderr := f.flush()
		f.assertTrace(receiptActivityCall, receiptCreateCall(first), receiptAppendCall(1, receiptEventKeys(first, second)...))
		f.assertOutcome(code, 0, stderr, "flushed 2 claude-code transcript event(s)")
	})
	t.Run("unproved_last_isolated_receipt", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			switch attempt {
			case 1:
				rows = nil
			case 2:
				barrier.hold()
			case 3:
				rows[0].ID = ""
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		first, second := f.queue(1, "same"), f.queue(2, "same")
		code, stderr := f.flushAtBarrier(barrier, func() error {
			if !f.pendingMatches(first, second) {
				t.Error("shared reply acknowledged a pending file before isolation")
			}
			return nil
		})
		f.assertTrace(receiptActivityCall, receiptCreateCall(first),
			receiptAppendCall(1, receiptEventKeys(first, second)...),
			receiptAppendCall(1, receiptEventKeys(first)...), receiptAppendCall(1, receiptEventKeys(second)...))
		f.assertOutcome(code, 1, stderr, "flushed 1 claude-code transcript event(s); deferred 1", second)
		if !strings.Contains(stderr, "uncorrelated capture append receipt") {
			t.Error("unproved isolated receipt was not reported")
		}
	})
	t.Run("isolated_multi_entry_event", func(t *testing.T) {
		t.Run("matched", func(t *testing.T) {
			f := &captureReceiptFixture{}
			newCaptureReceiptFixture(t, f)
			event := f.queueEntries(1, "same", 2)
			code, stderr := f.flush()
			f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, receiptEventKeys(event)...))
			f.assertOutcome(code, 0, stderr, "flushed 1 claude-code transcript event(s)")
		})
		missingRowField := func(field string) func(http.ResponseWriter, []client.TranscriptEntry) {
			return func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				first := map[string]string{"id": rows[0].ID, "external_id": rows[0].ExternalID, "transcript_id": rows[0].TranscriptID}
				delete(first, field)
				_ = json.NewEncoder(w).Encode(map[string]any{"entries": []any{first, rows[1]}})
			}
		}
		for _, tc := range []struct {
			name  string
			write func(http.ResponseWriter, []client.TranscriptEntry)
		}{
			{"missing_entries", func(w http.ResponseWriter, _ []client.TranscriptEntry) { _, _ = w.Write([]byte(`{}`)) }},
			{"empty_entries", func(w http.ResponseWriter, rows []client.TranscriptEntry) { writeCaptureReceiptRows(w, rows[:0]) }},
			{"short", func(w http.ResponseWriter, rows []client.TranscriptEntry) { writeCaptureReceiptRows(w, rows[:1]) }},
			{"extra", func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				writeCaptureReceiptRows(w, append(rows, rows[0]))
			}},
			{"missing_transcript", missingRowField("transcript_id")},
			{"wrong_transcript", func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				rows[0].TranscriptID = "other"
				writeCaptureReceiptRows(w, rows)
			}},
			{"missing_external_key", missingRowField("external_id")},
			{"wrong_external_key", func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				rows[0].ExternalID = "other"
				writeCaptureReceiptRows(w, rows)
			}},
			{"empty_row_id", func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				rows[0].ID = ""
				writeCaptureReceiptRows(w, rows)
			}},
			{"wrong_order", func(w http.ResponseWriter, rows []client.TranscriptEntry) {
				rows[0], rows[1] = rows[1], rows[0]
				writeCaptureReceiptRows(w, rows)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
					if len(rows) != 2 {
						t.Error("isolated receipt control did not reach its two-entry request")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					tc.write(w, rows)
				}}
				newCaptureReceiptFixture(t, f)
				event := f.queueEntries(1, "same", 2)
				code, stderr := f.flush()
				f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, receiptEventKeys(event)...))
				f.assertOutcome(code, 1, stderr, "uncorrelated capture append receipt", event)
			})
		}
	})
}

func TestCaptureFlushCorrelatesRepeatedReceiptIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    []string
		rowIDs  []string
		matches bool
	}{
		{"same_key_same_row", []string{" key-a ", "key-a"}, []string{"row-a", "row-a"}, true},
		{"same_key_distinct_rows", []string{"key-a", "key-a"}, []string{"row-a", "row-b"}, false},
		{"distinct_keys_same_row", []string{"key-a", "key-b"}, []string{"row-a", "row-a"}, false},
		{"repeat_at_wrong_position", []string{"key-a", "key-b", "key-a"}, []string{"row-a", "row-a", "row-b"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := make([]client.AppendTranscriptEntryInput, len(tc.keys))
			for i, key := range tc.keys {
				inputs[i] = client.AppendTranscriptEntryInput{ExternalID: key}
			}
			rows := captureReceiptRows("transcript", tc.keys)
			for i := range rows {
				rows[i].ID = tc.rowIDs[i]
			}
			if tc.name == "repeat_at_wrong_position" {
				rows[1], rows[2] = rows[2], rows[1]
			}
			if captureAppendReceiptMatches("transcript", inputs, rows) != tc.matches {
				t.Error("receipt matcher did not preserve the expected per-position correspondence")
			}
		})
	}
	t.Run("older_redacted_replay", func(t *testing.T) {
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
			if len(rows) != 2 {
				t.Error("redacted replay control did not reach both rows")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rows[0].Sequence, rows[1].Sequence = 17, 4
			rows[0].Body = "older content"
			rows[1].Redaction = &client.TranscriptEntryRedaction{RedactedAt: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		first, second := f.queue(1, "same"), f.queue(2, "same")
		code, stderr := f.flush()
		f.assertTrace(receiptActivityCall, receiptCreateCall(first), receiptAppendCall(1, receiptEventKeys(first, second)...))
		f.assertOutcome(code, 0, stderr, "flushed 2 claude-code transcript event(s)")
	})
}

func TestCaptureFlushRejectsIncompleteSuccessInBadRequestFallback(t *testing.T) {
	f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
		switch attempt {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
		case 3:
			writeCaptureReceiptRows(w, rows[:0])
		default:
			writeCaptureReceiptRows(w, rows)
		}
	}}
	newCaptureReceiptFixture(t, f)
	first, second := f.queue(1, "same"), f.queue(2, "same")
	code, stderr := f.flush()
	f.assertTrace(receiptActivityCall, receiptCreateCall(first),
		receiptAppendCall(1, receiptEventKeys(first, second)...),
		receiptAppendCall(1, receiptEventKeys(first)...), receiptAppendCall(1, receiptEventKeys(second)...))
	f.assertOutcome(code, 1, stderr, "flushed 1 claude-code transcript event(s); deferred 1", second)
	if !strings.Contains(stderr, "append capture events rejected: bad request") ||
		!strings.Contains(stderr, "append capture event: uncorrelated capture append receipt") {
		t.Error("HTTP rejection and incomplete isolated success did not retain separate diagnostics")
	}
}

func TestCaptureFlushReceiptChunkBoundaries(t *testing.T) {
	const limit = maxCaptureAppendBatchEntries
	t.Run("second_chunk_uncorrelated", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 2 {
				barrier.hold()
				rows[0].ID = ""
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		event := f.queueEntries(1, "same", 2*limit+1)
		code, stderr := f.flushAtBarrier(barrier, func() error {
			if !f.pendingMatches(event) {
				t.Error("the first chunk acknowledged part of a pending event")
			}
			return nil
		})
		keys := receiptEventKeys(event)
		f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, keys[:limit]...),
			receiptAppendCall(1, keys[limit:2*limit]...))
		f.assertOutcome(code, 1, stderr, "uncorrelated capture append receipt", event)
	})
	t.Run("three_confirmed_chunks", func(t *testing.T) {
		f := &captureReceiptFixture{}
		newCaptureReceiptFixture(t, f)
		event := f.queueEntries(1, "same", 2*limit+1)
		keys := receiptEventKeys(event)
		code, stderr := f.flush()
		f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, keys[:limit]...),
			receiptAppendCall(1, keys[limit:2*limit]...), receiptAppendCall(1, keys[2*limit:]...))
		f.assertOutcome(code, 0, stderr, "flushed 1 claude-code transcript event(s)")
	})
	t.Run("arrival_during_last_chunk", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 3 {
				barrier.hold()
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		event := f.queueEntries(1, "same", 2*limit+1)
		var arrival transcriptcapture.PendingEvent
		code, stderr := f.flushAtBarrier(barrier, func() error {
			if !f.pendingMatches(event) {
				t.Error("event disappeared before the last chunk replied")
			}
			var err error
			arrival, err = f.enqueueEntries(2, "same", 1)
			return err
		})
		keys := receiptEventKeys(event)
		f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, keys[:limit]...),
			receiptAppendCall(1, keys[limit:2*limit]...), receiptAppendCall(1, keys[2*limit:]...),
			receiptActivityCall, receiptAppendCall(1, receiptEventKeys(arrival)...))
		f.assertOutcome(code, 0, stderr, "flushed 2 claude-code transcript event(s)")
	})
}

func TestCaptureFlushReceiptActivityAndRescan(t *testing.T) {
	const limit = maxCaptureAppendBatchEntries
	for _, scenario := range []string{"shared", "isolated_fallback", "three_chunks"} {
		t.Run(scenario+"_activity_failure", func(t *testing.T) {
			f := &captureReceiptFixture{
				activity: func(w http.ResponseWriter, attempt int) {
					if attempt == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					writeCaptureReceiptActivity(w)
				},
				append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
					if scenario == "isolated_fallback" && attempt == 1 {
						rows = nil
					}
					writeCaptureReceiptRows(w, rows)
				},
			}
			newCaptureReceiptFixture(t, f)
			var pending []transcriptcapture.PendingEvent
			var ledger, retry []captureReceiptCall
			if scenario == "three_chunks" {
				event := f.queueEntries(1, "same", 2*limit+1)
				pending = append(pending, event)
				keys := receiptEventKeys(event)
				ledger = []captureReceiptCall{receiptAppendCall(1, keys[:limit]...),
					receiptAppendCall(1, keys[limit:2*limit]...), receiptAppendCall(1, keys[2*limit:]...)}
				retry = ledger
			} else {
				first, second := f.queue(1, "same"), f.queue(2, "same")
				pending = append(pending, first, second)
				retry = []captureReceiptCall{receiptAppendCall(1, receiptEventKeys(first, second)...)}
				ledger = retry
				if scenario == "isolated_fallback" {
					ledger = append(ledger, receiptAppendCall(1, receiptEventKeys(first)...), receiptAppendCall(1, receiptEventKeys(second)...))
				}
			}
			header := []captureReceiptCall{receiptActivityCall, receiptCreateCall(pending[0])}
			want := append(header, ledger...)
			code, stderr := f.flush()
			f.assertTrace(want...)
			f.assertOutcome(code, 1, stderr, "record agent activity:", pending...)
			if strings.Contains(stderr, "flushed ") {
				t.Error("failed activity contributed to acknowledgement accounting")
			}
			f.clock.advance(30*time.Second - time.Nanosecond)
			code, stderr = f.flush()
			f.assertTrace(want...)
			f.assertOutcome(code, 1, stderr, "cooling", pending...)
			f.clock.advance(time.Nanosecond)
			code, stderr = f.flush()
			want = append(want, header...)
			f.assertTrace(append(want, retry...)...)
			f.assertOutcome(code, 0, stderr, fmt.Sprintf("flushed %d claude-code transcript event(s)", len(pending)))
		})
	}
	t.Run("arrivals_rescan_without_second_individual_attempt", func(t *testing.T) {
		barrier := newCaptureReceiptBarrier()
		f := &captureReceiptFixture{append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
			if attempt == 1 {
				barrier.hold()
				rows[0].ExternalID = ""
			}
			writeCaptureReceiptRows(w, rows)
		}}
		newCaptureReceiptFixture(t, f)
		first := f.queueEntries(1, "same", 2)
		var same, independent transcriptcapture.PendingEvent
		code, stderr := f.flushAtBarrier(barrier, func() error {
			if !f.pendingMatches(first) {
				t.Error("individual event changed while its request was outstanding")
			}
			var err error
			same, err = f.enqueueEntries(2, "same", 1)
			if err != nil {
				return err
			}
			independent, err = f.enqueueEntries(3, "other", 1)
			return err
		})
		want := []captureReceiptCall{receiptActivityCallFor(first), receiptCreateCall(first), receiptAppendCall(1, receiptEventKeys(first)...),
			receiptActivityCallFor(independent), receiptCreateCall(independent), receiptAppendCall(2, receiptEventKeys(independent)...)}
		f.assertTrace(want...)
		f.assertOutcome(code, 1, stderr, "flushed 1 claude-code transcript event(s); deferred 2", first, same)
		f.clock.advance(30 * time.Second)
		code, stderr = f.flush()
		f.assertTrace(append(want, receiptActivityCallFor(same), receiptCreateCall(first), receiptAppendCall(1, receiptEventKeys(first, same)...))...)
		f.assertOutcome(code, 0, stderr, "flushed 2 claude-code transcript event(s)")
	})
}

func TestCaptureFlushReceiptErrorsAndIsolation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		incomplete bool
		message    string
	}{
		{"interrupted_decoding", false, "witself: append capture events: decode response: unexpected EOF\n"},
		{"decoded_bad_success", true, "witself: append capture events: uncorrelated capture append receipt\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{append: func(w http.ResponseWriter, _ int, rows []client.TranscriptEntry) {
				if tc.incomplete {
					writeCaptureReceiptRows(w, rows[:0])
					return
				}
				_, _ = w.Write([]byte(`{`))
			}}
			newCaptureReceiptFixture(t, f)
			event := f.queue(1, "same")
			code, stderr := f.flush()
			f.assertTrace(receiptActivityCall, receiptCreateCall(event), receiptAppendCall(1, receiptEventKeys(event)...))
			f.assertOutcome(code, 1, stderr, tc.message, event)
			if !tc.incomplete && stderr != tc.message {
				t.Error("decoder failure diagnostic changed")
			}
		})
	}
	for _, tc := range []struct {
		name           string
		activityStatus int
		appendStatus   int
		message        string
	}{
		{"matched_groups", 0, 0, "flushed 2 claude-code transcript event(s)"},
		{"older_activity_route_404", http.StatusNotFound, 0, "flushed 2 claude-code transcript event(s)"},
		{"first_group_400", 0, http.StatusBadRequest, "witself: append capture events rejected: bad request\n"},
		{"first_group_409", 0, http.StatusConflict, "witself: append capture events: conflict\n"},
		{"first_group_500", 0, http.StatusInternalServerError, "witself: append capture events: server failure\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureReceiptFixture{
				activity: func(w http.ResponseWriter, _ int) {
					if tc.activityStatus != 0 {
						w.WriteHeader(tc.activityStatus)
						return
					}
					writeCaptureReceiptActivity(w)
				},
				append: func(w http.ResponseWriter, attempt int, rows []client.TranscriptEntry) {
					if attempt == 1 && tc.appendStatus != 0 {
						w.WriteHeader(tc.appendStatus)
						return
					}
					writeCaptureReceiptRows(w, rows)
				},
			}
			newCaptureReceiptFixture(t, f)
			first, second := f.queue(1, "first"), f.queue(2, "second")
			code, stderr := f.flush()
			want := []captureReceiptCall{receiptActivityCallFor(first), receiptActivityCallFor(second),
				receiptCreateCall(first), receiptCreateCall(second), receiptAppendCall(1, receiptEventKeys(first)...),
				receiptAppendCall(2, receiptEventKeys(second)...)}
			f.assertTrace(want...)
			if tc.appendStatus == http.StatusConflict || tc.appendStatus == http.StatusInternalServerError {
				f.assertOutcome(code, 1, stderr, tc.message, first)
				reason := "cooling"
				if tc.appendStatus == http.StatusConflict {
					reason = "ledger-conflict"
				}
				if !strings.Contains(stderr, reason) {
					t.Error("failed group did not report its pacing reason")
				}
				return
			}
			if tc.appendStatus == http.StatusBadRequest {
				f.assertOutcome(code, 1, stderr, tc.message, first)
				return
			}
			f.assertOutcome(code, 0, stderr, tc.message)
		})
	}
}
