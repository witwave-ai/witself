//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package lockfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const openFlags = os.O_RDWR | syscall.O_NONBLOCK | syscall.O_NOFOLLOW | syscall.O_CLOEXEC

// AcquireExisting makes one nonwaiting attempt to acquire an existing lock.
// It reports ErrAbsent for a missing lock under the validated private directory.
func AcquireExisting(ctx context.Context, dir, name string) (*Guard, error) {
	return nativeLockOps().acquireExisting(ctx, dir, name)
}

// AcquireFirstUse exclusively creates a missing lock in an existing private
// directory. On a name collision it tries the same open as AcquireExisting.
// The caller is responsible for deciding where creation is allowed.
func AcquireFirstUse(ctx context.Context, dir, name string) (*Guard, error) {
	return nativeLockOps().acquireFirstUse(ctx, dir, name)
}

type unixLockOps struct {
	beforeOpen      func()
	afterParentOpen func()
	afterCollision  func()
	afterOpen       func(*os.File)
	flock           func(*os.File, int) error
	close           func(*os.File) error
}

func nativeLockOps() unixLockOps {
	return unixLockOps{flock: nativeFlock, close: (*os.File).Close}
}

type directoryIdentity struct {
	path string
	info os.FileInfo
}

type lockPath struct {
	directories []directoryIdentity
	name        string
}

func (p lockPath) parent() directoryIdentity {
	return p.directories[len(p.directories)-1]
}

func (p lockPath) fullName() string {
	return filepath.Join(p.parent().path, p.name)
}

type unixLock struct {
	path   lockPath
	file   *os.File
	ops    unixLockOps
	locked bool
}

func (ops unixLockOps) acquireExisting(ctx context.Context, dir, name string) (*Guard, error) {
	return ops.acquire(ctx, dir, name, openExisting)
}

func (ops unixLockOps) acquireFirstUse(ctx context.Context, dir, name string) (*Guard, error) {
	return ops.acquire(ctx, dir, name, ops.openFirstUse)
}

func (ops unixLockOps) acquire(ctx context.Context, dir, name string, open func(context.Context, lockPath) (*os.File, error)) (guard *Guard, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validLocation(dir, name) {
		return nil, ErrUnsafe
	}
	directories, err := inspectDirectories(dir)
	if err != nil {
		return nil, err
	}
	path := lockPath{directories: directories, name: name}
	if ops.beforeOpen != nil {
		ops.beforeOpen()
	}
	file, err := open(ctx, path)
	if file == nil {
		return nil, err
	}
	lock := &unixLock{path: path, file: file, ops: ops}
	defer func() {
		if guard == nil && lock.release() != nil {
			err = ErrUnsafe
		}
	}()
	if err != nil {
		return nil, err
	}
	if ops.afterOpen != nil {
		ops.afterOpen(file)
	}
	if err := lock.revalidate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ops.flock(file, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrBusy
		}
		return nil, ErrUnsafe
	}
	lock.locked = true
	guard = &Guard{state: &guardState{dir: dir, name: name, lock: lock}}
	if err := guard.Revalidate(ctx); err != nil {
		return nil, err
	}
	return guard, nil
}

// The private tree's owner can rename its directories. A path open can
// briefly reach a different object during such a rename. We inspect metadata
// only, and never try to lock until the handle, name, and saved identities
// agree. The checks do not make these operations atomic against the owner.
func openExisting(ctx context.Context, path lockPath) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := path.fullName()
	file, err := os.OpenFile(name, openFlags, 0)
	if err == nil {
		return file, nil
	}
	if !errors.Is(err, syscall.ENOENT) {
		return nil, ErrUnsafe
	}
	_, err = os.Lstat(name)
	if errors.Is(err, syscall.ENOENT) && path.revalidateDirectories() == nil {
		return nil, ErrAbsent
	}
	return nil, ErrUnsafe
}

func (ops unixLockOps) openFirstUse(ctx context.Context, path lockPath) (_ *os.File, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path.parent().path)
	if err != nil {
		return nil, ErrUnsafe
	}
	defer func() {
		if root.Close() != nil {
			err = ErrUnsafe
		}
	}()
	if ops.afterParentOpen != nil {
		ops.afterParentOpen()
	}
	info, err := root.Stat(".")
	if err != nil || !privateDirectory(info) || !os.SameFile(path.parent().info, info) || path.revalidateDirectories() != nil {
		return nil, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := root.OpenFile(path.name, openFlags|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, syscall.EEXIST) {
		if ops.afterCollision != nil {
			ops.afterCollision()
		}
		return openExisting(ctx, path)
	}
	if err != nil {
		return nil, ErrUnsafe
	}
	// The inherited mask can clear owner bits from the creation mode.
	if err := file.Chmod(0o600); err != nil {
		return file, ErrUnsafe
	}
	return file, nil
}

func inspectDirectories(dir string) ([]directoryIdentity, error) {
	var directories []directoryIdentity
	for path := dir; ; path = filepath.Dir(path) {
		directories = append(directories, directoryIdentity{path: path})
		if filepath.Dir(path) == path {
			break
		}
	}
	slices.Reverse(directories)
	for i := range directories {
		info, err := os.Lstat(directories[i].path)
		if err != nil || !info.IsDir() {
			return nil, ErrUnsafe
		}
		directories[i].info = info
	}
	if !privateDirectory(directories[len(directories)-1].info) {
		return nil, ErrUnsafe
	}
	return directories, nil
}

func (p lockPath) revalidateDirectories() error {
	for _, component := range p.directories {
		info, err := os.Lstat(component.path)
		if err != nil || !info.IsDir() || !os.SameFile(component.info, info) {
			return ErrUnsafe
		}
		if component.path == p.parent().path && !privateDirectory(info) {
			return ErrUnsafe
		}
	}
	return nil
}

func privateDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0o700 && stat.Uid == uint32(os.Geteuid())
}

func privateFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && info.Mode().Perm() == 0o600 &&
		stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

func (l *unixLock) revalidate() error {
	handle, err := l.file.Stat()
	if err != nil || !privateFile(handle) {
		return ErrUnsafe
	}
	name, err := os.Lstat(l.path.fullName())
	if err != nil || !privateFile(name) || !os.SameFile(handle, name) || handle.Mode() != name.Mode() {
		return ErrUnsafe
	}
	return l.path.revalidateDirectories()
}

func (l *unixLock) release() error {
	var unlockErr error
	if l.locked {
		unlockErr = l.ops.flock(l.file, syscall.LOCK_UN)
	}
	closeErr := l.ops.close(l.file)
	if unlockErr != nil || closeErr != nil {
		return ErrUnsafe
	}
	return nil
}

func nativeFlock(file *os.File, operation int) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := raw.Control(func(fd uintptr) {
		lockErr = syscall.Flock(int(fd), operation)
	}); err != nil {
		return err
	}
	return lockErr
}

func validLocation(dir, name string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && !strings.ContainsRune(dir, 0) &&
		name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:\x00")
}
