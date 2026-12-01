package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const replayName = "=== NAME  \n"

// test2json has already unescaped these bytes in ordinary output events.
var replayEscapes = strings.NewReplacer("\x1b", "\x1b\x1b", "\x16", "\x1b\x16", "\x0f", "\x1b\x0f", "\x0e", "\x1b\x0e")

const (
	linePrefixLimit       = 64 << 10
	diagnosticPrefixLimit = 1 << 10
	diagnosticLimit       = 1024
	// Reserve room below 1 MiB for the line, skip text and entry metadata.
	diagnosticSampleBytes = 768 << 10
)

type textDigest struct {
	prefix []byte
	size   uint64
	hash   hash.Hash
}

func (d *textDigest) write(text string, limit int) {
	if text == "" {
		return
	}
	keep := min(len(text), limit-len(d.prefix))
	if needed := len(d.prefix) + keep; needed > cap(d.prefix) {
		prefix := make([]byte, len(d.prefix), min(limit, max(needed, 128, 2*cap(d.prefix))))
		copy(prefix, d.prefix)
		d.prefix = prefix
	}
	d.prefix = append(d.prefix, text[:keep]...)
	d.size += uint64(len(text))
	if d.hash == nil {
		d.hash = sha256.New()
	}
	for len(text) != 0 {
		n := min(len(text), 4096)
		_, _ = d.hash.Write([]byte(text[:n]))
		text = text[n:]
	}
}

func (d *textDigest) reset() {
	d.prefix = d.prefix[:0]
	d.size = 0
	if d.hash != nil {
		d.hash.Reset()
	}
}

func digestSum(h hash.Hash) (sum [sha256.Size]byte) {
	if h != nil {
		_ = h.Sum(sum[:0])
	} else {
		sum = sha256.Sum256(nil)
	}
	return sum
}

func (d *textDigest) equal(other *textDigest) bool {
	return d.size == other.size && bytes.Equal(d.prefix, other.prefix) && digestSum(d.hash) == digestSum(other.hash)
}

// test2json fragments long lines. Retain only a digest and bounded prefix of
// a partial line, with the classification of the first fragment. Overflow
// fragments are projected separately so a source location or non-space byte
// anywhere in the line is still observable.
type outputLines struct {
	pending textDigest
	kind    string
}

func (lines *outputLines) write(event Event, visit func(string, string), overflow func(string, string, bool)) {
	if event.OutputType == "frame" {
		lines.flush(visit, overflow)
		return
	}
	for rest := event.Output; rest != ""; {
		part, next, complete := strings.Cut(rest, "\n")
		if lines.pending.size == 0 && complete && len(part) <= linePrefixLimit {
			visit(part, event.OutputType)
		} else {
			if lines.pending.size == 0 {
				lines.kind = event.OutputType
			}
			if overflow != nil && lines.pending.size+uint64(len(part)) > linePrefixLimit {
				if lines.pending.size <= linePrefixLimit {
					overflow(string(lines.pending.prefix), lines.kind, false)
				}
				overflow(part, lines.kind, false)
			}
			lines.pending.write(part, linePrefixLimit)
			if complete {
				lines.flush(visit, overflow)
			}
		}
		rest = next
	}
}

func (lines *outputLines) flush(visit func(string, string), overflow func(string, string, bool)) {
	if lines.pending.size == 0 {
		return
	}
	if overflow != nil && lines.pending.size > linePrefixLimit {
		overflow("", lines.kind, true)
	} else {
		visit(string(lines.pending.prefix), lines.kind)
	}
	lines.pending.reset()
}

type diagnostics struct {
	prefixes []string
	bytes    int
	count    uint64
	hash     hash.Hash
	entry    [8 + sha256.Size]byte
}

