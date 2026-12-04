package blob_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/blob"
)

// The times of the tests below. A connection that carries nothing is detected
// by a bound of blackHoleWait, while every request that is answered is
// answered over loopback in milliseconds, so the bound leaves a loaded machine
// a wide margin. No assertion measures how long a call took except against a
// bound many times longer than the call itself.
const (
	blackHoleWait  = 2 * time.Second
	shortPause     = 10 * time.Millisecond
	callerDeadline = 30 * time.Second
	arrivalWait    = 30 * time.Second
)

// shortestCaller is the shortest deadline a caller of the control plane gives
// a batch of storage requests: planLifecycleBillingMutationTimeout in
// internal/cpserver/plan_lifecycle.go.
const shortestCaller = 90 * time.Second

func newTestClient(t *testing.T, endpoint string, cfg blob.Config) *blob.Client {
	t.Helper()
	cfg.Endpoint, cfg.Bucket = endpoint, "b"
	cfg.AccessKey, cfg.SecretKey = "test-ak", "test-sk"
	c, err := blob.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(blob.ConfigForTest(c).HTTPClient.CloseIdleConnections)
	return c
}

func trustServer(c *blob.Client, srv *httptest.Server) {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	blob.TrustForTest(c, pool)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// traceCounts counts what the transport reports for one call, through hooks
// of the caller's own that the client composes with its own.
type traceCounts struct {
	getConn atomic.Int32 // attempts: the transport went to get a connection
	gotConn atomic.Int32 // connections obtained
	reused  atomic.Int32 // connections obtained from the idle pool
	wrote   atomic.Int32 // requests written
}

func (n *traceCounts) context(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { n.getConn.Add(1) },
		GotConn: func(info httptrace.GotConnInfo) {
			n.gotConn.Add(1)
			if info.Reused {
				n.reused.Add(1)
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { n.wrote.Add(1) },
	})
}

// callerContext is a caller's context with a deadline far beyond every bound
// a test sets, carrying n's hooks.
func callerContext(t *testing.T, n *traceCounts) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), callerDeadline)
	t.Cleanup(cancel)
	return n.context(ctx)
}

// holdingListener passes its server every connection it accepts except those
// hold selects (n counts accepted connections from 1). It keeps a held
// connection open and never reads or writes it, so whatever a client sends on
// one goes no further than the socket. Under a TLS server the held connection
// sits beneath the TLS layer: its handshake never completes, so no byte of an
// HTTP request can be written on it.
type holdingListener struct {
	net.Listener
	hold func(n int) bool

	mu       sync.Mutex
	accepted int
	held     []net.Conn
}

func holdFirst(n int) bool { return n == 1 }
func holdNone(int) bool    { return false }
func holdAll(int) bool     { return true }

func (l *holdingListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		l.accepted++
		hold := l.hold(l.accepted)
		if hold {
			l.held = append(l.held, conn)
		}
		l.mu.Unlock()
		if !hold {
			return conn, nil
		}
	}
}

func (l *holdingListener) Close() error {
	err := l.Listener.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, conn := range l.held {
		_ = conn.Close()
	}
	l.held = nil
	return err
}

func (l *holdingListener) counts() (accepted, held int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accepted, len(l.held)
}

// seenRequest is what the fake store recorded of one request. The signing
// headers are kept for comparison only and never printed.
type seenRequest struct {
	method string
	date   string
	auth   string
	body   []byte
}

// fakeStore answers like the store for the object "k" and the listing of
// "p/", and records every request it sees. With block set it reads each
// request whole and then never answers it.
type fakeStore struct {
	block    bool
	release  chan struct{}
	arrivals chan struct{}

	mu       sync.Mutex
	requests []seenRequest
}

// serve starts store behind a holdingListener and stops it when the test ends.
func serve(t *testing.T, store *fakeStore, hold func(int) bool, useTLS bool) (*httptest.Server, *holdingListener) {
	t.Helper()
	store.release = make(chan struct{})
	store.arrivals = make(chan struct{}, 64)
	srv := httptest.NewUnstartedServer(store)
	l := &holdingListener{Listener: srv.Listener, hold: hold}
	srv.Listener = l
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(store.release) }) // runs before srv.Close
	return srv, l
}

func (s *fakeStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, seenRequest{
		method: r.Method,
		date:   r.Header.Get("X-Amz-Date"),
		auth:   r.Header.Get("Authorization"),
		body:   body,
	})
	s.mu.Unlock()
	select {
	case s.arrivals <- struct{}{}:
	default:
	}
	if s.block {
		select {
		case <-s.release:
		case <-r.Context().Done():
		}
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/b":
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, listPageXML([]testListedObject{{key: "p/1", etag: "e1", size: "2"}}, false, ""))
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		w.Header().Set("ETag", `"e1"`)
		_, _ = io.WriteString(w, "v1")
	case r.Method == http.MethodPut:
		w.Header().Set("ETag", `"e2"`)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *fakeStore) seen() []seenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seenRequest(nil), s.requests...)
}

// awaitArrivals waits for the store to have seen n more requests.
func (s *fakeStore) awaitArrivals(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-s.arrivals:
		case <-time.After(arrivalWait):
			t.Fatalf("the store saw %d of %d requests", i, n)
		}
	}
}

func statusCall(method string, want int) func(context.Context, *blob.Client) error {
	return func(ctx context.Context, c *blob.Client) error {
		resp, err := c.DoForTest(ctx, method, "k", nil)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != want {
			return fmt.Errorf("%s answered %d, want %d", method, resp.StatusCode, want)
		}
		return nil
	}
}

var payload = []byte("registry record")

