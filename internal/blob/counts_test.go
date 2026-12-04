package blob_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/blob"
)

// The client's counts of its own decisions (ruling R2). Every test below
// reads them only after its calls have returned, so each count is exact.

func wantCounts(t *testing.T, c *blob.Client, want blob.Counts) {
	t.Helper()
	if got := c.Counts(); got != want {
		t.Errorf("counts = %+v,\n            want %+v", got, want)
	}
}

// scriptedAttempt is what a scriptedTransport does with one attempt: answer
// with status, or fail. A failing attempt reports what the standard transport
// would: no connection (GetConn only: not sent), a connection (GetConn then
// GotConn: may have been sent), or nothing at all (a transport that reports no
// connection evidence).
type scriptedAttempt int

const (
	answer     scriptedAttempt = iota // a response of the script's status
	failUnsent                        // GetConn, no GotConn, then an error
	failSent                          // GetConn and GotConn, then an error
	failSilent                        // no trace event, then an error
	endCaller                         // the caller's context ends during the attempt
)

// scriptedTransport plays, for each object key, its script one attempt at a
// time; the last entry repeats. It never touches the network.
type scriptedTransport struct {
	status  int
	scripts map[string][]scriptedAttempt
	cancel  context.CancelFunc // ends the caller's context for endCaller

	mu       sync.Mutex
	attempts map[string]int
}

var errScripted = errors.New("scripted attempt failed")

func (s *scriptedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	s.mu.Lock()
	if s.attempts == nil {
		s.attempts = map[string]int{}
	}
	n := s.attempts[key]
	s.attempts[key] = n + 1
	script := s.scripts[key]
	s.mu.Unlock()
	step := answer
	if len(script) > 0 {
		step = script[min(n, len(script)-1)]
	}
	trace := httptrace.ContextClientTrace(r.Context())
	switch step {
	case failUnsent:
		trace.GetConn(r.URL.Host)
		return nil, errScripted
	case failSent:
		trace.GetConn(r.URL.Host)
		trace.GotConn(httptrace.GotConnInfo{})
		return nil, errScripted
	case failSilent:
		return nil, errScripted
	case endCaller:
		trace.GetConn(r.URL.Host)
		trace.GotConn(httptrace.GotConnInfo{})
		s.cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Etag": {`"e1"`}},
		Body:       io.NopCloser(strings.NewReader("v1")),
		Request:    r,
	}, nil
}

func (s *scriptedTransport) attemptsOf(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts[key]
}

func newScriptedClient(t *testing.T, rt *scriptedTransport) *blob.Client {
	t.Helper()
	return newTestClient(t, "http://127.0.0.1:1", blob.Config{
		HTTPClient: &http.Client{Transport: rt}, RetryPause: shortPause,
	})
}

func getKey(key string) func(context.Context, *blob.Client) error {
	return func(ctx context.Context, c *blob.Client) error {
		_, _, err := c.Get(ctx, key)
		return err
	}
}

func putKey(key string) func(context.Context, *blob.Client) error {
	return func(ctx context.Context, c *blob.Client) error {
		_, err := c.Put(ctx, key, payload, blob.Cond{IfMatch: "e1"})
		return err
	}
}

// TestCountsVocabularyIsClosed pins the snapshot's fields: the counts R2
// names and nothing else, every one a plain count.
func TestCountsVocabularyIsClosed(t *testing.T) {
	t.Parallel()
	want := []string{
		"Requests",
		"RetriesNotSent", "RetriesNoResponse",
		"FailuresExhausted", "FailuresWriteUnknown", "FailuresCallerEnded", "FailuresOther",
	}
	typ := reflect.TypeFor[blob.Counts]()
	var got []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Type.Kind() != reflect.Uint64 {
			t.Errorf("field %s is a %s, want a uint64 count", f.Name, f.Type)
		}
		got = append(got, f.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Counts fields = %v, want %v", got, want)
	}
	c := newTestClient(t, "http://127.0.0.1:1", blob.Config{})
	wantCounts(t, c, blob.Counts{})
}

