package localcell

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

const drillStreamFile = "drill_process_log.go"

func drillStreamEffectContract(file *ast.File, failures map[string]bool) map[ast.Node]bool {
	if file == nil {
		failures["stream_file"] = true
		return nil
	}
	pins := map[ast.Node]bool{}
	// Each grant describes a direct operation in one particular declaration.
	grants := map[string][]string{
		"newDrillProcessStreams": {"make(chan struct{}, 1)", "make(chan struct{})", "s.drain()"},
		"closeParentEnds":        {"s.parentClose.Do", "s.null.Close()", "s.writer.Close()"},
		"drain": {"s.reader.Read(chunk[:])", "min(n, remaining)", "s.log.Write(chunk[:requested])",
			"drillProcessWriteOutcome(requested, written, writeErr)", "s.reader.Close()", "errors.Is(readErr, os.ErrClosed)", "s.log.Close()", "close(s.done)"},
		"cut":                      {"s.reader.Close()"},
		"waitDrain":                {"ctx.Done()", "ctx.Err()"},
		"drillProcessWriteOutcome": {"min(max(written, 0), requested)", "max(written, 0)"},
	}
	for _, decl := range file.Decls {
		var allowed []string
		owner := "file"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			owner = fn.Name.Name
			allowed = grants[owner]
		}
		counts := map[string]int{}
		direct := map[*ast.SelectorExpr]bool{}
		ast.Inspect(decl, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				call := types.ExprString(n)
				if types.ExprString(n.Fun) == "s.parentClose.Do" {
					call = types.ExprString(n.Fun)
				}
				counts[call]++
				if !slices.Contains(allowed, call) || counts[call] != 1 {
					failures["stream_operation:"+owner+":"+types.ExprString(n.Fun)] = true
				} else if owner == "drain" && call == "s.log.Write(chunk[:requested])" {
					pins[n.Fun] = true
				}
				if selector, ok := n.Fun.(*ast.SelectorExpr); ok {
					direct[selector] = true
				}
			case *ast.SelectorExpr:
				x := types.ExprString(n.X)
				if x == "os" && n.Sel.Name != "File" && n.Sel.Name != "ErrClosed" ||
					slices.Contains([]string{"Close", "Read", "Write"}, n.Sel.Name) && !direct[n] {
					failures["stream_operation:"+owner+":"+types.ExprString(n)] = true
				}
			}
			return true
		})
		for _, call := range allowed {
			if counts[call] == 0 {
				failures["stream_site:"+owner+":"+call] = true
			}
		}
	}
	return pins
}

func drillStreamSourceKey(sources map[string]string) string {
	var parses sourceParses
	defer parses.close()
	surface := map[string]string{
		"drillProcessLogCap":       "drillProcessLogCap = 64 * 1024",
		"drillProcessLogChunk":     "drillProcessLogChunk = 4096",
		"drillProcessDrainResult":  "drillProcessDrainResult struct{ eof, cutoff, readFailed, writeFailed, readerCloseFailed, logCloseFailed bool }",
		"drillProcessStreams":      "drillProcessStreams struct { reader, writer, null, log *os.File parentClose sync.Once parentCloseFailed bool readerGate chan struct{} readerClosed, readerCut, readerCloseFailed bool done chan struct{} result drillProcessDrainResult }",
		"newDrillProcessStreams":   "func newDrillProcessStreams(reader, writer, null, log *os.File) *drillProcessStreams",
		"closeParentEnds":          "func (s *drillProcessStreams) closeParentEnds() bool",
		"drain":                    "func (s *drillProcessStreams) drain()",
		"cut":                      "func (s *drillProcessStreams) cut()",
		"waitDrain":                "func (s *drillProcessStreams) waitDrain(ctx context.Context) (drillProcessDrainResult, error)",
		"drillProcessWriteOutcome": "func drillProcessWriteOutcome(requested, written int, writeErr error) (int, bool)",
	}
	parsed := map[string]*ast.File{}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		file, err := parses.parse(name, sources[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return "stream_parse:" + name
		}
		parsed[name] = file
		if name != drillStreamFile {
			outside := ""
			ast.Inspect(file, func(node ast.Node) bool {
				// Every entry to an owned descriptor requires a reference to
				// its private type or constructor. Other owners reuse method names.
				if id, ok := node.(*ast.Ident); ok &&
					(strings.HasPrefix(id.Name, "drillProcess") && surface[id.Name] != "" || id.Name == "newDrillProcessStreams") {
					outside = id.Name
				}
				return outside == ""
			})
			if outside != "" {
				return "stream_outside:" + name + ":" + outside
			}
		}
	}
	file := parsed[drillStreamFile]
	if file == nil {
		return "stream_file"
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:") || strings.HasPrefix(comment.Text, "// +build") {
				return "stream_directive"
			}
		}
	}
	seen := map[string]bool{}
	for _, decl := range file.Decls {
		nodes := map[string]string{}
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch n := spec.(type) {
				case *ast.TypeSpec:
					nodes[n.Name.Name] = admissionNodeText(n)
				case *ast.ValueSpec:
					if d.Tok != token.CONST || len(n.Names) != 1 {
						return "stream_declaration"
					}
					nodes[n.Names[0].Name] = admissionNodeText(n)
				}
			}
		case *ast.FuncDecl:
			head := *d
			head.Body, head.Doc = nil, nil
			nodes[d.Name.Name] = admissionNodeText(&head)
			switch d.Name.Name {
			case "newDrillProcessStreams":
				if strings.Count(admissionNodeText(d.Body), "go s.drain()") != 1 {
					return "stream_start"
				}
			case "drain":
				if key := drillStreamWriteKey(d.Body); key != "" {
					return key
				}
			}
		}
		for name, shape := range nodes {
			if seen[name] || strings.Join(strings.Fields(shape), " ") != surface[name] {
				return "stream_surface:" + name
			}
			seen[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(surface)) {
		if !seen[name] {
			return "stream_surface:" + name
		}
	}
	return ""
}

