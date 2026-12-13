package localcell

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type restartEnvIssue struct {
	class string
	side  string
	name  string
}

func (issue restartEnvIssue) String() string {
	hexDigits := 0
	for _, ch := range issue.name {
		if strings.ContainsRune("0123456789abcdefABCDEF", ch) {
			hexDigits++
			if hexDigits == 64 {
				return issue.class + " " + issue.side
			}
		} else {
			hexDigits = 0
		}
	}
	if issue.name == "" {
		return issue.class + " " + issue.side
	}
	return issue.class + " " + issue.side + " " + issue.name
}

type restartEnvInputs struct {
	launcher []string
	server   []byte
	harness  []byte
	windows  bool
}

var restartEnvCommon = []string{
	"WITSELF_RUNTIME", "WITSELF_DATABASE_URL", "WITSELF_API_ADDR",
	"WITSELF_HEALTH_ADDR", "WITSELF_METRICS_ADDR", "WITSELF_LOCAL_SPOOL_DIR",
	"WITSELF_LOCAL_ACCOUNT_ID", "HOME", "TMPDIR", "TMP", "TEMP",
}

func restartEnvDifferences(windows bool) []struct {
	name     string
	launcher bool
	fixture  bool
} {
	// Line references identify the launcher or fixture construction at the cut.
	return []struct {
		name     string
		launcher bool
		fixture  bool
	}{
		{"PATH", true, false},                             // environment_unix.go:7, environment_windows.go:31
		{"WITSELF_LOCAL_JOBS", true, false},               // commands.go:103
		{"WITSELF_LOCAL_MIGRATION_WAIT", true, false},     // commands.go:104
		{"WITSELF_LOCAL_JOB_RESTART_POLICY", true, false}, // commands.go:105
		{"SystemRoot", windows, false},                    // environment_windows.go:36
		{"USERPROFILE", windows, true},                    // environment_windows.go:37, standalone_process_harness_test.go:153
		{"WITSELF_HOME", false, true},                     // standalone_process_harness_test.go:153
		{"XDG_CONFIG_HOME", false, true},                  // standalone_process_harness_test.go:154
		{"WITSELF_FACT_DELETION_ENABLED", false, true},    // standalone_data_restart_test.go:202
	}
}

func restartEnvName(entry string) (string, bool) {
	name, _, found := strings.Cut(entry, "=")
	if !found || name == "" {
		return "", false
	}
	for i, ch := range name {
		if ch == '_' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || i > 0 && ch >= '0' && ch <= '9' {
			continue
		}
		return "", false
	}
	return name, true
}

func restartEnvNames(names []string, side string, windows bool) (map[string]bool, restartEnvIssue) {
	exact := make(map[string]bool, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		key := name
		if windows {
			key = strings.ToUpper(key)
		}
		if seen[key] {
			return nil, restartEnvIssue{"duplicate", side, name}
		}
		seen[key] = true
		exact[name] = true
	}
	return exact, restartEnvIssue{}
}

func compareRestartEnvironment(inputs restartEnvInputs) restartEnvIssue {
	launcherNames := make([]string, 0, len(inputs.launcher))
	for _, entry := range inputs.launcher {
		name, ok := restartEnvName(entry)
		if !ok {
			return restartEnvIssue{"malformed_entry", "launcher", ""}
		}
		launcherNames = append(launcherNames, name)
	}
	launcher, issue := restartEnvNames(launcherNames, "launcher", inputs.windows)
	if issue.class != "" {
		return issue
	}
	fixtureNames, issue := readRestartFixtureNames(inputs.server, inputs.harness)
	if issue.class != "" {
		return issue
	}
	fixture, issue := restartEnvNames(fixtureNames, "fixture", inputs.windows)
	if issue.class != "" {
		return issue
	}

	for _, name := range restartEnvCommon {
		if !launcher[name] {
			return restartEnvIssue{"missing_common", "launcher", name}
		}
		if !fixture[name] {
			return restartEnvIssue{"missing_common", "fixture", name}
		}
		delete(launcher, name)
		delete(fixture, name)
	}
	for _, difference := range restartEnvDifferences(inputs.windows) {
		for _, side := range []struct {
			name     string
			names    map[string]bool
			expected bool
		}{{"launcher", launcher, difference.launcher}, {"fixture", fixture, difference.fixture}} {
			if side.expected && !side.names[difference.name] {
				return restartEnvIssue{"stale_exception", side.name, difference.name}
			}
			if !side.expected && side.names[difference.name] {
				return restartEnvIssue{"wrong_side", side.name, difference.name}
			}
			delete(side.names, difference.name)
		}
	}
	for _, name := range launcherNames {
		if launcher[name] {
			return restartEnvIssue{"unexpected_key", "launcher", name}
		}
	}
	for _, name := range fixtureNames {
		if fixture[name] {
			return restartEnvIssue{"unexpected_key", "fixture", name}
		}
	}
	return restartEnvIssue{}
}

