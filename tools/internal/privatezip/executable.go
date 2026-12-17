// Package privatezip writes ZIP archives containing one preselected server or worker executable.
package privatezip

import (
	"archive/zip"
	"bytes"
	"errors"
	"math"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

var (
	errInvalidExecutable = errors.New("invalid private executable")
	errWriteExecutable   = errors.New("could not write private executable ZIP")
)

// Executable archives one preselected server or worker member with mode 0755.
func Executable(role, name string, payload []byte) ([]byte, error) {
	if (role != "server" && role != "worker") || len(payload) == 0 ||
		!strings.HasPrefix(name, role+"/") || !trust.ValidPath(name) {
		return nil, errInvalidExecutable
	}

	// The stored member uses a local header, data descriptor, central directory
	// header, and end record. The name appears in both headers. Reserve the
	// full archive once so writing the payload cannot grow the buffer.
	overhead := 30 + 16 + 46 + 22 + 2*len(name)
	if int64(len(payload)) > trust.MaxArchiveBytes-int64(overhead) || len(payload) > math.MaxInt-overhead {
		return nil, errInvalidExecutable
	}
	size := len(payload) + overhead
	archive := bytes.NewBuffer(make([]byte, 0, size))
	writer := zip.NewWriter(archive)
	// Leave the DOS timestamp fields at zero to match the fixture format.
	header := &zip.FileHeader{Name: name, Method: zip.Store}
	header.SetMode(0755)
	member, err := writer.CreateHeader(header)
	if err != nil {
		return nil, errWriteExecutable
	}
	if n, err := member.Write(payload); err != nil || n != len(payload) {
		return nil, errWriteExecutable
	}
	if err := writer.Close(); err != nil || archive.Len() != size {
		return nil, errWriteExecutable
	}
	return archive.Bytes(), nil
}
