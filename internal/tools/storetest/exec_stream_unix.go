//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The replay writes these only where workers run, so they live with the Unix build.
const replayName = "=== NAME  \n"

// test2json has already unescaped these bytes in ordinary output events.
var replayEscapes = strings.NewReplacer("\x1b", "\x1b\x1b", "\x16", "\x1b\x16", "\x0f", "\x1b\x0f", "\x0e", "\x1b\x0e")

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
		if s.renderer != nil && s.renderer.jsonMode {
			s.record = append(s.record, '\n')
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
		s.renderer.observeRecord(event, raw)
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
	if s.percentage == "" {
		s.percentage = coverageReceipt(line)
	}
}

func coverageReceipt(line string) string {
	value, ok := strings.CutPrefix(line, "coverage: ")
	if !ok {
		return ""
	}
	if value == "[no statements]" {
		return value
	}
	number, suffix, ok := strings.Cut(value, "% of statements")
	if ok && coveragePercent.MatchString(number) && (suffix == "" || strings.HasPrefix(suffix, " in ") && len(suffix) > len(" in ")) {
		return number
	}
	return ""
}

func (s *eventStream) finish(status int, shuffled bool) (Ledger, error) {
	if s.err == nil && len(s.record) > 0 {
		s.accept(s.record)
	}
	if s.renderer != nil {
		s.renderer.exitStatus = status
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
	file                                  *os.File
	encoder                               *json.Encoder
	status                                map[string]string
	err                                   error
	records                               int
	closingRecord                         int
	closingKind                           string
	previousOutput                        bool
	jsonMode                              bool
	batch, allOutput                      bool
	seed                                  string
	cover                                 bool
	startedTests                          bool
	seedRecord, coverageAfter             int
	lastOutputTest                        string
	partialOutput                         bool
	covered, timeoutCover, coverCandidate replayRecords
	coverTest, coverText                  string
	percentage, timeoutPercentage         string
	coverComplete                         bool
	timeoutStack, timeoutAlarm            bool
	exitStatus                            int
}

type replayRecords struct{ first, last int }

func (r replayRecords) contains(record int) bool { return r.first <= record && record <= r.last }

func newFailureRenderer(dir string) (*failureRenderer, error) {
	file, err := os.CreateTemp(dir, "output-*.json")
	if err != nil {
		return nil, failf("output: cannot create spool")
	}
	return &failureRenderer{file: file, encoder: json.NewEncoder(file), status: make(map[string]string)}, nil
}

func (r *failureRenderer) observe(event Event) {
	r.observeRecord(event, nil)
}

func (r *failureRenderer) observeRecord(event Event, raw []byte) {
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
		r.records++
		r.observeFrames(event)
		if !r.jsonMode {
			r.err = r.encoder.Encode(event)
		}
	}
	if r.jsonMode && r.err == nil {
		_, r.err = r.file.Write(raw)
	}
	r.startedTests = r.startedTests || event.Test != ""
	r.previousOutput = event.Action == "output"
}

func (r *failureRenderer) observeFrames(event Event) {
	lineStart := !r.partialOutput || r.lastOutputTest != event.Test
	if event.Output != "" {
		r.lastOutputTest = event.Test
		r.partialOutput = !strings.HasSuffix(event.Output, "\n")
	}
	if event.Test == "" && event.OutputType == "frame" && (event.Output == "PASS\n" || event.Output == "FAIL\n") {
		r.coverageAfter = r.records
		r.covered = replayRecords{}
		r.percentage = ""
		r.startedTests = true
	}
	if event.OutputType != "" {
		return
	}
	// Keep the first matching seed provisionally until the worker shows
	// that it ran tests (or emits a result for a run matching no tests).
	if lineStart && event.Test == "" && !r.startedTests && r.seedRecord == 0 && r.seed != "" && event.Output == r.seed {
		r.seedRecord = r.records
	}
	if !r.cover {
		return
	}
	candidate := &r.coverCandidate
	adjacent := candidate.first != 0 && candidate.last == r.records-1 && r.coverTest == event.Test
	r.observeTimeoutTrace(event.Output)
	if adjacent && r.coverComplete && coverageReceipt(r.coverText) != "" && strings.HasPrefix(event.Output, "panic: test timed out after ") {
		// testing's alarm calls m.after before panicking, while the test owns output.
		r.timeoutCover = *candidate
		r.timeoutPercentage = coverageReceipt(r.coverText)
	}
	if !adjacent || r.coverComplete {
		if !lineStart || !strings.HasPrefix(event.Output, "coverage: ") {
			return
		}
		*candidate, r.coverText, r.coverTest = replayRecords{first: r.records}, "", event.Test
	}
	part, complete := strings.CutSuffix(event.Output, "\n")
	r.coverText += part[:min(len(part), 80-len(r.coverText))]
	candidate.last = r.records
	r.coverComplete = complete
	if percentage := coverageReceipt(r.coverText); complete && percentage != "" && event.Test == "" && r.coverageAfter != 0 && candidate.first > r.coverageAfter {
		r.covered = *candidate
		r.percentage = percentage
	}
}

