//go:build linux || windows

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func testDrillStartupAdmissionGuards(t *testing.T) {
	testDrillStartupKeptPorts(t)
	testDrillStartupPIDAliases(t, []string{"Postmaster.pid", "POSTMASTER.PID", "postmaster.PID"})
	testDrillStartupTransitionAliases(t, []string{"Transition.json", "TRANSITION.JSON", "transition.JSON"})
	testDrillStartupNativeNames(t)
	testDrillStartupKeptLeaves(t)
	testDrillStartupFinalCut(t)
	testDrillStartupPGListing(t)
	testDrillStartupConfigLink(t)
}

func testDrillStartupKeptPorts(t *testing.T) {
	t.Run("kept_ports", func(t *testing.T) {
		for _, role := range []struct {
			name string
			port func(*Ports) *int
		}{
			{"postgres", func(p *Ports) *int { return &p.Postgres }},
			{"server_api", func(p *Ports) *int { return &p.ServerAPI }},
			{"server_health", func(p *Ports) *int { return &p.ServerHealth }},
			{"server_metrics", func(p *Ports) *int { return &p.ServerMetrics }},
			{"worker_health", func(p *Ports) *int { return &p.WorkerHealth }},
			{"worker_metrics", func(p *Ports) *int { return &p.WorkerMetrics }},
		} {
			for _, row := range []struct {
				name  string
				value int
			}{{"zero", 0}, {"negative", -1}, {"overflow", 65536}} {
				if row.value == 0 && role.name != "postgres" || row.value == 65536 && role.name == "worker_metrics" {
					continue // Optional zero ports and WorkerMetrics overflow already have rows.
				}
				t.Run(role.name+"/"+row.name, func(t *testing.T) {
					r, _ := drillStartupFixture(t, nil, func(v *checkpointVerifyCase) {
						var m Manifest
						drillAssert(t, json.Unmarshal(v.read("manifest.json"), &m) == nil, "startup fixture could not decode the kept ports")
						*role.port(&m.Ports) = row.value
						v.document("manifest.json", m)
						v.contentSeal("manifest.json")
					})
					before := checkpointTreeState(t, r.c)
					s, err := drillStartupAdmit(r.ctx, r, r.lock)
					drillStartupResult(t, s, err, "source_ports", "startup accepted kept "+role.name+" "+row.name+" port")
					checkpointUnchanged(t, r.c, before)
				})
			}
		}
	})
}

