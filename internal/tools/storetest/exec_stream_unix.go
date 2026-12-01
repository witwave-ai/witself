//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// test2json fragments long lines before emitting JSON. Bound reads even if a
// replacement converter emits an invalid record without a newline.
const maxRecord = 1 << 20

type boundedListing struct {
	buffer    bytes.Buffer
	oversized bool
}

func (listing *boundedListing) Write(data []byte) (int, error) {
	if listing.oversized || listing.buffer.Len()+len(data) > maxRecord {
		listing.oversized = true
	} else {
		_, _ = listing.buffer.Write(data)
	}
	return len(data), nil
}

type eventStream struct {
	accounting                   *Accounting
	observed                     observations
	renderer                     *failureRenderer
	record                       []byte
	line                         int
	err                          error
	percentage                   string
	coverageLines                outputLines
	coverageTest, coveragePrefix string
	panicSeen, timeoutSeen       bool
	packageRace                  bool
}

func (s *eventStream) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 && s.err == nil {
		line, rest, newline := bytes.Cut(data, []byte{'\n'})
		if len(s.record)+len(line) > maxRecord {
			s.err = failf("converter: event exceeds size limit")
			break
		}
		s.record = append(s.record, line...)
		if !newline {
			break
		}
		s.accept(s.record)
		s.record = s.record[:0]
		data = rest
	}
	return size, nil
}

func (s *eventStream) accept(raw []byte) {
	s.line++
	event, err := ParseEvent(raw, s.line)
	if err != nil {
		s.err = err
		return
	}
	// Feed the converter's event directly to the core, before any rendering.
	s.observed.add(event)
	_ = s.accounting.Add(event)
	if s.renderer != nil {
		s.renderer.observe(event)
	}
	if event.Action != "output" {
		return
	}
	if event.Test != s.coverageTest || event.OutputType == "frame" {
		s.coverageLines, s.coveragePrefix = outputLines{}, ""
		s.coverageTest = event.Test
	}
	s.coverageLines.write(event, s.coverageLine, s.coverageOverflow)
	s.timeoutSeen = s.timeoutSeen || strings.HasPrefix(event.Output, "panic: test timed out after ")
	s.panicSeen = s.panicSeen || strings.HasPrefix(event.Output, "panic: ")
}

func (s *eventStream) coverageOverflow(part, test string, complete bool) {
	if complete {
		s.coverageLine(s.coveragePrefix, test)
		s.coveragePrefix = ""
	} else {
		// The percentage precedes the potentially long package suffix.
		s.coveragePrefix += part[:min(len(part), 80-len(s.coveragePrefix))]
	}
}

func (s *eventStream) coverageLine(line, _ string) {
	s.packageRace = s.packageRace || s.coverageTest == "" && line == "WARNING: DATA RACE"
	// cmd/go takes the first regexp match of coverage: (.*)\n anywhere in
	// the output. The runner takes the first whole line with a valid value
	// and checks that value against the worker profile.
	value, ok := strings.CutPrefix(line, "coverage: ")
	if !ok || s.percentage != "" {
		return
	}
	if value == "[no statements]" {
		s.percentage = value
		return
	}
	number, suffix, ok := strings.Cut(value, "% of statements")
	if ok && coveragePercent.MatchString(number) && (suffix == "" || strings.HasPrefix(suffix, " in ") && len(suffix) > len(" in ")) {
		s.percentage = number
	}
}

func (s *eventStream) finish(status int, shuffled bool) (Ledger, error) {
	if s.err == nil && len(s.record) > 0 {
		s.accept(s.record)
	}
	s.packageRace = s.packageRace || s.coverageTest == "" &&
		string(s.coverageLines.pending.prefix) == "WARNING: DATA RACE"
	ledger, err := s.accounting.Finish(status)
	if !shuffled && s.accounting.refusal == nil && s.accounting.packageStatus != "" {
		// A blank seed also disables the comparator's exit-status checks.
		// Apply those same core checks when cmd/go omitted shuffle.
		if s.accounting.packageStatus != "pass" || ledger.Top.fail+ledger.Sub.fail == 0 {
			complete := len(ledger.listed) == ledger.Top.pass+ledger.Top.skip+ledger.Top.fail &&
				len(ledger.subtests) == ledger.Sub.pass+ledger.Sub.skip+ledger.Sub.fail
			err = errors.Join(err, s.accounting.checkStatus(status, complete))
		}
	}
	return ledger, errors.Join(s.err, err)
}

// failureRenderer spools events to disk to retain output order while waiting
// for the terminal status of each test. Raw output is always replayed.
type failureRenderer struct {
	file           *os.File
	encoder        *json.Encoder
	status         map[string]string
	err            error
	records        int
	closingRecord  int
	closingKind    string
	previousOutput bool
}

func newFailureRenderer(dir string) (*failureRenderer, error) {
	file, err := os.Create(filepath.Join(dir, "output.json"))
	if err != nil {
		return nil, failf("output: cannot create spool")
	}
	return &failureRenderer{file: file, encoder: json.NewEncoder(file), status: make(map[string]string)}, nil
}

