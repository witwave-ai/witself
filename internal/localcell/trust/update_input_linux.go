package trust

import (
	"errors"
	"os"
	"slices"

	"golang.org/x/sys/unix"
)

type updateInputReceipt struct {
	set      VerifiedSet
	state    StateSnapshot
	verifier *Verifier
	checker  Verifier
}

func (s *updateSession) readUpdateInput(directory string, roots []PublicKey, clock Clock, expectedTag, targetOS, arch string) (SetBundle, error) {
	var bundle SetBundle
	err := s.use(func() error {
		if expectedTag == "" {
			return ReasonWrongTag
		}
		if err := s.checkPublicationEffect(); err != nil {
			return err
		}
		dir, err := openUpdateInput(directory, s.inputProbe)
		if err != nil {
			return err
		}
		defer func() { _ = dir.file.Close() }()

		input := setDirectoryInput{read: dir.read, lstat: dir.lstat, rotationNames: func() error { return checkRotationNames(dir.file) }}
		opts := Options{Roots: roots, Clock: clock, ExpectedTag: expectedTag, OS: targetOS, Arch: arch}
		bundle, err = readSetDirectory(input, opts, true, func() (*MemoryState, error) {
			snapshot, err := s.verification.Load()
			return &MemoryState{state: snapshot}, err
		})
		if err == nil {
			bundle.Archives = make(map[string]string, len(bundle.Platform.Components))
			for _, component := range bundle.Platform.Components {
				archive := component.Archive
				err = dir.member(archive.Name, MaxArchiveBytes, func(file *os.File) error {
					return verifyArchiveBytes(s.ctx, file, archive)
				})
				if err != nil {
					break
				}
				bundle.Archives[archive.Name] = archive.Name
			}
		}
		directoryErr := dir.revalidate(directory)
		if holdErr := s.checkPublicationEffect(); holdErr != nil {
			return holdErr
		}
		if directoryErr != nil {
			return directoryErr
		}
		if err != nil {
			return err
		}
		next, err := bundle.State.Load()
		if err != nil {
			return err
		}
		s.verification.state = cloneState(next)
		s.input = updateInputReceipt{
			set:      VerifiedSet{Document: slices.Clone(bundle.Set.Document), Envelope: slices.Clone(bundle.Set.Envelope)},
			state:    next,
			verifier: bundle.Verifier,
			checker:  *bundle.Verifier,
		}
		return nil
	})
	if err != nil {
		return SetBundle{}, err
	}
	return bundle, nil
}

type updateInputDirectory struct {
	file  *os.File
	stat  unix.Stat_t
	probe func(string)
}

func openUpdateInput(directory string, probe func(string)) (updateInputDirectory, error) {
	var stat unix.Stat_t
	fd, err := unix.Openat2(unix.AT_FDCWD, directory, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return updateInputDirectory{}, errors.New("input_unavailable")
	}
	if unix.Fstat(fd, &stat) != nil {
		_ = unix.Close(fd)
		return updateInputDirectory{}, errors.New("input_unavailable")
	}
	return updateInputDirectory{file: os.NewFile(uintptr(fd), "set directory"), stat: stat, probe: probe}, nil
}

func (dir updateInputDirectory) revalidate(directory string) error {
	var named unix.Stat_t
	if unix.Lstat(directory, &named) != nil || !sameUpdateInput(dir.stat, named) {
		return errors.New("input_unavailable")
	}
	return nil
}

func (dir updateInputDirectory) lstat(name string) error {
	var stat unix.Stat_t
	return unix.Fstatat(int(dir.file.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW)
}

func (dir updateInputDirectory) read(name string, limit int64) (data []byte, err error) {
	err = dir.member(name, limit, func(file *os.File) error {
		data, err = readBoundedTrustInput(file, limit)
		return err
	})
	return data, err
}

func (dir updateInputDirectory) member(name string, limit int64, read func(*os.File) error) error {
	var before, opened, after unix.Stat_t
	parent := int(dir.file.Fd())
	if unix.Fstatat(parent, name, &before, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 || before.Size > limit {
		return errors.New("input_unavailable")
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("input_unavailable")
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() { _ = file.Close() }()
	if unix.Fstat(fd, &opened) != nil || !sameUpdateInput(before, opened) {
		return errors.New("input_unavailable")
	}
	err = read(file)
	if err == nil && dir.probe != nil {
		dir.probe(name)
	}
	if unix.Fstatat(parent, name, &after, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameUpdateInput(opened, after) {
		return errors.New("input_unavailable")
	}
	return err
}

func sameUpdateInput(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Nlink == b.Nlink &&
		a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}