// TestDefaultBoundsArePinned pins the defaults and checks that a request
// whose every attempt meets a connection that carries nothing gives up well
// inside the shortest caller's deadline.
func TestDefaultBoundsArePinned(t *testing.T) {
	pinned := []struct {
		name      string
		got, want time.Duration
	}{
		{"DefaultDialTimeout", blob.DefaultDialTimeout, 5 * time.Second},
		{"DefaultTLSHandshakeTimeout", blob.DefaultTLSHandshakeTimeout, 5 * time.Second},
		{"DefaultResponseHeaderTimeout", blob.DefaultResponseHeaderTimeout, 10 * time.Second},
		{"DefaultAttemptTimeout", blob.DefaultAttemptTimeout, 20 * time.Second},
		{"DefaultIdleConnTimeout", blob.DefaultIdleConnTimeout, 30 * time.Second},
		{"DefaultRetryPause", blob.DefaultRetryPause, 500 * time.Millisecond},
	}
	for _, p := range pinned {
		if p.got != p.want {
			t.Errorf("%s = %s, want %s", p.name, p.got, p.want)
		}
	}
	if blob.DefaultMaxAttempts != 3 {
		t.Errorf("DefaultMaxAttempts = %d, want 3", blob.DefaultMaxAttempts)
	}
	phases := blob.DefaultDialTimeout + blob.DefaultTLSHandshakeTimeout + blob.DefaultResponseHeaderTimeout
	if phases > blob.DefaultAttemptTimeout {
		t.Errorf("dial + TLS + response header = %s exceeds the attempt bound %s", phases, blob.DefaultAttemptTimeout)
	}
	worst := time.Duration(blob.DefaultMaxAttempts)*blob.DefaultAttemptTimeout +
		time.Duration(blob.DefaultMaxAttempts-1)*blob.DefaultRetryPause
	if worst > shortestCaller*3/4 {
		t.Errorf("three attempts take up to %s, not well inside the shortest caller's %s", worst, shortestCaller)
	}

	c := newTestClient(t, "http://127.0.0.1:1", blob.Config{})
	cfg := blob.ConfigForTest(c)
	resolved := []struct {
		name      string
		got, want time.Duration
	}{
		{"DialTimeout", cfg.DialTimeout, blob.DefaultDialTimeout},
		{"TLSHandshakeTimeout", cfg.TLSHandshakeTimeout, blob.DefaultTLSHandshakeTimeout},
		{"ResponseHeaderTimeout", cfg.ResponseHeaderTimeout, blob.DefaultResponseHeaderTimeout},
		{"IdleConnTimeout", cfg.IdleConnTimeout, blob.DefaultIdleConnTimeout},
		{"AttemptTimeout", cfg.AttemptTimeout, blob.DefaultAttemptTimeout},
		{"RetryPause", cfg.RetryPause, blob.DefaultRetryPause},
	}
	for _, r := range resolved {
		if r.got != r.want {
			t.Errorf("zero %s resolved to %s, want %s", r.name, r.got, r.want)
		}
	}
	if cfg.MaxAttempts != blob.DefaultMaxAttempts {
		t.Errorf("zero MaxAttempts resolved to %d, want %d", cfg.MaxAttempts, blob.DefaultMaxAttempts)
	}
	if cfg.HTTPClient == http.DefaultClient || cfg.HTTPClient.Timeout != 0 {
		t.Fatalf("own client = %p with Timeout %s; want a client of its own with no whole-request timeout (it would cut body reads)", cfg.HTTPClient, cfg.HTTPClient.Timeout)
	}
	tr, ok := cfg.HTTPClient.Transport.(*http.Transport)
	if !ok || tr == http.DefaultTransport {
		t.Fatalf("own transport = %T, want an *http.Transport of its own", cfg.HTTPClient.Transport)
	}
	if tr.TLSHandshakeTimeout != blob.DefaultTLSHandshakeTimeout ||
		tr.ResponseHeaderTimeout != blob.DefaultResponseHeaderTimeout ||
		tr.IdleConnTimeout != blob.DefaultIdleConnTimeout {
		t.Errorf("transport bounds = TLS %s, header %s, idle %s; want the defaults", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout, tr.IdleConnTimeout)
	}
	if tr.DialContext == nil || tr.Proxy == nil {
		t.Errorf("transport DialContext set = %t, Proxy set = %t; want both", tr.DialContext != nil, tr.Proxy != nil)
	}
	if tr.ForceAttemptHTTP2 || tr.Protocols == nil || !tr.Protocols.HTTP1() || tr.Protocols.HTTP2() || tr.Protocols.UnencryptedHTTP2() {
		t.Errorf("transport protocols = %v (ForceAttemptHTTP2 %t), want HTTP/1 only", tr.Protocols, tr.ForceAttemptHTTP2)
	}

	set := blob.Config{
		DialTimeout:           time.Second,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
		IdleConnTimeout:       4 * time.Second,
		AttemptTimeout:        6 * time.Second,
		MaxAttempts:           2,
		RetryPause:            7 * time.Millisecond,
	}
	cfg = blob.ConfigForTest(newTestClient(t, "http://127.0.0.1:1", set))
	tr = cfg.HTTPClient.Transport.(*http.Transport)
	if cfg.DialTimeout != set.DialTimeout || cfg.AttemptTimeout != set.AttemptTimeout ||
		cfg.MaxAttempts != set.MaxAttempts || cfg.RetryPause != set.RetryPause ||
		tr.TLSHandshakeTimeout != set.TLSHandshakeTimeout || tr.ResponseHeaderTimeout != set.ResponseHeaderTimeout ||
		tr.IdleConnTimeout != set.IdleConnTimeout {
		t.Errorf("explicit bounds not kept: %+v", []time.Duration{cfg.DialTimeout, tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout, tr.IdleConnTimeout, cfg.AttemptTimeout, cfg.RetryPause})
	}
}

