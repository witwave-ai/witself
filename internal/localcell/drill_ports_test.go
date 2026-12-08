package localcell

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
)

type drillCountingListener struct {
	net.Listener
	address net.Addr
	closes  int
	fail    bool
	onClose func()
}

func (l *drillCountingListener) Addr() net.Addr {
	if l.Listener != nil {
		return l.Listener.Addr()
	}
	return l.address
}

func (l *drillCountingListener) Close() error {
	l.closes++
	if l.onClose != nil {
		l.onClose()
	}
	if l.Listener != nil {
		return l.Listener.Close()
	}
	if l.fail {
		return errors.New("fixture close failed")
	}
	return nil
}

func drillFixtureListener(port int) *drillCountingListener {
	return &drillCountingListener{address: &net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: port}}
}

func testDrillReleaseNil(t *testing.T) {
	t.Run("release_nil", func(t *testing.T) {
		for _, row := range []struct {
			name string
			g    *drillPortGuard
		}{{"nil_guard", nil}, {"empty_guard", &drillPortGuard{}}} {
			t.Run(row.name, func(t *testing.T) {
				const refused = "missing guard release did not refuse safely"
				defer func() {
					if recover() != nil {
						t.Fatal(refused)
					}
				}()
				drillAssert(t, row.g.release() == (drillStartupError{reason: "endpoint_unproved"}), refused)
			})
		}
	})
}

func testDrillInvalidTuple(t *testing.T) {
	t.Run("invalid_tuple", func(t *testing.T) {
		for _, row := range []struct {
			name string
			addr net.Addr
		}{
			{"wrong_type", &net.UnixAddr{}},
			{"nil_address", (*net.TCPAddr)(nil)},
			{"other_loopback", &net.TCPAddr{IP: net.IP{127, 0, 0, 2}, Port: 14000}},
			{"mapped", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 14000}},
			{"unspecified", &net.TCPAddr{IP: net.IP{0, 0, 0, 0}, Port: 14000}},
			{"zone", &net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: 14000, Zone: "fixture"}},
			{"zero_port", &net.TCPAddr{IP: net.IP{127, 0, 0, 1}}},
			{"low_port", &net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: 1023}},
			{"overflow", &net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: 65536 + 14000}},
			{"overflow_boundary", &net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: 65536}},
		} {
			t.Run(row.name, func(t *testing.T) {
				const refused = "candidate tuple was not refused"
				defer func() {
					if recover() != nil {
						t.Fatal(refused)
					}
				}()
				listener := &drillCountingListener{address: row.addr}
				calls := 0
				guard, err := allocateDrillPort(t.Context(), Ports{}, Ports{}, func(context.Context) (net.Listener, error) {
					calls++
					drillAssert(t, calls == 1, "candidate tuple requested another bind")
					return listener, nil
				})
				drillAssert(t, guard == nil && err == (drillStartupError{reason: "endpoint_unproved"}), refused)
				drillAssert(t, listener.closes == 1, "invalid candidate was not closed once")
			})
		}
	})
	t.Run("tuple_bounds", func(t *testing.T) {
		for _, row := range []struct {
			name string
			port int
		}{{"lowest", 1024}, {"highest", 65535}} {
			t.Run(row.name, func(t *testing.T) {
				listener := drillFixtureListener(row.port)
				calls := 0
				guard, err := allocateDrillPort(t.Context(), Ports{}, Ports{}, func(context.Context) (net.Listener, error) {
					calls++
					return listener, nil
				})
				drillAssert(t, calls == 1, "boundary candidate requested another bind")
				drillAssert(t, err == nil && guard != nil, "boundary candidate did not produce a guard")
				wantPort := listener.Addr().(*net.TCPAddr).AddrPort().Port()
				drillAssert(t, guard.listener == listener && guard.endpoint.Port() == wantPort,
					"guard did not retain the boundary candidate")
				drillAssert(t, listener.closes == 0, "boundary candidate was closed before release")
				drillAssert(t, guard.release() == nil && listener.closes == 1, "boundary candidate was not released once")
			})
		}
	})
}