func restartEnvDecl(file *ast.File, name, receiver string) (*ast.FuncDecl, restartEnvIssue) {
	var found *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name {
			continue
		}
		if receiver == "" {
			if fn.Recv != nil {
				continue
			}
		} else if fn.Recv == nil || len(fn.Recv.List) != 1 || !restartEnvRef(fn.Recv.List[0].Type, receiver) {
			continue
		}
		if found != nil || fn.Body == nil {
			return nil, restartEnvIssue{"unknown_shape", "fixture", ""}
		}
		found = fn
	}
	if found == nil {
		return nil, restartEnvIssue{"missing_site", "fixture", ""}
	}
	return found, restartEnvIssue{}
}

func restartEnvRef(expr ast.Expr, path ...string) bool {
	if len(path) == 1 {
		id, ok := expr.(*ast.Ident)
		return ok && id.Name == path[0]
	}
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == path[len(path)-1] && restartEnvRef(sel.X, path[:len(path)-1]...)
}

func restartEnvCall(expr ast.Expr, args int, path ...string) (*ast.CallExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	return call, ok && !call.Ellipsis.IsValid() && len(call.Args) == args && restartEnvRef(call.Fun, path...)
}

func restartEnvAssignment(stmt ast.Stmt, op token.Token) (ast.Expr, ast.Expr) {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || assign.Tok != op || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return nil, nil
	}
	return assign.Lhs[0], assign.Rhs[0]
}

type restartEnvSite struct {
	assignment *ast.AssignStmt
	appendCall *ast.CallExpr
	command    *ast.CallExpr
	diagnostic *ast.DeclStmt
	launch     *ast.CallExpr
}

