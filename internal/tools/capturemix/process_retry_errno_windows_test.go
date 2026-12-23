//go:build windows

package capturemix

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

const (
	retryBindPermissionErrno = windows.WSAEACCES
	retryBindPermissionName  = "WSAEACCES"
)

func retryBindErrnoName(err error) string {
	var errno windows.Errno
	if !errors.As(err, &errno) {
		return "non-errno error"
	}
	name := "unknown errno"
	switch errno {
	case windows.WSAEACCES:
		name = "WSAEACCES"
	case windows.WSAEADDRINUSE:
		name = "WSAEADDRINUSE"
	case windows.WSAEADDRNOTAVAIL:
		name = "WSAEADDRNOTAVAIL"
	case windows.WSAEFAULT:
		name = "WSAEFAULT"
	case windows.WSAEINVAL:
		name = "WSAEINVAL"
	case windows.WSAEMFILE:
		name = "WSAEMFILE"
	case windows.WSAENETDOWN:
		name = "WSAENETDOWN"
	case windows.WSAENOBUFS:
		name = "WSAENOBUFS"
	case windows.WSAENOTSOCK:
		name = "WSAENOTSOCK"
	case windows.WSANOTINITIALISED:
		name = "WSANOTINITIALISED"
	}
	return fmt.Sprintf("%s (%d)", name, errno)
}

func TestRetryBindErrnoName(t *testing.T) {
	const unknown = windows.Errno(65530)
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"permission", retryBindPermissionErrno, fmt.Sprintf("WSAEACCES (%d)", retryBindPermissionErrno)},
		{"address-unavailable", windows.WSAEADDRNOTAVAIL, fmt.Sprintf("WSAEADDRNOTAVAIL (%d)", windows.WSAEADDRNOTAVAIL)},
		{"invalid-argument", windows.WSAEINVAL, fmt.Sprintf("WSAEINVAL (%d)", windows.WSAEINVAL)},
		{"resource-exhaustion", windows.WSAENOBUFS, fmt.Sprintf("WSAENOBUFS (%d)", windows.WSAENOBUFS)},
		{"descriptor-exhaustion", windows.WSAEMFILE, fmt.Sprintf("WSAEMFILE (%d)", windows.WSAEMFILE)},
		{"address-in-use", windows.WSAEADDRINUSE, fmt.Sprintf("WSAEADDRINUSE (%d)", windows.WSAEADDRINUSE)},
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
