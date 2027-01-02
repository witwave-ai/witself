package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	launchUpdateLine = "journal/operations.jsonl"
	launchUpdateTag  = "v0.0.2"
)

// launchUpdateFake stands in for the recovery. A call above the limit fails
// the row, so that a loop without an end cannot hang it.
func launchUpdateFake(t *testing.T, c *serviceCalls, limit int, do func(ctx context.Context, call int) (updateEnd, error)) *int {
	t.Helper()
	calls := 0
	c.update = func(ctx context.Context, _, _ string) (updateEnd, error) {
		calls++
		if calls > limit {
			t.Fatalf("recovery call %d, want at most %d", calls, limit)
		}
		return do(ctx, calls)
	}
	return &calls
}

// launchUpdateEnded closes the line. The fixture has no journal without it.
func launchUpdateEnded(t *testing.T, root string) {
	t.Helper()
	removeMust(t, os.Remove(filepath.Join(root, launchUpdateLine)))
}

// launchUpdateVerbs gives each verb a cell beside an open update line.
func launchUpdateVerbs(t *testing.T, name string, run func(t *testing.T, r RemoveRequest, register bool)) {
	for _, verb := range []string{"start", "register"} {
		t.Run(name+"/"+verb, func(t *testing.T) {
			r := retryFixture(t)
			removeOpenOperation(t, r.Root, "update")
			synctest.Test(t, func(t *testing.T) { run(t, r, verb == "register") })
		})
	}
}

func TestLaunchUpdateTakenBack(t *testing.T) {
	launchUpdateVerbs(t, "ended", func(t *testing.T, r RemoveRequest, register bool) {
		var n launchWaitTrace
		c := launchWaitCalls(t, r, &n)
		calls := launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
			launchUpdateEnded(t, r.Root)
			return updateEnd{entered: true, held: true, program: launchUpdateTag}, nil
		})
		got, err := c.run(t.Context(), r.Root, register)
		launchWaitCheck(t, r, n, register, false, 2, 1, 0, got, err)
		if *calls != 1 {
			t.Fatalf("recovery calls = %d, want 1", *calls)
		}
	})
	// Only the data folder or its mark is missing, as between two moves of an
	// update. The line alone decides that there is something to recover.
	for _, name := range []string{"pg", "pg/PG_VERSION"} {
		launchUpdateVerbs(t, "missing_"+filepath.Base(name), func(t *testing.T, r RemoveRequest, register bool) {
			removeMust(t, os.RemoveAll(filepath.Join(r.Root, name)))
			var n launchWaitTrace
			c := launchWaitCalls(t, r, &n)
			calls := launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				launchUpdateEnded(t, r.Root)
				return updateEnd{entered: true}, nil
			})
			got, err := c.run(t.Context(), r.Root, register)
			if *calls != 1 {
				t.Fatalf("recovery calls = %d, want 1", *calls)
			}
			launchWaitCheck(t, r, n, register, false, 2, 1, 0, got, err)
		})
	}
	launchUpdateVerbs(t, "busy_twice", func(t *testing.T, r RemoveRequest, register bool) {
		var n launchWaitTrace
		c := launchWaitCalls(t, r, &n)
		calls := launchUpdateFake(t, &c, 3, func(_ context.Context, call int) (updateEnd, error) {
			if call < 3 {
				return updateEnd{}, trust.ReasonInstallationBusy
			}
			launchUpdateEnded(t, r.Root)
			return updateEnd{entered: true}, nil
		})
		got, err := c.run(t.Context(), r.Root, register)
		if *calls != 3 || n.pauses != 2 {
			t.Fatalf("busy recovery: %d calls and %d pauses, want 3 and 2", *calls, n.pauses)
		}
		launchWaitCheck(t, r, n, register, false, 4, 1, 2, got, err)
	})
}

