package localcell

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

const (
	drillProcessLogCap   = 64 * 1024
	drillProcessLogChunk = 4096
)

type drillProcessDrainResult struct {
	eof, cutoff, readFailed, writeFailed, readerCloseFailed, logCloseFailed bool
}

// The gate protects read-end closure and its origin, including a racing cut.
type drillProcessStreams struct {
	reader, writer, null, log *os.File
	parentClose               sync.Once
	parentCloseFailed         bool

	readerGate                                 chan struct{}
	readerClosed, readerCut, readerCloseFailed bool

	done   chan struct{}
	result drillProcessDrainResult
}

// The caller establishes provenance. A successful transfer leaves only
// borrowed handles for native startup. A refusal leaves every handle with the caller.
func newDrillProcessStreams(reader, writer, null, log *os.File) *drillProcessStreams {
	if reader == nil || writer == nil || null == nil || log == nil {
		return nil
	}
	if reader == writer || reader == null || reader == log ||
		writer == null || writer == log || null == log {
		return nil
	}
	s := &drillProcessStreams{
		reader: reader, writer: writer, null: null, log: log,
		readerGate: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go s.drain()
	return s
}

func (s *drillProcessStreams) closeParentEnds() bool {
	s.parentClose.Do(func() {
		nullErr := s.null.Close()
		writerErr := s.writer.Close()
		s.parentCloseFailed = nullErr != nil || writerErr != nil
	})
	return s.parentCloseFailed
}

func (s *drillProcessStreams) drain() {
	var result drillProcessDrainResult
	var chunk [drillProcessLogChunk]byte
	var readErr error
	remaining := drillProcessLogCap
	for readErr == nil {
		var n int
		n, readErr = s.reader.Read(chunk[:])
		if n == 0 || remaining == 0 {
			continue
		}
		requested := min(n, remaining)
		written, writeErr := s.log.Write(chunk[:requested])
		accepted, failed := drillProcessWriteOutcome(requested, written, writeErr)
		remaining -= accepted
		if failed {
			result.writeFailed = true
			remaining = 0
		}
	}

	s.readerGate <- struct{}{}
	if !s.readerClosed {
		s.readerCloseFailed = s.reader.Close() != nil
		s.readerClosed = true
	}
	result.readerCloseFailed = s.readerCloseFailed
	result.eof = readErr == io.EOF
	result.cutoff = s.readerCut && !result.eof
	result.readFailed = !result.eof && (!result.cutoff || result.readerCloseFailed || !errors.Is(readErr, os.ErrClosed))
	<-s.readerGate

	result.logCloseFailed = s.log.Close() != nil
	s.result = result
	close(s.done)
}

func (s *drillProcessStreams) cut() {
	s.readerGate <- struct{}{}
	if !s.readerClosed {
		s.readerCut = true
		s.readerCloseFailed = s.reader.Close() != nil
		s.readerClosed = true
	}
	<-s.readerGate
}

// A context error leaves the drain and its completion available for another wait.
func (s *drillProcessStreams) waitDrain(ctx context.Context) (drillProcessDrainResult, error) {
	select {
	case <-s.done:
		return s.result, nil
	default:
	}
	select {
	case <-s.done:
		return s.result, nil
	case <-ctx.Done():
		return drillProcessDrainResult{}, ctx.Err()
	}
}

func drillProcessWriteOutcome(requested, written int, writeErr error) (int, bool) {
	return min(max(written, 0), requested), written != requested || writeErr != nil
}
