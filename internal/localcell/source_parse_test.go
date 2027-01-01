package localcell

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
	"testing"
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

func TestSourceParseCacheKeys(t *testing.T) {
	const name = "source_keys.go"
	for _, ending := range []struct{ label, text string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		text := "// doc" + ending.text + "package first" + ending.text
		t.Run("text/"+ending.label, func(t *testing.T) {
			var row sourceParses
			defer row.close()
			a := row.entry(name, text, 0)
			b := row.entry(name, strings.Replace(text, "first", "other", 1), 0)
			if a.err != nil || b.err != nil || a.file == b.file || a.file.Name.Name != "first" || b.file.Name.Name != "other" {
				t.Fatal("cache conflated different texts under one name")
			}
			if row.entry(name, text, 0) != a {
				t.Fatal("changed text displaced a live entry")
			}
		})
		t.Run("name/"+ending.label, func(t *testing.T) {
			var row sourceParses
			defer row.close()
			a := row.entry(name, text, 0)
			b := row.entry("source_other.go", text, 0)
			if a.err != nil || b.err != nil || a.file == b.file ||
				sourceFileSet.PositionFor(a.file.Package, false).Filename != name ||
				sourceFileSet.PositionFor(b.file.Package, false).Filename != "source_other.go" {
				t.Fatal("cache conflated different names for one text")
			}
		})
		t.Run("mode/"+ending.label, func(t *testing.T) {
			var row sourceParses
			defer row.close()
			a := row.entry(name, text, 0)
			b := row.entry(name, text, parser.ParseComments)
			if a.err != nil || b.err != nil || a.file == b.file || a.file.Doc != nil || b.file.Doc == nil {
				t.Fatal("cache conflated different modes")
			}
		})
		t.Run("error/"+ending.label, func(t *testing.T) {
			var row, other sourceParses
			defer row.close()
			defer other.close()
			bad := text + "func broken("
			a, b := row.entry(name, bad, 0), other.entry(name, bad, 0)
			if a.err == nil || a != b {
				t.Fatal("cache did not share the parse error with its source")
			}
			if fixed, err := other.parse(name, text, 0); err != nil || fixed == nil || fixed == a.file {
				t.Fatal("cache returned a stale parse error for corrected source")
			}
		})
	}
}

func TestSourceParseCacheRelease(t *testing.T) {
	const name = "source_release.go"
	for _, text := range []string{"package example\n", "package example\r\n"} {
		var first, last sourceParses
		p := first.entry(name, text, 0)
		if p.err != nil || last.entry(name, text, 0) != p {
			t.Fatal("users did not share the temporary parse")
		}
		first.close()
		if sourceFileSet.File(p.file.FileStart) == nil || last.entry(name, text, 0) != p {
			t.Fatal("cache released a tree still in use")
		}
		last.close()
		if sourceFileSet.File(p.file.FileStart) != nil {
			t.Fatal("cache kept temporary positions after the last release")
		}
		var next sourceParses
		if next.entry(name, text, 0) == p {
			t.Fatal("cache kept a temporary tree after the last release")
		}
		next.close()
	}
}

func TestSourceParseCacheRetained(t *testing.T) {
	const name, original = "source_retained.go", "package example\r\nvar x int\n"
	retainSource(name, original)
	lf := strings.ReplaceAll(original, "\r\n", "\n")
	for _, text := range []string{original, lf, strings.ReplaceAll(lf, "\n", "\r\n")} {
		var row sourceParses
		p := row.entry(name, text, 0)
		row.close()
		f := sourceFileSet.File(p.file.FileStart)
		if p.err != nil || !p.retained || f == nil || f.Size() != len(text) || row.entry(name, text, 0) != p {
			t.Fatalf("original lost its tree or positions after release for %q", text)
		}
		if row.entry(name, text+"var y int", 0).retained {
			t.Fatal("cache retained a mutation of the original")
		}
		row.close()
	}
}

func TestSourceParseCacheConcurrent(t *testing.T) {
	const name = "source_concurrent.go"
	for _, text := range []string{"package example\n", "package example\r\n"} {
		var row sourceParses
		var entries [64]*sourceParse
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range entries {
			group.Go(func() {
				<-start
				entries[i] = row.entry(name, text, 0)
			})
		}
		close(start)
		group.Wait()
		for _, p := range entries {
			if p.err != nil || p.file == nil || p != entries[0] {
				t.Fatal("concurrent callers did not share one parse")
			}
		}
		// ParseFile registers a token.File on each invocation. Check before
		// release so even a discarded duplicate would still be visible.
		count := 0
		for file := range sourceFileSet.Iterate {
			if file.Name() == name {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("64 callers produced %d parses, want 1", count)
		}
		row.close()
	}
}
