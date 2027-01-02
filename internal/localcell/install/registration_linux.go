package install

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"golang.org/x/sys/unix"
)

const registrationRecord = "service/registered"

// NUL separates arbitrary Linux path bytes without quoting or UTF-8 conversion.
// Version 1 has exactly two paths, in unit then enablement order.
const registrationVersion = "v1\x00"
const registrationLimit = int64(len(registrationVersion) + 2*unix.PathMax)

type unitPaths struct {
	unit, link string
}

type systemdPaths interface {
	SystemdUnitPaths(localcell.ServiceIdentity) (unit, link string)
}

func plannedPaths(adapter localcell.ServiceAdapter, d localcell.ServiceDescriptor) unitPaths {
	a, ok := adapter.(systemdPaths)
	if !ok {
		return unitPaths{}
	}
	unit, link := a.SystemdUnitPaths(d)
	return unitPaths{unit, link}
}

func (p unitPaths) valid(id string) bool {
	name := "witself-cell-" + id + ".service"
	dir := filepath.Dir(p.unit)
	return filepath.IsAbs(dir) && filepath.Base(dir) == "user" && filepath.Base(filepath.Dir(dir)) == "systemd" &&
		len(p.unit) < unix.PathMax && len(p.link) < unix.PathMax &&
		!strings.ContainsRune(p.unit, 0) && p.unit == filepath.Join(dir, name) &&
		p.link == filepath.Join(dir, "default.target.wants", name)
}

func (p unitPaths) encode() string {
	return registrationVersion + p.unit + "\x00" + p.link
}

func validRegistration(info os.FileInfo, uid int) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return info.Mode() == 0600 && stat.Nlink == 1 && stat.Uid == uint32(uid) && info.Size() <= registrationLimit
}

func registrationFile(dir *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name,
		flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func registrationBytes(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil || !validRegistration(info, os.Geteuid()) {
		return "", ServiceConflict
	}
	data, err := io.ReadAll(io.LimitReader(f, registrationLimit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", ServiceConflict
	}
	return string(data), nil
}

func readRegistration(root, id string) (unitPaths, error) {
	dir, err := os.OpenFile(filepath.Join(root, "service"), unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return unitPaths{}, nil
	}
	if err != nil {
		return unitPaths{}, ServiceConflict
	}
	defer func() { _ = dir.Close() }()
	f, err := registrationFile(dir, filepath.Base(registrationRecord), unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return unitPaths{}, nil
	}
	if err != nil {
		return unitPaths{}, ServiceConflict
	}
	defer func() { _ = f.Close() }()
	data, err := registrationBytes(f)
	body, ok := strings.CutPrefix(data, registrationVersion)
	unit, link, found := strings.Cut(body, "\x00")
	p := unitPaths{unit, link}
	if err != nil || !ok || !found || !p.valid(id) {
		return unitPaths{}, ServiceConflict
	}
	return p, nil
}

// Publish under the descriptor's owner lock. On the creation path the
// handoff lock spans publication and Apply. Even a failed Apply can leave
// a unit behind, so never roll this record back. unchanged runs under the
// owner lock before a missing record is written.
func recordRegistration(ctx context.Context, d localcell.ServiceDescriptor, adapter localcell.ServiceAdapter, wait func(context.Context) bool, unchanged func() error) (bool, error) {
	root := d.Root
	paths := plannedPaths(adapter, d)
	if !paths.valid(d.InstallationID) {
		return false, ServiceConflict
	}
	owner, err := lockfile.AcquireExisting(ctx, root, ".owner.lock")
	for err == lockfile.ErrBusy && wait != nil && wait(ctx) {
		owner, err = lockfile.AcquireExisting(ctx, root, ".owner.lock")
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = owner.Close() }()
	cell, err := localcell.New(localcell.Config{Root: root})
	if err != nil {
		return false, ServiceConflict
	}
	if err := cell.AdmitServiceRegistration(ctx); err != nil {
		return false, err
	}
	dir, err := os.OpenFile(filepath.Join(root, "service"), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, ServiceRegistrationFailed
	}
	defer func() { _ = dir.Close() }()
	f, err := registrationFile(dir, filepath.Base(registrationRecord), unix.O_RDONLY)
	if err == nil {
		return false, syncRegistration(dir, f, paths)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, ServiceConflict
	}
	if err := unchanged(); err != nil {
		return false, err
	}
	return publishRegistration(dir, paths)
}

// Retry both syncs even after an interrupted first publication.
func syncRegistration(dir, f *os.File, paths unitPaths) error {
	data, err := registrationBytes(f)
	if err != nil || data != paths.encode() {
		_ = f.Close()
		return ServiceConflict
	}
	syncErr := f.Sync()
	if f.Close() != nil || syncErr != nil || dir.Sync() != nil {
		return ServiceRegistrationFailed
	}
	return nil
}

// registrationPending is the private name a record is written under before
// it is published. Readers never open it; the next publication replaces it.
const registrationPending = ".registered.pending"

// Tests replace this to cut a write short.
var registrationWrite = func(f *os.File, data string) error {
	_, err := f.WriteString(data)
	return err
}

// Write and sync the whole record under a private name, then publish it
// without replacing an existing one. A crash leaves no record or a whole one.
func publishRegistration(dir *os.File, paths unitPaths) (created bool, err error) {
	fd := int(dir.Fd())
	switch err := unix.Unlinkat(fd, registrationPending, 0); {
	case err == nil:
		created = true
	case !errors.Is(err, unix.ENOENT):
		return false, ServiceRegistrationFailed
	}
	f, err := registrationFile(dir, registrationPending, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return created, ServiceRegistrationFailed
	}
	info, err := f.Stat()
	if err == nil && !validRegistration(info, os.Geteuid()) {
		err = ServiceRegistrationFailed
	}
	if err == nil {
		err = registrationWrite(f, paths.encode())
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = unix.Renameat2(fd, registrationPending, fd, filepath.Base(registrationRecord), unix.RENAME_NOREPLACE)
	}
	if err != nil {
		_ = unix.Unlinkat(fd, registrationPending, 0)
		if errors.Is(err, unix.EEXIST) {
			return true, ServiceConflict
		}
		return true, ServiceRegistrationFailed
	}
	if dir.Sync() != nil {
		return true, ServiceRegistrationFailed
	}
	return true, nil
}

// A dangling dependency link still names the unit. Only ENOENT proves
// absence, never a permission error or another inspection failure.
func (p unitPaths) absent() bool {
	if p == (unitPaths{}) {
		return true
	}
	_, unitErr := os.Lstat(p.unit)
	_, linkErr := os.Lstat(p.link)
	return errors.Is(unitErr, os.ErrNotExist) && errors.Is(linkErr, os.ErrNotExist)
}
