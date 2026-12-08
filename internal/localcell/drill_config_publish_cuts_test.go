//go:build linux || windows

package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"testing"
)

func drillPublishWasCancelled(err error) bool {
	cut, typed := err.(drillCopyError)
	return typed && cut.reason == "cancelled" && errors.Is(err, context.Canceled)
}

func testDrillPublishCancelledStep(t *testing.T) {
	r, _ := drillPublishFixture(t)
	before := checkpointTreeState(t, r.c)
	step, cancel := context.WithCancel(r.ctx)
	cancel()
	drillAssert(t, errors.Is(step.Err(), context.Canceled), "entry cut fixture did not cancel the step before entry")
	h, err := r.c.prepareDrillStartupLocked(step, r.lock, drillSequenceID, r.id, r.operation, r.allowance)
	if h != nil {
		_ = h.close()
	}
	drillAssert(t, h == nil && drillPublishWasCancelled(err), "production entry ignored the cancelled step")
	drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "cancelled production entry changed the cell tree")
}

func testDrillPublishCutInFirstRootSync(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	syncs, renames := 0, 0
	drillRootSync = func(*os.Root) error {
		syncs++
		if syncs == 1 {
			cancel()
		}
		return nil
	}
	drillConfigRenameFault = func(*os.Root) error { renames++; return nil }
	err := r.c.publishDrillConfig(operation, s, testRenderDrillProfile(t))
	drillAssert(t, syncs == 1 && operation.Err() == context.Canceled, "root sync cut fixture did not cancel inside its first sync")
	drillAssert(t, renames == 0, "first root sync cut reached the rename seam")
	drillAssert(t, drillPublishWasCancelled(err), "first root sync cut lost the typed cancellation")
	drillAssert(t, drillPublishPendingOnly(root), "first root sync cut did not retain only the pending main")
}

func testDrillPublishCutInRename(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	renames := 0
	drillConfigRenameFault = func(*os.Root) error {
		renames++
		cancel()
		return nil
	}
	err := r.c.publishDrillConfig(operation, s, testRenderDrillProfile(t))
	drillAssert(t, renames == 1 && operation.Err() == context.Canceled, "rename cut fixture did not cancel inside the rename seam")
	drillAssert(t, drillPublishWasCancelled(err), "rename seam cut lost the typed cancellation")
	drillAssert(t, drillPublishPendingOnly(root), "rename seam cut let the pending file move")
}

func testDrillPublishCutEachWrite(t *testing.T) {
	for _, row := range []struct {
		name, failure, cutFailure string
		write                     int
	}{
		{"ident", "ident write cut reached its sync", "ident write cut lost the typed cancellation", 2},
		{"pending", "pending write cut reached its sync", "pending write cut lost the typed cancellation", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillPublishFixture(t)
			s := drillPublishAdmitted(t, r)
			operation, cancel := context.WithCancel(r.ctx)
			t.Cleanup(cancel)
			var cutWriter *os.File
			writes, syncs, cutSyncs := 0, 0, 0
			drillConfigWrite = func(f *os.File, data []byte) (int, error) {
				writes++
				n, err := f.Write(data)
				if writes == row.write {
					drillAssert(t, n == len(data) && err == nil, "per-file cut fixture did not finish the selected write")
					cutWriter = f
					cancel()
				}
				return n, err
			}
			drillConfigSync = func(f *os.File) error {
				syncs++
				if f == cutWriter {
					cutSyncs++
				}
				return f.Sync()
			}
			err := r.c.publishDrillConfig(operation, s, testRenderDrillProfile(t))
			drillAssert(t, writes == row.write && cutWriter != nil && operation.Err() == context.Canceled,
				"per-file cut fixture did not reach the selected write and cancel")
			drillAssert(t, syncs == row.write-1 && cutSyncs == 0, row.failure)
			drillAssert(t, drillPublishWasCancelled(err), row.cutFailure)
		})
	}
}

func testDrillPublishSeamRoots(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	drill, drillErr := root.Stat(".")
	recovery, recoveryErr := s.recovery.Stat(".")
	clone, cloneErr := s.clone.Stat(".")
	drillAssert(t, drillErr == nil && recoveryErr == nil && cloneErr == nil &&
		!os.SameFile(drill, recovery) && !os.SameFile(drill, clone),
		"seam root fixture did not hold distinct drill, recovery and clone directories")
	type call struct {
		seam string
		dir  os.FileInfo
	}
	var calls []call
	record := func(seam string, dir *os.Root) {
		info, err := dir.Stat(".")
		drillAssert(t, err == nil, "seam root fixture could not stat a received directory")
		calls = append(calls, call{seam, info})
	}
	syncRoot := drillRootSync
	drillRootSync = func(dir *os.Root) error { record("sync", dir); return syncRoot(dir) }
	drillConfigRenameFault = func(dir *os.Root) error { record("rename", dir); return nil }
	drillConfigReopenFault = func(dir *os.Root) error { record("reopen", dir); return nil }
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, err == nil, "seam root fixture could not complete publication")
	want := [...]string{"sync", "rename", "reopen", "sync"}
	drillAssert(t, len(calls) == len(want), "publication did not call all four directory seams")
	for i, got := range calls {
		drillAssert(t, got.seam == want[i], "publication called directory seams out of order")
		if !os.SameFile(got.dir, drill) || os.SameFile(got.dir, recovery) || os.SameFile(got.dir, clone) {
			t.Fatalf("publication seam received a root other than the drill at call %d (%s)", i+1, got.seam)
		}
	}
}