func TestLaunchUpdateArguments(t *testing.T) {
	launchUpdateVerbs(t, "alias", func(t *testing.T, r RemoveRequest, register bool) {
		alias := filepath.Join(t.TempDir(), "alias")
		removeMust(t, os.Symlink(filepath.Dir(r.Root), alias))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var n launchWaitTrace
		c := launchWaitCalls(t, r, &n)
		calls := 0
		c.update = func(given context.Context, root, id string) (updateEnd, error) {
			calls++
			if given != ctx {
				t.Error("the recovery did not get the caller's own context")
			}
			if _, limited := given.Deadline(); limited {
				t.Error("the recovery got a deadline")
			}
			if root != r.Root {
				t.Error("the recovery did not get the physical root")
			}
			if id != r.InstallationID {
				t.Errorf("the recovery expects the installation %q", id)
			}
			launchUpdateEnded(t, r.Root)
			return updateEnd{entered: true}, nil
		}
		got, err := c.run(ctx, filepath.Join(alias, filepath.Base(r.Root)), register)
		if calls != 1 {
			t.Fatalf("recovery calls = %d, want 1", calls)
		}
		launchWaitCheck(t, r, n, register, false, 2, 1, 0, got, err)
	})
}

// A finished update leaves another generation than the first status saw. The
// launch asks for the generation behind its loop, so nothing is chosen again.
func TestLaunchUpdateFinished(t *testing.T) {
	root, activate := repairFixtureWithSuccessor(t)
	source := serviceActiveRecord(t, root).Generation
	journal := fixtureBytes(t, filepath.Join(root, launchUpdateLine))
	removeOpenOperation(t, root, "update")
	c := serviceDefaults()
	c.closeRange = func(uint, uint, uint) error { return nil }
	c.pause = func(context.Context, time.Duration) { t.Fatal("a finished update made the launch wait") }
	var target string
	calls := launchUpdateFake(t, &c, 1, func(ctx context.Context, _ int) (updateEnd, error) {
		target = activate().Generation
		_, err := trust.Republish(ctx, root, removeID, repairFixtureAdmit)
		removeMust(t, err)
		serviceWriteBinding(t, root, serviceActiveRecord(t, root))
		removeWrite(t, root, launchUpdateLine, journal)
		return updateEnd{entered: true}, nil
	})
	execs := 0
	c.exec = func(host string, args, _ []string) error {
		execs++
		if entry := filepath.Join(root, repairEntryName); host != entry || len(args) != 1 || args[0] != entry {
			t.Error("the start did not hand over to the entry")
		}
		return errors.New("synthetic handoff")
	}
	got, err := c.run(t.Context(), root, false)
	want := ServiceResult{InstallationID: removeID, DescriptorKind: ServiceDescriptorCut, MayHaveChanged: true}
	if err != ServiceExecFailed || got != want || execs != 1 || *calls != 1 {
		t.Fatalf("start behind a finished update: %v, %+v, %d execs, %d recoveries", err, got, execs, *calls)
	}
	if target == "" || target == source {
		t.Fatal("the fixture's update chose no other generation")
	}
	text, err := filepath.Rel(root, fixtureServiceMember(root, target))
	removeMust(t, err)
	repairEntryIs(t, root, text)
	binding, kind, err := readServiceBinding(root)
	if err != nil || kind != bindingRecord || binding.Generation != target {
		t.Fatal("the binding does not name the successor")
	}
}