// The supported prefix is Helper, the service command declaration, Dir, Env,
// the uninitialized diagnostic declaration, and the harness launch. The
// command references are limited to its declaration, Dir, Env, and launch.
func findRestartEnvSite(source []byte) (restartEnvSite, restartEnvIssue) {
	missing := restartEnvIssue{"missing_site", "fixture", ""}
	unknown := restartEnvIssue{"unknown_shape", "fixture", ""}
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.SkipObjectResolution)
	if err != nil {
		return restartEnvSite{}, restartEnvIssue{"parse_error", "fixture", ""}
	}
	start, issue := restartEnvDecl(file, "start", "standaloneRestartFixture")
	if issue.class != "" {
		return restartEnvSite{}, issue
	}
	params := start.Type.Params.List
	if len(params) != 2 || len(params[0].Names) != 1 || len(params[1].Names) != 1 ||
		!restartEnvRef(params[0].Names[0], "parent") || !restartEnvRef(params[0].Type, "context", "Context") ||
		!restartEnvRef(params[1].Names[0], "t") {
		return restartEnvSite{}, unknown
	}
	testParam, ok := params[1].Type.(*ast.StarExpr)
	if !ok || !restartEnvRef(testParam.X, "testing", "T") {
		return restartEnvSite{}, unknown
	}

	var envWrite *ast.AssignStmt
	var envIndex int
	for i, stmt := range start.Body.List {
		lhs, _ := restartEnvAssignment(stmt, token.ASSIGN)
		if restartEnvRef(lhs, "cmd", "Env") {
			if envWrite != nil {
				return restartEnvSite{}, restartEnvIssue{"extra_write", "fixture", ""}
			}
			envWrite, envIndex = stmt.(*ast.AssignStmt), i
		}
	}
	if envWrite == nil || len(start.Body.List) < 5 {
		return restartEnvSite{}, missing
	}
	body := start.Body.List
	helper, ok := body[0].(*ast.ExprStmt)
	if !ok {
		return restartEnvSite{}, unknown
	}
	if _, ok := restartEnvCall(helper.X, 0, "t", "Helper"); !ok {
		return restartEnvSite{}, unknown
	}

	// A fixed prefix proves the local bindings without resolving other helpers
	// or inspecting the CLI and fake processes.
	recv := start.Recv.List[0].Names
	cmd, right := restartEnvAssignment(body[1], token.DEFINE)
	command, ok := restartEnvCall(right, 2, "exec", "Command")
	if file.Name.Name != "main" || !restartEnvExecImport(file) || len(recv) != 1 ||
		!restartEnvRef(recv[0], "f") || !restartEnvRef(cmd, "cmd") ||
		!ok || !restartEnvRef(command.Args[0], "f", "service") {
		return restartEnvSite{}, unknown
	}
	if verb, ok := restartEnvLiteral(command.Args[1]); !ok || verb != "serve" {
		return restartEnvSite{}, unknown
	}
	dir, root := restartEnvAssignment(body[2], token.ASSIGN)
	if !restartEnvRef(dir, "cmd", "Dir") || !restartEnvRef(root, "f", "root") || envIndex != 3 {
		return restartEnvSite{}, unknown
	}

	appendCall, ok := envWrite.Rhs[0].(*ast.CallExpr)
	if !ok || appendCall.Ellipsis.IsValid() || !restartEnvRef(appendCall.Fun, "append") || len(appendCall.Args) < 2 {
		return restartEnvSite{}, unknown
	}
	base, ok := restartEnvCall(appendCall.Args[0], 1, "standaloneChildEnv")
	if !ok || !restartEnvRef(base.Args[0], "f", "root") {
		return restartEnvSite{}, unknown
	}

	var launch *ast.CallExpr
	var launchIndex int
	for i, stmt := range body[envIndex+1:] {
		lhs, rhs := restartEnvAssignment(stmt, token.DEFINE)
		candidate, ok := restartEnvCall(rhs, 3, "startStandaloneProcess")
		if !ok {
			continue
		}
		_, bound := lhs.(*ast.Ident)
		_, callback := candidate.Args[2].(*ast.FuncLit)
		if launch != nil || !bound || !callback || !restartEnvRef(candidate.Args[0], "t") ||
			!restartEnvRef(candidate.Args[1], "cmd") {
			return restartEnvSite{}, unknown
		}
		launch, launchIndex = candidate, envIndex+1+i
	}
	if launch == nil {
		return restartEnvSite{}, missing
	}
	issue = checkRestartEnvReferences(start.Body, cmd, dir.(*ast.SelectorExpr).X,
		envWrite.Lhs[0].(*ast.SelectorExpr).X, launch.Args[1], command.Fun.(*ast.SelectorExpr).X,
		appendCall.Fun, base.Fun, launch.Fun)
	if issue.class != "" {
		return restartEnvSite{}, issue
	}
	if launchIndex != envIndex+2 {
		return restartEnvSite{}, unknown
	}
	diagnostic, ok := body[envIndex+1].(*ast.DeclStmt)
	if !ok {
		return restartEnvSite{}, unknown
	}
	declaration, ok := diagnostic.Decl.(*ast.GenDecl)
	if !ok || declaration.Tok != token.VAR || declaration.Lparen.IsValid() || len(declaration.Specs) != 1 {
		return restartEnvSite{}, unknown
	}
	spec, ok := declaration.Specs[0].(*ast.ValueSpec)
	if !ok || len(spec.Names) != 1 || !restartEnvRef(spec.Names[0], "diagnostic") ||
		!restartEnvRef(spec.Type, "standaloneRestartDiagnostic") || len(spec.Values) != 0 {
		return restartEnvSite{}, unknown
	}
	return restartEnvSite{envWrite, appendCall, command, diagnostic, launch}, restartEnvIssue{}
}

