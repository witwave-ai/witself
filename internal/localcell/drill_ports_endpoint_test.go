package localcell

import (
	"context"
	"math"
	"net"
	"net/netip"
	"testing"
)

// The fixture names the same input shape as the dark predicate.
type drillEndpointFixture = struct {
	endpoint, listenerEndpoint                            netip.AddrPort
	childPID, filePID, listenerPID, listenerCount         int
	childIncarnation, beforeIncarnation, afterIncarnation string
	fileState                                             string
	fileEpoch, firstEpoch, lastEpoch                      int64
	filePort                                              uint16
	fileDirectoryMatches, fileReady                       bool
	released, childBindFailed, beforeDeadline, childAlive bool
}

func drillOwnedEndpoint() drillEndpointFixture {
	endpoint := netip.AddrPortFrom(netip.MustParseAddr(drillLoopback), 14000)
	return drillEndpointFixture{
		endpoint: endpoint, listenerEndpoint: endpoint, listenerCount: 1,
		childPID: 9, filePID: 9, listenerPID: 9,
		childIncarnation: "child", beforeIncarnation: "child", afterIncarnation: "child",
		fileState: "complete", fileEpoch: 102, firstEpoch: 100, lastEpoch: 104,
		filePort: endpoint.Port(), fileDirectoryMatches: true, fileReady: true,
		released: true, beforeDeadline: true, childAlive: true,
	}
}

func testDrillEndpointOwners(t *testing.T) {
	t.Run("bind_theft", func(t *testing.T) {
		chosen, foreign := drillFixtureListener(14000), drillFixtureListener(14000)
		calls := 0
		guard, err := allocateDrillPort(t.Context(), Ports{}, Ports{}, func(context.Context) (net.Listener, error) {
			calls++
			return chosen, nil
		})
		drillAssert(t, err == nil && guard != nil && guard.release() == nil && chosen.closes == 1,
			"the theft fixture did not release its guard")
		o := drillOwnedEndpoint()
		o.endpoint = guard.endpoint
		o.listenerEndpoint = foreign.Addr().(*net.TCPAddr).AddrPort()
		o.fileState, o.childAlive, o.childBindFailed, o.listenerPID = "absent", false, true, 10
		owned, err := drillCheckEndpoint(o)
		drillAssert(t, !owned && err == (drillStartupError{reason: "bind_theft"}),
			"competing bind did not return theft")
		drillAssert(t, calls == 1 && foreign.closes == 0, "competing bind retried or closed another owner")
	})
	t.Run("foreign_endpoint", func(t *testing.T) {
		o := drillOwnedEndpoint()
		o.listenerPID = 10
		owned, err := drillCheckEndpoint(o)
		drillAssert(t, !owned && err == (drillStartupError{reason: "foreign_endpoint"}),
			"foreign listener owner did not return its refusal")
	})
}

