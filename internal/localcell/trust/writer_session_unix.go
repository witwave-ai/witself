//go:build linux || darwin

package trust

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// Both readers and writers pin the root and its record. Only writers hold
// fences. The owner of a writerSession serializes its operations and close.
type installationView struct {
	root, id    string
	dir, marker *os.File
	raw         []byte
	lstat       installationLook
}

type writerSession struct {
	*installationView
	fences  *sessionFences
	failed  error
	observe func(string) // optional, local to this session
}

func openWriterSession(ctx context.Context, root string) (*writerSession, error) {
	return openWriterSessionWith(ctx, root, acquireSessionFences)
}

func openWriterSessionWith(ctx context.Context, root string, acquire func(context.Context, string) (*sessionFences, error)) (*writerSession, error) {
	return openWriterSessionLooking(ctx, root, os.Lstat, acquire)
}

func openWriterSessionLooking(ctx context.Context, root string, lstat installationLook, acquire func(context.Context, string) (*sessionFences, error)) (*writerSession, error) {
	if ctx.Err() != nil {
		return nil, ReasonStateIO
	}
	physical, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	view, err := openInstallationView(physical, lstat)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ReasonStateIO
		}
		return nil, err
	}
	return openWriterSessionView(ctx, view, acquire)
}

// openWriterSessionView takes ownership of the opened root and marker.
func openWriterSessionView(ctx context.Context, view *installationView, acquire func(context.Context, string) (*sessionFences, error)) (_ *writerSession, err error) {
	s := &writerSession{installationView: view}
	defer func() {
		if err != nil {
			if s.release() != nil {
				err = ReasonInstallationInvalid
			}
			if ctx.Err() != nil {
				err = ReasonStateIO
			}
		}
	}()
	s.fences, err = acquire(ctx, view.root)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, ReasonStateIO
		case errors.Is(err, lockfile.ErrBusy) && !errors.Is(err, lockfile.ErrUnsafe):
			return nil, ReasonInstallationBusy
		default:
			return nil, ReasonInstallationInvalid
		}
	}
	if err := s.revalidate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// A writer may be replacing a record at this first look, so allow a private
// record whose last link just disappeared. Writers check strictly after
// taking the locks and readers check strictly before returning their data.
func openInstallationView(physical string, lstat installationLook) (*installationView, error) {
	s, err := openInstallationRecord(physical)
	if err != nil {
		return nil, err
	}
	s.lstat = lstat
	if !installationStructureBeforeFences(physical, lstat) {
		_ = s.release()
		return nil, ReasonInstallationInvalid
	}
	return s, nil
}

// Keep the marker open so an unlinked inode cannot be recycled.
func openInstallationRecord(physical string) (_ *installationView, err error) {
	dir, err := openInstallationRoot(physical)
	if err != nil {
		return nil, err
	}
	s := &installationView{root: physical, dir: dir}
	defer func() {
		if err != nil {
			_ = s.release()
		}
	}()
	path := filepath.Join(physical, installationMarker)
	s.marker, err = os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	s.raw, err = s.readMarker()
	if err != nil {
		return nil, err
	}
	s.id, err = lockfile.DecodeInstallationRecord(s.raw, physical, strconv.Itoa(os.Geteuid()))
	if err != nil {
		return nil, ReasonInstallationInvalid
	}

	return s, nil
}

// A reader checks the same recorded identity, layout and lock metadata on
// both sides of its reads. It never opens a lock or tests for contention.
func readInstallation(root string, read func(installationID string) error) error {
	return readInstallationLooking(root, os.Lstat, read)
}

func readInstallationLooking(root string, lstat installationLook, read func(installationID string) error) error {
	if err := privateDirectory(root, false); err != nil {
		return err
	}
	view, err := openInstallationView(root, lstat)
	if err != nil {
		return err
	}
	defer func() { _ = view.release() }()
	if checkInstallationLocks(root) != nil {
		return ReasonInstallationInvalid
	}
	err = read(view.id)
	if !view.matches() || !installationStructureWith(root, lstat, installationFile) || checkInstallationLocks(root) != nil {
		return ReasonInstallationInvalid
	}
	return err
}

func (s *installationView) readMarker() ([]byte, error) {
	const limit = lockfile.InstallationRecordMaxBytes
	info, err := s.marker.Stat()
	if err != nil || !installationFile(info) || info.Size() > limit {
		return nil, ReasonInstallationInvalid
	}
	raw, err := io.ReadAll(io.NewSectionReader(s.marker, 0, limit+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil, ReasonInstallationInvalid
	}
	named, err := os.Lstat(s.marker.Name())
	if err != nil || !installationFile(named) || !os.SameFile(info, named) || named.Size() != info.Size() {
		return nil, ReasonInstallationInvalid
	}
	return raw, nil
}

func (s *writerSession) revalidate(ctx context.Context) error {
	if s == nil || s.dir == nil {
		return ReasonInstallationInvalid
	}
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	if !s.matches() || !installationStructureWith(s.root, s.lstat, installationFile) {
		return ReasonInstallationInvalid
	}
	return revalidateInstallationFences(ctx, s.root, s.fences)
}

func (s *installationView) matches() bool {
	if !installationRootMatches(s.dir) {
		return false
	}
	raw, err := s.readMarker()
	return err == nil && bytes.Equal(raw, s.raw)
}

func (s *installationView) release() error {
	var err error
	if s.marker != nil {
		err = s.marker.Close()
	}
	err = errors.Join(err, s.dir.Close())
	s.dir, s.marker = nil, nil
	return err
}

func (s *writerSession) release() error {
	err := s.fences.close()
	s.fences = nil
	return errors.Join(err, s.installationView.release())
}

func (s *writerSession) close() error {
	if s == nil {
		return ReasonInstallationInvalid
	}
	if s.dir == nil {
		return nil
	}
	check := s.revalidate(context.Background())
	if s.release() != nil || check != nil {
		return ReasonInstallationInvalid
	}
	return nil
}