func checkRestartEnvReferences(body *ast.BlockStmt, bindings ...ast.Expr) restartEnvIssue {
	names := make(map[string]bool, len(bindings))
	allowed := make(map[*ast.Ident]bool, len(bindings))
	for _, binding := range bindings {
		id := binding.(*ast.Ident)
		names[id.Name], allowed[id] = true, true
	}
	var issue restartEnvIssue
	ast.Inspect(body, func(node ast.Node) bool {
		if issue.class != "" {
			return false
		}
		id, ok := node.(*ast.Ident)
		if ok && names[id.Name] && !allowed[id] {
			if id.Name == "cmd" {
				issue = restartEnvIssue{"extra_write", "fixture", ""}
			} else {
				issue = restartEnvIssue{"unknown_shape", "fixture", ""}
			}
		}
		return issue.class == ""
	})
	return issue
}

func restartEnvExecImport(file *ast.File) bool {
	count := 0
	for _, spec := range file.Imports {
		path, ok := restartEnvLiteral(spec.Path)
		if !ok {
			return false
		}
		if path == "os/exec" && (spec.Name == nil || spec.Name.Name == "exec") {
			count++
		} else if spec.Name != nil && spec.Name.Name == "exec" {
			return false
		}
	}
	return count == 1
}

func restartEnvLiteral(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

func restartEnvFixtureName(expr ast.Expr) (string, restartEnvIssue) {
	key := expr
	prefix, concatenated := expr.(*ast.BinaryExpr)
	if concatenated {
		if prefix.Op != token.ADD {
			return "", restartEnvIssue{"unknown_shape", "fixture", ""}
		}
		key = prefix.X
	}
	text, literal := restartEnvLiteral(key)
	if !literal || concatenated && !strings.Contains(text, "=") {
		return "", restartEnvIssue{"dynamic_key", "fixture", ""}
	}
	name, ok := restartEnvName(text)
	if !ok {
		return "", restartEnvIssue{"malformed_entry", "fixture", ""}
	}
	return name, restartEnvIssue{}
}

func restartEnvHarnessEntries(source []byte) ([]ast.Expr, restartEnvIssue) {
	unknown := restartEnvIssue{"unknown_shape", "fixture", ""}
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.SkipObjectResolution)
	if err != nil {
		return nil, restartEnvIssue{"parse_error", "fixture", ""}
	}
	fn, issue := restartEnvDecl(file, "standaloneChildEnv", "")
	if issue.class != "" {
		return nil, issue
	}
	params, results := fn.Type.Params.List, fn.Type.Results
	if file.Name.Name != "main" || len(params) != 1 || len(params[0].Names) != 1 ||
		!restartEnvRef(params[0].Names[0], "root") || !restartEnvRef(params[0].Type, "string") ||
		fn.Type.TypeParams != nil || results == nil || len(results.List) != 1 ||
		len(results.List[0].Names) != 0 || !restartEnvStringSlice(results.List[0].Type) ||
		len(fn.Body.List) != 1 {
		return nil, unknown
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, unknown
	}
	entries, ok := ret.Results[0].(*ast.CompositeLit)
	if !ok || !restartEnvStringSlice(entries.Type) {
		return nil, unknown
	}
	return entries.Elts, restartEnvIssue{}
}

func restartEnvStringSlice(expr ast.Expr) bool {
	slice, ok := expr.(*ast.ArrayType)
	return ok && slice.Len == nil && restartEnvRef(slice.Elt, "string")
}

func readRestartFixtureNames(server, harness []byte) ([]string, restartEnvIssue) {
	site, issue := findRestartEnvSite(server)
	if issue.class != "" {
		return nil, issue
	}
	base, issue := restartEnvHarnessEntries(harness)
	if issue.class != "" {
		return nil, issue
	}
	var names []string
	for _, entry := range slices.Concat(base, site.appendCall.Args[1:]) {
		name, issue := restartEnvFixtureName(entry)
		if issue.class != "" {
			return nil, issue
		}
		names = append(names, name)
	}
	return names, restartEnvIssue{}
}