// TestOwnTransportSpeaksOnlyHTTP1 runs against a server that offers HTTP/2.
func TestOwnTransportSpeaksOnlyHTTP1(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var protos []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		protos = append(protos, fmt.Sprintf("%s alpn=%q", r.Proto, r.TLS.NegotiatedProtocol))
		mu.Unlock()
		w.Header().Set("ETag", `"e1"`)
		_, _ = io.WriteString(w, "v1")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	// The server does offer HTTP/2: a client that asks for it gets it.
	resp, err := srv.Client().Get(srv.URL + "/b/k")
	if err != nil {
		t.Fatalf("control request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("control request spoke %s; the server does not offer HTTP/2, so this test would prove nothing", resp.Proto)
	}

	c := newTestClient(t, srv.URL, blob.Config{})
	trustServer(c, srv)
	resp, err = c.DoForTest(context.Background(), http.MethodGet, "k", nil)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 1 {
		t.Errorf("the client's own transport spoke %s to a server offering HTTP/2, want HTTP/1.1", resp.Proto)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{`HTTP/2.0 alpn="h2"`, `HTTP/1.1 alpn=""`}; !reflect.DeepEqual(protos, want) {
		t.Errorf("server saw %q, want %q", protos, want)
	}
}

// TestReadIsRetriedAfterAConnectionThatNeverAnswers: the first connection
// takes the request and never answers; every read succeeds on the second
// attempt, and the store sees one request.
func TestReadIsRetriedAfterAConnectionThatNeverAnswers(t *testing.T) {
	t.Parallel()
	reads := []struct {
		name string
		call func(context.Context, *blob.Client) error
	}{
		{"get", func(ctx context.Context, c *blob.Client) error {
			data, etag, err := c.Get(ctx, "k")
			if err == nil && (string(data) != "v1" || etag != "e1") {
				err = fmt.Errorf("Get = %q, %q", data, etag)
			}
			return err
		}},
		{"head", statusCall(http.MethodHead, http.StatusOK)},
		{"list", func(ctx context.Context, c *blob.Client) error {
			keys, err := c.List(ctx, "p/")
			if err == nil && !reflect.DeepEqual(keys, []string{"p/1"}) {
				err = fmt.Errorf("List = %q", keys)
			}
			return err
		}},
		{"list complete", func(ctx context.Context, c *blob.Client) error {
			objects, err := c.ListComplete(ctx, "p/", 10)
			if err == nil && (len(objects) != 1 || objects[0].Key != "p/1") {
				err = fmt.Errorf("ListComplete = %+v", objects)
			}
			return err
		}},
	}
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			srv, l := serve(t, store, holdFirst, false)
			c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})
			var n traceCounts
			if err := read.call(callerContext(t, &n), c); err != nil {
				t.Fatalf("%s: %v", read.name, err)
			}
			if got := len(store.seen()); got != 1 {
				t.Errorf("the store saw %d requests, want 1", got)
			}
			if got := n.getConn.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
			if got := n.wrote.Load(); got != 2 {
				t.Errorf("requests written = %d, want 2 (the first into the connection that never answered)", got)
			}
			if accepted, held := l.counts(); accepted != 2 || held != 1 {
				t.Errorf("connections accepted %d, held %d; want 2 and 1", accepted, held)
			}
		})
	}
}

// TestUnsentWriteIsRetried: the first connection never completes its TLS
// handshake, so the write is known not to have been sent and goes out again.
func TestUnsentWriteIsRetried(t *testing.T) {
	t.Parallel()
	writes := []struct {
		name, method string
		call         func(context.Context, *blob.Client) error
	}{
		{"put", http.MethodPut, func(ctx context.Context, c *blob.Client) error {
			etag, err := c.Put(ctx, "k", payload, blob.Cond{IfMatch: "e1"})
			if err == nil && etag != "e2" {
				err = fmt.Errorf("Put = %q", etag)
			}
			return err
		}},
		{"delete", http.MethodDelete, statusCall(http.MethodDelete, http.StatusNoContent)},
	}
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			srv, l := serve(t, store, holdFirst, true)
			c := newTestClient(t, srv.URL, blob.Config{TLSHandshakeTimeout: blackHoleWait, RetryPause: shortPause})
			trustServer(c, srv)
			var n traceCounts
			if err := write.call(callerContext(t, &n), c); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			seen := store.seen()
			if len(seen) != 1 || seen[0].method != write.method {
				t.Fatalf("the store saw %d requests, want one %s", len(seen), write.method)
			}
			if write.method == http.MethodPut && !bytes.Equal(seen[0].body, payload) {
				t.Errorf("the store got a body of %d bytes, want the whole payload", len(seen[0].body))
			}
			if got, conns, wrote := n.getConn.Load(), n.gotConn.Load(), n.wrote.Load(); got != 2 || conns != 1 || wrote != 1 {
				t.Errorf("attempts %d, connections obtained %d, requests written %d; want 2, 1, 1", got, conns, wrote)
			}
			if accepted, held := l.counts(); accepted != 2 || held != 1 {
				t.Errorf("connections accepted %d, held %d; want 2 and 1", accepted, held)
			}
		})
	}
}

// TestWriteThatMayHaveBeenSentIsNotRetried: once a write has a connection it
// may have been sent, and it is not sent again.
func TestWriteThatMayHaveBeenSentIsNotRetried(t *testing.T) {
	t.Parallel()
	put := func(ctx context.Context, c *blob.Client) error {
		_, err := c.Put(ctx, "k", payload, blob.Cond{IfMatch: "e1"})
		return err
	}
	cases := []struct {
		name, method string
		block        bool
		hold         func(int) bool
		call         func(context.Context, *blob.Client) error
		storeSees    int
	}{
		{"put read whole and never answered", http.MethodPut, true, holdNone, put, 1},
		{"delete read whole and never answered", http.MethodDelete, true, holdNone, statusCall(http.MethodDelete, http.StatusNoContent), 1},
		{"put written into a connection never read", http.MethodPut, false, holdAll, put, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{block: tc.block}
			srv, _ := serve(t, store, tc.hold, false)
			c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})
			var n traceCounts
			err := tc.call(callerContext(t, &n), c)
			if err == nil || errors.Is(err, blob.ErrPrecondition) || !isTimeout(err) {
				t.Fatalf("%s = %v, want the response-header timeout", tc.method, err)
			}
			if prefix := "blob: " + strings.ToLower(tc.method) + " k: "; !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("error %q lacks the prefix %q", err, prefix)
			}
			if got, wrote := n.getConn.Load(), n.wrote.Load(); got != 1 || wrote != 1 {
				t.Fatalf("attempts %d, requests written %d; want 1 and 1: a write that may have been sent is not sent again", got, wrote)
			}
			store.awaitArrivals(t, tc.storeSees)
			seen := store.seen()
			if len(seen) != tc.storeSees {
				t.Fatalf("the store saw %d requests, want %d", len(seen), tc.storeSees)
			}
			if tc.storeSees == 1 && seen[0].method != tc.method {
				t.Errorf("the store saw a %s, want a %s", seen[0].method, tc.method)
			}
		})
	}
}

