//go:build !linux && !darwin

package lockfile

// InstallationPhysicalPath refuses platforms without installation support.
func InstallationPhysicalPath(string) (string, error) { return "", ErrUnsafe }

// PhysicalPathOutsideInstallation refuses platforms without installation support.
func PhysicalPathOutsideInstallation(string) (string, error) { return "", ErrUnsafe }