func TestStandaloneRestartServerEnvironmentContract(t *testing.T) {
	fixtureDir := filepath.Join("..", "..", "cmd", "witself-server")
	server, err := os.ReadFile(filepath.Join(fixtureDir, "standalone_data_restart_test.go"))
	if err != nil {
		t.Fatal(restartEnvIssue{"read_error", "fixture", ""})
	}
	harness, err := os.ReadFile(filepath.Join(fixtureDir, "standalone_process_harness_test.go"))
	if err != nil {
		t.Fatal(restartEnvIssue{"read_error", "fixture", ""})
	}
	clean := restartEnvInputs{server: server, harness: harness, windows: runtime.GOOS == "windows"}
	clean.launcher = syntheticRestartEnv(clean.windows)
	t.Run("current", func(t *testing.T) {
		c, m := unitCell(t)
		binaries := t.TempDir()
		c.cfg.Binaries = Binaries{PostgresDir: binaries, Server: filepath.Join(binaries, "server"), Worker: filepath.Join(binaries, "worker")}
		m.AccountID = "00000000-0000-4000-8000-000000000001"
		if err := c.makePassword(); err != nil {
			t.Fatal(restartEnvIssue{"setup_error", "launcher", ""})
		}
		launcher, err := c.childEnvironment(t.Context(), m, "server")
		if err != nil {
			t.Fatal(restartEnvIssue{"assembly_error", "launcher", ""})
		}
		actual := clean
		actual.launcher = launcher
		requireRestartEnvIssue(t, compareRestartEnvironment(actual), restartEnvIssue{})
	})

	t.Run("legitimate_differences", func(t *testing.T) {
		for _, windows := range []bool{false, true} {
			baseline := clean
			baseline.windows, baseline.launcher = windows, syntheticRestartEnv(windows)
			checkRestartEnvChange(t, baseline, func(changed *restartEnvInputs) {
				changed.launcher = append(changed.launcher, "XDG_CONFIG_HOME=synthetic=only")
			}, restartEnvIssue{"wrong_side", "launcher", "XDG_CONFIG_HOME"})
		}
	})
	t.Run("missing_spool", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site, index := restartEnvEntrySite(t, changed.server, "WITSELF_LOCAL_SPOOL_DIR")
			args := site.appendCall.Args
			changed.server = editRestartEnvSource(changed.server, args[index-1].End(), args[index].End(), "")
		}, restartEnvIssue{"missing_common", "fixture", "WITSELF_LOCAL_SPOOL_DIR"})
	})
	t.Run("new_launcher_key", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			changed.launcher = append(changed.launcher, "LOCALCELL_CONTRACT_NEW=synthetic=only")
		}, restartEnvIssue{"unexpected_key", "launcher", "LOCALCELL_CONTRACT_NEW"})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			changed.launcher = append(changed.launcher, "LOCALCELL_CONTRACT_NEW=synthetic=only")
			addRestartEnvFixtureEntry(t, changed, `"LOCALCELL_CONTRACT_NEW=synthetic=only"`)
		}, restartEnvIssue{"unexpected_key", "launcher", "LOCALCELL_CONTRACT_NEW"})
	})
	t.Run("new_fixture_key", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			addRestartEnvFixtureEntry(t, changed, `"LOCALCELL_CONTRACT_NEW=synthetic=only"`)
		}, restartEnvIssue{"unexpected_key", "fixture", "LOCALCELL_CONTRACT_NEW"})
	})
	t.Run("stale_exception", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			changed.launcher = slices.DeleteFunc(changed.launcher, func(entry string) bool {
				name, _ := restartEnvName(entry)
				return name == "WITSELF_LOCAL_JOBS"
			})
		}, restartEnvIssue{"stale_exception", "launcher", "WITSELF_LOCAL_JOBS"})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site, index := restartEnvEntrySite(t, changed.server, "WITSELF_FACT_DELETION_ENABLED")
			args := site.appendCall.Args
			changed.server = editRestartEnvSource(changed.server, args[index-1].End(), args[index].End(), "")
		}, restartEnvIssue{"stale_exception", "fixture", "WITSELF_FACT_DELETION_ENABLED"})
	})
	t.Run("duplicate", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			changed.launcher = append(changed.launcher, "HOME=synthetic=only")
		}, restartEnvIssue{"duplicate", "launcher", "HOME"})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			addRestartEnvFixtureEntry(t, changed, `"HOME=synthetic=only"`)
		}, restartEnvIssue{"duplicate", "fixture", "HOME"})
		windows := clean
		windows.windows, windows.launcher = true, syntheticRestartEnv(true)
		checkRestartEnvChange(t, windows, func(changed *restartEnvInputs) {
			changed.launcher = append(changed.launcher, "systemroot=synthetic=only")
		}, restartEnvIssue{"duplicate", "launcher", "systemroot"})
		checkRestartEnvChange(t, windows, func(changed *restartEnvInputs) {
			addRestartEnvFixtureEntry(t, changed, `"home=synthetic=only"`)
		}, restartEnvIssue{"duplicate", "fixture", "home"})
	})
	t.Run("malformed_entry", func(t *testing.T) {
		for _, entry := range []string{"SYNTHETIC_WITHOUT_SEPARATOR", "invalid name=synthetic=only", "=synthetic=only"} {
			checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
				changed.launcher = append(changed.launcher, entry)
			}, restartEnvIssue{"malformed_entry", "launcher", ""})
		}
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			addRestartEnvFixtureEntry(t, changed, `"invalid name=synthetic=only"`)
		}, restartEnvIssue{"malformed_entry", "fixture", ""})

		for _, rendering := range []struct {
			entry string
			want  string
		}{
			{"LOCALCELL_CONTRACT_NEW=synthetic=only", "unexpected_key launcher LOCALCELL_CONTRACT_NEW"},
			{"invalid name=synthetic=only", "malformed_entry launcher"},
		} {
			requireRestartEnvIssue(t, compareRestartEnvironment(clean), restartEnvIssue{})
			changed := clean
			changed.launcher = append(slices.Clone(clean.launcher), rendering.entry)
			if compareRestartEnvironment(changed).String() != rendering.want {
				t.Fatal("unexpected launcher diagnostic text")
			}
			requireRestartEnvIssue(t, compareRestartEnvironment(clean), restartEnvIssue{})
		}
	})
	t.Run("missing_site", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site := requireRestartEnvSite(t, changed.server)
			changed.server = editRestartEnvSource(changed.server, site.assignment.Pos(), site.assignment.End(), "")
		}, restartEnvIssue{"missing_site", "fixture", ""})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			file, err := parser.ParseFile(token.NewFileSet(), "", changed.harness, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(restartEnvIssue{"parse_error", "fixture", ""})
			}
			fn, issue := restartEnvDecl(file, "standaloneChildEnv", "")
			requireRestartEnvIssue(t, issue, restartEnvIssue{})
			changed.harness = editRestartEnvSource(changed.harness, fn.Name.Pos(), fn.Name.End(), "renamedChildEnvironment")
		}, restartEnvIssue{"missing_site", "fixture", ""})
	})
	t.Run("extra_write", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			end := requireRestartEnvSite(t, changed.server).assignment.End()
			changed.server = editRestartEnvSource(changed.server, end, end, "\n\tcmd.Env = nil")
		}, restartEnvIssue{"extra_write", "fixture", ""})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			end := requireRestartEnvSite(t, changed.server).launch.End()
			changed.server = editRestartEnvSource(changed.server, end, end, "\n\tcmd.Env[0] = \"HOME=synthetic=only\"")
		}, restartEnvIssue{"extra_write", "fixture", ""})
	})
	t.Run("dynamic_key", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site, index := restartEnvEntrySite(t, changed.server, "WITSELF_LOCAL_SPOOL_DIR")
			entry := site.appendCall.Args[index]
			changed.server = editRestartEnvSource(changed.server, entry.Pos(), entry.End(), `computedName + "=synthetic=only"`)
		}, restartEnvIssue{"dynamic_key", "fixture", ""})
	})
	t.Run("unknown_shape", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site := requireRestartEnvSite(t, changed.server)
			changed.server = editRestartEnvSource(changed.server, site.appendCall.Pos(), site.appendCall.End(), "nil")
		}, restartEnvIssue{"unknown_shape", "fixture", ""})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			binding := requireRestartEnvSite(t, changed.server).command.Args[0]
			changed.server = editRestartEnvSource(changed.server, binding.Pos(), binding.End(), "f.other")
		}, restartEnvIssue{"unknown_shape", "fixture", ""})
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			changed.harness = append(changed.harness, []byte("\nfunc (")...)
		}, restartEnvIssue{"parse_error", "fixture", ""})
		for _, replacement := range []string{
			"var substituted standaloneRestartDiagnostic",
			"var diagnostic int",
			"var diagnostic standaloneRestartDiagnostic = standaloneRestartDiagnostic{}",
		} {
			checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
				diagnostic := requireRestartEnvSite(t, changed.server).diagnostic
				changed.server = editRestartEnvSource(changed.server, diagnostic.Pos(), diagnostic.End(), replacement)
			}, restartEnvIssue{"unknown_shape", "fixture", ""})
		}
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			end := requireRestartEnvSite(t, changed.server).diagnostic.End()
			changed.server = editRestartEnvSource(changed.server, end, end, "\n\t_ = 0")
		}, restartEnvIssue{"unknown_shape", "fixture", ""})
	})
	t.Run("crlf", func(t *testing.T) {
		checkRestartEnvChange(t, clean, func(changed *restartEnvInputs) {
			site := requireRestartEnvSite(t, changed.server)
			pos := site.appendCall.Pos()
			changed.server = editRestartEnvSource(changed.server, pos, pos, " /* synthetic spacing */ ")
			changed.server = restartEnvCRLF(changed.server)
			changed.harness = restartEnvCRLF(changed.harness)
		}, restartEnvIssue{})
	})
}

