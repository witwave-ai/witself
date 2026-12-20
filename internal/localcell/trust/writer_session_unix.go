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

// A single writer owns the session and serializes its checks and close.
// Keep the marker open too, so an unlinked inode cannot be recycled.
type writerSession struct {
	root, id    string
	dir, marker *os.File
	raw         []byte
	fences      *sessionFences
}

func openWriterSession(ctx context.Context, root string) (*writerSession, error) {
	return openWriterSessionWith(ctx, root, acquireSessionFences)
}

func openWriterSessionWith(ctx context.Context, root string, acquire func(context.Context, string) (*sessionFences, error)) (_ *writerSession, err error) {
	if ctx.Err() != nil {
		return nil, ReasonStateIO
	}
	physical, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	dir, err := openInstallationRoot(physical)
	if err != nil {
		return nil, err
	}
	s := &writerSession{root: physical, dir: dir}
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
	if err != nil || !installationStructureBeforeFences(physical) {
		return nil, ReasonInstallationInvalid
	}

	s.fences, err = acquire(ctx, physical)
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
	if !installationStructure(physical) {
		return nil, ReasonInstallationInvalid
	}
	return s, nil
}

func (s *writerSession) readMarker() ([]byte, error) {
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
	if !installationRootMatches(s.dir) {
		return ReasonInstallationInvalid
	}
	raw, err := s.readMarker()
	if err != nil || !bytes.Equal(raw, s.raw) {
		return ReasonInstallationInvalid
	}
	return revalidateInstallationFences(ctx, s.root, s.fences)
}

func (s *writerSession) release() error {
	err := s.fences.close()
	if s.marker != nil {
		err = errors.Join(err, s.marker.Close())
	}
	err = errors.Join(err, s.dir.Close())
	s.dir, s.marker, s.fences = nil, nil, nil
	return err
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