func drillStreamWriteKey(body *ast.BlockStmt) string {
	text := admissionNodeText(body)
	logClose := strings.Index(text, "s.log.Close()")
	readerAcquire := strings.Index(text, "s.readerGate <- struct{}{}")
	if logClose < 0 || readerAcquire < logClose {
		return "stream_log_close_order"
	}
	for _, pin := range [][2]string{
		{"written, writeErr := s.log.Write(chunk[:requested])", "stream_writer_owner"},
		{"accepted, failed := drillProcessWriteOutcome(requested, written, writeErr)", "stream_classifier_site"},
		{"remaining -= accepted", "stream_accepted_site"},
		{"if failed {", "stream_failure_site"},
	} {
		if strings.Count(text, pin[0]) != 1 {
			return pin[1]
		}
	}
	for _, name := range []string{"written", "writeErr"} {
		count := 0
		ast.Inspect(body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == name {
				count++
			}
			return true
		})
		if count != 2 {
			return "stream_raw_write:" + name
		}
	}
	return ""
}

func drillStreamBoundaryKey(sources map[string]string) string {
	var parses sourceParses
	defer parses.close()
	file, err := parses.parse(drillStreamFile, sources[drillStreamFile], parser.SkipObjectResolution)
	if err != nil {
		return "stream_parse:" + drillStreamFile
	}
	found := map[string]bool{}
	drillStreamEffectContract(file, found)
	return strings.Join(slices.Sorted(maps.Keys(found)), " ")
}

func TestDrillProcessStreamsSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	const write = "written, writeErr := s.log.Write(chunk[:requested])"
	const classify = "drillProcessWriteOutcome(requested, written, writeErr)"
	const start = "func (c *Cell) Start(ctx context.Context) error {\n"
	for _, row := range []struct {
		name, file, old, changed, key string
		check                         func(map[string]string) string
	}{
		{"surface", drillStreamFile, "64 * 1024", "64 * 1024 + 1", "stream_surface:drillProcessLogCap", drillStreamSourceKey},
		{"log_close_order", drillStreamFile, "result.logCloseFailed = s.log.Close() != nil\n\ts.readerGate <- struct{}{}", "s.readerGate <- struct{}{}\n\tresult.logCloseFailed = s.log.Close() != nil", "stream_log_close_order", drillStreamSourceKey},
		{"writer_owner", drillStreamFile, write, "write := s.log.Write\n" + strings.Replace(write, "s.log.Write", "write", 1), "stream_writer_owner", drillStreamSourceKey},
		{"classifier_site", drillStreamFile, classify, "drillProcessWriteOutcome(requested, requested, writeErr)", "stream_classifier_site", drillStreamSourceKey},
		{"raw_write", drillStreamFile, write, write + "\n_ = written", "stream_raw_write:written", drillStreamSourceKey},
		{"raw_error", drillStreamFile, write, write + "\n_ = writeErr", "stream_raw_write:writeErr", drillStreamSourceKey},
		{"caller", "lifecycle.go", start, "var _ = newDrillProcessStreams\n\n" + start, "stream_outside:lifecycle.go:newDrillProcessStreams", drillStreamSourceKey},
		{"released_start", "lifecycle.go", start, start + "\t_ = newDrillProcessStreams\n", "stream_outside:lifecycle.go:newDrillProcessStreams", drillStreamSourceKey},
		{"checkpoint_boundary", drillStreamFile, "var result drillProcessDrainResult", "var result drillProcessDrainResult\n_ = os.Remove(\"\")", "stream_operation:drain:os.Remove", drillStreamBoundaryKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				clean := referencesEnding(sources, ending)
				if key := row.check(clean); key != "" {
					t.Fatalf("source_clean %s", key)
				}
				before, after := strings.ReplaceAll(row.old, "\n", ending), strings.ReplaceAll(row.changed, "\n", ending)
				if strings.Count(clean[row.file], before) != 1 {
					t.Fatal("source_anchor")
				}
				changed := maps.Clone(clean)
				changed[row.file] = strings.Replace(clean[row.file], before, after, 1)
				if key := row.check(changed); key != row.key {
					t.Fatalf("source_key %s", key)
				}
				if row.check(clean) != "" {
					t.Fatal("source_restored")
				}
			}
		})
	}
}