func syntheticRestartEnv(windows bool) []string {
	var entries []string
	for _, name := range restartEnvCommon {
		entries = append(entries, name+"=synthetic=only")
	}
	for _, difference := range restartEnvDifferences(windows) {
		if difference.launcher {
			entries = append(entries, difference.name+"=synthetic=only")
		}
	}
	return entries
}

func requireRestartEnvIssue(t *testing.T, got, want restartEnvIssue) {
	t.Helper()
	if got == want {
		return
	}
	if got.class == "" {
		t.Fatal(restartEnvIssue{"missing_control_failure", want.side, want.name})
	}
	t.Fatal(got)
}

func checkRestartEnvChange(t *testing.T, clean restartEnvInputs, change func(*restartEnvInputs), want restartEnvIssue) {
	t.Helper()
	requireRestartEnvIssue(t, compareRestartEnvironment(clean), restartEnvIssue{})
	changed := restartEnvInputs{slices.Clone(clean.launcher), bytes.Clone(clean.server), bytes.Clone(clean.harness), clean.windows}
	change(&changed)
	requireRestartEnvIssue(t, compareRestartEnvironment(changed), want)
	requireRestartEnvIssue(t, compareRestartEnvironment(clean), restartEnvIssue{})
}

func requireRestartEnvSite(t *testing.T, source []byte) restartEnvSite {
	t.Helper()
	site, issue := findRestartEnvSite(source)
	requireRestartEnvIssue(t, issue, restartEnvIssue{})
	return site
}

