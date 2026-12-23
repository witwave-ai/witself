package install

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

func TestInstallDirectoryAdvice(t *testing.T) {
	advice := localcell.ServiceDirectoryAdvice{Directory: localcell.ServiceSystemd, Owned: true}
	conflict := fmt.Errorf("private-dir: %w", &localcell.ServiceDirectoryError{Cause: localcell.ErrServiceOwnershipConflict, Advice: advice})
	for _, stage := range []string{"inspect", "plan", "apply", "confirm", "cancel", "busy", "plain"} {
		t.Run(stage, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeLogin(t, r.Root)
			removeStage(t, r.Root)
			c := serviceDefaults()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			removeMust(t, c.prepare(ctx, r.Root, r.InstallationID))
			d := serviceDescriptor(t, r.Root)
			changed := stage == "plan" || stage == "apply" || stage == "confirm"
			var reached, applied bool
			manager := testServiceManager{}
			manager.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				if changed && !applied {
					return localcell.ServiceObservation{Available: true}, nil
				}
				reached = true
				switch stage {
				case "cancel":
					cancel()
				case "plain":
					return localcell.ServiceObservation{}, fmt.Errorf("private-dir: %w", localcell.ErrServiceOwnershipConflict)
				}
				return localcell.ServiceObservation{}, conflict
			}
			manager.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				if stage == "plan" {
					reached = true
					return localcell.ServicePlan{}, conflict
				}
				return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
			}
			manager.apply = func(localcell.ServicePlan) error {
				if stage == "apply" {
					reached = true
					return conflict
				}
				if stage != "confirm" {
					t.Fatal("unexpected apply")
				}
				applied = true
				return nil
			}
			c.status = func(context.Context, string) (StatusResult, error) {
				s := StatusResult{InstallationID: r.InstallationID, State: "stopped"}
				if stage == "busy" {
					s.State = "busy"
				}
				return s, nil
			}
			c.pause = func(context.Context, time.Duration) {
				if stage != "busy" {
					t.Fatal("unexpected pause")
				}
			}
			c.manager = func() localcell.ServiceAdapter { return manager }
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: d.Payload.Generation}, nil
			}
			got, err := c.run(ctx, r.Root, true)
			want, detail := ServiceConflict, advice
			switch stage {
			case "busy":
				want, detail = ServiceBusy, localcell.ServiceDirectoryAdvice{}
			case "cancel":
				want, detail = ServiceCancelled, localcell.ServiceDirectoryAdvice{}
			case "plain":
				detail = localcell.ServiceDirectoryAdvice{}
			}
			if !reached || err != want || got != (ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: changed, DirectoryAdvice: detail}) {
				t.Fatal("registration lost reason, change state or directory evidence")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		calls  int
		want   RemoveReason
		detail bool
	}{
		{"initial", 1, RemoveServiceConflict, true},
		{"record-only", 1, RemoveServiceConflict, true},
		{"recheck", 2, RemoveServiceConflict, true},
		{"before-bus", 2, RemoveFailed, true},
		{"offline-recheck", 2, RemoveServiceConflict, true},
		{"unregister", 2, RemoveFailed, true},
		{"changed", 3, RemoveFailed, true},
		{"record-changed", 2, RemoveServiceConflict, false},
		{"cancelled", 2, RemoveCancelled, false},
		{"unrelated", 2, RemoveServiceConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, m := removeFixture(t)
			recordedUnit(t, r)
			if tc.name != "record-only" {
				removeServiceRecord(t, r.Root, "systemd-user")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc.name {
			case "before-bus":
				// A directory walk can fail before Inspect can report Available.
				removeAdapter = func() localcell.ServiceAdapter {
					return testServiceManager{inspect: func(d localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
						obs, err := m.Inspect(ctx, d)
						if err != nil {
							obs.Available = false
						}
						return obs, err
					}}
				}
			case "offline-recheck":
				m.inspectErr = localcell.ErrServiceManagerUnavailable
			case "changed", "unregister":
				m.registered = true
				if tc.name == "unregister" {
					m.removeErr = conflict
				}
			}
			var before map[string]removeEntry
			m.onInspect = func() {
				if len(m.calls) != tc.calls {
					return
				}
				m.inspectErr = conflict
				switch tc.name {
				case "record-changed":
					removeMust(t, os.Remove(filepath.Join(r.Root, registrationRecord)))
				case "cancelled":
					cancel()
				case "unrelated":
					m.inspectErr = localcell.ErrServiceOwnershipConflict
				}
				before = removeSnapshot(t, filepath.Dir(r.Root))
			}
			m.onRemove = func(localcell.ServiceDescriptor) {
				if !m.registered {
					t.Fatal("unregistered without ownership")
				}
				before = removeSnapshot(t, filepath.Dir(r.Root))
			}
			got, err := Remove(ctx, r)
			if err != tc.want || len(m.calls) != tc.calls || before == nil || !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
				t.Fatal("removal changed outcome, manager calls or installation")
			}
			want := RemoveResult{AccountID: "account"}
			if tc.detail {
				want.DirectoryAdvice = advice
			}
			if got != want {
				t.Fatal("removal must preserve only the decisive directory advice")
			}
		})
	}
}