func (r *failureRenderer) observeTimeoutTrace(text string) {
	if strings.HasPrefix(text, "panic: ") {
		r.timeoutCover = replayRecords{}
		r.timeoutStack, r.timeoutAlarm = false, false
	}
	if r.timeoutCover.first == 0 || r.timeoutAlarm {
		return
	}
	// The timeout headline is ordinary output. Confirm that the panic
	// came from testing's alarm in the first goroutine of the traceback.
	if strings.HasPrefix(text, "goroutine ") && strings.HasSuffix(text, "]:\n") {
		if r.timeoutStack {
			r.timeoutCover = replayRecords{}
		}
		r.timeoutStack = true
	} else if r.timeoutStack && text == "testing.(*M).startAlarm.func1()\n" {
		r.timeoutAlarm = true
	}
}

func (r *failureRenderer) privateRecord(record int, event Event, closing string, multi bool) bool {
	return record == r.closingRecord && event.Test == "" && event.OutputType == r.closingKind && event.Output == closing ||
		r.batch && record == r.coverageAfter ||
		multi && (r.startedTests && record == r.seedRecord || r.covered.contains(record) ||
			r.exitStatus == 2 && r.timeoutAlarm && r.timeoutCover.contains(record))
}

func (r *failureRenderer) workerPercentage(exit int) string {
	if r.percentage == "" && exit == 2 && r.timeoutAlarm {
		return r.timeoutPercentage
	}
	return r.percentage
}

func (r *failureRenderer) render(ctx context.Context, out io.Writer, closing string) error {
	return r.renderSpool(ctx, &replayOutput{out: out, atLineStart: true}, closing)
}

func (r *failureRenderer) renderSpool(ctx context.Context, output *replayOutput, closing string) error {
	if r.err != nil {
		return failf("output: cannot write spool")
	}
	if _, err := r.file.Seek(0, io.SeekStart); err != nil {
		return failf("output: cannot read spool")
	}
	reader := bufio.NewReader(r.file)
	var filter replayFilter
	var offset int64
	for line, record := 1, 0; ctx.Err() == nil; line++ {
		raw, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return failf("output: cannot read spool")
		}
		if raw == "" {
			break
		}
		offset += int64(len(raw))
		event, err := ParseEvent([]byte(raw), line)
		if err != nil {
			return failf("output: cannot read spool")
		}
		if event.Action == "output" {
			record++
			if (output.batch || !r.jsonMode) && r.privateRecord(record, event, closing, output.batch) {
				continue
			}
		}
		if r.jsonMode {
			if !output.atLineStart {
				raw = "\n" + raw
			}
			if err := writeReplayText(output.out, raw); err != nil {
				return err
			}
			output.atLineStart = strings.HasSuffix(raw, "\n")
			continue
		}
		if r.allOutput {
			if err := output.writeEvent(event); err != nil {
				return err
			}
			continue
		}
		status := r.status[event.Test]
		if event.Test != filter.test || event.OutputType == "frame" {
			filter = replayFilter{test: event.Test}
		}
		if status == "pass" || status == "skip" {
			if event.OutputType != "frame" {
				if err := filter.replay(ctx, output, r.file, offset, event.Output); err != nil {
					return err
				}
			}
			continue
		}
		if err := output.write(event.Test, event.Output, event.OutputType == "frame"); err != nil {
			return err
		}
	}
	return nil // The run reports any interruption after cleanup.
}

type workerTranscript struct {
	workerLocation
	renderer *failureRenderer
	closing  string
}

type replayMode uint8

const (
	replayText replayMode = iota
	replayMarked
	replayJSON
)

