//go:build !windows

package main

import (
	"bytes"
	"io"
)

const bootstrapLimit = 16 << 10

// bootstrapOutput keeps the start and end of a diagnostic even when the
// bootstrap test binary writes more than we can retain.
type bootstrapOutput struct {
	head      []byte
	tail      []byte
	truncated bool
}

func (out *bootstrapOutput) Write(data []byte) (int, error) {
	size := len(data)
	head := min(size, bootstrapLimit-len(out.head))
	out.head = append(out.head, data[:head]...)
	out.tail = append(out.tail, data[head:]...)
	if drop := len(out.tail) - bootstrapLimit; drop > 0 {
		out.tail = out.tail[:copy(out.tail, out.tail[drop:])]
		out.truncated = true
	}
	return size, nil
}

func (out *bootstrapOutput) show(w io.Writer) {
	data := bytes.Clone(out.head)
	if out.truncated {
		data = append(data, "\n[bootstrap output truncated]\n"...)
	}
	data = append(data, out.tail...)
	data = bytes.ReplaceAll(data, []byte{0x16}, nil)
	if len(data) > 0 {
		if data[len(data)-1] != '\n' {
			data = append(data, '\n')
		}
		_, _ = w.Write(data)
	}
}
