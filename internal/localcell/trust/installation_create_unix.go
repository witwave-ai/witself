//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// CreateInstallation initializes an absent or empty private root. Only the
// final no-replace rename commits it. An incomplete tree belongs to the caller.
func CreateInstallation(ctx context.Context, root, id string) error {
	return createInstallation(ctx, root, id, os.Geteuid(), nil)
}

// An optional instance-local hook runs just before each operation.
type installationStepHook func(step string) error

func createInstallation(ctx context.Context, proposed, id string, uid int, hook installationStepHook) (result error) {
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	root, err := lockfile.PhysicalPathOutsideInstallation(proposed)
	if err != nil || payloadLocation(root) != nil {
		return ReasonInstallationInvalid
	}
	marker, err := lockfile.EncodeInstallationRecord(root, strconv.Itoa(uid), id)
	if err != nil {
		return ReasonInstallationInvalid
	}
	records, err := InitialInstallationRecords()
	if err != nil {
		return ReasonInstallationInvalid
	}

	var dir *os.File
	var fences *sessionFences
	created, published := false, false
	defer func() {
		releaseErr := fences.close()
		if dir != nil {
			releaseErr = errors.Join(releaseErr, dir.Close())
		}
		switch {
		case published:
			if result != nil || releaseErr != nil {
				result = ReasonInstallationUnconfirmed
			}
		case created:
			result = ReasonInstallationIncomplete
		case ctx.Err() != nil:
			result = ReasonStateIO
		default:
			result = ReasonInstallationInvalid
		}
	}()
	before := func(step string) error {
		if hook != nil && hook(step) != nil {
			return ReasonInstallationInvalid
		}
		if ctx.Err() != nil || (dir != nil && !installationRootMatches(dir)) {
			return ReasonInstallationInvalid
		}
		return nil
	}
	mkdir := func(name string) error {
		path := filepath.Join(root, name)
		if before("mkdir "+name) != nil || os.Mkdir(path, 0o700) != nil {
			return ReasonInstallationInvalid
		}
		created = true
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !privateOwned(info) || os.Chmod(path, 0o700) != nil {
			return ReasonInstallationIncomplete
		}
		return nil
	}

	_, err = os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		if err := mkdir("."); err != nil {
			return err
		}
	} else if err != nil {
		return ReasonInstallationInvalid
	}
	dir, err = openInstallationRoot(root)
	if err != nil {
		return err
	}
	if _, err := dir.Readdirnames(1); err != io.EOF {
		return ReasonInstallationInvalid
	}
	for _, name := range installationRecordNames() {
		if err := mkdir(filepath.Dir(name)); err != nil {
			return err
		}
	}
	fences, err = acquireSessionFencesWith(ctx, root, func(ctx context.Context, parent, name string) (sessionFenceGuard, error) {
		if err := before("lock " + name); err != nil {
			return nil, err
		}
		// First use also accepts an existing lock. Never adopt a name
		// already present in the new tree.
		if _, err := os.Lstat(filepath.Join(parent, name)); !errors.Is(err, os.ErrNotExist) {
			return nil, ReasonInstallationIncomplete
		}
		return lockfile.AcquireFirstUse(ctx, parent, name)
	})
	if err != nil {
		return ReasonInstallationIncomplete
	}
	data := [3][]byte{records.Journal, records.State, records.Receipt}
	for i, name := range installationRecordNames() {
		if before("write "+name) != nil || writeInstallationRecord(root, name, data[i], before) != nil {
			return ReasonInstallationIncomplete
		}
	}
	for _, name := range installationRecordNames() {
		parent := filepath.Dir(name)
		if before("sync "+parent) != nil || syncInstallationDirectory(filepath.Join(root, parent)) != nil {
			return ReasonInstallationIncomplete
		}
	}
	if before("sync .") != nil || dir.Sync() != nil ||
		before("sync ..") != nil || syncInstallationDirectory(filepath.Dir(root)) != nil {
		return ReasonInstallationIncomplete
	}

	status := publishInstallationMarker(dir, marker, func(step installationPublishStep, _ string, run func() error) error {
		if step == installationPublishParentSync {
			// The rename has committed. Cancellation no longer applies.
			if hook != nil && hook("sync published") != nil {
				return ReasonInstallationUnconfirmed
			}
			return run()
		}
		names := [...]string{"create marker", "write marker", "sync marker", "close marker", "publish"}
		if err := before(names[step]); err != nil {
			if step == installationPublishClose {
				_ = run()
			}
			return err
		}
		if step == installationPublishRename && (!installationStructure(root) || revalidateInstallationFences(ctx, root, fences) != nil || ctx.Err() != nil) {
			return ReasonInstallationIncomplete
		}
		return run()
	})
	published = status == installationPublishOK || status == installationPublishParentSyncFailed
	if !published {
		return ReasonInstallationIncomplete
	}
	if !installationRootMatches(dir) || status != installationPublishOK {
		return ReasonInstallationUnconfirmed
	}
	return nil
}

func writeInstallationRecord(root, name string, data []byte, before installationStepHook) (err error) {
	path := filepath.Join(root, name)
	if !installationDirectory(filepath.Dir(path)) {
		return ReasonInstallationIncomplete
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := before("sync " + name); err != nil {
		return err
	}
	return file.Sync()
}

func syncInstallationDirectory(path string) error {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
