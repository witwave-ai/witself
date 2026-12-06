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
	"time"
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
	drillCopyAdmissionCheckDescriptors(t, r.c.cfg.Root, descriptors, "admission left a descriptor open")
}

func TestDrillCopyAdmissionRetrySteps(t *testing.T) {
	r := drillCopyAdmissionStart(t)
	r.checkReadOnly(func() {
		run := func() int {
			var plants int
			stage := r.atRetry(2, func() { plants++ })
			state, err := r.admit()
			drillCopyAdmissionClose(t, state)
			drillAssert(t, err == nil && state != nil, "admission retry fixture did not admit")
			drillAssert(t, plants == 1, "admission retry planted more or less than once")
			return stage()
		}
		want := run()
		witness := filepath.Join(r.dir, checkpointWitnessName)
		spare := witness + ".spare"
		drillAssert(t, os.Rename(witness, spare) == nil, "admission retry fixture could not hold the witness aside")
		var refusals, sleeps int
		r.c.checkpointTest = &checkpointOperations{
			transient: func(error) bool {
				refusals++
				return refusals <= 2
			},
			sleep: func(context.Context, time.Duration) {
				sleeps++
				if sleeps == 2 {
					drillAssert(t, os.Rename(spare, witness) == nil, "admission retry fixture could not restore the witness")
				}
			},
		}
		got := run()
		drillAssert(t, refusals == 2 && sleeps == 2, "admission retry fixture did not refuse one step twice")
		drillAssert(t, got == want, "admission transient refusals advanced the retry stage")
	})
}

type drillCopyAdmissionInventoryContext struct {
	context.Context
	t                 *testing.T
	cancel            context.CancelFunc
	file              *os.File
	first, cutAt, cut int64
	rewind            bool
}

func (c *drillCopyAdmissionInventoryContext) offset() int64 {
	c.t.Helper()
	offset, err := c.file.Seek(0, io.SeekCurrent)
	drillAssert(c.t, err == nil, "admission fixture could not observe inventory offset")
	return offset
}

func (c *drillCopyAdmissionInventoryContext) Err() error {
	err := c.Context.Err()
	if c.file != nil && err == nil {
		offset := c.offset()
		if c.first < 0 {
			c.first = offset
		}
		if offset >= c.cutAt {
			c.cut = offset
			c.cancel()
			if !c.rewind {
				return c.Context.Err()
			}
			// Allow the EOF read to finish. The next call is the rewind,
			// which starts with the operation already ended.
		}
	}
	return err
}

func TestDrillCopyAdmissionInventoryCut(t *testing.T) {
	for _, row := range []struct {
		name   string
		rewind bool
	}{{"read", false}, {"rewind", true}} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			data, err := json.Marshal(r.inventory)
			drillAssert(t, err == nil, "admission fixture could not encode inventory")
			// Several 32 KiB copy buffers leave another read before EOF.
			data = append(data, strings.Repeat(" ", 5*(32<<10))...)
			r.write(checkpointInventoryName, data)
			r.seal()
			before := checkpointTreeState(t, r.c)

			ctx, cancel := context.WithCancel(r.ctx)
			defer cancel()
			cut := drillCopyAdmissionInventoryContext{Context: ctx, t: t, cancel: cancel, first: -1, cutAt: 1, rewind: row.rewind}
			if row.rewind {
				cut.cutAt = int64(len(data))
			}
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
			drillAssert(t, cut.first == 0, "admission inventory advanced before the first context check")
			if row.rewind {
				drillAssert(t, cut.cut == int64(len(data)) && after == cut.cut, "admission inventory rewound after cancellation")
			} else {
				drillAssert(t, cut.cut > 0 && cut.cut < int64(len(data)) && after == cut.cut, "admission inventory did not stop at the next read")
			}
			drillAssert(t, err == (checkpointVerifyError{reason: checkpointVerifyCancelled}), "admission inventory read lost operation cancellation")
			drillAssert(t, len(inventory.Entries) == 0, "admission inventory read returned decoded entries")
			drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "admission inventory read changed the recovery tree")
			drillCopyAdmissionCheckDescriptors(t, r.c.cfg.Root, descriptors, "admission inventory read left a descriptor open")
		})
	}
}