// TestCountsForEveryRowOfTheRetryTable gives, for every row of the retry
// table of CP-R2-RESILIENCE-1, the exact counts after the call. The servers
// and bounds are those of the tests that show the row's decision.
func TestCountsForEveryRowOfTheRetryTable(t *testing.T) {
	t.Parallel()

	t.Run("any method: a response of any status is counted only as started", func(t *testing.T) {
		t.Parallel()
		get := getKey("k")
		put := putKey("k")
		list := func(ctx context.Context, c *blob.Client) error { _, err := c.List(ctx, "p/"); return err }
		listComplete := func(ctx context.Context, c *blob.Client) error { _, err := c.ListComplete(ctx, "p/", 10); return err }
		bounded := func(ctx context.Context, c *blob.Client) error { _, _, err := c.GetBounded(ctx, "k", 1); return err }
		for _, tc := range []struct {
			name    string
			status  int
			call    func(context.Context, *blob.Client) error
			wantErr bool
		}{
			{"get 200", 200, get, false},
			{"get 500", 500, get, true},
			{"get 404", 404, get, true},
			{"get bounded over its limit", 200, bounded, true},
			{"put 200", 200, put, false},
			{"put 412", 412, put, true},
			{"put 429", 429, put, true},
			{"list 500", 500, list, true},
			{"list complete 429", 429, listComplete, true},
			{"list complete, a page it cannot prove", 200, listComplete, true},
			{"head 500", 500, statusCall(http.MethodHead, 500), false},
			{"delete 204", 204, statusCall(http.MethodDelete, 204), false},
			{"delete 429", 429, statusCall(http.MethodDelete, 429), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					w.Header().Set("ETag", `"e1"`)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, "v1")
				}))
				t.Cleanup(srv.Close)
				c := newTestClient(t, srv.URL, blob.Config{RetryPause: shortPause})
				if err := tc.call(context.Background(), c); (err != nil) != tc.wantErr {
					t.Fatalf("call = %v, want an error: %v", err, tc.wantErr)
				}
				if got := requests.Load(); got != 1 {
					t.Fatalf("the store saw %d requests, want 1", got)
				}
				wantCounts(t, c, blob.Counts{Requests: 1})
			})
		}
		t.Run("a listing of two pages is two requests", func(t *testing.T) {
			t.Parallel()
			c := newScriptedListClient(t, map[string]string{
				"":   listPageXML([]testListedObject{{key: "p/a", etag: "a", size: "1"}}, true, "t2"),
				"t2": listPageXML([]testListedObject{{key: "p/b", etag: "b", size: "1"}}, false, ""),
			})
			if keys, err := c.List(context.Background(), "p/"); err != nil || len(keys) != 2 {
				t.Fatalf("List = %v, %v", keys, err)
			}
			wantCounts(t, c, blob.Counts{Requests: 2})
		})
		t.Run("a call refused before any request is not counted", func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, "http://127.0.0.1:1", blob.Config{})
			if _, _, err := c.GetBounded(context.Background(), "k", -1); err == nil {
				t.Fatal("GetBounded(-1) succeeded")
			}
			if _, err := c.ListComplete(context.Background(), "p/", -1); err == nil {
				t.Fatal("ListComplete(-1) succeeded")
			}
			wantCounts(t, c, blob.Counts{})
		})
	})

	t.Run("any method: a response that came with an error is other", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Redirect(w, r, r.URL.Path, http.StatusFound)
		}))
		t.Cleanup(srv.Close)
		c := newTestClient(t, srv.URL, blob.Config{RetryPause: shortPause})
		_, _, err := c.Get(context.Background(), "k")
		if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
			t.Fatalf("Get = %v, want the redirect it could not follow", err)
		}
		if got := requests.Load(); got != 10 {
			t.Errorf("the store saw %d requests, want the 10 of one attempt", got)
		}
		wantCounts(t, c, blob.Counts{Requests: 1, FailuresOther: 1})
	})

	t.Run("any method: a request that cannot be built is other", func(t *testing.T) {
		t.Parallel()
		c := newTestClient(t, "http://127.0.0.1:1", blob.Config{})
		_, err := c.DoForTest(context.Background(), "NOT A METHOD", "k", nil)
		if err == nil || !strings.HasPrefix(err.Error(), "blob: build request: ") {
			t.Fatalf("DoForTest = %v, want the build error", err)
		}
		wantCounts(t, c, blob.Counts{Requests: 1, FailuresOther: 1})
	})

	t.Run("any method: no connection obtained is not_sent", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			call func(context.Context, *blob.Client) error
		}{
			{"get", getKey("k")},
			{"put", putKey("k")},
			{"delete", statusCall(http.MethodDelete, http.StatusNoContent)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := &fakeStore{}
				srv, _ := serve(t, store, holdFirst, true)
				c := newTestClient(t, srv.URL, blob.Config{TLSHandshakeTimeout: blackHoleWait, RetryPause: shortPause})
				trustServer(c, srv)
				var n traceCounts
				if err := tc.call(callerContext(t, &n), c); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				if got, conns := n.getConn.Load(), n.gotConn.Load(); got != 2 || conns != 1 {
					t.Fatalf("attempts %d, connections obtained %d; want 2 and 1", got, conns)
				}
				wantCounts(t, c, blob.Counts{Requests: 1, RetriesNotSent: 1})
			})
		}
	})

	t.Run("read: a connection and no response header is no_response", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			call func(context.Context, *blob.Client) error
		}{
			{"get", getKey("k")},
			{"head", statusCall(http.MethodHead, http.StatusOK)},
			{"list", func(ctx context.Context, c *blob.Client) error { _, err := c.List(ctx, "p/"); return err }},
			{"list complete", func(ctx context.Context, c *blob.Client) error { _, err := c.ListComplete(ctx, "p/", 10); return err }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := &fakeStore{}
				srv, _ := serve(t, store, holdFirst, false)
				c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})
				var n traceCounts
				if err := tc.call(callerContext(t, &n), c); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				if got, wrote := n.getConn.Load(), n.wrote.Load(); got != 2 || wrote != 2 {
					t.Fatalf("attempts %d, requests written %d; want 2 and 2", got, wrote)
				}
				wantCounts(t, c, blob.Counts{Requests: 1, RetriesNoResponse: 1})
			})
		}
	})

	t.Run("read: a transport that reports nothing is no_response", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedTransport{scripts: map[string][]scriptedAttempt{
			"once":   {failSilent, answer},
			"always": {failSilent},
		}}
		c := newScriptedClient(t, rt)
		if err := getKey("once")(context.Background(), c); err != nil {
			t.Fatalf("Get once: %v", err)
		}
		wantCounts(t, c, blob.Counts{Requests: 1, RetriesNoResponse: 1})
		if err := getKey("always")(context.Background(), c); !errors.Is(err, errScripted) {
			t.Fatalf("Get always = %v, want the transport's error", err)
		}
		if got := rt.attemptsOf("always"); got != blob.DefaultMaxAttempts {
			t.Fatalf("attempts = %d, want %d", got, blob.DefaultMaxAttempts)
		}
		wantCounts(t, c, blob.Counts{Requests: 2, RetriesNoResponse: 3, FailuresExhausted: 1})
	})

	t.Run("write: a connection and no response header is write_unknown", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			block bool
			hold  func(int) bool
			call  func(context.Context, *blob.Client) error
		}{
			{"put read whole and never answered", true, holdNone, putKey("k")},
			{"delete read whole and never answered", true, holdNone, statusCall(http.MethodDelete, http.StatusNoContent)},
			{"put written into a connection never read", false, holdAll, putKey("k")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := &fakeStore{block: tc.block}
				srv, _ := serve(t, store, tc.hold, false)
				c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})
				var n traceCounts
				if err := tc.call(callerContext(t, &n), c); err == nil || !isTimeout(err) {
					t.Fatalf("%s = %v, want the response-header timeout", tc.name, err)
				}
				if got := n.getConn.Load(); got != 1 {
					t.Fatalf("attempts = %d, want 1", got)
				}
				wantCounts(t, c, blob.Counts{Requests: 1, FailuresWriteUnknown: 1})
			})
		}
	})

	t.Run("write: a transport that reports nothing is write_unknown", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedTransport{scripts: map[string][]scriptedAttempt{"k": {failSilent}}}
		c := newScriptedClient(t, rt)
		if err := putKey("k")(context.Background(), c); !errors.Is(err, errScripted) {
			t.Fatalf("Put = %v, want the transport's error", err)
		}
		if got := rt.attemptsOf("k"); got != 1 {
			t.Fatalf("attempts = %d, want 1", got)
		}
		wantCounts(t, c, blob.Counts{Requests: 1, FailuresWriteUnknown: 1})
	})

	t.Run("any method: the caller's context ended is caller_ended", func(t *testing.T) {
		t.Parallel()
		const ownBound = 10 * time.Second
		for _, tc := range []struct {
			name string
			cfg  blob.Config
			end  func(context.Context) (context.Context, context.CancelFunc)
			want error
		}{
			{
				name: "deadline shorter than one attempt",
				cfg:  blob.Config{ResponseHeaderTimeout: ownBound, AttemptTimeout: ownBound, RetryPause: shortPause},
				end: func(ctx context.Context) (context.Context, context.CancelFunc) {
					return context.WithTimeout(ctx, 100*time.Millisecond)
				},
				want: context.DeadlineExceeded,
			},
			{
				name: "cancelled during an attempt",
				cfg:  blob.Config{ResponseHeaderTimeout: ownBound, AttemptTimeout: ownBound, RetryPause: shortPause},
				end: func(ctx context.Context) (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithCancel(ctx)
					time.AfterFunc(100*time.Millisecond, cancel)
					return ctx, cancel
				},
				want: context.Canceled,
			},
			{
				// The attempt that failed is not followed by another: the
				// pause ends first, so it is not counted as retried.
				name: "deadline during the pause",
				cfg:  blob.Config{ResponseHeaderTimeout: 200 * time.Millisecond, RetryPause: time.Minute},
				end: func(ctx context.Context) (context.Context, context.CancelFunc) {
					return context.WithTimeout(ctx, 2*time.Second)
				},
				want: context.DeadlineExceeded,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := &fakeStore{}
				srv, _ := serve(t, store, holdAll, false)
				c := newTestClient(t, srv.URL, tc.cfg)
				var n traceCounts
				ctx, cancel := tc.end(callerContext(t, &n))
				defer cancel()
				if _, _, err := c.Get(ctx, "k"); !errors.Is(err, tc.want) {
					t.Fatalf("Get = %v, want the caller's %v", err, tc.want)
				}
				if got := n.getConn.Load(); got != 1 {
					t.Fatalf("attempts = %d, want 1", got)
				}
				wantCounts(t, c, blob.Counts{Requests: 1, FailuresCallerEnded: 1})
			})
		}
		t.Run("ended during the attempt after a retry", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rt := &scriptedTransport{cancel: cancel, scripts: map[string][]scriptedAttempt{"k": {failUnsent, endCaller}}}
			c := newScriptedClient(t, rt)
			if err := putKey("k")(ctx, c); !errors.Is(err, context.Canceled) {
				t.Fatalf("Put = %v, want the caller's cancellation", err)
			}
			if got := rt.attemptsOf("k"); got != 2 {
				t.Fatalf("attempts = %d, want 2", got)
			}
			wantCounts(t, c, blob.Counts{Requests: 1, RetriesNotSent: 1, FailuresCallerEnded: 1})
		})
	})

	t.Run("any method: attempts used up is exhausted", func(t *testing.T) {
		t.Parallel()
		t.Run("get, every request taken and never answered", func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{block: true}
			srv, _ := serve(t, store, holdNone, false)
			c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})
			var n traceCounts
			if _, _, err := c.Get(callerContext(t, &n), "k"); err == nil || !isTimeout(err) {
				t.Fatalf("Get = %v, want the last attempt's response-header timeout", err)
			}
			if got := n.getConn.Load(); got != blob.DefaultMaxAttempts {
				t.Fatalf("attempts = %d, want %d", got, blob.DefaultMaxAttempts)
			}
			wantCounts(t, c, blob.Counts{Requests: 1, RetriesNoResponse: 2, FailuresExhausted: 1})
		})
		t.Run("put, no connection ever obtained", func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			srv, _ := serve(t, store, holdAll, true)
			c := newTestClient(t, srv.URL, blob.Config{TLSHandshakeTimeout: blackHoleWait, RetryPause: shortPause})
			trustServer(c, srv)
			var n traceCounts
			if _, err := c.Put(callerContext(t, &n), "k", payload, blob.Cond{}); err == nil || !isTimeout(err) {
				t.Fatalf("Put = %v, want the last attempt's TLS handshake timeout", err)
			}
			if got, conns := n.getConn.Load(), n.gotConn.Load(); got != blob.DefaultMaxAttempts || conns != 0 {
				t.Fatalf("attempts %d, connections obtained %d; want %d and 0", got, conns, blob.DefaultMaxAttempts)
			}
			wantCounts(t, c, blob.Counts{Requests: 1, RetriesNotSent: 2, FailuresExhausted: 1})
		})
		t.Run("get, not sent once, then no response twice", func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{block: true}
			srv, _ := serve(t, store, holdFirst, true)
			c := newTestClient(t, srv.URL, blob.Config{
				TLSHandshakeTimeout: blackHoleWait, ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause,
			})
			trustServer(c, srv)
			var n traceCounts
			if _, _, err := c.Get(callerContext(t, &n), "k"); err == nil || !isTimeout(err) {
				t.Fatalf("Get = %v, want the last attempt's response-header timeout", err)
			}
			if got, conns := n.getConn.Load(), n.gotConn.Load(); got != 3 || conns != 2 {
				t.Fatalf("attempts %d, connections obtained %d; want 3 and 2", got, conns)
			}
			wantCounts(t, c, blob.Counts{Requests: 1, RetriesNotSent: 1, RetriesNoResponse: 1, FailuresExhausted: 1})
		})
		t.Run("put, not sent twice, then a last attempt that may have been sent", func(t *testing.T) {
			// Its outcome is unknown, so it is write_unknown, not exhausted.
			t.Parallel()
			store := &fakeStore{block: true}
			srv, _ := serve(t, store, func(n int) bool { return n <= 2 }, true)
			c := newTestClient(t, srv.URL, blob.Config{
				TLSHandshakeTimeout: blackHoleWait, ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause,
			})
			trustServer(c, srv)
			var n traceCounts
			if _, err := c.Put(callerContext(t, &n), "k", payload, blob.Cond{}); err == nil || !isTimeout(err) {
				t.Fatalf("Put = %v, want the last attempt's response-header timeout", err)
			}
			if got, conns, wrote := n.getConn.Load(), n.gotConn.Load(), n.wrote.Load(); got != 3 || conns != 1 || wrote != 1 {
				t.Fatalf("attempts %d, connections %d, written %d; want 3, 1, 1", got, conns, wrote)
			}
			wantCounts(t, c, blob.Counts{Requests: 1, RetriesNotSent: 2, FailuresWriteUnknown: 1})
		})
		t.Run("scripted: one attempt of each kind", func(t *testing.T) {
			t.Parallel()
			rt := &scriptedTransport{scripts: map[string][]scriptedAttempt{
				"read":  {failUnsent, failSent, failSilent},
				"write": {failUnsent, failUnsent, failUnsent},
			}}
			c := newScriptedClient(t, rt)
			if err := getKey("read")(context.Background(), c); !errors.Is(err, errScripted) {
				t.Fatalf("Get = %v", err)
			}
			if err := putKey("write")(context.Background(), c); !errors.Is(err, errScripted) {
				t.Fatalf("Put = %v", err)
			}
			wantCounts(t, c, blob.Counts{Requests: 2, RetriesNotSent: 3, RetriesNoResponse: 1, FailuresExhausted: 2})
		})
	})
}

