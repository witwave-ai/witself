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
// final no-replace rename commits it. ReasonInstallationIncomplete means that
// this call did not finish. Another creator may have taken over a root that was
// still empty, so that result gives no right to remove the directory. The
// recorded root keeps the caller's spelling, so on a volume that ignores letter
// case a session refuses the same root under another spelling.
func CreateInstallation(ctx context.Context, root, id string) error {
	return createInstallation(ctx, root, id, os.Geteuid(), nil, nil)
}

// An optional instance-local hook runs just before each operation.
type installationStepHook func(step string) error

// installationSyncTarget is the file or directory that one sync makes durable.
type installationSyncTarget interface {
	Stat() (os.FileInfo, error)
	Sync() error
}

// An optional instance-local hook replaces every sync of one creation. A nil
// hook runs the real one.
type installationSyncHook func(installationSyncTarget) error

func (hook installationSyncHook) run(target installationSyncTarget) error {
	if hook == nil {
		return target.Sync()
	}
	return hook(target)
}

// pendingInstallationMarker stands for the open file that the publication
// helper keeps to itself: its temporary name, and the helper's own sync.
type pendingInstallationMarker struct {
	path string
	sync func() error
}

func (m pendingInstallationMarker) Stat() (os.FileInfo, error) { return os.Lstat(m.path) }
func (m pendingInstallationMarker) Sync() error                { return m.sync() }

func createInstallation(ctx context.Context, proposed, id string, uid int, hook installationStepHook, syncHook installationSyncHook) (result error) {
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

	var dir, parentDir *os.File
	var fences *sessionFences
	created, published := false, false
	defer func() {
		releaseErr := fences.close()
		for _, held := range []*os.File{dir, parentDir} {
			if held != nil {
				releaseErr = errors.Join(releaseErr, held.Close())
			}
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

	// A parent that cannot be opened could not be synced at the end either.
	// Find that out while nothing has been created.
	parentDir, err = os.OpenFile(filepath.Dir(root), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return ReasonInstallationInvalid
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
		// The exclusive create refuses a name that is already taken, so a
		// lock file that another process made before is never adopted.
		file, err := createInstallationFile(filepath.Join(parent, name))
		if err != nil {
			return nil, err
		}
		if err := errors.Join(syncHook.run(file), file.Close()); err != nil {
			return nil, err
		}
		return lockfile.AcquireExisting(ctx, parent, name)
	})
	if err != nil {
		return ReasonInstallationIncomplete
	}
	data := [3][]byte{records.Journal, records.State, records.Receipt}
	for i, name := range installationRecordNames() {
		if before("write "+name) != nil || writeInstallationRecord(root, name, data[i], before, syncHook) != nil {
			return ReasonInstallationIncomplete
		}
	}
	for _, name := range installationRecordNames() {
		parent := filepath.Dir(name)
		if before("sync "+parent) != nil || syncInstallationDirectory(filepath.Join(root, parent), syncHook) != nil {
			return ReasonInstallationIncomplete
		}
	}
	if before("sync .") != nil || syncHook.run(dir) != nil ||
		before("sync ..") != nil || !installationParentMatches(parentDir, root) || syncHook.run(parentDir) != nil {
		return ReasonInstallationIncomplete
	}

	status := publishInstallationMarker(dir, marker, func(step installationPublishStep, temporary string, run func() error) error {
		if step == installationPublishParentSync {
			// The rename has committed. Cancellation no longer applies.
			if hook != nil && hook("sync published") != nil {
				return ReasonInstallationUnconfirmed
			}
			// This is the handle that the helper itself would sync.
			return syncHook.run(dir)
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
		if step == installationPublishFileSync {
			return syncHook.run(pendingInstallationMarker{filepath.Join(root, temporary), run})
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

// createInstallationFile makes a new private file. It never opens an existing
// one, and the process mask does not change the mode.
func createInstallationFile(path string) (*os.File, error) {
	if !installationDirectory(filepath.Dir(path)) {
		return nil, ReasonInstallationIncomplete
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func writeInstallationRecord(root, name string, data []byte, before installationStepHook, syncHook installationSyncHook) (err error) {
	file, err := createInstallationFile(filepath.Join(root, name))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := before("sync " + name); err != nil {
		return err
	}
	return syncHook.run(file)
}

func syncInstallationDirectory(path string, syncHook installationSyncHook) error {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	return errors.Join(syncHook.run(dir), dir.Close())
}
