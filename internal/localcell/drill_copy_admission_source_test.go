//go:build linux || windows

package localcell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const drillCopyAdmissionPayload = "pg/base/1/1259"

func (r drillCopyAdmissionRun) checkReadOnly(call func()) {
	r.t.Helper()
	before := checkpointTreeState(r.t, r.c)
	descriptors := drillCopyAdmissionDescriptors(r.t, r.c.cfg.Root, true)
	call()
	drillAssert(r.t, maps.Equal(before, checkpointTreeState(r.t, r.c)), "admission changed the recovery tree")
	drillCopyAdmissionCheckDescriptors(r.t, r.c.cfg.Root, descriptors, "admission left a descriptor open")
}

func (r drillCopyAdmissionRun) planned() map[string][]string {
	r.t.Helper()
	var manifest Manifest
	err := json.Unmarshal(r.read("manifest.json"), &manifest)
	drillAssert(r.t, err == nil, "admission fixture could not decode manifest")
	planned, err := drillCopyInventoryTree(r.inventory, manifest)
	drillAssert(r.t, err == nil, "admission fixture could not plan valid inventory")
	return planned
}

func TestDrillCopyAdmissionSourcePayload(t *testing.T) {
	for _, row := range []struct{ name, reason string }{
		{"source_changed", "source_changed"},
		{"source_short", "source_unverified"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			data := r.read(drillCopyAdmissionPayload)
			drillAssert(t, len(data) > 1, "admission fixture payload is too short")
			r.refuse(1, func() {
				switch row.name {
				case "source_changed":
					data[0] ^= 1
				case "source_short":
					data = data[:len(data)-1]
				default:
					t.Fatal("admission source payload row has no plant")
				}
				r.write(drillCopyAdmissionPayload, data)
			}, row.reason, 0)
		})
	}
}

func TestDrillCopyAdmissionSourceNames(t *testing.T) {
	for _, name := range []string{"source_missing", "source_extra"} {
		t.Run(name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t)
			planned := r.planned()
			switch name {
			case "source_missing":
				drillAssert(t, os.Remove(filepath.Join(r.dir, drillCopyAdmissionPayload)) == nil, "admission fixture could not remove source leaf")
			case "source_extra":
				r.write("pg/extra", []byte("x"))
			default:
				t.Fatal("admission source names row has no plant")
			}
			r.checkTree(r.dir, planned, true)
		})
	}
}

func (r drillCopyAdmissionRun) checkTree(dir string, planned map[string][]string, controls bool) {
	r.t.Helper()
	r.checkReadOnly(func() {
		root, err := os.OpenRoot(dir)
		drillAssert(r.t, err == nil, "admission fixture could not open tree")
		defer func() { drillAssert(r.t, root.Close() == nil, "admission fixture could not close tree") }()
		drillCopyAdmissionRefused(r.t, drillCopyCheckTree(r.ctx, root, planned, controls), "target_shape")
	})
}

func TestDrillCopyAdmissionManifestBytes(t *testing.T) {
	t.Run("manifest_unbound_bytes", func(t *testing.T) {
		r := drillCopyAdmissionStart(t)
		data := r.read("manifest.json")
		key := []byte(`"database"`)
		start := bytes.Index(data, key)
		drillAssert(t, start >= 0, "admission fixture manifest has no database member")
		value := data[start+len(key):]
		quote := bytes.IndexByte(value, '"')
		drillAssert(t, quote >= 0 && quote+1 < len(value) && value[quote+1] != '"', "admission fixture database member is empty")
		if value[quote+1] == 'x' {
			value[quote+1] = 'y'
		} else {
			value[quote+1] = 'x'
		}
		r.write("manifest.json", data)
		r.checkReadOnly(func() {
			root, err := os.OpenRoot(r.dir)
			drillAssert(t, err == nil, "admission fixture could not open manifest root")
			defer func() { drillAssert(t, root.Close() == nil, "admission fixture could not close manifest root") }()
			read := drillCopyNamedReader(r.ctx, root, &checkpointRetryBudget{limit: checkpointRetryFloor}, r.c.checkpointOps(r.ctx))
			manifest, err := drillCopyReadManifest(r.ctx, read, *r.entry("manifest.json"), r.witness)
			drillCopyAdmissionRefused(t, err, "source_unverified")
			drillAssert(t, manifest.InstallationID == "", "admission manifest refusal returned parsed data")
		})
	})
}

func TestDrillCopyAdmissionManifestShape(t *testing.T) {
	for _, row := range []struct {
		name  string
		steps int
	}{{"principal_layout", 4}, {"manifest_malformed", 4}, {"manifest_entry_type", 3}} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t, func(r *drillReserveRun) {
				switch row.name {
				case "principal_layout":
					var manifest Manifest
					drillAssert(t, json.Unmarshal(r.read("manifest.json"), &manifest) == nil, "admission fixture could not decode manifest")
					manifest.PrincipalRoles = []string{"unexpected"}
					r.document("manifest.json", manifest)
					r.contentSeal("manifest.json")
				case "manifest_malformed":
					r.write("manifest.json", append(r.read("manifest.json"), '!'))
					r.contentSeal("manifest.json")
				case "manifest_entry_type":
					// Keep the readable manifest in place. Admission must reject
					// the directory entry before using its absent file size.
					entry := r.entry("manifest.json")
					r.witness.Bytes -= *entry.Size
					r.witness.Files--
					r.witness.Directories++
					*entry = checkpointInventoryEntry{Path: entry.Path, Type: "dir"}
					r.inventorySeal()
				}
			})
			if row.name == "manifest_entry_type" {
				defer func() {
					if recover() != nil {
						t.Fatal("admission panicked on the manifest inventory kind")
					}
				}()
			}
			r.refuse(1, func() {}, "source_unverified", row.steps)
		})
	}
}

func TestDrillCopyAdmissionInventoryNames(t *testing.T) {
	for _, row := range []struct{ name, leaf string }{
		{"tblspc_children", "pg/pg_tblspc/child"},
		{"tblspc_kind", "pg/pg_tblspc"},
		{"name_supported", "pg/.pending-fixture"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := drillCopyAdmissionStart(t, func(r *drillReserveRun) {
				data := []byte("x")
				size, digest := int64(len(data)), sha256.Sum256(data)
				entry := checkpointInventoryEntry{Path: row.leaf, Type: "file", Size: &size, SHA256: hex.EncodeToString(digest[:])}
				if row.name == "tblspc_kind" {
					drillAssert(t, os.Remove(filepath.Join(r.dir, row.leaf)) == nil, "admission fixture could not remove the tablespace directory")
					*r.entry(row.leaf) = entry
					r.witness.Directories--
				} else {
					r.inventory.Entries = append(r.inventory.Entries, entry)
					slices.SortFunc(r.inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
				}
				r.write(row.leaf, data)
				r.witness.Files++
				r.witness.Bytes += size
				r.inventorySeal()
			})
			r.refuse(1, func() {}, "source_unverified", 4)
		})
	}
}

func TestDrillCopyAdmissionLiveManifest(t *testing.T) {
	r := drillCopyAdmissionStart(t)
	drillAssert(t, os.Remove(r.c.path("manifest.json")) == nil, "admission fixture could not remove the live manifest")
	r.checkReadOnly(func() {
		steps := r.atRetry(0, nil)
		state, err := r.admit()
		drillCopyAdmissionClose(t, state)
		drillCopyAdmissionRefused(t, err, "boundary_refused")
		drillAssert(t, state == nil && steps() == 0, "live manifest refusal reached a retry step or returned held state")
	})
}