// replayWorkers receives completed private spools. In replayJSON they contain
// the converter's original event bytes, including fields accounting ignores.
func replayWorkers(ctx context.Context, out io.Writer, workers []workerTranscript, mode replayMode) error {
	batch := len(workers) > 1 || len(workers) == 1 && workers[0].renderer.batch
	if len(workers) == 1 && mode == replayText && !batch {
		return workers[0].renderer.render(ctx, out, workers[0].closing)
	}
	workers = slices.SortedFunc(slices.Values(workers), func(a, b workerTranscript) int {
		return cmp.Or(cmp.Compare(a.phase, b.phase), cmp.Compare(a.index, b.index)) // exclusive precedes parallel
	})
	output := replayOutput{out: out, batch: batch, marked: batch && mode == replayMarked, atLineStart: true}
	for _, worker := range workers {
		if ctx.Err() != nil {
			break
		}
		err := worker.renderer.renderSpool(ctx, &output, worker.closing)
		if mode == replayMarked && err == nil && ctx.Err() == nil {
			err = output.endEvents()
			if err == nil && (!worker.renderer.batch || output.previous != "") {
				err = output.writeFrame("", replayName)
			}
		}
		if mode == replayText && batch && err == nil && ctx.Err() == nil {
			err = output.endTextWorker()
		}
		if err != nil {
			reason := strings.TrimPrefix(err.Error(), "store-runner: FAIL output: ")
			return failf("worker %s/%d output: %s", worker.phase, worker.index, reason)
		}
	}
	return nil
}

type replayOutput struct {
	out          io.Writer
	previous     string
	atLineStart  bool
	marked       bool
	batch        bool
	inError      bool
	errorNewline bool
	started      bool
}

// cmd/go's outer JSON converter reads marked test output. Recreate its
// framing from the private events, including multi-line testing errors.
func (w *replayOutput) writeEvent(event Event) error {
	if w.inError && event.OutputType != "error-continue" {
		if err := w.endEvents(); err != nil {
			return err
		}
	}
	switch event.OutputType {
	case "error", "error-continue":
		if w.errorNewline {
			if err := writeReplayText(w.out, "\n"); err != nil {
				return err
			}
		}
		var prefix string
		if event.OutputType == "error" {
			if !w.started || event.Test != w.previous {
				if err := w.writeFrame(event.Test, "=== NAME  "+event.Test+"\n"); err != nil {
					return err
				}
			}
			prefix = "\x0f"
		}
		w.inError = true
		var text string
		text, w.errorNewline = strings.CutSuffix(event.Output, "\n")
		return writeReplayText(w.out, prefix+replayEscapes.Replace(text))
	default:
		return w.write(event.Test, event.Output, event.OutputType == "frame")
	}
}

func (w *replayOutput) endEvents() error {
	if !w.inError {
		return nil
	}
	w.inError = false
	if w.errorNewline {
		w.errorNewline = false
		return writeReplayText(w.out, "\x0e\n")
	}
	return writeReplayText(w.out, "\x0e")
}

func (w *replayOutput) writeFrame(test, text string) error {
	w.previous, w.started = test, true
	return writeReplayText(w.out, "\x16"+strings.TrimPrefix(text, "\x16"))
}

func (w *replayOutput) write(test, text string, frame bool) error {
	if w.marked {
		if frame {
			return w.writeFrame(test, text)
		}
		if text == "" {
			return nil
		}
		if !w.started || test != w.previous {
			if err := w.writeFrame(test, "=== NAME  "+test+"\n"); err != nil {
				return err
			}
		}
		return writeReplayText(w.out, replayEscapes.Replace(text))
	}
	line := text
	if !w.batch {
		line = strings.ReplaceAll(text, "\x16", "")
	}
	if test != w.previous && (w.batch || test != "") {
		prefix := "=== NAME  " + test + "\n"
		if !w.atLineStart {
			prefix = "\n" + prefix
		}
		line = prefix + line
	}
	if err := writeReplayText(w.out, line); err != nil {
		return err
	}
	if line != "" {
		w.previous = test
		w.atLineStart = strings.HasSuffix(line, "\n")
	}
	return nil
}

func (w *replayOutput) endTextWorker() error {
	if w.previous != "" {
		return w.write("", "", false)
	}
	if !w.atLineStart {
		return w.write("", "\n", false)
	}
	return nil
}

func writeReplayText(out io.Writer, text string) error {
	if _, err := io.WriteString(out, text); err != nil {
		return failf("output: cannot write test output")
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
			test := ""
			if out.batch {
				test = f.test
			}
			if err := out.write(test, text[:len(text)-len(rest)], false); err != nil {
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
