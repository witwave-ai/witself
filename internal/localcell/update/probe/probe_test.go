package probe

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const (
	fixtureCore = 37
	fixtureSync = 11
)

type probeCalls struct {
	takes, acquisitions, checks, sends int
}

func fixtureRequest(role string, calls *probeCalls) Request {
	process := Process{Role: role, Image: "candidate-image", Instance: "private-instance"}
	binding := Binding{
		Installation: "installation", Operation: "operation", Attempt: "attempt_abcdefghijklmnop",
		Challenge: "challenge", Generation: 2, Process: process,
		Candidate: Candidate{
			Identity: "candidate", Database: "copy", Role: "proof_reader",
			DefaultAccount: "fixture-account", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		},
	}
	deadline := time.Now().Add(time.Minute)
	return Request{
		Deadline: deadline, HoldDeadline: deadline.Add(time.Minute),
		Binding: binding, Process: process, Core: fixtureCore, Sync: fixtureSync,
		Channel: Channel{
			TakeGrant: func(context.Context) (Grant, error) {
				calls.takes++
				return Grant{Binding: binding, Expires: deadline}, nil
			},
			CheckCurrent: func(context.Context, Binding) bool {
				calls.checks++
				return true
			},
			SendAnswer: func(context.Context, Answer) error {
				calls.sends++
				return nil
			},
			NextRequest: func(context.Context) (HoldRequest, error) { return HoldRequest{Kind: RequestRelease}, nil },
			SendSample:  func(context.Context, Sample) error { return nil },
		},
		Acquire: func(context.Context) (Session, error) {
			calls.acquisitions++
			return Session{}, nil
		},
	}
}

func TestRestrictedProbeGrantBudget(t *testing.T) {
	for _, row := range []struct {
		name      string
		grantTime time.Duration
		check     func(t *testing.T, deadline, granted, expires time.Time)
	}{
		{"starts_after_grant", time.Minute, func(t *testing.T, deadline, granted, _ time.Time) {
			if deadline.Before(granted.Add(updateProbeTimeout)) {
				t.Fatal("acquisition lost part of its budget while waiting for the grant")
			}
		}},
		{"bounds_acquisition", time.Minute, func(t *testing.T, deadline, _, _ time.Time) {
			if deadline.After(time.Now().Add(updateProbeTimeout)) {
				t.Fatal("acquisition exceeded the five-second budget")
			}
		}},
		{"earlier_grant_expiry", 2 * time.Second, func(t *testing.T, deadline, _, expires time.Time) {
			if !deadline.Equal(expires) {
				t.Fatal("acquisition deadline did not honor the earlier grant expiry")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(ServerRole, &calls)
			ctx, cancel := context.WithDeadline(t.Context(), request.HoldDeadline)
			defer cancel()
			var granted, expires time.Time
			request.Channel.TakeGrant = func(context.Context) (Grant, error) {
				time.Sleep(20 * time.Millisecond)
				granted = time.Now()
				expires = granted.Add(row.grantTime)
				return Grant{Binding: request.Binding, Expires: expires}, nil
			}
			request.Acquire = func(ctx context.Context) (Session, error) {
				calls.acquisitions++
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("acquisition lacked a deadline")
				}
				row.check(t, deadline, granted, expires)
				return Session{}, nil
			}
			if got := Run(ctx, ServerRole, request); got != AcquisitionFailed || calls.acquisitions != 1 {
				t.Fatalf("probe outcome = %d with %d acquisitions, want one acquisition", got, calls.acquisitions)
			}
		})
	}
}

