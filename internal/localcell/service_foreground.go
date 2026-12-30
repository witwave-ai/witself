package localcell

import (
	"context"
	"errors"
	"os"
	"runtime"
)

type serviceLeaseIdentity struct {
	Version        int    `json:"version"`
	BootID         string `json:"boot_id"`
	StartIdentity  string `json:"start_identity"`
	PID            int    `json:"pid"`
	Owner          string `json:"owner"`
	InstallationID string `json:"installation_id"`
}

type serviceLeaseRecord struct {
	serviceLeaseIdentity
	Generation      string `json:"generation,omitempty"`
	BindingRevision uint64 `json:"binding_revision,omitempty"`
	PipeName        string `json:"pipe_name,omitempty"`
}

// The Unix wire record predates Windows listener issuance. Its strict decoder
// still rejects every field outside the original identity, even an empty one.
func (r *serviceLeaseRecord) hostFields() any {
	if runtime.GOOS == "windows" {
		return r
	}
	return &r.serviceLeaseIdentity
}

// The stable file is never unlinked: unlinking a held lease permits two hosts
// to own different inodes. The record is diagnostic; the OS lock is the fence.
func (c *Cell) acquireServiceLease(ctx context.Context, d ServiceDescriptor) (*operationLock, error) {
	return c.acquireServiceLeaseWithBoot(ctx, d, serviceBootID)
}

func (c *Cell) acquireServiceLeaseWithBoot(ctx context.Context, d ServiceDescriptor, readBoot func() (string, error)) (*operationLock, error) {
	return c.acquireServiceLeaseForPlatform(ctx, d, readBoot, runtime.GOOS)
}

func (c *Cell) acquireServiceLeaseForPlatform(ctx context.Context, d ServiceDescriptor, readBoot func() (string, error), platform string) (*operationLock, error) {
	if err := privateDir(c.path("service"), false); err != nil {
		return nil, serviceFailureAt(err, "lease_directory")
	}
	if err := servicePrivateRecord(c.path(".service-host.lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, serviceFailureAt(err, "lease_record")
	}
	f, err := openLockFile(ctx, c.path(".service-host.lock"), true)
	if err != nil {
		return nil, serviceContextReadFailure(ctx, err, errors.New("localcell: service_lease_unavailable"))
	}
	lock := &operationLock{files: []*os.File{f}}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrLocked) {
			return nil, ErrServiceHostActive
		}
		return nil, errors.New("localcell: service_lease_unavailable")
	}
	if err := c.recordServiceLease(d, readBoot, platform); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

func (c *Cell) recordServiceLease(d ServiceDescriptor, readBoot func() (string, error), platform string) error {
	start, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive {
		return errors.New("localcell: service_host_identity_unavailable")
	}
	boot, err := readBoot()
	if err != nil {
		return err
	}
	record := serviceLeaseRecord{
		serviceLeaseIdentity: serviceLeaseIdentity{Version: 1, BootID: boot, StartIdentity: start, PID: os.Getpid(), Owner: d.UID, InstallationID: d.InstallationID},
		PipeName:             "",
	}
	if platform == "windows" {
		record.Version = 2
	}
	if err := c.publishServiceLease(c.path("service", "lease.json"), record); err != nil {
		return serviceFailureAt(err, "lease_write")
	}
	return nil
}

// ServiceHostLock checks that the caller still holds the installation lock.
type ServiceHostLock interface {
	Revalidate(context.Context) error
}

// ServiceHostAdmission names the verified host invocation for this installation.
type ServiceHostAdmission struct {
	InstallationID, Generation, Host string
}

type heldServiceLease struct {
	cell          *Cell
	lock          ServiceHostLock
	admission     ServiceHostAdmission
	entry         string
	pair          ServiceBindingPair
	predecessor   ServiceBindingPair
	bindingOpener func(context.Context, string) (*os.File, error)
	admitted      bool
}

// RunAdmitted runs the supervisor under a lifetime lock held by the caller
// until this method returns. Admission precedes publication of the lease.
func (c *Cell) RunAdmitted(ctx context.Context, lock ServiceHostLock, admission ServiceHostAdmission, entry string, pair, predecessor ServiceBindingPair) (admitted bool, err error) {
	held := &heldServiceLease{cell: c, lock: lock, admission: admission, entry: entry, pair: pair, predecessor: predecessor}
	err = c.Run(ctx, SupervisorPolicy{held: held})
	return held.admitted, err
}

func (h *heldServiceLease) admit(ctx context.Context, d ServiceDescriptor) (*operationLock, error) {
	if d.InstallationID != h.admission.InstallationID || d.Payload.Host != h.entry || len(d.Payload.Args) != 0 {
		return nil, ErrServiceOwnershipConflict
	}
	opener := h.bindingOpener
	if opener == nil {
		opener = openPrivateReader
	}
	pair, err := h.cell.readServiceBinding(ctx, opener)
	if err != nil {
		return nil, err
	}
	if h.pair.Generation != h.admission.Generation || !ServiceBindingMatches(pair, h.pair, h.predecessor) {
		return nil, ErrServiceOwnershipConflict
	}
	if err := h.lock.Revalidate(ctx); err != nil {
		return nil, err
	}
	h.admitted = true
	if err := h.cell.recordServiceLease(d, serviceBootID, runtime.GOOS); err != nil {
		return nil, err
	}
	// Run closes this empty handle. The caller owns the real lock.
	return &operationLock{}, nil
}

// ServiceHostObservation is one observation of the installation's service host.
// The zero value means not verified. Two equal values, neither of them zero,
// found no service configured both times or the same live host both times.
// It holds a process identity, so compare it and never print it.
type ServiceHostObservation struct {
	notConfigured bool
	pid           int
	start         string
}

// ObserveServiceHost reads whether a service is configured and, if so, whether
// its recorded host is alive now. A live host matches the descriptor's
// installation and owner, this boot, and the recorded PID and start identity.
// It never waits for a host to end. Its record reads can wait: on Linux an
// open of a leased file is repeated up to the lease-wait ceiling, and a
// cancellation ends that wait and fails the read. Cancellation is also
// checked at entry. A late cancellation can leave a nonzero observation, so
// the caller checks the context after observing.
//
// This is a narrow read-only exception to reading the descriptor under the
// operation lock. It takes no lock, so it also works while an operation or the
// host holds one. That is safe because the records are replaced by rename, never
// written in place, and records that disagree fail verification. The proof is
// fresh only when the process is checked. The host can exit or be replaced right
// after that, and it does not show which host started the children.
func (c *Cell) ObserveServiceHost(ctx context.Context) ServiceHostObservation {
	if ctx.Err() != nil {
		return ServiceHostObservation{}
	}
	// Classify absence before the identity reader wraps a missing lease in the
	// same error class. The reader must find something missing, and the presence
	// step must find that it was the service and not the manifest.
	if _, err := c.serviceDescriptor(ctx); err != nil {
		return ServiceHostObservation{notConfigured: errors.Is(err, os.ErrNotExist) && c.serviceNotConfigured()}
	}
	_, lease, err := c.serviceHostExitIdentity(ctx)
	if err != nil {
		return ServiceHostObservation{}
	}
	host, err := c.retainServiceExitHost(ctx, lease)
	if err != nil {
		return ServiceHostObservation{}
	}
	host.close()
	return ServiceHostObservation{pid: lease.PID, start: lease.StartIdentity}
}
