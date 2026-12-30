package hostentry

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"golang.org/x/sys/unix"
)

var syncBindingRoot = syncBindingDir

// prepareBinding is called with the installation's lifetime lock held.
func prepareBinding(root string, pair localcell.ServiceBindingPair, step func(string) error) error {
	dir := filepath.Join(root, "service")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode() != os.ModeDir|0700 || !bindingOwned(info) {
		return errors.New("localcell: service directory is not private")
	}
	// A prior preparation can have created service/ without persisting its name.
	if err := syncBindingRoot(root); err != nil {
		return err
	}

	path := filepath.Join(dir, servicebinding.FileName)
	record, err := readPreparationBinding(path)
	if err != nil {
		return err
	}
	if record.Generation == pair.Generation && record.ActivationRevision == pair.ActivationRevision {
		return nil
	}
	revision := record.Revision + 1
	if revision == 0 {
		revision = 1
	}
	raw, ok := servicebinding.Encode(servicebinding.Record{
		Generation: pair.Generation, ActivationRevision: pair.ActivationRevision, Revision: revision,
	})
	if !ok {
		return errors.New("localcell: service binding could not be encoded")
	}
	return writePreparationBinding(dir, path, raw, step)
}

func bindingOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

// A zero record means the name is absent or the private record is damaged.
func readPreparationBinding(path string) (servicebinding.Record, error) {
	var none servicebinding.Record
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	if info.Mode() != 0600 || !bindingOwned(info) {
		return none, localcell.ErrServiceOwnershipConflict
	}
	file, err := os.OpenFile(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return none, err
	}
	defer func() { _ = file.Close() }()
	info, err = file.Stat()
	if err != nil {
		return none, err
	}
	if info.Mode() != 0600 || !bindingOwned(info) {
		return none, localcell.ErrServiceOwnershipConflict
	}
	if info.Size() > servicebinding.MaxBytes {
		return none, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, servicebinding.MaxBytes+1))
	if err != nil {
		return none, err
	}
	record, _ := servicebinding.Decode(raw)
	return record, nil
}

func writePreparationBinding(dir, path string, raw []byte, step func(string) error) error {
	if step == nil {
		step = func(string) error { return nil }
	}
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	pending := tmp.Name()
	defer func() {
		_ = tmp.Close()
		if pending != "" {
			_ = os.Remove(pending)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if err := step("write"); err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := step("rename"); err != nil {
		return err
	}
	if err := os.Rename(pending, path); err != nil {
		return err
	}
	pending = ""
	if err := step("sync"); err != nil {
		return err
	}
	if err := syncBindingDir(dir); err != nil {
		return err
	}
	return step("published")
}

func syncBindingDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
