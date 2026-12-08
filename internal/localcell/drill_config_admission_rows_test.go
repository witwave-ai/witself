//go:build linux || windows

package localcell

import (
	"os"
	"strings"
	"testing"
)

const startupRecord = drillSequenceID + "/" + drillRootRecordName

func testDrillStartupRecord(t *testing.T) {
	t.Run("record", func(t *testing.T) {
		for _, row := range []struct{ name, reason, failure string }{
			{"reserved", "record_state", "startup crossed the reserved record gate"},
			{"copied", "record_state", "startup crossed the copied record gate"},
			{"launched", "record_state", "startup crossed the launched record gate"},
			{"probed", "record_state", "startup crossed the probed record gate"},
			{"stopped", "record_state", "startup crossed the stopped record gate"},
			{"outcome", "record_state", "startup crossed the terminal outcome gate"},
			{"cleanup_due", "record_state", "startup crossed the cleanup due gate"},
			{"missing", "record_unreadable", "startup reopened the missing record"},
			{"unreadable", "record_unreadable", "startup reread the malformed record"},
			{"installation", "record_binding", "startup crossed the installation binding gate"},
			{"checkpoint", "record_binding", "startup crossed the checkpoint binding gate"},
			{"operation", "record_binding", "startup crossed the operation binding gate"},
		} {
			t.Run(row.name, func(t *testing.T) {
				r, root := drillStartupFixture(t, nil, nil)
				if row.name == "missing" || row.name == "unreadable" {
					testDrillStartupRecordRead(t, r, root, row.name == "missing", row.reason, row.failure)
					return
				}
				record, err := drillParseRecord(drillCopyFixtureBytes(t, root, startupRecord))
				drillAssert(t, err == nil, "startup fixture could not parse the verified record")
				switch row.name {
				case "reserved", "copied", "launched", "probed", "stopped":
					record.State = row.name
				case "outcome":
					record.Outcome = "failed"
				case "cleanup_due":
					record.CleanupDue = true
				case "installation":
					record.Binding.InstallationID += "_other"
				case "checkpoint":
					record.Binding.CheckpointID = "ckpt_" + strings.Repeat("b", 16)
				case "operation":
					record.OperationID += "_other"
				}
				drillStartupWriteRecord(t, root, record)
				before := checkpointTreeState(t, r.c)
				witness := false
				ctx := drillStartupProbe{r.ctx, func(stack string) {
					witness = witness || strings.Contains(stack, "verifyCheckpointDocumentsFrom|")
				}}
				s, err := drillStartupAdmit(ctx, r, r.lock)
				drillStartupClose(t, s)
				drillAssert(t, !witness && s == nil && err == (drillCopyError{reason: row.reason}), row.failure)
				checkpointUnchanged(t, r.c, before)
			})
		}
	})
}

func drillStartupWriteRecord(t *testing.T, root *os.Root, record drillRecord) {
	t.Helper()
	data := drillJSON(t, record)
	parsed, err := drillParseRecord(data)
	drillAssert(t, err == nil && parsed == record, "startup fixture did not construct a valid record")
	drillAssert(t, root.WriteFile(startupRecord, data, 0o600) == nil, "startup fixture could not write the record")
}

func testDrillStartupRecordRead(t *testing.T, r *drillReserveRun, root *os.Root, missing bool, reason, failure string) {
	t.Helper()
	valid := drillCopyFixtureBytes(t, root, startupRecord)
	restore := func() {
		drillAssert(t, root.WriteFile(startupRecord, valid, 0o600) == nil, "startup fixture could not repair the record bytes")
	}
	const spare = startupRecord + ".aside"
	match := "checkpointContextReader.Read|drillReadHeldRecord|(*Cell).admitDrillTree|"
	firstPass := false
	attempts := 0
	if missing {
		match = "drillCopyOpen|drillCopyOpenRetry.func1|"
		drillAssert(t, root.Rename(startupRecord, spare) == nil, "startup fixture could not remove the record name")
		restore = func() {
			drillAssert(t, root.Rename(spare, startupRecord) == nil, "startup fixture could not restore the record name")
		}
	} else {
		drillAssert(t, root.WriteFile(startupRecord, []byte("{"), 0o600) == nil, "startup fixture could not malform the record")
	}
	before := checkpointTreeState(t, r.c)
	repeated := false
	ctx := drillStartupProbe{r.ctx, func(stack string) {
		if strings.HasPrefix(stack, match) {
			attempts++
			// ReadAll reads the malformed byte and then EOF on its first pass.
			if !repeated && (missing && attempts == 2 || !missing && firstPass) {
				repeated = true
				restore()
			}
		}
		if !missing && attempts != 0 && strings.HasPrefix(stack, "drillReadHeldRecord|(*Cell).admitDrillTree|") {
			firstPass = true
		}
	}}
	s, err := drillStartupAdmit(ctx, r, r.lock)
	drillStartupClose(t, s)
	drillAssert(t, attempts > 0 && !repeated && s == nil && err == (drillCopyError{reason: reason}), failure)
	checkpointUnchanged(t, r.c, before)
}

