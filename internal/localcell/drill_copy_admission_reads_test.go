//go:build linux || windows

package localcell

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDrillCopyAdmissionReadSteps(t *testing.T) {
	r := drillCopyAdmissionStart(t)
	before := checkpointTreeState(t, r.c)
	steps := r.atRetry(0, func() {})
	descriptors := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
	state, err := r.admit()
	drillCopyAdmissionClose(t, state)

	drillAssert(t, err == nil, "admission refused valid input")
	drillAssert(t, state != nil, "admission lost valid held state")
	drillAssert(t, steps() == r.retrySteps(), "admission started a different number of retry steps")
	drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "admission changed the recovery tree")
	drillAssert(t, descriptors == drillCopyAdmissionDescriptors(t, r.c.cfg.Root, false), "admission left a descriptor open")
}

type drillCopyAdmissionInventoryContext struct {
	context.Context
	t      *testing.T
	cancel context.CancelFunc
	file   *os.File
	cut    int64
}

func (c *drillCopyAdmissionInventoryContext) offset() int64 {
	c.t.Helper()
	offset, err := c.file.Seek(0, io.SeekCurrent)
	drillAssert(c.t, err == nil, "admission fixture could not observe inventory offset")
	return offset
}

func (c *drillCopyAdmissionInventoryContext) Err() error {
	if c.file != nil && c.cut == 0 {
		// At the first read that follows a successful read, end the operation
		// before that next read can advance the file.
		if c.cut = c.offset(); c.cut > 0 {
			c.cancel()
		}
	}
	return c.Context.Err()
}

func TestDrillCopyAdmissionInventoryCut(t *testing.T) {
	r := drillCopyAdmissionStart(t)
	data, err := json.Marshal(r.inventory)
	drillAssert(t, err == nil, "admission fixture could not encode inventory")
	data = append(data, strings.Repeat(" ", 160<<10)...)
	r.write(checkpointInventoryName, data)
	r.seal()
	before := checkpointTreeState(t, r.c)

	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	cut := drillCopyAdmissionInventoryContext{Context: ctx, t: t, cancel: cancel}
	var after int64
	read := func(name string, consume func(*os.File) error) error {
		f, err := os.Open(filepath.Join(r.dir, name))
		drillAssert(t, err == nil, "admission fixture could not open control document")
		defer func() { drillAssert(t, f.Close() == nil, "admission fixture could not close control document") }()
		if name != checkpointInventoryName {
			return consume(f)
		}
		cut.file = f
		err = consume(f)
		after = cut.offset()
		cut.file = nil
		return err
	}

	descriptors := drillCopyAdmissionDescriptors(t, r.c.cfg.Root, true)
	_, inventory, err := verifyCheckpointDocumentsFrom(&cut, r.id, read)
	drillAssert(t, cut.cut > 0 && cut.cut < int64(len(data)) && after == cut.cut, "admission inventory did not stop at the next read")
	drillAssert(t, err == (checkpointVerifyError{reason: checkpointVerifyCancelled}), "admission inventory read lost operation cancellation")
	drillAssert(t, len(inventory.Entries) == 0, "admission inventory read returned decoded entries")
	drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "admission inventory read changed the recovery tree")
	drillAssert(t, descriptors == drillCopyAdmissionDescriptors(t, r.c.cfg.Root, false), "admission inventory read left a descriptor open")
}
