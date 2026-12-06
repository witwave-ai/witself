//go:build linux || windows

package localcell

import (
	"maps"
	"os"
	"testing"
	"time"
)

func TestDrillCopyAdmissionSourceObserver(t *testing.T) {
	r := drillCopyAdmissionStart(t)
	var before map[string]retainedEntry
	calls, steps := 0, 0
	r.c.checkpointTest = &checkpointOperations{
		now: func() time.Time { steps++; return time.Now() },
		beforeStep: func(stage, _ string) {
			if stage == "copy_source" {
				calls++
				root, err := os.OpenRoot(r.c.recoveryDir())
				drillAssert(t, err == nil, "admission fixture could not open observer parent")
				moveErr, closeErr := root.Rename(r.id, r.id+"-aside"), root.Close()
				drillAssert(t, moveErr == nil && closeErr == nil, "admission fixture could not move unopened source")
				before = checkpointTreeState(t, r.c)
			}
		},
	}
	descriptors := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
	state, err := r.admit()
	drillCopyAdmissionClose(t, state)

	drillAssert(t, calls == 1, "admission did not announce one source open")
	drillAssert(t, steps == 0, "admission source observer ran after the source root opened")
	drillCopyAdmissionRefused(t, err, "source_unverified")
	drillAssert(t, state == nil, "admission refusal returned held state")
	drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "admission changed the recovery tree")
	drillAssert(t, descriptors == drillCopyAdmissionDescriptors(t, r.c.cfg.Root, false), "admission left a descriptor open")
}
