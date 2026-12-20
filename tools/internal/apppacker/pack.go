// Package apppacker writes the deterministic application component archive.
package apppacker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"math"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// ErrAppPacker is returned without partial archive bytes on any refusal.
var ErrAppPacker = errors.New("invalid application archive input")

func archiveSize(n int64) (int, bool) {
	if n <= 0 || n > trust.MaxArchiveBytes {
		return 0, false
	}
	// USTAR header, block-rounded body and two end blocks. Go's level 0
	// DEFLATE adds five bytes per stored block and a two-byte fixed EOF
	// between the ten-byte gzip header and eight-byte trailer.
	t := 1536 + 512*((n+511)/512)
	size := t + 20 + 5*((t+65534)/65535)
	if size > min(trust.MaxArchiveBytes, math.MaxInt) {
		return 0, false
	}
	return int(size), true
}

// Pack stores one root executable in a USTAR archive inside one gzip stream.
func Pack(program []byte) ([]byte, error) {
	size, ok := archiveSize(int64(len(program)))
	if !ok {
		return nil, ErrAppPacker
	}
	out := bytes.NewBuffer(make([]byte, 0, size))
	z, err := gzip.NewWriterLevel(out, gzip.NoCompression)
	if err != nil {
		return nil, ErrAppPacker
	}
	z.Header = gzip.Header{}
	w := tar.NewWriter(z)
	header := tar.Header{
		Name: "witself", Typeflag: tar.TypeReg, Format: tar.FormatUSTAR,
		Mode: 0755, Size: int64(len(program)),
	}
	if w.WriteHeader(&header) != nil {
		return nil, ErrAppPacker
	}
	if n, err := w.Write(program); err != nil || n != len(program) {
		return nil, ErrAppPacker
	}
	if w.Close() != nil || z.Close() != nil || out.Len() != size {
		return nil, ErrAppPacker
	}
	return out.Bytes(), nil
}
