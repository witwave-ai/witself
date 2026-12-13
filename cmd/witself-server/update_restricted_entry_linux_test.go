package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const (
	updateEntryGoroutine = 1 << iota
	updateEntryDescriptor
	updateEntryFile

	updateEntryMeasured = 64
)

func init() {
	runUpdateEntryTestChild = measureUpdateEntryChild
}

func TestUpdateRestrictedEntryResources(t *testing.T) {
	for _, row := range []struct {
		name string
		mask int
	}{
		{"clean", 0},
		{"waiting_goroutine", updateEntryGoroutine},
		{"open_descriptor", updateEntryDescriptor},
		{"created_file", updateEntryFile},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("child root did not start empty")
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal("could not locate the existing test binary")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, self)
			child.Env = []string{updateEntryChildSelector + "=" + row.name}
			child.Dir = root
			child.WaitDelay = time.Second
			var streams bytes.Buffer
			child.Stdout, child.Stderr = &streams, &streams
			err = child.Run()
			var exited *exec.ExitError
			if ctx.Err() != nil || !errors.As(err, &exited) {
				t.Fatal("child did not return a joined measurement status")
			}
			code := exited.ExitCode()
			if code < updateEntryMeasured || code > updateEntryMeasured+7 {
				t.Fatalf("child did not complete measurement and cleanup, status=%d", code)
			}
			if mask := code - updateEntryMeasured; mask != row.mask {
				t.Fatalf("selection sample goroutines=%d descriptors=%d files=%d, want %d, %d, %d",
					mask&1, mask>>1&1, mask>>2&1, row.mask&1, row.mask>>1&1, row.mask>>2&1)
			}
			if streams.Len() != 0 {
				t.Fatal("measurement child emitted on the standard streams")
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("child root was not empty after cleanup")
			}
		})
	}
}

func measureUpdateEntryChild(mode string) int {
	cleanup, err := prepareUpdateEntryControl(mode)
	if err != nil {
		return 3
	}
	var sample int
	var measured, ordinary bool
	status := runServerEntry(func() *updateEntryRequest {
		sample, err = sampleUpdateEntryResources()
		measured = err == nil
		return nil
	}, func() int { ordinary = true; return 2 })
	if cleanup() != nil {
		return 4
	}
	if !measured || ordinary || status != 1 {
		return 5
	}
	if clean, err := sampleUpdateEntryResources(); err != nil || clean != 0 {
		return 6
	}
	// This status is a test observation, separate from private answer delivery.
	return updateEntryMeasured + sample
}

func prepareUpdateEntryControl(mode string) (func() error, error) {
	switch mode {
	case "clean":
		return func() error { return nil }, nil
	case "waiting_goroutine":
		started, stop, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(joined)
			close(started)
			<-stop
		}()
		<-started
		return func() error {
			close(stop)
			<-joined
			// The deferred close runs just before the goroutine exits.
			deadline := time.Now().Add(time.Second)
			for runtime.NumGoroutine() != 1 {
				if !time.Now().Before(deadline) {
					return errors.New("control goroutine did not finish")
				}
				runtime.Gosched()
			}
			return nil
		}, nil
	case "open_descriptor":
		fd, err := syscall.Open(".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		return func() error { return syscall.Close(fd) }, err
	case "created_file":
		const name = "control"
		fd, err := syscall.Open(name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
		if err != nil {
			return nil, err
		}
		return func() error { return os.Remove(name) }, syscall.Close(fd)
	default:
		return nil, errors.New("unknown measurement control")
	}
}

func sampleUpdateEntryResources() (int, error) {
	// NumGoroutine excludes runtime system goroutines. The current goroutine
	// is main, running TestMain before m.Run.
	g := runtime.NumGoroutine() - 1
	fds, enumerator, err := readUpdateEntryDirectory("/proc/self/fd")
	if err != nil {
		return 0, err
	}
	// os/exec installs only the three standard streams. The enumerator must
	// see itself and is explicitly removed from the observation.
	for _, required := range []int{0, 1, 2, enumerator} {
		key := strconv.Itoa(required)
		if _, ok := fds[key]; !ok {
			return 0, errors.New("inherited or enumeration descriptor missing")
		}
		delete(fds, key)
	}
	for name := range fds {
		fd, err := strconv.Atoi(name)
		if err != nil || fd < 3 || strconv.Itoa(fd) != name {
			return 0, errors.New("invalid descriptor sample")
		}
	}
	entries, _, err := readUpdateEntryDirectory(".")
	if err != nil {
		return 0, err
	}
	if g < 0 || g > 1 || len(fds) > 1 || len(entries) > 1 {
		return 0, errors.New("resource sample outside test status range")
	}
	return g*updateEntryGoroutine + len(fds)*updateEntryDescriptor + len(entries)*updateEntryFile, nil
}

func readUpdateEntryDirectory(path string) (map[string]struct{}, int, error) {
	// Use raw directory reads so the observer cannot initialize the Go poller.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	entries := make(map[string]struct{})
	var buf [4096]byte
	for {
		n, err := syscall.ReadDirent(fd, buf[:])
		if err != nil || n == 0 {
			return entries, fd, errors.Join(err, syscall.Close(fd))
		}
		used, _, names := syscall.ParseDirent(buf[:n], -1, nil)
		if used != n {
			_ = syscall.Close(fd)
			return nil, 0, errors.New("incomplete directory sample")
		}
		for _, name := range names {
			if _, duplicate := entries[name]; duplicate {
				_ = syscall.Close(fd)
				return nil, 0, errors.New("duplicate directory entry")
			}
			entries[name] = struct{}{}
		}
	}
}
