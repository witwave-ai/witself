package localcell

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

var serviceStartOpenPair = ServiceBindingPair{Generation: admittedFixtureGeneration, ActivationRevision: 3}

// serviceStartOpenCell makes a cell that can start PostgreSQL. Only the outside
// steps of its Start are replaced, and each sends its name. An admitted cell
// comes with the host lock that its caller holds.
func serviceStartOpenCell(t, rootOwner *testing.T, admitted bool) (*Cell, ServiceDescriptor, *lockfile.Guard, <-chan string) {
	t.Helper()
	c, d := journalUpdateServiceCell(t, rootOwner)
	var guard *lockfile.Guard
	if admitted {
		// No desired state means running. A stopped host would ask for no start.
		if os.RemoveAll(c.path("service")) != nil ||
			c.PrepareService(t.Context(), ServiceDescriptor{
				Adapter: "systemd-user", Payload: ServicePayload{Host: c.path("witself-service-host"), Args: []string{}},
			}) != nil ||
			testWriteFile(c.path(".service-host.lock"), nil, 0o600) != nil {
			t.Fatal("cannot prepare the admitted cell")
		}
		writeAdmissionBinding(t, c, serviceStartOpenPair)
		var err error
		if d, err = c.ServiceDescriptor(); err != nil {
			t.Fatal("cannot read the admitted descriptor")
		}
		if guard, err = lockfile.AcquireExisting(t.Context(), c.cfg.Root, ".service-host.lock"); err != nil {
			t.Fatal("cannot hold the admitted cell's host lock")
		}
		t.Cleanup(func() { _ = guard.Close() })
	}
	if selectedFixtureDataDirectory(c) != nil || c.makePassword() != nil {
		t.Fatal("cannot prepare the cell's database start")
	}
	var effects []string // It belongs to the goroutine of the host.
	started := make(chan string, 16)
	admissionRecordStart(c, &effects, func(name string) { started <- name })
	return c, d, guard, started
}

// Neither way recovers an open update. Both hold the host lock, start nothing
// and leave the line open.
func TestServiceStartOpenUpdate(t *testing.T) {
	rootOwner := t
	taken := func(started <-chan string) string {
		select {
		case name := <-started:
			return name
		default:
			return ""
		}
	}
	for _, name := range []string{"direct", "admitted"} {
		t.Run(name, func(t *testing.T) {
			c, d, guard, started := serviceStartOpenCell(t, rootOwner, name == "admitted")
			requireServiceContentionSocket(t, c.cfg.Root)

			control, _, _, controlStarted := serviceStartOpenCell(t, rootOwner, name == "admitted")
			if err := newSupervisor(control, SupervisorPolicy{}).hooks.start(t.Context()); err != nil {
				t.Fatalf("the same cell without an update did not start: %v", err)
			}
			if taken(controlStarted) != "postgres" {
				t.Fatal("the same cell without an update did not start PostgreSQL first")
			}

			journalUpdateHistories()[0].plant(t, c)
			before := journalUpdateSnapshotFields(t, c)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			admitted := false
			done := StartJoinedTestRunForTest(t, cancel, 15*time.Second, func() (err error) {
				if guard == nil {
					return c.Run(ctx, SupervisorPolicy{})
				}
				admission := ServiceHostAdmission{InstallationID: d.InstallationID, Generation: serviceStartOpenPair.Generation, Host: d.Payload.Host}
				admitted, err = c.RunAdmitted(ctx, guard, admission, d.Payload.Host, serviceStartOpenPair, ServiceBindingPair{})
				return err
			})
			watch := func() {
				t.Helper()
				select {
				case name := <-started:
					t.Fatalf("the host started %s beside an open update", name)
				case err := <-done:
					t.Fatalf("the host ended before it came to rest: %v", err)
				case <-ctx.Done():
					t.Fatal("the host did not come to rest")
				case <-time.After(time.Millisecond):
				}
			}
			// Every answer until the first pass has ended says work in flight.
			status := ServiceStatus{WorkInFlight: true}
			for status.WorkInFlight {
				watch()
				if observed, err := c.Control(ctx, "observe"); err == nil {
					status = observed
				}
			}
			watch() // A step can have sent its name while the answer came.
			if status.State != "busy" || status.Reason != "service_operation_in_progress" || status.Healthy {
				t.Fatal("the host at rest did not report busy")
			}
			if _, err := os.Lstat(c.path("service", "boot.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("the host recorded its boot beside an open update")
			}
			if held, err := c.serviceHostLeaseHeld(ctx); err != nil || !held {
				t.Fatal("the running host does not hold the host lock")
			}

			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the stopped host did not end cleanly: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the stopped host did not end")
			}
			if guard != nil && !admitted {
				t.Fatal("the host was not admitted")
			}
			if name := taken(started); name != "" {
				t.Fatalf("the stopping host started %s", name)
			}
			journalUpdateAssertSnapshot(t, c, before)
			journalUpdateAssertDescriptor(t, c, d)
			if guard != nil {
				if held, err := c.serviceHostLeaseHeld(t.Context()); err != nil || !held {
					t.Fatal("the admitted host gave up its caller's lock")
				}
				if guard.Close() != nil {
					t.Fatal("cannot close the caller's lock")
				}
			}
			if held, err := c.serviceHostLeaseHeld(t.Context()); err != nil || held {
				t.Fatal("the host lock is still held")
			}
		})
	}
}