// Without an open update line a launch answers as it does without the member,
// and takes no lock that it does not take today.
func TestLaunchUpdateNothing(t *testing.T) {
	for _, row := range []struct {
		state  string
		reason ServiceReason // Not for clean, which launchWaitCheck reads.
	}{
		{"clean", ""}, {"install", ServiceUnfinished}, {"incomplete", ServiceUnfinished}, {"retained", ServiceUnfinished},
		{"no_data", ServiceUnfinished}, {"no_mark", ServiceUnfinished}, {"fence", ServiceStateRefused}, {"busy", ServiceBusy},
	} {
		state := row.state
		for _, verb := range []string{"start", "register"} {
			if state == "fence" && verb == "register" {
				continue
			}
			t.Run(state+"/"+verb, func(t *testing.T) {
				register := verb == "register"
				launch := func(member bool) (ServiceResult, launchWaitTrace, error) {
					r := retryFixture(t)
					switch state {
					case "install":
						removeOpenOperation(t, r.Root, "install")
					case "incomplete", "retained":
						var m localcell.Manifest
						removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, "manifest.json")), &m))
						m.RemovalRetained = state == "retained"
						m.Installed = m.RemovalRetained
						removeJSON(t, r.Root, "manifest.json", m)
					case "no_data":
						removeMust(t, os.RemoveAll(filepath.Join(r.Root, "pg")))
					case "no_mark":
						removeMust(t, os.Remove(filepath.Join(r.Root, "pg", "PG_VERSION")))
					case "fence":
						removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
						removeJSON(t, r.Root, "journal/maintenance.json", map[string]any{"generation": 1, "operation_id": "update-1", "since": "2026-01-01T00:00:00Z"})
					case "busy":
						removeOpenOperation(t, r.Root, "update")
						removeHeld(t, r.Root, ".owner.lock")
					}
					before := removeSnapshot(t, r.Root)
					var n launchWaitTrace
					var got ServiceResult
					var err error
					synctest.Test(t, func(t *testing.T) {
						c := launchWaitCalls(t, r, &n)
						if member {
							c.update = func(context.Context, string, string) (updateEnd, error) {
								t.Fatal("a recovery ran where there is none to run")
								return updateEnd{}, nil
							}
						}
						got, err = c.run(t.Context(), r.Root, register)
						if state == "clean" {
							launchWaitCheck(t, r, n, register, false, 1, 1, 0, got, err)
						}
					})
					if state != "clean" && state != "fence" && !maps.Equal(before, removeSnapshot(t, r.Root)) {
						t.Fatal("the refusal changed the installation")
					}
					return got, n, err
				}
				want, wantTrace, wantErr := launch(false)
				if state != "clean" && wantErr != row.reason {
					t.Fatalf("the launch without the member gives %v, want %v", wantErr, row.reason)
				}
				got, trace, err := launch(true)
				want.UpdateOpen = state == "busy"
				if got != want || err != wantErr || trace != wantTrace {
					t.Fatalf("with the member %+v, %v, %+v, want %+v, %v, %+v", got, err, trace, want, wantErr, wantTrace)
				}
			})
		}
	}
}

// launchUpdateRow is one launch that the loop or finished refuses beside an
// update. The fake's calls are the only ones that may change the tree.
type launchUpdateRow struct {
	name string
	// do is the recovery, and status changes what the launch reads. Both get
	// the number of the call.
	do     func(t *testing.T, r RemoveRequest, call int) (updateEnd, error)
	status func(t *testing.T, r RemoveRequest, call int, s *StatusResult)
	// held keeps the operation busy for this many pauses.
	clean, unnamed, looked          bool
	held, updates, statuses, pauses int
	reason                          ServiceReason
	want                            ServiceResult
}

