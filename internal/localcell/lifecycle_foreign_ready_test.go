package localcell_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

// Two cells that start at one time can choose the same free port. Here the
// second cell takes the port while the first one's program is alive and has not
// bound it yet, so the first start's question about readiness is answered by the
// other cell's program. The first program is let go only when that answer has
// been used: either the wait asked again (the answer was refused), or the step
// returned (it was accepted, and the first program then ends unseen).
func testForeignReadyAnswer(t *testing.T, binaries localcell.Binaries, component string) {
	var peer *localcell.Cell
	var root, peerRoot string
	launched, released := false, make(chan bool, 1)
	cell, root := disposableCell(t, binaries, func(operation, step string) error {
		switch {
		case operation == "start" && step == component:
			launched = true
			if err := peer.Start(t.Context()); err != nil {
				return errors.New("the other cell did not start on the shared port")
			}
			writeLostPortMarker(t, peerRoot, "fixture-note-ready-"+component, "")
			go func() { released <- releaseAfterSecondAnswer(t.Context(), root, peerRoot, component) }()
		case operation == "start" && step == component+"_ready" && !foreignReadyMarker(root, "fixture-release-bind-"+component):
			// Only an accepted foreign answer comes here. Let the program meet its
			// occupied port, and wait for its end, so that the row does not depend on time.
			process := lostPortProcessRecord(t, root, component)
			writeLostPortMarker(t, root, "fixture-release-bind-"+component, "")
			for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				if alive, err := localcell.RecordAliveForTest(process); err == nil && !alive {
					return nil
				}
			}
			return errors.New("the first program did not end on its occupied port")
		}
		return nil
	})
	if err := cell.Install(t.Context(), localcell.InstallOptions{}); err != nil {
		t.Fatalf("foreign answer fixture install failed: %v", err)
	}
	before := lostPortManifest(t, cell).Ports
	peer, peerRoot = installedForeignPeer(t, binaries, before, component)
	writeLostPortMarker(t, root, "fixture-hold-bind-"+component, "")

	if err := cell.Start(t.Context()); err != nil {
		t.Fatalf("a start did not recover from another cell's program on its port: %v", err)
	}
	after := assertReady(t, cell).Ports
	if !launched || !<-released {
		t.Fatal("the other cell's program was not asked twice before the first program was let go")
	}
	assertReady(t, peer)
	assertOnlyComponentPortsChanged(t, before, after, component)
	assertFixtureLaunches(t, root, component, 2)
	assertFixtureLaunches(t, peerRoot, component, 1)
	assertPortRecoveryCauses(t, root, component, true)
	assertFixtureBindLog(t, root, component, 1)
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

// releaseAfterSecondAnswer reports whether the wait asked again after its first
// foreign answer, and then lets the first cell's program go on to its port.
func releaseAfterSecondAnswer(ctx context.Context, root, peerRoot, component string) bool {
	for ; ctx.Err() == nil; time.Sleep(5 * time.Millisecond) {
		if foreignReadyMarker(root, "fixture-release-bind-"+component) {
			return false
		}
		if foreignReadyMarker(peerRoot, fmt.Sprintf("fixture-ready-answer-%s-2", component)) {
			return lifecycleWriteFile(filepath.Join(root, "fixture-release-bind-"+component), nil) == nil
		}
	}
	return false
}

func foreignReadyMarker(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}
