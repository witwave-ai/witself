package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type censusPackage struct {
	ImportPath, Name, Dir, ForTest     string
	Standard, Incomplete               bool
	Error                              *json.RawMessage
	DepsErrors                         []json.RawMessage
	Module                             *censusModule
	ImportMap                          map[string]string
	GoFiles, Imports                   []string
	EmbedFiles, EmbedPatterns          []string
	CgoFiles, CFiles, CXXFiles, MFiles []string
	HFiles, FFiles, SFiles, SwigFiles  []string
	SwigCXXFiles, SysoFiles            []string
}

type censusInputs struct{ Root, Repo, GOROOT, Cache, Target, Minor string }
type censusSite struct {
	Target, Package, File, Kind string
	Index                       int
}
type censusGraph struct {
	Minor string
	Rows  map[censusSite]string
}

func censusDecode(stream io.Reader) ([]censusPackage, error) {
	decoder := json.NewDecoder(stream)
	var packages []censusPackage
	for {
		var row censusPackage
		switch decoder.Decode(&row) {
		case nil:
			packages = append(packages, row)
		case io.EOF:
			return packages, nil
		default:
			return nil, censusFailure("malformed_stream")
		}
	}
}

func censusScan(input censusInputs, packages []censusPackage, read func(string) ([]byte, error)) (censusGraph, error) {
	graph := censusGraph{input.Minor, make(map[censusSite]string)}
	index := make(map[string]censusPackage)
	for _, p := range packages {
		switch {
		case p.Incomplete || p.Error != nil || len(p.DepsErrors) != 0:
			return graph, censusFailure("incomplete")
		case !censusPath(p.ImportPath) || p.ForTest != "" || strings.HasSuffix(p.ImportPath, ".test"):
			return graph, censusFailure("unsupported_input")
		case index[p.ImportPath].ImportPath != "":
			return graph, censusFailure("duplicate")
		case p.Module != nil && p.Module.Replace != nil:
			return graph, censusFailure("replacement")
		}
		index[p.ImportPath] = p
	}
	root := index[input.Root]
	if root.Name != "main" || root.Standard || root.Module == nil || !root.Module.Main {
		return graph, censusFailure("wrong_root")
	}
	pending, reached := []string{input.Root}, make(map[string]bool)
	for i := 0; i < len(pending); i++ {
		path := pending[i]
		if reached[path] {
			continue
		}
		p, ok := index[path]
		if !ok {
			return graph, censusFailure("unresolved_edge")
		}
		reached[path] = true
		pending = append(pending, p.Imports...)
	}
	if len(reached) != len(index) {
		return graph, censusFailure("unreachable")
	}
	for _, path := range slices.Sorted(maps.Keys(index)) {
		if err := censusSource(input, graph, index[path], read); err != nil {
			return graph, err
		}
	}
	return graph, nil
}

func censusPath(path string) bool {
	return path != "." && fs.ValidPath(path) && censusArchiveName.MatchString(path)
}