func TestLaunchUpdateRefused(t *testing.T) {
	stays := func(end updateEnd, err error) func(*testing.T, RemoveRequest, int) (updateEnd, error) {
		return func(*testing.T, RemoveRequest, int) (updateEnd, error) { return end, err }
	}
	ends := func(end updateEnd, err error) func(*testing.T, RemoveRequest, int) (updateEnd, error) {
		return func(t *testing.T, r RemoveRequest, _ int) (updateEnd, error) {
			launchUpdateEnded(t, r.Root)
			return end, err
		}
	}
	other := func(_ *testing.T, _ RemoveRequest, call int, s *StatusResult) {
		if call == 2 {
			s.InstallationID = "lc_bbcdefghijklmnop"
		}
	}
	busy, failure := trust.ReasonInstallationBusy, errors.New("letting go failed")
	entered := updateEnd{entered: true}
	full := updateEnd{entered: true, held: true, program: launchUpdateTag}
	open, changed := ServiceResult{UpdateOpen: true}, ServiceResult{MayHaveChanged: true}
	both := ServiceResult{UpdateOpen: true, MayHaveChanged: true}
	for _, row := range []launchUpdateRow{
		{name: "busy_always", do: stays(updateEnd{}, busy), updates: 21, statuses: 21, pauses: 20, reason: ServiceUnfinished, want: open},
		// The pauses for the busy operation and for the recovery are the same 20.
		{name: "one_budget", do: stays(updateEnd{}, busy), held: 15, updates: 6, statuses: 21, pauses: 20, reason: ServiceUnfinished, want: open},
		{name: "once", do: stays(entered, nil), updates: 1, statuses: 2, reason: ServiceUnfinished, want: both},
		{name: "busy_after_entry", do: stays(entered, busy), updates: 1, statuses: 2, reason: ServiceUnfinished, want: both},
		// The status is clean here, so nothing but the error refuses.
		{name: "error_beside_clean", do: ends(full, failure), updates: 1, statuses: 2, reason: ServiceUnfinished, want: changed},
		{name: "other_installation", do: stays(full, nil), status: other, updates: 1, statuses: 2, reason: ServiceConflict, want: changed},
		{name: "other_installation_error", do: stays(full, failure), status: other, updates: 1, statuses: 2, reason: ServiceConflict, want: changed},
		{name: "no_installation", unnamed: true, statuses: 1, reason: ServiceUnfinished, want: open,
			status: func(_ *testing.T, _ RemoveRequest, _ int, s *StatusResult) { s.InstallationID = "" }},
		{name: "opened_later", clean: true, looked: true, statuses: 1, reason: ServiceUnfinished, want: open,
			status: func(t *testing.T, r RemoveRequest, _ int, _ *StatusResult) { removeOpenOperation(t, r.Root, "update") }},
		{name: "held", do: stays(updateEnd{entered: true, held: true}, nil), updates: 1, statuses: 2, reason: ServiceUnfinished,
			want: ServiceResult{UpdateOpen: true, UpdateHeld: true, MayHaveChanged: true}},
		{name: "unreadable", do: stays(updateEnd{program: launchUpdateTag}, failure), updates: 1, statuses: 2, reason: ServiceUnfinished,
			want: ServiceResult{UpdateOpen: true, UpdateProgram: launchUpdateTag}},
	} {
		for _, verb := range []string{"start", "register"} {
			t.Run(row.name+"/"+verb, func(t *testing.T) {
				r := retryFixture(t)
				if !row.clean {
					removeOpenOperation(t, r.Root, "update")
				}
				synctest.Test(t, func(t *testing.T) { launchUpdateRefusal(t, r, row, verb == "register") })
			})
		}
	}
}

func launchUpdateRefusal(t *testing.T, r RemoveRequest, row launchUpdateRow, register bool) {
	var n launchWaitTrace
	c := launchWaitCalls(t, r, &n)
	before := removeSnapshot(t, r.Root)
	calls := launchUpdateFake(t, &c, row.updates, func(_ context.Context, call int) (updateEnd, error) {
		end, err := row.do(t, r, call)
		before = removeSnapshot(t, r.Root)
		return end, err
	})
	status, pause := c.status, c.pause
	c.status = func(ctx context.Context, root string) (StatusResult, error) {
		s, err := status(ctx, root)
		if row.status != nil {
			row.status(t, r, n.statuses, &s)
			before = removeSnapshot(t, r.Root)
		}
		return s, err
	}
	if row.held > 0 {
		guard := retryOperation(t, r.Root)
		c.pause = func(ctx context.Context, d time.Duration) {
			pause(ctx, d)
			if n.pauses == row.held {
				removeMust(t, guard.Close())
			}
		}
	}
	start := time.Now()
	got, err := c.run(t.Context(), r.Root, register)
	want := launchWaitTrace{statuses: row.statuses, retryCounts: retryCounts{pauses: row.pauses}}
	result := row.want
	if !row.unnamed {
		result.InstallationID = r.InstallationID
	}
	if row.looked {
		result.DescriptorKind = ServiceDescriptorNone
		if register {
			want.managers = 1
		}
	}
	if *calls != row.updates || n.pauses != row.pauses {
		t.Fatalf("%d recoveries and %d pauses, want %d and %d", *calls, n.pauses, row.updates, row.pauses)
	}
	if err != row.reason {
		t.Fatalf("refusal = %v, want %v", err, row.reason)
	}
	if got != result {
		t.Fatalf("result = %+v, want %+v", got, result)
	}
	if n != want {
		t.Fatalf("launch phases %+v, want %+v", n, want)
	}
	if time.Since(start) != time.Duration(row.pauses)*launchWaitTick {
		t.Fatal("the launch waited outside its pauses")
	}
	if !maps.Equal(before, removeSnapshot(t, r.Root)) {
		t.Fatal("the refused launch changed the installation")
	}
}

