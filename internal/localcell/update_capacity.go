//go:build linux

package localcell

import (
	"context"
	"io/fs"
	"maps"
	"math"
	"math/bits"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

const (
	errUpdateCapacityUnknown fixedCause = "localcell: update capacity is unknown"
	errUpdateCapacityChanged fixedCause = "localcell: update capacity tree changed"
)

type updateCapacityVolume struct{ blockSize, availableBlocks, freeInodes, kind uint64 }

func observeUpdateCapacityVolume(root *os.File) (updateCapacityVolume, error) {
	var directory unix.Stat_t
	var volume unix.Statfs_t
	if root == nil || unix.Fstat(int(root.Fd()), &directory) != nil || directory.Mode&unix.S_IFMT != unix.S_IFDIR ||
		unix.Fstatfs(int(root.Fd()), &volume) != nil {
		return updateCapacityVolume{}, errUpdateCapacityUnknown
	}
	return updateCapacityVolumeFromStat(volume)
}

func updateCapacityVolumeFromStat(volume unix.Statfs_t) (updateCapacityVolume, error) {
	if volume.Frsize <= 0 || volume.Bavail > volume.Blocks || volume.Files == 0 || volume.Ffree > volume.Files {
		return updateCapacityVolume{}, errUpdateCapacityUnknown
	}
	return updateCapacityVolume{uint64(volume.Frsize), volume.Bavail, volume.Ffree, uint64(volume.Type)}, nil
}

type updateCapacityUsage struct{ copyBytes, occupiedBytes, inodes uint64 }

type updateCapacityPolicy uint8

const updateCapacityPrivate, updateCapacityStagedProgram, updateCapacityInstallation updateCapacityPolicy = 0, 1, 2

// The second walk detects changes to entries closed during the first walk.
func measureUpdateCapacityTree(ctx context.Context, root *os.File, name string, blockSize uint64, policy updateCapacityPolicy) (updateCapacityUsage, error) {
	if root == nil || !fs.ValidPath(name) || blockSize == 0 {
		return updateCapacityUsage{}, errUpdateCapacityUnknown
	}
	before, after := make(map[string]unix.Stat_t), make(map[string]unix.Stat_t)
	if err := walkUpdateCapacityTree(ctx, root, name, name, blockSize, policy, 0, before, &updateCapacityUsage{}); err != nil {
		return updateCapacityUsage{}, err
	}
	var usage updateCapacityUsage
	if err := walkUpdateCapacityTree(ctx, root, name, name, blockSize, policy, 0, after, &usage); err != nil {
		return updateCapacityUsage{}, err
	}
	if !maps.Equal(before, after) {
		return updateCapacityUsage{}, errUpdateCapacityChanged
	}
	return usage, nil
}

func walkUpdateCapacityTree(ctx context.Context, parent *os.File, leaf, name string, blockSize uint64, policy updateCapacityPolicy, depth int, entries map[string]unix.Stat_t, usage *updateCapacityUsage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, err := openUpdateCapacityEntry(parent, leaf, unix.O_PATH|unix.O_NOFOLLOW)
	if err != nil {
		return err
	}
	defer func() { _ = entry.Close() }()
	var stat unix.Stat_t
	if unix.Fstat(int(entry.Fd()), &stat) != nil || (depth == 0 && stat.Mode&unix.S_IFMT != unix.S_IFDIR) ||
		policy != updateCapacityInstallation && (stat.Uid != uint32(os.Geteuid()) || !checkpointNameSupported(name) ||
			!allowsUpdateCapacityMode(stat, policy, depth, leaf) || !usage.addUpdateCapacityStat(stat, blockSize)) {
		return errUpdateCapacityUnknown
	}
	entries[name] = stat
	if stat.Mode&unix.S_IFMT == unix.S_IFDIR {
		dir, err := openUpdateCapacityEntry(entry, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOATIME)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		names, err := dir.Readdirnames(-1)
		if err != nil {
			return errUpdateCapacityUnknown
		}
		for _, child := range names {
			if err := walkUpdateCapacityTree(ctx, dir, child, path.Join(name, child), blockSize, policy, depth+1, entries, usage); err != nil {
				return err
			}
		}
	}
	var after unix.Stat_t
	if unix.Fstat(int(entry.Fd()), &after) != nil || after != stat {
		return errUpdateCapacityChanged
	}
	return nil
}

func allowsUpdateCapacityMode(stat unix.Stat_t, policy updateCapacityPolicy, depth int, leaf string) bool {
	switch stat.Mode {
	case unix.S_IFDIR | 0o700:
		return true
	case unix.S_IFDIR | 0o500:
		return policy == updateCapacityStagedProgram && depth == 0
	case unix.S_IFREG | 0o600:
		return stat.Nlink == 1 && (policy == updateCapacityPrivate || (depth == 1 && leaf == "generation.json"))
	case unix.S_IFREG | 0o644, unix.S_IFREG | 0o755:
		return stat.Nlink == 1 && policy == updateCapacityStagedProgram
	}
	return false
}

// O_PATH inspects a named member without opening a device or waiting on a
// regular-file lease. Only an admitted directory is reopened for enumeration.
func openUpdateCapacityEntry(parent *os.File, leaf string, flags uint64) (*os.File, error) {
	fd, err := unix.Openat2(int(parent.Fd()), leaf, &unix.OpenHow{
		Flags:   flags | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, errUpdateCapacityUnknown
	}
	return os.NewFile(uintptr(fd), leaf), nil
}

func (u *updateCapacityUsage) addUpdateCapacityStat(stat unix.Stat_t, blockSize uint64) bool {
	const statBlock = 512 // Linux st_blocks unit
	if stat.Size < 0 || stat.Blocks < 0 || uint64(stat.Blocks) > math.MaxUint64/statBlock {
		return false
	}
	allocated := uint64(stat.Blocks) * statBlock
	copySize := max(uint64(stat.Size), allocated)
	if stat.Mode&unix.S_IFMT == unix.S_IFDIR {
		copySize = max(copySize, blockSize)
	}
	add := func(total *uint64, size uint64) bool {
		padding := (blockSize - size%blockSize) % blockSize
		rounded, roundedOverflow := bits.Add64(size, padding, 0)
		sum, sumOverflow := bits.Add64(*total, rounded, 0)
		*total = sum
		return roundedOverflow == 0 && sumOverflow == 0
	}
	var inodeOverflow uint64
	u.inodes, inodeOverflow = bits.Add64(u.inodes, 1, 0)
	return inodeOverflow == 0 && add(&u.copyBytes, copySize) && add(&u.occupiedBytes, allocated)
}
