//go:build linux || windows

package localcell

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDrillCopyAdmissionDocuments(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		steps        int
	}{
		{"witness_unreadable", "source_unverified", 2},
		{"witness_malformed", "source_unverified", 2},
		{"inventory_rebound", "record_binding", 4},
		{"binding_layout", "record_binding", 4},
		{"binding_principal_layout", "record_binding", 4},
		{"binding_schema", "record_binding", 4},
		{"binding_major", "source_unverified", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			if row.name == "witness_unreadable" {
				// Windows refuses a directory in a file's place as access denied and waits
				// that out, reading the clock at every try: one try keeps the stage count.
				r.c.checkpointTest = &checkpointOperations{transient: func(error) bool { return false }}
			}
			witness := filepath.Join(r.dir, checkpointWitnessName)
			r.refuse(1, func() {
				switch row.name {
				case "witness_unreadable", "witness_malformed":
					r.write("witness-spare", r.read(checkpointWitnessName))
					if row.name == "witness_unreadable" {
						drillAssert(t, os.Remove(witness) == nil, "admission fixture could not remove witness file")
						drillAssert(t, testMkdir(witness, 0o700) == nil, "admission fixture could not plant witness directory")
					} else {
						r.write(checkpointWitnessName, []byte("{"))
					}
				case "inventory_rebound":
					r.write(checkpointInventoryName, append(r.read(checkpointInventoryName), ' '))
					r.seal()
				case "binding_layout":
					record := r.record()
					record.Binding.LayoutVersion++
					r.setRecord(record)
				case "binding_principal_layout":
					record := r.record()
					record.Binding.PrincipalLayoutVersion++
					r.setRecord(record)
				case "binding_schema":
					record := r.record()
					record.Binding.SchemaVersion++
					r.setRecord(record)
				case "binding_major":
					r.witness.PostgresMajor = "17"
					r.seal()
				default:
					t.Fatal("admission document row has no plant")
				}
			}, row.reason, row.steps)
		})
	}
}