func (r *failureRenderer) observe(event Event) {
	switch {
	case terminalAction(event.Action) && event.Test != "":
		r.status[event.Test] = event.Action
	case event.Test == "" && r.previousOutput && (event.Action == "pass" || event.Action == "fail"):
		r.closingRecord = r.records
		// test2json marks FAIL followed by a tab as a frame. The ok
		// summary before a package pass is emitted as ordinary output.
		if event.Action == "fail" {
			r.closingKind = "frame"
		}
	case event.Action == "output" && r.err == nil:
		r.err = r.encoder.Encode(event)
		r.records++
	}
	r.previousOutput = event.Action == "output"
}

func (r *failureRenderer) render(ctx context.Context, out io.Writer, closing string) error {
	if r.err != nil {
		return failf("output: cannot write spool")
	}
	if _, err := r.file.Seek(0, io.SeekStart); err != nil {
		return failf("output: cannot read spool")
	}
	decoder := json.NewDecoder(bufio.NewReader(r.file))
	output := replayOutput{out: out, atLineStart: true}
	var filter replayFilter
	for record := 1; ; record++ {
		if ctx.Err() != nil {
			return nil // The run reports the interruption after cleanup.
		}
		var event Event
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return failf("output: cannot read spool")
		}
		status := r.status[event.Test]
		isClosing := record == r.closingRecord && event.Test == "" &&
			event.OutputType == r.closingKind && event.Output == closing
		if event.Test != filter.test || event.OutputType == "frame" {
			filter = replayFilter{test: event.Test}
		}
		if isClosing {
			continue
		}
		if status == "pass" || status == "skip" {
			if event.OutputType != "frame" {
				if err := filter.replay(ctx, &output, r.file, decoder.InputOffset(), event.Output); err != nil {
					return err
				}
			}
			continue
		}
		if err := output.write(event.Test, event.Output); err != nil {
			return err
		}
	}
}

type replayOutput struct {
	out         io.Writer
	previous    string
	atLineStart bool
}

func (w *replayOutput) write(test, text string) error {
	line := strings.ReplaceAll(text, "\x16", "")
	if test != "" && test != w.previous {
		prefix := "=== NAME  " + test + "\n"
		if !w.atLineStart {
			prefix = "\n" + prefix
		}
		line = prefix + line
	}
	if _, err := io.WriteString(w.out, line); err != nil {
		return failf("output: cannot write test output")
	}
	if line != "" {
		w.previous = test
		w.atLineStart = strings.HasSuffix(line, "\n")
	}
	return nil
}

type replayFilter struct {
	test    string
	partial bool
	hidden  bool // The current (or most recent complete) line is part of a log.
}

func (f *replayFilter) replay(ctx context.Context, out *replayOutput, file *os.File, offset int64, text string) error {
	for text != "" && ctx.Err() == nil {
		part, rest, complete := strings.Cut(text, "\n")
		if !f.partial {
			kind, err := replayLocation(ctx, file, offset, f.test, part, complete)
			if err != nil {
				return err
			}
			f.hidden = kind == sourceLine || kind == continuationIndent && f.hidden
		}
		if !f.hidden && ctx.Err() == nil {
			// Keep lines classified as raw. A failing test's print can still
			// be classified as a log of the converter's active test.
			if err := out.write("", text[:len(text)-len(rest)]); err != nil {
				return err
			}
		}
		f.partial = !complete
		text = rest
	}
	return nil
}

func replayLocation(ctx context.Context, file *os.File, offset int64, test, part string, complete bool) (locationState, error) {
	var loc sourceLocation
	loc.scan(part)
	if complete || loc.state >= rawLine {
		return loc.state, nil
	}
	// A fragmented line may have an arbitrarily long filename. Read ahead
	// on a separate cursor so replay can keep or discard its first fragment
	// without accumulating the whole line in memory.
	decoder := json.NewDecoder(io.NewSectionReader(file, offset, math.MaxInt64-offset))
	for ctx.Err() == nil {
		var next Event
		err := decoder.Decode(&next)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return loc.state, failf("output: cannot read spool")
		}
		if next.Test != test || next.OutputType == "frame" {
			break
		}
		part, _, complete := strings.Cut(next.Output, "\n")
		loc.scan(part)
		if complete || loc.state >= rawLine {
			break
		}
	}
	return loc.state, nil
}

type workerOutput struct {
	converter *os.File
	forward   io.Writer
	pipeErr   error
	outputErr error
	lastByte  byte
	delay     time.Duration
}

func (w *workerOutput) Write(data []byte) (int, error) {
	if len(data) > 0 {
		w.lastByte = data[len(data)-1]
	}
	w.convert(data)
	if w.forward != nil && w.outputErr == nil {
		_, w.outputErr = w.forward.Write(data)
	}
	return len(data), nil
}

func (w *workerOutput) convert(data []byte) {
	if w.pipeErr == nil {
		// A dead or wedged converter must not prevent reaping the worker.
		_ = w.converter.SetWriteDeadline(time.Now().Add(w.delay))
		_, w.pipeErr = w.converter.Write(data)
	}
}

func publishAtomic(path string, contents []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".store-runner-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(contents)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func closingLine(pkg string, status int, wall time.Duration) string {
	label := "ok  "
	if status != 0 {
		label = "FAIL"
	}
	return fmt.Sprintf("%s\t%s\t%.3fs\n", label, pkg, wall.Seconds())
}
