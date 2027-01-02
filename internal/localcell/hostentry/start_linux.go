package hostentry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Start holds the installation lock for the lifetime of the verified host.
type Start struct {
	Config      localcell.Config
	Admission   localcell.ServiceHostAdmission
	Entry       string
	Pair        localcell.ServiceBindingPair
	Predecessor localcell.ServiceBindingPair
	// Handover is set instead of the admission for a replacement.
	Handover string
	*lockfile.Guard
}

// Open locks the installation before reading its trust records. The caller
// must close the returned Start after the supervisor has finished shutdown.
func Open(ctx context.Context, root, generation, executable string) (*Start, error) {
	return openObserved(ctx, root, generation, executable, trust.ObserveHostStart)
}

// OpenRunning holds the lifetime lock for admission or replacement.
// The caller closes the returned Start on every return.
func OpenRunning(ctx context.Context, root, generation, executable string, marked bool) (*Start, error) {
	return openObserved(ctx, root, generation, executable, func(ctx context.Context, root, generation, executable string) (trust.HostStart, error) {
		return trust.ObserveRunningHost(ctx, root, generation, executable, marked)
	})
}

func openObserved(ctx context.Context, root, generation, executable string, observe func(context.Context, string, string, string) (trust.HostStart, error)) (*Start, error) {
	guard, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	if err != nil {
		return nil, err
	}
	observed, err := observe(ctx, root, generation, executable)
	if err != nil {
		_ = guard.Close()
		return nil, err
	}
	if observed.Handover != "" {
		return &Start{Handover: observed.Handover, Guard: guard}, nil
	}
	layout, err := Map(root, observed.Generation)
	if err != nil {
		_ = guard.Close()
		return nil, err
	}
	layout.Config.Timeout = 60 * time.Second
	return &Start{
		Config: layout.Config,
		Admission: localcell.ServiceHostAdmission{
			InstallationID: observed.InstallationID, Generation: observed.Generation.Name, Host: layout.Host,
		},
		Entry: EntryPath(root),
		Pair:  localcell.ServiceBindingPair{Generation: observed.Generation.Name, ActivationRevision: observed.Revision},
		Predecessor: localcell.ServiceBindingPair{
			Generation: observed.Predecessor.Generation, ActivationRevision: observed.Predecessor.Revision,
		},
		Guard: guard,
	}, nil
}

// Prepare writes a stopped descriptor for the expected installation. An existing
// service keeps its desired state unless descriptor publication was interrupted.
func Prepare(ctx context.Context, root, installationID string) error {
	if len(filepath.Join(root, "service", "control.sock")) > 107 {
		return errors.New("localcell: control socket path is too long")
	}
	// Update recovery belongs here before preparation chooses a generation.
	// InspectHandoff can reconcile an interrupted activation. Keep this lookup
	// read-only until Open pins the installation and confirms its identity.
	generation, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil {
		return err
	}
	return prepareObservedGeneration(ctx, root, installationID, generation, nil)
}

func prepareObservedGeneration(ctx context.Context, root, installationID, generation string, bindingStep func(string) error) error {
	host := HostExecutable(root, generation)
	start, err := Open(ctx, root, generation, host)
	if errors.Is(err, lockfile.ErrBusy) {
		return trust.ReasonInstallationBusy
	}
	if err != nil {
		return err
	}
	defer func() { _ = start.Close() }()
	if start.Admission.InstallationID != installationID {
		return trust.ReasonInstallationInvalid
	}

	cell, err := localcell.New(start.Config)
	if err != nil {
		return err
	}
	state, err := cell.Inspect(ctx)
	if err != nil {
		return err
	}
	if state.Manifest == nil || state.Manifest.InstallationID != start.Admission.InstallationID {
		return errors.New("localcell: installation identity differs")
	}
	_, err = os.Lstat(filepath.Join(root, "service", "descriptor.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := cell.AdmitServicePreparation(ctx); err != nil {
			return err
		}
		if _, err := os.Lstat(start.Entry); errors.Is(err, os.ErrNotExist) {
			return localcell.ErrServiceOwnershipConflict
		} else if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := cell.AdmitServicePreparation(ctx); err != nil {
			return err
		}
		if err := start.Revalidate(ctx); err != nil {
			return err
		}
		if err := prepareBinding(root, start.Pair, bindingStep); err != nil {
			return err
		}
	case err != nil:
		return err
	case state.Interrupted != nil && state.Interrupted.Operation == "update":
		if err := cell.AdmitServicePreparation(ctx); err != nil {
			return err
		}
	}
	if err := cell.PrepareService(ctx, localcell.ServiceDescriptor{
		Adapter: "systemd-user", DesiredState: "stopped",
		Payload: localcell.ServicePayload{Host: start.Entry, Args: []string{}},
	}); err != nil {
		return err
	}

	// Discard an interrupted transition and leave the service stopped,
	// whatever state it requested. Keep maintenance only if the descriptor confirms it.
	_, err = os.Lstat(filepath.Join(root, "service", "transition.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	descriptor, err := cell.ServiceDescriptor()
	if err != nil {
		return err
	}
	if descriptor.DesiredState == "maintenance" {
		return localcell.ErrServiceDesiredState
	}
	return cell.SetServiceDesiredState(ctx, "stopped")
}