func testDrillCloseCensus(t *testing.T) {
	t.Run("close_census", func(t *testing.T) {
		for _, row := range []struct {
			name             string
			ports            []int
			reason           string
			wantCalls, cutAt int
			errorAt, failAt  int
			cutAtClose       bool
		}{
			{name: "selection", ports: []int{12000, 14000}, wantCalls: 2, cutAt: -1},
			{name: "bad_tuple", ports: []int{12000, 0}, reason: "endpoint_unproved", wantCalls: 2, cutAt: -1},
			{name: "nil_listener", ports: []int{12000, -1}, reason: "endpoint_unproved", wantCalls: 2, cutAt: -1},
			{name: "bind_error", ports: []int{12000, -1}, reason: "endpoint_unavailable", wantCalls: 2, cutAt: -1, errorAt: 2},
			{name: "bind_error_listener", ports: []int{12000, 14000}, reason: "endpoint_unavailable", wantCalls: 2, cutAt: -1, errorAt: 2},
			{name: "cleanup_failed", ports: []int{12000, 14000}, reason: "endpoint_unproved", wantCalls: 2, cutAt: -1, failAt: 1},
			{name: "refusal_cleanup_failed", ports: []int{12000, 14000}, reason: "endpoint_unavailable", wantCalls: 2, cutAt: -1, errorAt: 2, failAt: 1},
			{name: "exhausted", ports: slices.Repeat([]int{12000}, 16), reason: "endpoint_unavailable", wantCalls: 16, cutAt: -1},
			{name: "before_first", reason: "cancelled"},
			{name: "between", ports: []int{12000}, reason: "cancelled", wantCalls: 1, cutAt: 1},
			{name: "bind_error_cut", ports: []int{12000, 14000}, reason: "cancelled", wantCalls: 2, cutAt: 2, errorAt: 2},
			{name: "after_last", ports: []int{12000, 14000}, reason: "cancelled", wantCalls: 2, cutAt: 2},
			{name: "exhausted_cut", ports: slices.Repeat([]int{12000}, 16), reason: "cancelled", wantCalls: 16, cutAt: 16},
			{name: "during_cleanup", ports: []int{12000, 14000}, reason: "cancelled", wantCalls: 2, cutAt: -1, cutAtClose: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if row.cutAt == 0 {
					cancel()
				}
				var given []*drillCountingListener
				calls := 0
				guard, err := allocateDrillPort(ctx, Ports{Postgres: 12000}, Ports{}, func(context.Context) (net.Listener, error) {
					calls++
					drillAssert(t, calls <= len(row.ports), "allocator requested an extra candidate")
					for _, held := range given {
						drillAssert(t, held.closes == 0, "allocator closed a candidate before deciding")
					}
					if calls == row.cutAt {
						cancel()
					}
					var listener net.Listener
					if port := row.ports[calls-1]; port >= 0 {
						fake := drillFixtureListener(port)
						fake.fail = calls == row.failAt
						if row.cutAtClose && calls == 1 {
							fake.onClose = cancel
						}
						given = append(given, fake)
						listener = fake
					}
					if calls == row.errorAt {
						return listener, errors.New("fixture bind failed")
					}
					return listener, nil
				})
				switch row.reason {
				case "":
					drillAssert(t, err == nil && guard != nil && len(given) == 2 && guard.listener == given[1], "allocator did not hand out the selected candidate")
				case "cancelled":
					var cut drillCopyError
					drillAssert(t, guard == nil && errors.As(err, &cut) && cut.reason == "cancelled" &&
						errors.Is(err, context.Canceled), "allocator did not return the typed operation cut")
				default:
					drillAssert(t, guard == nil && err == (drillStartupError{reason: row.reason}), "allocator did not return the fixed refusal")
				}
				drillAssert(t, calls == row.wantCalls, "allocator candidate count changed")
				for _, listener := range given {
					if guard != nil && guard.listener == listener {
						drillAssert(t, listener.closes == 0 && guard.release() == nil, "selected candidate closed before handoff")
					}
					drillAssert(t, listener.closes == 1, "candidate close count differed from one")
				}
			})
		}
	})
}