// TestEveryAttemptMeetsAConnectionThatCarriesNothing: the request gives up
// after the bounded attempts, well before its caller's deadline, with the
// last attempt's error.
func TestEveryAttemptMeetsAConnectionThatCarriesNothing(t *testing.T) {
	t.Parallel()
	t.Run("get, every request taken and never answered", func(t *testing.T) {
		t.Parallel()
		store := &fakeStore{block: true}
		srv, _ := serve(t, store, holdNone, false)
		var tick atomic.Int64
		start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
		c := newTestClient(t, srv.URL, blob.Config{
			ResponseHeaderTimeout: blackHoleWait,
			RetryPause:            shortPause,
			Now:                   func() time.Time { return start.Add(time.Duration(tick.Add(1)) * time.Second) },
		})
		var n traceCounts
		ctx := callerContext(t, &n)
		_, _, err := c.Get(ctx, "k")
		// The caller's context is the witness: net/http's response-header
		// timeout itself matches context.DeadlineExceeded under errors.Is.
		if ctx.Err() != nil {
			t.Fatalf("Get returned only at the caller's deadline: %v", err)
		}
		if err == nil || !isTimeout(err) || !strings.HasPrefix(err.Error(), "blob: get k: ") {
			t.Fatalf("Get = %v, want the last attempt's response-header timeout", err)
		}
		if got := n.getConn.Load(); got != blob.DefaultMaxAttempts {
			t.Fatalf("attempts = %d, want %d", got, blob.DefaultMaxAttempts)
		}
		store.awaitArrivals(t, blob.DefaultMaxAttempts)
		seen := store.seen()
		dates, auths := map[string]bool{}, map[string]bool{}
		for _, r := range seen {
			dates[r.date], auths[r.auth] = true, true
		}
		if len(seen) != blob.DefaultMaxAttempts || len(dates) != len(seen) || len(auths) != len(seen) || dates[""] || auths[""] {
			t.Errorf("the store saw %d requests with %d distinct dates and %d distinct signatures; want every attempt signed anew", len(seen), len(dates), len(auths))
		}
	})
	t.Run("put, no connection ever obtained", func(t *testing.T) {
		t.Parallel()
		store := &fakeStore{}
		srv, _ := serve(t, store, holdAll, true)
		c := newTestClient(t, srv.URL, blob.Config{TLSHandshakeTimeout: blackHoleWait, RetryPause: shortPause})
		trustServer(c, srv)
		var n traceCounts
		ctx := callerContext(t, &n)
		_, err := c.Put(ctx, "k", payload, blob.Cond{})
		if ctx.Err() != nil {
			t.Fatalf("Put returned only at the caller's deadline: %v", err)
		}
		if err == nil || !isTimeout(err) || !strings.HasPrefix(err.Error(), "blob: put k: ") {
			t.Fatalf("Put = %v, want the last attempt's TLS handshake timeout", err)
		}
		if got, conns := n.getConn.Load(), n.gotConn.Load(); got != blob.DefaultMaxAttempts || conns != 0 {
			t.Fatalf("attempts %d, connections obtained %d; want %d and 0", got, conns, blob.DefaultMaxAttempts)
		}
		if got := len(store.seen()); got != 0 {
			t.Errorf("the store saw %d requests, want 0", got)
		}
	})
}

// TestCallerContextEndsTheRequestAtOnce: a caller's context that ends during
// an attempt or during the pause ends the request with the context's error,
// long before the client's own bounds would have.
func TestCallerContextEndsTheRequestAtOnce(t *testing.T) {
	t.Parallel()
	const ownBound = 10 * time.Second
	cases := []struct {
		name   string
		cfg    blob.Config
		end    func(context.Context) (context.Context, context.CancelFunc)
		want   error
		within time.Duration
		detail string
	}{
		{
			name: "deadline shorter than one attempt",
			cfg:  blob.Config{ResponseHeaderTimeout: ownBound, AttemptTimeout: ownBound, RetryPause: shortPause},
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 100*time.Millisecond)
			},
			want: context.DeadlineExceeded, within: ownBound,
		},
		{
			name: "cancelled during an attempt",
			cfg:  blob.Config{ResponseHeaderTimeout: ownBound, AttemptTimeout: ownBound, RetryPause: shortPause},
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(100*time.Millisecond, cancel)
				return ctx, cancel
			},
			want: context.Canceled, within: ownBound,
		},
		{
			name: "deadline during the pause",
			cfg:  blob.Config{ResponseHeaderTimeout: 200 * time.Millisecond, RetryPause: time.Minute},
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 2*time.Second)
			},
			want: context.DeadlineExceeded, within: time.Minute, detail: "(attempt 1 of 3: ",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			srv, _ := serve(t, store, holdAll, false)
			c := newTestClient(t, srv.URL, tc.cfg)
			var n traceCounts
			ctx, cancel := tc.end(callerContext(t, &n))
			defer cancel()
			began := time.Now()
			_, _, err := c.Get(ctx, "k")
			took := time.Since(began)
			if !errors.Is(err, tc.want) || !strings.HasPrefix(err.Error(), "blob: get k: ") {
				t.Fatalf("Get = %v, want the caller's %v", err, tc.want)
			}
			if took >= tc.within {
				t.Fatalf("Get returned after %s, not before the client's own %s", took, tc.within)
			}
			if !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("error %q lacks %q", err, tc.detail)
			}
			if got := n.getConn.Load(); got != 1 {
				t.Errorf("attempts = %d, want 1", got)
			}
		})
	}
}

