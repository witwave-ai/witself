//go:build linux || windows

package localcell

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (r drillCopyAdmissionRun) drillPath(name string) string {
	return filepath.Join(r.c.recoveryDir(), r.drillID, filepath.FromSlash(name))
}

func (r drillCopyAdmissionRun) record() drillRecord {
	r.t.Helper()
	data, err := os.ReadFile(r.drillPath(drillRootRecordName))
	drillAssert(r.t, err == nil, "admission fixture could not read reserved record")
	record, err := drillParseRecord(data)
	drillAssert(r.t, err == nil, "admission fixture could not parse reserved record")
	return record
}

func (r drillCopyAdmissionRun) setRecord(record drillRecord) {
	r.t.Helper()
	drillAssert(r.t, drillValidate(record) == nil, "admission fixture record is invalid")
	data, err := json.Marshal(record)
	drillAssert(r.t, err == nil, "admission fixture could not encode record")
	drillAssert(r.t, os.WriteFile(r.drillPath(drillRootRecordName), data, 0o600) == nil, "admission fixture could not replace record bytes")
}

func (r drillCopyAdmissionRun) refuse(step int, plant func(), reason string, wantSteps int) {
	r.t.Helper()
	var before map[string]retainedEntry
	steps := r.atRetry(step, func() {
		plant()
		before = checkpointTreeState(r.t, r.c)
	})
	descriptors := drillCopyAdmissionDescriptors(r.t, r.c.cfg.Root, true)
	state, err := r.admit()
	drillCopyAdmissionClose(r.t, state)

	drillAssert(r.t, before != nil, "admission did not reach the fixture plant")
	drillCopyAdmissionRefused(r.t, err, reason)
	drillAssert(r.t, state == nil, "admission refusal returned held state")
	drillAssert(r.t, wantSteps == 0 || steps() == wantSteps, "admission refusal crossed its expected retry stage")
	drillAssert(r.t, maps.Equal(before, checkpointTreeState(r.t, r.c)), "admission changed the recovery tree")
	drillAssert(r.t, descriptors == drillCopyAdmissionDescriptors(r.t, r.c.cfg.Root, false), "admission left a descriptor open")
}

func TestDrillCopyAdmissionRecord(t *testing.T) {
	for _, row := range []struct{ name, reason string }{
		{"record_missing", "record_unreadable"},
		{"record_unreadable", "record_unreadable"},
		{"record_malformed", "record_unreadable"},
		{"record_large", "record_unreadable"},
		{"record_other_id", "record_binding"},
		{"record_foreign", "record_binding"},
		{"record_other_checkpoint", "record_binding"},
		{"record_other_operation", "record_binding"},
		{"record_copied", "record_state"},
		{"record_verified", "record_state"},
		{"record_launched", "record_state"},
		{"record_probed", "record_state"},
		{"record_stopped", "record_state"},
		{"record_terminal", "record_state"},
		{"record_cleanup_due", "record_state"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			if row.name == "record_foreign" {
				// Keep the reserved copy internally bound to its original
				// installation and replace only the current manifest's identity.
				current, err := readManifest(r.ctx, r.c.cfg.Root)
				drillAssert(t, err == nil && current.InstallationID != "inst_other", "admission fixture could not read original installation")
				current.InstallationID = "inst_other"
				data, err := json.Marshal(current)
				drillAssert(t, err == nil, "admission fixture could not encode foreign manifest")
				drillAssert(t, writeAtomicBytes(filepath.Join(r.c.cfg.Root, "manifest.json"), data, nil) == nil,
					"admission fixture could not replace current installation")
				r.refuse(1, func() {}, row.reason, 1)
				return
			}
			name := r.drillPath(drillRootRecordName)
			spare := filepath.Join(r.c.recoveryDir(), "record-spare")
			record := r.record()
			r.refuse(1, func() {
				switch row.name {
				case "record_missing":
					drillAssert(t, os.Rename(name, spare) == nil, "admission fixture could not remove record name")
				case "record_unreadable":
					drillAssert(t, os.Link(name, spare) == nil, "admission fixture could not alias record")
				case "record_malformed", "record_large":
					data, err := os.ReadFile(name)
					drillAssert(t, err == nil, "admission fixture could not read record bytes")
					if row.name == "record_large" {
						data = append(data, strings.Repeat(" ", drillMaxBytes+1-len(data))...)
					} else {
						drillAssert(t, testWriteFile(spare, data, 0o600) == nil, "admission fixture could not save record substitute")
						data = []byte("{")
					}
					drillAssert(t, os.WriteFile(name, data, 0o600) == nil, "admission fixture could not plant record bytes")
				case "record_other_id":
					record.DrillID = "drill_" + strings.Repeat("b", 16)
					r.setRecord(record)
				case "record_other_checkpoint":
					record.Binding.CheckpointID = "ckpt_" + strings.Repeat("b", 16)
					r.setRecord(record)
				case "record_other_operation":
					record.OperationID = "op_other"
					r.setRecord(record)
				case "record_copied", "record_verified", "record_launched", "record_probed", "record_stopped":
					record.State = strings.TrimPrefix(row.name, "record_")
					r.setRecord(record)
				case "record_terminal":
					record.Outcome = "failed"
					r.setRecord(record)
				case "record_cleanup_due":
					record.CleanupDue = true
					r.setRecord(record)
				default:
					t.Fatal("admission record row has no plant")
				}
			}, row.reason, 1)
		})
	}
}
