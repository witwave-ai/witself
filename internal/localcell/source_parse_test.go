package localcell

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
)

// Positions belong to this set. Slice the input with PositionFor(...,
// false).Offset or subtract the owning file's FileStart.
var sourceFileSet = token.NewFileSet()

type sourceKey struct {
	name, text string
	mode       parser.Mode
}

type sourceParse struct {
	once     sync.Once
	file     *ast.File
	err      error
	retained bool
	users    int // under sourceCache.Mutex, for temporary entries only

	wiringOnce sync.Once
	wiring     checkpointWiringFacts

	walkerOnce      sync.Once
	walkerFailures  []string
	walkerCrossings map[string][]string

	admissionOnce  sync.Once
	schedulerOnce  sync.Once
	scheduler      *maintenanceSchedulerSummary
	retirementOnce sync.Once
	retirement     *serviceRetirementSummary
	transitionOnce sync.Once
	transition     *serviceTransitionSummary

	checkpointOnce sync.Once
	checkpoint     *checkpointFileFacts
	leaseOnce      sync.Once
	lease          *leaseWaitFileFacts
}

var sourceCache = struct {
	sync.Mutex
	originals map[string]sourceTexts
	files     map[sourceKey]*sourceParse
}{originals: make(map[string]sourceTexts), files: make(map[sourceKey]*sourceParse)}

type sourceTexts struct{ original, lf, crlf string }

// Only the source readers know which text is the original. Never assume
// that the first parse (possibly a mutation in a shuffled run) is clean.
func retainSource(name, text string) {
	sourceCache.Lock()
	_, known := sourceCache.originals[name]
	sourceCache.Unlock()
	if known {
		return
	}
	lf := strings.ReplaceAll(text, "\r\n", "\n")
	texts := sourceTexts{text, lf, strings.ReplaceAll(lf, "\n", "\r\n")}
	sourceCache.Lock()
	if _, ok := sourceCache.originals[name]; !ok {
		sourceCache.originals[name] = texts
	}
	sourceCache.Unlock()
}

// A zero sourceParses owns one analysis's temporary files. Its parses can
// run concurrently. Call close after the last use, including position lookups.
// Shared trees and their attached summaries are immutable after publication.
// Mutation builders must continue using private parses.
type sourceParses struct {
	temporary []sourceKey
}

func (row *sourceParses) entry(name, text string, mode parser.Mode) *sourceParse {
	key := sourceKey{name, text, mode}
	sourceCache.Lock()
	p := sourceCache.files[key]
	if p == nil {
		original, known := sourceCache.originals[name]
		p = &sourceParse{retained: known && (text == original.original || text == original.lf || text == original.crlf)}
		sourceCache.files[key] = p
	}
	if !p.retained {
		p.users++
		row.temporary = append(row.temporary, key)
	}
	sourceCache.Unlock()
	// Only callers requesting this exact key wait for its parse.
	p.once.Do(func() {
		p.file, p.err = parser.ParseFile(sourceFileSet, name, text, mode)
	})
	return p
}

func (row *sourceParses) parse(name, text string, mode parser.Mode) (*ast.File, error) {
	p := row.entry(name, text, mode)
	return p.file, p.err
}

// As with ParseFile's nil source, always read the named file.
func (row *sourceParses) parseDisk(name string, mode parser.Mode) (*ast.File, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	text := string(data)
	retainSource(name, text)
	return row.parse(name, text, mode)
}

func (row *sourceParses) close() {
	for _, key := range row.temporary {
		sourceCache.Lock()
		p := sourceCache.files[key]
		p.users--
		last := p.users == 0
		if last {
			delete(sourceCache.files, key)
		}
		sourceCache.Unlock()
		if last {
			p.verifyAdmission()
			sourceFileSet.RemoveFile(sourceFileSet.File(p.file.FileStart))
		}
	}
	row.temporary = nil
}
