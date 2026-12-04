package blob_test

import (
	"context"
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/blob"
)

// dialBlackHole returns a loopback address whose dials are never answered: a
// listening socket with a backlog of zero whose accept queue is full. Linux
// queues one completed connection on it and, while that one waits to be
// accepted, drops every later SYN, so a dial hears nothing until it gives up.
// The black hole is proved before it is returned: a dial to it must time out.
// The file is Linux-only because other systems answer such a dial (Windows
// refuses it); TestOwnDialerIsBoundedByDialTimeout pins the dialer on every
// platform.
func dialBlackHole(t *testing.T) string {
	t.Helper()
	const probe = 200 * time.Millisecond
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatalf("listen: %v", err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("getsockname: %v", err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
	for filled := 0; ; filled++ {
		conn, err := net.DialTimeout("tcp", addr, probe)
		if err != nil {
			if !isTimeout(err) {
				t.Fatalf("filling the accept queue: %v", err)
			}
			return addr // unanswered: the queue is full
		}
		t.Cleanup(func() { _ = conn.Close() })
		if filled == 8 {
			t.Fatalf("the accept queue took %d connections and still answers: no dial black hole", filled+1)
		}
	}
}

// TestDialThatIsNeverAnsweredEndsAtDialTimeout pins that the transport dials
// with the configured DialTimeout: a dial that is never answered ends after
// that bound, not after the longer attempt bound, and the request, known not
// to have been sent, is tried again, a write included.
func TestDialThatIsNeverAnsweredEndsAtDialTimeout(t *testing.T) {
	t.Parallel()
	const (
		dialBound    = 150 * time.Millisecond
		attemptBound = 2 * time.Second
		attempts     = 2
	)
	addr := dialBlackHole(t)
	cases := []struct {
		name string
		call func(context.Context, *blob.Client) error
	}{
		{"get", func(ctx context.Context, c *blob.Client) error { _, _, err := c.Get(ctx, "k"); return err }},
		{"put", func(ctx context.Context, c *blob.Client) error {
			_, err := c.Put(ctx, "k", payload, blob.Cond{IfNoneMatchAny: true})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, "http://"+addr, blob.Config{
				DialTimeout:    dialBound,
				AttemptTimeout: attemptBound,
				MaxAttempts:    attempts,
				RetryPause:     shortPause,
			})
			var n traceCounts
			start := time.Now()
			err := tc.call(callerContext(t, &n), c)
			took := time.Since(start)
			if errors.Is(err, blob.ErrAttemptTimeout) {
				t.Fatalf("%s ended at the attempt bound (%s) after %s: %v; want every attempt ended at the dial bound (%s)", tc.name, attemptBound, took, err, dialBound)
			}
			var opErr *net.OpError
			if !errors.As(err, &opErr) || opErr.Op != "dial" || !opErr.Timeout() {
				t.Fatalf("%s = %v after %s, want a dial that timed out at the dial bound (%s)", tc.name, err, took, dialBound)
			}
			if took >= attemptBound {
				t.Errorf("%s took %s, want less than one attempt bound (%s): every dial ends at the dial bound", tc.name, took, attemptBound)
			}
			if got, conns := n.getConn.Load(), n.gotConn.Load(); got != attempts || conns != 0 {
				t.Errorf("attempts %d, connections obtained %d; want %d and 0: a request known not to have been sent is tried again", got, conns, attempts)
			}
		})
	}
}
