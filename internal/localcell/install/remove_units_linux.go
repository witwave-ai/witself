package install

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell"
	"golang.org/x/sys/unix"
)

// A login without a bus may have different XDG settings from the session
// that registered the unit. Check the defaults as well as every override.
// Include the passwd home even when this login overrides HOME.
func removeUnitDirectories() []string {
	return removeUnitDirectoriesFor(os.Getuid(), os.Geteuid())
}

func removeUnitDirectoriesFor(uid, euid int) []string {
	if uid != euid {
		return nil
	}
	current, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || !filepath.IsAbs(current.HomeDir) {
		return nil
	}
	dirs := []string{
		"/etc/systemd/user", "/etc/xdg/systemd/user", "/run/systemd/user",
		"/usr/local/lib/systemd/user", "/usr/local/share/systemd/user",
		"/usr/lib/systemd/user", "/usr/share/systemd/user", "/lib/systemd/user",
	}
	add := func(base string, names ...string) {
		if base != "" {
			for _, name := range names {
				dirs = append(dirs, filepath.Join(base, "systemd", name))
			}
		}
	}
	addHome := func(home string) {
		add(filepath.Join(home, ".config"), "user", "user.control")
		add(filepath.Join(home, ".local/share"), "user")
	}
	addHome(current.HomeDir)
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) && home != current.HomeDir {
		addHome(home)
	}
	add(os.Getenv("XDG_CONFIG_HOME"), "user", "user.control")
	add(os.Getenv("XDG_DATA_HOME"), "user")
	for _, key := range []string{"XDG_CONFIG_DIRS", "XDG_DATA_DIRS"} {
		for _, base := range filepath.SplitList(os.Getenv(key)) {
			add(base, "user")
		}
	}
	for _, base := range []string{os.Getenv("XDG_RUNTIME_DIR"), filepath.Join("/run/user", strconv.Itoa(uid))} {
		add(base, "user", "user.control", "transient", "generator.early", "generator", "generator.late")
	}
	for _, dir := range filepath.SplitList(os.Getenv("SYSTEMD_UNIT_PATH")) {
		if dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// ENOENT alone does not distinguish a missing directory from a dangling
// link in the search path. Require a real directory at the first entry.
func removeUnitDirectoryMissing(dir string) bool {
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		if info, err := os.Stat(parent); err == nil {
			return info.IsDir()
		}
		dir = parent
	}
}

// Reject non-directories at open time, before a FIFO can wait for a writer.
// Read names from that same descriptor, including dangling unit links.
func readUnitDirectory(dir string) ([]os.DirEntry, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), dir)
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

func removeUnitAbsent(d localcell.ServiceDescriptor) bool {
	if d.Adapter != "systemd-user" {
		return false
	}
	name := "witself-cell-" + d.InstallationID + ".service"
	dirs := removeUnitDirectories()
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			return false
		}
		entries, err := readUnitDirectory(dir)
		if errors.Is(err, os.ErrNotExist) && removeUnitDirectoryMissing(dir) {
			continue
		}
		if err != nil {
			return false
		}
		for _, entry := range entries {
			// Compare names, never follow a unit link (even a broken one).
			n := entry.Name()
			if n == name {
				return false
			}
			if strings.HasSuffix(n, ".wants") || strings.HasSuffix(n, ".requires") || strings.HasSuffix(n, ".upholds") {
				links, err := readUnitDirectory(filepath.Join(dir, n))
				if err != nil {
					return false
				}
				for _, link := range links {
					if link.Name() == name {
						return false
					}
				}
			}
		}
	}
	return len(dirs) > 0
}
