//go:build !windows

package capturemix

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	retryBindPermissionErrno = unix.EACCES
	retryBindPermissionName  = "EACCES"
)

func retryBindErrnoName(err error) string {
	var errno unix.Errno
	if !errors.As(err, &errno) {
		return "non-errno error"
	}
	name := unix.ErrnoName(errno)
	if name == "" {
		name = "unknown errno"
	}
	return fmt.Sprintf("%s (%d)", name, errno)
}

func TestRetryBindErrnoName(t *testing.T) {
	const unknown = unix.Errno(65530)
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"permission", retryBindPermissionErrno, fmt.Sprintf("EACCES (%d)", retryBindPermissionErrno)},
		{"address-unavailable", unix.EADDRNOTAVAIL, fmt.Sprintf("EADDRNOTAVAIL (%d)", unix.EADDRNOTAVAIL)},
		{"invalid-argument", unix.EINVAL, fmt.Sprintf("EINVAL (%d)", unix.EINVAL)},
		{"resource-exhaustion", unix.ENOBUFS, fmt.Sprintf("ENOBUFS (%d)", unix.ENOBUFS)},
		{"descriptor-exhaustion", unix.EMFILE, fmt.Sprintf("EMFILE (%d)", unix.EMFILE)},
		{"address-in-use", unix.EADDRINUSE, fmt.Sprintf("EADDRINUSE (%d)", unix.EADDRINUSE)},
		{"unknown-errno", unknown, "unknown errno (65530)"},
		{"non-errno", errors.New("private detail mentioning EADDRINUSE"), "non-errno error"},
	} {
		t.Run(row.name, func(t *testing.T) {
			wrapped := fmt.Errorf("private context: %w", row.err)
			if retryBindErrnoName(wrapped) != row.want {
				t.Fatal("unexpected errno name, number, or diagnostic class")
			}
		})
	}
}
