package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const censusRegistrar = "example.com/registrar"

type censusFixture struct {
	input            censusInputs
	packages         []censusPackage
	main, testSource string
}

func newCensusFixture(t *testing.T) censusFixture {
	dir := t.TempDir()
	input := censusInputs{censusRoot, filepath.Join(dir, "repo"), filepath.Join(dir, "go"), filepath.Join(dir, "cache"), "linux/amd64", "1.27"}
	app := censusModule{Path: strings.TrimSuffix(censusRoot, "/cmd/witself-server"), Dir: input.Repo, Main: true}
	dep := censusModule{Path: censusRegistrar, Version: "v1.0.0", Dir: filepath.Join(input.Cache, censusRegistrar+"@v1.0.0")}
	main := censusPackage{ImportPath: censusRoot, Name: "main", Dir: filepath.Join(app.Dir, "cmd", "witself-server"),
		Module: &app, GoFiles: []string{"main.go"}, Imports: []string{censusRegistrar}}
	registrar := censusPackage{ImportPath: censusRegistrar, Name: "registrar", Dir: dep.Dir, Module: &dep, GoFiles: []string{"registrar.go"}}
	return censusFixture{input: input, packages: []censusPackage{main, registrar},
		main: "package main\nimport \"" + censusRegistrar + "\"\nvar a, b = pair()\nvar _ = 3\nfunc init() { boot(1) }\n"}
}

func (f *censusFixture) editMain(old, replacement string) {
	f.main = strings.Replace(f.main, old, replacement, 1)
}

func (f censusFixture) scan() (censusGraph, error) {
	return censusScan(f.input, f.packages, func(name string) ([]byte, error) {
		switch {
		case name == filepath.Join(f.packages[0].Dir, "main.go") && f.main != "":
			return []byte(f.main), nil
		case name == filepath.Join(f.packages[0].Dir, "main_test.go") && f.testSource != "":
			return []byte(f.testSource), nil
		case len(f.packages) == 2 && name == filepath.Join(f.packages[1].Dir, "registrar.go"):
			return []byte("package registrar\n"), nil
		}
		return nil, fs.ErrNotExist
	})
}

func (f censusFixture) valid(t *testing.T) censusGraph {
	t.Helper()
	graph, err := f.scan()
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func TestUpdateInitializerCensusTempRoot(t *testing.T) {
	const failure = censusFailure("NOT RUN: private_directory")
	const source = "package main\n"
	const filename = "input.go"
	fixture := func(t *testing.T) string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil || !filepath.IsAbs(dir) {
			t.Fatal("cannot resolve fixture directory")
		}
		return dir
	}
	writeSource := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(source), 0o600); err != nil {
			t.Fatal("cannot write fixture source")
		}
	}
	requireUnixLinks := func(t *testing.T) {
		t.Helper()
		switch runtime.GOOS {
		case "aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "linux", "netbsd", "openbsd", "solaris":
		default:
			t.Skip("requires Unix symlink semantics")
		}
	}
	t.Run("direct", func(t *testing.T) {
		root := fixture(t)
		if got, err := censusTempRoot(root); err != nil || got != root {
			t.Fatal("direct root did not retain its physical spelling")
		}
	})
	t.Run("missing", func(t *testing.T) {
		root := filepath.Join(fixture(t), "missing")
		if got, err := censusTempRoot(root); err != failure || got != "" {
			t.Fatal("missing root did not fail closed")
		}
	})
	t.Run("non_directory", func(t *testing.T) {
		dir := fixture(t)
		writeSource(t, dir)
		if got, err := censusTempRoot(filepath.Join(dir, filename)); err != failure || got != "" {
			t.Fatal("non-directory root did not fail closed")
		}
	})
	t.Run("alias_parent", func(t *testing.T) {
		requireUnixLinks(t)
		dir := fixture(t)
		parent := filepath.Join(dir, "physical")
		root := filepath.Join(parent, "owned")
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal("cannot create owned root")
		}
		writeSource(t, root)
		alias := filepath.Join(dir, "alias")
		if err := os.Symlink(parent, alias); err != nil {
			t.Fatal("cannot create fixture parent alias")
		}
		aliasedRoot := filepath.Join(alias, "owned")
		if aliasedRoot == root {
			t.Fatal("fixture alias did not change the root spelling")
		}
		got, err := censusTempRoot(aliasedRoot)
		if err != nil || got != root {
			t.Fatal("aliased root did not resolve to the physical root")
		}
		body, err := censusReadSource(filepath.Join(got, filename))
		if err != nil || string(body) != source {
			t.Fatal("ordinary source under the resolved root could not be read")
		}

		const outsideFilename = "outside.go"
		const outsideSource = "package sibling\n"
		sibling := filepath.Join(parent, "sibling")
		if err := os.Mkdir(sibling, 0o700); err != nil {
			t.Fatal("could not create sibling directory")
		}
		outsideFile := filepath.Join(sibling, outsideFilename)
		if err := os.WriteFile(outsideFile, []byte(outsideSource), 0o600); err != nil {
			t.Fatal("could not create sibling source")
		}
		link := filepath.Join(got, "escape")
		if err := os.Symlink(sibling, link); err != nil {
			t.Fatal("could not create sibling directory link")
		}
		throughLink := filepath.Join(link, outsideFilename)
		destination, err := filepath.EvalSymlinks(throughLink)
		if err != nil || destination != outsideFile {
			t.Fatal("directory link did not resolve to the sibling source")
		}
		relative, err := filepath.Rel(root, destination)
		if err != nil || relative != filepath.Join("..", "sibling", outsideFilename) {
			t.Fatal("linked source was not outside the physical owned root")
		}
		info, err := os.Lstat(destination)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("linked destination was not an ordinary source file")
		}
		if body, err := os.ReadFile(destination); err != nil || string(body) != outsideSource {
			t.Fatal("linked destination did not contain the expected source")
		}
		if body, err := censusReadSource(throughLink); err != censusFailure("source_read") || body != nil {
			t.Fatal("source reader did not refuse the sibling directory link")
		}
	})
	t.Run("nested_link", func(t *testing.T) {
		requireUnixLinks(t)
		root, err := censusTempRoot(fixture(t))
		if err != nil {
			t.Fatal("cannot resolve root for nested link")
		}
		child := filepath.Join(root, "physical")
		if err := os.Mkdir(child, 0o700); err != nil {
			t.Fatal("cannot create fixture child directory")
		}
		writeSource(t, child)
		alias := filepath.Join(root, "alias")
		if err := os.Symlink(child, alias); err != nil {
			t.Fatal("cannot create fixture child alias")
		}
		if body, err := censusReadSource(filepath.Join(alias, filename)); err != censusFailure("source_read") || body != nil {
			t.Fatal("source through a nested link was not refused")
		}
	})
}