// TestHTTPResponseIsTheStoresAnswer: a response of any status is returned
// after one request, with the same error value as before attempts existed.
func TestHTTPResponseIsTheStoresAnswer(t *testing.T) {
	t.Parallel()
	get := func(ctx context.Context, c *blob.Client) error { _, _, err := c.Get(ctx, "k"); return err }
	put := func(ctx context.Context, c *blob.Client) error {
		_, err := c.Put(ctx, "k", payload, blob.Cond{IfMatch: "e1"})
		return err
	}
	list := func(ctx context.Context, c *blob.Client) error { _, err := c.List(ctx, "p/"); return err }
	listComplete := func(ctx context.Context, c *blob.Client) error { _, err := c.ListComplete(ctx, "p/", 10); return err }
	s3Error := func(code string) string {
		return "<Error><Code>" + code + "</Code><Message>gone</Message></Error>"
	}
	cases := []struct {
		name    string
		status  int
		body    string
		call    func(context.Context, *blob.Client) error
		wantErr error  // the very value, when set
		wantMsg string // the exact message, when wantErr is nil; "" means success
	}{
		{"get 500", 500, "boom", get, nil, "blob: get k: 500 Internal Server Error: boom"},
		{"get 429", 429, "slow down", get, nil, "blob: get k: 429 Too Many Requests: slow down"},
		{"get 412", 412, "no", get, nil, "blob: get k: 412 Precondition Failed: no"},
		{"get 404 NoSuchKey", 404, s3Error("NoSuchKey"), get, blob.ErrNotFound, ""},
		{"get 404 NoSuchBucket", 404, s3Error("NoSuchBucket"), get, nil, "blob: get k: 404 Not Found: NoSuchBucket gone"},
		{"put 412", 412, s3Error("PreconditionFailed"), put, blob.ErrPrecondition, ""},
		{"put 409 ConditionalRequestConflict", 409, s3Error("ConditionalRequestConflict"), put, blob.ErrPrecondition, ""},
		{"put 500", 500, "boom", put, nil, "blob: put k: 500 Internal Server Error: boom"},
		{"put 429", 429, "slow down", put, nil, "blob: put k: 429 Too Many Requests: slow down"},
		{"put 404", 404, "missing", put, nil, "blob: put k: 404 Not Found: missing"},
		{"list 500", 500, "boom", list, nil, "blob: list p/: 500 Internal Server Error: boom"},
		{"list 429", 429, "slow down", list, nil, "blob: list p/: 429 Too Many Requests: slow down"},
		{"list complete 500", 500, "boom", listComplete, nil, "blob: list p/: 500 Internal Server Error: boom"},
		{"list complete 429", 429, "slow down", listComplete, nil, "blob: list p/: 429 Too Many Requests: slow down"},
		{"head 500", 500, "", statusCall(http.MethodHead, 500), nil, ""},
		{"delete 500", 500, "boom", statusCall(http.MethodDelete, 500), nil, ""},
		{"delete 429", 429, "slow down", statusCall(http.MethodDelete, 429), nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv.URL, blob.Config{RetryPause: shortPause})
			err := tc.call(context.Background(), c)
			switch {
			case tc.wantErr != nil:
				if err != tc.wantErr { // the very sentinel value, as before
					t.Errorf("error = %v, want the sentinel %v itself", err, tc.wantErr)
				}
			case tc.wantMsg == "":
				if err != nil {
					t.Errorf("error = %v, want the response", err)
				}
			default:
				if err == nil || err.Error() != tc.wantMsg {
					t.Errorf("error = %v, want %q", err, tc.wantMsg)
				}
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("the store saw %d requests, want 1: a response is an answer", got)
			}
		})
	}
}

type countingRoundTripper struct {
	next  http.RoundTripper
	err   error // when set, every call fails with it at once and sends nothing
	calls atomic.Int32
}

func (rt *countingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	if rt.err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, rt.err
	}
	return rt.next.RoundTrip(r)
}

// TestCallerHTTPClientIsUsedAsGiven: a caller's client keeps its transport,
// and the attempts still apply.
func TestCallerHTTPClientIsUsedAsGiven(t *testing.T) {
	t.Parallel()
	store := &fakeStore{}
	srv, _ := serve(t, store, holdFirst, false)
	inner := &http.Transport{ResponseHeaderTimeout: blackHoleWait}
	t.Cleanup(inner.CloseIdleConnections)
	rt := &countingRoundTripper{next: inner}
	hc := &http.Client{Transport: rt}
	c := newTestClient(t, srv.URL, blob.Config{HTTPClient: hc, RetryPause: shortPause})
	if got := blob.ConfigForTest(c).HTTPClient; got != hc || hc.Transport != rt {
		t.Fatalf("the caller's client was replaced or changed")
	}
	data, _, err := c.Get(context.Background(), "k")
	if err != nil || string(data) != "v1" {
		t.Fatalf("Get = %q, %v", data, err)
	}
	if got := rt.calls.Load(); got != 2 {
		t.Errorf("the caller's transport carried %d attempts, want 2", got)
	}
	if got := len(store.seen()); got != 1 {
		t.Errorf("the store saw %d requests, want 1", got)
	}
}