func testDrillStartupPIDAliases(t *testing.T, names []string) {
	for _, name := range names {
		t.Run("live_pid_alias/"+name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			drillStartupStoppedService(t, r)
			// A case-insensitive lookup can read the alias as the ordinary PID
			// file. Its valid dead PID still lets checkpointCold finish.
			const pid = checkpointUnallocatedPID
			_, alive, err := processIdentity(pid)
			drillAssert(t, err == nil && !alive, "startup fixture could not prove the selected PID dead")
			checkpointWrite(t, r.c, "pg/"+name, fmt.Sprintf("%d\n%s\n1\n", pid, r.c.path("pg")))
			before := checkpointTreeState(t, r.c)
			cuts := 0
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).drillSourceCold|") {
					cuts++
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			failure := "startup PGDATA listing did not refuse PID alias " + name + " as listed"
			drillStartupResult(t, s, err, "source_not_cold", failure)
			drillAssert(t, cuts == 3, failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupTransitionAliases(t *testing.T, names []string) {
	for _, name := range names {
		t.Run("live_transition_alias/"+name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			drillStartupStoppedService(t, r)
			checkpointWrite(t, r.c, "service/"+name, "{}")
			before := checkpointTreeState(t, r.c)
			walked := false
			r.c.observeRootWalk = func(bool) { walked = true }
			s, err := drillStartupAdmit(r.ctx, r, r.lock)
			failure := "startup intent listing did not refuse transition alias " + name + " before walking"
			drillStartupResult(t, s, err, "source_intent", failure)
			drillAssert(t, !walked, failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupKeptLeaves(t *testing.T) {
	for _, row := range []struct{ name, reason string }{
		{"standby.signal", "signal"},
		{"recovery.signal", "signal"},
		{"backup_label", "signal"},
		{"recovery.conf", "signal"},
		{"tablespace_map", "signal"},
		{"Standby.signal", "signal"},
		{"POSTGRESQL.CONF", "startup_alias"},
	} {
		t.Run("kept_leaf/"+row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, func(c *Cell) {
				checkpointWrite(t, c, startupAuto, startupKept)
				checkpointWrite(t, c, "pg/"+row.name, "")
			}, nil)
			before := checkpointTreeState(t, r.c)
			opened := false
			ctx := drillStartupProbe{r.ctx, func(stack string) { opened = opened || drillStartupOpenObserved(stack) }}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			failure := "startup did not refuse kept leaf " + row.name + " before opening configuration"
			drillStartupResult(t, s, err, row.reason, failure)
			drillAssert(t, !opened, failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupFinalCut(t *testing.T) {
	t.Run("final_context_cut", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		before := checkpointTreeState(t, r.c)
		handles := drillStartupHandles(t, r.c)
		operation, cancel := context.WithCancel(r.ctx)
		defer cancel()
		cuts := 0
		recordObservations := 0
		recordObservationsAtCancel := 0
		ctx := drillStartupProbe{operation, func(stack string) {
			if strings.Contains(stack, "(*Cell).checkCopyRecord|") {
				recordObservations++
			}
			if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).admitDrillLaunchLocked|") {
				cuts++
				if cuts == 2 {
					recordObservationsAtCancel = recordObservations
					cancel()
				}
			}
		}}
		s, err := drillStartupAdmit(withBindOperation(r.ctx, ctx), r, r.lock)
		defer drillStartupClose(t, s)
		refusal, ok := err.(drillCopyError)
		drillAssert(t, cuts == 2 && s == nil && ok && refusal.reason == "cancelled" &&
			errors.Is(err, context.Canceled) && drillStartupHandles(t, r.c) == handles,
			"startup did not close its held state after the final operation cut")
		drillAssert(t, recordObservationsAtCancel > 0,
			"the final operation cut was not after the record comparison")
		checkpointUnchanged(t, r.c, before)
	})
}

func testDrillStartupPGListing(t *testing.T) {
	t.Run("pg_listing", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		before := checkpointTreeState(t, r.c)
		original, cuts := r.c.cfg.Root, 0
		unavailable := r.c.path("absent")
		ctx := drillStartupProbe{r.ctx, func(stack string) {
			r.c.cfg.Root = original
			if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).drillSourceCold|") {
				cuts++
				if cuts == 3 {
					r.c.cfg.Root = unavailable
				}
			}
		}}
		s, err := drillStartupAdmit(ctx, r, r.lock)
		r.c.cfg.Root = original
		const failure = "startup ignored the failed live PGDATA listing"
		drillStartupResult(t, s, err, "source_not_cold", failure)
		drillAssert(t, cuts == 3, failure)
		checkpointUnchanged(t, r.c, before)
	})
}

func testDrillStartupConfigLink(t *testing.T) {
	t.Run("config_open_link", func(t *testing.T) {
		r, root := drillStartupFixture(t, func(c *Cell) { drillStartupAutoFile(t, c) }, nil)
		before := checkpointTreeState(t, r.c)
		const extra = drillSequenceID + "/config-link"
		linked, opened := false, false
		ctx := drillStartupProbe{r.ctx, func(stack string) {
			if !linked && strings.HasPrefix(stack, "drillCopyContextResult|drillReadStartupFile|") {
				drillAssert(t, root.Link(startupClone, extra) == nil, "startup fixture could not link the clone configuration")
				linked = true
			}
			// This observation is in the check called with the open file,
			// beyond both the open attempt and the retry's closing paths.
			opened = opened || strings.HasPrefix(stack, "drillCopyCheckFile|drillReadStartupFile|")
		}}
		s, err := drillStartupAdmit(ctx, r, r.lock)
		const failure = "startup accepted a second link to the opened configuration"
		drillStartupResult(t, s, err, "config_unreadable", failure)
		drillAssert(t, linked && opened, failure)
		drillAssert(t, root.Remove(extra) == nil, "startup fixture could not remove the configuration link")
		checkpointUnchanged(t, r.c, before)
	})
}
