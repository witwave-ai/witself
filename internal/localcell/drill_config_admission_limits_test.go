//go:build linux || windows

package localcell

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func testDrillStartupServiceMetadata(t *testing.T) {
	for _, row := range []struct{ name, failure string }{
		{"service_nondirectory", "startup accepted a regular file as service metadata"},
		{"service_alias", "startup accepted only an alias of the service directory"},
		{"descriptor_malformed", "startup admitted service intent with a malformed descriptor"},
		{"descriptor_foreign", "startup admitted service intent owned by a different installation"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			switch row.name {
			case "service_nondirectory":
				drillAssert(t, testWriteFile(r.c.path("service"), nil, 0o600) == nil, "startup fixture could not plant regular service metadata")
			case "service_alias":
				drillAssert(t, makePrivateDir(r.c.path("Service")) == nil, "startup fixture could not plant a service alias")
			case "descriptor_malformed":
				drillStartupStoppedService(t, r)
				drillAssert(t, writeAtomicBytes(r.c.path("service", "descriptor.json"), []byte("{"), nil) == nil,
					"startup fixture could not malform the stopped descriptor")
			case "descriptor_foreign":
				drillStartupStoppedService(t, r)
				d, err := r.c.serviceDescriptor(r.ctx)
				drillAssert(t, err == nil, "startup fixture could not read the stopped descriptor")
				d.InstallationID += "_other"
				drillAssert(t, writeAtomic(r.c.path("service", "descriptor.json"), d, nil) == nil,
					"startup fixture could not replace descriptor ownership")
				_, err = r.c.serviceDescriptor(r.ctx)
				drillAssert(t, errors.Is(err, ErrServiceOwnershipConflict), "startup fixture did not break descriptor ownership")
			}
			before := checkpointTreeState(t, r.c)
			entered := false
			r.c.checkpointTest.beforeStep = func(step, _ string) { entered = entered || step == "copy_source" }
			s, err := drillStartupAdmit(r.ctx, r, r.lock)
			drillStartupClose(t, s)
			drillAssert(t, !entered && s == nil && err == (drillStartupError{reason: "source_intent"}), row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func drillStartupStoppedService(t *testing.T, r *drillReserveRun) {
	t.Helper()
	drillStartupService(t, r, true)
	drillAssert(t, os.Remove(r.c.path("service", "transition.json")) == nil, "startup fixture could not clear the service transition")
}

func testDrillStartupListings(t *testing.T) {
	for _, row := range []struct {
		name, failure string
		cut           int
	}{
		{"root_listing", "startup admitted a failed live root listing", 1},
		{"service_listing", "startup admitted a failed live service listing", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			drillStartupStoppedService(t, r)
			before := checkpointTreeState(t, r.c)
			original, cuts := r.c.cfg.Root, 0
			unavailable := r.c.path("absent")
			// Fail only the named ReadDir, after its private-directory check.
			// Restore the live path at the next context observation.
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				r.c.cfg.Root = original
				if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).drillSourceIntent|") {
					cuts++
					if cuts == row.cut {
						r.c.cfg.Root = unavailable
					}
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			r.c.cfg.Root = original
			drillStartupClose(t, s)
			drillAssert(t, cuts == row.cut && s == nil && err == (drillStartupError{reason: "source_intent"}), row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupPortBoundaries(t *testing.T) {
	t.Run("ports", func(t *testing.T) {
		for _, role := range []struct {
			name string
			port func(*Ports) *int
		}{
			{"server_api", func(p *Ports) *int { return &p.ServerAPI }},
			{"server_health", func(p *Ports) *int { return &p.ServerHealth }},
			{"server_metrics", func(p *Ports) *int { return &p.ServerMetrics }},
			{"worker_health", func(p *Ports) *int { return &p.WorkerHealth }},
			{"worker_metrics", func(p *Ports) *int { return &p.WorkerMetrics }},
		} {
			t.Run(role.name, func(t *testing.T) {
				for _, row := range []struct {
					name  string
					value int
				}{
					{"zero", 0},
					{"live", 65535},
				} {
					t.Run(row.name, func(t *testing.T) {
						r, _ := drillStartupFixture(t, nil, func(v *checkpointVerifyCase) {
							var m Manifest
							drillAssert(t, json.Unmarshal(v.read("manifest.json"), &m) == nil, "startup fixture could not decode the kept ports")
							*role.port(&m.Ports) = row.value
							v.document("manifest.json", m)
							v.contentSeal("manifest.json")
						})
						m, err := readManifest(r.ctx, r.c.cfg.Root)
						drillAssert(t, err == nil, "startup fixture could not read the live ports")
						// The normal live manifest reader requires a nonzero port.
						if row.value != 0 {
							*role.port(&m.Ports) = row.value
							drillAssert(t, writeAtomic(r.c.path("manifest.json"), m, nil) == nil, "startup fixture could not set the live port")
						}
						before := checkpointTreeState(t, r.c)
						s, err := drillStartupAdmit(r.ctx, r, r.lock)
						drillStartupClose(t, s)
						drillAssert(t, err == nil && s != nil && *role.port(&s.livePorts) == *role.port(&m.Ports) && *role.port(&s.keptPorts) == row.value,
							"startup refused or lost the "+role.name+" "+row.name+" port")
						checkpointUnchanged(t, r.c, before)
					})
				}
			})
		}
	})
}

func testDrillStartupConfigSizes(t *testing.T) {
	t.Run("config_size", func(t *testing.T) {
		for _, file := range drillStartupPolicyFiles {
			t.Run(file.name, func(t *testing.T) {
				const limit = 64 << 10
				for _, row := range []struct {
					name   string
					length int
				}{
					{"limit", limit},
					{"oversize", limit + 1},
				} {
					t.Run(row.name, func(t *testing.T) {
						r, _ := drillStartupFixture(t, func(c *Cell) {
							checkpointWrite(t, c, file.path, "#"+strings.Repeat("x", row.length-2)+"\n")
						}, nil)
						before := checkpointTreeState(t, r.c)
						opened := false
						ctx := drillStartupProbe{r.ctx, func(stack string) { opened = opened || drillStartupOpenObserved(stack) }}
						s, err := drillStartupAdmit(ctx, r, r.lock)
						drillStartupClose(t, s)
						if row.length == limit {
							drillAssert(t, opened && s != nil && err == nil, "startup refused the exact "+file.name+" size limit")
						} else {
							drillAssert(t, !opened && s == nil && err == (drillStartupError{reason: "config_unreadable"}),
								"startup crossed the "+file.name+" size limit")
						}
						checkpointUnchanged(t, r.c, before)
					})
				}
			})
		}
	})
}

func testDrillStartupFinalRecord(t *testing.T) {
	t.Run("record_final_name", func(t *testing.T) {
		r, root := drillStartupFixture(t, func(c *Cell) { drillStartupAutoFile(t, c) }, nil)
		before := checkpointTreeState(t, r.c)
		const aside = startupRecord + ".aside"
		data := drillCopyFixtureBytes(t, root, startupRecord)
		read, replaced := false, false
		ctx := drillStartupProbe{r.ctx, func(stack string) {
			read = read || strings.HasPrefix(stack, "checkpointContextReader.Read|") && strings.Contains(stack, "drillReadStartupFile|")
			if !replaced && strings.HasPrefix(stack, "(*Cell).checkDrillCopyBindings|(*Cell).checkCopyRecord|") {
				drillAssert(t, read, "startup fixture did not reach the final record check after reading configuration")
				replaced = true
				drillAssert(t, root.Rename(startupRecord, aside) == nil, "startup fixture could not rename the held record")
				f := drillCopyFixtureCreate(t, root, startupRecord)
				n, err := f.Write(data)
				drillAssert(t, f.Close() == nil && err == nil && n == len(data), "startup fixture could not publish the replacement record")
				before["recovery/"+aside] = before["recovery/"+startupRecord]
			}
		}}
		s, err := drillStartupAdmit(ctx, r, r.lock)
		drillStartupClose(t, s)
		drillAssert(t, replaced && s == nil && err == (drillStartupError{reason: "record_binding"}), "startup admitted a replaced final record name")
		checkpointUnchanged(t, r.c, before)
	})
}