func drillFixturePorts(base int) Ports {
	return Ports{Postgres: base, ServerAPI: base + 1, ServerHealth: base + 2, ServerMetrics: base + 3,
		WorkerHealth: base + 4, WorkerMetrics: base + 5}
}

func testDrillSourcePorts(t *testing.T) {
	t.Run("source_port", func(t *testing.T) {
		live, kept := drillFixturePorts(12000), drillFixturePorts(13000)
		for _, row := range []struct {
			name string
			port int
		}{
			{"current", live.Postgres}, {"kept", kept.Postgres}, {"non_postgres", live.WorkerMetrics},
			{"current_postgres", live.Postgres},
			{"current_server_api", live.ServerAPI},
			{"current_server_health", live.ServerHealth},
			{"current_server_metrics", live.ServerMetrics},
			{"current_worker_health", live.WorkerHealth},
			{"current_worker_metrics", live.WorkerMetrics},
			{"kept_postgres", kept.Postgres},
			{"kept_server_api", kept.ServerAPI},
			{"kept_server_health", kept.ServerHealth},
			{"kept_server_metrics", kept.ServerMetrics},
			{"kept_worker_health", kept.WorkerHealth},
			{"kept_worker_metrics", kept.WorkerMetrics},
		} {
			t.Run(row.name, func(t *testing.T) {
				excluded, selected := drillFixtureListener(row.port), drillFixtureListener(14000)
				calls := 0
				guard, err := allocateDrillPort(t.Context(), live, kept, func(context.Context) (net.Listener, error) {
					calls++
					if calls == 1 {
						return excluded, nil
					}
					drillAssert(t, calls == 2 && excluded.closes == 0, "excluded port was released before selection")
					return selected, nil
				})
				drillAssert(t, err == nil && guard != nil && guard.endpoint.Port() == 14000 && guard.listener == selected,
					"allocator selected a manifest port")
				drillAssert(t, calls == 2 && excluded.closes == 1 && selected.closes == 0, "excluded candidate close count differed")
				drillAssert(t, guard.release() == nil && selected.closes == 1, "selected candidate could not be released")
			})
		}
	})
}

func testDrillPortBudget(t *testing.T) {
	t.Run("other_owner_busy", func(t *testing.T) {
		held := &drillCountingListener{}
		guard, err := allocateDrillPort(t.Context(), Ports{}, Ports{}, func(ctx context.Context) (net.Listener, error) {
			listener, err := listenDrillCandidate(ctx)
			if err != nil {
				return nil, err
			}
			held.Listener = listener
			return held, nil
		})
		drillAssert(t, err == nil && guard != nil, "real IPv4 loopback candidate bind failed")
		t.Cleanup(func() { _ = guard.release() })
		actual, ok := held.Addr().(*net.TCPAddr)
		drillAssert(t, ok && actual.AddrPort() == guard.endpoint && guard.endpoint.Addr() == netip.MustParseAddr(drillLoopback) &&
			guard.endpoint.Port() >= 1024, "real guard does not hold its exact bound tuple")
		calls := 0
		other, err := allocateDrillPort(t.Context(), Ports{}, Ports{}, func(ctx context.Context) (net.Listener, error) {
			calls++
			drillAssert(t, calls == 1, "conflicting bind was attempted again")
			var config net.ListenConfig
			return config.Listen(ctx, "tcp4", addr(int(guard.endpoint.Port())))
		})
		t.Cleanup(func() { _ = other.release() })
		drillAssert(t, other == nil && err == (drillStartupError{reason: "endpoint_unavailable"}),
			"conflicting bind did not return the fixed refusal")
		drillAssert(t, held.closes == 0 && guard.release() == nil && held.closes == 1, "conflicting bind closed the held guard")
	})
	t.Run("candidate_budget", func(t *testing.T) {
		var given []*drillCountingListener
		guard, err := allocateDrillPort(t.Context(), drillFixturePorts(12000), Ports{}, func(context.Context) (net.Listener, error) {
			drillAssert(t, len(given) < 16, "candidate budget exceeded sixteen binds")
			listener := drillFixtureListener(12000)
			given = append(given, listener)
			return listener, nil
		})
		drillAssert(t, guard == nil && err == (drillStartupError{reason: "endpoint_unavailable"}) &&
			len(given) == 16, "candidate budget did not exhaust at sixteen")
		for _, listener := range given {
			drillAssert(t, listener.closes == 1, "exhausted candidate was not closed once")
		}
	})
}

