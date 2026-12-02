//go:build unix && !aix

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	receiptFile      = "receipt"
	allocationFile   = "allocation"
	receiptHeader    = "store-allocation-receipt v1"
	allocationHeader = "store-runner-allocation v1"
)

func lockDirectory(dir string) (*os.File, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), dir)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func unused(dir string) bool {
	for _, file := range []string{receiptFile, allocationFile} {
		if _, err := os.Lstat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

func writeReceipt(dir string, slots []reservation) error {
	var contents strings.Builder
	contents.WriteString(receiptHeader + "\n")
	for i, slot := range slots {
		state := "reserved"
		if slot.created {
			state = "created"
		}
		_, _ = fmt.Fprintf(&contents, "slot %d %s %s %s\n", i+1, slot.base, slot.derived, state)
	}
	return publish(dir, receiptFile, contents.String())
}

func writeAllocation(dir string, slots []reservation) error {
	var contents strings.Builder
	contents.WriteString(allocationHeader + "\n")
	for i, slot := range slots {
		_, _ = fmt.Fprintf(&contents, "slot %d %s\n", i+1, slot.base)
	}
	return publish(dir, allocationFile, contents.String())
}

func publish(dir, name, contents string) error {
	f, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	// CreateTemp opens with 0600 before umask. Publish with exact private mode.
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	_, writeErr := io.WriteString(f, contents)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func readReceipt(dir string) ([]reservation, error) {
	const limit = 4096
	path := filepath.Join(dir, receiptFile)
	invalid := errors.New("invalid receipt")
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err == unix.ENOENT {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, invalid
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || len(data) == 0 || data[len(data)-1] != '\n' {
		return nil, invalid
	}
	lines := strings.Split(string(data[:len(data)-1]), "\n")
	if len(lines) < 2 || len(lines) > 4 || lines[0] != receiptHeader {
		return nil, invalid
	}
	var slots []reservation
	for i, line := range lines[1:] {
		fields := strings.Split(line, " ")
		if len(fields) != 5 || fields[0] != "slot" || fields[1] != strconv.Itoa(i+1) || !basePattern.MatchString(fields[2]) {
			return nil, invalid
		}
		slot := fields[2]
		if i == 0 {
			nonce := strings.TrimPrefix(slot, "witself_sw_")[:12]
			slots = namesForRun(nonce, len(lines))
		}
		if slots[i].base != slot || slots[i].derived != fields[3] || (fields[4] != "reserved" && fields[4] != "created") {
			return nil, invalid
		}
		slots[i].created = fields[4] == "created"
	}
	return slots, nil
}
