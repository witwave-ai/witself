//go:build linux || darwin

package lockfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// physicalPathOutsideInstallation checks for an installation marker at the
// physical target and its ancestors at the time of the call.
func physicalPathOutsideInstallation(proposed string) (string, error) {
	return physicalPathOutsideInstallationWithLstat(proposed, os.Lstat)
}

func physicalPathOutsideInstallationWithLstat(proposed string, lstat func(string) (os.FileInfo, error)) (string, error) {
	physical, err := installationPhysicalPath(proposed)
	if err != nil {
		return "", err
	}

	for directory := physical; ; directory = filepath.Dir(directory) {
		_, err := lstat(filepath.Join(directory, ".witself-installation.json"))
		if !errors.Is(err, fs.ErrNotExist) {
			return "", errInstallationPathRefused
		}
		if filepath.Dir(directory) == directory {
			return physical, nil
		}
	}
}