// TestAttemptWithoutConnectionEvidenceCountsAsSent: a transport that reports
// nothing about its connection gives no proof that a write was not sent, so a
// failed write is not sent again; a read is.
func TestAttemptWithoutConnectionEvidenceCountsAsSent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		call   func(context.Context, *blob.Client) error
		calls  int32
	}{
		{http.MethodGet, func(ctx context.Context, c *blob.Client) error { _, _, err := c.Get(ctx, "k"); return err }, blob.DefaultMaxAttempts},
		{http.MethodPut, func(ctx context.Context, c *blob.Client) error {
			_, err := c.Put(ctx, "k", payload, blob.Cond{})
			return err
		}, 1},
	} {
		rt := &countingRoundTripper{err: errors.New("connection lost in a test")}
		c := newTestClient(t, "http://127.0.0.1:1", blob.Config{HTTPClient: &http.Client{Transport: rt}, RetryPause: shortPause})
		err := tc.call(context.Background(), c)
		if !errors.Is(err, rt.err) {
			t.Errorf("%s = %v, want the transport's error", tc.method, err)
		}
		if got := rt.calls.Load(); got != tc.calls {
			t.Errorf("%s made %d attempts, want %d", tc.method, got, tc.calls)
		}
	}
}

type connIDKey struct{}

// startConnServer serves handler with every connection numbered from 1 in its
// requests' contexts.
func startConnServer(t *testing.T, handler http.HandlerFunc, useTLS, offerHTTP2 bool) *httptest.Server {
	t.Helper()
	var next atomic.Int32
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, connIDKey{}, next.Add(1))
	}
	srv.EnableHTTP2 = offerHTTP2
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

// TestConcurrentRequestsAreNotHeldByOneSilentConnection: one request sits on
// a connection that never answers; three others, made meanwhile, complete.
// The server offers HTTP/2, on which all four would share that connection.
func TestConcurrentRequestsAreNotHeldByOneSilentConnection(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	held := make(chan struct{})
	var heldOnce sync.Once
	srv := startConnServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(connIDKey{}).(int32) == 1 {
			heldOnce.Do(func() { close(held) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("ETag", `"e1"`)
		_, _ = io.WriteString(w, "v1")
	}, true, true)
	var releaseOnce sync.Once
	releaseHeld := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHeld)
	c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: time.Minute, AttemptTimeout: time.Minute, RetryPause: shortPause})
	trustServer(c, srv)

	first := make(chan error, 1)
	go func() {
		_, _, err := c.Get(context.Background(), "k")
		first <- err
	}()
	select {
	case <-held:
	case <-time.After(arrivalWait):
		t.Fatal("the first request never reached the server")
	}

	errs := make([]error, 3)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), callerDeadline)
			defer cancel()
			_, _, errs[i] = c.Get(ctx, "k")
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent request %d: %v; the silent connection held it", i+1, err)
		}
	}
	select {
	case err := <-first:
		t.Fatalf("the held request ended before it was released: %v", err)
	default:
	}
	releaseHeld()
	if err := <-first; err != nil {
		t.Errorf("the held request, released: %v", err)
	}
}

// TestNewAttemptGoesOutOnANewConnection: the client's two pooled connections
// both fall silent. The first attempt takes one; the second goes out on a new
// connection, not on the other pooled one.
func TestNewAttemptGoesOutOnANewConnection(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		silent   = map[int32]bool{}
		inFlight atomic.Int32
	)
	both := make(chan struct{})
	release := make(chan struct{})
	srv := startConnServer(t, func(w http.ResponseWriter, r *http.Request) {
		id := r.Context().Value(connIDKey{}).(int32)
		mu.Lock()
		isSilent := silent[id]
		mu.Unlock()
		if isSilent {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		if r.URL.Path == "/b/warm" {
			if inFlight.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
			case <-time.After(arrivalWait):
				http.Error(w, "the second request never came", http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("ETag", `"e1"`)
		_, _ = io.WriteString(w, "v1")
	}, false, false)
	t.Cleanup(func() { close(release) })
	c := newTestClient(t, srv.URL, blob.Config{ResponseHeaderTimeout: blackHoleWait, RetryPause: shortPause})

	// Two requests at once leave two connections in the client's pool.
	warm := make([]error, 2)
	var wg sync.WaitGroup
	for i := range warm {
		wg.Go(func() { _, _, warm[i] = c.Get(context.Background(), "warm") })
	}
	wg.Wait()
	if warm[0] != nil || warm[1] != nil {
		t.Fatalf("warming the pool: %v, %v", warm[0], warm[1])
	}
	mu.Lock()
	silent[1], silent[2] = true, true
	mu.Unlock()

	var n traceCounts
	data, _, err := c.Get(callerContext(t, &n), "k")
	if err != nil || string(data) != "v1" {
		t.Fatalf("Get = %q, %v", data, err)
	}
	if got, reused := n.getConn.Load(), n.reused.Load(); got != 2 || reused != 1 {
		t.Errorf("attempts %d, of which on a pooled connection %d; want 2 and 1", got, reused)
	}
}

// TestAttemptBoundEndsAWriteThePeerNeverReads: a peer that accepts the
// connection and never reads leaves the request write itself waiting, which
// no transport bound covers; the attempt bound ends it, and the write, which
// may have been sent in part, is not sent again.
func TestAttemptBoundEndsAWriteThePeerNeverReads(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	l := &holdingListener{Listener: ln, hold: holdAll}
	go func() { _, _ = l.Accept() }() // holds every connection until Close
	t.Cleanup(func() { _ = l.Close() })
	c := newTestClient(t, "http://"+ln.Addr().String(), blob.Config{
		AttemptTimeout:        500 * time.Millisecond,
		ResponseHeaderTimeout: time.Minute,
		RetryPause:            shortPause,
	})
	var n traceCounts
	ctx := callerContext(t, &n)
	big := make([]byte, 32<<20) // far beyond what loopback socket buffers take
	_, err = c.Put(ctx, "k", big, blob.Cond{})
	if ctx.Err() != nil {
		t.Fatalf("Put returned only at the caller's deadline: %v", err)
	}
	if !errors.Is(err, blob.ErrAttemptTimeout) || !isTimeout(err) || !strings.HasPrefix(err.Error(), "blob: put k: ") {
		t.Fatalf("Put = %v, want the attempt bound", err)
	}
	if got := n.getConn.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
}

// TestResponseWithAnErrorIsTheStoresAnswer pins that a read whose Do returns a
// response together with an error is not tried again. net/http does that when
// it gives up on a redirect loop (after ten redirects): the store has answered,
// so the read makes the requests of one attempt and not three times as many,
// and fails with the error it failed with before the client made attempts.
func TestResponseWithAnErrorIsTheStoresAnswer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, method, key string
		query             string // the listing's canonical query, "" for an object
		call              func(context.Context, *blob.Client) error
	}{
		{"get", http.MethodGet, "k", "", func(ctx context.Context, c *blob.Client) error {
			_, _, err := c.Get(ctx, "k")
			return err
		}},
		{"head", http.MethodHead, "k", "", func(ctx context.Context, c *blob.Client) error {
			resp, err := c.DoForTest(ctx, http.MethodHead, "k", nil)
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		}},
		{"list", http.MethodGet, "", "list-type=2&prefix=p%2F", func(ctx context.Context, c *blob.Client) error {
			_, err := c.List(ctx, "p/")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Redirect(w, r, r.URL.RequestURI(), http.StatusFound) // to itself, for ever
			}))
			t.Cleanup(srv.Close)
			target := srv.URL + "/b"
			if tc.key != "" {
				target += "/" + tc.key
			}
			if tc.query != "" {
				target += "?" + tc.query
			}
			c := newTestClient(t, srv.URL, blob.Config{RetryPause: shortPause})

			// One attempt: the client's own HTTP client, called once.
			req, err := http.NewRequestWithContext(context.Background(), tc.method, target, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, oneErr := blob.ConfigForTest(c).HTTPClient.Do(req)
			if oneErr == nil || resp == nil {
				t.Fatalf("one attempt = %v, %v; want a response with an error (a redirect loop)", resp, oneErr)
			}
			oneAttempt := requests.Swap(0)
			if oneAttempt < 2 {
				t.Fatalf("one attempt made %d requests; want a redirect loop", oneAttempt)
			}

			err = tc.call(context.Background(), c)
			if got := requests.Load(); got != oneAttempt {
				t.Errorf("the store saw %d requests, want %d (one attempt's): a response with an error is an answer", got, oneAttempt)
			}
			var urlErr *url.Error
			if !errors.As(err, &urlErr) || urlErr.Err == nil || urlErr.Err.Error() != "stopped after 10 redirects" {
				t.Fatalf("error = %v, want net/http's redirect-loop error", err)
			}
			if want := "blob: " + strings.ToLower(tc.method) + " " + tc.key + ": " + oneErr.Error(); err.Error() != want {
				t.Errorf("error = %q, want %q: the error of one attempt, as before", err, want)
			}
		})
	}
}

