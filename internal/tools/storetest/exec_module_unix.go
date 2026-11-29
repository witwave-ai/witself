//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

const maxModuleFile = 1 << 20

var modulePathError = failf("module: cannot determine module path")

func packageAtWorkingDirectory() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", modulePathError
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, "go.mod")
		entry, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if dir == filepath.Dir(dir) {
				return "", nil
			}
			continue
		}
		if err == nil && entry.Mode()&os.ModeSymlink != 0 {
			entry, err = os.Stat(path)
		}
		if err != nil || !entry.Mode().IsRegular() {
			return "", modulePathError
		}
		file, err := os.Open(path)
		if err != nil {
			return "", modulePathError
		}
		module := modulePath(file)
		_ = file.Close()
		if module == "" {
			return "", modulePathError
		}
		if dir == cwd {
			return module, nil
		}
		relative, err := filepath.Rel(dir, cwd)
		if err != nil {
			return "", modulePathError
		}
		return module + "/" + filepath.ToSlash(relative), nil
	}
}

// modulePath parses just the module directive. It skips other directives and
// their blocks so a line inside, for example, a replace block cannot name the
// module. Lines share the file's bound and have no separate length limit.
func modulePath(reader io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(reader, maxModuleFile+1))
	if err != nil || len(data) > maxModuleFile {
		return ""
	}
	var module, block string
	for line := range strings.SplitSeq(string(data), "\n") {
		first, rest := moduleField(line)
		if first == "" {
			continue
		}
		second, rest := moduleField(rest)
		if block != "" {
			if first == ")" && second == "" {
				block = ""
				continue
			}
			if block != "module" {
				continue
			}
		} else {
			third, rest := moduleField(rest)
			if second == "(" && third == "" {
				block = first
				continue
			}
			if first != "module" {
				continue
			}
			if second == "(" && third == ")" {
				if fourth, _ := moduleField(rest); fourth == "" {
					continue
				}
			}
			first, second = second, third
		}
		if module != "" || first == "" || second != "" {
			return ""
		}
		if module = unquoteModule(first); module == "" {
			return ""
		}
	}
	if block == "module" {
		return ""
	}
	return module
}

func moduleField(line string) (string, string) {
	line = strings.TrimLeft(line, " \t\r")
	if line == "" || strings.HasPrefix(line, "//") {
		return "", ""
	}
	switch line[0] {
	case '(', ')', '[', ']', '{', '}', ',':
		return line[:1], line[1:]
	case '"':
		for i := 1; i < len(line); i++ {
			if line[i] == '"' {
				return line[:i+1], line[i+1:]
			}
			if line[i] == '\\' {
				i++
			}
		}
		return line, ""
	}
	word, _, _ := strings.Cut(line, "//")
	end := strings.IndexFunc(word, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune("()[]{},", r)
	})
	if end < 0 {
		end = len(word)
	}
	return line[:max(end, 1)], line[max(end, 1):]
}

func unquoteModule(field string) string {
	if field[0] == '"' {
		path, _ := strconv.Unquote(field)
		return path
	}
	if strings.ContainsAny(field, "()[]{},\"'`") {
		return ""
	}
	return field
}