func TestUpdateInitializerCensusControls(t *testing.T) {
	t.Run("missing_tool", func(t *testing.T) {
		_, err := censusTool(func(...string) ([]byte, error) { return nil, exec.ErrNotFound }, "go1.27.3", "linux/amd64")
		if err != censusFailure("NOT RUN: missing_tool") {
			t.Fatal("missing_tool category")
		}
	})
	t.Run("missing_input", func(t *testing.T) {
		_, err := censusList(func(...string) ([]byte, error) {
			return nil, &exec.ExitError{Stderr: []byte("module lookup disabled by GOPROXY=off")}
		})
		if err != censusFailure("NOT RUN: missing_input") {
			t.Fatal("missing_input category")
		}
	})
	t.Run("malformed_stream", func(t *testing.T) {
		_, err := censusDecode(strings.NewReader(`{"ImportPath":"example.com/registrar"}{`))
		if err != censusFailure("malformed_stream") {
			t.Fatal("malformed_stream category")
		}
	})
	t.Run("clean_graph", func(t *testing.T) {
		f := newCensusFixture(t)
		rows := f.valid(t).Rows
		site := func(kind string, i int) censusSite { return censusSite{f.input.Target, censusRoot, "main.go", kind, i} }
		if len(rows) != 10 || rows[site("var", 0)] != "a, b = pair()" || rows[site("var", 1)] != "_ = 3" ||
			!strings.Contains(rows[site("init", 2)], "boot(1)") {
			t.Fatal("clean graph select or normalize")
		}
	})
	for _, row := range []struct {
		name, kind, value string
		index             int
		edit              func(*censusFixture)
	}{
		{"import_map", "import", "example.com/old -> " + censusRegistrar, 0, func(f *censusFixture) {
			f.editMain(censusRegistrar, "example.com/old")
			f.packages[0].ImportMap = map[string]string{"example.com/old": censusRegistrar}
		}},
		{"blank_edge", "blank", censusRegistrar, 0, func(f *censusFixture) { f.editMain("import ", "import _ ") }},
		{"embed", "embed", "\"x y\"\nasset string", 3, func(f *censusFixture) {
			f.packages[0].EmbedFiles, f.packages[0].EmbedPatterns = []string{"x y"}, []string{"x y"}
			f.main += "//go:embed \"x y\"\nvar asset string\n"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFixture(t)
			row.edit(&f)
			if f.valid(t).Rows[censusSite{f.input.Target, censusRoot, "main.go", row.kind, row.index}] != row.value {
				t.Fatal("expected census site")
			}
		})
	}
	for _, row := range []struct {
		name, category string
		edit           func(*censusFixture)
	}{
		{"inert_zero", "", func(f *censusFixture) { f.main += "var zero int\nconst literal = 2\n" }},
		{"crlf", "", func(f *censusFixture) {
			f.main = strings.ReplaceAll(f.main, "\n", "\r\n")
		}},
		{"test_exclusion", "", func(f *censusFixture) {
			f.testSource = "package main\nfunc init() { testOnly() }\n"
		}},
		{"empty_graph", "wrong_root", func(f *censusFixture) { f.packages = nil }},
		{"incomplete", "incomplete", func(f *censusFixture) { f.packages[0].Incomplete = true }},
		{"duplicate", "duplicate", func(f *censusFixture) { f.packages = append(f.packages, f.packages[0]) }},
		{"unreachable", "unreachable", func(f *censusFixture) { f.packages[0].Imports = nil }},
		{"wrong_root", "wrong_root", func(f *censusFixture) { f.input.Root = "example.com/wrong" }},
		{"unresolved_edge", "unresolved_edge", func(f *censusFixture) { f.packages = f.packages[:1] }},
		{"replacement", "replacement", func(f *censusFixture) { f.packages[1].Module.Replace = &censusModule{} }},
		{"source_read", "NOT RUN: source_read", func(f *censusFixture) { f.main = "" }},
		{"source_parse", "source_parse", func(f *censusFixture) { f.main += "var [" }},
		{"unsupported_input", "unsupported_input", func(f *censusFixture) { f.packages[0].SysoFiles = []string{"foreign.syso"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFixture(t)
			want := f.valid(t)
			row.edit(&f)
			got, err := f.scan()
			if row.category == "" {
				if err != nil || censusDifference(want, got) != (censusChange{}) {
					t.Fatal("expected identical graph")
				}
			} else if !errors.Is(err, censusFailure(row.category)) {
				t.Fatal("unexpected first category")
			}
		})
	}
	for _, row := range []struct {
		name, path, kind, reason string
		edit                     func(*censusFixture)
	}{
		{"package_swap", censusRegistrar, "module", "missing", func(f *censusFixture) {
			path := censusRegistrar + "/swap"
			f.packages[1].ImportPath, f.packages[1].Dir = path, filepath.Join(f.packages[1].Dir, "swap")
			f.packages[0].Imports[0] = path
			f.editMain(censusRegistrar, path)
		}},
		{"module_change", censusRegistrar, "module", "changed", func(f *censusFixture) {
			dep := &f.packages[1]
			dep.Module.Version, dep.Module.Dir = "v1.0.1", filepath.Join(f.input.Cache, censusRegistrar+"@v1.0.1")
			dep.Dir = dep.Module.Dir
		}},
		{"target_move", censusRegistrar, "module", "missing", func(f *censusFixture) { f.input.Target = "linux/arm64" }},
		{"init_swap", censusRoot, "init", "changed", func(f *censusFixture) { f.editMain("boot(1)", "boot(2)") }},
		{"zero_to_initialized", censusRoot, "var", "added", func(f *censusFixture) { f.editMain("var zero int", "var zero = 0") }},
		{"blank_added", censusRoot, "blank", "added", func(f *censusFixture) { f.editMain("import ", "import _ ") }},
		{"blank_removed", censusRoot, "blank", "missing", func(f *censusFixture) { f.editMain("import _ ", "import ") }},
		{"registrar_missing", censusRegistrar, "package", "missing", func(f *censusFixture) {
			f.editMain("import \""+censusRegistrar+"\"\n", "")
			f.packages[0].Imports, f.packages = nil, f.packages[:1]
		}},
		{"tool_minor", "", "", "tool_minor", func(f *censusFixture) { f.input.Minor = "1.28" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFixture(t)
			if row.name == "blank_removed" {
				f.editMain("import ", "import _ ")
			}
			f.main += "var zero int\n"
			want := f.valid(t)
			if row.name == "registrar_missing" {
				required := censusSite{f.input.Target, censusRegistrar, "", "package", 0}
				want.Rows = map[censusSite]string{required: "registrar"}
			}
			row.edit(&f)
			change := censusDifference(want, f.valid(t))
			if change.Reason != row.reason || change.Site.Kind != row.kind || change.Site.Package != row.path {
				t.Fatal("unexpected first census difference")
			}
		})
	}
}
