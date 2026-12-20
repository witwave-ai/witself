package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

type publisher struct {
	beforeLink    func(destination string)
	removeScratch func(string) error
	write         func(string, []byte) (string, error)
}

func writeScratch(dir string, body []byte) (string, error) {
	file, err := os.CreateTemp(dir, ".component-release-*")
	if err != nil {
		return "", err
	}
	_, err = file.Write(body)
	if err == nil {
		err = file.Chmod(0644)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func (pub publisher) link(scratch, destination string) error {
	if pub.beforeLink != nil {
		pub.beforeLink(destination)
	}
	return os.Link(scratch, destination)
}

func (pub publisher) publish(out, format string, archive, record []byte, want trust.InventoryEntry, digest string) bool {
	return pub.publishPair(out, archive, record, func(path string) bool {
		actual, entries, err := trust.InspectArchive(context.Background(), path, format)
		return err == nil && actual.Size == uint64(len(archive)) && actual.SHA256 == digest && len(entries) == 1 && entries[0] == want
	})
}

func scratchMatches(path string, want []byte) bool {
	got, _, ok := readBoundedInput(path, int64(len(want)))
	return ok && bytes.Equal(got, want)
}

// The caller controls the directory. Each link is exclusive, but a crash
// between links can leave the record alone.
func (pub publisher) publishPair(out string, data, record []byte, check func(string) bool) (ok bool) {
	info := out + ".info.json"
	for _, name := range []string{out, info} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return false
		}
	}
	dir := filepath.Dir(out)
	if pub.write == nil {
		pub.write = writeScratch
	}
	dataPath, err := pub.write(dir, data)
	if err != nil {
		return false
	}
	defer func() {
		if pub.removeScratch(dataPath) != nil {
			ok = false
		}
	}()
	if !check(dataPath) {
		return false
	}
	infoPath, err := pub.write(dir, record)
	if err != nil {
		return false
	}
	defer func() {
		if pub.removeScratch(infoPath) != nil {
			ok = false
		}
	}()
	if !scratchMatches(infoPath, record) || pub.link(infoPath, info) != nil {
		return false
	}
	if pub.link(dataPath, out) != nil {
		// Roll back only the record linked by this invocation.
		ours, err := os.Lstat(infoPath)
		current, statErr := os.Lstat(info)
		if err == nil && statErr == nil && os.SameFile(ours, current) {
			_ = os.Remove(info)
		}
		return false
	}
	return true
}
