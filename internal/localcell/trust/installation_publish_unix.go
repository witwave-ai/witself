//go:build linux || darwin

package trust

import (
	"crypto/rand"
	"io"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

type installationPublishResult uint8

const (
	installationPublishOK installationPublishResult = iota
	installationPublishCreateFailed
	installationPublishWriteFailed
	installationPublishFileSyncFailed
	installationPublishCloseFailed
	installationPublishCollision
	installationPublishUnsupported
	installationPublishRenameFailed
	// The marker is committed even though its durability could not be confirmed.
	installationPublishParentSyncFailed
)

type installationPublishStep uint8

const (
	installationPublishCreate installationPublishStep = iota
	installationPublishWrite
	installationPublishFileSync
	installationPublishClose
	installationPublishRename
	installationPublishParentSync
)

// An instance-local test hook wraps a single operation. A nil hook runs it directly.
type installationPublishHook func(installationPublishStep, string, func() error) error

func (hook installationPublishHook) run(step installationPublishStep, temporary string, operation func() error) error {
	if hook == nil {
		return operation()
	}
	return hook(step, temporary, operation)
}

// publishInstallationMarker requires a held private installation directory and
// prevalidated marker bytes. The caller retains the directory.
func publishInstallationMarker(root *os.File, marker []byte, hook installationPublishHook) installationPublishResult {
	parent := int(root.Fd())
	defer func() { runtime.KeepAlive(root) }()
	temporary := ".witself-installation-pending-" + rand.Text()

	var file *os.File
	createErr := hook.run(installationPublishCreate, temporary, func() error {
		fd, err := unix.Openat(parent, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err == nil {
			file = os.NewFile(uintptr(fd), "installation marker temporary")
		}
		return err
	})
	if file == nil {
		return installationPublishCreateFailed
	}
	committed := false
	defer func() {
		if !committed {
			_ = unix.Unlinkat(parent, temporary, 0)
		}
	}()

	result := installationPublishCreateFailed
	if createErr == nil {
		result = stageInstallationMarker(file, temporary, marker, hook)
	}
	closeErr := hook.run(installationPublishClose, temporary, file.Close)
	if result != installationPublishOK {
		return result
	}
	if closeErr != nil {
		return installationPublishCloseFailed
	}

	renameErr := hook.run(installationPublishRename, temporary, func() error {
		return renameInstallationMarker(parent, temporary)
	})
	if result := classifyInstallationRename(renameErr); result != installationPublishOK {
		return result
	}
	committed = true
	if err := hook.run(installationPublishParentSync, temporary, root.Sync); err != nil {
		return installationPublishParentSyncFailed
	}
	return installationPublishOK
}

func stageInstallationMarker(file *os.File, temporary string, marker []byte, hook installationPublishHook) installationPublishResult {
	if err := hook.run(installationPublishWrite, temporary, func() error {
		if err := file.Chmod(0o600); err != nil {
			return err
		}
		written, err := file.Write(marker)
		if err == nil && written != len(marker) {
			return io.ErrShortWrite
		}
		return err
	}); err != nil {
		return installationPublishWriteFailed
	}
	if err := hook.run(installationPublishFileSync, temporary, file.Sync); err != nil {
		return installationPublishFileSyncFailed
	}
	return installationPublishOK
}