func (d *diagnostics) add(prefix string, size uint64, sum [sha256.Size]byte) {
	d.count++
	if d.count <= diagnosticLimit && d.bytes < diagnosticSampleBytes {
		n := min(len(prefix), diagnosticPrefixLimit, diagnosticSampleBytes-d.bytes)
		d.prefixes = append(d.prefixes, strings.Clone(prefix[:n]))
		d.bytes += n
	}
	if d.hash == nil {
		d.hash = sha256.New()
	}
	// Hash the ordered, fixed-width records of each trimmed line's byte
	// length and SHA-256. All bytes matter, even beyond the sampled entries.
	binary.BigEndian.PutUint64(d.entry[:8], size)
	copy(d.entry[8:], sum[:])
	_, _ = d.hash.Write(d.entry[:])
}

func (d *diagnostics) equal(other *diagnostics) bool {
	return d.count == other.count && slices.Equal(d.prefixes, other.prefixes) && digestSum(d.hash) == digestSum(other.hash)
}

type rawDiagnostics struct {
	count uint64
	sum   [sha256.Size]byte
}

// Add each digest modulo 2^256. Reordering the lines preserves the sum,
// while repeated lines contribute once per occurrence.
func (d *rawDiagnostics) add(_ string, _ uint64, sum [sha256.Size]byte) {
	d.count++
	var carry uint16
	for i := len(sum) - 1; i >= 0; i-- {
		carry += uint16(d.sum[i]) + uint16(sum[i])
		d.sum[i], carry = byte(carry), carry>>8
	}
}

func (d *rawDiagnostics) record(text string) {
	recordDiagnostic(text, d.add)
}

func isNotRun(text string) bool {
	return text == "NOT RUN" || strings.HasPrefix(text, "NOT RUN ")
}

func recordDiagnostic(text string, add func(string, uint64, [sha256.Size]byte)) {
	text = strings.TrimSpace(text)
	if isNotRun(text) {
		add(text, uint64(len(text)), sha256.Sum256([]byte(text)))
	}
}

// trimmedLine is used only on an overflowing line. Hash possible trailing
// whitespace provisionally and remember the final digest before that suffix.
// If another non-space arrives, the whitespace naturally becomes interior.
type trimmedLine struct {
	text        textDigest
	trimmed     uint64
	beforeSpace [sha256.Size]byte
	partial     [utf8.UTFMax]byte
	partialSize int
}

func (l *trimmedLine) write(text string) {
	for l.partialSize != 0 && text != "" {
		l.partial[l.partialSize] = text[0]
		l.partialSize++
		text = text[1:]
		if utf8.FullRune(l.partial[:l.partialSize]) {
			_, width := utf8.DecodeRune(l.partial[:l.partialSize])
			l.writeRunes(string(l.partial[:width]))
			l.partialSize = copy(l.partial[:], l.partial[width:l.partialSize])
		}
	}
	// Carry an incomplete UTF-8 rune across fragments before trimming space.
	for i := max(0, len(text)-utf8.UTFMax+1); i < len(text); i++ {
		if utf8.RuneStart(text[i]) && !utf8.FullRuneInString(text[i:]) {
			l.partialSize = copy(l.partial[:], text[i:])
			text = text[:i]
			break
		}
	}
	l.writeRunes(text)
}

func (l *trimmedLine) writeRunes(text string) {
	if l.text.size == 0 {
		text = strings.TrimLeftFunc(text, unicode.IsSpace)
	}
	part := strings.TrimRightFunc(text, unicode.IsSpace)
	if part != "" {
		l.text.write(part, diagnosticPrefixLimit)
		l.trimmed = l.text.size
	}
	if len(part) != len(text) {
		if l.trimmed == l.text.size {
			l.beforeSpace = digestSum(l.text.hash)
		}
		l.text.write(text[len(part):], diagnosticPrefixLimit)
	}
}

func (l *trimmedLine) record(add func(string, uint64, [sha256.Size]byte)) {
	l.writeRunes(string(l.partial[:l.partialSize]))
	prefix := string(l.text.prefix[:min(uint64(len(l.text.prefix)), l.trimmed)])
	if isNotRun(prefix) {
		sum := l.beforeSpace
		if l.trimmed == l.text.size {
			sum = digestSum(l.text.hash)
		}
		add(prefix, l.trimmed, sum)
	}
}

