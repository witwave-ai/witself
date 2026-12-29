//go:build darwin || linux

package localcell

import (
	"context"
	"errors"
	"net"
	"os"
	"syscall"
)

func serviceControlCapability() error { return nil }

func (c *Cell) validateServiceControlEndpoint(_ context.Context) error {
	info, err := os.Lstat(c.path("service", "control.sock"))
	if err != nil || !ownServiceControlSocket(info) || info.Mode().Perm() != 0o600 {
		return ErrServiceControlRefused
	}
	return nil
}

// ownServiceControlSocket says whether info is a socket of this user, whatever
// its mode.
func ownServiceControlSocket(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode()&os.ModeSocket != 0 && stat.Uid == uint32(os.Geteuid())
}

// The caller holds the host's lifetime lock, so no other host serves a socket
// at this name. A kill between bind and chmod leaves one without its private
// mode, and the next host replaces it.
func (c *Cell) listenServiceControl(_ context.Context) (net.Listener, error) {
	path := c.path("service", "control.sock")
	if info, err := os.Lstat(path); err == nil {
		if !ownServiceControlSocket(info) {
			return nil, ErrServiceControlRefused
		}
		if err := removePrivateFile(path); err != nil {
			return nil, ErrServiceControlRefused
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrServiceControlRefused
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("localcell: service_control_unavailable")
	}
	// The enclosing 0700 directory protects the socket before chmod completes.
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = removePrivateFile(path)
		return nil, ErrServiceControlRefused
	}
	return listener, nil
}

func (c *Cell) removeServiceControlEndpoint(ctx context.Context) error {
	if err := c.validateServiceControlEndpoint(ctx); err != nil {
		return err
	}
	return removePrivateFile(c.path("service", "control.sock"))
}

func (c *Cell) dialServiceControl(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", c.path("service", "control.sock"))
}
