package probe

import (
	"context"
	"fmt"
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
		Installation: "installation", Operation: "operation", Attempt: "attempt",
		Challenge: "challenge", Generation: 1, Process: process,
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
			NextRequest: func(context.Context) (HoldRequest, error) { return RequestRelease, nil },
			SendSample:  func(context.Context, Sample) error { return nil },
		},
		Acquire: func(context.Context) (Session, error) {
			calls.acquisitions++
			return Session{}, nil
		},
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
