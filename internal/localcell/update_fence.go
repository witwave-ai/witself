package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

const maintenanceFenceMaxBytes = 4096

// maintenanceFence is separate from desired service state and the derived
// update record. Install, Start, Repair, and Remove check it under their
// operation lock. PrepareService checks new publication, and reconcileServiceBoot
// checks boot publication and stale-record cleanup under their existing locks.
// Native service adapters also admit Remove under their operation lock.
// ServiceHealth admits provisioning under that lock as well. The service host
// also observes the fence to defer scheduling; that read authorizes no effect.
type maintenanceFence struct {
	Generation  int       `json:"generation"`
	OperationID string    `json:"operation_id"`
	Since       time.Time `json:"since"`
}

func (f maintenanceFence) valid() bool {
	return f.Generation > 0 && validUpdateOperationID(f.OperationID) && !f.Since.IsZero()
}

// updateMaintenanceBytes encodes a fence from an already validated preparation.
func updateMaintenanceBytes(fence maintenanceFence) []byte {
	data, _ := json.Marshal(fence)
	return data
}

func (c *Cell) readMaintenanceFence(ctx context.Context) (*maintenanceFence, error) {
	return c.readMaintenanceFenceWith(func(path string, dst any) error { return readMaintenanceFenceJSON(ctx, path, dst) })
}

// readMaintenanceFenceJSON returns a wait that ctx ended as its cut, never refused.
func readMaintenanceFenceJSON(ctx context.Context, path string, dst any) error {
	refused := errors.New("cannot open local cell record")
	f, err := openRegular(ctx, path, refused, refused, refused)
	if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
		return cut
	} else if err != nil {
		return refused
	}
	defer func() { _ = f.Close() }()
	return decodeMaintenanceFence(f, dst)
}

func decodeMaintenanceFence(r io.Reader, dst any) error {
	// Read one extra byte so a valid prefix cannot hide an oversized fence.
	data, err := io.ReadAll(io.LimitReader(r, maintenanceFenceMaxBytes+1))
	if err != nil {
		return errors.New("cannot read local cell record")
	}
	if len(data) > maintenanceFenceMaxBytes {
		return errors.New("local cell record exceeds size limit")
	}
	if err := checkMaintenanceFenceShape(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return errors.New("invalid local cell record")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid trailing local cell record")
	}
	return nil
}

func checkMaintenanceFenceShape(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("invalid local cell record")
	}
	seen := make(map[string]bool, 3)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("invalid local cell record")
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("invalid local cell record")
		}
		switch key {
		case "generation", "operation_id", "since":
		default:
			return errors.New("invalid local cell record")
		}
		if seen[key] {
			return errors.New("invalid local cell record")
		}
		seen[key] = true
		value, err := decoder.Token()
		if err != nil || value == nil {
			return errors.New("invalid local cell record")
		}
		if _, nested := value.(json.Delim); nested {
			return errors.New("invalid local cell record")
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') || len(seen) < 3 {
		return errors.New("invalid local cell record")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid local cell record")
	}
	return nil
}

// readMaintenanceFenceWith separates absent, validated present, and refused
// fences. An invalid parent without an observed leaf returns the original parent
// error separately, so callers can preserve their legacy error ordering.
// Once observed, a fence disappearing during validation is always refused.
// A read that a lease wait's context ended returns its cut, never an active fence.
func (c *Cell) readMaintenanceFenceWith(read func(string, any) error) (*maintenanceFence, error) {
	path := c.path("journal", "maintenance.json")
	info, leafErr := os.Lstat(path)
	observed := leafErr == nil
	if _, err := os.Lstat(c.path("journal")); errors.Is(err, os.ErrNotExist) {
		if observed {
			return nil, errMaintenanceFenceActive
		}
		return nil, nil
	}
	if err := privateDir(c.path("journal"), false); err != nil {
		if !observed {
			return nil, err
		}
		return nil, errMaintenanceFenceActive
	}
	if errors.Is(leafErr, os.ErrNotExist) {
		return nil, nil
	}
	if leafErr != nil || !info.Mode().IsRegular() || !privatePassword(path, info) {
		return nil, errMaintenanceFenceActive
	}
	var fence maintenanceFence
	if err := read(path, &fence); errors.As(err, new(*leaseWaitCut)) {
		return nil, err
	} else if err != nil || !fence.valid() {
		return nil, errMaintenanceFenceActive
	}
	return &fence, nil
}

// maintenanceFenceAllows admits Install, Start, Repair, Remove, Reinstall,
// Checkpoint, DeleteCheckpoint, PrepareService, reconcileServiceBoot,
// setServiceDesiredStateLocked (running), RepairService, and drillMaintenanceAdmission.
// It also admits AdmitServicePreparation under the lifetime lock.
// It also admits the Windows logon-task adapter's Apply and Start.
// It also admits the systemd-user and launchd-agent adapters' Apply.
// It is not a service-wide maintenance policy or
// an independent boundary for lower-level launch helpers.
// Zero denotes an ordinary caller; a positive generation requires an exact
// durable fence match, including when no fence exists anymore; a cut returns.
func (c *Cell) maintenanceFenceAllows(ctx context.Context, generation int) error {
	fence, err := c.readMaintenanceFence(ctx)
	if err != nil {
		return err
	}
	if fence == nil && generation == 0 {
		return nil
	}
	if fence != nil && generation > 0 && generation == fence.Generation {
		return nil
	}
	return errMaintenanceFenceActive
}