func TestLaunchUpdateCanceled(t *testing.T) {
	for _, entered := range []bool{true, false} {
		launchUpdateVerbs(t, fmt.Sprintf("entered=%t", entered), func(t *testing.T, r RemoveRequest, register bool) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var n launchWaitTrace
			c := launchWaitCalls(t, r, &n)
			launchUpdateFake(t, &c, 1, func(given context.Context, _ int) (updateEnd, error) {
				cancel()
				return updateEnd{entered: entered, held: true, program: launchUpdateTag}, given.Err()
			})
			got, err := c.run(ctx, r.Root, register)
			if want := (ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: entered}); err != ServiceCancelled || got != want {
				t.Fatalf("canceled recovery gives %v and %+v, want %+v", err, got, want)
			}
			n = launchWaitTrace{}
			c = launchWaitCalls(t, r, &n)
			launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
				launchUpdateEnded(t, r.Root)
				return updateEnd{entered: true}, nil
			})
			got, err = c.run(t.Context(), r.Root, register)
			launchWaitCheck(t, r, n, register, false, 2, 1, 0, got, err)
		})
	}
}

// Two later places set MayHaveChanged anew. The recovery's change stays.
func TestLaunchUpdateChanged(t *testing.T) {
	launchUpdateVerbs(t, "prepare_busy", func(t *testing.T, r RemoveRequest, register bool) {
		var n retryCounts
		c := n.calls(t, nil)
		launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
			launchUpdateEnded(t, r.Root)
			return updateEnd{entered: true}, nil
		})
		prepare := c.prepare
		c.prepare = func(ctx context.Context, root, id string) error {
			removeHeld(t, root, ".service-host.lock")
			err := prepare(ctx, root, id)
			if !errors.Is(err, trust.ReasonInstallationBusy) {
				t.Fatalf("preparation beside a held host lock gives %v", err)
			}
			return err
		}
		got, err := c.run(t.Context(), r.Root, register)
		want := ServiceResult{InstallationID: r.InstallationID, DescriptorKind: ServiceDescriptorNone, MayHaveChanged: true}
		if err != ServiceBusy || got != want || n.prepares != 1 {
			t.Fatalf("busy preparation behind a recovery gives %v and %+v, want %+v", err, got, want)
		}
	})
	t.Run("already_healthy", func(t *testing.T) {
		r := retryFixture(t)
		synctest.Test(t, func(t *testing.T) {
			var n retryCounts
			c := n.calls(t, func(int) localcell.ServiceObservation {
				return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
			})
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				return localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: serviceActiveRecord(t, r.Root).Generation}, nil
			}
			c.status = func(context.Context, string) (StatusResult, error) {
				return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
			}
			_, err := c.run(t.Context(), r.Root, true)
			removeMust(t, err)
			healthy := ServiceResult{InstallationID: r.InstallationID, DescriptorKind: ServiceDescriptorCut, Endpoint: "ready", AlreadyHealthy: true}
			if got, err := c.run(t.Context(), r.Root, true); err != nil || got != healthy {
				t.Fatalf("healthy repeat without a recovery gives %v and %+v, want %+v", err, got, healthy)
			}
			removeOpenOperation(t, r.Root, "update")
			calls := launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
				launchUpdateEnded(t, r.Root)
				return updateEnd{entered: true}, nil
			})
			running, statuses := c.status, 0
			c.status = func(ctx context.Context, root string) (StatusResult, error) {
				if statuses++; statuses == 1 {
					return StatusResult{InstallationID: r.InstallationID, State: "unfinished"}, nil
				}
				return running(ctx, root)
			}
			healthy.MayHaveChanged = true
			if got, err := c.run(t.Context(), r.Root, true); err != nil || got != healthy || *calls != 1 {
				t.Fatalf("healthy repeat behind a recovery gives %v and %+v, want %+v", err, got, healthy)
			}
		})
	})
}

