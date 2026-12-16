//go:build windows

package lockfile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWindowsLockRange(t *testing.T) {
	const content = "lock range fixture"
	path := filepath.Join(t.TempDir(), "lockfile")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("contention and range", func(t *testing.T) {
		open := func() *os.File {
			t.Helper()
			file, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := file.Close(); err != nil {
					t.Errorf("close fixture handle: %v", err)
				}
			})
			return file
		}
		first, second := open(), open()
		if _, err := first.Seek(2, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if err := lockWindowsRange(first); err != nil {
			t.Fatalf("acquire first handle: %v", err)
		}
		firstHeld := true
		t.Cleanup(func() {
			if firstHeld {
				if err := unlockWindowsRange(first); err != nil {
					t.Errorf("release first handle during cleanup: %v", err)
				}
			}
		})

		if err := lockWindowsRange(second); err != ErrBusy {
			t.Fatalf("acquire contending handle = %v, want ErrBusy", err)
		}
		var probe [1]byte
		if n, err := second.ReadAt(probe[:], 0); n != 0 || !errors.Is(err, syscall.Errno(33)) {
			t.Fatalf("read at locked offset zero = (%d, %v), want a lock violation", n, err)
		}
		if n, err := second.ReadAt(probe[:], 1); n != 1 || err != nil || probe[0] != content[1] {
			t.Fatalf("read at unlocked offset one = (%d, %v), want the fixture byte", n, err)
		}

		firstHeld = false
		if err := unlockWindowsRange(first); err != nil {
			t.Fatalf("release first handle: %v", err)
		}
		if err := lockWindowsRange(second); err != nil {
			t.Fatalf("acquire second handle with the first still open: %v", err)
		}
		if err := unlockWindowsRange(second); err != nil {
			t.Fatalf("release second handle: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != content {
			t.Fatalf("read fixture after release: content match = %t, error = %v", string(got) == content, err)
		}
	})

	t.Run("nil and closed handles", func(t *testing.T) {
		closed, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			file *os.File
		}{
			{name: "nil"},
			{name: "closed", file: closed},
		} {
			if err := lockWindowsRange(tc.file); err != ErrUnsafe {
				t.Errorf("acquire %s handle = %v, want ErrUnsafe", tc.name, err)
			}
			if err := unlockWindowsRange(tc.file); err != ErrUnsafe {
				t.Errorf("release %s handle = %v, want ErrUnsafe", tc.name, err)
			}
		}
	})
}

func TestWindowsLockRangeResult(t *testing.T) {
	const (
		sharingViolation = syscall.Errno(32)
		lockViolation    = syscall.Errno(33)
	)
	for _, tc := range []struct {
		name      string
		ok        uint32
		lastErr   error
		acquiring bool
		want      error
	}{
		{name: "acquire succeeds with zero errno", ok: 1, lastErr: syscall.Errno(0), acquiring: true},
		{name: "acquire succeeds with stale lock violation", ok: 1, lastErr: lockViolation, acquiring: true},
		{name: "acquire succeeds with stale sharing violation", ok: 1, lastErr: sharingViolation, acquiring: true},
		{name: "release succeeds with stale lock violation", ok: ^uint32(0), lastErr: lockViolation},
		{name: "failed acquire reports busy for lock violation", lastErr: lockViolation, acquiring: true, want: ErrBusy},
		{name: "failed acquire refuses sharing violation", lastErr: sharingViolation, acquiring: true, want: ErrUnsafe},
		{name: "failed acquire refuses access denied", lastErr: syscall.ERROR_ACCESS_DENIED, acquiring: true, want: ErrUnsafe},
		{name: "failed acquire refuses zero errno", lastErr: syscall.Errno(0), acquiring: true, want: ErrUnsafe},
		{name: "failed acquire refuses missing error", acquiring: true, want: ErrUnsafe},
		{name: "failed release refuses lock violation", lastErr: lockViolation, want: ErrUnsafe},
		{name: "failed release refuses sharing violation", lastErr: sharingViolation, want: ErrUnsafe},
		{name: "failed release refuses missing error", want: ErrUnsafe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := windowsRangeResult(tc.ok, tc.lastErr, tc.acquiring); got != tc.want {
				t.Fatalf("windowsRangeResult = %v, want %v", got, tc.want)
			}
		})
	}
}