// TestCountsWithACallersHTTPClientAreTheSame: a caller's own client (here a
// standard transport with the same bounds, so the connection evidence is the
// same) gives the same counts as the client's own transport.
func TestCountsWithACallersHTTPClientAreTheSame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tls   bool
		block bool
		hold  func(int) bool
		call  func(context.Context, *blob.Client) error
		want  blob.Counts
	}{
		{"get, answered", false, false, holdNone, getKey("k"), blob.Counts{Requests: 1}},
		{"put, not sent then answered", true, false, holdFirst, putKey("k"), blob.Counts{Requests: 1, RetriesNotSent: 1}},
		{"get, no response then answered", false, false, holdFirst, getKey("k"), blob.Counts{Requests: 1, RetriesNoResponse: 1}},
		{"put, may have been sent", false, true, holdNone, putKey("k"), blob.Counts{Requests: 1, FailuresWriteUnknown: 1}},
		{"get, no response three times", false, true, holdNone, getKey("k"), blob.Counts{Requests: 1, RetriesNoResponse: 2, FailuresExhausted: 1}},
		{"put, never a connection", true, false, holdAll, putKey("k"), blob.Counts{Requests: 1, RetriesNotSent: 2, FailuresExhausted: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got [2]blob.Counts
			for i, own := range []bool{true, false} {
				store := &fakeStore{block: tc.block}
				srv, _ := serve(t, store, tc.hold, tc.tls)
				cfg := blob.Config{
					TLSHandshakeTimeout: blackHoleWait, ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause,
				}
				if !own {
					inner := srv.Client().Transport.(*http.Transport).Clone()
					inner.TLSHandshakeTimeout, inner.ResponseHeaderTimeout = blackHoleWait, blackHoleWait
					t.Cleanup(inner.CloseIdleConnections)
					cfg.HTTPClient = &http.Client{Transport: inner}
				}
				c := newTestClient(t, srv.URL, cfg)
				if own && tc.tls {
					trustServer(c, srv)
				}
				var n traceCounts
				_ = tc.call(callerContext(t, &n), c)
				got[i] = c.Counts()
			}
			if got[0] != tc.want || got[1] != tc.want {
				t.Errorf("counts with the client's own transport %+v,\n          with the caller's client %+v,\n                      want %+v", got[0], got[1], tc.want)
			}
		})
	}
}

