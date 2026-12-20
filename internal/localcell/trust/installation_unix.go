//go:build linux || darwin

package trust

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func installationRecordNames() [3]string {
	return [3]string{"payload/handoff.json", "trust/trust-state.json", "channel/receipt.json"}
}

func installationDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && installationDirectoryInfo(info)
}

func installationDirectoryInfo(info os.FileInfo) bool {
	return info.Mode() == os.ModeDir|0o700 && privateOwned(info)
}

func installationFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == 0o600 && privateOwned(info) && stat.Nlink == 1
}

func installationFileUnlinked(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 0
}

func installationFileOrReplaced(info os.FileInfo) bool {
	return installationFile(info) || info.Mode() == 0o600 && privateOwned(info) && installationFileUnlinked(info)
}

// These checks detect changes at the checkpoints. The same user can still
// exchange a directory between a successful check and the next use of a path.
func installationRootMatches(root *os.File) bool {
	if privatePathComponents(root.Name()) != nil {
		return false
	}
	held, err := root.Stat()
	if err != nil || !installationDirectoryInfo(held) {
		return false
	}
	named, err := os.Lstat(root.Name())
	return err == nil && os.SameFile(held, named) && installationDirectoryInfo(named)
}

// installationParentMatches reports whether the held directory is the one that
// contains the root under its current name.
func installationParentMatches(parent *os.File, root string) bool {
	held, err := parent.Stat()
	if err != nil {
		return false
	}
	named, err := os.Lstat(filepath.Dir(root))
	return err == nil && os.SameFile(held, named)
}

func openInstallationRoot(path string) (*os.File, error) {
	root, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	if !installationRootMatches(root) {
		_ = root.Close()
		return nil, ReasonInstallationInvalid
	}
	return root, nil
}

// A writer replaces a record by renaming another file over its name. A look at
// the name in that moment can still reach the replaced file, which has no link
// left. Take at most this many looks before judging.
const installationRecordLooks = 4

type installationLook func(string) (os.FileInfo, error)

func installationStructure(root string) bool {
	return installationStructureWith(root, os.Lstat, installationFile)
}

// Before a session holds the locks, another writer can be replacing records,
// and a name can lead to the replaced file for longer than any number of looks.
// Accept that file here. The attempt to lock then meets the writer, and once
// the locks are held installationStructure judges again.
func installationStructureBeforeFences(root string, lstat installationLook) bool {
	return installationStructureWith(root, lstat, installationFileOrReplaced)
}

func installationStructureWith(root string, lstat installationLook, accepted func(os.FileInfo) bool) bool {
	for _, name := range installationRecordNames() {
		path := filepath.Join(root, name)
		if !installationDirectory(filepath.Dir(path)) {
			return false
		}
		info, err := lstat(path)
		for looks := 1; looks < installationRecordLooks && err == nil && installationFileUnlinked(info); looks++ {
			info, err = lstat(path)
		}
		if err != nil || !accepted(info) {
			return false
		}
	}
	return true
}

func revalidateInstallationFences(ctx context.Context, root string, fences *sessionFences) error {
	if err := fences.revalidate(ctx); err != nil {
		if ctx.Err() != nil {
			return ReasonStateIO
		}
		return ReasonInstallationInvalid
	}
	return checkInstallationLocks(root)
}

func checkInstallationLocks(root string) error {
	// The shared lock policy checks permission bits. Installation files
	// additionally exclude special mode bits.
	for _, lock := range InstallationFenceLocations(root) {
		info, err := os.Lstat(filepath.Join(lock.Dir, lock.Name))
		if err != nil || !installationFile(info) {
			return ReasonInstallationInvalid
		}
	}
	return nil
}
