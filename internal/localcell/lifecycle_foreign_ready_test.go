package localcell_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

// foreignReadyLimit bounds everything that a row waits for: both starts, the
// held program and the relay connections.
const foreignReadyLimit = 3 * time.Minute

// The first program holds before binding. The peer starts on the same health
// port, through a relay that sees the response to the first start itself.
func testForeignReadyAnswer(t *testing.T, binaries, peerBinaries localcell.Binaries, component string) {
	ctx, cancel := context.WithTimeout(t.Context(), foreignReadyLimit)
	defer cancel()
	limit, _ := ctx.Deadline()
	var peer *localcell.Cell
	var root, peerRoot string
	var answers *foreignReadyAnswers
	accepted := false
	cell, root := disposableCell(t, binaries, func(operation, step string) error {
		switch {
		case operation == "start" && step == component:
			if err := peer.Start(ctx); err != nil {
				return errors.New("the other cell did not start on the shared port")
			}
			if foreignReadyPort(lostPortManifest(t, peer).Ports, component) != answers.port {
				t.Fatal("the other cell moved off the shared health port")
			}
			answers.peerPID = strconv.Itoa(lostPortProcessRecord(t, peerRoot, component).PID)
		case operation == "start" && step == component+"_ready" && !answers.released:
			accepted = true
			return errors.New("the start accepted a foreign readiness answer")
		}
		return nil
	})
	if err := cell.Install(ctx, localcell.InstallOptions{}); err != nil {
		t.Fatalf("foreign answer fixture install failed: %v", err)
	}
	before := lostPortManifest(t, cell).Ports
	shared := foreignReadyPort(before, component)
	answers = &foreignReadyAnswers{
		port: shared, address: net.JoinHostPort("127.0.0.1", strconv.Itoa(shared)),
		replies: make(map[string]*foreignReadyReply),
	}
	peer, peerRoot = installedForeignPeer(t, peerBinaries, before, component, answers)
	writeLostPortMarker(t, root, "fixture-hold-bind-"+component, strconv.FormatInt(limit.UnixMilli(), 10))

	err := cell.Start(answers.observe(ctx, func() error {
		err := lifecycleWriteFile(filepath.Join(root, "fixture-release-bind-"+component), nil)
		if err != nil {
			cancel()
		}
		return err
	}))
	if accepted {
		t.Fatal("the start accepted a foreign readiness answer")
	}
	if answers.releaseErr != nil {
		t.Fatal("cannot let the first program go on to its port")
	}
	if err != nil {
		t.Fatalf("a start did not recover from another cell's program on its port: %v", err)
	}
	if !answers.released {
		t.Fatal("the start did not refuse the complete answer of the other cell's program")
	}
	after := assertReady(t, cell).Ports
	assertReady(t, peer)
	assertOnlyComponentPortsChanged(t, before, after, component)
	assertFixtureLaunches(t, root, component, 2)
	assertFixtureLaunches(t, peerRoot, component, 1)
	assertPortRecoveryCauses(t, root, component, true)
	assertFixtureBindLog(t, root, component, 1)
}

func foreignReadyPort(ports localcell.Ports, component string) int {
	if component == "worker" {
		return ports.WorkerHealth
	}
	return ports.ServerHealth
}

type foreignReadyAnswers struct {
	port    int
	address string
	peerPID string

	mu      sync.Mutex
	replies map[string]*foreignReadyReply

	// Only the start's synchronous GetConn and GotConn callbacks use these.
	previous   *foreignReadyReply
	released   bool
	releaseErr error
}

type foreignReadyReply struct {
	done chan struct{}
	pid  string // published by closing done after forwarding a complete 200
}

func (f *foreignReadyAnswers) observe(ctx context.Context, release func() error) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(address string) {
			if address != f.address || f.released || f.previous == nil {
				return
			}
			// A new request proves refusal. A reply still in flight at this
			// point cannot count, even if its last byte arrives later.
			select {
			case <-f.previous.done:
				if f.previous.pid != "" && f.previous.pid == f.peerPID {
					f.releaseErr = release()
					f.released = f.releaseErr == nil
				}
			default:
			}
			f.previous = nil
		},
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn.RemoteAddr().String() == f.address && !f.released {
				f.previous = f.reply(info.Conn.LocalAddr().String())
			}
		},
	})
}

