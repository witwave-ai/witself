package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"runtime/debug"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func toolMatches(info *debug.BuildInfo, commit string) bool {
	if info == nil {
		return true
	}
	record := buildRecord(info)
	return record.VCSRevision == "" || record.VCSRevision == commit && record.VCSModified == "false"
}

func (p product) programMatches(data []byte, entry trust.InventoryEntry, o setOptions) bool {
	if digest(data) != entry.SHA256 {
		return false
	}
	record, ok := p.inspect(data)
	return ok && record.VCSRevision == o.commit && record.VCSModified == "false" &&
		hasVersion(record.linkerFlags, o.tag[1:])
}

const linkerSpaces = " \t\r\n"

// Go records the linker argument string. Match an entire -X assignment,
// never a substring of a different symbol or a quoted flag's value.
func hasVersion(flags, label string) bool {
	const symbol = "github.com/witwave-ai/witself/internal/version.Version="
	// A leading package pattern can direct all the flags to another package.
	if !strings.HasPrefix(strings.TrimLeft(flags, linkerSpaces), "-") {
		return false
	}
	var found bool
	for strings.TrimLeft(flags, linkerSpaces) != "" {
		arg, rest := linkerArgument(flags)
		flags = rest
		var assignment string
		switch {
		case arg == "-X" || arg == "--X":
			assignment, flags = linkerArgument(flags)
		case strings.HasPrefix(arg, "-X="), strings.HasPrefix(arg, "--X="):
			_, assignment, _ = strings.Cut(arg, "=")
		case arg == "-s" || arg == "--s" || arg == "-w" || arg == "--w":
			continue
		default:
			// An unknown flag could consume the next -X as its value.
			return false
		}
		if key, _, ok := strings.Cut(assignment, "="); !ok || !strings.Contains(key, ".") {
			return false
		}
		if value, ok := strings.CutPrefix(assignment, symbol); ok {
			if found || value != label {
				return false
			}
			found = true
		}
	}
	return found
}

func linkerArgument(s string) (string, string) {
	s = strings.TrimLeft(s, linkerSpaces)
	if len(s) > 0 && (s[0] == '\'' || s[0] == '"') {
		arg, rest, ok := strings.Cut(s[1:], s[:1])
		if !ok {
			return "", ""
		}
		return arg, rest
	}
	if i := strings.IndexAny(s, linkerSpaces); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// Reopen only to obtain the program bytes. Bound the body by the inspected
// entry even if the file has been replaced since inspection.
func readProgram(path string, archive trust.Archive, entry trust.InventoryEntry) ([]byte, bool) {
	file, err := openInput(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(archive.Size) {
		return nil, false
	}
	source := io.NewSectionReader(file, 0, info.Size())
	size := int64(entry.Size)
	if archive.Format == "tar.gz" {
		stream, err := gzip.NewReader(source)
		if err != nil {
			return nil, false
		}
		defer func() { _ = stream.Close() }()
		r := tar.NewReader(io.LimitReader(stream, 512+size))
		header, err := r.Next()
		if err != nil || header.Name != entry.Path || header.Size != size {
			return nil, false
		}
		return readExact(r, size, header.FileInfo().Mode())
	}
	r, err := zip.NewReader(source, info.Size())
	if err != nil || len(r.File) != 1 || r.File[0].Name != entry.Path || r.File[0].UncompressedSize64 != entry.Size {
		return nil, false
	}
	body, err := r.File[0].Open()
	if err != nil {
		return nil, false
	}
	defer func() { _ = body.Close() }()
	return readExact(body, size, r.File[0].Mode())
}
