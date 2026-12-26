package install

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

// A unit recorded without a descriptor may still have started a host. Online
// or offline, removal refuses while a host or process may run, and gives the
// restart advice only when every live process is verified as this cell's.
func TestRemoveRecordHostGuard(t *testing.T) {
	for _, session := range []string{"online", "offline"} {
		for _, service := range []string{"recorded", "managed"} {
			for _, guard := range []string{"running", "missing", "verified", "unverified", "mixed"} {
				if service == "managed" && session == "online" {
					continue // A reachable manager stops or repairs a described service.
				}
				t.Run(session+"/"+service+"/"+guard, func(t *testing.T) {
					r, manager := removeFixture(t)
					recordedUnit(t, r)
					if service == "managed" {
						removeServiceRecord(t, r.Root, "systemd-user")
					}
					if session == "offline" {
						manager.inspectErr = localcell.ErrServiceManagerUnavailable
					}
					var want RemoveResult
					want.AccountID = "account"
					switch guard {
					case "running":
						removeHeld(t, r.Root, ".service-host.lock")
						want.HostRunning = true
					case "missing":
						removeMust(t, os.Remove(filepath.Join(r.Root, ".service-host.lock")))
						want.HostLockMissing = service == "managed"
						want.RecordLockMissing = service == "recorded"
					default:
						pid := removeChild(t)
						start, _ := removeChildIdentity(t, pid)
						if guard == "unverified" {
							start = "unrelated"
						}
						removeProcess(t, r.Root, "server", pid, start)
						if guard == "mixed" {
							other := removeChild(t)
							removeProcess(t, r.Root, "worker", other, "unrelated")
						}
						want.ProcessRunning = guard == "verified"
						// Without a descriptor the manager stops nothing.
						want.ManagerCanStop = service == "managed" && guard == "verified"
						want.ProcessUnverified = guard != "verified"
					}
					parent := filepath.Dir(r.Root)
					before := removeSnapshot(t, parent)
					got, err := Remove(t.Context(), r)
					if err != RemoveBusy || got != want || !maps.Equal(before, removeSnapshot(t, parent)) {
						t.Fatalf("got %v with %+v, want busy with %+v and an unchanged tree", err, got, want)
					}
					if len(manager.calls) != 1 {
						t.Fatal("guard did not follow exactly the first manager question")
					}
				})
			}
		}
	}
}

// Under the removal locks, a unit that may exist is reported before a
// generic failure: service_conflict while the manager answers,
// manager_unavailable while it cannot be reached.
func TestRemoveRecheckClassifiesUnit(t *testing.T) {
	ownership := fmt.Errorf("owned elsewhere: %w", localcell.ErrServiceOwnershipConflict)
	for _, tc := range []struct {
		name    string
		first   error // The manager's answer at the first look.
		late    error // Its answer under the removal locks.
		plant   bool  // An entry appears at the recorded unit path.
		want    RemoveReason
		service string
	}{
		{"generic_with_entry", nil, errors.New("manager question failed"), true, RemoveServiceConflict, "managed"},
		{"lost_with_entry", nil, localcell.ErrServiceManagerUnavailable, true, RemoveManagerUnavailable, "managed"},
		{"ownership", nil, ownership, false, RemoveServiceConflict, "managed"},
		{"generic", nil, errors.New("manager question failed"), false, RemoveFailed, "managed"},
		{"offline_returns_with_entry", localcell.ErrServiceManagerUnavailable, nil, true, RemoveServiceConflict, "managed"},
		{"offline_returns_ownership", localcell.ErrServiceManagerUnavailable, ownership, false, RemoveServiceConflict, "managed"},
		{"offline_with_entry", localcell.ErrServiceManagerUnavailable, localcell.ErrServiceManagerUnavailable, true, RemoveManagerUnavailable, "recorded"},
		{"recorded_ownership", nil, ownership, false, RemoveServiceConflict, "recorded"},
		{"recorded_generic_with_entry", nil, errors.New("manager question failed"), true, RemoveServiceConflict, "recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			unit, _ := recordedUnit(t, r)
			if tc.service == "managed" {
				removeServiceRecord(t, r.Root, "systemd-user")
			}
			manager.inspectErr = tc.first
			parent := filepath.Dir(r.Root)
			var before map[string]removeEntry
			manager.onInspect = func() {
				if len(manager.calls) != 2 {
					return
				}
				manager.inspectErr = tc.late
				if tc.plant {
					removeMust(t, os.MkdirAll(unit, 0700))
				}
				before = removeSnapshot(t, parent)
			}
			if _, err := Remove(t.Context(), r); err != tc.want || before == nil || !maps.Equal(before, removeSnapshot(t, parent)) {
				t.Fatalf("locked inspection returned %v or changed files, want %v", err, tc.want)
			}
		})
	}
}

// Only a removal that went on without the manager says so.
func TestRemoveOfflineReported(t *testing.T) {
	for _, session := range []string{"online", "offline"} {
		t.Run(session, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			if session == "offline" {
				manager.inspectErr = localcell.ErrServiceManagerUnavailable
			}
			got, err := Remove(t.Context(), r)
			if err != nil || got.Offline != (session == "offline") {
				t.Fatalf("removal returned %v and offline=%t", err, got.Offline)
			}
		})
	}
}