// The three members come from one look at the end, for three reasons alone.
func TestLaunchUpdateMembers(t *testing.T) {
	full := updateEnd{entered: true, held: true, program: launchUpdateTag}
	for _, reason := range []ServiceReason{ServiceUnfinished, ServiceBusy, ServiceRegisteredUnhealthy} {
		for _, verb := range []string{"start", "register"} {
			if reason == ServiceRegisteredUnhealthy && verb == "start" {
				continue // Only a registration looks at the host's health.
			}
			for _, open := range []bool{true, false} {
				for _, member := range []bool{true, false} {
					if !open && !member {
						continue
					}
					t.Run(fmt.Sprintf("%s/%s/open=%t,member=%t", string(reason), verb, open, member), func(t *testing.T) {
						r := retryFixture(t)
						if member || reason == ServiceUnfinished {
							removeOpenOperation(t, r.Root, "update")
						}
						synctest.Test(t, func(t *testing.T) {
							launchUpdateMembers(t, r, reason, verb == "register", open, member, full)
						})
					})
				}
			}
		}
	}
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprintf("ended_after_apply/open=%t", open), func(t *testing.T) {
			r := retryFixture(t)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var n launchWaitTrace
				c := launchWaitCalls(t, r, &n)
				launchUpdateFake(t, &c, 0, nil)
				launchUpdateApply(&c, func() {
					if open {
						removeOpenOperation(t, r.Root, "update")
					}
					cancel()
				})
				got, err := c.run(ctx, r.Root, true)
				want := ServiceResult{InstallationID: r.InstallationID, DescriptorKind: ServiceDescriptorNone, MayHaveChanged: true, UpdateOpen: open}
				if err != ServiceRegisteredUnhealthy || got != want {
					t.Fatalf("a registration that ends after Apply gives %v and %+v, want %+v", err, got, want)
				}
			})
		})
	}
}

// launchUpdateApply runs after behind each successful Apply.
func launchUpdateApply(c *serviceCalls, after func()) {
	manager := c.manager
	c.manager = func() localcell.ServiceAdapter {
		m := manager().(retryManager)
		apply := m.apply
		m.apply = func(p localcell.ServicePlan) error {
			err := apply(p)
			after()
			return err
		}
		return m
	}
}

func launchUpdateMembers(t *testing.T, r RemoveRequest, reason ServiceReason, register, open, member bool, end updateEnd) {
	var n launchWaitTrace
	c := launchWaitCalls(t, r, &n)
	// What the row leaves behind: an open line or none, and for busy a held
	// operation as well.
	leave := func() {
		_ = os.Remove(filepath.Join(r.Root, launchUpdateLine))
		if open && reason != ServiceRegisteredUnhealthy {
			removeOpenOperation(t, r.Root, "update")
		}
		if reason == ServiceBusy {
			retryOperation(t, r.Root)
		}
	}
	if member {
		launchUpdateFake(t, &c, 1, func(context.Context, int) (updateEnd, error) {
			leave()
			if reason == ServiceUnfinished && !open {
				return end, errors.New("letting go failed")
			}
			return end, nil
		})
	} else {
		leave()
	}
	if reason == ServiceRegisteredUnhealthy {
		c.mainPID = func(context.Context, string) int { return unitFailed }
		launchUpdateApply(&c, func() {
			if open {
				removeOpenOperation(t, r.Root, "update")
			}
		})
	}
	got, err := c.run(t.Context(), r.Root, register)
	want := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: member || reason == ServiceRegisteredUnhealthy}
	if register && reason == ServiceBusy || reason == ServiceRegisteredUnhealthy {
		want.DescriptorKind = ServiceDescriptorNone
	}
	if open && member {
		want.UpdateOpen, want.UpdateHeld, want.UpdateProgram = true, end.held, end.program
	}
	if err != reason || got != want {
		t.Fatalf("launch gives %v and %+v, want %v and %+v", err, got, reason, want)
	}
}

