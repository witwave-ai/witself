//go:build linux || windows

package localcell

import (
	"errors"
	"os"
	"testing"
)

func drillPublishMoveCell(t *testing.T, c *Cell, dest string) {
	t.Helper()
	drillAssert(t, os.Rename(c.cfg.Root, dest) == nil, "publication bounds fixture could not move the cell")
	c.cfg.Root = dest
}

func drillPublishAdmitted(t *testing.T, r *drillReserveRun) *drillCopyState {
	t.Helper()
	s, err := drillStartupAdmit(r.ctx, r, r.lock)
	drillAssert(t, err == nil && s != nil, "publication fault fixture could not admit the verified clone")
	t.Cleanup(func() { _ = s.close() })
	return s
}

func drillPublishCloseFixture(t *testing.T, listenerFails bool) (*drillStartupHandoff, *drillCountingListener) {
	t.Helper()
	r, _ := drillPublishFixture(t)
	listener := drillFixtureListener(65535)
	listener.fail = listenerFails
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, err == nil && h != nil && h.state != nil && h.guard != nil && h.guard.listener == listener &&
		listener.closes == 0, "handoff faults fixture has no live handoff")
	return h, listener
}

func testDrillPublishReleasedListener(t *testing.T) {
	h, listener := drillPublishCloseFixture(t, false)
	record := h.state.recordFile
	drillAssert(t, record != nil && h.guard.release() == nil && h.guard.listener == nil && listener.closes == 1,
		"released-listener fixture did not release the guard exactly once")
	drillAssert(t, h.close() == nil, "closing a handoff with a released listener returned an error")
	drillAssert(t, errors.Is(record.Close(), os.ErrClosed), "released-listener handoff kept its record handle open")
	drillAssert(t, listener.closes == 1, "released-listener handoff closed its listener again")
}

func testDrillPublishClosePriority(t *testing.T) {
	t.Run("state_only", func(t *testing.T) {
		h, listener := drillPublishCloseFixture(t, false)
		drillAssert(t, h.state.recordFile.Close() == nil, "state-only fixture could not close the retained record")
		assertDrillRefusal(t, h.close(), "profile_io", "clean listener close masked the state close failure")
		drillAssert(t, listener.closes == 1, "state-only failure did not close the listener once")
	})
	t.Run("both", func(t *testing.T) {
		h, listener := drillPublishCloseFixture(t, true)
		drillAssert(t, h.state.recordFile.Close() == nil, "both-errors fixture could not close the retained record")
		err := h.close()
		drillAssert(t, errors.Is(err, drillStartupError{reason: "endpoint_unproved"}),
			"state close failure masked the listener close refusal")
		drillAssert(t, listener.closes == 1, "both-errors handoff did not close the listener once")
	})
}

func testDrillPublishClearsHandoff(t *testing.T) {
	h, listener := drillPublishCloseFixture(t, false)
	drillAssert(t, h.ctx != nil && h.lock != nil && len(h.profile.main) > 0 && len(h.profile.hba) > 0 &&
		h.profile.ident != nil && len(h.args) > 0, "handoff cleanup fixture was not populated")
	drillAssert(t, h.close() == nil, "populated handoff close failed")
	drillAssert(t, h.ctx == nil, "closed handoff retained its context")
	drillAssert(t, h.lock == nil, "closed handoff retained its lock")
	drillAssert(t, h.state == nil, "closed handoff retained its state")
	drillAssert(t, h.profile.main == nil && h.profile.hba == nil && h.profile.ident == nil,
		"closed handoff retained its profile")
	drillAssert(t, h.args == nil, "closed handoff retained its arguments")
	drillAssert(t, h.guard == nil, "closed handoff retained its guard")
	assertDrillRefusal(t, h.close(), "profile_io", "cleared handoff did not refuse a second close")
	drillAssert(t, listener.closes == 1, "cleared handoff closed its listener again")
}

func testDrillPublishFullCountError(t *testing.T) {
	r, _ := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	var writer *os.File
	var closed []*os.File
	fault := errors.New("fixture write reported a delayed failure")
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		if writer != nil {
			return f.Write(data)
		}
		writer = f
		n, err := f.Write(data)
		drillAssert(t, err == nil && n == len(data), "full-count fault fixture did not write every byte")
		return n, fault
	}
	drillConfigClose = func(f *os.File) error {
		closed = append(closed, f)
		return f.Close()
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, writer != nil, "full-count fault fixture did not reach a write")
	assertDrillRefusal(t, err, "profile_io", "publication accepted a full write count with an error")
	drillAssert(t, len(closed) == 1, "full-count error did not close exactly one staged handle")
	drillAssert(t, closed[0] == writer, "full-count error closed a different handle")
}

func testDrillPublishPrimaryReason(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	profile := testRenderDrillProfile(t)
	syncs, closes := 0, 0
	drillConfigSync = func(f *os.File) error {
		syncs++
		if syncs == 2 {
			drillAssert(t, root.Rename(drillLaunchIdent, "fixture.aside") == nil, "primary reason fixture could not move the staged writer")
			drillPublishPlant(t, root, drillLaunchIdent, profile.ident)
		}
		return f.Sync()
	}
	drillConfigClose = func(f *os.File) error {
		closes++
		drillAssert(t, f.Close() == nil, "primary reason fixture did not close its handle")
		return errors.New("fixture close rejected publication")
	}
	err := r.c.publishDrillConfig(r.ctx, s, profile)
	drillAssert(t, syncs == 2 && closes == 2, "primary reason fixture missed the stage replacement or close faults")
	assertDrillRefusal(t, err, "profile_rebound", "publisher close error replaced the primary rebound reason")
}

func testDrillPublishStagingWriterClose(t *testing.T) {
	r, _ := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	var writer *os.File
	var closed []*os.File
	syncs := 0
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		writer = f
		t.Cleanup(func() { _ = f.Close() })
		return f.Write(data)
	}
	drillConfigSync = func(f *os.File) error {
		syncs++
		drillAssert(t, f != nil && f == writer, "staging close fixture did not sync its writer")
		return errors.New("fixture stage sync failed")
	}
	drillConfigClose = func(f *os.File) error {
		closed = append(closed, f)
		return f.Close()
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, writer != nil && syncs == 1, "staging close fixture did not reach its first sync")
	assertDrillRefusal(t, err, "profile_io", "failed stage sync did not refuse publication")
	drillAssert(t, len(closed) == 1, "failed stage sync did not close exactly one handle")
	drillAssert(t, closed[0] == writer, "failed stage sync did not close the staged writer")
}

func testDrillPublishCreateRefusal(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	prior := []byte("existing stage")
	drillPublishPlant(t, root, drillLaunchHBA, prior)
	writes := 0
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		writes++
		return f.Write(data)
	}
	writer, err := r.c.stageDrillConfig(r.ctx, s, drillLaunchHBA, []byte("replacement stage"))
	if writer != nil {
		_ = writer.Close()
	}
	drillAssert(t, writes == 0, "failed exclusive create reached the write seam")
	drillAssert(t, writer == nil, "failed exclusive create returned an open stage")
	assertDrillRefusal(t, err, "profile_io", "exclusive create collision returned the wrong refusal")
	drillAssert(t, string(drillCopyFixtureBytes(t, root, drillLaunchHBA)) == string(prior),
		"exclusive create collision changed the existing file")
}