func testDrillEndpointEvidence(t *testing.T) {
	t.Run("endpoint", func(t *testing.T) {
		t.Run("owned", func(t *testing.T) {
			owned, err := drillCheckEndpoint(drillOwnedEndpoint())
			drillAssert(t, owned && err == nil, "matching endpoint evidence did not prove ownership")
		})
		t.Run("owned_bounds", func(t *testing.T) {
			for _, row := range []struct {
				name   string
				change func(*drillEndpointFixture)
			}{
				{"lowest_port", func(o *drillEndpointFixture) {
					o.endpoint = netip.AddrPortFrom(o.endpoint.Addr(), 1024)
					o.listenerEndpoint, o.filePort = o.endpoint, o.endpoint.Port()
				}},
				{"child_two", func(o *drillEndpointFixture) { o.childPID, o.filePID, o.listenerPID = 2, 2, 2 }},
				{"first_epoch_one", func(o *drillEndpointFixture) { o.firstEpoch, o.fileEpoch, o.lastEpoch = 1, 2, 3 }},
				{"epoch_at_first", func(o *drillEndpointFixture) { o.fileEpoch = o.firstEpoch }},
				{"epoch_at_last", func(o *drillEndpointFixture) { o.fileEpoch = o.lastEpoch }},
				{"epoch_at_max", func(o *drillEndpointFixture) { o.fileEpoch, o.lastEpoch = math.MaxInt64, math.MaxInt64 }},
			} {
				t.Run(row.name, func(t *testing.T) {
					o := drillOwnedEndpoint()
					row.change(&o)
					owned, err := drillCheckEndpoint(o)
					drillAssert(t, owned && err == nil, "matching endpoint evidence did not prove ownership")
				})
			}
		})
		for _, row := range []struct {
			name   string
			change func(*drillEndpointFixture)
		}{
			{"not_released", func(o *drillEndpointFixture) { o.released = false }},
			{"expected_addr", func(o *drillEndpointFixture) {
				o.endpoint = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), o.endpoint.Port())
				o.listenerEndpoint = o.endpoint
			}},
			{"expected_port", func(o *drillEndpointFixture) {
				o.endpoint = netip.AddrPortFrom(o.endpoint.Addr(), 1023)
				o.listenerEndpoint, o.filePort = o.endpoint, o.endpoint.Port()
			}},
			{"expected_port_far", func(o *drillEndpointFixture) {
				o.endpoint = netip.AddrPortFrom(o.endpoint.Addr(), 80)
				o.listenerEndpoint, o.filePort = o.endpoint, o.endpoint.Port()
			}},
			{"expected_port_zero", func(o *drillEndpointFixture) {
				o.endpoint = netip.AddrPortFrom(o.endpoint.Addr(), 0)
				o.listenerEndpoint, o.filePort = o.endpoint, o.endpoint.Port()
			}},
			{"child_pid", func(o *drillEndpointFixture) { o.childPID, o.filePID, o.listenerPID = 1, 1, 1 }},
			{"child_pid_zero", func(o *drillEndpointFixture) { o.fileState, o.childPID = "absent", 0 }},
			{"child_incarnation", func(o *drillEndpointFixture) {
				o.childIncarnation, o.beforeIncarnation, o.afterIncarnation = "", "", ""
			}},
			{"stale_child", func(o *drillEndpointFixture) { o.beforeIncarnation = "stale" }},
			{"after_incarnation", func(o *drillEndpointFixture) { o.afterIncarnation = "stale" }},
			{"child_gone", func(o *drillEndpointFixture) { o.childAlive = false }},
			{"pid_child", func(o *drillEndpointFixture) { o.filePID++ }},
			{"pid_dir", func(o *drillEndpointFixture) { o.fileDirectoryMatches = false }},
			{"epoch_window", func(o *drillEndpointFixture) { o.firstEpoch = 0 }},
			{"epoch_window_negative", func(o *drillEndpointFixture) { o.firstEpoch, o.fileEpoch, o.lastEpoch = -5, -3, 0 }},
			{"pid_epoch", func(o *drillEndpointFixture) { o.fileEpoch = o.firstEpoch - 1 }},
			{"pid_epoch_far", func(o *drillEndpointFixture) { o.fileEpoch = o.firstEpoch - 50 }},
			{"pid_epoch_high", func(o *drillEndpointFixture) { o.fileEpoch = o.lastEpoch + 1 }},
			{"pid_epoch_high_far", func(o *drillEndpointFixture) { o.fileEpoch = o.lastEpoch + 50 }},
			{"pid_port", func(o *drillEndpointFixture) { o.filePort++ }},
			{"pid_ready", func(o *drillEndpointFixture) { o.fileReady = false }},
			{"file_state", func(o *drillEndpointFixture) { o.fileState = "invalid" }},
			{"missing_owner", func(o *drillEndpointFixture) { o.listenerPID = 0 }},
			{"missing_owner_negative", func(o *drillEndpointFixture) {
				o.fileState, o.childAlive, o.childBindFailed, o.listenerPID = "absent", false, true, -1
			}},
			{"ambiguous", func(o *drillEndpointFixture) { o.listenerCount++ }},
			{"listener_count_zero", func(o *drillEndpointFixture) { o.listenerCount = 0 }},
			{"wildcard", func(o *drillEndpointFixture) {
				o.listenerEndpoint = netip.AddrPortFrom(netip.IPv4Unspecified(), o.listenerEndpoint.Port())
			}},
			{"wrong_port", func(o *drillEndpointFixture) {
				o.listenerEndpoint = netip.AddrPortFrom(o.listenerEndpoint.Addr(), o.listenerEndpoint.Port()+1)
			}},
			{"bind_failure", func(o *drillEndpointFixture) { o.childBindFailed = true }},
			{"pending_expired", func(o *drillEndpointFixture) { o.fileState, o.beforeDeadline = "partial", false }},
			{"pending_child_gone", func(o *drillEndpointFixture) { o.fileState, o.childAlive = "partial", false }},
		} {
			t.Run(row.name, func(t *testing.T) {
				o := drillOwnedEndpoint()
				row.change(&o)
				owned, err := drillCheckEndpoint(o)
				drillAssert(t, !owned && err == (drillStartupError{reason: "endpoint_unproved"}),
					"unproved endpoint evidence did not refuse")
			})
		}
		t.Run("bind_theft_lowest_owner", func(t *testing.T) {
			o := drillOwnedEndpoint()
			o.fileState, o.childAlive, o.childBindFailed, o.listenerPID = "absent", false, true, 1
			owned, err := drillCheckEndpoint(o)
			drillAssert(t, !owned && err == (drillStartupError{reason: "bind_theft"}), "competing bind did not return theft")
		})
		t.Run("pending", func(t *testing.T) {
			for _, state := range []string{"partial", "absent"} {
				t.Run(state, func(t *testing.T) {
					o := drillOwnedEndpoint()
					o.fileState = state
					owned, err := drillCheckEndpoint(o)
					drillAssert(t, !owned && err == nil, "incomplete endpoint evidence was not pending")
				})
				// The ordinary wait: the child has not bound yet, so no listener is observed at all.
				t.Run(state+"_no_listener", func(t *testing.T) {
					o := drillOwnedEndpoint()
					o.fileState, o.listenerCount, o.listenerPID, o.listenerEndpoint = state, 0, 0, netip.AddrPort{}
					owned, err := drillCheckEndpoint(o)
					drillAssert(t, !owned && err == nil, "incomplete endpoint evidence without a listener was not pending")
				})
				// Ruling M26: a listener of another owner does not end the wait. The answer stays pending and is
				// never "owned"; the refusal comes with the complete evidence, a failed bind or the deadline.
				t.Run(state+"_other_owner", func(t *testing.T) {
					o := drillOwnedEndpoint()
					o.fileState, o.listenerPID = state, 10
					owned, err := drillCheckEndpoint(o)
					drillAssert(t, !owned && err == nil, "incomplete endpoint evidence with another listener owner was not pending")
				})
			}
		})
	})
}