func testDrillPortContexts(t *testing.T) {
	t.Run("candidate_cut", func(t *testing.T) {
		op, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			select {
			case <-entered:
				cancel()
			case <-op.Done():
			}
		}()
		bindSawCut := false
		guard, err := allocateDrillPort(op, Ports{}, Ports{}, func(ctx context.Context) (net.Listener, error) {
			close(entered)
			<-op.Done()
			bindSawCut = errors.Is(ctx.Err(), context.Canceled)
			return nil, errors.New("fixture bind cut")
		})
		cancel()
		<-done
		var cut drillCopyError
		drillAssert(t, bindSawCut && guard == nil && errors.As(err, &cut) && cut.reason == "cancelled" &&
			errors.Is(err, context.Canceled), "candidate bind did not receive the operation cut")
	})
	t.Run("candidate_step_only", func(t *testing.T) {
		step, cancel := context.WithCancel(t.Context())
		stepCtx := withBindOperation(step, t.Context())
		cancel()
		listener := drillFixtureListener(14000)
		guard, err := allocateDrillPort(bindOperation(stepCtx), Ports{}, Ports{}, func(context.Context) (net.Listener, error) {
			return listener, nil
		})
		drillAssert(t, stepCtx.Err() != nil && err == nil && guard != nil && guard.listener == listener && listener.closes == 0,
			"step cut denied an active operation its guard")
		drillAssert(t, guard.release() == nil && listener.closes == 1, "step cut guard could not be released")
	})
	t.Run("candidate_late_cut", func(t *testing.T) {
		op, cancel := context.WithCancel(t.Context())
		defer cancel()
		held := drillFixtureListener(14000)
		guard, err := allocateDrillPort(op, Ports{}, Ports{}, func(context.Context) (net.Listener, error) {
			cancel()
			return held, nil
		})
		var cut drillCopyError
		drillAssert(t, guard == nil && errors.As(err, &cut) && cut.reason == "cancelled" &&
			errors.Is(err, context.Canceled), "late operation cut escaped with a guard")
		drillAssert(t, held.closes == 1, "late cut candidate was not closed once")
	})
}

func testDrillReleaseOnce(t *testing.T) {
	t.Run("release_twice", func(t *testing.T) {
		listener := drillFixtureListener(14000)
		guard := &drillPortGuard{listener: listener}
		drillAssert(t, guard.release() == nil, "first guard release did not succeed")
		drillAssert(t, guard.release() == (drillStartupError{reason: "endpoint_unproved"}) && listener.closes == 1,
			"second guard release closed the listener again")
	})
	t.Run("release_failed", func(t *testing.T) {
		listener := drillFixtureListener(14000)
		listener.fail = true
		guard := &drillPortGuard{listener: listener}
		drillAssert(t, guard.release() == (drillStartupError{reason: "endpoint_unproved"}), "close failure was not refused")
		drillAssert(t, guard.release() == (drillStartupError{reason: "endpoint_unproved"}) &&
			listener.closes == 1 && guard.listener == nil, "failed close left a live handoff")
	})
}