func TestRestrictedProbeBindingIdentifiers(t *testing.T) {
	for _, row := range []struct {
		name, operation, attempt string
		generation               uint64
		want                     Outcome
	}{
		{"lower_limits", "a", "attempt_az27az27az27az27", 2, AcquisitionFailed},
		{"upper_limits", strings.Repeat("z", 128), "attempt_zzzzzzzzzzzzzzzz", math.MaxInt, AcquisitionFailed},
		{"empty_operation", "", "attempt_abcdefghijklmnop", 2, Refused},
		{"operation_over_limit", strings.Repeat("a", 129), "attempt_abcdefghijklmnop", 2, Refused},
		{"operation_alphabet", "operation.name", "attempt_abcdefghijklmnop", 2, Refused},
		{"generation_under_limit", "operation", "attempt_abcdefghijklmnop", 1, Refused},
		{"generation_over_limit", "operation", "attempt_abcdefghijklmnop", uint64(math.MaxInt) + 1, Refused},
		{"attempt_prefix", "operation", "attempt-abcdefghijklmnop", 2, Refused},
		{"attempt_under_length", "operation", "attempt_abcdefghijklmno", 2, Refused},
		{"attempt_over_length", "operation", "attempt_abcdefghijklmnopq", 2, Refused},
		{"attempt_alphabet", "operation", "attempt_abcdefghijklmn01", 2, Refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(ServerRole, &calls)
			request.Binding.Operation, request.Binding.Generation, request.Binding.Attempt = row.operation, row.generation, row.attempt
			request.Channel.TakeGrant = func(context.Context) (Grant, error) {
				calls.takes++
				return Grant{Binding: request.Binding, Expires: request.Deadline}, nil
			}
			ctx, cancel := context.WithDeadline(t.Context(), request.HoldDeadline)
			defer cancel()
			if got := Run(ctx, ServerRole, request); got != row.want {
				t.Fatalf("matching binding outcome = %d, want %d", got, row.want)
			}
			wantAcquisitions := 0
			if row.want == AcquisitionFailed {
				wantAcquisitions = 1
			}
			if calls != (probeCalls{takes: 1, acquisitions: wantAcquisitions}) {
				t.Fatalf("matching binding effects = %+v, want one take and %d acquisitions", calls, wantAcquisitions)
			}
		})
	}
}

func TestRestrictedProbeRoles(t *testing.T) {
	roles := []string{ServerRole, WorkerRole}
	for _, declared := range roles {
		for _, process := range roles {
			for _, binding := range roles {
				for _, grant := range roles {
					name := fmt.Sprintf("declared_%s/process_%s/binding_%s/grant_%s", declared, process, binding, grant)
					t.Run(name, func(t *testing.T) {
						var calls probeCalls
						request := fixtureRequest(grant, &calls)
						request.Process.Role = process
						request.Binding.Process.Role = binding
						ctx, cancel := context.WithDeadline(t.Context(), request.Deadline)
						defer cancel()

						want, effects := Refused, probeCalls{}
						if declared == process && declared == binding {
							effects.takes = 1
							if declared == grant {
								want = AcquisitionFailed
								effects.acquisitions = 1
							}
						}
						if got := Run(ctx, declared, request); got != want {
							t.Errorf("role outcome = %d, want %d", got, want)
						}
						if calls != effects {
							t.Errorf("role effects = %+v, want %+v", calls, effects)
						}
					})
				}
			}
		}
	}
	for _, role := range []string{"", "migrator"} {
		t.Run("outside_role_list_"+role, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(role, &calls)
			ctx, cancel := context.WithDeadline(t.Context(), request.Deadline)
			defer cancel()
			if got := Run(ctx, role, request); got != Refused {
				t.Errorf("unlisted role outcome = %d, want refused", got)
			}
			if calls != (probeCalls{}) {
				t.Errorf("unlisted role used private operations: %+v", calls)
			}
		})
	}
}

func TestRestrictedProbeInvalidSchema(t *testing.T) {
	for _, row := range []struct {
		name       string
		core, sync int
	}{
		{"zero_core", 0, fixtureSync},
		{"negative_core", -1, fixtureSync},
		{"zero_sync", fixtureCore, 0},
		{"negative_sync", fixtureCore, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(WorkerRole, &calls)
			request.Core, request.Sync = row.core, row.sync
			ctx, cancel := context.WithDeadline(t.Context(), request.Deadline)
			defer cancel()
			if got := Run(ctx, WorkerRole, request); got != Refused {
				t.Errorf("invalid schema outcome = %d, want refused", got)
			}
			if calls != (probeCalls{}) {
				t.Errorf("invalid schema used private operations: %+v", calls)
			}
		})
	}
}
