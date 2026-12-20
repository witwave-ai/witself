package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

func fileError(path string) error {
	return fmt.Errorf("file: check %q and its permissions, then retry", path)
}

func regular(path string, limit int64) bool {
	s, err := os.Lstat(path)
	return err == nil && s.Mode().IsRegular() && s.Size() <= limit
}

func read(path string, limit int64) ([]byte, error) {
	if regular(path, limit) {
		f, err := os.Open(path)
		if err == nil {
			defer func() { _ = f.Close() }()
			b, err := io.ReadAll(io.LimitReader(f, limit+1))
			if err == nil && int64(len(b)) <= limit {
				return b, nil
			}
		}
	}
	return nil, fileError(path)
}

func write(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fileError(path)
	}
	_, err = f.Write(b)
	if f.Close() != nil || err != nil {
		return fileError(path)
	}
	return nil
}

func copyFiles(dst, src string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(src, name)
		if !regular(path, 1<<31) {
			return fileError(path)
		}
		in, err := os.Open(path)
		if err != nil {
			return fileError(path)
		}
		dest := filepath.Join(dst, name)
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			_ = in.Close()
			return fileError(dest)
		}
		_, err = io.Copy(out, in)
		_ = in.Close()
		if out.Close() != nil || err != nil {
			return fileError(dest)
		}
	}
	return nil
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func measure(path string) (int64, string, error) {
	if !regular(path, 1<<31) {
		return 0, "", fileError(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", fileError(path)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fileError(path)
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

func directory(path string) (bool, error) {
	stat, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !stat.IsDir() || stat.Mode().Perm() != 0700 {
		return false, fileError(path)
	}
	return true, nil
}

func (w *owner) path(names ...string) string { return filepath.Join(w.work, filepath.Join(names...)) }

func (w *owner) scratch() (string, error) {
	dir, err := os.MkdirTemp(w.work, ".new-")
	if err != nil {
		return "", fileError(w.work)
	}
	return dir, nil
}

func rename(src, dst string) error {
	if err := os.Rename(src, dst); err != nil {
		return fileError(dst)
	}
	return nil
}

func discard(dir string) { _ = os.RemoveAll(dir) }

func (w *owner) keepResult(name string, b []byte) error {
	path := w.path(name + "-result.txt")
	f, err := os.CreateTemp(w.work, ".new-")
	if err != nil {
		return fileError(w.work)
	}
	defer discard(f.Name())
	_, err = f.Write(b)
	if f.Close() != nil || err != nil {
		return fileError(f.Name())
	}
	if err = os.Link(f.Name(), path); err != nil && (!os.IsExist(err) || !regular(path, 8192)) {
		return fileError(path)
	}
	return nil
}
