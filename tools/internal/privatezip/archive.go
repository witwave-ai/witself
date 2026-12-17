// Package privatezip writes ZIP archives of preselected private fixture members.
package privatezip

import (
	"archive/zip"
	"bytes"
	"errors"
	"io/fs"
	"math"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	zipLocalSize      = 30
	zipDescriptorSize = 16
	zipCentralSize    = 46
	zipEndSize        = 22
	maxZIPNameBytes   = 1024
	// Match the trust reader's central directory preflight bound.
	maxZIPDirectoryBytes = 8 << 20
	maxZIPBytes          = min(trust.MaxArchiveBytes, math.MaxInt)
)

var (
	errInvalidArchive = errors.New("invalid private ZIP members")
	errWriteArchive   = errors.New("could not write private ZIP")
)

// Member is a fully materialized regular file selected for an archive.
type Member struct {
	Name string
	Mode fs.FileMode
	Data []byte
}

// Archive writes the selected members of one private role in path order.
func Archive(role string, members []Member) ([]byte, error) {
	size, ok := preflightArchive(role, members)
	if !ok {
		return nil, errInvalidArchive
	}

	sorted := slices.Clone(members)
	slices.SortFunc(sorted, func(a, b Member) int {
		return strings.Compare(a.Name, b.Name)
	})

	archive := bytes.NewBuffer(make([]byte, 0, size))
	writer := zip.NewWriter(archive)
	for _, member := range sorted {
		// Leave the DOS timestamp fields at zero to match the fixture format.
		header := &zip.FileHeader{Name: member.Name, Method: zip.Store}
		header.SetMode(member.Mode)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return nil, errWriteArchive
		}
		if n, err := entry.Write(member.Data); err != nil || n != len(member.Data) {
			return nil, errWriteArchive
		}
	}
	if err := writer.Close(); err != nil || archive.Len() != size {
		return nil, errWriteArchive
	}
	return archive.Bytes(), nil
}

func preflightArchive(role string, members []Member) (int, bool) {
	switch role {
	case "service_host", "server", "worker", "postgresql":
	default:
		return 0, false
	}
	if len(members) == 0 || len(members) > trust.MaxInventoryEntries {
		return 0, false
	}

	size := zipSize{archive: zipEndSize}
	names := make(map[string]struct{}, len(members))
	for _, member := range members {
		if !strings.HasPrefix(member.Name, role+"/") || !trust.ValidPath(member.Name) {
			return 0, false
		}
		if member.Mode != 0644 && member.Mode != 0755 {
			return 0, false
		}
		if _, found := names[member.Name]; found {
			return 0, false
		}
		names[member.Name] = struct{}{}
		if !size.add(uint64(len(member.Name)), uint64(len(member.Data))) {
			return 0, false
		}
	}
	for name := range names {
		for end := strings.LastIndexByte(name, '/'); end >= 0; end = strings.LastIndexByte(name[:end], '/') {
			if _, found := names[name[:end]]; found {
				return 0, false
			}
		}
	}
	return int(size.archive), true
}

type zipSize struct {
	archive   uint64
	directory uint64
}

// add budgets a local header, its name and payload, the data descriptor, and
// the directory record with its own copy of the name. The end record is
// budgeted once by the caller.
func (size *zipSize) add(name, payload uint64) bool {
	if name == 0 || name > maxZIPNameBytes {
		return false
	}
	if zipCentralSize > maxZIPDirectoryBytes-size.directory ||
		name > maxZIPDirectoryBytes-size.directory-zipCentralSize {
		return false
	}

	next := size.archive
	for _, part := range [...]uint64{zipLocalSize, name, payload, zipDescriptorSize, zipCentralSize, name} {
		if part > maxZIPBytes-next {
			return false
		}
		next += part
	}
	size.archive = next
	size.directory += zipCentralSize + name
	return true
}
