package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"strings"
)

func (record *releaseInfo) compareChannel(path string, program []byte) bool {
	raw, _, ok := readInput(path)
	if !ok {
		return false
	}
	source := bytes.NewReader(raw)
	stream, err := gzip.NewReader(source)
	if err != nil {
		return false
	}
	defer func() { _ = stream.Close() }()
	stream.Multistream(false)

	// Include metadata consumed internally by Next in the expansion budget.
	// One extra byte distinguishes an exact fit from an exhausted limit.
	size := int64(len(program))
	bounded := &io.LimitedReader{R: stream, N: size + (1 << 20) + 1}
	reader := tar.NewReader(bounded)
	h, err := reader.Next()
	if err != nil || h.Typeflag != tar.TypeReg || h.Name != "witself" || h.Linkname != "" || h.Mode != 0755 || h.Size != size {
		return false
	}
	for key := range h.PAXRecords {
		if strings.HasPrefix(key, "GNU.sparse.") {
			return false
		}
	}
	sum := sha256.New()
	buf := make([]byte, 32<<10)
	for len(program) > 0 {
		chunk := buf[:min(len(buf), len(program))]
		if _, err := io.ReadFull(reader, chunk); err != nil || !bytes.Equal(chunk, program[:len(chunk)]) {
			return false
		}
		_, _ = sum.Write(chunk)
		program = program[len(chunk):]
	}

	// A second Next would accept a missing terminator and skip member padding.
	// Drain the gzip reader itself to check every tail byte and the trailer.
	tail, err := io.ReadAll(bounded)
	padding := (512 - size%512) % 512
	if err != nil || bounded.N == 0 || source.Len() != 0 || int64(len(tail)) < padding+1024 || len(bytes.Trim(tail, "\x00")) != 0 {
		return false
	}
	record.ChannelArchiveName = filepath.Base(path)
	record.ChannelArchiveSHA256 = digest(raw)
	record.ChannelMemberSHA256 = hex.EncodeToString(sum.Sum(nil))
	return record.ChannelMemberSHA256 == record.InputSHA256
}
