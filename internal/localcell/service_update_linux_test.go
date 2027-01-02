package localcell

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestServiceBootStartUpdateAdmission(t *testing.T) {
	for _, bootKind := range []string{"old", "first", "same"} {
		for _, state := range []string{"open", "fence", "both", "torn"} {
			t.Run(bootKind+"/"+state, func(t *testing.T) {
				c, d, boot := serviceMaintenanceBootFixture(t, bootKind)
				want := seedServiceStartUpdate(t, c, state)
				if want == ErrUpdateOpen {
					want = errMaintenanceFenceActive // The answer that a starting host waits on.
				}
				before := serviceMaintenanceSnapshot(t, c)
				if got := c.reconcileServiceBoot(t.Context()); got != want {
					t.Fatalf("boot reconciliation returned %v, want %v", got, want)
				}
				if want != nil {
					serviceMaintenanceUnchanged(t, c, before)
					return
				}
				var record serviceBootRecord
				if err := readJSON(t.Context(), c.path("service", "boot.json"), &record); err != nil ||
					record != (serviceBootRecord{d.InstallationID, boot}) {
					t.Fatal("torn opener prevented completion of boot reconciliation")
				}
				if bootKind == "old" {
					for _, name := range []string{"postgres.json", "server.json", "worker.json"} {
						if _, err := os.Lstat(c.path("run", name)); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("stale boot process record survived")
						}
					}
					if _, err := os.Lstat(c.path("pg", "postmaster.pid")); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("stale postmaster record survived")
					}
				}
			})
		}
	}
}

func TestServiceDescriptorStartUpdateAdmission(t *testing.T) {
	for _, state := range []string{"open", "fence", "both", "torn"} {
		t.Run("prepare/"+state, func(t *testing.T) {
			c, d := serviceMaintenanceCell(t, false)
			want := seedServiceStartUpdate(t, c, state)
			before := serviceMaintenanceSnapshot(t, c)
			var stages []string
			c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) { stages = append(stages, stage) }
			if got := c.PrepareService(t.Context(), d); got != want {
				t.Fatalf("descriptor publication returned %v, want %v", got, want)
			}
			if want != nil {
				if len(stages) != 0 {
					t.Fatal("refused preparation began descriptor publication")
				}
				serviceMaintenanceUnchanged(t, c, before)
			} else if !reflect.DeepEqual(stages, []string{"journal", "descriptor", "retired"}) {
				t.Fatalf("preparation publication order = %v", stages)
			}
		})
		t.Run("desire/"+state, func(t *testing.T) {
			c, d := serviceMaintenanceCell(t, true)
			want := seedServiceStartUpdate(t, c, state)
			before := serviceMaintenanceSnapshot(t, c)
			var stages []string
			c.observeServiceDescriptor = func(stage string, _ ServiceDescriptor) { stages = append(stages, stage) }
			if got := c.SetServiceDesiredState(t.Context(), "running"); got != want {
				t.Fatalf("running intent returned %v, want %v", got, want)
			}
			if want != nil {
				if len(stages) != 0 {
					t.Fatal("refused running intent began descriptor publication")
				}
				serviceMaintenanceUnchanged(t, c, before)
			} else if !reflect.DeepEqual(stages, []string{"journal", "descriptor", "retired"}) {
				t.Fatalf("running intent publication order = %v", stages)
			}
			stages = nil
			beforeStop := serviceMaintenanceSnapshot(t, c)
			if err := c.SetServiceDesiredState(t.Context(), "stopped"); err != nil {
				t.Fatalf("protective stopped intent returned %v", err)
			}
			stopped, err := c.ServiceDescriptor()
			if err != nil || stopped.DesiredState != "stopped" || stopped.Revision <= d.Revision ||
				!reflect.DeepEqual(stages, []string{"journal", "descriptor", "retired"}) {
				t.Fatal("protective stop did not finish its descriptor transition")
			}
			serviceMaintenanceParityUnchanged(t, c, beforeStop, "service/descriptor.json")
		})
	}
}