// TestCountsLoadsRequestsLast pins, from the source of Counts and so without
// depending on the scheduler, the order its doc comment promises. It admits
// one shape of body and nothing else:
//
//	s := Counts{Field: c.counts.counter.Load(), ...}
//	s.Field = c.counts.counter.Load() // any number of these
//	return s
//
// Every counter is loaded exactly once, every load goes straight into a field
// of the snapshot that is set once, every field is set from its own counter
// (the table below says which), and the last load is the one of requests,
// into Requests. Such a body holds no other call, name, operator, block or
// branch, so its loads run in the order they are written and nothing reads a
// counter out of this test's sight. A Counts written another way, however
// correct, fails here: change this test with it and say why the order still
// holds. Together with TestARequestIsCountedBeforeItsFirstAttempt this is why
// no snapshot shows more failed requests than started ones.
//
// The table is needed for that last sentence. The order alone does not give
// it: a body of this shape that hands the count of retries to a failure field
// still loads requests last, and one request with two retries then shows two
// failures.
func TestCountsLoadsRequestsLast(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "blob.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse blob.go: %v", err)
	}
	var counters, snapshotFields []string
	var receiver string
	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || (ts.Name.Name != "counters" && ts.Name.Name != "Counts") {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					t.Fatalf("%s: %s is not a struct", fset.Position(ts.Pos()), ts.Name.Name)
				}
				for _, field := range st.Fields.List {
					if len(field.Names) == 0 {
						t.Fatalf("%s: %s has an embedded field; this test reads named fields only", fset.Position(field.Pos()), ts.Name.Name)
					}
					for _, name := range field.Names {
						if ts.Name.Name == "counters" {
							counters = append(counters, name.Name)
						} else {
							snapshotFields = append(snapshotFields, name.Name)
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Name.Name != "Counts" || d.Recv == nil || len(d.Recv.List) != 1 || len(d.Recv.List[0].Names) != 1 {
				continue
			}
			if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok && id.Name == "Client" {
					receiver, body = d.Recv.List[0].Names[0].Name, d.Body
				}
			}
		}
	}
	if body == nil || len(counters) < 2 || !slices.Contains(counters, "requests") {
		t.Fatalf("blob.go: the counters are %v and the body of (*Client).Counts was found: %t; this test reads both", counters, body != nil)
	}
	// belongs says which counter each field of a snapshot is read from.
	belongs := map[string]string{
		"Requests":             "requests",
		"RetriesNotSent":       "retryNotSent",
		"RetriesNoResponse":    "retryNoResponse",
		"FailuresExhausted":    "failExhausted",
		"FailuresWriteUnknown": "failWriteUnknown",
		"FailuresCallerEnded":  "failCallerEnded",
		"FailuresOther":        "failOther",
	}
	if rows := slices.Sorted(maps.Keys(belongs)); !slices.Equal(rows, slices.Sorted(slices.Values(snapshotFields))) {
		t.Fatalf("blob.go: the fields of Counts are %v and this test's table has rows for %v: every field of a snapshot has one row that names its counter", snapshotFields, rows)
	}
	if rows := slices.Sorted(maps.Values(belongs)); !slices.Equal(rows, slices.Sorted(slices.Values(counters))) {
		t.Fatalf("blob.go: the counters are %v and this test's table names %v: every counter is the counter of one field of a snapshot", counters, rows)
	}

	const shape = "the body of Counts must be: s := Counts{Field: c.counts.counter.Load(), ...}; any number of s.Field = c.counts.counter.Load(); return s"
	refuse := func(n ast.Node, what string) {
		t.Helper()
		t.Fatalf("%s: %s; %s", fset.Position(n.Pos()), what, shape)
	}
	// load returns the counter of the expression <receiver>.counts.<counter>.Load().
	load := func(e ast.Expr) string {
		t.Helper()
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			refuse(e, "a snapshot field is set from something other than a counter's Load()")
		}
		fn, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || fn.Sel.Name != "Load" {
			refuse(e, "a snapshot field is set from something other than a counter's Load()")
		}
		counter, ok := fn.X.(*ast.SelectorExpr)
		if !ok {
			refuse(e, "a load does not name its counter as <receiver>.counts.<counter>")
		}
		holder, ok := counter.X.(*ast.SelectorExpr)
		if !ok || holder.Sel.Name != "counts" {
			refuse(e, "a load does not name its counter as <receiver>.counts.<counter>")
		}
		if id, ok := holder.X.(*ast.Ident); !ok || id.Name != receiver {
			refuse(e, "a load does not name its counter as <receiver>.counts.<counter>")
		}
		return counter.Sel.Name
	}
	type set struct {
		field, counter string
		at             token.Pos
	}
	var sets []set
	stmts := body.List
	if len(stmts) < 2 {
		refuse(body, "Counts has fewer than two statements")
	}
	first, ok := stmts[0].(*ast.AssignStmt)
	if !ok || first.Tok != token.DEFINE || len(first.Lhs) != 1 || len(first.Rhs) != 1 {
		refuse(stmts[0], "the first statement does not declare the snapshot")
	}
	snapshot, ok := first.Lhs[0].(*ast.Ident)
	if !ok || snapshot.Name == "_" || snapshot.Name == receiver {
		refuse(stmts[0], "the first statement does not declare the snapshot")
	}
	lit, ok := first.Rhs[0].(*ast.CompositeLit)
	if !ok {
		refuse(first.Rhs[0], "the snapshot is not declared as a Counts literal")
	}
	if typ, ok := lit.Type.(*ast.Ident); !ok || typ.Name != "Counts" {
		refuse(lit, "the snapshot is not declared as a Counts literal")
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			refuse(elt, "the Counts literal has an element without a field name")
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			refuse(kv, "the Counts literal has an element without a field name")
		}
		sets = append(sets, set{key.Name, load(kv.Value), kv.Pos()})
	}
	for _, stmt := range stmts[1 : len(stmts)-1] {
		as, ok := stmt.(*ast.AssignStmt)
		if !ok || as.Tok != token.ASSIGN || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			refuse(stmt, "a statement between the literal and the return is not one assignment to one snapshot field")
		}
		sel, ok := as.Lhs[0].(*ast.SelectorExpr)
		if !ok {
			refuse(stmt, "a statement between the literal and the return is not one assignment to one snapshot field")
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != snapshot.Name {
			refuse(stmt, "a statement between the literal and the return is not one assignment to one snapshot field")
		}
		sets = append(sets, set{sel.Sel.Name, load(as.Rhs[0]), as.Pos()})
	}
	ret, ok := stmts[len(stmts)-1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		refuse(stmts[len(stmts)-1], "the last statement does not return the snapshot")
	}
	if id, ok := ret.Results[0].(*ast.Ident); !ok || id.Name != snapshot.Name {
		refuse(ret, "the last statement does not return the snapshot")
	}

	var fields, loaded []string
	for _, s := range sets {
		fields, loaded = append(fields, s.field), append(loaded, s.counter)
	}
	if !slices.Equal(slices.Sorted(slices.Values(loaded)), slices.Sorted(slices.Values(counters))) {
		t.Fatalf("Counts loads %v; the counters are %v: every counter is loaded exactly once", loaded, counters)
	}
	if distinct := slices.Compact(slices.Sorted(slices.Values(fields))); len(distinct) != len(fields) {
		t.Fatalf("Counts sets the snapshot fields %v: every field is set exactly once", fields)
	}
	for _, s := range sets {
		if counter, ok := belongs[s.field]; !ok || counter != s.counter {
			t.Fatalf("%s: Counts sets %s from the counter %s; its counter is %q: a field set from another field's counter makes a snapshot count one thing as another", fset.Position(s.at), s.field, s.counter, counter)
		}
	}
	if last := sets[len(sets)-1]; last.counter != "requests" || last.field != "Requests" {
		t.Fatalf("Counts loads %q into %s last (its loads in order: %v): the last load must be the one of requests into Requests, so no snapshot shows more failed requests than started ones", last.counter, last.field, loaded)
	}
}

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestARequestIsCountedBeforeItsFirstAttempt: a request is counted as started
// before its first attempt reaches the transport, so a failure, which is
// counted only where a request ends, is never counted before its own request.
// The transport reads the count during every attempt of one read and of one
// write.
func TestARequestIsCountedBeforeItsFirstAttempt(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(context.Context, *blob.Client) error
	}{
		{"read", getKey("k")},
		{"write", putKey("k")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				c    *blob.Client
				mu   sync.Mutex
				seen []uint64
			)
			c = newTestClient(t, "http://127.0.0.1:1", blob.Config{
				RetryPause: shortPause,
				HTTPClient: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					if r.Body != nil {
						_, _ = io.Copy(io.Discard, r.Body)
						_ = r.Body.Close()
					}
					mu.Lock()
					seen = append(seen, c.Counts().Requests)
					mu.Unlock()
					return nil, errScripted
				})},
			})
			if err := tc.call(t.Context(), c); err == nil {
				t.Fatal("the request succeeded through a transport that fails every attempt")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) == 0 {
				t.Fatal("the transport saw no attempt")
			}
			for i, n := range seen {
				if n != 1 {
					t.Fatalf("attempt %d of the client's first request saw %d requests counted as started, want 1: a request is counted before its first attempt", i+1, n)
				}
			}
		})
	}
}