func restartEnvEntrySite(t *testing.T, source []byte, wanted string) (restartEnvSite, int) {
	t.Helper()
	site := requireRestartEnvSite(t, source)
	for i, arg := range site.appendCall.Args[1:] {
		name, issue := restartEnvFixtureName(arg)
		requireRestartEnvIssue(t, issue, restartEnvIssue{})
		if name == wanted {
			return site, i + 1
		}
	}
	t.Fatal(restartEnvIssue{"missing_control_site", "fixture", wanted})
	return restartEnvSite{}, 0
}

func addRestartEnvFixtureEntry(t *testing.T, inputs *restartEnvInputs, entry string) {
	t.Helper()
	site, index := restartEnvEntrySite(t, inputs.server, "WITSELF_LOCAL_SPOOL_DIR")
	pos := site.appendCall.Args[index].End()
	inputs.server = editRestartEnvSource(inputs.server, pos, pos, ", "+entry)
}

func editRestartEnvSource(source []byte, start, end token.Pos, replacement string) []byte {
	// The parser gives this single file base 1 in a fresh FileSet.
	return slices.Concat(source[:start-1], []byte(replacement), source[end-1:])
}

func restartEnvCRLF(source []byte) []byte {
	return bytes.ReplaceAll(bytes.ReplaceAll(source, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
}
