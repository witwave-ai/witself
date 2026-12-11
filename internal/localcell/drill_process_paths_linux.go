package localcell

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func drillPlatformProcessPath(ctx context.Context, root, pgDir string, clone *os.Root) (*os.File, error) {
	refusal := drillStartupError{reason: "profile_rebound"}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(pgDir) || filepath.Clean(pgDir) != pgDir {
		return nil, refusal
	}
	// Compare the rooted PGDATA handle to a walk from the filesystem root.
	// Openat with O_NOFOLLOW at every component rules out symlink aliases
	// even when they happen to point at the expected directory.
	if ctx.Err() != nil {
		return nil, refusal
	}
	held, err := drillPlatformOpen(clone, "pg", true)
	if err != nil {
		return nil, refusal
	}
	if ctx.Err() != nil {
		_ = held.Close()
		return nil, refusal
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == nil {
		for part := range strings.SplitSeq(strings.TrimPrefix(pgDir, "/"), "/") {
			if err = ctx.Err(); err != nil {
				_ = unix.Close(fd)
				break
			}
			next, openErr := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			_ = unix.Close(fd)
			fd, err = next, openErr
			if err != nil {
				break
			}
		}
	}
	if err == nil {
		named := os.NewFile(uintptr(fd), "drill pgdata path")
		info, statErr := named.Stat()
		match := drillReserveSame(held, info, statErr)
		if named.Close() == nil && match && ctx.Err() == nil {
			return held, nil
		}
	}
	_ = held.Close()
	return nil, refusal
}