// TestCountSnapshotsReadFailuresBeforeRequests is the behavioural witness of
// the same rule: while requests that all fail before they reach the transport
// run on several goroutines, no snapshot shows more failed requests than
// started ones. It cannot fail on correct code, and it can miss a wrong read
// order (on one processor it mostly does): the order itself is pinned by
// TestCountsLoadsRequestsLast.
func TestCountSnapshotsReadFailuresBeforeRequests(t *testing.T) {
	c := newScriptedClient(t, &scriptedTransport{})
	ctx := t.Context()
	const writers = 8
	started := make(chan struct{}, writers)
	stop := make(chan struct{})
	var workers sync.WaitGroup
	defer func() {
		close(stop)
		workers.Wait()
	}()
	for range writers {
		workers.Go(func() {
			_, _ = c.DoForTest(ctx, "NOT A METHOD", "k", nil)
			started <- struct{}{}
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = c.DoForTest(ctx, "NOT A METHOD", "k", nil)
				}
			}
		})
	}
	for range writers {
		<-started
	}

	window := time.NewTimer(400 * time.Millisecond)
	defer window.Stop()
	for {
		s := c.Counts()
		failed := s.FailuresExhausted + s.FailuresWriteUnknown + s.FailuresCallerEnded + s.FailuresOther
		if failed > s.Requests {
			t.Fatalf("a snapshot of failing requests only shows %d failed of %d started: Counts must read the failures before Requests", failed, s.Requests)
		}
		select {
		case <-window.C:
			return
		default:
		}
	}
}

