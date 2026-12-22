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
	Config    localcell.Config
	Admission localcell.ServiceHostAdmission
	*lockfile.Guard
}

// Open locks the installation before reading its trust records. The caller
// must close the returned Start after the supervisor has finished shutdown.
func Open(ctx context.Context, root, generation, executable string) (*Start, error) {
	guard, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	if err != nil {
		return nil, err
	}
	observed, err := trust.ObserveHostStart(ctx, root, generation, executable)
	if err != nil {
		_ = guard.Close()
		return nil, err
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
		Guard: guard,
	}, nil
}

// Prepare writes a stopped descriptor for the expected installation. An existing
// service keeps its desired state unless descriptor publication was interrupted.
func Prepare(ctx context.Context, root, installationID string) error {
	if len(filepath.Join(root, "service", "control.sock")) > 107 {
		return errors.New("localcell: control socket path is too long")
	}
	// InspectHandoff can reconcile an interrupted activation. Keep this lookup
	// read-only until Open pins the installation and confirms its identity.
	generation, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil {
		return err
	}
	host := memberPath(filepath.Join(root, "payload", generation), hostRole, roleExecutable(hostRole))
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
	if err := cell.PrepareService(ctx, localcell.ServiceDescriptor{
		Adapter: "systemd-user", DesiredState: "stopped",
		Payload: localcell.ServicePayload{Generation: generation, Host: host, Args: []string{}},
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