func censusSource(input censusInputs, graph censusGraph, p censusPackage, read func(string) ([]byte, error)) error {
	add := func(file, kind string, index int, value string) {
		graph.Rows[censusSite{input.Target, p.ImportPath, file, kind, index}] = value
	}
	if !token.IsIdentifier(p.Name) || (p.Name == "main" && p.ImportPath != input.Root) ||
		p.ImportPath == "C" || p.ImportPath == "builtin" ||
		len(p.CgoFiles)+len(p.CFiles)+len(p.CXXFiles)+len(p.MFiles)+len(p.FFiles)+
			len(p.SwigFiles)+len(p.SwigCXXFiles)+len(p.SysoFiles) != 0 {
		return censusFailure("unsupported_input")
	}
	add("", "package", 0, p.Name)
	expectedDir := filepath.Join(input.GOROOT, "src", p.ImportPath)
	if p.Standard {
		if p.Module != nil {
			return censusFailure("unsupported_input")
		}
	} else {
		m := p.Module
		if m == nil || !censusPath(m.Path) || (p.ImportPath != m.Path && !strings.HasPrefix(p.ImportPath, m.Path+"/")) {
			return censusFailure("unsupported_input")
		}
		moduleDir := input.Repo
		if !m.Main {
			if !censusArchiveName.MatchString(m.Version) || strings.Contains(m.Version, "/") {
				return censusFailure("unsupported_input")
			}
			moduleDir = filepath.Join(input.Cache, censusEscape(m.Path)+"@"+censusEscape(m.Version))
		}
		if m.Dir != moduleDir || (m.Main && (m.Version != "" || input.Root != m.Path+"/cmd/witself-server")) {
			return censusFailure("unsupported_input")
		}
		expectedDir = filepath.Join(moduleDir, strings.TrimPrefix(p.ImportPath, m.Path))
		add("", "module", 0, m.Path+"@"+m.Version)
	}
	if p.Dir != expectedDir || len(p.GoFiles) == 0 {
		return censusFailure("unsupported_input")
	}
	opaque := p.Standard && (p.ImportPath == "runtime" || p.ImportPath == "unsafe")
	if opaque && (p.Name != p.ImportPath || (p.Name == "unsafe" && len(p.Imports) != 0)) {
		return censusFailure("unsupported_input")
	}
	for _, name := range append(slices.Clone(p.SFiles), p.HFiles...) {
		if !censusPath(name) || filepath.Base(name) != name || (!strings.HasSuffix(name, ".s") && !strings.HasSuffix(name, ".h")) {
			return censusFailure("unsupported_input")
		}
		add(name, "toolchain_file", 0, "")
	}
	expectedImports, expectedPatterns := censusSet(p.Imports), censusSet(p.EmbedPatterns)
	if len(expectedImports) != len(p.Imports) || len(censusSet(p.GoFiles)) != len(p.GoFiles) ||
		len(censusSet(p.EmbedFiles)) != len(p.EmbedFiles) || (len(p.EmbedFiles) == 0) != (len(expectedPatterns) == 0) {
		return censusFailure("unsupported_input")
	}
	for _, name := range p.EmbedFiles {
		if !fs.ValidPath(name) || strings.ContainsAny(name, `\:`) || opaque {
			return censusFailure("unsupported_input")
		}
		add(name, "embed_file", 0, "")
	}
	actualImports, actualPatterns, remaps := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, file := range p.GoFiles {
		if !censusPath(file) || filepath.Base(file) != file || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return censusFailure("unsupported_input")
		}
		add(file, "file", 0, "")
		if opaque {
			continue
		}
		body, err := read(filepath.Join(p.Dir, file))
		if err != nil {
			return censusFailure("NOT RUN: source_read")
		}
		node, err := parser.ParseFile(token.NewFileSet(), file, body, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return censusFailure("source_parse")
		}
		if node.Name.Name != p.Name {
			return censusFailure("source_name")
		}
		for i, spec := range node.Imports {
			raw, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return censusFailure("source_parse")
			}
			resolved := raw
			if mapped, ok := p.ImportMap[raw]; ok {
				resolved, remaps[raw] = mapped, true
			}
			actualImports[resolved] = true
			add(file, "import", i, raw+" -> "+resolved)
			if spec.Name != nil && spec.Name.Name == "_" {
				add(file, "blank", i, resolved)
			}
		}
		if err := censusInitializers(node, actualPatterns, func(kind string, i int, syntax string) {
			add(file, kind, i, syntax)
		}); err != nil {
			return err
		}
	}
	if opaque {
		for i, path := range slices.Sorted(maps.Keys(expectedImports)) {
			add("", "import", i, path)
		}
		actualImports = expectedImports
	}
	if !maps.Equal(expectedImports, actualImports) || len(remaps) != len(p.ImportMap) {
		return censusFailure("unresolved_edge")
	}
	if !maps.Equal(expectedPatterns, actualPatterns) {
		return censusFailure("unsupported_input")
	}
	return nil
}

