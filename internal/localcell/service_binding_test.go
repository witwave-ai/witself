package localcell

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

const admittedFixtureGeneration = "stable-7-0123456789abcdef"

func writeAdmissionBinding(t *testing.T, c *Cell, pair ServiceBindingPair) {
	t.Helper()
	raw, ok := servicebinding.Encode(servicebinding.Record{
		Generation: pair.Generation, ActivationRevision: pair.ActivationRevision, Revision: 1,
	})
	if !ok || writeAtomicBytes(c.path("service", servicebinding.FileName), raw, nil) != nil {
		t.Fatal("could not write a private binding fixture")
	}
}

func TestServiceBindingReadFailure(t *testing.T) {
	c, _ := unitCell(t)
	if err := privateDir(c.path("service"), true); err != nil {
		t.Fatal("could not make private service directory")
	}
	writeAdmissionBinding(t, c, ServiceBindingPair{admittedFixtureGeneration, 3})
	const openerDetail = "opener fixture path"
	pair, err := c.readServiceBinding(t.Context(), func(context.Context, string) (*os.File, error) {
		return nil, errors.New(openerDetail)
	})
	var failure *serviceFailure
	if pair != (ServiceBindingPair{}) || !errors.As(err, &failure) || failure.site != "binding_read" ||
		errors.Is(err, ErrServiceOwnershipConflict) || errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), openerDetail) {
		t.Fatal("binding open failure lost its safe diagnostic")
	}
}

func TestServiceBindingPreparationFence(t *testing.T) {
	for _, name := range []string{"hosted", "no_journal", "absent", "valid", "damaged", "mode"} {
		if name == "mode" && runtime.GOOS == "windows" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			c, _ := unitCell(t)
			t.Setenv("WITSELF_RUNTIME", "local")
			if name == "hosted" || name == "valid" || name == "damaged" || name == "mode" {
				updateTestFence(t, c)
			}
			var setupErr error
			switch name {
			case "hosted":
				t.Setenv("WITSELF_RUNTIME", "hosted")
			case "no_journal":
				setupErr = os.Remove(c.path("journal"))
			case "damaged":
				setupErr = testWriteFile(c.path("journal", "maintenance.json"), []byte("{"), 0600)
			case "mode":
				setupErr = os.Chmod(c.path("journal", "maintenance.json"), 0644)
			}
			if setupErr != nil {
				t.Fatal("could not set up a maintenance fence")
			}
			before := checkpointTreeState(t, c)
			err := c.AdmitServicePreparation(t.Context())
			switch name {
			case "hosted":
				if err == nil || err.Error() != "service_local_runtime_required" {
					t.Fatal("runtime did not refuse before the fence")
				}
			case "no_journal", "absent":
				if err != nil {
					t.Fatal("absent fence refused preparation")
				}
			default:
				if ClassifyCheckpointFailure(err).Class != "local_maintenance_fence_active" {
					t.Fatal("present fence allowed service preparation")
				}
			}
			checkpointUnchanged(t, c, before)
		})
	}
}

func TestServiceBindingPreparationUpdateLine(t *testing.T) {
	for _, state := range []string{"open", "fence", "both", "torn"} {
		t.Run(state, func(t *testing.T) {
			c, _ := unitCell(t)
			t.Setenv("WITSELF_RUNTIME", "local")
			want := seedServiceStartUpdate(t, c, state)
			before := serviceMaintenanceSnapshot(t, c)
			if got := c.AdmitServicePreparation(t.Context()); got != want {
				t.Fatalf("binding preparation admission returned %v, want %v", got, want)
			}
			serviceMaintenanceUnchanged(t, c, before)
		})
	}
}