func TestUpdateEndOf(t *testing.T) {
	for _, row := range []struct {
		name    string
		entered bool
		token   update.ResultToken
		reason  update.ResultReason
		target  string
		want    updateEnd
	}{
		{"held", true, update.ResultHeld, update.ReasonActivationPending, "", updateEnd{entered: true, held: true}},
		{"unreadable_tag", false, update.ResultUnfinished, update.ReasonRecordsNotReadable, launchUpdateTag, updateEnd{program: launchUpdateTag}},
		{"unreadable_no_tag", false, update.ResultUnfinished, update.ReasonRecordsNotReadable, "", updateEnd{}},
		{"other_reason_tag", true, update.ResultUnfinished, update.ReasonStateUnclear, launchUpdateTag, updateEnd{entered: true}},
		{"not_entered", false, update.ResultUnfinished, update.ReasonBusy, "", updateEnd{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := updateEndOf(row.entered, row.token, row.reason, row.target); got != row.want {
				t.Fatalf("end = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestRecoveringCalls(t *testing.T) {
	if serviceDefaults().update != nil {
		t.Error("the shipped calls recover an update")
	}
	if recoveringCalls("", nil).update != nil {
		t.Error("a development build recovers an update")
	}
	if recoveringCalls(launchUpdateTag, nil).update == nil {
		t.Error("a release build does not recover an update")
	}
}

// launchRealUpdate runs a launch with the real recovery and nothing launched.
func launchRealUpdate(t *testing.T, root, tag string, register bool, recovering func() func()) (got ServiceResult, pauses, execs int, err error) {
	t.Helper()
	c := recoveringCalls(tag, recovering)
	c.closeRange = func(uint, uint, uint) error { return nil }
	c.exec = func(string, []string, []string) error { execs++; return errors.New("synthetic handoff") }
	c.manager = func() localcell.ServiceAdapter { t.Fatal("the launch asked the service manager"); return nil }
	c.pause = func(context.Context, time.Duration) {
		if pauses++; pauses > 20 {
			t.Fatal("the launch paused more often than its budget")
		}
	}
	got, err = c.run(t.Context(), root, register)
	return got, pauses, execs, err
}

func TestLaunchUpdateReal(t *testing.T) {
	// counted requires that each try has ended before the next one begins.
	counted := func(t *testing.T, begun *int) func() func() {
		running := false
		return func() func() {
			if running {
				t.Error("a recovery began before the last one was done")
			}
			running = true
			*begun++
			return func() { running = false }
		}
	}
	for _, verb := range []string{"start", "register"} {
		register := verb == "register"
		for _, row := range []struct {
			name, tag, held string
			begun, pauses   int
			open            bool
		}{
			{"host_lock_held", launchUpdateTag, ".service-host.lock", 21, 20, true},
			{"records_missing", launchUpdateTag, "", 1, 0, true},
			{"development", "", "", 0, 0, false},
		} {
			t.Run(row.name+"/"+verb, func(t *testing.T) {
				root, _, _ := updateFixture(t, false)
				removeOpenOperation(t, root, "update")
				if row.held != "" {
					removeHeld(t, root, row.held)
				}
				before := removeSnapshot(t, root)
				begun := 0
				got, pauses, execs, err := launchRealUpdate(t, root, row.tag, register, counted(t, &begun))
				if begun != row.begun || pauses != row.pauses || execs != 0 {
					t.Fatalf("%d recoveries, %d pauses, %d execs, want %d, %d, 0", begun, pauses, execs, row.begun, row.pauses)
				}
				if want := (ServiceResult{InstallationID: removeID, UpdateOpen: row.open}); err != ServiceUnfinished || got != want {
					t.Fatalf("launch gives %v and %+v, want %+v", err, got, want)
				}
				if !maps.Equal(before, removeSnapshot(t, root)) {
					t.Fatal("the launch changed the installation")
				}
				checkUpdateLocksReleased(t, root, row.held)
			})
		}
	}
	t.Run("no_update", func(t *testing.T) {
		root, _, _ := updateFixture(t, false)
		begun := 0
		_, pauses, execs, err := launchRealUpdate(t, root, launchUpdateTag, false, counted(t, &begun))
		if err != ServiceExecFailed || begun != 0 || pauses != 0 || execs != 1 {
			t.Fatalf("start without an update gives %v, %d recoveries, %d pauses, %d execs", err, begun, pauses, execs)
		}
	})
}

// The two entrances themselves. The line has no records, so nothing is paused
// or launched. Only a registration reads the record of its unit.
func TestRecoveringEntrances(t *testing.T) {
	for name, launch := range map[string]func(context.Context, string, string, func() func()) (ServiceResult, error){
		"start": StartAndRecover, "register": RegisterAndRecover,
	} {
		for tag, want := range map[string]int{launchUpdateTag: 1, "": 0} {
			t.Run(fmt.Sprintf("open/%s/calls=%d", name, want), func(t *testing.T) {
				root, _, _ := updateFixture(t, false)
				removeOpenOperation(t, root, "update")
				begun := 0
				got, err := launch(t.Context(), root, tag, func() func() { begun++; return func() {} })
				if result := (ServiceResult{InstallationID: removeID, UpdateOpen: want == 1}); err != ServiceUnfinished || got != result || begun != want {
					t.Fatalf("the entrance gives %v, %+v and %d recoveries, want %+v and %d", err, got, begun, result, want)
				}
			})
		}
		t.Run("verb/"+name, func(t *testing.T) {
			r := retryFixture(t)
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			removeJSON(t, r.Root, "journal/maintenance.json", map[string]any{"generation": 1, "operation_id": "update-1", "since": "2026-01-01T00:00:00Z"})
			removeWrite(t, r.Root, registrationRecord, []byte("no record of this release"))
			want := ServiceStateRefused
			if name == "register" {
				want = ServiceConflict
			}
			if _, err := launch(t.Context(), r.Root, launchUpdateTag, nil); err != want {
				t.Fatalf("the entrance gives %v, want %v", err, want)
			}
		})
	}
}

// The member alone, without a launch and without a caller that wants to say
// that a recovery begins.
func TestLaunchUpdateMemberReal(t *testing.T) {
	const line = `{"operation":"update","step":"operation","state":"%s","at":"2026-12-01T00:00:00Z"%s}` + "\n"
	for _, row := range []struct {
		name, id, journal string
		want              updateEnd
		refused, ended    bool
		refusal           error
	}{
		{name: "ended", id: removeID, ended: true, refused: true, refusal: context.Canceled},
		{name: "idle", id: removeID, want: updateEnd{entered: true}},
		{name: "other_installation", id: "lc_bbcdefghijklmnop", refused: true, refusal: trust.ReasonInstallationInvalid},
		{name: "failed", id: removeID, journal: fmt.Sprintf(line+line, "started", `,"update_id":"update-1"`, "done", ""), want: updateEnd{entered: true}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			if row.journal != "" {
				removeWrite(t, root, launchUpdateLine, []byte(row.journal))
			}
			before := removeSnapshot(t, root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.ended {
				cancel()
			}
			got, err := recoveringCalls(launchUpdateTag, nil).update(ctx, root, row.id)
			if got != row.want || (err != nil) != row.refused || row.refusal != nil && err != row.refusal {
				t.Fatalf("the member gives %+v and %v, want %+v, refused=%t", got, err, row.want, row.refused)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatal("the recovery changed the installation")
			}
			checkUpdateLocksReleased(t, root, "")
		})
	}
}
