package install

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"golang.org/x/sys/unix"
)

// bindingState says what stands at the name of the service record that names a
// generation. The zero value is that nothing stands there.
type bindingState int

const (
	bindingAbsent  bindingState = iota
	bindingDamaged              // A private file of this user that holds no record.
	bindingRecord
)

// errBindingRefused stands for a foreign object at the record's name and for a
// failed read. Both get the same answer, so they are not told apart.
var errBindingRefused = errors.New("install: service binding refused")

// readServiceBinding says what stands at the record's name below the root. It
// takes no lock, waits for nothing, follows no link and writes nothing. It asks
// neither whether the generation is installed nor whether it is activated, and
// it leaves the folder's mode to the descriptor's own read.
func readServiceBinding(root string) (servicebinding.Record, bindingState, error) {
	var none servicebinding.Record
	dir, err := os.OpenFile(filepath.Join(root, "service"), unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return none, bindingAbsent, nil
	}
	if err != nil {
		return none, bindingAbsent, errBindingRefused
	}
	defer func() { _ = dir.Close() }()
	fd, err := unix.Openat(int(dir.Fd()), servicebinding.FileName,
		unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return none, bindingAbsent, nil
	}
	if err != nil {
		return none, bindingAbsent, errBindingRefused
	}
	file := os.NewFile(uintptr(fd), servicebinding.FileName)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !privateBinding(info) {
		return none, bindingAbsent, errBindingRefused
	}
	if info.Size() > servicebinding.MaxBytes {
		return none, bindingDamaged, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, servicebinding.MaxBytes+1))
	if err != nil {
		return none, bindingAbsent, errBindingRefused
	}
	// Decode refuses more bytes than the limit too, if the file has grown.
	record, ok := servicebinding.Decode(raw)
	if !ok {
		return none, bindingDamaged, nil
	}
	return record, bindingRecord, nil
}

// privateBinding accepts a regular file of this user with mode exactly 0600.
// The number of its links is not looked at.
func privateBinding(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == 0600 && stat.Uid == uint32(os.Geteuid())
}