func drillStartupClose(t *testing.T, state *drillCopyState) {
	t.Helper()
	if state != nil {
		drillAssert(t, state.close() == nil, "startup fixture could not close admitted proof")
	}
}

func testDrillStartupClone(t *testing.T) {
	for _, row := range []struct{ name, reason, failure string }{
		{"clone_changed", "copy_mismatch", "startup accepted changed clone payload bytes"},
		{"clone_extra", "target_shape", "startup accepted an extra verified clone name"},
		{"clone_link", "target_alias", "startup accepted a second hard link to a verified clone leaf"},
		{"clone_allocation", "allocation_unproved", "startup accepted a sparse verified clone leaf"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const clone = drillSequenceID + "/" + drillReserveClone + "/"
			const leaf = clone + drillCopyFixturePayload
			r, root := drillStartupFixture(t, nil, func(v *checkpointVerifyCase) {
				if row.name == "clone_allocation" {
					v.write(drillCopyFixturePayload, make([]byte, 16<<10))
					v.contentSeal(drillCopyFixturePayload)
				}
			})
			before := checkpointTreeState(t, r.c)
			entry := before["recovery/"+leaf]
			drillAssert(t, entry.size > 1, "startup fixture lacks an inventoried clone payload")
			damaged := false
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				if damaged || !strings.HasPrefix(stack, "(*Cell).checkDrillCopyBindings|(*Cell).verifyClone|") {
					return
				}
				damaged = true
				switch row.name {
				case "clone_changed":
					f, err := root.OpenFile(leaf, os.O_WRONLY, 0)
					drillAssert(t, err == nil, "startup fixture could not open the clone payload")
					first := entry.data[0] ^ 1
					count, err := f.WriteAt([]byte{first}, 0)
					drillAssert(t, f.Close() == nil && err == nil && count == 1, "startup fixture could not change one clone byte")
					entry.data = string([]byte{first}) + entry.data[1:]
					before["recovery/"+leaf] = entry
				case "clone_extra":
					const extra = clone + "pg/base/1/extra"
					f := drillCopyFixtureCreate(t, root, extra)
					stat, err := f.Stat()
					drillAssert(t, f.Close() == nil && err == nil, "startup fixture could not inspect extra clone leaf")
					before["recovery/"+extra] = retainedEntry{mode: stat.Mode()}
				case "clone_link":
					const extra = drillSequenceID + "/extra-link"
					drillAssert(t, root.Link(leaf, extra) == nil, "startup fixture could not link clone payload")
					before["recovery/"+extra] = entry
				case "clone_allocation":
					drillCopyProofSparse(t, root, leaf, entry.size)
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			drillStartupClose(t, s)
			drillAssert(t, damaged && s == nil && err == (drillCopyError{reason: row.reason}), row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupFootprint(t *testing.T) {
	for _, row := range []struct{ name, reason, failure, forbidden string }{
		{"current_binding", "record_binding", "startup crossed the witness binding gate", "drillCopyCheckTree|"},
		{"extra_drill", "drill_outstanding", "startup crossed the outstanding drill gate", "verifyCheckpointDocumentsFrom|"},
		{"profile_footprint", "target_exists", "startup crossed the profile footprint gate", "verifyCheckpointDocumentsFrom|"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillStartupFixture(t, nil, nil)
			switch row.name {
			case "current_binding":
				record, err := drillParseRecord(drillCopyFixtureBytes(t, root, startupRecord))
				drillAssert(t, err == nil, "startup fixture could not parse the bound record")
				first := "0"
				if strings.HasPrefix(record.Binding.InventorySHA256, first) {
					first = "1"
				}
				record.Binding.InventorySHA256 = first + record.Binding.InventorySHA256[1:]
				drillStartupWriteRecord(t, root, record)
			case "extra_drill":
				drillAssert(t, makePrivateDir(r.c.path("recovery", "drill_"+strings.Repeat("b", 16))) == nil,
					"startup fixture could not plant the other drill")
			case "profile_footprint":
				f := drillCopyFixtureCreate(t, root, drillSequenceID+"/profile.json")
				drillAssert(t, f.Close() == nil, "startup fixture could not close the profile sidecar")
			}
			before := checkpointTreeState(t, r.c)
			crossed := false
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				crossed = crossed || strings.Contains(stack, row.forbidden)
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			drillStartupClose(t, s)
			drillAssert(t, !crossed && s == nil && err == (drillCopyError{reason: row.reason}), row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}
