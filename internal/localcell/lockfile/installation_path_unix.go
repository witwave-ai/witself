//go:build linux || darwin

package lockfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var errInstallationPathRefused = errors.New("installation path refused")

// InstallationPhysicalPath resolves an installation path without modifying the
// filesystem. A caller must use the returned path, check ownership, layout,
// managed ancestors, the installation record, and identity, then revalidate.
// This pathname lookup provides no protection against concurrent replacement
// by the same owner.
func InstallationPhysicalPath(proposed string) (string, error) {
	const root = string(filepath.Separator)
	if !filepath.IsAbs(proposed) || proposed == root || filepath.Clean(proposed) != proposed {
		return "", errInstallationPathRefused
	}

	// ENOENT can come from a dangling ancestor. Stop at the first entry
	// Lstat finds, including a symlink, and require a real directory there.
	for ancestor := proposed; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Lstat(ancestor)
		if err != nil {
			if os.IsNotExist(err) && ancestor != root {
				continue
			}
			return "", errInstallationPathRefused
		}
		if !info.IsDir() && (ancestor == proposed || info.Mode()&os.ModeSymlink == 0) {
			return "", errInstallationPathRefused
		}

		physical, err := filepath.EvalSymlinks(ancestor)
		if err != nil {
			return "", errInstallationPathRefused
		}
		info, err = os.Lstat(physical)
		if err != nil || !info.IsDir() {
			return "", errInstallationPathRefused
		}
		suffix := strings.TrimPrefix(proposed[len(ancestor):], root)
		return filepath.Join(physical, suffix), nil
	}
}
