//go:build linux

package localcell

import (
	"context"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
)

// Rows for cuts that arrive late: inside the reopen seam, after a name
// proof's last read, and on a step whose operation is still live. Each
// plants its state through the seams and inputs the publication already has.
func TestDrillPublishLateCuts(t *testing.T) {
	t.Run("reopen_seam", testDrillPublishCutInReopenSeam)
	t.Run("step_cut_footprint", testDrillPublishStepCutFootprint)
	t.Run("after_names", func(t *testing.T) {
		t.Run("before_rename", func(t *testing.T) {
			testDrillPublishCutAfterNames(t, 3, 0, "a directory sync ran after a cut that followed the first name proof")
		})
		t.Run("after_rename", func(t *testing.T) {
			testDrillPublishCutAfterNames(t, 5, 1, "a directory sync ran after a cut that followed the second name proof")
		})
	})
}

// A cut that arrives inside the reopen seam: the publisher must open no
// further handle, so its close seam sees exactly the three staged writers.
func testDrillPublishCutInReopenSeam(t *testing.T) {
	r, _ := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	writers := map[*os.File]bool{}
	var closed []*os.File
	reopens := 0
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		writers[f] = true
		return f.Write(data)
	}
	drillConfigClose = func(f *os.File) error {
		closed = append(closed, f)
		return f.Close()
	}
	drillConfigReopenFault = func(*os.Root) error {
		reopens++
		cancel()
		return nil
	}
	err := r.c.publishDrillConfig(operation, s, testRenderDrillProfile(t))
	drillAssert(t, reopens == 1 && len(writers) == 3, "reopen cut fixture did not reach the reopen seam once")
	drillAssert(t, drillPublishWasCancelled(err), "reopen seam cut lost the typed cancellation")
	for _, f := range closed {
		drillAssert(t, writers[f], "reopen seam cut opened the published file after the cut")
	}
	drillAssert(t, len(closed) == 3, "reopen seam cut did not close exactly the three staged writers")
}

// A cut step whose operation is live: the footprint refusal at the entry
// answers with its own reason, never with the step's cut.
func testDrillPublishStepCutFootprint(t *testing.T) {
	r, root := drillPublishFixture(t)
	short, cut := context.WithCancel(r.ctx)
	cut()
	step := withBindOperation(short, r.ctx)
	listener := drillFixtureListener(65535)
	calls := 0
	h, err := drillPublishPrepare(step, t, r, r.lock, func(context.Context) (net.Listener, error) {
		calls++
		drillPublishPlant(t, root, "fixture.extra", []byte("foreign entry"))
		return listener, nil
	})
	drillAssert(t, calls == 1 && h == nil && listener.closes == 1, "step cut footprint fixture did not refuse after one candidate")
	assertDrillRefusal(t, err, "target_exists", "a cut step replaced the footprint refusal of a live operation")
}

// drillPublishAfterProbe hands the operation's own state to the caller first
// and only then reports the call, so a cut it starts lands strictly after the
// observed read: the context is the entry's input, not a production seam.
type drillPublishAfterProbe struct {
	context.Context
	after func(string)
}

func (p drillPublishAfterProbe) Err() error {
	var pcs [24]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	var stack strings.Builder
	for frame, more := frames.Next(); ; frame, more = frames.Next() {
		if _, fn, found := strings.Cut(frame.Function, "/localcell."); found {
			stack.WriteString(fn)
			stack.WriteByte('|')
		}
		if !more {
			break
		}
	}
	err := p.Context.Err()
	p.after(stack.String())
	return err
}

// A cut that arrives after a name proof has read the context and before the
// check that follows the proof: no directory sync may run after it.
func testDrillPublishCutAfterNames(t *testing.T, after, wantSyncs int, failure string) {
	r, _ := drillPublishFixture(t)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	proofs, syncs := 0, 0
	step := drillPublishAfterProbe{operation, func(stack string) {
		if strings.HasPrefix(stack, "drillCopySameName|drillProfileNamesMatch|(*Cell).publishDrillConfig|") {
			proofs++
			if proofs == after {
				cancel()
			}
		}
	}}
	rootSync := drillRootSync
	drillRootSync = func(dir *os.Root) error {
		syncs++
		return rootSync(dir)
	}
	listener := drillFixtureListener(65535)
	h, err := drillPublishPrepare(step, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, proofs == after && h == nil && listener.closes == 1, "name proof cut fixture did not cut once after the proof")
	drillAssert(t, drillPublishWasCancelled(err), "name proof cut lost the typed cancellation")
	drillAssert(t, syncs == wantSyncs, failure)
}