// TestAttemptBoundEndsAtTheResponseHeader pins that the attempt bound stops
// once the response header has arrived: a body that arrives slowly but
// steadily for several times the bound is read whole, for an object, for a
// listing, and for a write's answer: a lost conditional write whose conflict
// document arrives slowly is still the precondition error, not a plain HTTP
// error.
func TestAttemptBoundEndsAtTheResponseHeader(t *testing.T) {
	t.Parallel()
	const (
		bound  = 200 * time.Millisecond
		pieces = 10
		gap    = 70 * time.Millisecond // nine or ten pieces: the body takes 630 to 700 ms, more than three bounds
	)
	object := "0123456789abcdefghijklmnopqrstuvwxyz"
	conflict := `<Error><Code>ConditionalRequestConflict</Code><Message>retry</Message></Error>`
	listing := listPageXML([]testListedObject{{key: "p/1", etag: "e1", size: "2"}, {key: "p/2", etag: "e2", size: "2"}}, false, "")
	cases := []struct {
		name       string
		status     int
		body, want string
		wantErr    error
		call       func(context.Context, *blob.Client) (string, error)
	}{
		{"get", http.StatusOK, object, object, nil, func(ctx context.Context, c *blob.Client) (string, error) {
			data, _, err := c.Get(ctx, "k")
			return string(data), err
		}},
		{"list", http.StatusOK, listing, "p/1,p/2", nil, func(ctx context.Context, c *blob.Client) (string, error) {
			keys, err := c.List(ctx, "p/")
			return strings.Join(keys, ","), err
		}},
		{"put", http.StatusConflict, conflict, "", blob.ErrPrecondition, func(ctx context.Context, c *blob.Client) (string, error) {
			return c.Put(ctx, "k", []byte("v"), blob.Cond{IfNoneMatchAny: true})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"e1"`)
				w.Header().Set("Content-Type", "application/xml")
				w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)))
				w.WriteHeader(tc.status)
				flusher := w.(http.Flusher)
				flusher.Flush() // the header now; the body piece by piece
				size := (len(tc.body) + pieces - 1) / pieces
				for rest := tc.body; rest != ""; {
					select {
					case <-time.After(gap):
					case <-r.Context().Done():
						return
					}
					piece := rest[:min(size, len(rest))]
					rest = rest[len(piece):]
					_, _ = io.WriteString(w, piece)
					flusher.Flush()
				}
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv.URL, blob.Config{AttemptTimeout: bound, RetryPause: shortPause})

			start := time.Now()
			got, err := tc.call(context.Background(), c)
			took := time.Since(start)
			if !errors.Is(err, tc.wantErr) || got != tc.want {
				t.Fatalf("%s = %q, %v after %s; want %q, %v with the answer read whole: the attempt bound (%s) must stop at the response header", tc.name, got, err, took, tc.want, tc.wantErr, bound)
			}
			if took < 3*bound {
				t.Fatalf("the body arrived in %s, not over several attempt bounds (%s)", took, bound)
			}
		})
	}
}

// contextRecorder is a RoundTripper that keeps the context of every request it
// is given before passing the request on.
type contextRecorder struct {
	next http.RoundTripper
	mu   sync.Mutex
	ctxs []context.Context
}

func (r *contextRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.ctxs = append(r.ctxs, req.Context())
	r.mu.Unlock()
	return r.next.RoundTrip(req)
}

func (r *contextRecorder) recorded() []context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]context.Context(nil), r.ctxs...)
}

// TestClosingTheBodyEndsTheAttemptContext pins that an answered attempt's
// context lives on while the caller reads the body, and ends when the caller
// closes it, not later with the caller's own context.
func TestClosingTheBodyEndsTheAttemptContext(t *testing.T) {
	t.Parallel()
	store := &fakeStore{}
	srv, _ := serve(t, store, holdNone, false)
	caller, cancel := context.WithTimeout(context.Background(), callerDeadline)
	t.Cleanup(cancel)

	t.Run("response", func(t *testing.T) {
		c := newTestClient(t, srv.URL, blob.Config{})
		resp, err := c.DoForTest(caller, http.MethodGet, "k", nil)
		if err != nil {
			t.Fatalf("DoForTest: %v", err)
		}
		attempt := resp.Request.Context()
		data, err := io.ReadAll(resp.Body)
		if err != nil || string(data) != "v1" {
			t.Fatalf("body = %q, %v", data, err)
		}
		if err := attempt.Err(); err != nil {
			t.Fatalf("the attempt's context ended before the body was closed: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := attempt.Err(); !errors.Is(err, context.Canceled) {
			t.Errorf("after Close the attempt's context = %v, want ended (context canceled)", err)
		}
		if err := caller.Err(); err != nil {
			t.Fatalf("the caller's context ended: %v", err)
		}
	})

	calls := []struct {
		name string
		call func(context.Context, *blob.Client) error
	}{
		{"get", func(ctx context.Context, c *blob.Client) error { _, _, err := c.Get(ctx, "k"); return err }},
		{"put", func(ctx context.Context, c *blob.Client) error {
			_, err := c.Put(ctx, "k", payload, blob.Cond{})
			return err
		}},
		{"list", func(ctx context.Context, c *blob.Client) error { _, err := c.List(ctx, "p/"); return err }},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			rec := &contextRecorder{next: &http.Transport{}}
			c := newTestClient(t, srv.URL, blob.Config{HTTPClient: &http.Client{Transport: rec}})
			if err := tc.call(caller, c); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			ctxs := rec.recorded()
			if len(ctxs) != 1 {
				t.Fatalf("%s made %d attempts, want 1", tc.name, len(ctxs))
			}
			if err := ctxs[0].Err(); !errors.Is(err, context.Canceled) {
				t.Errorf("after %s returned its attempt's context = %v, want ended (context canceled)", tc.name, err)
			}
			if err := caller.Err(); err != nil {
				t.Fatalf("the caller's context ended: %v", err)
			}
		})
	}
}

// TestOwnDialerIsBoundedByDialTimeout pins, on every platform, that the dialer
// of the client's own transport is bounded by the resolved DialTimeout. The
// Linux-only TestDialThatIsNeverAnsweredEndsAtDialTimeout shows the transport
// dials with it.
func TestOwnDialerIsBoundedByDialTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		set, want time.Duration
	}{
		{"default", 0, blob.DefaultDialTimeout},
		{"configured", 250 * time.Millisecond, 250 * time.Millisecond},
	} {
		c := newTestClient(t, "http://127.0.0.1:1", blob.Config{DialTimeout: tc.set})
		if got := blob.DialerForTest(c).Timeout; got != tc.want {
			t.Errorf("%s: the own transport's dialer has Timeout %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestIdlePoolKeepsAConnectionPerConcurrentRequest pins the idle pool's size:
// after sixteen concurrent requests, sixteen more concurrent requests reuse
// those connections and the server accepts no new one.
func TestIdlePoolKeepsAConnectionPerConcurrentRequest(t *testing.T) {
	t.Parallel()
	const wave = 16
	var (
		accepted atomic.Int32
		mu       sync.Mutex
		arrived  int
	)
	waves := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrived++
		n := arrived
		mu.Unlock()
		gate := waves[min((n-1)/wave, 1)]
		if n%wave == 0 {
			close(gate) // every request of this wave holds a connection now
		}
		select {
		case <-gate:
		case <-time.After(arrivalWait):
			http.Error(w, "the wave never filled", http.StatusInternalServerError)
			return
		}
		w.Header().Set("ETag", `"e1"`)
		_, _ = io.WriteString(w, "v1")
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			accepted.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, blob.Config{RetryPause: shortPause})

	// The transport puts a connection back into the pool after the caller has
	// its body; the second wave starts once all sixteen are back (or refused).
	var returned atomic.Int32
	allReturned := make(chan struct{})
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		PutIdleConn: func(error) {
			if returned.Add(1) == wave {
				close(allReturned)
			}
		},
	})
	runWave := func(which int) {
		errs := make([]error, wave)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				data, _, err := c.Get(ctx, "k")
				if err == nil && string(data) != "v1" {
					err = fmt.Errorf("data %q", data)
				}
				errs[i] = err
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("wave %d, request %d: %v", which, i+1, err)
			}
		}
	}

	runWave(1)
	if got := accepted.Load(); got != wave {
		t.Fatalf("the first wave of %d concurrent requests opened %d connections, want %d", wave, got, wave)
	}
	select {
	case <-allReturned:
	case <-time.After(arrivalWait):
		t.Fatalf("%d of %d connections came back to the transport", returned.Load(), wave)
	}
	runWave(2)
	if got := accepted.Load(); got != wave {
		t.Errorf("after a second wave of %d concurrent requests the server accepted %d connections in all, want %d: the idle pool must keep one per concurrent request", wave, got, wave)
	}
}
