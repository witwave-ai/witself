package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Temporary names disappear on return. Identify the affected file by its
// final name, or the containing work directory if creation itself failed.
func knownPath(path string) string {
	for dir := path; ; dir = filepath.Dir(dir) {
		if strings.HasPrefix(filepath.Base(dir), ".new-") {
			if dir == path {
				return filepath.Dir(dir)
			}
			return filepath.Base(path)
		}
		if filepath.Dir(dir) == dir {
			return path
		}
	}
}

func fileError(path string, err error) error {
	var pe *os.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return fmt.Errorf("file: %s (%v); correct this and retry", quote(knownPath(path)), err)
}

func checkFile(path string, limit int64) error {
	s, err := os.Lstat(path)
	if err != nil {
		return fileError(path, err)
	}
	if !s.Mode().IsRegular() {
		return fileError(path, errors.New("expected a regular file"))
	}
	if s.Size() > limit {
		return fileError(path, fmt.Errorf("larger than %d bytes", limit))
	}
	return nil
}

func regular(path string, limit int64) bool {
	return checkFile(path, limit) == nil
}

func read(path string, limit int64) ([]byte, error) {
	if err := checkFile(path, limit); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fileError(path, err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fileError(path, err)
	}
	if int64(len(b)) > limit {
		return nil, fileError(path, fmt.Errorf("larger than %d bytes", limit))
	}
	return b, nil
}

func closeOutput(f *os.File, path string, err error) error {
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fileError(path, err)
	}
	return nil
}

func write(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fileError(path, err)
	}
	_, err = f.Write(b)
	return closeOutput(f, path, err)
}

func copyFiles(dst, src string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(src, name)
		if err := checkFile(path, 1<<31); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return fileError(path, err)
		}
		dest := filepath.Join(dst, name)
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			_ = in.Close()
			return fileError(dest, err)
		}
		_, err = io.Copy(out, in)
		_ = in.Close()
		if err = closeOutput(out, dest, err); err != nil {
			return err
		}
	}
	return nil
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func measure(path string) (int64, string, error) {
	if err := checkFile(path, 1<<31); err != nil {
		return 0, "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", fileError(path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fileError(path, err)
	}
	return n, fmt.Sprintf("%x", h.Sum(nil)), nil
}

func matches(path string, want []byte) bool {
	b, err := read(path, int64(len(want)))
	return err == nil && bytes.Equal(b, want)
}

func exactNames(dir string, names []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(names) {
		return false
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !slices.Contains(names, e.Name()) {
			return false
		}
	}
	return true
}

// Check persistent folders separately from fresh downloads. Never tell the
// owner to discard an entire folder just because it has an extra entry.
func checkNames(dir, code string, names []string, recovery func(string) string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fileError(dir, err)
	}
	seen := make(map[string]bool)
	for _, e := range entries {
		// A link or a folder in the place of a file must go first. A copy over a
		// link would change the file that the link points to.
		if !slices.Contains(names, e.Name()) || !e.Type().IsRegular() {
			return fmt.Errorf("%s: move only %s out of this folder, then retry", code, quote(filepath.Join(dir, e.Name())))
		}
		seen[e.Name()] = true
	}
	for _, name := range names {
		if !seen[name] {
			return fmt.Errorf("%s: %s is missing; %s", code, quote(filepath.Join(dir, name)), recovery(name))
		}
	}
	return nil
}

func restore(name string) string { return "restore the original " + quote(name) + " and retry" }

func directory(path string) (bool, error) {
	stat, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fileError(path, err)
	}
	if !stat.IsDir() {
		return false, fileError(path, errors.New("expected a directory"))
	}
	if stat.Mode().Perm() != 0700 {
		return false, fileError(path, errors.New("directory mode must be 0700"))
	}
	return true, nil
}

func (w *owner) path(names ...string) string { return filepath.Join(w.work, filepath.Join(names...)) }

func (w *owner) scratch() (string, error) {
	dir, err := os.MkdirTemp(w.work, ".new-")
	if err != nil {
		return "", fileError(w.work, err)
	}
	return dir, nil
}

func rename(src, dst string) error {
	if err := os.Rename(src, dst); err != nil {
		return fileError(dst, err)
	}
	return nil
}

func discard(dir string) { _ = os.RemoveAll(dir) }

func (w *owner) keepResult(name string, b []byte) error {
	path := w.path(name + "-result.txt")
	f, err := os.CreateTemp(w.work, ".new-")
	if err != nil {
		return fileError(w.work, err)
	}
	defer discard(f.Name())
	_, err = f.Write(b)
	if err = closeOutput(f, path, err); err != nil {
		return err
	}
	if err = os.Link(f.Name(), path); err != nil && !os.IsExist(err) {
		return fileError(path, err)
	}
	return nil
}