func (f *foreignReadyAnswers) reply(address string) *foreignReadyReply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replies[address] == nil {
		f.replies[address] = &foreignReadyReply{done: make(chan struct{})}
	}
	return f.replies[address]
}

func (f *foreignReadyAnswers) listen(t *testing.T, backend string) error {
	t.Helper()
	listener, err := net.Listen("tcp4", f.address)
	if err != nil {
		return errors.New("cannot listen at the other cell's shared health port")
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-stopped
	})
	go func() {
		defer close(stopped)
		var connections sync.WaitGroup
		defer connections.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			reply := f.reply(conn.RemoteAddr().String())
			connections.Go(func() {
				defer close(reply.done)
				defer func() { _ = conn.Close() }()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				reply.pid = relayForeignReadyReply(ctx, conn, backend)
				f.mu.Lock()
				delete(f.replies, conn.RemoteAddr().String())
				f.mu.Unlock()
			})
		}
	}()
	return nil
}

// Parse the same bytes delivered to the start's client. The whole response,
// including its body framing, must finish while this exchange is still active.
func relayForeignReadyReply(ctx context.Context, front net.Conn, backend string) string {
	request, err := http.ReadRequest(bufio.NewReader(front))
	if err != nil {
		return ""
	}
	defer func() { _ = request.Body.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A client that abandons this exchange also stops the upstream read.
	go func() {
		_, _ = io.Copy(io.Discard, front)
		cancel()
	}()
	upstream, err := (&net.Dialer{}).DialContext(ctx, "tcp4", backend)
	if err != nil {
		return ""
	}
	defer func() { _ = upstream.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stop()
	if request.Write(upstream) != nil {
		return ""
	}
	response, err := http.ReadResponse(bufio.NewReader(io.TeeReader(upstream, front)), request)
	if err != nil {
		return ""
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.Copy(io.Discard, response.Body); err != nil || response.StatusCode != http.StatusOK || request.URL.Path != "/readyz" {
		return ""
	}
	pids := response.Header.Values("X-Witself-Process-ID")
	if len(pids) == 1 {
		return pids[0]
	}
	return ""
}

// installedForeignPeer installs a second cell whose saved health port of the
// component is the first cell's. All its other ports differ from the first cell's.
func installedForeignPeer(t *testing.T, binaries localcell.Binaries, taken localcell.Ports, component string, answers *foreignReadyAnswers) (*localcell.Cell, string) {
	t.Helper()
	var held []interface{ Close() error }
	for _, port := range []int{taken.Postgres, taken.ServerAPI, taken.ServerHealth, taken.ServerMetrics, taken.WorkerHealth, taken.WorkerMetrics} {
		held = append(held, occupyLifecyclePort(t, port))
	}
	backend := occupyLifecyclePort(t, 0)
	backendAddress := backend.Addr().String()
	var peer *localcell.Cell
	peer, root := disposableCell(t, binaries, func(operation, step string) error {
		if operation == "start" && step == component &&
			foreignReadyPort(lostPortManifest(t, peer).Ports, component) == answers.port {
			return answers.listen(t, backendAddress)
		}
		return nil
	})
	if err := peer.Install(t.Context(), localcell.InstallOptions{}); err != nil {
		t.Fatal("cannot install the other cell")
	}
	writeLostPortMarker(t, root, "fixture-health-relay-"+component, answers.address+"="+backendAddress)
	_ = backend.Close()
	for _, listener := range held {
		_ = listener.Close()
	}
	manifest := lostPortManifest(t, peer)
	if component == "server" {
		manifest.Ports.ServerHealth = taken.ServerHealth
	} else {
		manifest.Ports.WorkerHealth = taken.WorkerHealth
	}
	data, err := json.Marshal(manifest)
	if err != nil || lifecycleWriteFile(filepath.Join(root, "manifest.json"), data) != nil {
		t.Fatal("cannot give the other cell the shared port")
	}
	return peer, root
}

// Each adverse exchange must leave the held-program release untouched even
// when a fresh probe follows it. A subsequent complete 200 must still qualify.
func TestForeignReadyRelay(t *testing.T) {
	const peerPID = "456"
	for _, row := range []struct {
		name   string
		prefix string
		delay  time.Duration
		status int
	}{
		{name: "client_deadline", prefix: "H", delay: 800 * time.Millisecond},
		{name: "service_unavailable", status: http.StatusServiceUnavailable},
		{name: "first_byte_only", prefix: "H"},
		{name: "truncated_body", prefix: "HTTP/1.1 200 OK\r\nX-Witself-Process-ID: " + peerPID + "\r\nContent-Length: 4\r\n\r\nx", status: http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					if row.prefix != "" {
						conn, buffered, err := http.NewResponseController(w).Hijack()
						if err != nil {
							return
						}
						defer func() { _ = conn.Close() }()
						if _, err := buffered.WriteString(row.prefix); err != nil || buffered.Flush() != nil {
							return
						}
						if row.delay != 0 {
							_, _ = io.Copy(io.Discard, conn) // hold this prefix until the client's deadline
						}
						return
					}
					w.Header().Set("X-Witself-Process-ID", peerPID)
					w.WriteHeader(row.status)
					return
				}
				w.Header().Set("X-Witself-Process-ID", peerPID)
				_, _ = io.WriteString(w, "ready")
			}))
			t.Cleanup(server.Close)

			reservation := occupyLifecyclePort(t, 0)
			address := reservation.Addr().String()
			_ = reservation.Close()
			answers := foreignReadyAnswers{address: address, peerPID: peerPID, replies: make(map[string]*foreignReadyReply)}
			if err := answers.listen(t, server.Listener.Addr().String()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			ctx = answers.observe(ctx, func() error { return nil })
			var firstByte atomic.Bool
			first := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				GetConn:              func(string) { time.Sleep(row.delay) },
				GotFirstResponseByte: func() { firstByte.Store(true) },
			})
			// Long enough for the first byte on a loaded machine after the delay.
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 4 * time.Second}
			defer client.CloseIdleConnections()
			probe := func(ctx context.Context) (int, error) {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/readyz", nil)
				if err != nil {
					t.Fatal("cannot construct readiness probe")
				}
				response, err := client.Do(req)
				if err != nil {
					return 0, err
				}
				defer func() { _ = response.Body.Close() }()
				_, err = io.Copy(io.Discard, response.Body)
				return response.StatusCode, err
			}
			status, err := probe(first)
			if !firstByte.Load() || status != row.status || (err != nil) != (row.prefix != "") {
				t.Fatal("the client did not receive the planned adverse response")
			}
			if row.delay != 0 {
				var timedOut interface{ Timeout() bool }
				if !errors.As(err, &timedOut) || !timedOut.Timeout() {
					t.Fatal("the adverse response did not reach the client's deadline")
				}
			}
			settle := func() {
				t.Helper()
				if answers.previous == nil {
					t.Fatal("the start's probe was not associated with the relay connection")
				}
				select {
				case <-answers.previous.done:
				case <-ctx.Done():
					t.Fatal("the relay did not settle the client's exchange")
				}
			}
			settle()
			if status, err := probe(ctx); err != nil || status != http.StatusOK {
				t.Fatal("a complete 200 did not reach the client after the adverse response")
			}
			if answers.released {
				t.Fatal("the adverse response released the held program")
			}
			// Let the relay finish parsing the good response before simulating
			// its refusal. The first probe after it has to release the program.
			settle()
			_, _ = probe(ctx)
			if !answers.released {
				t.Fatal("a complete peer 200 followed by a retry did not release the held program")
			}
		})
	}
}