func censusReadSource(file string) ([]byte, error) {
	resolved, resolveErr := filepath.EvalSymlinks(file)
	info, err := os.Lstat(file)
	if resolveErr != nil || resolved != file || err != nil || !info.Mode().IsRegular() {
		return nil, censusFailure("source_read")
	}
	return os.ReadFile(file)
}

func censusSet(values []string) map[string]bool {
	result := make(map[string]bool)
	for _, value := range values {
		result[value] = true
	}
	return result
}

var censusEmbedArg = regexp.MustCompile("^(\"(\\\\.|[^\"\\\\])*\"|`[^`]*`|[^ \\t]+)([ \\t]+|$)")

func censusInitializers(file *ast.File, patterns map[string]bool, add func(string, int, string)) error {
	directives := func(group *ast.CommentGroup) []string {
		var result []string
		if group != nil {
			for _, comment := range group.List {
				if text, ok := strings.CutPrefix(comment.Text, "//go:embed"); ok && len(text) != 0 && strings.ContainsRune(" \t", rune(text[0])) {
					result = append(result, strings.TrimSpace(text))
				}
			}
		}
		return result
	}
	remaining := 0
	for _, group := range file.Comments {
		remaining += len(directives(group))
	}
	index := 0
	var formatErr error
	record := func(kind, prefix string, node ast.Node) {
		var syntax bytes.Buffer
		if formatErr == nil {
			formatErr = format.Node(&syntax, token.NewFileSet(), node)
		}
		add(kind, index, prefix+syntax.String())
		index++
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" {
				function := *d
				function.Doc = nil
				record("init", "", &function)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				v := *spec.(*ast.ValueSpec)
				embeds := directives(v.Doc)
				if len(d.Specs) == 1 && !d.Lparen.IsValid() {
					embeds = append(embeds, directives(d.Doc)...)
				}
				v.Doc, v.Comment = nil, nil
				if len(embeds) != 0 {
					remaining -= len(embeds)
					var normalized []string
					for _, line := range embeds {
						for line != "" {
							match := censusEmbedArg.FindStringSubmatch(line)
							if match == nil {
								return censusFailure("unsupported_input")
							}
							word := match[1]
							normalized = append(normalized, word)
							if word[0] == '"' || word[0] == '`' {
								var err error
								word, err = strconv.Unquote(word)
								if err != nil {
									return censusFailure("unsupported_input")
								}
							}
							patterns[word], line = true, line[len(match[0]):]
						}
					}
					if len(v.Values) != 0 || len(v.Names) != 1 || len(normalized) == 0 {
						return censusFailure("unsupported_input")
					}
					record("embed", strings.Join(normalized, " ")+"\n", &v)
				} else if len(v.Values) != 0 {
					record("var", "", &v)
				}
			}
		}
	}
	if remaining != 0 {
		return censusFailure("unsupported_input")
	}
	if formatErr != nil {
		return censusFailure("source_parse")
	}
	return nil
}

type censusChange struct {
	Site   censusSite
	Reason string
}

func censusDifference(want, got censusGraph) censusChange {
	if want.Minor != got.Minor {
		return censusChange{Reason: "tool_minor"}
	}
	order := func(a, b censusSite) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Package, b.Package),
			cmp.Compare(a.File, b.File), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Index, b.Index))
	}
	for _, site := range slices.SortedFunc(maps.Keys(want.Rows), order) {
		value, ok := got.Rows[site]
		switch {
		case !ok:
			return censusChange{site, "missing"}
		case want.Rows[site] != value:
			return censusChange{site, "changed"}
		}
	}
	for _, site := range slices.SortedFunc(maps.Keys(got.Rows), order) {
		if _, ok := want.Rows[site]; !ok {
			return censusChange{site, "added"}
		}
	}
	return censusChange{}
}