func (l *trimmedLine) reset() {
	l.text.reset()
	l.trimmed = 0
	l.partialSize = 0
}

type locationState uint8

const (
	leadingSpaces locationState = iota
	inName
	wantDigit
	inDigits
	wantSpace
	rawLine
	continuationIndent
	sourceLine
)

type sourceLocation struct {
	state  locationState
	indent int
}

// //line filenames may contain spaces or colons. Four spaces frame a source
// line, followed by up to three filename spaces. Eight leading spaces or a
// tab at the start of the filename are ambiguous and counted as raw output.
// The first :<digits>: followed by a space ends the source location.
func (loc *sourceLocation) scan(text string) int {
	if loc.state >= rawLine {
		return 0
	}
	for i := range len(text) {
		b := text[i]
		digit := b >= '0' && b <= '9'
		switch loc.state {
		case leadingSpaces:
			switch {
			case b == ' ' && loc.indent == 7:
				loc.state = continuationIndent // Still raw for accounting.
				return i + 1
			case b == ' ':
				loc.indent++
			case loc.indent < 4 || b == '\t':
				loc.state = rawLine
				return i + 1
			default:
				loc.state = inName
				if b == ':' && loc.indent > 4 {
					loc.state = wantDigit
				}
			}
		case inName:
			if b == ':' {
				loc.state = wantDigit
			}
		case wantDigit:
			if digit {
				loc.state = inDigits
			} else if b != ':' {
				loc.state = inName
			}
		case inDigits:
			if b == ':' {
				loc.state = wantSpace
			} else if !digit {
				loc.state = inName
			}
		case wantSpace:
			switch {
			case b == ' ':
				loc.state = sourceLine
				return i + 1
			case b == ':':
				loc.state = wantDigit
			case digit:
				loc.state = inDigits
			default:
				loc.state = inName
			}
		}
	}
	return len(text)
}

type longOutputLine struct {
	location sourceLocation
	message  trimmedLine
}

func (r *result) recordOutput(event Event, raw *rawDiagnostics) {
	r.lines.write(event, func(line, kind string) { r.recordLine(line, kind, raw) },
		func(text, kind string, complete bool) { r.recordFragment(text, kind, complete, raw) })
}

func (r *result) writeSkipLine(text, kind string, start bool) {
	if r.status != "" || kind == "error" {
		return
	}
	if start {
		r.skipPresent = true
		r.skip.reset()
	}
	r.skip.write(text, linePrefixLimit)
}

func (r *result) recordLine(line, kind string, raw *rawDiagnostics) {
	var location sourceLocation
	start := location.scan(line)
	if location.state == sourceLine {
		message := line[start:]
		r.writeSkipLine(message, kind, true)
		recordDiagnostic(message, r.notRun.add)
	} else {
		raw.record(line)
	}
}

func (r *result) recordFragment(text, kind string, complete bool, raw *rawDiagnostics) {
	line := &r.longLine
	if complete {
		if line.location.state == sourceLine {
			line.message.record(r.notRun.add)
		} else {
			line.message.record(raw.add)
		}
		line.location = sourceLocation{}
		line.message.reset()
		return
	}
	prior := line.location.state
	start := line.location.scan(text)
	if line.location.state == sourceLine {
		starting := prior != sourceLine
		if starting {
			line.message.reset()
		}
		text = text[start:]
		r.writeSkipLine(text, kind, starting)
	}
	line.message.write(text)
}

func (r *result) flushOutput(raw *rawDiagnostics) {
	r.lines.flush(func(line, kind string) { r.recordLine(line, kind, raw) },
		func(text, kind string, complete bool) { r.recordFragment(text, kind, complete, raw) })
	r.lines = outputLines{}
	r.longLine = longOutputLine{}
}

func (a *Accounting) packageFragment(text, _ string, complete bool) {
	if complete {
		a.packageMarker(string(a.packageLines.pending.prefix))
		a.packageLongLine.record(a.ledger.rawNotRun.add)
		a.packageLongLine.reset()
	} else {
		a.packageLongLine.write(text)
	}
}
