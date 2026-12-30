package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
)

func serviceAdapterAdmission(ctx context.Context, owner string, d ServiceDescriptor, artifactDir string) (*Cell, ServiceDescriptor, func(), error) {
	return serviceAdapterAdmissionForStep(ctx, owner, d, artifactDir, "apply", false)
}

func serviceAdapterRemovalAdmission(ctx context.Context, owner string, d ServiceDescriptor, artifactDir string) (*Cell, ServiceDescriptor, func(), error) {
	return serviceAdapterAdmissionForStep(ctx, owner, d, artifactDir, "remove", false)
}

//nolint:unused // The Windows build has no adapter that repairs automatic start.
func serviceAdapterRepairAdmission(ctx context.Context, owner string, d ServiceDescriptor, artifactDir string) (*Cell, ServiceDescriptor, func(), error) {
	return serviceAdapterAdmissionForStep(ctx, owner, d, artifactDir, "enablement_repair", true)
}

func serviceAdapterAdmissionForStep(ctx context.Context, owner string, d ServiceDescriptor, artifactDir, step string, existingOnly bool) (*Cell, ServiceDescriptor, func(), error) {
	if owner == "" {
		return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "owner")
	}
	if err := serviceAdapterConfinementForStep(d.Root, artifactDir, step); err != nil {
		return nil, ServiceDescriptor{}, nil, err
	}
	cell, err := New(Config{Root: d.Root, Timeout: 60 * time.Second})
	if err != nil {
		return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":root", "unavailable")
	}
	var lock *operationLock
	if existingOnly {
		lock, err = serviceAdapterExistingLocks(ctx, cell)
	} else {
		lock, err = cell.own(ctx, false)
	}
	if err != nil {
		if errors.Is(err, ErrLocked) {
			return nil, ServiceDescriptor{}, nil, err
		}
		return nil, ServiceDescriptor{}, nil, serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceOwnershipConflict, step+":root", "unavailable"))
	}
	fresh, err := cell.serviceDescriptorForOwner(ctx, owner)
	if err != nil {
		_ = lock.Close()
		return nil, ServiceDescriptor{}, nil, serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "unavailable"))
	}
	if !reflect.DeepEqual(windowsTaskImmutable(fresh), windowsTaskImmutable(d)) {
		_ = lock.Close()
		return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "stale_identity")
	}
	return cell, fresh, func() { _ = lock.Close() }, nil
}

// An enablement repair can only act on a complete lock pair left by an
// installation. Use the caller's lease context and let it retry contention.
func serviceAdapterExistingLocks(ctx context.Context, cell *Cell) (*operationLock, error) {
	if err := cell.validateRoot(false); err != nil {
		return nil, err
	}
	lock, err := acquireLock(ctx, cell.cfg.Root, false)
	if err != nil {
		return nil, err
	}
	if lock == nil || len(lock.files) != 2 {
		_ = lock.Close()
		return nil, os.ErrNotExist
	}
	if err := cell.validateRoot(false); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

// Preserve the interrupted read and its site only when this operation ended
// the lease wait. Other failures retain the adapter's existing classification.
func serviceAdapterReadFailure(ctx context.Context, err, refusal error) error {
	return serviceContextReadFailure(ctx, err, refusal)
}

func serviceAdapterConfinementForStep(root, artifactDir, step string) error {
	root, err := serviceAdapterCanonicalPath(root)
	if err != nil {
		return serviceSystemdError(ErrServiceOwnershipConflict, step+":confinement", "unresolved")
	}
	artifactDir, err = serviceAdapterCanonicalPath(artifactDir)
	if err != nil {
		return serviceSystemdError(ErrServiceOwnershipConflict, step+":confinement", "unresolved")
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		root, artifactDir = strings.ToLower(root), strings.ToLower(artifactDir)
	}
	separator := string(filepath.Separator)
	if root == artifactDir || strings.HasPrefix(root, strings.TrimSuffix(artifactDir, separator)+separator) ||
		strings.HasPrefix(artifactDir, strings.TrimSuffix(root, separator)+separator) {
		return serviceSystemdError(ErrServiceOwnershipConflict, step+":confinement", "overlap")
	}
	return nil
}

func serviceAdapterCanonicalPath(path string) (string, error) {
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	var tail []string
	for {
		if _, err := os.Lstat(path); err == nil {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return "", err
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", os.ErrNotExist
		}
		tail = append(tail, filepath.Base(path))
		path = parent
	}
}

// The caller holds the operation lock. Keep the stable host lock until all
// registration effects and absence proofs finish; never publish a host lease.
func serviceAdapterRemovalHostLock(ctx context.Context, c *Cell) (func(), error) {
	if err := servicePrivateRecord(c.path(".service-host.lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := openLockFile(ctx, c.path(".service-host.lock"), true)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
