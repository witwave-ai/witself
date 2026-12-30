package localcell_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptrace"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

// foreignReadyLimit bounds everything that a row waits for: both starts, the
// held program and its end. No goroutine of the row waits beside them.
const foreignReadyLimit = 3 * time.Minute

// Two cells that start at one time can choose the same free port. Here the
// second cell takes the port while the first one's program is alive and has not
// bound it yet, so the first start's question about readiness is answered by the
// other cell's program. The first program is let go only when that answer has
// been used: either the wait refused it and asks again, or the step returned (it
// was accepted, and the first program then ends unseen).
func testForeignReadyAnswer(t *testing.T, binaries localcell.Binaries, component string) {
	ctx, cancel := context.WithTimeout(t.Context(), foreignReadyLimit)
	defer cancel()
	limit, _ := ctx.Deadline()
	var peer *localcell.Cell
	var root, peerRoot string
	var answers *foreignReadyAnswers
	launched := false
	cell, root := disposableCell(t, binaries, func(operation, step string) error {
		switch {
		case operation == "start" && step == component:
			launched = true
			if err := peer.Start(ctx); err != nil {
				return errors.New("the other cell did not start on the shared port")
			}
		case operation == "start" && step == component+"_ready" && !answers.refused():
			// Only an accepted foreign answer comes here. Let the program meet its
			// occupied port, and wait for its end, so that the row does not depend on time.
			process := lostPortProcessRecord(t, root, component)
			writeLostPortMarker(t, root, "fixture-release-bind-"+component, "")
			for ; ctx.Err() == nil; time.Sleep(5 * time.Millisecond) {
				if alive, err := localcell.RecordAliveForTest(process); err == nil && !alive {
					return nil
				}
			}
			return errors.New("the first program did not end on its occupied port")
		}
		return nil
	})
	if err := cell.Install(ctx, localcell.InstallOptions{}); err != nil {
		t.Fatalf("foreign answer fixture install failed: %v", err)
	}
	before := lostPortManifest(t, cell).Ports
	peer, peerRoot = installedForeignPeer(t, binaries, before, component)
	shared := before.ServerHealth
	if component == "worker" {
		shared = before.WorkerHealth
	}
	answers = &foreignReadyAnswers{address: "127.0.0.1:" + strconv.Itoa(shared), stop: cancel, release: func() error {
		return lifecycleWriteFile(filepath.Join(root, "fixture-release-bind-"+component), nil)
	}}
	writeLostPortMarker(t, root, "fixture-hold-bind-"+component, strconv.FormatInt(limit.UnixMilli(), 10))

	err := cell.Start(answers.observe(ctx))
	if answers.failure() != nil {
		t.Fatal("cannot let the first program go on to its port")
	}
	if err != nil {
		t.Fatalf("a start did not recover from another cell's program on its port: %v", err)
	}
	after := assertReady(t, cell).Ports
	if !launched || !answers.refused() {
		t.Fatal("the start did not refuse the answer of the other cell's program")
	}
	assertReady(t, peer)
	assertOnlyComponentPortsChanged(t, before, after, component)
	assertFixtureLaunches(t, root, component, 2)
	assertFixtureLaunches(t, peerRoot, component, 1)
	assertPortRecoveryCauses(t, root, component, true)
	assertFixtureBindLog(t, root, component, 1)
}

// foreignReadyAnswers follows the first start's own HTTP client at the shared
// port. The client asks one question after the other and gives up on one after a
// second. So when it asks again well inside that second, after the first byte of
// an answer, it has read that answer, always a 200, and has refused it.
type foreignReadyAnswers struct {
	address string
	release func() error
	stop    context.CancelFunc // ends the start when the release fails

	mu       sync.Mutex
	asked    time.Time
	answered bool
	released bool
	err      error
}

func (f *foreignReadyAnswers) observe(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: f.ask, GotFirstResponseByte: f.answer})
}

// ask runs in the client before its next question leaves. The release is
// therefore complete, or its failure noted, before the start goes on.
func (f *foreignReadyAnswers) ask(address string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if address != f.address || f.released || f.err != nil {
		return
	}
	if f.answered && time.Since(f.asked) < 500*time.Millisecond {
		if f.err = f.release(); f.err != nil {
			f.stop()
		}
		f.released = f.err == nil
	}
	f.asked, f.answered = time.Now(), false
}

func (f *foreignReadyAnswers) answer() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered = true
}

func (f *foreignReadyAnswers) refused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.released
}

func (f *foreignReadyAnswers) failure() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// installedForeignPeer installs a second cell whose saved health port of the
// component is the first cell's. All its other ports differ from the first cell's.
func installedForeignPeer(t *testing.T, binaries localcell.Binaries, taken localcell.Ports, component string) (*localcell.Cell, string) {
	t.Helper()
	var held []interface{ Close() error }
	for _, port := range []int{taken.Postgres, taken.ServerAPI, taken.ServerHealth, taken.ServerMetrics, taken.WorkerHealth, taken.WorkerMetrics} {
		held = append(held, occupyLifecyclePort(t, port))
	}
	peer, root := installedLostPortCell(t, binaries)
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