// TestCountsAreExactUnderConcurrency: many requests of every outcome at once
// through one client, with snapshots read meanwhile; the final counts are the
// exact sums. Run it with the race detector.
func TestCountsAreExactUnderConcurrency(t *testing.T) {
	t.Parallel()
	const each = 24
	kinds := []struct {
		key    string
		write  bool
		script []scriptedAttempt
		want   blob.Counts // for one request
	}{
		{"answered", false, nil, blob.Counts{Requests: 1}},
		{"not-sent-then-answered", true, []scriptedAttempt{failUnsent, answer}, blob.Counts{Requests: 1, RetriesNotSent: 1}},
		{"no-response-then-answered", false, []scriptedAttempt{failSent, answer}, blob.Counts{Requests: 1, RetriesNoResponse: 1}},
		{"silent-then-answered", false, []scriptedAttempt{failSilent, failSilent, answer}, blob.Counts{Requests: 1, RetriesNoResponse: 2}},
		{"exhausted", false, []scriptedAttempt{failUnsent, failSent}, blob.Counts{Requests: 1, RetriesNotSent: 1, RetriesNoResponse: 1, FailuresExhausted: 1}},
		{"write-unknown", true, []scriptedAttempt{failUnsent, failSent}, blob.Counts{Requests: 1, RetriesNotSent: 1, FailuresWriteUnknown: 1}},
		{"write-exhausted", true, []scriptedAttempt{failUnsent}, blob.Counts{Requests: 1, RetriesNotSent: 2, FailuresExhausted: 1}},
	}
	scripts := map[string][]scriptedAttempt{}
	var want blob.Counts
	for _, kind := range kinds {
		for i := range each {
			scripts[kind.key+"/"+string(rune('a'+i))] = kind.script
			want.Requests += kind.want.Requests
			want.RetriesNotSent += kind.want.RetriesNotSent
			want.RetriesNoResponse += kind.want.RetriesNoResponse
			want.FailuresExhausted += kind.want.FailuresExhausted
			want.FailuresWriteUnknown += kind.want.FailuresWriteUnknown
			want.FailuresCallerEnded += kind.want.FailuresCallerEnded
			want.FailuresOther += kind.want.FailuresOther
		}
	}
	c := newScriptedClient(t, &scriptedTransport{scripts: scripts})

	stop := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Go(func() {
		var last blob.Counts
		for {
			s := c.Counts()
			failed := s.FailuresExhausted + s.FailuresWriteUnknown + s.FailuresCallerEnded + s.FailuresOther
			if failed > s.Requests {
				t.Errorf("a snapshot shows %d failed requests of %d started", failed, s.Requests)
			}
			if s.Requests < last.Requests || s.RetriesNotSent < last.RetriesNotSent ||
				s.RetriesNoResponse < last.RetriesNoResponse || s.FailuresExhausted < last.FailuresExhausted ||
				s.FailuresWriteUnknown < last.FailuresWriteUnknown {
				t.Errorf("a count went down: %+v after %+v", s, last)
			}
			last = s
			select {
			case <-stop:
				return
			default:
			}
		}
	})
	var wg sync.WaitGroup
	for key := range scripts {
		write := false
		for _, kind := range kinds {
			if strings.HasPrefix(key, kind.key+"/") {
				write = kind.write
			}
		}
		wg.Go(func() {
			if write {
				_ = putKey(key)(context.Background(), c)
			} else {
				_ = getKey(key)(context.Background(), c)
			}
		})
	}
	wg.Wait()
	close(stop)
	watcher.Wait()
	wantCounts(t, c, want)

	// A snapshot is a value: later requests do not change one taken before.
	before := c.Counts()
	if err := getKey("answered/a")(context.Background(), c); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if c.Counts().Requests != before.Requests+1 || before != want {
		t.Errorf("snapshot %+v changed or the next request was not counted", before)
	}
}
