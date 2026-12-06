//go:build linux || windows

package localcell

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

func TestDrillCopyAdmissionCustody(t *testing.T) {
	for _, name := range []string{"custody_legacy", "custody_selected", "custody_extra", "missing_custody"} {
		t.Run(name, func(t *testing.T) {
			selected := name == "custody_selected" || name == "missing_custody"
			v := newCheckpointVerifyCase(t, selected)
			reservation := &drillReserveRun{checkpointVerifyCase: v, ctx: t.Context(), operation: "op_reserve", allowance: 200 << 10}
			id, err := reservation.reserve()
			drillAssert(t, err == nil, "admission custody fixture reservation failed")
			r := drillCopyAdmissionRun{reservation, id}
			switch name {
			case "custody_legacy", "custody_selected":
				r.checkReadOnly(func() {
					state, err := r.admit()
					drillCopyAdmissionClose(t, state)
					drillAssert(t, err == nil, "admission refused a valid custody layout")
					drillAssert(t, state != nil, "admission lost valid custody state")
					drillCopyAdmissionCheckCustody(t, r, state, selected)
				})
			case "custody_extra", "missing_custody":
				want := "missing_custody"
				if name == "custody_extra" {
					want = "source_unverified"
				}
				r.refuse(1, func() {
					if name == "custody_extra" {
						r.write("run/extra", []byte("x"))
						drillAssert(t, testWriteFile(r.drillPath(drillReserveClone+"/run/extra"), []byte("x"), 0o600) == nil,
							"admission fixture could not add extra clone custody")
						size := int64(1)
						hash := sha256.Sum256([]byte("x"))
						r.inventory.Entries = append(r.inventory.Entries, checkpointInventoryEntry{
							Path: "run/extra", Type: "file", Size: &size, SHA256: hex.EncodeToString(hash[:])})
						slices.SortFunc(r.inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
						r.witness.Files++
						r.witness.Bytes++
					} else {
						parts, err := credentialPathParts(credentialMigrator)
						drillAssert(t, err == nil, "admission fixture could not select custody path")
						name := path.Join(parts...)
						size := *r.entry(name).Size
						drillAssert(t, os.Remove(r.drillPath(drillReserveClone+"/"+name)) == nil, "admission fixture could not remove clone custody")
						drillAssert(t, os.Remove(r.dir+"/"+name) == nil, "admission fixture could not remove source custody")
						r.inventory.Entries = slices.DeleteFunc(r.inventory.Entries, func(entry checkpointInventoryEntry) bool { return entry.Path == name })
						r.witness.Files--
						r.witness.Bytes -= size
					}
					r.inventorySeal()
					record := r.record()
					record.Binding.InventorySHA256 = r.witness.InventorySHA256
					r.setRecord(record)
				}, want, 4)
			default:
				t.Fatal("admission custody row has no plant")
			}
		})
	}
}

func TestDrillCopyAdmissionCustodyShape(t *testing.T) {
	for _, name := range []string{"custody_kind", "custody_empty"} {
		t.Run(name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t, func(r *drillReserveRun) {
				parts, err := credentialPathParts(credentialBootstrap)
				drillAssert(t, err == nil, "admission fixture could not select bootstrap custody")
				leaf := path.Join(parts...)
				if name == "custody_empty" {
					r.write(leaf, nil)
					r.contentSeal(leaf)
					return
				}
				original := r.entry(leaf)
				r.witness.Bytes -= *original.Size
				r.witness.Files--
				r.witness.Directories++
				*original = checkpointInventoryEntry{Path: leaf, Type: "dir"}
				drillAssert(t, os.Remove(r.dir+"/"+leaf) == nil, "admission fixture could not remove bootstrap custody")
				drillAssert(t, testMkdir(r.dir+"/"+leaf, 0o700) == nil, "admission fixture could not plant a custody directory")
				r.inventorySeal()
			})
			r.refuse(1, func() {}, "missing_custody", 4)
		})
	}
}

func drillCopyAdmissionCheckCustody(t *testing.T, r drillCopyAdmissionRun, state *drillCopyState, selected bool) {
	t.Helper()
	purposes := []credentialPurpose{credentialBootstrap}
	if selected {
		purposes = append(purposes, principalCredentialPurposes[:]...)
	}
	want := map[string][]string{}
	for _, purpose := range purposes {
		parts, err := credentialPathParts(purpose)
		drillAssert(t, err == nil, "admission fixture could not select custody path")
		name := path.Join(parts...)
		parent := path.Dir(name)
		if _, found := want[parent]; parent != "run" && !found {
			want["run"] = append(want["run"], path.Base(parent))
		}
		want[parent] = append(want[parent], path.Base(name))
		content := r.read(name)
		sum := sha256.Sum256(content)
		index, found := slices.BinarySearchFunc(state.inventory.Entries, name, func(entry checkpointInventoryEntry, name string) int {
			return strings.Compare(entry.Path, name)
		})
		drillAssert(t, found, "admission custody leaf was absent from returned inventory")
		drillAssert(t, len(content) > 0 && hex.EncodeToString(sum[:]) == state.inventory.Entries[index].SHA256, "admission custody bytes differed from the sealed inventory")
	}
	for parent, names := range want {
		slices.Sort(names)
		drillAssert(t, slices.Equal(state.planned[parent], names), "admission custody plan differed from the exact layout")
	}
}
